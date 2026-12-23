package enrichment

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"github.com/alvindcastro/groupscout/internal/collector"
	"github.com/alvindcastro/groupscout/internal/storage"
)

type reportCollector struct {
	name     string
	projects []collector.RawProject
	err      error
}

func (c reportCollector) Name() string { return c.name }
func (c reportCollector) Collect(context.Context) ([]collector.RawProject, error) {
	return c.projects, c.err
}

func TestEnricher_Run_ReportsFailures(t *testing.T) {
	project := func(title string) collector.RawProject {
		return collector.RawProject{Source: "news", Title: title, RawData: []byte(title), RawType: "text/plain"}
	}
	failing := map[string]bool{"Richmond bridge": true, "Richmond tunnel": true}
	badKey := errors.New("invalid x-api-key")

	e := NewEnricher(
		[]collector.Collector{
			reportCollector{name: "vcc_events", err: &collector.SourceDriftError{URL: "https://example.com", Reason: "no event cards found"}},
			reportCollector{name: "news", projects: []collector.RawProject{
				project("Richmond bridge"), project("Richmond warehouse"), project("Networking mixer"), project("Richmond tunnel"),
			}},
		},
		&mockRawStore{
			existsByHash: func(string) (bool, error) { return false, nil },
			insert:       func(*collector.RawProject) error { return nil },
		},
		&mockAuditStore{store: func(storage.RawInput) (uuid.UUID, error) { return uuid.New(), nil }},
		&mockLeadStore{insert: func(*storage.Lead) error { return nil }},
		&mockAI{enrich: func(p collector.RawProject) (*EnrichedLead, error) {
			if failing[p.Title] {
				return nil, badKey
			}
			return &EnrichedLead{PriorityScore: 7}, nil
		}},
		NewScorer(1), 0, nil, nil, false, false,
	)

	if _, err := e.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	// The mixer is dropped by the pre-scorer, so it is not an AI attempt.
	want := RunReport{EnrichmentAttempts: 3, EnrichmentFailures: 2, LastEnrichmentError: badKey, FailedCollectors: []string{"vcc_events"}}
	if got := e.Report(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Report = %+v, want %+v", got, want)
	}

	// A second run starts from zero.
	failing = nil
	if _, err := e.Run(context.Background()); err != nil {
		t.Fatalf("second Run: %v", err)
	}
	if got := e.Report(); got.EnrichmentFailures != 0 || got.LastEnrichmentError != nil || got.EnrichmentAttempts != 3 || len(got.FailedCollectors) != 1 {
		t.Fatalf("second Report = %+v, want 3 attempts, no failures, 1 failed collector", got)
	}
}
