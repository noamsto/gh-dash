# Persisted Results Cache Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Paint PR and issue tables instantly on launch from the last results on disk, while the normal fetch runs in the background and replaces them (stale-while-revalidate).

**Architecture:** A new `internal/data/resultscache.go` store mirrors the existing `donestore.go`/`bookmarks.go` pattern (single JSON file under `$XDG_STATE_HOME/gh-dash/`, mutex, atomic write, `sync.Once` singleton, age-pruned). PR and issue sections hydrate their rows from this cache at `FetchAllSections` time (explicitly calling `SetRows`) and persist first-page results from inside their fetch command. Every failure degrades to a cold fetch.

**Tech Stack:** Go 1.23, Bubble Tetea (`tea`), `charm.land/log/v2`. Build/test via `go` (provided by `devbox`).

**Spec:** `docs/superpowers/specs/2026-06-18-results-cache-design.md`

**Conventions:**
- Go is provided via nix (devbox.json is stale). Run all Go commands as:
  `nix shell nixpkgs#go --command env CGO_ENABLED=0 go <args>` — e.g.
  `nix shell nixpkgs#go --command env CGO_ENABLED=0 go test ./internal/data/ -v`.
  `CGO_ENABLED=0` is required (no gcc in this environment); the project is pure-Go.
- Cache key format: `"pr:" + GetFilters() + "\x00" + limit` for PRs, `"issue:" + GetFilters() + "\x00" + limit` for issues.
- Sentinel `LastFetchTaskId = "hydrated"` marks a section as hydrated so `isFirstFetch` is false (no blocking spinner).

---

## File Structure

- **Create** `internal/data/resultscache.go` — the `ResultsCache` store (load/get/set/save/prune, singleton).
- **Create** `internal/data/resultscache_test.go` — unit tests for the store.
- **Modify** `internal/tui/components/prssection/prssection.go` — add `cacheKey()`, `hydrateFromCache()`, call hydration in `FetchAllSections`, persist in `fetchCmd`.
- **Modify** `internal/tui/components/issuessection/issuessection.go` — same four changes for issues.

---

## Task 1: ResultsCache store

**Files:**
- Create: `internal/data/resultscache.go`
- Test: `internal/data/resultscache_test.go`

- [ ] **Step 1: Write the store**

Create `internal/data/resultscache.go`:

```go
package data

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"

	"charm.land/log/v2"
)

// resultsCacheMaxAge bounds how long a cached section survives on disk.
// Entries older than this are dropped on load.
const resultsCacheMaxAge = 7 * 24 * time.Hour

// CachedSection is one section's last fetched first page. Rows holds the
// marshalled []PullRequestData or []IssueData; using json.RawMessage lets a
// single store serve both row types without a union.
type CachedSection struct {
	Rows       json.RawMessage `json:"rows"`
	TotalCount int             `json:"totalCount"`
	SavedAt    time.Time       `json:"savedAt"`
}

// ResultsCache persists section results so launches can paint instantly while
// a fresh fetch runs in the background (stale-while-revalidate).
type ResultsCache struct {
	mu       sync.RWMutex
	entries  map[string]CachedSection
	filePath string
}

var (
	resultsCache     *ResultsCache
	resultsCacheOnce sync.Once
)

// GetResultsCache returns the process-wide results cache, loading it once.
func GetResultsCache() *ResultsCache {
	resultsCacheOnce.Do(func() {
		resultsCache = newResultsCache("results-cache.json")
	})
	return resultsCache
}

func newResultsCache(filename string) *ResultsCache {
	c := &ResultsCache{entries: make(map[string]CachedSection)}
	filePath, err := getStateFilePath(filename)
	if err != nil {
		log.Debug("results cache: no state path", "err", err)
		return c
	}
	c.filePath = filePath
	if err := c.load(); err != nil {
		log.Debug("results cache: load failed, starting empty", "err", err)
	}
	return c
}

// Get returns the cached section for key, if present.
func (c *ResultsCache) Get(key string) (CachedSection, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	entry, ok := c.entries[key]
	return entry, ok
}

// Set stores rows for key and persists the cache. Failures are logged, not returned.
func (c *ResultsCache) Set(key string, rows json.RawMessage, totalCount int) {
	c.mu.Lock()
	c.entries[key] = CachedSection{Rows: rows, TotalCount: totalCount, SavedAt: time.Now()}
	c.mu.Unlock()
	if err := c.save(); err != nil {
		log.Debug("results cache: save failed", "err", err)
	}
}

func (c *ResultsCache) load() error {
	if c.filePath == "" {
		return nil
	}
	data, err := os.ReadFile(c.filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var entries map[string]CachedSection
	if err := json.Unmarshal(data, &entries); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries = entries
	c.prune()
	return nil
}

// prune drops entries older than resultsCacheMaxAge. Caller holds the lock.
func (c *ResultsCache) prune() {
	cutoff := time.Now().Add(-resultsCacheMaxAge)
	for key, entry := range c.entries {
		if entry.SavedAt.Before(cutoff) {
			delete(c.entries, key)
		}
	}
}

func (c *ResultsCache) save() error {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.filePath == "" {
		return nil
	}
	data, err := json.Marshal(c.entries)
	if err != nil {
		return err
	}
	dir := filepath.Dir(c.filePath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmpFile, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	if _, err := tmpFile.Write(data); err != nil {
		tmpFile.Close()
		os.Remove(tmpPath)
		return err
	}
	if err := tmpFile.Close(); err != nil {
		os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, c.filePath); err != nil {
		os.Remove(tmpPath)
		return err
	}
	return nil
}
```

- [ ] **Step 2: Write the failing tests**

Create `internal/data/resultscache_test.go`:

```go
package data

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func newTestCache(t *testing.T) *ResultsCache {
	t.Helper()
	dir := t.TempDir()
	return &ResultsCache{
		entries:  make(map[string]CachedSection),
		filePath: filepath.Join(dir, "results-cache.json"),
	}
}

func TestResultsCacheRoundTrip(t *testing.T) {
	c := newTestCache(t)
	rows := json.RawMessage(`[{"Number":1,"Title":"hello"}]`)
	c.Set("pr:is:open\x0010", rows, 7)

	got, ok := c.Get("pr:is:open\x0010")
	if !ok {
		t.Fatal("expected hit after Set")
	}
	if got.TotalCount != 7 {
		t.Errorf("TotalCount = %d, want 7", got.TotalCount)
	}
	if string(got.Rows) != string(rows) {
		t.Errorf("Rows = %s, want %s", got.Rows, rows)
	}
}

func TestResultsCacheGetMiss(t *testing.T) {
	c := newTestCache(t)
	if _, ok := c.Get("nope"); ok {
		t.Error("expected miss for unknown key")
	}
}

func TestResultsCachePersistsAcrossLoad(t *testing.T) {
	c := newTestCache(t)
	c.Set("k", json.RawMessage(`[]`), 3)

	reloaded := &ResultsCache{entries: make(map[string]CachedSection), filePath: c.filePath}
	if err := reloaded.load(); err != nil {
		t.Fatalf("load: %v", err)
	}
	got, ok := reloaded.Get("k")
	if !ok || got.TotalCount != 3 {
		t.Errorf("after reload got=%+v ok=%v, want TotalCount 3", got, ok)
	}
}

func TestResultsCachePrunesOldEntries(t *testing.T) {
	c := newTestCache(t)
	c.entries["fresh"] = CachedSection{SavedAt: time.Now()}
	c.entries["stale"] = CachedSection{SavedAt: time.Now().Add(-resultsCacheMaxAge - time.Hour)}
	c.prune()
	if _, ok := c.entries["fresh"]; !ok {
		t.Error("fresh entry should survive prune")
	}
	if _, ok := c.entries["stale"]; ok {
		t.Error("stale entry should be pruned")
	}
}

func TestResultsCacheToleratesCorruptFile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_STATE_HOME", dir)
	path := filepath.Join(dir, "gh-dash", "corrupt.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}

	// newResultsCache must swallow the unmarshal error and start empty, never nil.
	c := newResultsCache("corrupt.json")
	if c == nil {
		t.Fatal("newResultsCache should never return nil")
	}
	if _, ok := c.Get("anything"); ok {
		t.Error("corrupt file should yield an empty cache")
	}
}

func TestResultsCacheMissingFileIsEmpty(t *testing.T) {
	c := newTestCache(t)
	if err := c.load(); err != nil {
		t.Errorf("load of missing file should not error, got %v", err)
	}
	if _, ok := c.Get("anything"); ok {
		t.Error("expected empty cache for missing file")
	}
}
```

- [ ] **Step 3: Run the tests**

Run: `devbox run -- go test ./internal/data/ -run TestResultsCache -v`
Expected: all `TestResultsCache*` PASS.

- [ ] **Step 4: Commit**

```bash
git add internal/data/resultscache.go internal/data/resultscache_test.go
git commit -m "feat(data): add persisted results cache store"
```

---

## Task 2: PR section — hydrate + persist

**Files:**
- Modify: `internal/tui/components/prssection/prssection.go`

- [ ] **Step 1: Add `cacheKey` and `hydrateFromCache` methods**

Add these methods to `internal/tui/components/prssection/prssection.go` (near `FetchNextPageSectionRows`). Ensure the file imports `encoding/json` and `fmt` (add to the import block if missing):

```go
// cacheKey identifies this section's results in the on-disk cache: its effective
// search query plus its row limit. A changed filter, limit, or cwd scope yields a
// new key and therefore a cold fetch.
func (m *Model) cacheKey() string {
	limit := m.Config.Limit
	if limit == nil {
		limit = &m.Ctx.Config.Defaults.PrsLimit
	}
	// Use the raw SearchValue, NOT GetFilters(): GetFilters() runs template
	// expansion (enrichSearchWithTemplateVars injects time.Now()), so a
	// date-relative filter would render a different string every launch and the
	// key would never hit. SearchValue is the stable per-section identity.
	return fmt.Sprintf("pr:%s\x00%d", m.SearchValue, *limit)
}

// hydrateFromCache paints the table immediately from the last persisted results,
// if any, so launch isn't blocked on the network. The normal fetch still runs and
// replaces these rows. No-op if the section already has rows (e.g. interval refresh
// carried them over). Any failure degrades to a cold fetch.
func (m *Model) hydrateFromCache() {
	if len(m.Prs) > 0 {
		return
	}
	entry, ok := data.GetResultsCache().Get(m.cacheKey())
	if !ok {
		return
	}
	var prs []data.PullRequestData
	if err := json.Unmarshal(entry.Rows, &prs); err != nil {
		log.Debug("results cache: failed to unmarshal PRs", "err", err)
		return
	}
	rows := make([]prrow.Data, 0, len(prs))
	for i := range prs {
		rows = append(rows, prrow.Data{Primary: &prs[i]})
	}
	m.Prs = rows
	m.TotalCount = entry.TotalCount
	m.UpdateTotalItemsCount(entry.TotalCount)
	// Sentinel: marks the section as already having data so FetchNextPageSectionRows
	// treats the imminent fetch as a refresh (no blocking spinner over cached rows).
	m.LastFetchTaskId = "hydrated"
	m.Table.SetRows(m.BuildRows())
}
```

- [ ] **Step 2: Call hydration in `FetchAllSections`**

In `FetchAllSections` (`prssection.go`), call `hydrateFromCache()` after the existing
in-memory carry-over block and before `FetchNextPageSectionRows`. The loop body changes
from:

```go
		sections = append(sections, &sectionModel)
		fetchPRsCmds = append(
			fetchPRsCmds,
			sectionModel.FetchNextPageSectionRows()...)
```

to:

```go
		sectionModel.hydrateFromCache()
		sections = append(sections, &sectionModel)
		fetchPRsCmds = append(
			fetchPRsCmds,
			sectionModel.FetchNextPageSectionRows()...)
```

- [ ] **Step 3: Persist first-page results in `fetchCmd`**

In `FetchNextPageSectionRows`, capture the cache key and first-page flag before the
`fetchCmd` closure is defined (alongside the existing `isFirstFetch` line):

```go
	isFirstFetch := m.LastFetchTaskId == ""
	isFirstPage := m.PageInfo == nil
	cacheKey := m.cacheKey()
```

Then, inside `fetchCmd`, after the successful `res, err := data.FetchPullRequests(...)`
call and its error check, persist before building the `prrow.Data` slice:

```go
		if isFirstPage {
			if raw, mErr := json.Marshal(res.Prs); mErr == nil {
				data.GetResultsCache().Set(cacheKey, raw, res.TotalCount)
			}
		}
```

- [ ] **Step 4: Build to verify it compiles**

Run: `devbox run -- go build ./...`
Expected: no errors.

- [ ] **Step 5: Write a hydration test**

Create `internal/tui/components/prssection/hydrate_test.go`. This guards the finding-#1
fix: after `Set`, calling `hydrateFromCache` must populate `m.Prs` **and** paint
`m.Table.Rows` (proving `SetRows` was called — setting `m.Prs` alone renders nothing).
The construction mirrors the proven render-capable pattern in
`notificationssection/commands_test.go` (`ParseConfig` of the test config → `ParseTheme`
→ `InitStyles` → `NewModel`). `t.Setenv("XDG_STATE_HOME", ...)` keeps the singleton cache
off the real state dir.

```go
package prssection

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/dlvhdr/gh-dash/v4/internal/config"
	"github.com/dlvhdr/gh-dash/v4/internal/data"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/context"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/theme"
)

func TestHydrateFromCachePaintsRows(t *testing.T) {
	// Isolate the singleton results cache from the real state dir. Must run
	// before the first GetResultsCache() call in this package's test binary.
	t.Setenv("XDG_STATE_HOME", t.TempDir())

	cfg, err := config.ParseConfig(config.Location{
		ConfigFlag:       "../../../config/testdata/test-config.yml",
		SkipGlobalConfig: true,
	})
	if err != nil {
		t.Fatalf("Failed to parse config: %v", err)
	}
	ctx := &context.ProgramContext{Config: &cfg}
	ctx.Theme = theme.ParseTheme(ctx.Config)
	ctx.Styles = context.InitStyles(ctx.Theme)

	// Unique filter so the singleton cache key can't collide with other tests.
	cfgSection := config.PrsSectionConfig{
		Title:   "hydrate-test",
		Filters: "is:open author:hydrate-test",
	}
	m := NewModel(1, ctx, cfgSection, time.Now(), time.Now())

	prs := []data.PullRequestData{{Number: 1, Title: "cached pr"}}
	raw, err := json.Marshal(prs)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	data.GetResultsCache().Set(m.cacheKey(), raw, 1)

	m.hydrateFromCache()

	if got := len(m.Prs); got != 1 {
		t.Fatalf("m.Prs = %d, want 1 after hydrate", got)
	}
	if got := len(m.Table.Rows); got != 1 {
		t.Fatalf("Table.Rows = %d, want 1 (SetRows must be called)", got)
	}
	if m.LastFetchTaskId != "hydrated" {
		t.Errorf("LastFetchTaskId = %q, want \"hydrated\"", m.LastFetchTaskId)
	}
}
```

- [ ] **Step 6: Run the test**

Run: `devbox run -- go test ./internal/tui/components/prssection/ -run TestHydrateFromCache -v`
Expected: PASS.

- [ ] **Step 7: Commit**

```bash
git add internal/tui/components/prssection/
git commit -m "feat(prs): hydrate section rows from cache on launch"
```

---

## Task 3: Issue section — hydrate + persist

**Files:**
- Modify: `internal/tui/components/issuessection/issuessection.go`

- [ ] **Step 1: Add `cacheKey` and `hydrateFromCache` methods**

Add to `internal/tui/components/issuessection/issuessection.go` (ensure imports include
`encoding/json` and `fmt`). Note issues store raw `[]data.IssueData` in `m.Issues` (no
row-wrapper), so hydration assigns directly:

```go
// cacheKey identifies this section's results in the on-disk cache. See the PR
// section for rationale.
func (m *Model) cacheKey() string {
	limit := m.Config.Limit
	if limit == nil {
		limit = &m.Ctx.Config.Defaults.IssuesLimit
	}
	// Raw SearchValue, not GetFilters() — see the PR section's cacheKey for why
	// (template expansion would make the key non-deterministic across launches).
	return fmt.Sprintf("issue:%s\x00%d", m.SearchValue, *limit)
}

// hydrateFromCache paints the table immediately from the last persisted results.
// No-op if the section already has rows. Any failure degrades to a cold fetch.
func (m *Model) hydrateFromCache() {
	if len(m.Issues) > 0 {
		return
	}
	entry, ok := data.GetResultsCache().Get(m.cacheKey())
	if !ok {
		return
	}
	var issues []data.IssueData
	if err := json.Unmarshal(entry.Rows, &issues); err != nil {
		log.Debug("results cache: failed to unmarshal issues", "err", err)
		return
	}
	m.Issues = issues
	m.TotalCount = entry.TotalCount
	m.UpdateTotalItemsCount(entry.TotalCount)
	m.LastFetchTaskId = "hydrated"
	m.Table.SetRows(m.BuildRows())
}
```

- [ ] **Step 2: Call hydration in `FetchAllSections`**

In `issuessection.FetchAllSections`, change:

```go
		sections = append(sections, &sectionModel)
		fetchIssuesCmds = append(
			fetchIssuesCmds,
			sectionModel.FetchNextPageSectionRows()...)
```

to:

```go
		sectionModel.hydrateFromCache()
		sections = append(sections, &sectionModel)
		fetchIssuesCmds = append(
			fetchIssuesCmds,
			sectionModel.FetchNextPageSectionRows()...)
```

- [ ] **Step 3: Persist first-page results in `fetchCmd`**

In `issuessection.FetchNextPageSectionRows`, capture the key and first-page flag before
the `fetchCmd` closure (next to the existing `isFirstFetch`/task setup):

```go
	isFirstPage := m.PageInfo == nil
	cacheKey := m.cacheKey()
```

Inside `fetchCmd`, after the successful `res, err := data.FetchIssues(...)` and its error
check:

```go
		if isFirstPage {
			if raw, mErr := json.Marshal(res.Issues); mErr == nil {
				data.GetResultsCache().Set(cacheKey, raw, res.TotalCount)
			}
		}
```

- [ ] **Step 4: Build and run package tests**

Run: `devbox run -- go build ./... && devbox run -- go test ./internal/tui/components/issuessection/ -v`
Expected: build clean, existing tests PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/tui/components/issuessection/
git commit -m "feat(issues): hydrate section rows from cache on launch"
```

---

## Task 4: Full verification

**Files:** none (verification only)

- [ ] **Step 1: Full test suite + vet**

Run: `devbox run -- go test ./... && devbox run -- go vet ./...`
Expected: all PASS, no vet warnings in changed packages.

- [ ] **Step 2: Lint**

Run: `devbox run -- golangci-lint run internal/data/... internal/tui/components/prssection/... internal/tui/components/issuessection/...`
Expected: no new findings.

- [ ] **Step 3: Manual smoke test (cold vs warm launch)**

```bash
devbox run -- go build -o /tmp/gh-dash-rc .
rm -f "${XDG_STATE_HOME:-$HOME/.local/state}/gh-dash/results-cache.json"
/tmp/gh-dash-rc            # cold: blocking spinner, then PRs (today's behavior)
# quit (q), then relaunch:
/tmp/gh-dash-rc            # warm: PR rows appear instantly, refresh in background
```
Expected: second launch shows rows immediately (no full-screen spinner), then they update when the fetch returns. Confirm the cache file exists and contains `pr:`/`issue:` keys:
`cat "${XDG_STATE_HOME:-$HOME/.local/state}/gh-dash/results-cache.json" | head -c 200`

- [ ] **Step 4: Verify cold path still works on cache miss**

Change a PR section filter in the config, relaunch. Expected: that section shows the
blocking spinner (cache miss on new key), others hydrate instantly.

- [ ] **Step 5: Final commit (if any cleanup)**

```bash
git add -A
git commit -m "test: verify results cache hydration end-to-end" --allow-empty
```

---

## Notes for the implementer

- **Do not** add caching to `data.FetchPullRequests`/`FetchIssues` — persistence belongs in
  the section fetch command (knows page + section). This is deliberate (see spec finding #4).
- **Do not** persist on non-first pages — `isFirstPage` guards this; otherwise page 2 would
  clobber page 1.
- `m.Table.SetRows` in `hydrateFromCache` is **required** — setting `m.Prs`/`m.Issues` alone
  does not render (`GetMainContent` gates on `Table.Rows != nil`). This is the load-bearing
  fix; the Task 2 hydration test guards it.
- The cache is a singleton (`sync.Once`); section tests share it — use unique filter strings
  per test to avoid key collisions.
