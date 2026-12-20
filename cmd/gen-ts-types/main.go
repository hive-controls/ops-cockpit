// Command gen-ts-types writes the TypeScript declarations of the cockpitapi
// wire types the web app uses (see internal/tsgen). `make types` runs it.
package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/hive-controls/ops-cockpit/internal/tsgen"
)

func main() {
	out := "web/src/generated/cockpitapi.ts"
	if len(os.Args) > 1 {
		out = os.Args[1]
	}
	src, err := tsgen.Generate()
	if err != nil {
		fmt.Fprintln(os.Stderr, "gen-ts-types:", err)
		os.Exit(1)
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "gen-ts-types:", err)
		os.Exit(1)
	}
	if err := os.WriteFile(out, append(src, '\n'), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "gen-ts-types:", err)
		os.Exit(1)
	}
}
