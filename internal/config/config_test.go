package config

import "testing"

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestLoadDefaultsAndRequired(t *testing.T) {
	if _, err := Load(env(nil)); err == nil {
		t.Fatal("database url must be required")
	}
	c, err := Load(env(map[string]string{"HCI_DATABASE_URL": "postgres://x"}))
	if err != nil || c.HTTPAddr != ":8080" || c.MaxBodyBytes != 4<<20 || c.LogFormat != "json" {
		t.Fatalf("%+v %v", c, err)
	}
}

func TestLoadRejectsBadValues(t *testing.T) {
	base := map[string]string{"HCI_DATABASE_URL": "postgres://x"}
	for k, v := range map[string]string{"HCI_MAX_BODY_BYTES": "-1", "HCI_LOG_FORMAT": "xml", "HCI_SHUTDOWN_TIMEOUT": "soon"} {
		m := map[string]string{}
		for a, b := range base {
			m[a] = b
		}
		m[k] = v
		if _, err := Load(env(m)); err == nil {
			t.Errorf("%s=%s should fail", k, v)
		}
	}
}
