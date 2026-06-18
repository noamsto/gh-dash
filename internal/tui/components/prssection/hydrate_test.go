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
