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

// PartialError is returned together with the projects that were collected when a
// Collector could read only some of its source, so callers can keep the projects
// and still report the gap.
type PartialError struct {
	Unread int    // parts that could not be read
	Total  int    // parts this run tried to read
	Unit   string // what a part is, e.g. "feeds"
	Err    error  // first failure
}

func (e *PartialError) Error() string {
	return fmt.Sprintf("%s unread: %v", e.Summary(), e.Err)
}

func (e *PartialError) Unwrap() error { return e.Err }

// Summary says how much was missed without the underlying error, "1 of 3 feeds".
func (e *PartialError) Summary() string {
	return fmt.Sprintf("%d of %d %s", e.Unread, e.Total, e.Unit)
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
