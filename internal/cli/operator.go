package cli

import (
	"context"
	"io"
	"strings"

	"github.com/spf13/cobra"
)

// OperatorCommands returns a fresh command tree for operation discovery.
func OperatorCommands() *cobra.Command { return newRoot(&options{}) }

// RunOperation executes a validated linked invocation with caller-owned output.
func RunOperation(ctx context.Context, args []string, out, errOut io.Writer) int {
	return runWithInput(ctx, args, out, errOut, strings.NewReader(""), true)
}
