package admin_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/dhawalhost/hci/internal/admin"
	"github.com/dhawalhost/hci/internal/app"
	"github.com/dhawalhost/hci/internal/auth"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/mcp"
	"github.com/dhawalhost/hci/internal/publishing"
	"github.com/dhawalhost/hci/internal/testutil/pgtest"
	httptransport "github.com/dhawalhost/hci/internal/transport/http"
)

const agentToken = "test-agent-token-0123456789"

// An assistant drafts through MCP and asks; only the signed-in owner publishes.
func TestAssistantDraftsOwnerApproves(t *testing.T) {
	ctx := context.Background()
	db := pgtest.New(t)
	db.Workspace(t, ws, "w")
	ids := identity.NewSystemGenerator()
	wsID := identity.MustParse(ws)
	adapters := app.NewAdapters(db.Runtime, ids, time.Now, "https://blog.test")
	contentSvc := app.NewContentService(db.Runtime, ids, time.Now)
	pubs := app.NewPublishingService(db.Runtime, ids, time.Now, adapters)
	dest, err := pubs.RegisterDestination(ctx, publishing.RegisterDestinationCommand{WorkspaceID: wsID,
		Actor: publishing.Actor{Type: "system", ID: "t"}, Kind: "owned_blog", AccountID: "main"})
	if err != nil {
		t.Fatal(err)
	}
	worker := app.NewPublishingWorker(db.Runtime, ids, time.Now, adapters, "test")
	wctx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		worker.Run(wctx, 50*time.Millisecond, func(context.Context, publishing.OutboxEvent) error { return nil })
	}()
	t.Cleanup(func() { stop(); <-done })

	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	tokens, err := auth.ParseStaticTokens(agentToken + "=" + ws + ":assistant:agent")
	if err != nil {
		t.Fatal(err)
	}
	api := httptest.NewServer(httptransport.NewHandler(httptransport.Deps{Log: quiet, Content: contentSvc, Publishing: pubs,
		Auth: tokens, DB: db.Runtime, IDs: ids, MaxBodyBytes: 4 << 20}))
	t.Cleanup(api.Close)
	client, err := mcp.NewClient(api.URL, agentToken)
	if err != nil {
		t.Fatal(err)
	}
	// call runs one tool the way an MCP host does, over newline-delimited JSON-RPC.
	call := func(name string, arguments map[string]any) (string, bool) {
		t.Helper()
		msg, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]any{"name": name, "arguments": arguments}})
		var out strings.Builder
		if err := mcp.Serve(ctx, client, strings.NewReader(string(msg)+"\n"), &out); err != nil {
			t.Fatal(err)
		}
		var res struct {
			Result struct {
				Content []struct{ Text string }
				IsError bool
			}
			Error *struct{ Message string }
		}
		if err := json.Unmarshal([]byte(out.String()), &res); err != nil || res.Error != nil || len(res.Result.Content) != 1 {
			t.Fatalf("%s: %v %s", name, err, out.String())
		}
		return res.Result.Content[0].Text, res.Result.IsError
	}
	ok := func(name string, arguments map[string]any, into any) string {
		t.Helper()
		text, failed := call(name, arguments)
		if failed {
			t.Fatalf("%s: %s", name, text)
		}
		if into != nil {
			if err := json.Unmarshal([]byte(text), into); err != nil {
				t.Fatalf("%s: %v %s", name, err, text)
			}
		}
		return text
	}
	posts := func() (n int) {
		if err := db.Owner.QueryRow(ctx, `SELECT count(*) FROM owned_blog_posts`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	type saved struct {
		Post     string `json:"post_id"`
		Revision string `json:"revision_id"`
	}
	var first, second saved
	draft := map[string]any{"title": "From the assistant", "markdown": "First **words**.", "tags": []string{"go"}}
	ok("create_draft", draft, &first)
	var again saved
	ok("create_draft", draft, &again)
	if again != first {
		t.Fatalf("a repeated call made a second draft: %v %v", first, again)
	}
	if text := ok("get_post", map[string]any{"post_id": first.Post}, nil); !strings.Contains(text, "First **words**.") || !strings.Contains(text, "from-the-assistant") {
		t.Fatalf("get_post: %s", text)
	}
	if text := ok("list_posts", nil, nil); !strings.Contains(text, first.Post) {
		t.Fatalf("list_posts: %s", text)
	}
	if text := ok("preview", map[string]any{"markdown": "<script>x</script> **b**"}, nil); strings.Contains(text, `<script>`) {
		t.Fatalf("preview kept a script: %s", text)
	}

	// Everything that could publish or change settings is closed to the agent.
	op := "/v1/publications/" + first.Post + "/operations"
	for _, c := range []struct{ method, path string }{
		{"POST", op}, {"POST", "/v1/assets/" + first.Post + "/publications"}, {"POST", "/v1/destinations"},
		{"POST", "/v1/assets/" + first.Post + "/merges"}, {"POST", "/v1/assets/" + first.Post + "/sources"},
		{"POST", "/v1/imports"}, {"POST", "/v1/conflicts/" + first.Post + "/resolutions"},
		{"POST", "/v1/publication-requests/" + first.Post + "/approve"}, {"GET", "/v1/nothing"},
	} {
		req, _ := http.NewRequest(c.method, api.URL+c.path, strings.NewReader("{}"))
		req.Header.Set("Authorization", "Bearer "+agentToken)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusForbidden {
			t.Errorf("%s %s: %d, want 403", c.method, c.path, res.StatusCode)
		}
	}
	// The service refuses too, should a route ever be opened by mistake.
	if _, err := pubs.EnqueueOperation(ctx, publishing.EnqueueCommand{WorkspaceID: wsID, Actor: publishing.Actor{Type: "agent", ID: "a"}}); err != publishing.ErrApprovalRequired {
		t.Fatalf("service let an agent publish: %v", err)
	}

	ask := func(rev string) (string, bool) {
		return call("request_publication", map[string]any{"post_id": first.Post, "base_revision_id": rev,
			"destination_id": dest.ID.String(), "review": "Checked <img src=x onerror=alert(1)> sources."})
	}
	if text, failed := ask(first.Revision); failed {
		t.Fatalf("request: %s", text)
	}
	ok("update_draft", map[string]any{"post_id": first.Post, "base_revision_id": first.Revision, "markdown": "Second words."}, &second)
	if text, failed := ask(first.Revision); !failed || !strings.Contains(text, "revision_not_head") {
		t.Fatalf("asked for an old revision: %s", text)
	}

	// The owner signs in.
	idp := newProvider(t)
	var handler http.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler.ServeHTTP(w, r) }))
	t.Cleanup(srv.Close)
	handler, err = admin.NewHandler(ctx, admin.Config{BaseURL: srv.URL, Issuer: idp.URL, ClientID: "client", ClientSecret: "secret",
		AllowedEmails: []string{"owner@example.com"}, SessionKey: strings.Repeat("k", 32), WorkspaceID: wsID},
		admin.Services{Content: contentSvc, Publishing: pubs, Posts: admin.PostList{Pool: db.Runtime.Pool}}, quiet, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	jar, _ := cookiejar.New(nil)
	me := browser{t, srv.URL, &http.Client{Jar: jar}}
	_, page, _ := me.do("GET", "/login", nil, "")
	csrf := field(t, page, "csrf")
	pending := func() string {
		t.Helper()
		all, err := pubs.ListRequests(ctx, wsID, identity.ID{})
		if err != nil || len(all) == 0 || all[0].Status != publishing.RequestPending {
			t.Fatalf("no pending request: %v %+v", err, all)
		}
		return "/approvals/" + all[0].ID.String()
	}

	// The request made before the edit cannot be approved.
	old := pending()
	_, page, _ = me.do("GET", old, nil, "")
	if !strings.Contains(page, "changed after this request") || strings.Contains(page, `value="approve"`) || strings.Contains(page, "<img src=x") {
		t.Fatalf("stale page: %s", page)
	}
	if code, _, _ := me.do("POST", old, url.Values{"csrf": {csrf}, "do": {"approve"}}, srv.URL); code != 409 {
		t.Fatalf("approved a stale request: %d", code)
	}

	if text, failed := ask(second.Revision); failed {
		t.Fatalf("request again: %s", text)
	}
	next := pending()
	if next == old {
		t.Fatal("the new revision did not replace the old request")
	}
	_, page, _ = me.do("GET", next, nil, "")
	if !strings.Contains(page, "Second words.") || !strings.Contains(page, `value="approve"`) {
		t.Fatalf("approval page: %s", page)
	}
	if code, _, _ := me.do("POST", next, url.Values{"do": {"approve"}}, srv.URL); code != 403 {
		t.Fatalf("approved without the form token: %d", code)
	}
	if posts() != 0 {
		t.Fatal("something was published before approval")
	}
	code, page, at := me.do("POST", next, url.Values{"csrf": {csrf}, "do": {"approve"}}, srv.URL)
	if code != 200 || at.Path != "/posts/"+first.Post {
		t.Fatalf("approve: %d %s", code, page)
	}
	var html string
	if err := db.Owner.QueryRow(ctx, `SELECT html FROM owned_blog_posts`).Scan(&html); err != nil || !strings.Contains(html, "Second words.") {
		t.Fatalf("published: %v %s", err, html)
	}
	if code, _, _ := me.do("POST", next, url.Values{"csrf": {csrf}, "do": {"approve"}}, srv.URL); code != 409 {
		t.Fatalf("approved twice: %d", code)
	}
	if _, list, _ := me.do("GET", "/approvals", nil, ""); !strings.Contains(list, "s-approved") || !strings.Contains(list, "s-superseded") {
		t.Errorf("list: %s", list)
	}
}

func TestMCPHandshake(t *testing.T) {
	if _, err := mcp.NewClient("https://hci.example.com", agentToken); err == nil {
		t.Fatal("accepted an API that is not on this machine")
	}
	c, err := mcp.NewClient("http://127.0.0.1:1", agentToken)
	if err != nil {
		t.Fatal(err)
	}
	in := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}
{"jsonrpc":"2.0","method":"notifications/initialized"}
{"jsonrpc":"2.0","id":"2","method":"tools/list"}
{"jsonrpc":"2.0","id":3,"method":"resources/list"}
not json
`
	var out strings.Builder
	if err := mcp.Serve(context.Background(), c, strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 4 || !strings.Contains(lines[0], `"protocolVersion":"2025-03-26"`) || !strings.Contains(lines[1], "request_publication") ||
		!strings.Contains(lines[2], "-32601") || !strings.Contains(lines[3], "-32700") {
		t.Fatalf("%q", lines)
	}
}
