// Command bam operates BlueCat Address Manager and DNS/DHCP servers.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	ncli "github.com/gatework/netops/v2/cli"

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
	return ncli.RunAppProcess("bam", cli.OperatorCommands, nil, func(ctx context.Context) int {
		return cli.Run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	})
}
