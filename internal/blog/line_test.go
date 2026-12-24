package blog

import (
	"strings"
	"testing"
)

func TestStopsMakeOneLine(t *testing.T) {
	posts := []Post{{Tags: []string{"go"}}, {Tags: []string{"ai", "go", "series: X"}}, {}, {Tags: []string{"other"}}}
	names := []string{"go", "ai", "b", "c", "d", "e", "f"}
	got := stops(posts, names)
	for i, s := range got {
		if len(s.Strands) != maxStrands+1 || s.Strands[0].Class != "main" || s.Strands[0].X != s.X {
			t.Fatalf("stop %d: %+v", i, s)
		}
		for k, st := range s.Strands {
			if s.Last != (st.On == "") {
				t.Errorf("stop %d strand %d: last %v but path %q", i, k, s.Last, st.On)
			}
			// Each piece must start and end where its neighbours are.
			if !s.Last && (!strings.HasPrefix(st.On, "M"+st.X+" 0") || !strings.HasSuffix(st.On, got[i+1].Strands[k].X+" 100")) {
				t.Errorf("stop %d strand %d does not meet the next: %q", i, k, st.On)
			}
		}
	}
	for _, c := range []struct {
		posts  []Post
		topics []string
		want   int
	}{{nil, nil, 5}, {posts[2:3], nil, 1}, {posts[:1], names[:1], 2}, {posts, names, 6}} {
		if n := len(arrive(c.posts, c.topics)); n != c.want {
			t.Errorf("arrive(%d posts, %d topics): %d strands, want %d", len(c.posts), len(c.topics), n, c.want)
		}
	}
	if len(stops(nil, nil)) != 0 || len(firstStops(make([]Post, 99))) != lineStops {
		t.Error("empty or long lists")
	}
}
