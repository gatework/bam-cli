// Command bam operates BlueCat Address Manager and DNS/DHCP servers.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/gatework/bam-cli/internal/cache"
	"github.com/gatework/bam-cli/internal/cli"
)

func main() {
	os.Exit(run())
}

func run() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if len(os.Args) == 2 && os.Args[1] == cache.WorkerArgument {
		return cache.RunWorker(ctx, os.Stdin, os.Stdout)
	}
	return cli.Run(ctx, os.Args[1:], os.Stdout, os.Stderr)
}
