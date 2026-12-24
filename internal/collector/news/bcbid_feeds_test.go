package news

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alvindcastro/groupscout/internal/collector"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// bcbidLiveItem is an item as the feeds serve it: the HTML is escaped inside
// CDATA, the day has one digit, and pubDate ends with a space.
const bcbidLiveItem = `<item><title>Lift Station Upgrade %[1]s (City of Penticton)</title><link>http://www.civicinfo.bc.ca/bids?bidid=%[1]s</link><description><![CDATA[Request for Proposals&lt;br/&gt;Posting expires: Thursday, January 7, 2027.&lt;br&gt;Location: Penticton&lt;br&gt;&lt;br&gt;To post a bid or tender, please e-mail &lt;a href=&apos;mailto:bids@civicinfo.bc.ca&apos;&gt;bids@civicinfo.bc.ca&lt;/a&gt;.]]></description><pubDate>Tue, 8 Dec 2026 17:28:00 GMT </pubDate><guid>http://www.civicinfo.bc.ca/bids?bidid=%[1]s</guid></item>`

func bcbidFeed(id string) string {
	return `<?xml version="1.0"?><rss version="2.0"><channel>` + fmt.Sprintf(bcbidLiveItem, id) + `</channel></rss>`
}

// newBCBidSite serves n feeds, one bid each. statuses overrides the response of
// the nth request (from 1). Requests are recorded in order.
func newBCBidSite(t *testing.T, n int, statuses map[int]int) (*BCBidCollector, *[]string) {
	t.Helper()
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get("id")
		requests = append(requests, id)
		assert.Equal(t, bcbidUserAgent, r.UserAgent())
		if status := statuses[len(requests)]; status != 0 {
			w.WriteHeader(status)
			return
		}
		fmt.Fprint(w, bcbidFeed(id))
	}))
	t.Cleanup(server.Close)

	var urls []string
	for i := range n {
		urls = append(urls, fmt.Sprintf("%s/?id=%d", server.URL, i))
	}
	c := NewBCBidCollector(urls)
	c.burstPause = 0
	c.now = func() time.Time { return time.Unix(0, 0) }
	return c, &requests
}

func TestBCBidCollector_CadenceCoversEveryFeedEachWeek(t *testing.T) {
	c, requests := newBCBidSite(t, 7, nil)

	// Sunday, Tuesday and Thursday at 18:00 Pacific, in any week.
	for week := range 10 {
		*requests = nil
		sunday := time.Date(2026, 12, 28, 2, 0, 0, 0, time.UTC).AddDate(0, 0, 7*week)
		for _, days := range []int{0, 2, 4} {
			c.now = func() time.Time { return sunday.AddDate(0, 0, days) }
			before := len(*requests)
			projects, err := c.Collect(context.Background())
			require.NoError(t, err)
			assert.Len(t, projects, bcbidFeedsPerRun)
			assert.Len(t, (*requests)[before:], bcbidFeedsPerRun)
		}
		seen := map[string]bool{}
		for _, id := range *requests {
			seen[id] = true
		}
		assert.Len(t, seen, 7, "week %d read %v", week, *requests)
	}
}

func TestBCBidCollector_PausesBetweenPairs(t *testing.T) {
	c, _ := newBCBidSite(t, 4, nil)
	c.burstPause = 60 * time.Millisecond

	start := time.Now()
	_, err := c.Collect(context.Background())
	require.NoError(t, err)
	assert.GreaterOrEqual(t, time.Since(start), c.burstPause)

	c.burstPause = time.Hour
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	projects, err := c.Collect(ctx)
	assert.ErrorIs(t, err, context.DeadlineExceeded, "a cancelled run must not sit out the pause")
	assert.Len(t, projects, 2)
}

func TestBCBidCollector_StopsWhenRefused(t *testing.T) {
	c, requests := newBCBidSite(t, 7, map[int]int{3: http.StatusTooManyRequests})

	projects, err := c.Collect(context.Background())
	assert.Equal(t, []string{"0", "1", "2"}, *requests, "no more requests after a refusal")
	assert.Len(t, projects, 2, "bids read before the refusal are kept")

	var partial *collector.PartialError
	require.True(t, errors.As(err, &partial), "err = %v", err)
	assert.Equal(t, "2 of 4 feeds", partial.Summary())
	assert.ErrorIs(t, err, errBCBidBackOff)
}

func TestBCBidCollector_OtherErrorsSkipOneFeed(t *testing.T) {
	c, requests := newBCBidSite(t, 4, map[int]int{1: http.StatusInternalServerError})

	projects, err := c.Collect(context.Background())
	assert.Len(t, *requests, 4)
	assert.Len(t, projects, 3)

	var partial *collector.PartialError
	require.True(t, errors.As(err, &partial), "err = %v", err)
	assert.Equal(t, "1 of 4 feeds", partial.Summary())
}

func TestBCBidCollector_LiveItemFormat(t *testing.T) {
	projects, err := NewBCBidCollector(nil).parseRSS([]byte(bcbidFeed("11063")), "test")
	require.NoError(t, err)
	require.Len(t, projects, 1)

	assert.Equal(t, "Penticton, BC", projects[0].Location)
	assert.Contains(t, projects[0].Description, "Request for Proposals<br/>Posting expires: Thursday, January 7, 2027.<br>")
	assert.True(t, projects[0].IssuedAt.Equal(time.Date(2026, 12, 8, 17, 28, 0, 0, time.UTC)), "IssuedAt = %v", projects[0].IssuedAt)
}
