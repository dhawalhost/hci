// Command mcp connects an assistant on this machine to HCI over stdio.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/dhawalhost/hci/internal/mcp"
)

func main() {
	base := os.Getenv("HCI_API_URL")
	if base == "" {
		base = "http://127.0.0.1:8081"
	}
	client, err := mcp.NewClient(base, os.Getenv("HCI_AGENT_TOKEN"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "fatal:", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// stdout carries the protocol; everything else goes to stderr.
	if err := mcp.Serve(ctx, client, os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "fatal:", err)
		os.Exit(1)
	}
}
