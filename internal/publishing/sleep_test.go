package publishing

import (
	"context"
	"testing"
	"time"
)

type dueStore struct {
	Store
	due   time.Time
	found bool
}

func (d dueStore) NextDue(context.Context) (time.Time, bool, error) { return d.due, d.found, nil }

func TestSleepForShortensToNextDue(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	w := &Worker{Clock: func() time.Time { return now }}
	poll := 15 * time.Minute

	w.Store = dueStore{found: false}
	if got := w.sleepFor(context.Background(), poll); got != poll {
		t.Fatalf("nothing due: got %v, want the poll interval", got)
	}
	w.Store = dueStore{due: now.Add(2 * time.Minute), found: true}
	if got := w.sleepFor(context.Background(), poll); got < 2*time.Minute || got > 3*time.Minute {
		t.Fatalf("due in 2m: got %v", got)
	}
	w.Store = dueStore{due: now.Add(-time.Hour), found: true}
	if got := w.sleepFor(context.Background(), poll); got > time.Second {
		t.Fatalf("overdue: got %v, want about now", got)
	}
	w.Store = dueStore{due: now.Add(time.Hour), found: true}
	if got := w.sleepFor(context.Background(), poll); got != poll {
		t.Fatalf("due later than poll: got %v", got)
	}
}
