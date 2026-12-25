package admin_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

const verifier = "a-verifier-that-is-at-least-forty-three-characters-long"

func proof() string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// send makes a request the way an app's server does: without cookies.
func (d *desk) send(method, path, contentType, body string, kv ...string) (int, http.Header, obj) {
	d.t.Helper()
	req, _ := http.NewRequestWithContext(d.t.Context(), method, d.srv+path, strings.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for i := 0; i+1 < len(kv); i += 2 {
		req.Header.Set(kv[i], kv[i+1])
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		d.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	out := obj{}
	_ = json.Unmarshal(b, &out)
	return res.StatusCode, res.Header, out
}

// registers an app and returns its id and, if it asked for one, its secret.
func (d *desk) registers(name, method string, redirects ...string) (string, string) {
	d.t.Helper()
	b, _ := json.Marshal(obj{"client_name": name, "redirect_uris": redirects, "token_endpoint_auth_method": method})
	code, _, out := d.send("POST", "/oauth/register", "application/json", string(b))
	if code != 201 {
		d.t.Fatalf("register: %d %v", code, out)
	}
	secret, _ := out["client_secret"].(string)
	return out["client_id"].(string), secret
}

func (d *desk) door(id, redirect string, kv ...string) string {
	q := url.Values{"response_type": {"code"}, "client_id": {id}, "redirect_uri": {redirect}, "code_challenge": {proof()}, "code_challenge_method": {"S256"},
		"state": {"s&t"}, "resource": {d.srv + "/mcp"}, "scope": {"read write"}}
	for i := 0; i+1 < len(kv); i += 2 {
		q.Set(kv[i], kv[i+1])
	}
	return "/oauth/authorize?" + q.Encode()
}

var goBack = regexp.MustCompile(`class="pill hot" href="([^"]+)" rel="noreferrer"`)

// answers presses a button on the page at the door and returns where the app is told.
func (d *desk) answers(door, do string) url.Values {
	d.t.Helper()
	page := d.get(door)
	code, page, _ := d.post("/oauth/authorize", "request", html.UnescapeString(field(d.t, page, "request")), "do", do)
	m := goBack.FindStringSubmatch(page)
	if code != 200 || m == nil {
		d.t.Fatalf("%s: %d %s", do, code, page)
	}
	u, err := url.Parse(html.UnescapeString(m[1]))
	if err != nil {
		d.t.Fatal(err)
	}
	return u.Query()
}

func (d *desk) tokens(kv ...string) (int, obj) {
	d.t.Helper()
	v := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		v.Set(kv[i], kv[i+1])
	}
	code, _, out := d.send("POST", "/oauth/token", "application/x-www-form-urlencoded", v.Encode())
	return code, out
}

// letIn goes the whole way and returns the app's access and refresh tokens.
func (d *desk) letIn(id, redirect string, kv ...string) (string, string) {
	d.t.Helper()
	code := d.answers(d.door(id, redirect, kv...), "allow").Get("code")
	status, out := d.tokens("grant_type", "authorization_code", "client_id", id, "code", code, "redirect_uri", redirect, "code_verifier", verifier, "resource", d.srv+"/mcp")
	if status != 200 {
		d.t.Fatalf("tokens: %d %v", status, out)
	}
	return out["access_token"].(string), out["refresh_token"].(string)
}

// tool calls one tool as an app of the version before 2026-07-28 does.
func (d *desk) tool(token, name string, arguments obj) (int, obj) {
	d.t.Helper()
	b, _ := json.Marshal(obj{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": obj{"name": name, "arguments": arguments}})
	code, _, out := d.send("POST", "/mcp", "application/json", string(b), "Authorization", "Bearer "+token, "Mcp-Protocol-Version", "2025-11-25")
	if in(out, "result", "isError") == true {
		return code, obj{"failed": fmt.Sprint(in(out, "result", "content"))}
	}
	got := obj{}
	if c, _ := in(out, "result", "content").([]any); len(c) == 1 {
		_ = json.Unmarshal([]byte(in(c[0], "text").(string)), &got)
	}
	return code, got
}

func TestAnAppSignsInAndWrites(t *testing.T) {
	d := newDesk(t)
	const back = "https://claude.example/callback?keep=1"

	// What an app finds out by itself, from the address alone.
	code, h, _ := d.send("POST", "/mcp", "application/json", `{"jsonrpc":"2.0","id":1,"method":"initialize"}`)
	if want := `resource_metadata="` + d.srv + `/.well-known/oauth-protected-resource/mcp"`; code != 401 || !strings.Contains(h.Get("WWW-Authenticate"), want) {
		t.Fatalf("without a token: %d %v", code, h)
	}
	_, _, res := d.send("GET", "/.well-known/oauth-protected-resource/mcp", "", "")
	_, _, srv := d.send("GET", "/.well-known/oauth-authorization-server", "", "")
	if res["resource"] != d.srv+"/mcp" || fmt.Sprint(res["authorization_servers"]) != "["+d.srv+"]" || srv["issuer"] != d.srv || fmt.Sprint(srv["code_challenge_methods_supported"]) != "[S256]" {
		t.Fatalf("documents: %v %v", res, srv)
	}

	id, _ := d.registers("  Claude\u202e \n", "", back)
	page := d.get(d.door(id, back))
	has(t, "the door", page, "Let Claude in?", "claude.example", "Save drafts", "Publish or delete anything")

	// No is no, and the app hears it.
	if q := d.answers(d.door(id, back), "deny"); q.Get("error") != "access_denied" || q.Get("code") != "" || q.Get("state") != "s&t" || q.Get("iss") != d.srv || q.Get("keep") != "1" {
		t.Errorf("refused: %v", q)
	}
	has(t, "nobody yet", d.get("/assistants"), "No app is connected yet", d.srv+"/mcp")
	hasNot(t, "log", d.get("/log"), "let in the AI app")

	access, refresh := d.letIn(id, back)
	has(t, "the list", d.get("/assistants"), "<h3>Claude <", "claude.example", "Not used yet")
	has(t, "log", d.get("/log"), "let in the AI app")
	var stored int
	if err := d.db.Owner.QueryRow(t.Context(), `SELECT count(*) FROM assistant_tokens k WHERE k::text LIKE '%' || $1 || '%' OR k::text LIKE '%' || $2 || '%'`, access, refresh).Scan(&stored); err != nil || stored != 0 {
		t.Errorf("a token itself is in the database: %d %v", stored, err)
	}

	code, saved := d.tool(access, "create_draft", obj{"title": "From a chat", "markdown": "Some *words*.", "tags": []string{"go"}})
	at, _ := saved["open_in_editor"].(string)
	if code != 200 || !strings.HasPrefix(at, d.srv+"/posts/") {
		t.Fatalf("draft: %d %v", code, saved)
	}
	has(t, "the draft", d.get(strings.TrimPrefix(at, d.srv)), "From a chat")
	if n, _ := d.read("/posts/from-a-chat"); n != 404 {
		t.Errorf("the draft is public: %d", n)
	}
	_, asked := d.tool(access, "request_publication", obj{"post_id": saved["post_id"], "base_revision_id": saved["revision_id"], "destination_id": d.dest, "review": "Checked."})
	if asked["publication_request"] == nil {
		t.Errorf("asking: %v", asked)
	}
	has(t, "approvals", d.get("/approvals"), "From a chat")
	has(t, "log", d.get("/log"), "Claude (AI app)")

	// The token is for the connector only, and a browser's session is not one.
	d.ok(401, access, "GET", "/me", nil)
	if code, _, _ := d.me.do("POST", "/mcp", url.Values{}, d.srv); code != 401 {
		t.Errorf("a session opens the connector: %d", code)
	}

	d.post(regexp.MustCompile(`/assistants/[0-9A-Z]+/stop`).FindString(d.get("/assistants")))
	if code, _ := d.tool(access, "list_posts", nil); code != 401 {
		t.Errorf("a stopped app still works: %d", code)
	}
	if code, _ := d.tokens("grant_type", "refresh_token", "client_id", id, "refresh_token", refresh); code != 400 {
		t.Errorf("a stopped app gets new tokens: %d", code)
	}
	has(t, "none left", d.get("/assistants"), "No app is connected yet")
}

func TestTheDoorStaysShut(t *testing.T) {
	d := newDesk(t)
	const back = "https://app.example/cb"
	id, _ := d.registers("App", "none", back)
	other, _ := d.registers("Other", "none", back)

	for _, bad := range []string{"http://app.example/cb", "javascript:alert(1)", "https://app.example/cb#x", "https://u:p@app.example/", "app.example", "myapp://cb"} {
		b, _ := json.Marshal(obj{"redirect_uris": []string{bad}})
		if code, _, _ := d.send("POST", "/oauth/register", "application/json", string(b)); code != 400 {
			t.Errorf("registered %s: %d", bad, code)
		}
	}
	// Nobody is sent on when something is wrong: the page says so.
	for what, door := range map[string]string{
		"another address": d.door(id, "https://evil.example/cb"), "a made-up app": d.door("app.e30.AAAA", back), "a changed app": d.door(id+"A", back),
		"no PKCE": d.door(id, back, "code_challenge", ""), "plain PKCE": d.door(id, back, "code_challenge_method", "plain"),
		"another blog": d.door(id, back, "resource", "https://other.example/mcp"), "a token at once": d.door(id, back, "response_type", "token"),
	} {
		code, page, at := d.me.do("GET", door, nil, "")
		if code != 400 || at.Path != "/oauth/authorize" || strings.Contains(page, `value="allow"`) {
			t.Errorf("%s: %d at %s", what, code, at)
		}
	}
	page := d.get(d.door(id, back))
	if code, _, _ := d.me.do("POST", "/oauth/authorize", url.Values{"request": {html.UnescapeString(field(t, page, "request"))}, "do": {"allow"}}, "https://app.example"); code != 403 {
		t.Errorf("another site pressed Allow: %d", code)
	}

	newCode := func() string { return d.answers(d.door(id, back), "allow").Get("code") }
	try := func(what string, want int, kv ...string) obj {
		t.Helper()
		code, out := d.tokens(append([]string{"grant_type", "authorization_code"}, kv...)...)
		if code != want {
			t.Errorf("%s: %d %v", what, code, out)
		}
		return out
	}
	c := newCode()
	try("another app's code", 400, "client_id", other, "code", c, "code_verifier", verifier)
	try("another resource", 400, "client_id", id, "code", c, "code_verifier", verifier, "resource", "https://other.example")
	try("without the verifier", 400, "client_id", id, "code", c)
	try("after a wrong verifier", 400, "client_id", id, "code", c, "code_verifier", verifier)

	c = newCode()
	got := try("a code", 200, "client_id", id, "code", c, "code_verifier", verifier)
	try("the code again", 400, "client_id", id, "code", c, "code_verifier", verifier)
	if code, _ := d.tool(got["access_token"].(string), "list_posts", nil); code != 401 {
		t.Errorf("a code used twice did not stop the app: %d", code)
	}

	// A refresh token changes with each use. An old copy stops everything.
	access, first := d.letIn(id, back)
	again := func() (int, obj) {
		return d.tokens("grant_type", "refresh_token", "client_id", id, "refresh_token", first)
	}
	status, second := again()
	if status != 200 || second["refresh_token"] == first || second["access_token"] == access {
		t.Fatalf("refresh: %d %v", status, second)
	}
	if status, _ = again(); status != 200 {
		t.Errorf("two refreshes at once: %d", status)
	}
	if _, err := d.db.Owner.Exec(t.Context(), `UPDATE assistant_tokens SET spent_at = now() - interval '2 minutes' WHERE spent_at IS NOT NULL`); err != nil {
		t.Fatal(err)
	}
	if status, _ = again(); status != 400 {
		t.Errorf("an old refresh token: %d", status)
	}
	if status, _ = d.tool(second["access_token"].(string), "list_posts", nil); status != 401 {
		t.Errorf("a copied refresh token did not stop the app: %d", status)
	}

	// An app that asked for a secret has to show it.
	safe, secret := d.registers("Server", "client_secret_post", back)
	c = d.answers(d.door(safe, back), "allow").Get("code")
	try("no secret", 401, "client_id", safe, "code", c, "code_verifier", verifier)
	try("with the secret", 200, "client_id", safe, "client_secret", secret, "code", c, "code_verifier", verifier)

	// One that only asked to read cannot write.
	reader, _ := d.letIn(id, back, "scope", "read offline_access")
	if code, _ := d.tool(reader, "list_posts", nil); code != 200 {
		t.Errorf("reading: %d", code)
	}
	if _, out := d.tool(reader, "create_draft", obj{"title": "x", "markdown": "y"}); !strings.Contains(fmt.Sprint(out["failed"]), "not_allowed") {
		t.Errorf("an app that may only read wrote: %v", out)
	}
	// And one whose time is up has to refresh.
	if _, err := d.db.Owner.Exec(t.Context(), `UPDATE assistant_tokens SET expires_at = now() - interval '1 second' WHERE kind='access'`); err != nil {
		t.Fatal(err)
	}
	if code, _ := d.tool(reader, "list_posts", nil); code != 401 {
		t.Errorf("an expired token: %d", code)
	}
}

// Newer apps are known by the address of a page about them. Programs on the
// person's own computer come back to whatever port was free.
func TestAnAppKnownByItsAddress(t *testing.T) {
	d := newDesk(t)
	var about obj
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode(about) }))
	t.Cleanup(site.Close)
	id := site.URL + "/app.json"
	about = obj{"client_id": id, "client_name": "Claude Code", "redirect_uris": []string{"http://localhost/callback"}}
	has(t, "the door", d.get(d.door(id, "http://localhost:51234/callback")), "A program on this computer that calls itself Claude Code")
	access, _ := d.letIn(id, "http://localhost:51234/callback")
	if code, _ := d.tool(access, "list_posts", nil); code != 200 {
		t.Errorf("list: %d", code)
	}
	for what, door := range map[string]string{"another path": d.door(id, "http://localhost:51234/other"), "another host": d.door(id, "http://127.0.0.1:51234/callback")} {
		if code, _, _ := d.me.do("GET", door, nil, ""); code != 400 {
			t.Errorf("%s: %d", what, code)
		}
	}
	about["client_id"] = "https://someone.example/app.json"
	if code, _, _ := d.me.do("GET", d.door(id, "http://localhost:1/callback"), nil, ""); code != 400 {
		t.Errorf("a page about another app: %d", code)
	}
}

// Signing in on the way does not lose the app, and only those who run the blog
// may let one in. When they no longer do, the app stops too.
func TestWhoMayLetAnAppIn(t *testing.T) {
	d := newPostbox(t)
	const back = "https://app.example/cb"
	id, _ := d.registers("App", "none", back)

	jar, _ := cookiejar.New(nil)
	stranger := browser{t, d.srv, &http.Client{Jar: jar}}
	_, page, _ := stranger.do("GET", d.door(id, back), nil, "")
	m := regexp.MustCompile(`href="(/login\?next=[^"]+)"`).FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("no way to sign in: %s", page)
	}
	if _, page, at := stranger.do("GET", html.UnescapeString(m[1]), nil, ""); at.Path != "/oauth/authorize" || !strings.Contains(page, "Let App in?") {
		t.Fatalf("after signing in: %s %s", at, page)
	}
	if _, _, at := stranger.do("GET", "/login?next="+url.QueryEscape("https://evil.example/"), nil, ""); at.Path != "/" || !strings.HasPrefix(d.srv, "http://"+at.Host) {
		t.Errorf("signing in leads to %s", at)
	}

	d.invite("Sam", "sam@example.com", "editor")
	d.invite("Ann", "ann@example.com", "administrator")
	sam, _ := d.as("sam@example.com", "sam")
	if code, _ := sam.get(d.door(id, back)); code != 403 {
		t.Errorf("an editor lets apps in: %d", code)
	}
	ann, _ := d.as("ann@example.com", "ann")
	hers := *d.desk
	hers.me, hers.csrf = ann.browser, ann.csrf
	access, refresh := hers.letIn(id, back)
	if code, _ := d.tool(access, "list_posts", nil); code != 200 {
		t.Fatalf("list: %d", code)
	}
	d.exec(`UPDATE staff SET role='editor' WHERE email='ann@example.com'`)
	if code, _ := d.tool(access, "list_posts", nil); code != 401 {
		t.Errorf("the app of somebody who may no longer let it in: %d", code)
	}
	if code, _ := d.tokens("grant_type", "refresh_token", "client_id", id, "refresh_token", refresh); code != 400 {
		t.Errorf("and it gets new tokens: %d", code)
	}
}

// The connector speaks the version without a handshake and the ones before it.
func TestConnectorProtocol(t *testing.T) {
	d := newDesk(t)
	key := d.key("Bot", "assistant", "read", "write")
	send := func(body string, kv ...string) (int, obj) {
		t.Helper()
		code, _, out := d.send("POST", "/mcp", "application/json", body, append([]string{"Authorization", "Bearer " + key}, kv...)...)
		return code, out
	}
	const meta = `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}`
	now := func(method, name string) []string {
		return []string{"MCP-Protocol-Version", "2026-07-28", "Mcp-Method", method, "Mcp-Name", name}
	}
	code, out := send(`{"jsonrpc":"2.0","id":"a","method":"server/discover","params":{`+meta+`}}`, now("server/discover", "")...)
	if code != 200 || in(out, "result", "resultType") != "complete" || !strings.Contains(fmt.Sprint(in(out, "result", "supportedVersions")), "2026-07-28") {
		t.Errorf("discover: %d %v", code, out)
	}
	code, out = send(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{`+meta+`}}`, now("tools/list", "")...)
	if code != 200 || in(out, "result", "cacheScope") != "public" || !strings.Contains(fmt.Sprint(in(out, "result", "tools")), "readOnlyHint:true") {
		t.Errorf("tools: %d %v", code, out)
	}
	call := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_posts","arguments":{},` + meta + `}}`
	for _, name := range []string{"list_posts", "=?base64?" + base64.StdEncoding.EncodeToString([]byte("list_posts")) + "?="} {
		if code, out = send(call, now("tools/call", name)...); code != 200 || in(out, "result", "isError") != false {
			t.Errorf("call as %s: %d %v", name, code, out)
		}
	}
	for what, c := range map[string]struct {
		body    string
		headers []string
		status  int
		code    float64
	}{
		"another name":       {call, now("tools/call", "get_post"), 400, -32020},
		"another method":     {call, now("tools/list", "list_posts"), 400, -32020},
		"no headers":         {call, nil, 400, -32020},
		"no such method":     {`{"jsonrpc":"2.0","id":1,"method":"resources/list","params":{` + meta + `}}`, now("resources/list", ""), 404, -32601},
		"a version to come":  {strings.ReplaceAll(call, "2026-07-28", "2030-01-01"), []string{"MCP-Protocol-Version", "2030-01-01"}, 400, -32022},
		"an unknown version": {`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, []string{"MCP-Protocol-Version", "1999-01-01"}, 400, -32022},
		"several at once":    {`[{"jsonrpc":"2.0","id":1,"method":"ping"}]`, nil, 400, -32700},
	} {
		if code, out := send(c.body, c.headers...); code != c.status || in(out, "error", "code") != c.code {
			t.Errorf("%s: %d %v", what, code, out)
		}
	}
	code, out = send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`)
	if code != 200 || in(out, "result", "protocolVersion") != "2025-06-18" || in(out, "result", "resultType") != nil {
		t.Errorf("initialize: %d %v", code, out)
	}
	if code, _ = send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`); code != 202 {
		t.Errorf("notification: %d", code)
	}
	if code, _ = send(call, append(now("tools/call", "list_posts"), "Origin", "http://evil.example")...); code != 403 {
		t.Errorf("from another page: %d", code)
	}
	if code, _, _ := d.send("GET", "/mcp", "", "", "Authorization", "Bearer "+key); code != 405 {
		t.Errorf("GET: %d", code)
	}
	if code, _ = send(string(bytes.Repeat([]byte(" "), 9<<20))); code != 413 {
		t.Errorf("a huge message: %d", code)
	}
}
