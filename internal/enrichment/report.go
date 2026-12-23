package enrichment

// RunReport records what went wrong during one Run. A run logs and skips
// single failures instead of returning an error, so without this a run where
// everything failed looks the same as a run with nothing new.
type RunReport struct {
	EnrichmentAttempts  int      // items sent to the AI provider
	EnrichmentFailures  int      // attempts that returned an error
	LastEnrichmentError error    // most recent failure; may contain request details, so don't show it raw
	FailedCollectors    []string // collectors whose source could not be read
}

func (r *RunReport) recordAttempt() {
	if r != nil {
		r.EnrichmentAttempts++
	}
}

func (r *RunReport) recordFailure(err error) {
	if r != nil {
		r.EnrichmentFailures++
		r.LastEnrichmentError = err
	}
}

// Report returns the report of the most recent Run.
func (e *Enricher) Report() RunReport {
	return e.report
}
