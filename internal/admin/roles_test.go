package admin

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/dhawalhost/hci/internal/staff"
)

// A route misspelt in one of the lists would silently be for administrators
// only, or never reach the activity log.
func TestRoleAndLogListsNameRealRoutes(t *testing.T) {
	names, _ := filepath.Glob("*.go")
	real := map[string]bool{}
	for _, n := range names {
		if n == "roles.go" || regexp.MustCompile(`_test\.go$`).MatchString(n) {
			continue
		}
		src, err := os.ReadFile(n)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range regexp.MustCompile(`"((?:GET|POST) /[^"]*)"`).FindAllStringSubmatch(string(src), -1) {
			real[m[1]] = true
		}
	}
	for p := range needed {
		if !real[p] {
			t.Errorf("needed names %q, which is no route", p)
		}
	}
	for p, action := range deeds {
		if !real[p] {
			t.Errorf("deeds names %q, which is no route", p)
		}
		if did[action] == "" {
			t.Errorf("%s has no words", action)
		}
	}
	for _, p := range []string{"GET /subscribers", "GET /subscribers.csv", "GET /export.zip", "GET /connections", "GET /plugins", "POST /team", "GET /team", "GET /log",
		"POST /appearance/site", "POST /import", "POST /accounts", "GET /something-new"} {
		if needs(p) != staff.Administrator {
			t.Errorf("%s is open to %s", p, needs(p))
		}
	}
}
