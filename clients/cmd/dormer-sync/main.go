// Command dormer-sync is the desktop sync client.
//
// Scaffolding: it connects and reports what it finds, which is enough to prove
// the client module builds and the token works end to end. The engine and the
// platform backends are not wired in yet.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/greenlogles/dormer/clients/core"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "dormer-sync: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	fs := flag.NewFlagSet("dormer-sync", flag.ContinueOnError)
	server := fs.String("server", os.Getenv("DORMER_SERVER"), "server URL, e.g. https://files.example.com")
	token := fs.String("token", os.Getenv("DORMER_TOKEN"), "app token (dmr_...), created under Settings")
	device := fs.String("device", hostname(), "this device's name, used in conflicted-copy filenames")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *server == "" || *token == "" {
		return fmt.Errorf("--server and --token are required (or DORMER_SERVER / DORMER_TOKEN)")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	c, err := core.New(*server, *token, core.WithDevice(*device))
	if err != nil {
		return err
	}

	// Resolve the account first: the cheapest way to find out that a token has
	// been revoked, and it fails clearly here rather than at the first file.
	user, err := c.Me(ctx)
	if err != nil {
		if core.IsUnauthorized(err) {
			return fmt.Errorf("the server rejected this token; create a new one under Settings: %w", err)
		}
		return err
	}
	fmt.Printf("connected to %s as %s\n", *server, user.Email)

	spaces, err := c.Spaces(ctx)
	if err != nil {
		return err
	}
	if len(spaces) == 0 {
		fmt.Println("no spaces are visible to this account")
		return nil
	}
	fmt.Printf("\n%-38s %-8s %s\n", "SPACE", "ROLE", "NAME")
	for _, sp := range spaces {
		fmt.Printf("%-38s %-8s %s\n", sp.ID, sp.Role, sp.Name)
	}

	// Where the engine will pick up: a cursor per mount, then the journal.
	fmt.Println()
	for _, sp := range spaces {
		feed, err := c.Changes(ctx, sp.ID, core.FromNow, 0)
		if err != nil {
			fmt.Printf("  %s: could not read the journal: %v\n", sp.Name, err)
			continue
		}
		fmt.Printf("  %s: journal is at cursor %d\n", sp.Name, feed.Cursor)
	}
	return nil
}

func hostname() string {
	h, err := os.Hostname()
	if err != nil {
		return "unknown-device"
	}
	return h
}
