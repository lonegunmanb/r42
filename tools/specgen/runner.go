// Package specgen is r42's thin model-driven codegen and TLC verification driver.
//
// It delegates parsing, validation, Go/TLA+ code generation and incremental TLC
// verification to github.com/lonegunmanb/sofa/nib/specgen and
// github.com/lonegunmanb/sofa/nib/tlcrunner; r42 only owns the CLI contract,
// the pinned nib module import overrides and the read-only --check-lock staging.
package specgen

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	nibspecgen "github.com/lonegunmanb/sofa/nib/specgen"
	"github.com/lonegunmanb/sofa/nib/tlcrunner"

	"github.com/lonegunmanb/r42/tools/tla2tools"
)

const (
	exitOK      = 0
	exitFinding = 1
	exitUsage   = 2
)

// Options configures one specgen run. The zero value is production-ready.
type Options struct {
	// Verifier overrides the TLC verifier; tests inject a stub so no container
	// runtime is needed.
	Verifier tlcrunner.Verifier
	// RepoRoot overrides repository-root discovery for isolated tests.
	RepoRoot string
}

// DefaultModuleImports pins every generated Go import to nib/... or
// dapr/go-sdk/actor so generated code can never reach into sofa/internal.
func DefaultModuleImports() map[string]string {
	return map[string]string{
		"actorrt":  "github.com/lonegunmanb/sofa/nib/actorrt",
		"protocol": "github.com/lonegunmanb/sofa/nib/protocol",
		"turnrt":   "github.com/lonegunmanb/sofa/nib/turnrt",
		"actor":    "github.com/dapr/go-sdk/actor",
	}
}

// Run executes specgen with production defaults and returns the process exit
// code: 0 pass, 1 validation/drift/TLC failure, 2 usage error.
func Run(args []string, stdout, stderr io.Writer) int {
	return Options{}.Run(args, stdout, stderr)
}

// Run parses args and executes one specgen invocation.
func (o Options) Run(args []string, stdout, stderr io.Writer) int {
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	opts, code, ok := parseRunOptions(args, stderr)
	if !ok {
		return code
	}
	units, code, ok := loadSpecUnits(opts.specs.values, opts.check, stderr)
	if !ok {
		return code
	}
	composeUnits, code, ok := loadComposeUnits(opts.composes.values, stderr)
	if !ok {
		return code
	}
	if opts.check {
		printRunSummary(units, composeUnits, stdout)
		return exitOK
	}
	root := o.RepoRoot
	if root == "" {
		found, err := tlcrunner.FindRepoRoot()
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "specgen: %v\n", err)
			return exitUsage
		}
		root = found
	}
	if err := o.runGeneration(root, opts, units, composeUnits, stdout, stderr); err != nil {
		_, _ = fmt.Fprintf(stderr, "specgen: %v\n", err)
		return exitFinding
	}
	return exitOK
}

type runOptions struct {
	specs       stringList
	composes    stringList
	check       bool
	goOut       string
	tlaOut      string
	verify      bool
	updateLock  bool
	checkLock   bool
	completeSet bool
	baseRef     string
	force       bool
	supplied    map[string]bool
}

type stringList struct {
	flag   string
	values []string
}

func (l *stringList) String() string { return strings.Join(l.values, ",") }

func (l *stringList) Set(value string) error {
	if strings.TrimSpace(value) == "" {
		return fmt.Errorf("--%s requires a non-empty path", l.flag)
	}
	l.values = append(l.values, value)
	return nil
}

func parseRunOptions(args []string, stderr io.Writer) (*runOptions, int, bool) {
	flags := flag.NewFlagSet("specgen", flag.ContinueOnError)
	flags.SetOutput(stderr)

	specs := stringList{flag: "spec"}
	flags.Var(&specs, "spec", "path to a Go actor spec file (or the spec directory); repeatable")
	composes := stringList{flag: "compose"}
	flags.Var(&composes, "compose", "path to a compose declaration; repeatable")
	check := flags.Bool("check", false, "parse and enforce [SPEC001]-[SPEC008] without writing any file")
	goOut := flags.String("go-out", "", "directory to write generated *.gen.go files into")
	tlaOut := flags.String("tla-out", "", "directory to write <Module>.tla / <Module>.cfg into")
	verify := flags.Bool("verify", false, "run the incremental TLC gate over the generated models")
	updateLock := flags.Bool("update-lock", false, "refresh proofs.lock.json after a passing --verify run")
	checkLock := flags.Bool("check-lock", false, "fail on drift from proofs.lock.json and never write the generated tree")
	completeSet := flags.Bool("complete-set", false, "with --update-lock, treat the supplied models as the complete inventory and drop stale records")
	baseRef := flags.String("base-ref", "", "git ref providing the baseline proofs.lock.json for incremental runs")
	force := flags.Bool("force", false, "re-verify every model regardless of the committed fingerprint")
	flags.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "usage: specgen [--spec <file>...] [--compose <file>...] [--check] [--go-out <dir>] [--tla-out <dir>] [--verify] [--update-lock] [--check-lock] [--complete-set] [--base-ref <ref>] [--force]")
		flags.PrintDefaults()
	}

	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil, exitOK, false
		}
		return nil, exitUsage, false
	}
	if flags.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "specgen: unexpected argument %q\n", flags.Arg(0))
		return nil, exitUsage, false
	}
	supplied := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { supplied[f.Name] = true })
	if len(specs.values) == 0 && len(composes.values) == 0 {
		_, _ = fmt.Fprintln(stderr, "specgen: --spec is required")
		flags.Usage()
		return nil, exitUsage, false
	}
	if supplied["go-out"] && len(specs.values) > 1 {
		_, _ = fmt.Fprintln(stderr, "specgen: --go-out requires a single --spec")
		return nil, exitUsage, false
	}
	if supplied["go-out"] && len(composes.values) > 0 {
		_, _ = fmt.Fprintln(stderr, "specgen: --go-out cannot be combined with --compose")
		return nil, exitUsage, false
	}
	if *check && (*verify || *updateLock || *checkLock || *baseRef != "" || *force || *completeSet) {
		_, _ = fmt.Fprintln(stderr, "specgen: --check cannot be combined with --verify, --update-lock, --check-lock, --base-ref, --force or --complete-set")
		return nil, exitUsage, false
	}
	if (*updateLock || *checkLock || *baseRef != "" || *force || *completeSet) && !*verify {
		_, _ = fmt.Fprintln(stderr, "specgen: --update-lock, --check-lock, --base-ref, --force and --complete-set require --verify")
		return nil, exitUsage, false
	}
	if *checkLock && *updateLock {
		_, _ = fmt.Fprintln(stderr, "specgen: --check-lock and --update-lock are mutually exclusive")
		return nil, exitUsage, false
	}
	if *completeSet && !*updateLock {
		_, _ = fmt.Fprintln(stderr, "specgen: --complete-set requires --update-lock")
		return nil, exitUsage, false
	}
	if supplied["go-out"] && *goOut == "" {
		_, _ = fmt.Fprintln(stderr, "specgen: --go-out requires a non-empty directory")
		return nil, exitUsage, false
	}
	if supplied["tla-out"] && *tlaOut == "" {
		_, _ = fmt.Fprintln(stderr, "specgen: --tla-out requires a non-empty directory")
		return nil, exitUsage, false
	}
	return &runOptions{
		specs:       specs,
		composes:    composes,
		check:       *check,
		goOut:       *goOut,
		tlaOut:      *tlaOut,
		verify:      *verify,
		updateLock:  *updateLock,
		checkLock:   *checkLock,
		completeSet: *completeSet,
		baseRef:     *baseRef,
		force:       *force,
		supplied:    supplied,
	}, exitOK, true
}

type specUnit struct {
	ir *nibspecgen.ActorSpecIR
}

func loadSpecUnits(paths []string, checkOnly bool, stderr io.Writer) ([]specUnit, int, bool) {
	units := make([]specUnit, 0, len(paths))
	for _, spec := range paths {
		var (
			ir     *nibspecgen.ActorSpecIR
			issues []nibspecgen.Issue
			err    error
		)
		if checkOnly {
			ir, issues, err = nibspecgen.Check(spec)
		} else {
			ir, err = nibspecgen.ParseFile(spec)
			if err == nil {
				issues = nibspecgen.Validate(ir)
			}
		}
		if err != nil {
			if issue, ok := errors.AsType[nibspecgen.Issue](err); ok {
				_, _ = fmt.Fprintln(stderr, issue.String())
				return nil, exitFinding, false
			}
			_, _ = fmt.Fprintf(stderr, "specgen: %v\n", err)
			return nil, exitFinding, false
		}
		for _, issue := range issues {
			_, _ = fmt.Fprintln(stderr, issue.String())
		}
		if len(issues) > 0 {
			_, _ = fmt.Fprintf(stderr, "specgen: %d violation(s) in %s\n", len(issues), spec)
			return nil, exitFinding, false
		}
		units = append(units, specUnit{ir: ir})
	}
	return units, exitOK, true
}

func loadComposeUnits(paths []string, stderr io.Writer) ([]*nibspecgen.ComposeUnit, int, bool) {
	units := make([]*nibspecgen.ComposeUnit, 0, len(paths))
	for _, path := range paths {
		unit, err := nibspecgen.ParseComposeFile(path)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "specgen: %v\n", err)
			return nil, exitFinding, false
		}
		units = append(units, unit)
	}
	return units, exitOK, true
}

func (o Options) runGeneration(root string, opts *runOptions, units []specUnit, composeUnits []*nibspecgen.ComposeUnit, stdout, stderr io.Writer) error {
	units, composeUnits, err := dedupeAndValidateModels(root, units, composeUnits)
	if err != nil {
		return err
	}
	goRequested := opts.supplied["go-out"]
	tlaRequested := opts.supplied["tla-out"] || opts.verify
	if !goRequested && !tlaRequested {
		_, _ = fmt.Fprintf(stderr, "specgen: no output backend requested; %d spec(s) passed validation only\n", len(units))
		return nil
	}
	var goOutputs []goOutput
	switch {
	case goRequested:
		goOut := resolvePath(root, opts.goOut)
		goOutputs, err = generateGoOutputs(root, units, goOut, opts.checkLock)
	case opts.verify:
		goOutputs, err = existingGoOutputs(root, units, opts.checkLock)
	}
	if err != nil {
		return err
	}
	if tlaRequested {
		tlaOut := opts.tlaOut
		if tlaOut == "" {
			tlaOut = filepath.Join(root, filepath.FromSlash(tlcrunner.GeneratedRelDir))
		} else {
			tlaOut = resolvePath(root, tlaOut)
		}
		if err := writeTLABackend(root, tlaOut, units, composeUnits, goOutputs, opts, stdout, o.Verifier); err != nil {
			return err
		}
	}
	if goRequested && !opts.checkLock {
		if err := writeGoFiles(goOutputs, stdout); err != nil {
			return err
		}
	}
	printRunSummary(units, composeUnits, stdout)
	return nil
}

func dedupeAndValidateModels(root string, units []specUnit, composeUnits []*nibspecgen.ComposeUnit) ([]specUnit, []*nibspecgen.ComposeUnit, error) {
	type modelOrigin struct {
		kind   string
		source string
	}
	seen := map[string]modelOrigin{}
	dedupedUnits := make([]specUnit, 0, len(units))
	for _, unit := range units {
		if unit.ir.ComposeOnly {
			dedupedUnits = append(dedupedUnits, unit)
			continue
		}
		source := resolveSourceSpec(root, unit.ir.File)
		if prev, ok := seen[unit.ir.Name]; ok {
			if prev.kind == "single" && prev.source == source {
				continue
			}
			return nil, nil, fmt.Errorf("duplicate TLA+ module name %q declared by both %s and %s", unit.ir.Name, prev.source, source)
		}
		seen[unit.ir.Name] = modelOrigin{kind: "single", source: source}
		dedupedUnits = append(dedupedUnits, unit)
	}
	dedupedComposes := make([]*nibspecgen.ComposeUnit, 0, len(composeUnits))
	for _, compose := range composeUnits {
		source := resolveSourceSpec(root, compose.File)
		if prev, ok := seen[compose.Name]; ok {
			if prev.kind == "compose" && prev.source == source {
				continue
			}
			return nil, nil, fmt.Errorf("duplicate TLA+ module name %q declared by both %s and %s", compose.Name, prev.source, source)
		}
		seen[compose.Name] = modelOrigin{kind: "compose", source: source}
		dedupedComposes = append(dedupedComposes, compose)
	}
	return dedupedUnits, dedupedComposes, nil
}

type goOutput struct {
	dir   string
	files map[string][]byte
	rel   []string
}

func generateGoOutputs(root string, units []specUnit, goOut string, checkDrift bool) ([]goOutput, error) {
	outputs := make([]goOutput, len(units))
	var problems []string
	for index, unit := range units {
		if unit.ir.ComposeOnly {
			continue
		}
		files, err := nibspecgen.GenerateGo(unit.ir, nibspecgen.GoGenOptions{
			Package:       unit.ir.Package,
			ModuleImports: DefaultModuleImports(),
		})
		if err != nil {
			return nil, err
		}
		if goOut != "" && checkDrift {
			found, err := generatedFileDrift(goOut, files, false)
			if err != nil {
				return nil, err
			}
			problems = append(problems, found...)
		}
		outputs[index] = goOutput{dir: goOut, files: files, rel: repoRelativeFiles(root, goOut, files)}
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return nil, fmt.Errorf("generated Go drifted from the spec, regenerate and re-verify with --update-lock:\n  %s", strings.Join(problems, "\n  "))
	}
	return outputs, nil
}

type generatedGoPackage struct {
	dir      string
	pkg      string
	genFiles map[string]bool
	contents map[string]string
}

func existingGoOutputs(root string, units []specUnit, strict bool) ([]goOutput, error) {
	packages, err := indexGeneratedGoPackages(root)
	if err != nil {
		return nil, err
	}
	outputs := make([]goOutput, len(units))
	var problems []string
	for index, unit := range units {
		if unit.ir.ComposeOnly {
			continue
		}
		dir, err := matchGeneratedGoPackage(packages, unit.ir)
		if err != nil {
			return nil, err
		}
		if dir == "" {
			continue
		}
		files, err := nibspecgen.GenerateGo(unit.ir, nibspecgen.GoGenOptions{
			Package:       unit.ir.Package,
			ModuleImports: DefaultModuleImports(),
		})
		if err != nil {
			return nil, err
		}
		if strict {
			found, err := generatedFileDrift(dir, files, true)
			if err != nil {
				return nil, err
			}
			problems = append(problems, found...)
		}
		outputs[index] = goOutput{dir: dir, files: files, rel: repoRelativeFiles(root, dir, files)}
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return nil, fmt.Errorf("generated Go drifted from the spec, regenerate and re-verify with --update-lock:\n  %s", strings.Join(problems, "\n  "))
	}
	return outputs, nil
}

func indexGeneratedGoPackages(root string) ([]generatedGoPackage, error) {
	root = filepath.Clean(root)
	var packages []generatedGoPackage
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !entry.IsDir() {
			return nil
		}
		if path != root {
			name := entry.Name()
			if name == ".git" || name == "vendor" || name == "node_modules" || strings.HasPrefix(name, ".") {
				return fs.SkipDir
			}
		}
		entries, readErr := os.ReadDir(path)
		if readErr != nil {
			return readErr
		}
		genFiles := map[string]bool{}
		contents := map[string]string{}
		for _, dirEntry := range entries {
			if !dirEntry.IsDir() && strings.HasSuffix(dirEntry.Name(), ".gen.go") {
				genFiles[dirEntry.Name()] = true
				raw, readErr := os.ReadFile(filepath.Join(path, dirEntry.Name()))
				if readErr != nil {
					return readErr
				}
				contents[dirEntry.Name()] = string(raw)
			}
		}
		if len(genFiles) == 0 {
			return nil
		}
		packages = append(packages, generatedGoPackage{
			dir:      path,
			pkg:      detectGoPackageName(path, genFiles),
			genFiles: genFiles,
			contents: contents,
		})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("scan generated Go packages: %w", err)
	}
	return packages, nil
}

func detectGoPackageName(dir string, genFiles map[string]bool) string {
	names := make([]string, 0, len(genFiles))
	for name := range genFiles {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, name), nil, parser.PackageClauseOnly)
		if err == nil && file.Name != nil {
			return file.Name.Name
		}
	}
	return ""
}

func matchGeneratedGoPackage(packages []generatedGoPackage, ir *nibspecgen.ActorSpecIR) (string, error) {
	actorFile := expectedGeneratedActorFile(ir)
	var matched []generatedGoPackage
	for _, pkg := range packages {
		if pkg.pkg != ir.Package {
			continue
		}
		if actorFile != "" && pkg.genFiles[actorFile] {
			matched = append(matched, pkg)
			continue
		}
		if packageMentionsActor(pkg, actorName(ir)) {
			matched = append(matched, pkg)
		}
	}
	switch {
	case len(matched) == 0:
		return "", nil
	case len(matched) == 1:
		return matched[0].dir, nil
	default:
		return "", fmt.Errorf("model %s matches multiple generated Go packages for package %s: %s", ir.Name, ir.Package, joinGeneratedDirs(matched))
	}
}

func expectedGeneratedActorFile(ir *nibspecgen.ActorSpecIR) string {
	actorType := actorName(ir)
	if actorType == "" {
		return ""
	}
	if ir.Runtime == "memory" {
		base := strings.TrimSuffix(actorType, "Machine")
		base = strings.TrimSuffix(base, "Actor")
		if base == "" {
			base = actorType
		}
		return snakeCase(base) + "_machine.gen.go"
	}
	base := strings.TrimSuffix(actorType, "Actor")
	if base == "" {
		base = actorType
	}
	return snakeCase(base) + "_actor.gen.go"
}

func snakeCase(in string) string {
	var out strings.Builder
	for i, r := range in {
		if r >= 'A' && r <= 'Z' {
			if i > 0 {
				out.WriteByte('_')
			}
			out.WriteRune(r - 'A' + 'a')
			continue
		}
		out.WriteRune(r)
	}
	return out.String()
}

func packageMentionsActor(pkg generatedGoPackage, actorType string) bool {
	if actorType == "" {
		return false
	}
	for _, content := range pkg.contents {
		if containsIdentifierToken(content, actorType) || containsIdentifierToken(content, "New"+actorType) {
			return true
		}
	}
	return false
}

func containsIdentifierToken(text, token string) bool {
	if token == "" {
		return false
	}
	for offset := 0; offset < len(text); {
		index := strings.Index(text[offset:], token)
		if index < 0 {
			return false
		}
		start := offset + index
		end := start + len(token)
		if (start == 0 || !isGoIdentifierByte(text[start-1])) &&
			(end == len(text) || !isGoIdentifierByte(text[end])) {
			return true
		}
		offset = start + 1
	}
	return false
}

func isGoIdentifierByte(b byte) bool {
	return b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

func joinGeneratedDirs(packages []generatedGoPackage) string {
	dirs := make([]string, 0, len(packages))
	for _, pkg := range packages {
		dirs = append(dirs, pkg.dir)
	}
	sort.Strings(dirs)
	return strings.Join(dirs, ", ")
}

func writeGoFiles(outputs []goOutput, stdout io.Writer) error {
	for _, output := range outputs {
		if output.dir == "" {
			continue
		}
		if err := os.MkdirAll(output.dir, 0o750); err != nil {
			return err
		}
		for _, name := range sortedKeys(output.files) {
			path := filepath.Join(output.dir, name)
			if err := os.WriteFile(path, output.files[name], 0o600); err != nil {
				return err
			}
			_, _ = fmt.Fprintf(stdout, "wrote %s\n", path)
		}
	}
	return nil
}

func generatedFileDrift(dir string, files map[string][]byte, requireAll bool) ([]string, error) {
	var problems []string
	for _, name := range sortedKeys(files) {
		got, err := os.ReadFile(filepath.Join(dir, name))
		if errors.Is(err, fs.ErrNotExist) {
			if requireAll {
				problems = append(problems, filepath.ToSlash(filepath.Join(dir, name))+" is missing")
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(
			bytes.ReplaceAll(got, []byte("\r\n"), []byte("\n")),
			bytes.ReplaceAll(files[name], []byte("\r\n"), []byte("\n")),
		) {
			problems = append(problems, filepath.ToSlash(filepath.Join(dir, name)))
		}
	}
	return problems, nil
}

func writeTLABackend(root, outDir string, units []specUnit, composeUnits []*nibspecgen.ComposeUnit, goOutputs []goOutput, opts *runOptions, stdout io.Writer, verifier tlcrunner.Verifier) error {
	models, err := buildTLAModels(root, outDir, units, composeUnits, goOutputs)
	if err != nil {
		return err
	}
	lockPath := filepath.Join(outDir, "proofs.lock.json")
	if opts.checkLock {
		lock, lockErr := tlcrunner.LoadLock(lockPath)
		if lockErr != nil && !os.IsNotExist(lockErr) {
			return fmt.Errorf("load %s: %w", lockPath, lockErr)
		}
		if err := tlcrunner.CheckDiskDrift(root, models, lock, repoRelative(root, lockPath)); err != nil {
			return err
		}
		if !opts.verify {
			return nil
		}
		return verifyModelsWith(root, outDir, models, opts, stdout, verifier)
	}
	if err := os.MkdirAll(outDir, 0o750); err != nil {
		return err
	}
	for _, model := range models {
		tlaPath := filepath.Join(outDir, model.Name+".tla")
		cfgPath := filepath.Join(outDir, model.Name+".cfg")
		if err := os.WriteFile(tlaPath, model.TLA, 0o600); err != nil {
			return err
		}
		if err := os.WriteFile(cfgPath, model.CFG, 0o600); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(stdout, "wrote %s\n", tlaPath)
		_, _ = fmt.Fprintf(stdout, "wrote %s\n", cfgPath)
	}
	if !opts.verify {
		return nil
	}
	return verifyModelsWith(root, outDir, models, opts, stdout, verifier)
}

func buildTLAModels(root, outDir string, units []specUnit, composeUnits []*nibspecgen.ComposeUnit, goOutputs []goOutput) ([]tlcrunner.ModelArtifact, error) {
	models := make([]tlcrunner.ModelArtifact, 0, len(units)+len(composeUnits))
	for index, unit := range units {
		if unit.ir.ComposeOnly {
			continue
		}
		tlaBytes, cfgBytes, err := nibspecgen.GenerateTLA(unit.ir)
		if err != nil {
			return nil, err
		}
		model := tlcrunner.ModelArtifact{
			Name:        unit.ir.Name,
			Kind:        "single",
			Actors:      []string{actorName(unit.ir)},
			SourceSpecs: []string{resolveSourceSpec(root, unit.ir.File)},
			TLAFile:     repoRelative(root, filepath.Join(outDir, unit.ir.Name+".tla")),
			CFGFile:     repoRelative(root, filepath.Join(outDir, unit.ir.Name+".cfg")),
			Dir:         outDir,
			TLA:         tlaBytes,
			CFG:         cfgBytes,
		}
		if index < len(goOutputs) {
			model.GoFiles = goOutputs[index].rel
		}
		models = append(models, model)
	}
	for _, compose := range composeUnits {
		tlaBytes, cfgBytes, err := nibspecgen.GenerateCompose(compose)
		if err != nil {
			return nil, err
		}
		actors := make([]string, 0, len(compose.Participants))
		sourceSpecs := []string{resolveSourceSpec(root, compose.File)}
		for _, participant := range compose.Participants {
			actors = append(actors, participant.Actor)
			sourceSpecs = append(sourceSpecs, resolveSourceSpec(root, participant.Spec))
		}
		models = append(models, tlcrunner.ModelArtifact{
			Name:        compose.Name,
			Kind:        "compose",
			Actors:      actors,
			SourceSpecs: uniqueSortedStrings(sourceSpecs),
			GoFiles:     composeGoFiles(units, goOutputs, compose),
			TLAFile:     repoRelative(root, filepath.Join(outDir, compose.Name+".tla")),
			CFGFile:     repoRelative(root, filepath.Join(outDir, compose.Name+".cfg")),
			Dir:         outDir,
			TLA:         tlaBytes,
			CFG:         cfgBytes,
		})
	}
	return models, nil
}

func composeGoFiles(units []specUnit, goOutputs []goOutput, compose *nibspecgen.ComposeUnit) []string {
	wanted := map[string]bool{}
	for _, participant := range compose.Participants {
		wanted[participant.Actor] = true
	}
	var files []string
	for index, unit := range units {
		if index >= len(goOutputs) || !wanted[actorName(unit.ir)] {
			continue
		}
		files = append(files, goOutputs[index].rel...)
	}
	return uniqueSortedStrings(files)
}

func verifyModelsWith(root, outDir string, models []tlcrunner.ModelArtifact, opts *runOptions, stdout io.Writer, verifier tlcrunner.Verifier) error {
	lockPath := filepath.Join(outDir, "proofs.lock.json")
	lock, lockErr := tlcrunner.LoadLock(lockPath)
	if lockErr != nil && !os.IsNotExist(lockErr) {
		return fmt.Errorf("load %s: %w", lockPath, lockErr)
	}
	if opts.checkLock {
		if err := tlcrunner.CheckDrift(models, lock, lockPath); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(stdout, "check-lock: %d model(s) match %s\n", len(models), filepath.ToSlash(lockPath))
	}
	var changedPaths []string
	var baseline *tlcrunner.Lock
	if opts.baseRef != "" {
		paths, err := gitDiffNames(root, opts.baseRef)
		if err != nil {
			return err
		}
		changedPaths = paths
		if raw, err := gitShow(root, opts.baseRef, repoRelative(root, lockPath)); err == nil {
			if parsed, parseErr := tlcrunner.ParseLock(raw); parseErr == nil {
				baseline = parsed
			}
		}
	}
	jarPath := tla2tools.ResolveJarPath(root)
	jarSHA, err := tlcrunner.FileSHA256(jarPath)
	if err != nil {
		return fmt.Errorf("hash %s (run scripts/fetch-tla2tools): %w", jarPath, err)
	}
	if verifier == nil && !strings.EqualFold(jarSHA, tla2tools.PinnedSHA256) {
		return fmt.Errorf("tla2tools.jar %s sha256 %s does not match pinned %s; run scripts/fetch-tla2tools to install the pinned jar", jarPath, jarSHA, tla2tools.PinnedSHA256)
	}
	if opts.updateLock && !opts.completeSet && lock != nil && lock.TLA2ToolsSHA256 != jarSHA {
		return fmt.Errorf("tla2tools.jar digest changed from %s to %s; a partial --update-lock cannot reuse existing proofs, rerun with --complete-set to verify the complete model inventory", lock.TLA2ToolsSHA256, jarSHA)
	}
	activeVerifier, cleanup, err := prepareVerifier(root, opts.checkLock, verifier)
	if err != nil {
		return err
	}
	defer cleanup()
	runner := &tlcrunner.SmartRunner{
		Verifier: activeVerifier,
		Out:      stdout,
		Options: tlcrunner.SelectOptions{
			Force:           opts.force,
			TLA2ToolsSHA256: jarSHA,
			Lock:            lock,
			BaseRef:         opts.baseRef,
			ChangedPaths:    changedPaths,
			BaselineLock:    baseline,
		},
	}
	report, err := runner.Execute(context.Background(), models)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stdout, "verify: %d model(s) verified, %d skipped\n", report.Verified, report.Skipped)
	if !opts.updateLock || opts.checkLock {
		return nil
	}
	results := make(map[string]tlcrunner.Result, len(report.Results))
	for _, result := range report.Results {
		results[result.Model] = result
	}
	updated := tlcrunner.UpdateLock(models, results, jarSHA)
	merged := &tlcrunner.Lock{SchemaVersion: 1, TLA2ToolsSHA256: jarSHA, Models: map[string]tlcrunner.LockModel{}}
	current := make(map[string]bool, len(models))
	for _, model := range models {
		current[model.Name] = true
		if _, verified := results[model.Name]; verified {
			merged.Models[model.Name] = updated.Models[model.Name]
			continue
		}
		if lock != nil {
			if existing, ok := lock.Models[model.Name]; ok {
				merged.Models[model.Name] = existing
			}
		}
	}
	if !opts.completeSet && lock != nil {
		for name, record := range lock.Models {
			if !current[name] {
				merged.Models[name] = record
			}
		}
	}
	if err := tlcrunner.SaveLock(lockPath, merged); err != nil {
		return fmt.Errorf("save %s: %w", lockPath, err)
	}
	_, _ = fmt.Fprintf(stdout, "updated %s\n", filepath.ToSlash(lockPath))
	return nil
}

func prepareVerifier(root string, checkLock bool, verifier tlcrunner.Verifier) (tlcrunner.Verifier, func(), error) {
	if verifier == nil {
		runner := &tlcrunner.Runner{RepoRoot: root}
		if strings.TrimSpace(os.Getenv(tlcrunner.MaxHeapEnv)) == "" {
			runner.MaxHeap = "1536m"
		}
		if strings.TrimSpace(os.Getenv(tlcrunner.WorkersEnv)) == "" {
			runner.Workers = "2"
		}
		verifier = runner
	}
	if !checkLock {
		return verifier, func() {}, nil
	}
	stageDir, err := os.MkdirTemp("", "r42-specgen-check-lock-")
	if err != nil {
		return nil, nil, fmt.Errorf("stage regenerated models: %w", err)
	}
	return &stagingVerifier{inner: verifier, dir: stageDir}, func() { _ = os.RemoveAll(stageDir) }, nil
}

type stagingVerifier struct {
	inner tlcrunner.Verifier
	dir   string
}

func (v *stagingVerifier) Verify(ctx context.Context, model tlcrunner.ModelArtifact) (tlcrunner.Result, error) {
	tlaPath := filepath.Join(v.dir, model.Name+".tla")
	cfgPath := filepath.Join(v.dir, model.Name+".cfg")
	if err := os.WriteFile(tlaPath, model.TLA, 0o600); err != nil {
		return tlcrunner.Result{Model: model.Name}, fmt.Errorf("stage %s: %w", model.Name, err)
	}
	if err := os.WriteFile(cfgPath, model.CFG, 0o600); err != nil {
		return tlcrunner.Result{Model: model.Name}, fmt.Errorf("stage %s: %w", model.Name, err)
	}
	staged := model
	staged.Dir = v.dir
	staged.TLAFile = tlaPath
	staged.CFGFile = cfgPath
	return v.inner.Verify(ctx, staged)
}

func actorName(ir *nibspecgen.ActorSpecIR) string {
	if ir.ActorType != "" {
		return ir.ActorType
	}
	return ir.Name
}

func resolvePath(root, path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(root, path)
}

func repoRelative(root, path string) string {
	abs := path
	if !filepath.IsAbs(abs) {
		if resolved, err := filepath.Abs(path); err == nil {
			abs = resolved
		}
	}
	rel, err := filepath.Rel(root, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return filepath.ToSlash(abs)
	}
	return filepath.ToSlash(rel)
}

func canonicalPath(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		return filepath.Clean(abs)
	}
	return filepath.Clean(path)
}

func resolveSourceSpec(root, path string) string {
	return repoRelative(root, canonicalPath(path))
}

func uniqueSortedStrings(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}

func repoRelativeFiles(root, dir string, files map[string][]byte) []string {
	if dir == "" {
		return nil
	}
	names := sortedKeys(files)
	rel := make([]string, 0, len(names))
	for _, name := range names {
		rel = append(rel, filepath.ToSlash(filepath.Join(repoRelative(root, dir), name)))
	}
	return rel
}

func sortedKeys(files map[string][]byte) []string {
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func printRunSummary(units []specUnit, composeUnits []*nibspecgen.ComposeUnit, stdout io.Writer) {
	for _, unit := range units {
		_, _ = fmt.Fprintf(stdout, "%s: %s OK (%d action(s), %d ctrl field(s), %d Domain method(s), %d Effects method(s))\n",
			unit.ir.Name, unit.ir.File, len(unit.ir.Actions), len(unit.ir.CtrlFields), len(unit.ir.DomainMethods), len(unit.ir.EffectsMethods))
	}
	for _, unit := range composeUnits {
		_, _ = fmt.Fprintf(stdout, "%s: %s OK (%d wire(s), %d outbox route(s), %d reply domain(s), %d participant(s))\n",
			unit.Name, unit.File, len(unit.Wires), len(unit.Outboxes), len(unit.ReplyDomains), len(unit.Participants))
	}
}

var (
	gitDiffNames = defaultGitDiffNames
	gitShow      = defaultGitShow
)

func defaultGitDiffNames(root, baseRef string) ([]string, error) {
	out, err := gitOutput(root, "diff", "--name-only", baseRef+"...HEAD")
	if err != nil {
		return nil, err
	}
	var paths []string
	for line := range strings.SplitSeq(out, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			paths = append(paths, line)
		}
	}
	return paths, nil
}

func defaultGitShow(root, baseRef, path string) ([]byte, error) {
	out, err := gitOutput(root, "show", baseRef+":"+path)
	if err != nil {
		return nil, err
	}
	return []byte(out), nil
}

func gitOutput(root string, args ...string) (string, error) {
	cmd := exec.CommandContext(context.Background(), "git", args...)
	cmd.Dir = root
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}
