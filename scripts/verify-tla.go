//go:build ignore

// Command verify-tla discovers every actor spec and compose declaration under
// contracts/actors and delegates drift checking and incremental TLC
// verification to tools/specgen.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/lonegunmanb/sofa/nib/tlcrunner"

	"github.com/lonegunmanb/r42/tools/specgen"
	"github.com/lonegunmanb/r42/tools/tla2tools"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

var errInvalidArgs = errors.New("invalid arguments")

type options struct {
	force      bool
	updateLock bool
	baseRef    string
}

func parseOptions(args []string, stderr io.Writer) (options, bool, error) {
	flags := flag.NewFlagSet("verify-tla", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var opts options
	flags.BoolVar(&opts.force, "force", false, "re-verify every model regardless of the committed fingerprint")
	flags.BoolVar(&opts.updateLock, "update-lock", false, "refresh proofs.lock.json after a passing verification run")
	flags.StringVar(&opts.baseRef, "base-ref", "", "git ref providing the baseline proofs.lock.json for incremental runs")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return options{}, true, nil
		}
		return options{}, false, err
	}
	if flags.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "verify-tla: unexpected argument %q\n", flags.Arg(0))
		return options{}, false, errInvalidArgs
	}
	return opts, false, nil
}

func run(args []string, stdout, stderr io.Writer) int {
	opts, help, err := parseOptions(args, stderr)
	if err != nil {
		return 2
	}
	if help {
		return 0
	}
	root, err := tlcrunner.FindRepoRoot()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "verify-tla: %v\n", err)
		return 1
	}
	specs, composes, err := discover(filepath.Join(root, "contracts", "actors"))
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "verify-tla: %v\n", err)
		return 1
	}
	if len(specs) == 0 && len(composes) == 0 {
		_, _ = fmt.Fprintln(stdout, "verify-tla: 0 formal specs under contracts/actors; skipping")
		return 0
	}
	if _, err := tla2tools.Ensure(context.Background(), root); err != nil {
		_, _ = fmt.Fprintf(stderr, "verify-tla: %v\n", err)
		return 1
	}
	runArgs := []string{"--verify"}
	if opts.updateLock {
		runArgs = append(runArgs, "--update-lock", "--complete-set")
	} else {
		runArgs = append(runArgs, "--check-lock")
	}
	if opts.force {
		runArgs = append(runArgs, "--force")
	}
	if opts.baseRef != "" {
		runArgs = append(runArgs, "--base-ref", opts.baseRef)
	}
	for _, spec := range specs {
		runArgs = append(runArgs, "--spec", spec)
	}
	for _, compose := range composes {
		runArgs = append(runArgs, "--compose", compose)
	}
	return specgen.Run(runArgs, stdout, stderr)
}

func discover(dir string) (specs, composes []string, err error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil, nil
		}
		return nil, nil, fmt.Errorf("discover %s: %w", dir, err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
			continue
		}
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	for _, name := range names {
		path := filepath.Join(dir, name)
		switch {
		case strings.HasSuffix(name, "_spec.go"):
			specs = append(specs, path)
		case strings.HasSuffix(name, "_compose.go"):
			composes = append(composes, path)
		}
	}
	return specs, composes, nil
}
