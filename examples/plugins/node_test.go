// Package plugins_examples holds tests that start the sample plugins written in
// other languages and hold them to the same checks as any plugin.
package plugins_examples

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/dhawalhost/hci/internal/plugins"
	"github.com/dhawalhost/hci/internal/plugins/conformance"
)

func TestNodeDestinationPassesTheChecks(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, node, "node-destination/server.js")
	cmd.Env = append(os.Environ(), "HCI_PLUGIN_SECRET=sample-secret", fmt.Sprintf("PORT=%d", port))
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); _ = cmd.Wait() })
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	for i := 0; ; i++ {
		resp, err := http.Get(base + plugins.ManifestPath)
		if err == nil {
			_ = resp.Body.Close()
			break
		}
		if i > 100 {
			t.Fatal("the sample did not start")
		}
		time.Sleep(50 * time.Millisecond)
	}
	rs := conformance.CheckPlugin(ctx, conformance.Options{BaseURL: base, Secret: "sample-secret",
		Client: plugins.NewClient(plugins.WithAllowPrivate(), plugins.WithAllowHTTP())})
	for _, r := range rs {
		if r.Err != nil || r.Skipped != "" {
			t.Errorf("%s: err=%v skipped=%q", r.Name, r.Err, r.Skipped)
		}
	}
	if len(rs) < 14 {
		t.Fatalf("only %d checks", len(rs))
	}
}
