// Command bam operates BlueCat Address Manager and DNS/DHCP servers.
package main

import (
	"os"

	"github.com/gatework/bam-cli/command"
)

func main() {
	os.Exit(command.Main(os.Args[1:]))
}
