// Package cli provides command-line interface commands for ffuuzz.
package cli

import (
	"ffuuzz/internal/localmodel"
	"fmt"
	"io"
	"os"
)

// CLI represents the command-line interface with all available commands.
type CLI struct {
	stdout io.Writer
	stderr io.Writer
}

// New creates a new CLI instance.
func New(stdout, stderr io.Writer) *CLI {
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	return &CLI{
		stdout: stdout,
		stderr: stderr,
	}
}

// Run executes the CLI with the given arguments.
func (c *CLI) Run(args []string) int {
	if len(args) < 1 {
		c.printUsage()
		return 1
	}

	cmd := args[0]

	switch cmd {
	case localmodel.WorkerCommand:
		return localmodel.RunWorker(os.Stdin)
	case "storage":
		return c.runStorage(args[1:])
	case "serve":
		return c.runServe(args[1:])
	case "desktop":
		return c.runDesktop(args[1:])
	case "mcp":
		return c.runApplication(args[1:], true)
	case "proxy":
		return c.runProxy(args[1:])
	case "record":
		return c.runRecord(args[1:])
	default:
		_, _ = fmt.Fprintf(c.stderr, "unknown command: %q\n\n", cmd)
		c.printUsage()
		return 1
	}
}

func (c *CLI) printUsage() {
	_, _ = fmt.Fprintf(c.stderr, `usage: ffuuzz <command> [args]

commands:
  serve    run full ffuuzz (proxy + API + engine)
  mcp      run MCP over stdio (protocol on stdout, logs on stderr)
  proxy    run MITM proxy only (dev mode)
  storage  inspect budgets, compact metadata, delete selected history or change findings layout
  record   analyze recorded JSONL log

use "ffuuzz <command> -h" for command-specific flags
`)
}
