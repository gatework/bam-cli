// Command bam operates BlueCat Address Manager and DNS/DHCP servers.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	ncli "github.com/gatework/netops/cli"

	"github.com/gatework/bam-cli/internal/cache"
	"github.com/gatework/bam-cli/internal/cli"
)

func main() {
	os.Exit(run())
}

func run() int {
	if len(os.Args) == 2 && os.Args[1] == cache.WorkerArgument {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return cache.RunWorker(ctx, os.Stdin, os.Stdout)
	}
	// Report a closed stdout pipe through the CLI writer and its documented exit status.
	brokenPipe := make(chan os.Signal, 1)
	signal.Notify(brokenPipe, syscall.SIGPIPE)
	defer signal.Stop(brokenPipe)
	return ncli.RunProcess(func(ctx context.Context) int {
		return cli.Run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	})
}
