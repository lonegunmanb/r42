// Command specgen is the thin CLI entry point for r42's model-driven codegen and
// TLC verification driver.
package main

import (
	"os"

	"github.com/lonegunmanb/r42/tools/specgen"
)

func main() {
	os.Exit(specgen.Run(os.Args[1:], os.Stdout, os.Stderr))
}
