// Command mail-chaos is an in-memory mail server simulator for IMAP, EWS, and Graph.
package main

import (
	"fmt"
	"io"
	"os"
)

const version = "dev"

func main() {
	os.Exit(Run(os.Args[1:], os.Stdout, os.Stderr))
}

// Run executes the CLI and returns the process exit code:
// 0 success, 1 runtime error, 2 configuration or usage error.
func Run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		args = []string{"serve"}
	}
	switch args[0] {
	case "version":
		fmt.Fprintf(stdout, "mail-chaos %s\n", version)
		return 0
	case "serve", "validate", "profile":
		fmt.Fprintln(stderr, "not implemented")
		return 1
	default:
		fmt.Fprintln(stderr, "usage: mail-chaos [serve|validate|profile|version]")
		return 2
	}
}
