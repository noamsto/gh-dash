# Persisted results cache — instant paint on launch

**Date:** 2026-06-18
**Branch:** `feat/results-cache`
**Status:** Design approved; pending spec review.

## Problem

Initial load blocks for ~1–4s while each section's GraphQL search resolves (worse on
large private orgs — measured 1.5–4.9s per PR section against `factify-inc/mono`). The
dominant cost is GitHub server-side resolution of per-PR nested fields, not gh-dash
itself (a bare search returns in ~0.7s) and not the `gh` CLI (the data layer uses the
go-gh **library** over in-process HTTPS; the only `gh` subprocess is label autocomplete).

The dashboard is relaunched frequently (its held-open memory footprint discourages
keeping it running), so the cold-launch delay is paid repeatedly.

`prsLimit` was already lowered 20 → 10 as a separate, immediate win (~2× faster); this
spec addresses the remaining cold-launch latency.

## Goal

On launch, **paint the PR and issue tables instantly from the last results**, while the
normal fetch still runs in the background and replaces the rows when it returns. Data is
never older than one fetch cycle (stale-while-revalidate). Always on; no config.

Out of scope: notifications (volatile, REST-based), HTTP-level response caching, and the
separate memory-footprint investigation (tracked as a follow-up).

## Approach: stale-while-revalidate via persisted results

The model mirrors gh-dash's existing in-session refresh carry-over (`prssection.go:541`),
but sources the "previous results" from disk instead of the prior in-memory section.

1. **Hydrate** — at `FetchAllSections`, before firing the fetch, look up the cache by the
   section's key. On hit: set `sectionModel.Prs`, set `sectionModel.LastFetchTaskId` to a
   non-empty sentinel (so `isFirstFetch` is false → no blocking spinner), and
   **explicitly call `Table.SetRows(BuildRows())`**. The explicit `SetRows` is required:
   `GetMainContent` (`section.go:422`) renders the table only when `Table.Rows != nil`,
   and `Table.Rows` is otherwise set only inside the section's `Update`. Setting `.Prs`
   alone paints nothing.
2. **Fetch** — the normal fetch fires in parallel, unchanged.
3. **Replace** — `SectionPullRequestsFetchedMsg` overwrites `m.Prs` with fresh data and
   rebuilds rows (existing code, unchanged).
4. **Persist** — inside the section's fetch command (`FetchNextPageSectionRows`'s
   `fetchCmd` closure), on a **first-page** fetch (`isFirstPage := m.PageInfo == nil`
   captured before the closure), write the fresh `res.Prs` / `res.Issues` to the cache.
   This site has the raw `[]data.PullRequestData` / `[]data.IssueData` (no row-wrapper to
   unwrap) and knows it's the first page. It lives in the section component, **not** in
   `data.FetchPullRequests`/`FetchIssues` — those are shared with pagination and have no
   notion of which page or section this is. Persisting only the first page avoids caching
   a single later page and keeps the file small.

```
launch ─► hydrate (read cache[key]) ─► SetRows ─► instant paint
   │                                                  ▲
   └─► background fetch (GraphQL) ─► replace m.Prs ────┘
                                          └─► persist cache[key]  (first page only)

cache miss (first run / changed key / corrupt file) ─► cold fetch with blocking spinner
                                                       (today's behavior, unchanged)
```

## Components

### `internal/data/resultscache.go` (new)

A store mirroring `donestore.go` / `bookmarks.go`:

- File: `getStateFilePath("results-cache.json")` → `$XDG_STATE_HOME/gh-dash/results-cache.json`.
- JSON, guarded by a `sync.RWMutex`, atomic write (temp file + rename).
- Loaded once at startup; entries older than 7 days pruned on load.
- A single file holds a `map[string]CachedSection`.
- `CachedSection`: `{ Rows json.RawMessage; TotalCount int; SavedAt time.Time }`. The
  `Rows` payload is the marshalled `[]PullRequestData` or `[]IssueData` — using
  `json.RawMessage` lets one store and one file serve both row types without a union
  type; the caller marshals on `Set` and unmarshals into the concrete type on `Get`.
- API:
  - `Get(key string) (CachedSection, bool)`
  - `Set(key string, rows json.RawMessage, totalCount int)`

### Cache key

`key = "pr:"/"issue:" + section.SearchValue + "\x00" + strconv.Itoa(limit)`.

Use the raw `SearchValue` field, **not** `GetFilters()`/`GetSearchValue()`: the latter run
`enrichSearchWithTemplateVars`, which injects `time.Now()` into the query template. A
date-relative filter (e.g. `updated:>{{ ... date }}`) would therefore render a different
string every launch, so a `GetFilters()`-based key would never hit (silent permanent miss).
`SearchValue` is set at construction from the configured filter plus smart-filter repo
scoping, so it is the stable per-section, per-cwd identity. A changed filter, limit, or cwd
scope produces a new key → natural cache miss → cold fetch. PR and issue entries share the file but cannot collide
because issue and PR search values differ; if desired, prefix keys with `pr:` / `issue:`.

### Hydration hooks

- `prssection.FetchAllSections` — for each section, after `NewModel`, attempt hydration
  before `FetchNextPageSectionRows`.
- `issuessection.FetchAllSections` — same.

### Persistence hooks

- `prssection.FetchNextPageSectionRows` — inside `fetchCmd`, `Set(...)` when
  `isFirstPage`.
- `issuessection.FetchNextPageSectionRows` — same.

## Error handling (define errors out of existence)

Every failure path degrades to a cold fetch; none surfaces an error to the user:

- Missing file → no entries, cold fetch.
- Corrupt JSON or unmarshal failure (e.g. `PullRequestData` schema drift across versions)
  → log at debug, treat as empty cache, cold fetch.
- Unwritable state dir → log at debug, skip persistence; reads still work for the session.
- Two concurrent gh-dash instances → atomic rename means last-writer-wins, no corruption.

## Privacy

The cache writes private-repo PR/issue titles and metadata to disk in plaintext under
`$XDG_STATE_HOME`. This is an accepted, deliberate trade-off (consistent with go-gh's own
on-disk artifacts). No encryption, no opt-out flag in this iteration.

## Testing

- `resultscache_test.go` mirroring `donestore_test.go`: round-trip set/get, prune by age,
  corrupt-file tolerance, missing-file tolerance, key derivation, atomic write.
- Hydration: a section test asserting that after `Set` + `FetchAllSections`, the section's
  `Table.Rows` is non-empty before any fetch completes (guards against the finding-#1
  regression where setting `.Prs` alone fails to paint).
- The replace path reuses already-tested `SectionPullRequestsFetchedMsg` handling.

## Follow-up (separate effort)

Investigate the held-open memory footprint that drives frequent relaunches. There is
prior art (#491 leak → #495/#506/#511 fixes, all merged/closed; no open memory issue
today), so a regression or an inherent retention pattern is plausible. Profile via the
existing pprof endpoint (`DASH_PROFILE` → `localhost:6060`).

## Upstream

Feature is novel on `dlvhdr/gh-dash` (no matching issue, PR, or discussion as of
2026-06-18). Plan: build in the fork, then open an upstream issue + PR together with the
working implementation.
