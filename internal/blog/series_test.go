package blog

import (
	"testing"
	"time"
)

func TestSeriesLeadAndTopics(t *testing.T) {
	at := func(day int) time.Time { return time.Date(2026, 1, day, 0, 0, 0, 0, time.UTC) }
	posts := []Post{ // newest first
		{Slug: "three", Published: at(3), Tags: []string{"go", "series: Queues"}},
		{Slug: "two", Published: at(2), Tags: []string{"featured", "go"}},
		{Slug: "one", Published: at(1), Tags: []string{"series: Queues"}},
	}
	s := inSeries(posts[0], posts)
	if s == nil || s.Name != "Queues" || s.Part != 2 || s.Posts[0].Slug != "one" {
		t.Fatalf("series: %+v", s)
	}
	if inSeries(posts[1], posts) != nil {
		t.Error("a post outside a series is in one")
	}
	if got := topics(posts); len(got) != 1 || got[0] != "go" {
		t.Errorf("topics: %v", got)
	}
	if got := lead(posts); got[0].Slug != "two" || got[1].Slug != "three" || got[2].Slug != "one" || posts[0].Slug != "three" {
		t.Errorf("lead: %v", got)
	}
	if older, newer := neighbours(posts[1], posts); older.Slug != "one" || newer.Slug != "three" {
		t.Error("neighbours")
	}
}
