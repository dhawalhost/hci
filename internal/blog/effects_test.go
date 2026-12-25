package blog

import (
	"testing"
	"time"
)

func TestEffectSeason(t *testing.T) {
	for day, want := range map[string]bool{"11-30": false, "12-01": true, "12-31": true, "01-01": true, "01-06": true, "01-07": false, "07-01": false} {
		now, err := time.Parse("2006-01-02 15:04", "2027-"+day+" 23:59")
		if err != nil {
			t.Fatal(err)
		}
		if got := (EffectChoice{Key: "snow"}).Now(now) != nil; got != want {
			t.Errorf("%s: %v", day, got)
		}
		if (EffectChoice{Key: "snow", Always: true}).Now(now) == nil || (EffectChoice{Always: true}).Now(now) != nil {
			t.Errorf("%s: always, or none chosen", day)
		}
	}
	if (EffectChoice{Key: "rain"}).check() == nil {
		t.Error("an effect that does not exist")
	}
}
