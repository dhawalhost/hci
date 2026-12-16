package identity

import (
	"math/rand"
	"strings"
	"testing"
	"time"
)

func TestParseStrict(t *testing.T) {
	good := "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	id, err := Parse(good)
	if err != nil || id.String() != good {
		t.Fatalf("round trip: %v %s", err, id)
	}
	lower, err := Parse(strings.ToLower(good))
	if err != nil || lower != id || lower.String() != good {
		t.Fatalf("lowercase must normalise to uppercase: %v %s", err, lower)
	}
	for _, bad := range []string{"", good[:25], good + "A", "01ARZ3NDEKTSV4RRFFQ69G5FAU", // U invalid
		"81ARZ3NDEKTSV4RRFFQ69G5FAV", // overflow
		" 1ARZ3NDEKTSV4RRFFQ69G5FAV"} {
		if _, err := Parse(bad); err == nil {
			t.Errorf("Parse(%q) should fail", bad)
		}
	}
}

func TestTextRoundTrip(t *testing.T) {
	g := NewGenerator(func() time.Time { return time.Unix(1700000000, 0) }, rand.New(rand.NewSource(7)))
	id := g.New()
	b, _ := id.MarshalText()
	var back ID
	if err := back.UnmarshalText(b); err != nil || back != id {
		t.Fatalf("text round trip failed: %v", err)
	}
}

func TestGeneratorDeterministicAndMonotonic(t *testing.T) {
	clock := func() time.Time { return time.UnixMilli(1700000000123) }
	a := NewGenerator(clock, rand.New(rand.NewSource(42)))
	b := NewGenerator(clock, rand.New(rand.NewSource(42)))
	var prev ID
	for i := 0; i < 100; i++ {
		x, y := a.New(), b.New()
		if x != y {
			t.Fatalf("same clock+entropy must give same IDs at step %d", i)
		}
		if i > 0 && x.String() <= prev.String() {
			t.Fatalf("not monotonic within a millisecond: %s <= %s", x, prev)
		}
		prev = x
	}
	if got := prev.Time().UnixMilli(); got != 1700000000123 {
		t.Fatalf("embedded time = %d", got)
	}
}

func TestGeneratorConcurrentUnique(t *testing.T) {
	g := NewSystemGenerator()
	const n = 200
	ch := make(chan ID, n*4)
	done := make(chan struct{})
	for w := 0; w < 4; w++ {
		go func() {
			for i := 0; i < n; i++ {
				ch <- g.New()
			}
			done <- struct{}{}
		}()
	}
	for w := 0; w < 4; w++ {
		<-done
	}
	close(ch)
	seen := map[ID]bool{}
	for id := range ch {
		if seen[id] {
			t.Fatalf("duplicate id %s", id)
		}
		seen[id] = true
	}
}
