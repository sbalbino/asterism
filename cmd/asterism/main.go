// Command asterism is the client: the app (the local web interface, the tray and
// the notifications) without arguments or with "app" (or its alias "web"), "open"
// and "protocol" (the toast click) for the running app, the command line with any
// other subcommand.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"asterism/internal/cli"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cli.Version = version
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "asterism:", err)
		os.Exit(1)
	}
}

// run sends the command line (without the program name) to the app, to `open`,
// to the toast click or to the command line.
func run(ctx context.Context, args []string) error {
	switch subcommand(args) {
	case "", "app", "web":
		return runApp(ctx, args)
	case "open":
		return runOpen(ctx, args)
	case "protocol":
		return runProtocol(ctx, args)
	}
	return cli.Run(ctx, args, os.Getenv, os.Stdin, os.Stdout, os.Stderr)
}

// subcommand returns the first argument that is not the global --home flag. A
// line that starts with a flag of the app (--port, --hidden) is the app without
// its name: `asterism --hidden`.
func subcommand(args []string) string {
	if len(args) > 0 && (args[0] == "--home" || args[0] == "-home") {
		args = args[min(2, len(args)):]
	} else if len(args) > 0 && (strings.HasPrefix(args[0], "--home=") || strings.HasPrefix(args[0], "-home=")) {
		args = args[1:]
	}
	if len(args) == 0 {
		return ""
	}
	if f, _, _ := strings.Cut(strings.TrimLeft(args[0], "-"), "="); f == "port" || f == "hidden" {
		if strings.HasPrefix(args[0], "-") {
			return "app"
		}
	}
	return args[0]
}
