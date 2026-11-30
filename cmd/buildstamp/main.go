package main

import (
	"fmt"
	"os"

	"ffuuzz/internal/buildinfo"
)

// stdout contains only the stamp consumed by the build recipe.
func main() {
	stamp, err := buildinfo.SourceDigest(".")
	if err != nil {
		fmt.Fprintln(os.Stderr, "cannot hash build inputs:", err)
		os.Exit(1)
	}
	fmt.Print(stamp)
}
