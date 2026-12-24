package events

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alvindcastro/groupscout/internal/collector"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These cards copy the vancouverconventioncentre.com/events markup of December
// 2026 (images and icons removed), after the redesign that dropped .event-item.
const (
	vccChristmasCard = `<li class="vcc-events__item">
		<a class="vcc-event-card vcc-event-card--primary vcc-event-card--ocean" href="https://vancouverconventioncentre.com/events/vancouver-christmas-market/">
			<div class="vcc-event-card__body">
				<span class="vcc-event-card__date vcc-event-card__date--span"><time class="vcc-event-card__date-part" datetime="2026-11-16"><span class="vcc-event-card__month">Nov</span><span class="vcc-event-card__days">16</span></time><span class="screen-reader-text"> to </span><time class="vcc-event-card__date-part" datetime="2026-12-24"><span class="vcc-event-card__month">Dec</span><span class="vcc-event-card__days">24</span></time></span>
				<div class="vcc-event-card__text">
					<h3 class="vcc-event-card__title">Vancouver Christmas Market</h3>
					<p class="vcc-event-card__location"><span>Jack Poole Plaza</span></p>
				</div>
			</div>
		</a></li>`
	vccRoundupCard = `<li class="vcc-events__item">
		<a class="vcc-event-card vcc-event-card--secondary" href="https://vancouverconventioncentre.com/events/ame-roundup-conference-2027/">
			<div class="vcc-event-card__body">
				<time class="vcc-event-card__date" datetime="2027-01-25"><span class="vcc-event-card__month">Jan</span><span class="vcc-event-card__days">25-28</span></time>
				<div class="vcc-event-card__text">
					<h3 class="vcc-event-card__title">AME Roundup Conference 2027</h3>
					<p class="vcc-event-card__location"><span>East Building</span></p>
				</div>
			</div>
		</a></li>`
	vccTabooCard = `<li class="vcc-events__item">
		<a class="vcc-event-card vcc-event-card--secondary" href="https://vancouverconventioncentre.com/events/taboo-the-sexual-wellness-lifestyle-expo/">
			<div class="vcc-event-card__body">
				<time class="vcc-event-card__date" datetime="2027-02-05"><span class="vcc-event-card__month">Feb</span><span class="vcc-event-card__days">5</span></time>
				<div class="vcc-event-card__text">
					<h3 class="vcc-event-card__title">TABOO &#8211; The Sexual Wellness &#038; Lifestyle Expo</h3>
				</div>
			</div>
		</a></li>`
)

// vccLongCard has the Christmas market's cross-month dates under a title the
// relevance filter keeps.
var vccLongCard = strings.ReplaceAll(vccChristmasCard, "Vancouver Christmas Market", "Winter Science Congress")

func vccPage(endpoint, cards string) string {
	return fmt.Sprintf(`<html><body><section class="vcc-block vcc-events" data-endpoint="%s" data-per-page="12"><ul class="vcc-events__items">%s</ul></section></body></html>`, endpoint, cards)
}

// newVCCSite serves the events page and its endpoint; endpointPages holds the
// cards of each endpoint page, and nil makes the endpoint fail.
func newVCCSite(t *testing.T, pageCards string, endpointPages []string) (*VCCCollector, *[]string) {
	t.Helper()
	var requests []string
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	mux.HandleFunc("/events", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, vccPage(server.URL+"/wp-json/vcc/v1/events", pageCards))
	})
	mux.HandleFunc("/wp-json/vcc/v1/events", func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.URL.RawQuery)
		if endpointPages == nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		var page int
		fmt.Sscan(r.URL.Query().Get("page"), &page)
		json.NewEncoder(w).Encode(map[string]any{"html": endpointPages[page-1], "page": page, "total_pages": len(endpointPages)})
	})
	c := NewVCCCollector(server.URL + "/events")
	c.now = func() time.Time { return time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC) }
	return c, &requests
}

func TestVCCCollector_ReadsEveryEndpointPage(t *testing.T) {
	c, requests := newVCCSite(t, vccLongCard, []string{vccLongCard + vccRoundupCard, vccTabooCard})

	projects, err := c.Collect(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []string{"page=1&per_page=48", "page=2&per_page=48"}, *requests)
	require.Len(t, projects, 2, "the finished congress must be dropped")

	roundup := projects[0]
	assert.Equal(t, "AME Roundup Conference 2027", roundup.Title)
	assert.Equal(t, "Category:  | Date: 2027-01-25 to 2027-01-28 (4 days) | Venue: East Building", roundup.Description)
	assert.Equal(t, "https://vancouverconventioncentre.com/events/ame-roundup-conference-2027/", roundup.SourceURL)
	assert.Equal(t, "application/json", roundup.RawType)
	assert.True(t, json.Valid(roundup.RawData), "the audit copy must be the endpoint response")

	assert.Equal(t, "TABOO – The Sexual Wellness & Lifestyle Expo", projects[1].Title)
	assert.Equal(t, "Category:  | Date: 2027-02-05", projects[1].Description)
	assert.NotEqual(t, roundup.Hash, projects[1].Hash)
}

// The site writes a range that crosses months differently from one within a month.
func TestVCCCollector_KeepsEventsInProgress(t *testing.T) {
	c, _ := newVCCSite(t, "", []string{vccLongCard + vccRoundupCard})

	c.now = func() time.Time { return time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC) }
	projects, err := c.Collect(context.Background())
	require.NoError(t, err)
	require.Len(t, projects, 2)
	assert.Equal(t, "Category:  | Date: 2026-11-16 to 2026-12-24 (39 days) | Venue: Jack Poole Plaza", projects[0].Description)

	c.now = func() time.Time { return time.Date(2027, 1, 28, 9, 0, 0, 0, time.UTC) }
	projects, err = c.Collect(context.Background())
	require.NoError(t, err)
	require.Len(t, projects, 1, "the conference runs to 28 January")

	c.now = func() time.Time { return time.Date(2027, 1, 29, 9, 0, 0, 0, time.UTC) }
	projects, err = c.Collect(context.Background())
	require.NoError(t, err)
	assert.Empty(t, projects)
}

func TestVCCCollector_EndpointFailureFallsBackToPage(t *testing.T) {
	viaEndpoint, _ := newVCCSite(t, vccRoundupCard, []string{vccRoundupCard})
	want, err := viaEndpoint.Collect(context.Background())
	require.NoError(t, err)

	viaPage, requests := newVCCSite(t, vccRoundupCard, nil)
	got, err := viaPage.Collect(context.Background())
	require.NoError(t, err)
	assert.Len(t, *requests, 1)
	require.Len(t, got, 1)
	assert.Equal(t, "text/html", got[0].RawType)
	assert.Equal(t, want[0].Hash, got[0].Hash, "both routes must give an event the same dedup hash")
}

func TestVCCCollector_IgnoresEndpointOnAnotherHost(t *testing.T) {
	var called bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true }))
	defer other.Close()
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, vccPage(other.URL+"/events", vccRoundupCard))
	}))
	defer site.Close()

	c := NewVCCCollector(site.URL)
	c.now = func() time.Time { return time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC) }
	projects, err := c.Collect(context.Background())
	require.NoError(t, err)
	assert.Len(t, projects, 1)
	assert.False(t, called, "the collector must not follow an endpoint on another host")
}

func TestVCCCollector_NoEventCardsIsSourceDrift(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, strings.ReplaceAll(vccPage("", vccRoundupCard), "vcc-event-card", "new-design-card"))
	}))
	defer server.Close()

	_, err := NewVCCCollector(server.URL).Collect(context.Background())
	var drift *collector.SourceDriftError
	require.ErrorAs(t, err, &drift)
	assert.Equal(t, "no event cards found", drift.Reason)
	assert.Contains(t, err.Error(), "no event cards found")
}
