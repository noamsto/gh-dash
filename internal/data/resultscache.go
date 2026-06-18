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
	// Save synchronously on purpose: the next launch must see the just-saved
	// data for stale-while-revalidate. Do not switch this to a goroutine.
	if err := c.save(); err != nil {
		log.Debug("results cache: save failed", "err", err)
	}
}

func (c *ResultsCache) load() error {
	c.mu.Lock()
	defer c.mu.Unlock()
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
