package version

import "testing"

func TestStringStartsWithVersion(t *testing.T) {
	old := Version
	t.Cleanup(func() { Version = old })
	Version = "v0.9.9"
	if got := String(); len(got) < len("v0.9.9") || got[:6] != "v0.9.9" {
		t.Fatalf("%q", got)
	}
}
