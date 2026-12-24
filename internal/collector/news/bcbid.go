package news

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/alvindcastro/groupscout/internal/collector"
	"github.com/alvindcastro/groupscout/internal/logger"
)

// bcbidLocationRe pulls the municipality out of a CivicInfo BC item description,
// "Request for Proposals<br/>Posting expires: ...<br>Location: Vernon<br>...".
var bcbidLocationRe = regexp.MustCompile(`(?i)Location:\s*([^<\n]+)`)

// bcbidClient bounds each feed request; http.DefaultClient has no timeout.
var bcbidClient = &http.Client{Timeout: 30 * time.Second}

const bcbidUserAgent = "groupscout-leadgen/1.0 (hotel group sales intelligence)"

// CivicInfo BC answers two feed requests and then meets the next one within
// about a minute with a Cloudflare challenge (HTTP 429), however the requests
// are spaced. So a run reads two feeds, pauses, and reads two more. Bids stay
// listed for weeks, so rotating through the feeds from run to run misses little.
const (
	bcbidFeedsPerRun = 4
	bcbidBurst       = 2
	bcbidBurstPause  = 90 * time.Second
)

// errBCBidBackOff means the site refused a request and wants no more for now.
var errBCBidBackOff = errors.New("site is limiting requests")

// BCBidCollector processes award notices from BC Bid and aggregators like CivicInfo BC.
type BCBidCollector struct {
	Verbose bool
	RSSURLs []string

	burstPause time.Duration
	now        func() time.Time
}

// NewBCBidCollector returns a new BCBidCollector.
func NewBCBidCollector(rssURLs []string) *BCBidCollector {
	return &BCBidCollector{
		RSSURLs:    rssURLs,
		burstPause: bcbidBurstPause,
		now:        time.Now,
	}
}

// Name satisfies the collector.Collector interface.
func (b *BCBidCollector) Name() string { return "bcbid" }

// feedsForRun picks the feeds to read now. The starting feed moves on by one a
// day, so runs up to bcbidFeedsPerRun days apart leave no feed out.
func (b *BCBidCollector) feedsForRun() []string {
	var urls []string
	for _, u := range b.RSSURLs {
		if u = strings.TrimSpace(u); u != "" {
			urls = append(urls, u)
		}
	}
	if len(urls) <= bcbidFeedsPerRun {
		return urls
	}
	start := int(b.now().Unix()/86400) % len(urls)
	return append(urls[start:len(urls):len(urls)], urls[:start]...)[:bcbidFeedsPerRun]
}

// Collect satisfies the collector.Collector interface. It returns a
// *collector.PartialError along with the projects when some feeds were unread.
func (b *BCBidCollector) Collect(ctx context.Context) ([]collector.RawProject, error) {
	var allProjects []collector.RawProject
	seen := make(map[string]bool)

	// 1. Check for automated RSS feeds if enabled
	feeds := b.feedsForRun()
	var unread int
	var firstErr error
	for i, url := range feeds {
		if i > 0 && i%bcbidBurst == 0 {
			select {
			case <-ctx.Done():
				return allProjects, ctx.Err()
			case <-time.After(b.burstPause):
			}
		}
		if b.Verbose {
			logger.Log.Info("fetching bcbid RSS", "url", url)
		}
		projects, err := b.fetchRSS(ctx, url)
		if err != nil {
			logger.Log.Warn("failed to fetch bcbid RSS", "url", url, "error", err)
			if firstErr == nil {
				firstErr = err
			}
			if errors.Is(err, errBCBidBackOff) {
				unread += len(feeds) - i // leave the rest for a later run
				break
			}
			unread++
			continue
		}
		// A tender is often listed under several categories; keep the first copy.
		for _, p := range projects {
			if !seen[p.Hash] {
				seen[p.Hash] = true
				allProjects = append(allProjects, p)
			}
		}
	}

	// 2. Check for manual raw input in the context (legacy/override support)
	raw, ok := ctx.Value("bcbid_raw_input").(string)
	if ok && raw != "" {
		if b.Verbose {
			logger.Log.Info("processing manual bcbid raw input")
		}
		manualProjects, err := b.processRaw(raw)
		if err != nil {
			logger.Log.Error("failed to process manual bcbid input", "error", err)
		} else {
			allProjects = append(allProjects, manualProjects...)
		}
	}

	if len(allProjects) == 0 && b.Verbose {
		logger.Log.Info("no bcbid projects collected")
	}

	if unread > 0 {
		return allProjects, &collector.PartialError{Unread: unread, Total: len(feeds), Unit: "feeds", Err: firstErr}
	}
	return allProjects, nil
}

func (b *BCBidCollector) fetchRSS(ctx context.Context, url string) ([]collector.RawProject, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", bcbidUserAgent)

	resp, err := bcbidClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusTooManyRequests, http.StatusForbidden, http.StatusServiceUnavailable:
		return nil, fmt.Errorf("%w: %s", errBCBidBackOff, resp.Status)
	default:
		return nil, fmt.Errorf("bad status: %s", resp.Status)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	return b.parseRSS(body, url)
}

type rssFeed struct {
	XMLName xml.Name `xml:"rss"`
	Channel struct {
		Items []rssItem `xml:"item"`
	} `xml:"channel"`
}

type rssItem struct {
	Title       string `xml:"title"`
	Link        string `xml:"link"`
	Description string `xml:"description"`
	PubDate     string `xml:"pubDate"`
	Guid        string `xml:"guid"`
}

func (b *BCBidCollector) parseRSS(data []byte, sourceURL string) ([]collector.RawProject, error) {
	var feed rssFeed
	if err := xml.Unmarshal(data, &feed); err != nil {
		return nil, err
	}

	var projects []collector.RawProject
	for _, item := range feed.Channel.Items {
		id := item.Guid
		if id == "" {
			id = item.Link
		}

		// CivicInfo RSS descriptions contain HTML; keep it for the Enricher.
		// The live feeds escape it a second time inside CDATA ("&lt;br&gt;").
		desc := html.UnescapeString(item.Description)
		var location string
		if m := bcbidLocationRe.FindStringSubmatch(desc); m != nil {
			location = strings.TrimSpace(m[1]) + ", BC"
		}

		itemData, _ := xml.Marshal(item)
		projects = append(projects, collector.RawProject{
			Source:      "bcbid",
			ExternalID:  id,
			Title:       item.Title,
			Location:    location,
			Description: desc,
			IssuedAt:    b.parseDate(item.PubDate),
			SourceURL:   item.Link,
			Hash:        b.hashRaw(fmt.Sprintf("%s|%s|%s", id, item.Title, item.Link)),
			RawData:     itemData,
			RawType:     "application/rss+xml",
		})
	}
	return projects, nil
}

func (b *BCBidCollector) processRaw(raw string) ([]collector.RawProject, error) {
	if strings.HasPrefix(strings.TrimSpace(raw), "<") {
		// It's HTML. Wrap it in a single collector.RawProject for the Enricher to handle.
		return []collector.RawProject{
			{
				Source:      "bcbid",
				ExternalID:  fmt.Sprintf("html-%d", time.Now().Unix()),
				Title:       "BC Bid Award Notice (HTML)",
				Description: "Raw HTML award notice from BC Bid portal.",
				IssuedAt:    time.Now(),
				RawData:     []byte(raw),
				RawType:     "text/html",
				Hash:        b.hashRaw(raw),
			},
		}, nil
	}

	// Attempt to parse as JSON
	var awards []map[string]any
	if err := json.Unmarshal([]byte(raw), &awards); err != nil {
		// Try as single object
		var single map[string]any
		if err2 := json.Unmarshal([]byte(raw), &single); err2 == nil {
			awards = []map[string]any{single}
		} else {
			return nil, fmt.Errorf("failed to parse input as JSON or HTML: %w", err)
		}
	}

	var projects []collector.RawProject
	for _, a := range awards {
		p := b.mapToRawProject(a)
		if p.ExternalID == "" {
			continue
		}
		p.Hash = b.hashRaw(fmt.Sprintf("%s|%s|%s", p.ExternalID, p.Title, p.SourceURL))
		// For JSON inputs, we re-marshal the individual award record as the raw data
		p.RawData, _ = json.Marshal(a)
		p.RawType = "application/json"
		projects = append(projects, p)
	}

	return projects, nil
}

func (b *BCBidCollector) mapToRawProject(m map[string]any) collector.RawProject {
	getString := func(k string) string {
		if v, ok := m[k].(string); ok {
			return v
		}
		return ""
	}

	id := getString("opportunity_id")
	if id == "" {
		id = getString("id")
	}

	title := getString("title")
	if title == "" {
		title = getString("description")
	}

	return collector.RawProject{
		Source:      "bcbid",
		ExternalID:  id,
		Title:       title,
		Location:    getString("location"),
		Value:       b.parseValue(m["value"]),
		Description: getString("description"),
		IssuedAt:    b.parseDate(getString("award_date")),
		SourceURL:   getString("url"),
	}
}

func (b *BCBidCollector) parseValue(v any) int64 {
	switch val := v.(type) {
	case float64:
		return int64(val)
	case int64:
		return val
	case string:
		// Basic numeric cleanup
		s := strings.ReplaceAll(val, ",", "")
		s = strings.ReplaceAll(s, "$", "")
		if dot := strings.Index(s, "."); dot != -1 {
			s = s[:dot]
		}
		var n int64
		fmt.Sscanf(s, "%d", &n)
		return n
	}
	return 0
}

func (b *BCBidCollector) parseDate(s string) time.Time {
	s = strings.TrimSpace(s) // CivicInfo's pubDate ends with a space
	if s == "" {
		return time.Now()
	}
	// Try common formats; the fourth is RFC 1123 with a one-digit day, "Tue, 8 Dec 2026".
	formats := []string{"2006-01-02", "Jan 02, 2006", "01/02/2006", "Mon, 2 Jan 2006 15:04:05 MST", time.RFC1123, time.RFC1123Z, time.RFC822, time.RFC822Z}
	for _, f := range formats {
		if t, err := time.Parse(f, s); err == nil {
			return t
		}
	}
	return time.Now()
}

func (b *BCBidCollector) hashRaw(s string) string {
	h := sha256.Sum256([]byte("bcbid|" + s))
	return fmt.Sprintf("%x", h)
}
