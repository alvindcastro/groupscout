package news

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alvindcastro/groupscout/internal/collector"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var storiesNow = time.Date(2026, 12, 24, 2, 0, 0, 0, time.UTC)

func article(daysAgo int, title string) collector.RawProject {
	return collector.RawProject{Title: title, IssuedAt: storiesNow.AddDate(0, 0, -daysAgo)}
}

func recentTitles(articles ...collector.RawProject) []string {
	c := NewNewsCollector("")
	c.now = func() time.Time { return storiesNow }
	var titles []string
	for _, p := range c.recentStories(articles) {
		titles = append(titles, p.Title)
	}
	return titles
}

func TestRecentStories_DropsOldArticles(t *testing.T) {
	got := recentTitles(
		article(2500, "Pattullo Bridge replacement contract awarded - constructconnect.com"),
		article(31, "Port expansion begins - Delta Optimist"),
		article(30, "Warehouse construction starts on Mitchell Island - Richmond News"),
		article(0, "New hangar project at YVR - Richmond News"),
	)
	assert.Equal(t, []string{
		"Warehouse construction starts on Mitchell Island - Richmond News",
		"New hangar project at YVR - Richmond News",
	}, got)
}

func TestRecentStories_KeepsUndatedArticles(t *testing.T) {
	undated := collector.RawProject{Title: "Warehouse construction starts - Richmond News"}
	assert.Equal(t, []string{undated.Title}, recentTitles(undated))
}

func TestRecentStories_OneArticlePerStory(t *testing.T) {
	first := article(6, "B.C. Government cancels tunnel, commits to new Fraser River bridge - CityNews Vancouver")
	repeats := []collector.RawProject{
		article(5, "BREAKING: B.C. cancels tunnel, commits to new Fraser River bridge - ReNew Canada"),
		article(2, "BC Cancels Fraser River Tunnel Project, Moves Ahead With Bridge - Tunnel Business Magazine"),
		article(2, "B.C. cancels tunnel for new Fraser River bridge - REMI Network"),
	}
	other := article(1, "New all-suite hotel opens in Richmond - Richmond News")

	// Whatever the feed order, the first report stands for the story, so the
	// lead does not change from run to run.
	assert.Equal(t, []string{first.Title, other.Title}, recentTitles(repeats[0], other, repeats[1], first, repeats[2]))
}

func TestRecentStories_OldStoryStaysOld(t *testing.T) {
	assert.Empty(t, recentTitles(
		article(45, "Contractor chosen for Roberts Bank wharf - Delta Optimist"),
		article(3, "Contractor chosen for Roberts Bank wharf - Yahoo News Canada"),
	))
}

func TestSameStory(t *testing.T) {
	tests := []struct {
		a, b string
		want bool
	}{
		{"Richmond warehouse opens - A", "Richmond warehouse opens - B", true},
		{"Richmond hotel construction starts - A", "Richmond warehouse construction starts on Mitchell Island - A", false},
		{"Broadway Subway station construction - A", "Surrey Langley SkyTrain station construction - A", false},
		{"Massey Tunnel replacement contract awarded - A", "Pattullo Bridge replacement contract awarded - A", false},
		{"Richmond hotel construction starts - A", "Hotel opens in Richmond - B", false},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, parseHeadline(tt.a).sameStory(parseHeadline(tt.b)), "%q / %q", tt.a, tt.b)
	}
}

func TestNewsCollector_Collect_FiltersByAge(t *testing.T) {
	item := func(title string, published time.Time) string {
		return fmt.Sprintf(`<item><title>%s</title><link>https://example.com/%s</link><guid>%s</guid><pubDate>%s</pubDate></item>`,
			title, published.Format("20060102"), title, published.Format(time.RFC1123))
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<?xml version="1.0"?><rss version="2.0"><channel>`,
			item("Pattullo Bridge construction contract signed", time.Date(2020, 2, 4, 0, 0, 0, 0, time.UTC)),
			item("Warehouse construction starts in Richmond", time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)),
			`</channel></rss>`)
	}))
	defer server.Close()

	c := NewNewsCollector(server.URL)
	c.now = func() time.Time { return storiesNow }
	projects, err := c.Collect(context.Background())
	require.NoError(t, err)
	require.Len(t, projects, 1)
	assert.Equal(t, "Warehouse construction starts in Richmond", projects[0].Title)
}
