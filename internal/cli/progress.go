package cli

import (
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"
	"golang.org/x/term"
)

// Interactive commands share one transient line on stderr until the result is ready.
type terminalProgress struct {
	terminal io.Writer
	active   bool
}

func newTerminalProgress(cmd *cobra.Command, quiet bool) terminalProgress {
	file, ok := cmd.ErrOrStderr().(*os.File)
	if !quiet && ok && term.IsTerminal(int(file.Fd())) {
		return terminalProgress{terminal: file}
	}
	return terminalProgress{}
}

func (p *terminalProgress) stage(message string) {
	if p.terminal != nil {
		fmt.Fprintf(p.terminal, "\r\x1b[2K%s…", message)
		p.active = true
	}
}

func (p *terminalProgress) clear() {
	if p.active {
		fmt.Fprint(p.terminal, "\r\x1b[2K")
		p.active = false
	}
}
