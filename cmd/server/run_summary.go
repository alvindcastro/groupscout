package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/alvindcastro/groupscout/internal/enrichment"
	"github.com/alvindcastro/groupscout/internal/leadnotify"
	"github.com/alvindcastro/groupscout/internal/logger"
)

const maxFailureReasonLen = 160

var (
	providerMessageRe = regexp.MustCompile(`"message"\s*:\s*("(?:[^"\\]|\\.)*")`)
	httpStatusRe      = regexp.MustCompile(`HTTP \d{3}`)
	secretRe          = regexp.MustCompile(`\bsk-[A-Za-z0-9_*-]{6,}|\bkey=[^&\s"]+`)
)

// noticeSender is a notifier that can also post a plain status message.
type noticeSender interface {
	SendNotice(ctx context.Context, text string) error
}

var _ noticeSender = (*leadnotify.SlackNotifier)(nil)

// runMessage is cadenceMessage plus whatever went wrong in the run, so a run
// in which every item failed is never reported as "ran cleanly".
func runMessage(status, scheduleKey string, count int, report enrichment.RunReport) string {
	problems := runProblems(report)
	switch {
	case problems == "":
		return cadenceMessage(status, scheduleKey, count)
	case status == "no_eligible_lead":
		return fmt.Sprintf("⚠️ No leads for %s, and the run had problems. %s", cadenceDayLabel(scheduleKey), problems)
	default:
		return cadenceMessage(status, scheduleKey, count) + " ⚠️ " + problems
	}
}

// runProblems describes the failures in a report, or returns "" if there were none.
func runProblems(report enrichment.RunReport) string {
	var parts []string
	if n := report.EnrichmentFailures; n > 0 {
		noun := "items"
		if report.EnrichmentAttempts == 1 {
			noun = "item"
		}
		parts = append(parts, fmt.Sprintf("AI scoring failed for %d of %d new %s: %s. The next run retries any that are still listed.",
			n, report.EnrichmentAttempts, noun, failureReason(report.LastEnrichmentError)))
	}
	if len(report.FailedCollectors) > 0 {
		parts = append(parts, fmt.Sprintf("Could not read: %s.", strings.Join(report.FailedCollectors, ", ")))
	}
	return strings.Join(parts, " ")
}

// failureReason turns an enrichment error into one short line that is safe to
// post. Provider errors carry the raw response body, and network errors carry
// the request URL, which for Gemini includes the API key.
func failureReason(err error) string {
	if err == nil {
		return "unknown error"
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		if urlErr.Timeout() {
			return "the AI provider timed out"
		}
		return "the AI provider could not be reached"
	}

	text := err.Error()
	reason, _, _ := strings.Cut(text, "\n")
	if m := providerMessageRe.FindStringSubmatch(text); m != nil {
		if msg, err := strconv.Unquote(m[1]); err == nil && msg != "" {
			reason = msg
			if status := httpStatusRe.FindString(text); status != "" {
				reason = fmt.Sprintf("%s (%s)", strings.TrimRight(msg, ". "), status)
			}
		}
	}
	reason = strings.Join(strings.Fields(secretRe.ReplaceAllString(reason, "[hidden]")), " ")
	if r := []rune(reason); len(r) > maxFailureReasonLen {
		reason = string(r[:maxFailureReasonLen]) + "…"
	}
	return strings.TrimRight(reason, ". ")
}

// sendProblemNotice posts a run's problems after its leads went out. Runs with
// no leads don't need it: their cadence message already says what failed.
// Best-effort, because the leads themselves were delivered.
func sendProblemNotice(ctx context.Context, notifier leadnotify.Notifier, emailNotifier *leadnotify.EmailNotifier, recipients []string, scheduleKey string, report enrichment.RunReport) {
	problems := runProblems(report)
	if problems == "" {
		return
	}
	text := fmt.Sprintf("⚠️ GroupScout run for %s had problems. %s", cadenceDayLabel(scheduleKey), problems)
	if n, ok := notifier.(noticeSender); ok {
		if err := n.SendNotice(ctx, text); err != nil {
			logger.Log.Warn("failed to post run problems", "error", err)
		}
	}
	if emailNotifier != nil {
		if err := emailNotifier.SendNotice(ctx, recipients, problemSubject, text); err != nil {
			logger.Log.Warn("failed to email run problems", "error", err, "recipients", recipients)
		}
	}
}

const problemSubject = "GroupScout: the run had problems"
