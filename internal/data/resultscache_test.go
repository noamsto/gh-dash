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
