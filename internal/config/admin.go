package config

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/dhawalhost/hci/internal/identity"
)

// Admin configures the editor.
type Admin struct {
	HTTPAddr      string
	DatabaseURL   string
	WorkspaceID   identity.ID
	BaseURL       string
	Issuer        string
	ClientID      string
	ClientSecret  string
	AllowedEmails []string
	SessionKey    string
	LogLevel      string
	LogFormat     string
}

// httpsOnly allows plain http only for this machine, for local trials.
func httpsOnly(name, v string) error {
	u, err := url.Parse(v)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		(u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1"))) {
		return fmt.Errorf("%s: must be an https URL (http only for localhost)", name)
	}
	return nil
}

// LoadAdmin reads HCI_ADMIN_* environment variables.
func LoadAdmin(getenv func(string) string) (Admin, error) {
	c := Admin{
		HTTPAddr:      def(getenv("HCI_ADMIN_HTTP_ADDR"), ":8080"),
		DatabaseURL:   getenv("HCI_ADMIN_DATABASE_URL"),
		BaseURL:       strings.TrimRight(getenv("HCI_ADMIN_BASE_URL"), "/"),
		Issuer:        getenv("HCI_ADMIN_OIDC_ISSUER"),
		ClientID:      getenv("HCI_ADMIN_OIDC_CLIENT_ID"),
		ClientSecret:  getenv("HCI_ADMIN_OIDC_CLIENT_SECRET"),
		AllowedEmails: strings.Split(getenv("HCI_ADMIN_ALLOWED_EMAILS"), ","),
		SessionKey:    getenv("HCI_ADMIN_SESSION_KEY"),
		LogLevel:      def(getenv("HCI_LOG_LEVEL"), "info"),
		LogFormat:     def(getenv("HCI_LOG_FORMAT"), "json"),
	}
	var err error
	if c.WorkspaceID, err = identity.Parse(getenv("HCI_ADMIN_WORKSPACE_ID")); err != nil {
		return c, errors.New("HCI_ADMIN_WORKSPACE_ID: must be a ULID")
	}
	for name, v := range map[string]string{"HCI_ADMIN_DATABASE_URL": c.DatabaseURL, "HCI_ADMIN_OIDC_CLIENT_ID": c.ClientID,
		"HCI_ADMIN_OIDC_CLIENT_SECRET": c.ClientSecret} {
		if v == "" {
			return c, fmt.Errorf("%s is required", name)
		}
	}
	if err := httpsOnly("HCI_ADMIN_BASE_URL", c.BaseURL); err != nil {
		return c, err
	}
	if err := httpsOnly("HCI_ADMIN_OIDC_ISSUER", c.Issuer); err != nil {
		return c, err
	}
	if len(c.SessionKey) < 32 {
		return c, errors.New("HCI_ADMIN_SESSION_KEY: at least 32 characters (try: openssl rand -hex 32)")
	}
	return c, nil
}
