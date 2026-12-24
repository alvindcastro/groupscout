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

func TestEnricher_Run_KeepsProjectsFromPartlyReadSource(t *testing.T) {
	var stored []string
	partial := &collector.PartialError{Unread: 2, Total: 4, Unit: "feeds", Err: errors.New("429")}
	e := NewEnricher(
		[]collector.Collector{reportCollector{
			name:     "bcbid",
			projects: []collector.RawProject{{Source: "bcbid", Title: "Richmond pump station", RawData: []byte("x")}},
			err:      partial,
		}},
		&mockRawStore{
			existsByHash: func(string) (bool, error) { return false, nil },
			insert:       func(*collector.RawProject) error { return nil },
		},
		&mockAuditStore{store: func(storage.RawInput) (uuid.UUID, error) { return uuid.New(), nil }},
		&mockLeadStore{insert: func(l *storage.Lead) error { stored = append(stored, l.Title); return nil }},
		&mockAI{enrich: func(collector.RawProject) (*EnrichedLead, error) { return &EnrichedLead{PriorityScore: 7}, nil }},
		NewScorer(1), 0, nil, nil, false, false,
	)

	n, err := e.Run(context.Background())
	if err != nil || n != 1 || len(stored) != 1 {
		t.Fatalf("Run = %d, %v; stored %v; want the one collected project stored", n, err, stored)
	}
	if got, want := e.Report().FailedCollectors, []string{"bcbid (2 of 4 feeds)"}; !reflect.DeepEqual(got, want) {
		t.Errorf("FailedCollectors = %v, want %v", got, want)
	}
}
