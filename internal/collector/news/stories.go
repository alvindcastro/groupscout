package news

import (
	"regexp"
	"sort"
	"strings"

	"github.com/alvindcastro/groupscout/internal/collector"
)

// recentStories reduces articles to one per story and drops stories older than
// MaxAge.
//
// The oldest article stands for its story. A newer one would change from run to
// run, and each change would look like a new lead. For the same reason old
// articles are dropped only after matching: a story first reported before the
// cutoff is old news even when somebody wrote about it again yesterday.
func (c *NewsCollector) recentStories(articles []collector.RawProject) []collector.RawProject {
	cutoff := c.now().Add(-c.MaxAge)

	sorted := append([]collector.RawProject(nil), articles...)
	sort.SliceStable(sorted, func(i, j int) bool {
		a, b := sorted[i].IssuedAt, sorted[j].IssuedAt
		if a.IsZero() || b.IsZero() {
			return !a.IsZero() && b.IsZero() // undated articles last
		}
		return a.Before(b)
	})

	var stories []headline
	var recent []collector.RawProject
next:
	for _, p := range sorted {
		h := parseHeadline(p.Title)
		for _, s := range stories {
			if h.sameStory(s) {
				continue next
			}
		}
		stories = append(stories, h)
		if p.IssuedAt.IsZero() || !p.IssuedAt.Before(cutoff) {
			recent = append(recent, p)
		}
	}
	return recent
}

// headline is a title reduced to what identifies its story.
type headline struct {
	text  string          // without the " - Publisher" suffix Google News adds
	names map[string]bool // its words, without filler and generic construction words
}

var (
	headlineWordRe = regexp.MustCompile(`[a-z0-9$]+(?:[.'’-][a-z0-9]+)*`)

	// genericWords say nothing about which project a headline is about: without
	// this list, "Massey Tunnel replacement contract awarded" would match
	// "Pattullo Bridge replacement contract awarded".
	genericWords = wordSet(`
		a an and as at be by for from has in into is it its of on or over the to with will
		b.c bc british columbia canada canadian vancouver metro richmond lower mainland city province
		new project projects work works plan plans million billion
		construction contract contracts contractor award awards awarded replacement expansion
		development infrastructure building build builds built
		start starts started begin begins open opens opened complete completed approved`)
)

func wordSet(words string) map[string]bool {
	set := make(map[string]bool)
	for _, w := range strings.Fields(words) {
		set[w] = true
	}
	return set
}

func parseHeadline(title string) headline {
	if i := strings.LastIndex(title, " - "); i > 0 {
		title = title[:i]
	}
	h := headline{text: strings.ToLower(strings.TrimSpace(title)), names: make(map[string]bool)}
	for _, w := range headlineWordRe.FindAllString(h.text, -1) {
		if !genericWords[w] {
			h.names[w] = true
		}
	}
	return h
}

// sameStory reports whether two headlines are about the same story: they are
// identical, or they share at least three identifying words that make up most of
// the shorter one. When in doubt it says no, because a repeat costs less than a
// lost lead.
func (h headline) sameStory(other headline) bool {
	if h.text == other.text {
		return true
	}
	var shared int
	for w := range h.names {
		if other.names[w] {
			shared++
		}
	}
	return shared >= 3 && shared*10 >= min(len(h.names), len(other.names))*6
}
