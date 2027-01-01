package main

import (
	"golang.org/x/tools/go/analysis/singlechecker"

	"github.com/lonegunmanb/r42/tools/hookspurity"
)

func main() {
	singlechecker.Main(hookspurity.Analyzer)
}
