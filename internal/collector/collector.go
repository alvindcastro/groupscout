package collector

import (
	"context"
	"fmt"
	"time"
)

// SourceDriftError is returned by a Collector when its source has moved or been
// redesigned: an HTTP error such as 404 or 410, or a page that loads but no
// longer contains what the collector looks for (Reason says what is missing).
// Callers can use errors.As to distinguish drift from transient network failures.
type SourceDriftError struct {
	URL        string
	StatusCode int
	Reason     string
}

func (e *SourceDriftError) Error() string {
	if e.Reason != "" {
		return fmt.Sprintf("collector source drifted (%s): %s", e.Reason, e.URL)
	}
	return fmt.Sprintf("collector source URL drifted (HTTP %d): %s", e.StatusCode, e.URL)
}

// RawProject is the normalized output from any data source before enrichment.
// Every Collector returns a slice of these.
type RawProject struct {
	Source      string         // e.g. "richmond_permits", "bcbid", "news_rss"
	ExternalID  string         // unique ID from the source system
	Title       string         // project name or headline
	Location    string         // address or area
	Value       int64          // project value in CAD (dollars)
	Description string         // raw text description
	IssuedAt    time.Time      // date from the source (permit issue date, award date, etc.)
	SourceURL   string         // direct URL to the source document (PDF, page, feed item)
	RawData     []byte         // full original payload preserved for audit
	RawType     string         // mime type or extension (e.g. "application/pdf", "json")
	Metadata    map[string]any // structured metadata added during collection or enrichment
	Hash        string         // sha256 dedup key — set before inserting to DB
}

// Collector is the interface every data source must implement.
// Adding a new source means adding a new struct that satisfies this interface —
// the core pipeline does not change.
type Collector interface {
	Name() string
	Collect(ctx context.Context) ([]RawProject, error)
}
