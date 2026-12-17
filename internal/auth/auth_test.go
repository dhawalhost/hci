package auth

import (
	"net/http/httptest"
	"strings"
	"testing"
)

const ws = "01J00000000000000000000A01"

func TestParseStaticTokens(t *testing.T) {
	good := "abcdefghijklmnop=" + ws + ":alice,qrstuvwxyz012345=" + ws + ":bot:agent"
	s, err := ParseStaticTokens(good)
	if err != nil || s.Len() != 2 {
		t.Fatalf("%v %d", err, s.Len())
	}
	for _, bad := range []string{"short=" + ws + ":a", "abcdefghijklmnop=notaulid:a", "abcdefghijklmnop=" + ws,
		"abcdefghijklmnop=" + ws + ":a:root", "abcdefghijklmnop"} {
		if _, err := ParseStaticTokens(bad); err == nil {
			t.Errorf("%q should fail", bad)
		}
	}
}

func TestAuthenticate(t *testing.T) {
	s, _ := ParseStaticTokens("abcdefghijklmnop=" + ws + ":alice")
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("Authorization", "Bearer abcdefghijklmnop")
	p, err := s.Authenticate(r)
	if err != nil || p.WorkspaceID.String() != ws || p.Actor.ID != "alice" || p.Actor.Type != "user" {
		t.Fatalf("%+v %v", p, err)
	}
	for _, h := range []string{"", "Bearer ", "Bearer nope", "Basic abcdefghijklmnop", "abcdefghijklmnop"} {
		r := httptest.NewRequest("GET", "/", nil)
		if h != "" {
			r.Header.Set("Authorization", h)
		}
		if _, err := s.Authenticate(r); err == nil {
			t.Errorf("%q must be rejected", h)
		}
	}
}

func TestAgentScopes(t *testing.T) {
	s, err := ParseStaticTokens("abcdefghijklmnop=" + ws + ":a:agent,qrstuvwxyz012345=" + ws + ":b:agent:read,ABCDEFGHIJKLMNOP=" + ws + ":c")
	if err != nil {
		t.Fatal(err)
	}
	for token, want := range map[string]string{"abcdefghijklmnop": "read draft request_publish", "qrstuvwxyz012345": "read", "ABCDEFGHIJKLMNOP": ""} {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		p, err := s.Authenticate(r)
		if err != nil || strings.Join(p.Scopes, " ") != want {
			t.Errorf("%s: %v %v", token, p.Scopes, err)
		}
	}
	for _, bad := range []string{"abcdefghijklmnop=" + ws + ":a:user:read", "abcdefghijklmnop=" + ws + ":a:agent:publish", "abcdefghijklmnop=" + ws + ":a:agent:"} {
		if _, err := ParseStaticTokens(bad); err == nil {
			t.Errorf("%q should fail", bad)
		}
	}
}
