package events

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/alvindcastro/groupscout/internal/collector"
	"github.com/alvindcastro/groupscout/internal/logger"
)

// VCCCollector scrapes the Vancouver Convention Centre events page.
type VCCCollector struct {
	client  *http.Client
	url     string
	Verbose bool
	now     func() time.Time
}

// NewVCCCollector creates a new VCCCollector.
func NewVCCCollector(url string) *VCCCollector {
	if url == "" {
		url = "https://www.vancouverconventioncentre.com/events"
	}
	return &VCCCollector{
		client: &http.Client{Timeout: 30 * time.Second},
		url:    url,
		now:    time.Now,
	}
}

func (c *VCCCollector) Name() string {
	return "vcc_events"
}

// The events endpoint returns at most 48 events per page. A year of events fits
// in a few pages; the page cap only guards against a bad total_pages value.
const (
	vccPageSize = 48
	vccMaxPages = 5
)

// vccEvent is one event card, before relevance and date filtering.
type vccEvent struct {
	title    string
	category string
	date     string
	venue    string
	link     string
	end      time.Time // zero when the end date is unknown
	raw      []byte    // the response the event was read from
	rawType  string
}

func (c *VCCCollector) Collect(ctx context.Context) ([]collector.RawProject, error) {
	if c.Verbose {
		logger.Log.Info("fetching vcc events", "url", c.url)
	}
	body, err := c.fetch(ctx, c.url)
	if err != nil {
		return nil, err
	}
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("failed to parse HTML: %w", err)
	}

	// The page shows only the first 12 events and loads the rest from an
	// endpoint, so prefer the endpoint and keep the page as the fallback.
	events := c.parseEvents(doc, body, "text/html")
	if endpoint := c.eventsEndpoint(doc); endpoint != nil {
		all, err := c.fetchEndpoint(ctx, endpoint)
		if err != nil {
			logger.Log.Warn("vcc events endpoint failed; using the events shown on the page", "error", err, "count", len(events))
		} else if len(all) > 0 {
			events = all
		}
	}

	// The centre always has something booked, so no events at all means the
	// markup changed. Without this the collector reports success with 0 events.
	if len(events) == 0 {
		return nil, &collector.SourceDriftError{URL: c.url, StatusCode: http.StatusOK, Reason: "no event cards found"}
	}

	projects := c.toProjects(events)
	if c.Verbose {
		logger.Log.Info("vcc collection complete", "listed", len(events), "count", len(projects))
	}
	return projects, nil
}

func (c *VCCCollector) fetch(ctx context.Context, target string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	// Use a more standard User-Agent to avoid being blocked
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/91.0.4472.124 Safari/537.36")

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch VCC events: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone {
		return nil, &collector.SourceDriftError{URL: target, StatusCode: resp.StatusCode}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected status code: %d for %s", resp.StatusCode, target)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read body: %w", err)
	}
	return body, nil
}

// eventsEndpoint returns the URL the page's "Load More" button calls, or nil if
// there is none. The page may name any host, so only the site's own is followed.
func (c *VCCCollector) eventsEndpoint(doc *goquery.Document) *url.URL {
	raw := doc.Find(".vcc-events[data-endpoint]").First().AttrOr("data-endpoint", "")
	page, err := url.Parse(c.url)
	if raw == "" || err != nil {
		return nil
	}
	endpoint, err := page.Parse(raw)
	if err != nil || (endpoint.Scheme != "https" && endpoint.Scheme != page.Scheme) ||
		strings.TrimPrefix(endpoint.Host, "www.") != strings.TrimPrefix(page.Host, "www.") {
		logger.Log.Warn("vcc events endpoint ignored: not on the events site", "endpoint", raw)
		return nil
	}
	return endpoint
}

// fetchEndpoint reads every page of the events endpoint, which returns the same
// event cards as the page, as HTML inside JSON.
func (c *VCCCollector) fetchEndpoint(ctx context.Context, endpoint *url.URL) ([]vccEvent, error) {
	var events []vccEvent
	for page, totalPages := 1, 1; page <= totalPages && page <= vccMaxPages; page++ {
		u := *endpoint
		q := u.Query()
		q.Set("per_page", strconv.Itoa(vccPageSize))
		q.Set("page", strconv.Itoa(page))
		u.RawQuery = q.Encode()

		body, err := c.fetch(ctx, u.String())
		if err != nil {
			return nil, err
		}
		var result struct {
			HTML       string `json:"html"`
			TotalPages int    `json:"total_pages"`
		}
		if err := json.Unmarshal(body, &result); err != nil {
			return nil, fmt.Errorf("parse VCC events response: %w", err)
		}
		doc, err := goquery.NewDocumentFromReader(strings.NewReader(result.HTML))
		if err != nil {
			return nil, fmt.Errorf("parse VCC events HTML: %w", err)
		}
		events = append(events, c.parseEvents(doc, body, "application/json")...)
		totalPages = result.TotalPages
	}
	return events, nil
}

// parseEvents reads every event card in doc. The November 2026 redesign uses
// .vcc-event-card; the older markup is still read so that archived pages parse.
func (c *VCCCollector) parseEvents(doc *goquery.Document, raw []byte, rawType string) []vccEvent {
	var events []vccEvent
	doc.Find(".vcc-event-card").Each(func(_ int, card *goquery.Selection) {
		title := normalizeSpace(card.Find(".vcc-event-card__title").First().Text())
		if title == "" {
			return
		}
		date, end := vccCardDates(card)
		events = append(events, vccEvent{
			title: title,
			date:  date,
			venue: normalizeSpace(card.Find(".vcc-event-card__location").First().Text()),
			link:  strings.TrimSpace(card.AttrOr("href", "")),
			end:   end,
		})
	})
	if len(events) == 0 {
		events = c.parseLegacyEvents(doc)
	}
	for i := range events {
		events[i].raw, events[i].rawType = raw, rawType
	}
	return events
}

// vccDayRangeRe matches the last day in a card's "25-28" day text.
var vccDayRangeRe = regexp.MustCompile(`^\s*\d{1,2}\s*[-–]\s*(\d{1,2})\s*$`)

// vccCardDates returns a card's dates as text, such as
// "2027-01-25 to 2027-01-28 (4 days)", and its last day.
func vccCardDates(card *goquery.Selection) (string, time.Time) {
	var days []time.Time
	card.Find("time[datetime]").Each(func(_ int, t *goquery.Selection) {
		if d, err := time.Parse(time.DateOnly, t.AttrOr("datetime", "")); err == nil {
			days = append(days, d)
		}
	})
	if len(days) == 0 {
		return normalizeSpace(card.Find(".vcc-event-card__date").First().Text()), time.Time{}
	}
	start, end := days[0], days[len(days)-1]
	// A range within one month is a single <time> for its first day, with the
	// last day only in the text: "25-28".
	if m := vccDayRangeRe.FindStringSubmatch(card.Find(".vcc-event-card__days").First().Text()); m != nil && len(days) == 1 {
		if last, err := strconv.Atoi(m[1]); err == nil && last > start.Day() {
			end = start.AddDate(0, 0, last-start.Day())
		}
	}
	if !end.After(start) {
		return start.Format(time.DateOnly), start
	}
	n := int(end.Sub(start).Hours()/24) + 1
	return fmt.Sprintf("%s to %s (%d days)", start.Format(time.DateOnly), end.Format(time.DateOnly), n), end
}

// parseLegacyEvents reads the markup used before the November 2026 redesign,
// where each event was an <a class="event-item">, and the layouts before that.
func (c *VCCCollector) parseLegacyEvents(doc *goquery.Document) []vccEvent {
	var events []vccEvent
	doc.Find(".event-item, article, .event-card, .event, .listing-item, .views-row").Each(func(i int, sel *goquery.Selection) {
		s := sel.Find(".event-details h2, h2, h3, h4, .event-title, .title").First()
		title := strings.TrimSpace(s.Text())
		if title == "" || len(title) > 150 || len(title) < 5 {
			return
		}
		titleLower := strings.ToLower(title)
		if titleLower == "events" || strings.Contains(titleLower, "organize") || strings.Contains(titleLower, "attend") ||
			strings.Contains(titleLower, "news") || strings.Contains(titleLower, "about") || strings.Contains(titleLower, "contact") ||
			strings.Contains(titleLower, "career") || strings.Contains(titleLower, "privacy") || strings.Contains(titleLower, "term") {
			return
		}

		// Find metadata by looking inside the container. The .event-date
		// markup stacks day/month spans across lines, so collapse whitespace.
		dateStr := normalizeSpace(sel.Find(".event-date, .date, .time, .field--name-field-event-date").First().Text())
		category := strings.TrimSpace(sel.Find(".event-category, .category, .type, .field--name-field-event-category").First().Text())

		// The container itself may be the <a> (.event-item markup), so check
		// it before falling back to nested anchors.
		link := strings.TrimSpace(sel.AttrOr("href", ""))
		if link == "" {
			link, _ = s.Attr("href")
		}
		if link == "" {
			link, _ = s.Find("a").First().Attr("href")
		}
		if link == "" {
			link, _ = sel.Find("a").First().Attr("href")
		}

		end, _ := vccEndDate(dateStr, c.now())
		events = append(events, vccEvent{title: title, category: category, date: dateStr, link: link, end: end})
	})
	return events
}

// toProjects drops irrelevant and finished events and converts the rest.
func (c *VCCCollector) toProjects(events []vccEvent) []collector.RawProject {
	var projects []collector.RawProject
	today := dateOnly(c.now())
	for _, ev := range events {
		if !c.isRelevant(ev.title, ev.category) {
			if c.Verbose {
				logger.Log.Debug("vcc skip irrelevant", "title", ev.title)
			}
			continue
		}
		// The listing keeps events for a while after they end.
		if !ev.end.IsZero() && ev.end.Before(today) {
			if c.Verbose {
				logger.Log.Debug("vcc skip past event", "title", ev.title, "date", ev.date)
			}
			continue
		}

		link := ev.link
		if link != "" && !strings.HasPrefix(link, "http") {
			link = "https://www.vancouverconventioncentre.com" + link
		}
		description := fmt.Sprintf("Category: %s | Date: %s", ev.category, ev.date)
		if ev.venue != "" {
			description += " | Venue: " + ev.venue
		}

		eventID := c.slugify(ev.title + " " + ev.date)
		projects = append(projects, collector.RawProject{
			Source:      c.Name(),
			ExternalID:  eventID,
			Title:       ev.title,
			Description: description,
			SourceURL:   link,
			RawData:     ev.raw,
			RawType:     ev.rawType,
			Hash:        fmt.Sprintf("%x", sha256.Sum256([]byte("vcc_events|"+eventID))),
		})
	}
	return projects
}

func (c *VCCCollector) isRelevant(title, category string) bool {
	title = strings.ToLower(title)
	category = strings.ToLower(category)

	keep := []string{"conference", "congress", "summit", "symposium", "trade show", "expo", "convention", "meeting", "forum"}
	drop := []string{"consumer show", "home show", "auto show", "art fair", "comedy", "concert", "wedding", "graduation", "public show"}

	for _, d := range drop {
		if strings.Contains(title, d) || strings.Contains(category, d) {
			return false
		}
	}

	for _, k := range keep {
		if strings.Contains(title, k) || strings.Contains(category, k) {
			return true
		}
	}

	// Everything kept here goes straight to AI scoring, so drop what is clearly
	// a public show, market or gala. Trade shows matched a keep word above.
	return !vccPublicEventRe.MatchString(title)
}

// vccPublicEventRe matches words that, without any keep word, mark events local
// visitors attend for the day: "BC Bike Show", "Circle Craft Holiday Market".
var vccPublicEventRe = regexp.MustCompile(`\b(show|festival|market|sale|gala|fair)\b`)

// vccDayMonthRe matches the "11 Jul" day/month pairs of the legacy .event-date markup.
var vccDayMonthRe = regexp.MustCompile(`(\d{1,2})\s+([A-Za-z]{3})`)

// vccEndDate returns the last date in a VCC date string such as "11 Jul › 15 Jul".
// The page omits the year, so it is the one that puts the date nearest to now.
func vccEndDate(dateStr string, now time.Time) (time.Time, bool) {
	m := vccDayMonthRe.FindAllStringSubmatch(dateStr, -1)
	if m == nil {
		return time.Time{}, false
	}
	last := m[len(m)-1]
	t, err := time.Parse("2 Jan 2006", fmt.Sprintf("%s %s %d", last[1], last[2], now.Year()))
	if err != nil {
		return time.Time{}, false
	}
	today := dateOnly(now)
	switch {
	case t.Before(today.AddDate(0, -6, 0)):
		t = t.AddDate(1, 0, 0)
	case t.After(today.AddDate(0, 6, 0)):
		t = t.AddDate(-1, 0, 0)
	}
	return t, true
}

func dateOnly(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// normalizeSpace collapses any run of whitespace (including newlines from
// stacked markup) into single spaces and trims the result.
func normalizeSpace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func (c *VCCCollector) slugify(s string) string {
	s = strings.ToLower(s)
	s = strings.ReplaceAll(s, " ", "-")
	// Simple slugify for now
	return s
}
