// AI apps, such as Claude, Grok or Gemini: the connector they talk to, and letting
// one in. Letting in is OAuth 2.1 as the Model Context Protocol asks for it, with
// this editor as the authorization server and its own sign-in in front.
package admin

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/dhawalhost/hci/internal/auth"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/mcp"
)

const (
	connectorPath = "/mcp"
	allowPath     = "/oauth/authorize"
)

type assistantsPage struct {
	Apps    []auth.Assistant
	Address string // what to paste into an app
	Ask     *appRequest
	Done    *appReturn
}

// appRequest is an app at the door.
type appRequest struct {
	Name     string
	Host     string // where the answer goes
	Local    bool   // a program on the computer in front of the person
	Write    bool   // it also asks to save drafts
	Query    string // the request itself, handed back with the answer
	Redirect string `json:"-"`

	client, challenge, state string
	scopes                   []string
}

type appReturn struct{ Name, URL string }

func (s *server) assistants() auth.Assistants {
	return auth.Assistants{Pool: s.svc.Data.Pool, IDs: keyIDs, Still: func(ctx context.Context, email string) (bool, error) {
		if s.auth.owner(email) {
			return true, nil
		}
		role, err := s.team().RoleNow(ctx, email)
		return role >= needs("POST /oauth/authorize"), err
	}}
}

// issuer names this editor to apps. They compare it letter by letter.
func (s *server) issuer() string { return strings.TrimRight(s.base.String(), "/") }

func (s *server) assistantRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /assistants", s.signedIn(func(w http.ResponseWriter, r *http.Request, sess session) {
		apps, err := s.assistants().List(r.Context(), s.ws)
		if err != nil {
			s.fail(w, r, sess, err, "")
			return
		}
		s.showAssistants(w, sess, "AI apps", told(r, map[string]string{"stopped": "The app can no longer reach your blog."}), &assistantsPage{Apps: apps})
	}))
	mux.HandleFunc("POST /assistants/{id}/stop", s.signedIn(func(w http.ResponseWriter, r *http.Request, sess session) {
		id, err := identity.Parse(r.PathValue("id"))
		if err != nil {
			s.message(w, r, http.StatusNotFound, sess, "Not found", "There is no such app.", "")
			return
		}
		name, err := s.assistants().Stop(r.Context(), s.ws, id)
		about(w, name)
		s.done(w, r, sess, err, "/assistants?did=stopped")
	}))
	mux.HandleFunc("GET /oauth/authorize", s.signedIn(s.askToAllow))
	mux.HandleFunc("POST /oauth/authorize", s.signedIn(s.allow))
	mux.HandleFunc("POST /oauth/token", s.token)
	mux.HandleFunc("POST /oauth/register", s.register)

	server := map[string]any{
		"issuer": s.issuer(), "authorization_endpoint": s.issuer() + allowPath, "token_endpoint": s.issuer() + "/oauth/token",
		"registration_endpoint": s.issuer() + "/oauth/register", "response_types_supported": []string{"code"},
		"grant_types_supported": []string{"authorization_code", "refresh_token"}, "code_challenge_methods_supported": []string{"S256"},
		"token_endpoint_auth_methods_supported": []string{"none", "client_secret_post", "client_secret_basic"}, "scopes_supported": auth.AssistantScopes,
		"client_id_metadata_document_supported": s.svc.Fetch != nil, "authorization_response_iss_parameter_supported": true,
	}
	resource := map[string]any{"resource": s.issuer() + connectorPath, "resource_name": s.svc.BlogTitle, "authorization_servers": []string{s.issuer()},
		"scopes_supported": auth.AssistantScopes, "bearer_methods_supported": []string{"header"}}
	for path, doc := range map[string]any{"/.well-known/oauth-authorization-server": server, "/.well-known/oauth-protected-resource": resource} {
		for _, at := range []string{path, path + connectorPath} { // apps look in both places
			mux.HandleFunc("GET "+at, func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, doc) })
		}
	}

	// A key made for an assistant works here too, for programs that cannot sign in.
	who := auth.Either{s.assistants(), s.keys()}
	connector := mcp.Within(s.api("", auth.Carried{}), s.issuer())
	mux.HandleFunc(connectorPath, func(w http.ResponseWriter, r *http.Request) {
		// A page made to look like this address (DNS rebinding) cannot have https.
		if o := r.Header.Get("Origin"); o != "" && o != s.issuer() && !strings.HasPrefix(o, "https://") {
			http.Error(w, "Not from there.", http.StatusForbidden)
			return
		}
		p, err := who.Authenticate(r)
		if errors.Is(err, auth.ErrUnauthenticated) {
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+s.issuer()+`/.well-known/oauth-protected-resource`+connectorPath+`", scope="`+strings.Join(auth.AssistantScopes, " ")+`"`)
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_token", "error_description": "Sign in to the editor to connect."})
			return
		}
		if err != nil {
			s.log.Error("assistant not looked up", "err", err.Error())
			http.Error(w, "Try again later.", http.StatusInternalServerError)
			return
		}
		connector.ServeHTTP(w, r.WithContext(auth.With(r.Context(), p)))
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *server) showAssistants(w http.ResponseWriter, sess session, title, msg string, p *assistantsPage) {
	p.Address = s.issuer() + connectorPath
	s.render(w, http.StatusOK, "assistants", page{Title: title, Email: sess.Email, CSRF: sess.CSRF, Section: "assistants", Message: msg, Assistants: p})
}

// client is an app that wants in, as it describes itself.
type client struct {
	Name      string   `json:"n"`
	Redirects []string `json:"r"`
	Secret    bool     `json:"s,omitempty"` // it asked for a secret, so it must show it
}

const appPrefix = "app."

// register gives an app an id. The id is the registration itself, signed, so
// nothing is stored for apps that never come back.
func (s *server) register(w http.ResponseWriter, r *http.Request) {
	refuse := func(code, why string) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": code, "error_description": why})
	}
	var ask struct {
		Name      string   `json:"client_name"`
		Redirects []string `json:"redirect_uris"`
		Method    string   `json:"token_endpoint_auth_method"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&ask); err != nil {
		refuse("invalid_client_metadata", "Send a JSON object.")
		return
	}
	if len(ask.Redirects) == 0 || slices.ContainsFunc(ask.Redirects, func(a string) bool { return !returnable(a) }) {
		refuse("invalid_redirect_uri", "redirect_uris must be https addresses, or http on this computer.")
		return
	}
	c := client{Name: clean(ask.Name), Redirects: ask.Redirects, Secret: ask.Method == "client_secret_post" || ask.Method == "client_secret_basic"}
	b, _ := json.Marshal(c)
	body := base64.RawURLEncoding.EncodeToString(b)
	id := appPrefix + body + "." + base64.RawURLEncoding.EncodeToString(s.auth.mac("app", body))
	if len(id) > 1800 { // it travels in an address
		refuse("invalid_client_metadata", "Register fewer or shorter redirect_uris.")
		return
	}
	out := map[string]any{"client_id": id, "client_name": c.Name, "redirect_uris": c.Redirects, "token_endpoint_auth_method": "none",
		"grant_types": []string{"authorization_code", "refresh_token"}, "response_types": []string{"code"}}
	if c.Secret {
		out["token_endpoint_auth_method"], out["client_secret"], out["client_secret_expires_at"] = ask.Method, s.appSecret(id), 0
	}
	writeJSON(w, http.StatusCreated, out)
}

func (s *server) appSecret(id string) string {
	return base64.RawURLEncoding.EncodeToString(s.auth.mac("app-secret", id))
}

var errApp = errors.New("not an app we know")

// registered reads an id that register made.
func (s *server) registered(id string) (c client, err error) {
	body, sig, _ := strings.Cut(strings.TrimPrefix(id, appPrefix), ".")
	got, err1 := base64.RawURLEncoding.DecodeString(sig)
	b, err2 := base64.RawURLEncoding.DecodeString(body)
	if err1 != nil || err2 != nil || !same(got, s.auth.mac("app", body)) || json.Unmarshal(b, &c) != nil {
		return client{}, errApp
	}
	return c, nil
}

// app finds out who a client id belongs to. Newer apps use the https address of a
// page that describes them; the rest registered here.
func (s *server) app(ctx context.Context, id string) (client, error) {
	if strings.HasPrefix(id, appPrefix) {
		return s.registered(id)
	}
	u, err := url.Parse(id)
	if err != nil || len(id) > 500 || s.svc.Fetch == nil || strings.Trim(u.Path, "/") == "" || u.RawQuery != "" || u.Fragment != "" {
		return client{}, errApp
	}
	b, err := s.svc.Fetch.GetLimited(ctx, id, 64<<10) // https only, and never an address inside our network
	if err != nil {
		return client{}, err
	}
	var doc struct {
		ID        string   `json:"client_id"`
		Name      string   `json:"client_name"`
		Redirects []string `json:"redirect_uris"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return client{}, err
	}
	if doc.ID != id {
		return client{}, errApp // the page describes some other app
	}
	return client{Name: clean(doc.Name), Redirects: doc.Redirects}, nil
}

// clean makes a name that an app gave itself fit to show.
func clean(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return ' '
		}
		if !unicode.IsPrint(r) {
			return -1 // also the marks that turn text around
		}
		return r
	}, name)
	name = strings.Join(strings.Fields(name), " ")
	if r := []rune(name); len(r) > 60 {
		name = strings.TrimSpace(string(r[:60]))
	}
	if name == "" {
		return "An app"
	}
	return name
}

func local(u *url.URL) bool {
	ip := net.ParseIP(u.Hostname())
	return u.Hostname() == "localhost" || ip != nil && ip.IsLoopback()
}

// returnable reports whether a person may be sent back to this address.
func returnable(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Hostname() != "" && len(u.Hostname()) < 256 && u.User == nil && u.Fragment == "" && !strings.Contains(raw, "#") &&
		(u.Scheme == "https" || u.Scheme == "http" && local(u))
}

// knows reports whether the app registered this address. A program on the person's
// own computer may use any port, because it takes one that is free (RFC 8252).
func (c client) knows(raw string) bool {
	if !returnable(raw) {
		return false
	}
	if slices.Contains(c.Redirects, raw) {
		return true
	}
	u, _ := url.Parse(raw)
	if u.Scheme != "http" || !local(u) {
		return false
	}
	return slices.ContainsFunc(c.Redirects, func(one string) bool {
		o, err := url.Parse(one)
		return err == nil && o.Scheme == "http" && o.Hostname() == u.Hostname() && o.EscapedPath() == u.EscapedPath() && o.RawQuery == u.RawQuery
	})
}

// means reports whether an app means this connector. Older apps do not say.
func (s *server) means(resource string) bool {
	r := strings.TrimRight(resource, "/")
	return r == "" || strings.EqualFold(r, s.issuer()+connectorPath) || strings.EqualFold(r, s.issuer())
}

var challenge = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

// atDoor reads what an app wants. If something is wrong the person is told here and
// not sent on, so that this address cannot be used to send people anywhere.
func (s *server) atDoor(ctx context.Context, q url.Values) (*appRequest, string) {
	c, err := s.app(ctx, q.Get("client_id"))
	if err != nil {
		s.log.Warn("app not recognised", "err", err.Error())
		return nil, "We could not find out which app this is. Remove the blog from the app, then add it again."
	}
	if !c.knows(q.Get("redirect_uri")) {
		return nil, "The app asked to send you to an address that it did not register. Nothing was allowed."
	}
	switch {
	case q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" || !challenge.MatchString(q.Get("code_challenge")):
		return nil, "This app signs in in a way that is not safe enough. It needs OAuth with PKCE."
	case !s.means(q.Get("resource")):
		return nil, "The app wants something other than this blog. Check the address you gave it."
	}
	to, _ := url.Parse(q.Get("redirect_uri"))
	a := &appRequest{Name: c.Name, Host: to.Hostname(), Local: local(to), Redirect: q.Get("redirect_uri"), client: q.Get("client_id"),
		challenge: q.Get("code_challenge"), state: q.Get("state")}
	want := strings.Fields(q.Get("scope"))
	for _, scope := range auth.AssistantScopes {
		if slices.Contains(want, scope) {
			a.scopes = append(a.scopes, scope)
		}
	}
	if len(a.scopes) == 0 { // it did not say, or named others
		a.scopes = auth.AssistantScopes
	}
	a.Write = slices.Contains(a.scopes, auth.ScopeWrite)
	a.Query = q.Encode()
	return a, ""
}

func (s *server) askToAllow(w http.ResponseWriter, r *http.Request, sess session) {
	a, wrong := s.atDoor(r.Context(), r.URL.Query())
	if wrong != "" {
		s.message(w, r, http.StatusBadRequest, sess, "Not connected", wrong, "")
		return
	}
	s.showAssistants(w, sess, "Let "+a.Name+" in?", "", &assistantsPage{Ask: a})
}

// allow is the person's answer.
func (s *server) allow(w http.ResponseWriter, r *http.Request, sess session) {
	q, err := url.ParseQuery(r.PostForm.Get("request"))
	if err != nil {
		q = url.Values{}
	}
	a, wrong := s.atDoor(r.Context(), q)
	if wrong != "" {
		s.message(w, r, http.StatusBadRequest, sess, "Not connected", wrong, "")
		return
	}
	back, _ := url.Parse(a.Redirect)
	v := back.Query()
	v.Set("iss", s.issuer())
	if a.state != "" {
		v.Set("state", a.state)
	}
	title := a.Name + " is connected"
	if r.PostForm.Get("do") == "allow" {
		code, err := s.assistants().Let(r.Context(), s.ws, auth.Assistant{Name: a.Name, ClientID: a.client, Host: a.Host, Scopes: a.scopes, CreatedBy: sess.Email}, a.Redirect, a.challenge)
		if errors.Is(err, auth.ErrTooMany) {
			s.message(w, r, http.StatusConflict, sess, "Not connected", "Too many apps are connected. Stop one under AI apps first.", "")
			return
		}
		if err != nil {
			s.fail(w, r, sess, err, "")
			return
		}
		v.Set("code", code)
		about(w, a.Name)
	} else {
		title = "Nothing was allowed"
		v.Set("error", "access_denied")
	}
	back.RawQuery = v.Encode()
	// Not a redirect: the page's security policy would have to let the form lead
	// to every address the app passes on the way.
	w.Header().Set("Refresh", "0; url="+back.String())
	s.showAssistants(w, sess, title, "", &assistantsPage{Done: &appReturn{Name: a.Name, URL: back.String()}})
}

// token gives an app its tokens.
func (s *server) token(w http.ResponseWriter, r *http.Request) {
	refuse := func(status int, code string) { writeJSON(w, status, map[string]string{"error": code}) }
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		refuse(http.StatusBadRequest, "invalid_request")
		return
	}
	f := r.PostForm
	id, secret := f.Get("client_id"), f.Get("client_secret")
	if user, pass, ok := r.BasicAuth(); ok {
		id, _ = url.QueryUnescape(user)
		secret, _ = url.QueryUnescape(pass)
	}
	if strings.HasPrefix(id, appPrefix) {
		if c, err := s.registered(id); err != nil || c.Secret && !same([]byte(secret), []byte(s.appSecret(id))) {
			refuse(http.StatusUnauthorized, "invalid_client")
			return
		}
	}
	if !s.means(f.Get("resource")) {
		refuse(http.StatusBadRequest, "invalid_target")
		return
	}
	var got auth.Tokens
	var err error
	switch f.Get("grant_type") {
	case "authorization_code":
		got, err = s.assistants().Exchange(r.Context(), id, f.Get("code"), f.Get("redirect_uri"), f.Get("code_verifier"))
	case "refresh_token":
		got, err = s.assistants().Refresh(r.Context(), id, f.Get("refresh_token"))
	default:
		refuse(http.StatusBadRequest, "unsupported_grant_type")
		return
	}
	if errors.Is(err, auth.ErrGrant) {
		refuse(http.StatusBadRequest, "invalid_grant")
		return
	}
	if err != nil {
		s.log.Error("no tokens for an app", "err", err.Error())
		refuse(http.StatusInternalServerError, "server_error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"access_token": got.Access, "token_type": "Bearer", "expires_in": got.Seconds,
		"refresh_token": got.Refresh, "scope": strings.Join(got.Scopes, " ")})
}
