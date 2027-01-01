//go:build ignore

// Command check-go-quality is r42's cross-platform Go quality gatekeeper.
//
// Usage:
//
//	go run ./scripts/check-go-quality.go [--full] [--no-race] [--with-integration] [--all-tla] [--force-tla] [-enforce-pending-impl]
package main

import (
	"bytes"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/format"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lonegunmanb/r42/scripts/qualityscope"
	"github.com/lonegunmanb/r42/tools/deadcodecheck"
	"github.com/lonegunmanb/r42/tools/formallock"
	"github.com/lonegunmanb/r42/tools/slowtest"
)

const (
	fallbackGolangCILint = "github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.16.0"
	fallbackDeadcode     = "golang.org/x/tools/cmd/deadcode@v0.54.0"
	verifyTLAPath        = "scripts/verify-tla.go"
	proofsLockPath       = "verification/tla/generated/proofs.lock.json"
	hookspurityMainPath  = "tools/hookspurity/cmd/hookspurity/main.go"
)

type options struct {
	full               bool
	noRace             bool
	forceTLA           bool
	allTLA             bool
	withIntegration    bool
	enforcePendingImpl bool
}

type taskResult struct {
	name     string
	duration time.Duration
	output   string
	err      error
}

type testPass struct {
	label   string
	extra   []string
	targets []string
}

func main() {
	err := run(os.Args[1:], os.Environ())
	if err == nil || errors.Is(err, flag.ErrHelp) {
		return
	}
	fmt.Fprintf(os.Stderr, "check-go-quality: %v\n", err)
	os.Exit(1)
}

func run(args, env []string) error {
	repoRoot, err := findRepoRoot()
	if err != nil {
		return err
	}
	if err := os.Chdir(repoRoot); err != nil {
		return fmt.Errorf("chdir %s: %w", repoRoot, err)
	}

	start := time.Now()
	opts, err := parseOptions(args, env)
	if err != nil {
		return err
	}

	stageStart := time.Now()
	if err := checkGofmt("."); err != nil {
		finishStage(1, "gofmt", stageStart)
		return err
	}
	finishStage(1, "gofmt", stageStart)

	stageStart = time.Now()
	sel, targets, err := resolveScope(opts, env)
	if err != nil {
		finishStage(2, "scope", stageStart)
		return err
	}
	finishStage(2, "scope", stageStart)

	if !sel.Full && !sel.NonDocChanged && !opts.allTLA {
		output, err := runFormalLock()
		if err != nil {
			if text := strings.TrimSpace(output); text != "" {
				fmt.Println(text)
			}
			return err
		}
		if opts.forceTLA {
			stageStart = time.Now()
			if err := runTLACheck(sel, opts, env); err != nil {
				finishStage(5, "tla", stageStart)
				return err
			}
			finishStage(5, "tla", stageStart)
		} else {
			fmt.Println("docs-only change: formallock passed; skipping tests")
		}
		fmt.Printf("total: %s\n", time.Since(start).Round(time.Millisecond))
		return nil
	}

	stageStart = time.Now()
	if err := runStaticChecks(targets, sel, opts, env); err != nil {
		finishStage(3, "static", stageStart)
		return err
	}
	finishStage(3, "static", stageStart)

	stageStart = time.Now()
	if err := runOverlapChecks(repoRoot, targets, opts, env); err != nil {
		finishStage(4, "overlap", stageStart)
		return err
	}
	finishStage(4, "overlap", stageStart)

	stageStart = time.Now()
	if err := runTLACheck(sel, opts, env); err != nil {
		finishStage(5, "tla", stageStart)
		return err
	}
	finishStage(5, "tla", stageStart)

	fmt.Printf("total: %s\n", time.Since(start).Round(time.Millisecond))
	return nil
}

func findRepoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if fileExists(filepath.Join(dir, "go.mod")) {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("could not locate go.mod in current or parent directories")
		}
		dir = parent
	}
}

func parseOptions(args, env []string) (options, error) {
	var opts options
	var err error
	if opts.full, err = envBool(env, "R42_QUALITY_FULL"); err != nil {
		return options{}, err
	}
	if opts.noRace, err = envBool(env, "R42_NO_RACE"); err != nil {
		return options{}, err
	}
	if opts.forceTLA, err = envBool(env, "R42_FORCE_TLA"); err != nil {
		return options{}, err
	}
	if opts.allTLA, err = envBool(env, "R42_ALL_TLA"); err != nil {
		return options{}, err
	}
	if opts.withIntegration, err = envBool(env, "R42_WITH_INTEGRATION"); err != nil {
		return options{}, err
	}
	if opts.enforcePendingImpl, err = envBool(env, "R42_ENFORCE_PENDING_IMPL"); err != nil {
		return options{}, err
	}

	fs := flag.NewFlagSet("check-go-quality", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.BoolVar(&opts.full, "full", opts.full, "force full-repo lint and tests")
	fs.BoolVar(&opts.noRace, "no-race", opts.noRace, "disable -race in --full mode")
	fs.BoolVar(&opts.forceTLA, "force-tla", opts.forceTLA, "ignore proofs.lock.json cache")
	fs.BoolVar(&opts.allTLA, "all-tla", opts.allTLA, "force TLA+ verification")
	fs.BoolVar(&opts.withIntegration, "with-integration", opts.withIntegration, "also run go test -tags=integration")
	fs.BoolVar(&opts.enforcePendingImpl, "enforce-pending-impl", opts.enforcePendingImpl, "reject PENDING_IMPL markers and skips without platform/environment justification")
	if err := fs.Parse(args); err != nil {
		return options{}, err
	}
	if fs.NArg() > 0 {
		return options{}, fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	return opts, nil
}

func finishStage(index int, name string, start time.Time) {
	fmt.Printf("[%d/5] %s: %s\n", index, name, time.Since(start).Round(time.Millisecond))
}

func checkGofmt(root string) error {
	var bad []string
	err := filepath.WalkDir(root, func(p string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if p != root && skipDir(entry.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() || filepath.Ext(p) != ".go" {
			return nil
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return fmt.Errorf("read %s: %w", p, err)
		}
		normalized := bytes.ReplaceAll(src, []byte("\r\n"), []byte("\n"))
		formatted, err := format.Source(normalized)
		if err != nil {
			bad = append(bad, fmt.Sprintf("%s: %v", p, err))
			return nil
		}
		if !bytes.Equal(formatted, normalized) {
			bad = append(bad, p)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("scan Go files: %w", err)
	}
	if len(bad) > 0 {
		return fmt.Errorf("gofmt check failed for:\n  %s", strings.Join(bad, "\n  "))
	}
	return nil
}

func skipDir(name string) bool {
	switch name {
	case ".git", "vendor", "node_modules", ".cache", "testdata", ".agents", ".specify":
		return true
	default:
		return strings.HasPrefix(name, ".r42")
	}
}

func resolveScope(opts options, env []string) (qualityscope.Selection, []string, error) {
	if opts.full {
		sel := fullSelection()
		if changed, ok := collectChangedPaths(env); ok {
			sel.RunFormalCheck = qualityscope.Select(changed).RunFormalCheck
		}
		return sel, []string{"./..."}, nil
	}
	changed, ok := collectChangedPaths(env)
	if !ok {
		fmt.Fprintln(os.Stderr, "scope: git unavailable or HEAD missing; falling back to full repository")
		return fullSelection(), []string{"./..."}, nil
	}
	sel := qualityscope.Select(changed)
	if !sel.Full && !sel.NonDocChanged && !opts.allTLA {
		return sel, nil, nil
	}
	if sel.Full {
		return sel, []string{"./..."}, nil
	}
	pkgs, err := listPackages(env)
	if err != nil {
		return sel, nil, err
	}
	targets, fullFallback := qualityscope.ExpandReverseDeps(pkgs, sel.AddDirs)
	if fullFallback || len(targets) == 0 {
		return sel, []string{"./..."}, nil
	}
	return sel, targets, nil
}

func fullSelection() qualityscope.Selection {
	return qualityscope.Selection{Full: true, LintAll: true, NonDocChanged: true}
}

func collectChangedPaths(env []string) ([]string, bool) {
	statusOut, err := runGit(env, "status", "--porcelain", "-z", "--untracked-files=all")
	if err != nil {
		return nil, false
	}
	diffOut, err := runGit(env, "diff", "--name-only", "-z", "HEAD")
	if err != nil {
		return nil, false
	}
	statusPaths, err := parsePorcelainStatusZ(statusOut)
	if err != nil {
		return nil, false
	}
	diffPaths := parseNULPaths(diffOut)
	changed := make([]string, 0, len(statusPaths)+len(diffPaths))
	changed = append(changed, statusPaths...)
	changed = append(changed, diffPaths...)
	return dedupeSorted(changed), true
}

func runGit(env []string, args ...string) ([]byte, error) {
	cmd := exec.Command("git", args...)
	cmd.Env = pureGoEnv(env)
	return cmd.Output()
}

func parsePorcelainStatusZ(data []byte) ([]string, error) {
	if len(data) == 0 {
		return nil, nil
	}
	tokens := bytes.Split(data, []byte{0})
	for len(tokens) > 0 && len(tokens[len(tokens)-1]) == 0 {
		tokens = tokens[:len(tokens)-1]
	}
	var paths []string
	for index := 0; index < len(tokens); index++ {
		record := tokens[index]
		if len(record) < 4 || record[2] != ' ' {
			return nil, fmt.Errorf("malformed git status record %q", record)
		}
		status := record[:2]
		p := string(record[3:])
		if p == "" {
			return nil, fmt.Errorf("empty path in git status record %q", record)
		}
		paths = append(paths, p)
		if status[0] == 'R' || status[0] == 'C' || status[1] == 'R' || status[1] == 'C' {
			if index+1 >= len(tokens) || len(tokens[index+1]) == 0 {
				return nil, fmt.Errorf("missing rename source for %q", record)
			}
			paths = append(paths, string(tokens[index+1]))
			index++
		}
	}
	return paths, nil
}

func parseNULPaths(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	tokens := bytes.Split(data, []byte{0})
	paths := make([]string, 0, len(tokens))
	for _, token := range tokens {
		if len(token) > 0 {
			paths = append(paths, string(token))
		}
	}
	return paths
}

func dedupeSorted(paths []string) []string {
	if len(paths) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(paths))
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func listPackages(env []string, tags ...string) ([]qualityscope.PackageMeta, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return nil, fmt.Errorf("get working directory: %w", err)
	}
	args := []string{"list", "-json"}
	if len(tags) > 0 {
		args = append(args, "-tags="+strings.Join(tags, ","))
	}
	args = append(args, "./...")
	cmd := exec.Command("go", args...)
	cmd.Env = pureGoEnv(env)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("go list -json ./...: %w\n%s", err, strings.TrimSpace(stderr.String()))
	}
	type listedPackage struct {
		Dir          string
		ImportPath   string
		Imports      []string
		TestImports  []string
		XTestImports []string
	}
	decoder := json.NewDecoder(bytes.NewReader(stdout.Bytes()))
	var pkgs []qualityscope.PackageMeta
	for {
		var raw listedPackage
		err := decoder.Decode(&raw)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("decode go list JSON: %w", err)
		}
		dir := raw.Dir
		if dir == "" {
			dir = cwd
		}
		rel, err := filepath.Rel(cwd, dir)
		if err != nil {
			return nil, fmt.Errorf("relativize package dir %q: %w", dir, err)
		}
		pkgs = append(pkgs, qualityscope.PackageMeta{
			Dir:          filepath.ToSlash(rel),
			ImportPath:   raw.ImportPath,
			Imports:      raw.Imports,
			TestImports:  raw.TestImports,
			XTestImports: raw.XTestImports,
		})
	}
	return pkgs, nil
}

func runStaticChecks(targets []string, sel qualityscope.Selection, opts options, env []string) error {
	goEnv := pureGoEnv(env)
	if out, err := runCommand("go", append([]string{"vet"}, targets...), goEnv); err != nil {
		return commandError("go vet", targets, out, err)
	}
	if out, err := runCommand("go", []string{"vet", "./scripts/check-go-quality.go"}, goEnv); err != nil {
		return commandError("go vet ./scripts/check-go-quality.go", nil, out, err)
	}
	lintBin, err := resolveGolangCILint(env)
	if err != nil {
		return err
	}
	lintTargets := targets
	if sel.LintAll || opts.full {
		lintTargets = []string{"./..."}
	}
	args := append([]string{"run", "--allow-parallel-runners"}, lintTargets...)
	if out, err := runCommand(lintBin, args, goEnv); err != nil {
		return commandError("golangci-lint run", lintTargets, out, err)
	}
	return nil
}

func resolveGolangCILint(env []string) (string, error) {
	if override, ok := envLookup(env, "R42_GOLANGCI_LINT"); ok && override != "" {
		return override, nil
	}
	if bin, ok := lookPathInEnv("golangci-lint", env); ok && !lintBinIncompatibleWithGo127(bin) {
		return bin, nil
	}
	return ensureCachedGolangCILint(env)
}

func ensureCachedGolangCILint(env []string) (string, error) {
	cacheDir, err := filepath.Abs(filepath.Join(".cache", "gcl"))
	if err != nil {
		return "", fmt.Errorf("resolve cache dir: %w", err)
	}
	name := "golangci-lint-v2.16.0-" + runtime.Version()
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	cached := filepath.Join(cacheDir, name)
	if fileExists(cached) {
		return cached, nil
	}
	if err := os.MkdirAll(cacheDir, 0o750); err != nil {
		return "", fmt.Errorf("create %s: %w", cacheDir, err)
	}
	stagingDir, err := os.MkdirTemp(cacheDir, ".install-*")
	if err != nil {
		return "", fmt.Errorf("create staging dir: %w", err)
	}
	defer os.RemoveAll(stagingDir)

	installEnv := append(withoutEnv(pureGoEnv(env), "GOBIN"), "GOBIN="+stagingDir)
	out, err := runCommand("go", []string{"install", fallbackGolangCILint}, installEnv)
	if err != nil {
		return "", commandError("go install cached golangci-lint", []string{fallbackGolangCILint}, out, err)
	}
	binName := "golangci-lint"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	staged := filepath.Join(stagingDir, binName)
	if err := os.Rename(staged, cached); err != nil && !fileExists(cached) {
		return "", fmt.Errorf("publish cached golangci-lint to %s: %w", cached, err)
	}
	return cached, nil
}

// lintBinIncompatibleWithGo127 detects pre-v0.53 golang.org/x/tools embedded in an older
// golangci-lint binary (e.g. v2.13.2), which cannot decode Go 1.27+ export data format v5.
func lintBinIncompatibleWithGo127(lintBin string) bool {
	maj, minor, ok := parseGoMajorMinor(runtime.Version())
	if !ok || maj < 1 || (maj == 1 && minor < 27) {
		return false
	}
	info, err := buildinfo.ReadFile(lintBin)
	if err != nil {
		return false
	}
	for _, dep := range info.Deps {
		if dep.Path == "golang.org/x/tools" {
			ver := strings.TrimPrefix(dep.Version, "v")
			parts := strings.Split(ver, ".")
			if len(parts) >= 2 {
				xMaj, err1 := strconv.Atoi(parts[0])
				xMin, err2 := strconv.Atoi(parts[1])
				if err1 == nil && err2 == nil && xMaj == 0 && xMin < 53 {
					return true
				}
			}
		}
	}
	return false
}

func parseGoMajorMinor(ver string) (maj, minor int, ok bool) {
	ver = strings.TrimPrefix(ver, "go")
	parts := strings.Split(ver, ".")
	if len(parts) < 2 {
		return 0, 0, false
	}
	maj, err1 := strconv.Atoi(parts[0])
	minDigits := parts[1]
	for i := 0; i < len(minDigits); i++ {
		if minDigits[i] < '0' || minDigits[i] > '9' {
			minDigits = minDigits[:i]
			break
		}
	}
	minor, err2 := strconv.Atoi(minDigits)
	return maj, minor, err1 == nil && err2 == nil
}

func runOverlapChecks(repoRoot string, targets []string, opts options, env []string) error {
	if opts.enforcePendingImpl {
		if err := checkNoPendingImplMarkers(repoRoot); err != nil {
			return err
		}
	}

	plan := qualityscope.PlanOverlapChecks(fileExists(hookspurityMainPath))
	// Run the test pass before the CPU-heavy analyzers: overlapping them
	// starves millisecond-scale stall-watchdog tests under full-suite -race load.
	results := []taskResult{
		runTask("go test", func() (string, error) {
			return runTests(targets, opts, env)
		}),
	}
	var tasks []func() taskResult
	if plan.Deadcode {
		tasks = append(tasks, func() taskResult {
			return runTask("deadcode", func() (string, error) {
				return runDeadcode(repoRoot, env)
			})
		})
	}
	if plan.FormalLock {
		tasks = append(tasks, func() taskResult {
			return runTask("formallock", runFormalLock)
		})
	}
	if plan.HooksPurity {
		tasks = append(tasks, func() taskResult {
			return runTask("hookspurity", func() (string, error) {
				return runHookspurity(env)
			})
		})
	}

	analysisResults := make([]taskResult, len(tasks))
	var wg sync.WaitGroup
	for index, task := range tasks {
		wg.Add(1)
		go func(index int, task func() taskResult) {
			defer wg.Done()
			analysisResults[index] = task()
		}(index, task)
	}
	wg.Wait()
	results = append(results, analysisResults...)

	var errs []error
	for _, result := range results {
		fmt.Printf("  %s: %s\n", result.name, result.duration.Round(time.Millisecond))
		if text := strings.TrimSpace(result.output); text != "" {
			fmt.Println(text)
		}
		if result.err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", result.name, result.err))
		}
	}
	return errors.Join(errs...)
}

func checkNoPendingImplMarkers(root string) error {
	var hits []string
	err := filepath.WalkDir(root, func(p string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if p != root && skipDir(entry.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(entry.Name(), "_test.go") {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if bytes.Contains(data, []byte("PENDING_IMPL")) {
			hits = append(hits, p)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("scan PENDING_IMPL markers: %w", err)
	}
	if len(hits) > 0 {
		return fmt.Errorf("PENDING_IMPL markers remain in test files:\n  %s", strings.Join(hits, "\n  "))
	}
	return nil
}

func runTask(name string, fn func() (string, error)) taskResult {
	start := time.Now()
	output, err := fn()
	return taskResult{name: name, duration: time.Since(start), output: output, err: err}
}

func runTests(targets []string, opts options, env []string) (string, error) {
	allowlist, err := loadSlowTestAllowlist()
	if err != nil {
		return "", err
	}
	budget, err := slowtest.ResolveBudget(envValue(env, "R42_SLOW_TEST_BUDGET"), slowtest.DefaultBudget)
	if err != nil {
		return "", err
	}
	race := opts.full && !opts.noRace && raceSupported(env)
	testEnv := pureGoEnv(env)
	if race {
		if len(env) == 0 {
			testEnv = os.Environ()
		} else {
			testEnv = env
		}
	}
	passes := []testPass{{label: "unit", targets: targets}}
	if opts.withIntegration {
		tagged, err := integrationTargets(targets, opts, env)
		if err != nil {
			return "", err
		}
		passes = append(passes, testPass{label: "integration", extra: []string{"-tags=integration"}, targets: tagged})
	}
	var outputs []string
	var errs []error
	for _, pass := range passes {
		output, passErr := runTestPass(pass, race, opts.enforcePendingImpl, testEnv, budget, allowlist)
		if text := strings.TrimSpace(output); text != "" {
			outputs = append(outputs, text)
		}
		if passErr != nil {
			errs = append(errs, passErr)
		}
	}
	return strings.Join(outputs, "\n"), errors.Join(errs...)
}

func integrationTargets(targets []string, opts options, env []string) ([]string, error) {
	if opts.full || slices.Contains(targets, "./...") {
		return []string{"./..."}, nil
	}
	changed, ok := collectChangedPaths(env)
	if !ok {
		return []string{"./..."}, nil
	}
	sel := qualityscope.Select(changed)
	if sel.Full || len(sel.AddDirs) == 0 {
		return []string{"./..."}, nil
	}
	pkgs, err := listPackages(env, "integration")
	if err != nil {
		return nil, err
	}
	tagged, fullFallback := qualityscope.ExpandReverseDeps(pkgs, sel.AddDirs)
	if fullFallback || len(tagged) == 0 {
		return []string{"./..."}, nil
	}
	return dedupeSorted(append(append([]string{}, targets...), tagged...)), nil
}

func loadSlowTestAllowlist() (map[string]slowtest.AllowlistEntry, error) {
	data, err := os.ReadFile(slowtest.AllowlistPath)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", slowtest.AllowlistPath, err)
	}
	entries, err := slowtest.ParseAllowlist(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", slowtest.AllowlistPath, err)
	}
	return entries, nil
}

func testParallelism() int {
	n := runtime.GOMAXPROCS(0)
	if n < 1 {
		return 1
	}
	capLimit := 8
	if runtime.GOOS == "windows" {
		// Prevent 80+ concurrent inline go_tool `go build` subprocesses across
		// docs/examples/* from saturating Windows NTFS/Defender file handles.
		capLimit = 4
	}
	if n > capLimit {
		return capLimit
	}
	return n
}

func runTestPass(
	pass testPass,
	race, rejectSkips bool,
	env []string,
	budget time.Duration,
	allowlist map[string]slowtest.AllowlistEntry,
) (string, error) {
	args := []string{"test", "-json", "-count=1", fmt.Sprintf("-p=%d", testParallelism())}
	if race {
		args = append(args, "-race")
	}
	args = append(args, pass.extra...)
	args = append(args, pass.targets...)

	cmd := exec.Command("go", args...)
	cmd.Env = env
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", fmt.Errorf("%s: stdout pipe: %w", pass.label, err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("%s: start go test: %w", pass.label, err)
	}
	var transcript bytes.Buffer
	output := io.Reader(stdout)
	if rejectSkips {
		output = io.TeeReader(stdout, &transcript)
	}
	summary, parseErr := slowtest.ParseJSON(output)
	if parseErr != nil {
		_, _ = io.Copy(io.Discard, stdout)
	}
	waitErr := cmd.Wait()
	if parseErr != nil {
		return "", fmt.Errorf("%s: parse go test JSON: %w\n%s", pass.label, parseErr, strings.TrimSpace(stderr.String()))
	}
	if waitErr != nil || len(summary.FailedPackages) > 0 {
		return "", testFailure(pass.label, waitErr, summary, stderr.String())
	}
	if rejectSkips && len(summary.SkippedTests) > 0 {
		reasons, skipErr := qualityscope.CollectSkipReasons(bytes.NewReader(transcript.Bytes()))
		if skipErr != nil {
			return "", fmt.Errorf("%s: inspect skipped tests: %w", pass.label, skipErr)
		}
		unexpected := qualityscope.UnexpectedSkips(summary.SkippedTests, reasons)
		if len(unexpected) > 0 {
			return "", fmt.Errorf("%s: unexpected skipped test(s) under -enforce-pending-impl:\n  %s", pass.label, strings.Join(unexpected, "\n  "))
		}
	}
	report := slowtest.Evaluate(summary.Timings, budget, allowlist)
	if len(report.Violations) > 0 {
		return report.Error(), fmt.Errorf("%s: slow test budget exceeded", pass.label)
	}
	return report.FormatTop(5), nil
}

func testFailure(label string, waitErr error, summary slowtest.JSONSummary, stderr string) error {
	var builder strings.Builder
	fmt.Fprintf(&builder, "%s: go test failed", label)
	if waitErr != nil {
		fmt.Fprintf(&builder, ": %v", waitErr)
	}
	if len(summary.FailedPackages) > 0 {
		fmt.Fprintf(&builder, " (failed packages: %s)", strings.Join(summary.FailedPackages, ", "))
	}
	if text := strings.TrimSpace(summary.FailureOutput); text != "" {
		builder.WriteString("\n" + text)
	}
	if text := strings.TrimSpace(stderr); text != "" {
		builder.WriteString("\n" + text)
	}
	return errors.New(builder.String())
}

func runDeadcode(repoRoot string, env []string) (string, error) {
	name, args := deadcodeCommand(env)
	stdout, stderr, err := runCommandSplit(name, args, pureGoEnv(env))
	if err != nil {
		return combineOutput(stdout, stderr), fmt.Errorf("command failed: %w", err)
	}
	findings, err := deadcodecheck.ParseJSON(stdout, repoRoot)
	if err != nil {
		return combineOutput(stdout, stderr), err
	}
	rawAllowlist, err := os.ReadFile(deadcodecheck.AllowlistPath)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", deadcodecheck.AllowlistPath, err)
	}
	allowlist, err := deadcodecheck.ParseAllowlist(bytes.NewReader(rawAllowlist))
	if err != nil {
		return "", err
	}
	report := deadcodecheck.Diff(findings, allowlist)
	if !report.OK() {
		return report.Error(), errors.New("deadcode check failed")
	}
	return fmt.Sprintf("deadcode OK (%d allowlisted)", len(findings)), nil
}

func deadcodeCommand(env []string) (string, []string) {
	if p, ok := lookPathInEnv("deadcode", env); ok {
		return p, []string{"-test", "-json", "./..."}
	}
	return "go", []string{"run", fallbackDeadcode, "-test", "-json", "./..."}
}

func runFormalLock() (string, error) {
	violations, err := formallock.CheckRepo(".")
	if err != nil {
		return "", fmt.Errorf("formallock: %w", err)
	}
	if len(violations) == 0 {
		return "", nil
	}
	return formallock.FormatViolations(violations), errors.New("formallock: formal tests must verify proofs.lock.json before invoking TLC")
}

func runHookspurity(env []string) (string, error) {
	output, err := runCommand("go", []string{"run", "./tools/hookspurity/cmd/hookspurity", "./..."}, pureGoEnv(env))
	if err != nil {
		return output, fmt.Errorf("command failed: %w", err)
	}
	return output, nil
}

func runTLACheck(sel qualityscope.Selection, opts options, env []string) error {
	if !fileExists(verifyTLAPath) {
		fmt.Println("  skipped: scripts/verify-tla.go not present")
		return nil
	}
	shouldRun := sel.RunFormalCheck || opts.allTLA || opts.forceTLA || !fileExists(proofsLockPath)
	if !shouldRun {
		fmt.Println("  skipped: proofs.lock.json present and no formal trigger")
		return nil
	}
	args := []string{"run", "./scripts/verify-tla.go"}
	if opts.forceTLA {
		args = append(args, "--force")
	}
	output, err := runCommand("go", args, tlaChildEnv(env))
	if err != nil {
		return commandError("go run ./scripts/verify-tla.go", nil, output, err)
	}
	if text := strings.TrimSpace(output); text != "" {
		fmt.Println(text)
	}
	return nil
}

func tlaChildEnv(env []string) []string {
	if len(env) == 0 {
		env = os.Environ()
	}
	return qualityscope.PureGoEnv(withoutEnv(env, "R42_FORCE_TLA"))
}

func withoutEnv(env []string, keys ...string) []string {
	clean := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, ok := strings.Cut(entry, "=")
		if ok && slices.ContainsFunc(keys, func(candidate string) bool {
			return strings.EqualFold(key, candidate)
		}) {
			continue
		}
		clean = append(clean, entry)
	}
	return clean
}

func commandError(label string, targets []string, output string, err error) error {
	if len(targets) > 0 {
		label += " " + strings.Join(targets, " ")
	}
	trimmed := strings.TrimSpace(output)
	if trimmed == "" {
		return fmt.Errorf("%s: %w", label, err)
	}
	return fmt.Errorf("%s: %w\n%s", label, err, trimmed)
}

func runCommand(name string, args, env []string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Env = env
	output, err := cmd.CombinedOutput()
	return string(output), err
}

func runCommandSplit(name string, args, env []string) ([]byte, []byte, error) {
	cmd := exec.Command(name, args...)
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.Bytes(), stderr.Bytes(), err
}

func combineOutput(stdout, stderr []byte) string {
	var parts []string
	if text := strings.TrimSpace(string(stdout)); text != "" {
		parts = append(parts, text)
	}
	if text := strings.TrimSpace(string(stderr)); text != "" {
		parts = append(parts, text)
	}
	return strings.Join(parts, "\n")
}

func fileExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

func envBool(env []string, key string) (bool, error) {
	value, ok := envLookup(env, key)
	if !ok || value == "" {
		return false, nil
	}
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return false, fmt.Errorf("%s=%q must be a boolean: %w", key, value, err)
	}
	return parsed, nil
}

func envValue(env []string, key string) string {
	value, _ := envLookup(env, key)
	return value
}

func envLookup(env []string, key string) (string, bool) {
	if env == nil {
		env = os.Environ()
	}
	for index := len(env) - 1; index >= 0; index-- {
		name, value, ok := strings.Cut(env[index], "=")
		if ok && strings.EqualFold(name, key) {
			return value, true
		}
	}
	return "", false
}

func pureGoEnv(env []string) []string {
	if len(env) == 0 {
		return qualityscope.PureGoEnv(os.Environ())
	}
	return qualityscope.PureGoEnv(env)
}

func hasCCompilerInEnv(env []string) bool {
	if strings.TrimSpace(envValue(env, "CC")) != "" {
		return true
	}
	for _, name := range []string{"gcc", "clang"} {
		if _, ok := lookPathInEnv(name, env); ok {
			return true
		}
	}
	return false
}

func raceSupported(env []string) bool {
	if !hasCCompilerInEnv(env) {
		return false
	}
	cmd := exec.Command("go", "env", "GOOS", "GOARCH", "CGO_ENABLED")
	if len(env) > 0 {
		cmd.Env = env
	}
	output, err := cmd.Output()
	if err != nil {
		return false
	}
	fields := strings.Fields(string(output))
	if len(fields) != 3 || fields[2] != "1" {
		return false
	}
	switch fields[0] {
	case "linux":
		return slices.Contains([]string{"amd64", "arm64", "loong64", "ppc64le", "riscv64", "s390x"}, fields[1])
	case "darwin":
		return fields[1] == "amd64" || fields[1] == "arm64"
	case "freebsd", "netbsd", "windows":
		return fields[1] == "amd64"
	default:
		return false
	}
}

func lookPathInEnv(name string, env []string) (string, bool) {
	pathValue, ok := envLookup(env, "PATH")
	if !ok || pathValue == os.Getenv("PATH") {
		p, err := exec.LookPath(name)
		return p, err == nil
	}
	for _, dir := range filepath.SplitList(pathValue) {
		if dir == "" {
			dir = "."
		}
		candidate := filepath.Join(dir, name)
		if runtime.GOOS == "windows" {
			candidate += ".exe"
		}
		info, err := os.Stat(candidate)
		if err != nil || info.IsDir() {
			continue
		}
		if runtime.GOOS == "windows" || info.Mode()&0o111 != 0 {
			return candidate, true
		}
	}
	return "", false
}
