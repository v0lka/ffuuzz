package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"

	"ffuuzz/internal/recorder"
	"ffuuzz/internal/report"
)

func (c *CLI) runRecord(args []string) int {
	fs := flag.NewFlagSet("record", flag.ContinueOnError)
	fs.SetOutput(c.stderr)

	in := fs.String("in", "log.jsonl", "jsonl input file with TxRecord lines")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		_, _ = fmt.Fprintln(c.stderr, "record does not accept positional arguments")
		return 2
	}

	f, err := os.Open(*in)
	if err != nil {
		_, _ = fmt.Fprintf(c.stderr, "open log file: %v\n", err)
		return 1
	}
	defer func() { _ = f.Close() }()

	// Keep only aggregate counters while streaming potentially large traffic logs.
	summary := report.BuildSummary(nil)

	scanner := bufio.NewScanner(f)
	const maxLine = 10 * 1024 * 1024
	buf := make([]byte, 0, 64*1024)
	scanner.Buffer(buf, maxLine)

	lineNumber := 0
	for scanner.Scan() {
		lineNumber++
		line := scanner.Bytes()
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var tx recorder.TxRecord
		if err := json.Unmarshal(line, &tx); err != nil {
			// Decoder errors may contain input values; diagnostics expose only the line number.
			_, _ = fmt.Fprintf(c.stderr, "unmarshal tx record: invalid JSON at line %d\n", lineNumber)
			return 1
		}
		summary.Add(tx)
	}

	if err := scanner.Err(); err != nil {
		_, _ = fmt.Fprintf(c.stderr, "scan log file: %v\n", err)
		return 1
	}

	enc := json.NewEncoder(c.stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(summary); err != nil {
		_, _ = fmt.Fprintf(c.stderr, "encode summary: %v\n", err)
		return 1
	}

	return 0
}
