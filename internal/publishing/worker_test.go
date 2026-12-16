package publishing

import (
	"errors"
	"testing"
	"time"
)

func TestBackoffGrowsAndCaps(t *testing.T) {
	w := &Worker{BackoffBase: 2 * time.Second, BackoffCap: 30 * time.Second, Jitter: func() float64 { return 1 }}
	want := []time.Duration{2, 4, 8, 16, 30, 30}
	for i, d := range want {
		if got := w.backoff(i + 1); got != d*time.Second {
			t.Errorf("attempt %d: %v want %v", i+1, got, d*time.Second)
		}
	}
	w.Jitter = func() float64 { return 0 }
	if got := w.backoff(1); got != time.Second {
		t.Errorf("min jitter %v", got)
	}
}

func TestClassifyUnknownErrorIsAmbiguous(t *testing.T) {
	if c := classify(errors.New("boom")).Class; c != ClassAmbiguous {
		t.Fatalf("unclassified error must be ambiguous, got %v", c)
	}
	if c := classify(NewAdapterError(ClassTerminal, "x", "y")).Class; c != ClassTerminal {
		t.Fatal(c)
	}
}
