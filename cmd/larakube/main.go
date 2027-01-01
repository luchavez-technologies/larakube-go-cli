// Command larakube manages apps on Kubernetes servers set up by LaraKube.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/luchavez-technologies/larakube-go-cli/internal/cli"
)

func main() {
	os.Exit(run())
}

func run() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	return cli.Execute(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
}
