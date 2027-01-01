//go:build ignore

// Command fetch-tla2tools downloads and verifies the pinned tla2tools.jar into
// tools/tla/tla2tools.jar.
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/lonegunmanb/sofa/nib/tlcrunner"

	"github.com/lonegunmanb/r42/tools/tla2tools"
)

func main() {
	root, err := tlcrunner.FindRepoRoot()
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "fetch-tla2tools: %v\n", err)
		os.Exit(1)
	}
	path, err := tla2tools.Ensure(context.Background(), root)
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "fetch-tla2tools: %v\n", err)
		os.Exit(1)
	}
	_, _ = fmt.Printf("fetch-tla2tools: verified %s\n", path)
}
