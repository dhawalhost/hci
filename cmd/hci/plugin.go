package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/dhawalhost/hci/internal/plugins"
	"github.com/dhawalhost/hci/internal/plugins/conformance"
)

// pluginCommand runs `hci plugin ...` and returns the exit status.
func pluginCommand(args []string) int {
	if len(args) == 0 || args[0] != "test" {
		fmt.Fprintln(os.Stderr, usage)
		return 2
	}
	fs := flag.NewFlagSet("plugin test", flag.ExitOnError)
	local := fs.Bool("local", false, "allow plain http and private addresses, for a plugin running on your own machine")
	account := fs.String("account", "conformance-test", "account name sent with destination calls")
	timeout := fs.Duration("timeout", 30*time.Second, "limit for each call to the plugin")
	_ = fs.Parse(args[1:])
	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, usage)
		return 2
	}
	// The secret comes from the environment, never from a flag: flags show up in process lists and shell history.
	secret := os.Getenv("HCI_PLUGIN_SECRET")
	if secret == "" {
		fmt.Fprintln(os.Stderr, "set HCI_PLUGIN_SECRET to the signing secret HCI showed when you installed the plugin")
		return 2
	}
	opts := []plugins.Option{plugins.WithTimeout(*timeout)}
	if *local {
		opts = append(opts, plugins.WithAllowPrivate(), plugins.WithAllowHTTP())
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	results := conformance.CheckPlugin(ctx, conformance.Options{BaseURL: fs.Arg(0), Secret: secret, Client: plugins.NewClient(opts...),
		Account: *account})
	failed := 0
	for _, r := range results {
		switch {
		case r.Err != nil:
			failed++
			fmt.Printf("FAIL  %s\n      %v\n", r.Name, r.Err)
		case r.Skipped != "":
			fmt.Printf("skip  %s (%s)\n", r.Name, r.Skipped)
		default:
			fmt.Printf("ok    %s\n", r.Name)
		}
	}
	if failed > 0 {
		fmt.Printf("\n%d of %d checks failed\n", failed, len(results))
		return 1
	}
	fmt.Printf("\nall %d checks passed\n", len(results))
	return 0
}
