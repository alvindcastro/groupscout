package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/alvindcastro/groupscout/internal/enrichment"
	"github.com/alvindcastro/groupscout/internal/storage"
)

const testCadence = "lead-cadence:2026-12-22:tuesday"

// badKeyError is the error behind the October to December 2026 outage.
var badKeyError = errors.New(`enrichment: claude returned HTTP 401: {"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"},"request_id":"req_1"}`)

func TestRunMessage(t *testing.T) {
	allFailed := enrichment.RunReport{EnrichmentAttempts: 17, EnrichmentFailures: 17, LastEnrichmentError: badKeyError}
	tests := []struct {
		name   string
		status string
		count  int
		report enrichment.RunReport
		want   string
	}{
		{"every item failed", "no_eligible_lead", 0, allFailed,
			"⚠️ No leads for Tuesday, 2026-12-22, and the run had problems. AI scoring failed for 17 of 17 new items: invalid x-api-key (HTTP 401). The next run retries any that are still listed."},
		{"source failed", "no_eligible_lead", 0, enrichment.RunReport{FailedCollectors: []string{"vcc_events", "bcbid"}},
			"⚠️ No leads for Tuesday, 2026-12-22, and the run had problems. Could not read: vcc_events, bcbid."},
		{"some leads sent", "sent", 3, enrichment.RunReport{EnrichmentAttempts: 4, EnrichmentFailures: 1, LastEnrichmentError: badKeyError},
			"📬 GroupScout sent 3 new leads for Tuesday, 2026-12-22. ⚠️ AI scoring failed for 1 of 4 new items: invalid x-api-key (HTTP 401). The next run retries any that are still listed."},
		{"clean run", "no_eligible_lead", 0, enrichment.RunReport{EnrichmentAttempts: 2}, cadenceMessage("no_eligible_lead", testCadence, 0)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := runMessage(tt.status, testCadence, tt.count, tt.report); got != tt.want {
				t.Fatalf("runMessage =\n%s\nwant\n%s", got, tt.want)
			}
		})
	}
}

func TestFailureReason(t *testing.T) {
	// A real network error: the URL, and so the Gemini key, is in its text.
	_, netErr := (&http.Client{}).Get("http://127.0.0.1:1/v1beta/models/x:generateContent?key=SECRET")
	if netErr == nil || !strings.Contains(netErr.Error(), "SECRET") {
		t.Fatalf("setup: want a network error containing the URL, got %v", netErr)
	}
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"nil", nil, "unknown error"},
		{"bad key", badKeyError, "invalid x-api-key (HTTP 401)"},
		{"no credit", errors.New(`enrichment: claude returned HTTP 400: {"error":{"message":"Your credit balance is too low to access the Anthropic API."}}`), "Your credit balance is too low to access the Anthropic API (HTTP 400)"},
		{"network error hides the URL", fmt.Errorf("gemini enrichment: api call: %w", netErr), "the AI provider could not be reached"},
		{"only the first line", errors.New("enrichment: parse claude json: unexpected end\nraw response: {..."), "enrichment: parse claude json: unexpected end"},
		{"keys are hidden", errors.New("bad key sk-ant-api03-abcdef123456 for ?key=AIzaSyExample"), "bad key [hidden] for ?[hidden]"},
		{"long text is cut", errors.New(strings.Repeat("x", 500)), strings.Repeat("x", maxFailureReasonLen) + "…"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := failureReason(tt.err); got != tt.want {
				t.Fatalf("failureReason = %q, want %q", got, tt.want)
			}
		})
	}
}

type noticeNotifier struct {
	captureNotifier
	notices []string
}

func (n *noticeNotifier) SendNotice(_ context.Context, text string) error {
	n.notices = append(n.notices, text)
	return nil
}

func TestDeliverGuaranteedLeads_ReportsProblems(t *testing.T) {
	db, dsn := storageTestDB(t)
	leadStore := storage.NewLeadStoreWithDSN(db, dsn)
	deliveryStore := storage.NewDeliveryStore(db, dsn)
	ctx := context.Background()
	problems := enrichment.RunReport{EnrichmentAttempts: 2, EnrichmentFailures: 2, LastEnrichmentError: badKeyError}
	deliver := func(key string, report enrichment.RunReport) (storage.LeadDelivery, []string) {
		t.Helper()
		notifier := &noticeNotifier{}
		delivery, _, err := deliverGuaranteedLeads(ctx, leadStore, deliveryStore, notifier, nil, nil, PipelineRunOptions{IdempotencyKey: key, ScheduleKey: testCadence}, report)
		if err != nil {
			t.Fatalf("deliverGuaranteedLeads: %v", err)
		}
		return delivery, notifier.notices
	}
	addLead := func(title string) {
		t.Helper()
		if err := leadStore.Insert(ctx, &storage.Lead{Source: "test", Title: title, Status: "new", PriorityScore: 7}); err != nil {
			t.Fatalf("Insert: %v", err)
		}
	}

	// No leads: the reason is stored, and n8n posts the run message, so no extra notice.
	delivery, notices := deliver("none", problems)
	if delivery.Status != "no_eligible_lead" || !strings.Contains(delivery.Result, "failed for 2 of 2 new items: invalid x-api-key") {
		t.Fatalf("delivery = %q %q, want no_eligible_lead with the reason", delivery.Status, delivery.Result)
	}
	if len(notices) != 0 {
		t.Fatalf("notices = %q, want none", notices)
	}

	// Leads sent, but something failed: post a notice after them.
	addLead("first")
	delivery, notices = deliver("sent-with-problems", problems)
	if delivery.Status != "sent" || delivery.Result != "sent 1 leads to slack" {
		t.Fatalf("delivery = %q %q, want an unchanged sent result", delivery.Status, delivery.Result)
	}
	if len(notices) != 1 || !strings.Contains(notices[0], "failed for 2 of 2 new items") {
		t.Fatalf("notices = %q, want one describing the failure", notices)
	}

	// Clean run: leads only.
	addLead("second")
	if _, notices = deliver("sent-clean", enrichment.RunReport{EnrichmentAttempts: 1}); len(notices) != 0 {
		t.Fatalf("notices = %q, want none for a clean run", notices)
	}
}
