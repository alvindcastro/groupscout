package config

import (
	"net/url"
	"strings"
	"testing"
)

// The news collector splits this setting on commas, so none may sit in a query.
func TestDefaultNewsRSSURLs(t *testing.T) {
	feeds := strings.Split(defaultNewsRSSURLs, ",")
	if len(feeds) != 3 {
		t.Fatalf("got %d feeds, want 3", len(feeds))
	}
	for _, feed := range feeds {
		u, err := url.Parse(feed)
		if err != nil {
			t.Fatal(err)
		}
		if q := u.Query().Get("q"); u.Host != "news.google.com" || !strings.HasSuffix(q, " when:60d") {
			t.Errorf("host %q, query %q; want a Google News search limited to 60 days", u.Host, q)
		}
	}
}
