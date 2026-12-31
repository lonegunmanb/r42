// Package qualityscope defines the scope of incremental Go quality checks for r42.
package qualityscope

import (
	"path"
	"sort"
	"strings"
)

var (
	docPrefixes = []string{"docs/", "specs/", ".specify/", ".agents/"}
	fullExact   = map[string]bool{
		"go.mod":                          true,
		"go.sum":                          true,
		"scripts/check-go-quality.go":     true,
		"scripts/slow-test-allowlist.txt": true,
		"scripts/deadcode-allowlist.txt":  true,
	}
	fullPrefixes   = []string{"internal/spec/"}
	formalExact    = map[string]bool{"scripts/verify-tla.go": true}
	formalPrefixes = []string{"contracts/actors/", "tools/specgen/", "verification/tla/"}
)

// Selection captures the computed lint, test, and formal verification scope.
type Selection struct {
	Full           bool
	LintAll        bool
	NonDocChanged  bool
	RunFormalCheck bool
	AddDirs        []string
}

// PackageMeta describes a Go package's directory and direct import edges.
type PackageMeta struct {
	Dir          string
	ImportPath   string
	Imports      []string
	TestImports  []string
	XTestImports []string
}

// OverlapChecks configures whole-program analyzers executed concurrently with go test.
type OverlapChecks struct {
	Deadcode    bool
	HooksPurity bool
	FormalLock  bool
}

// PureGoEnv returns a fresh environment slice with CGO_ENABLED forced to 0.
func PureGoEnv(env []string) []string {
	clean := make([]string, 0, len(env)+1)
	for _, entry := range env {
		key, _, ok := strings.Cut(entry, "=")
		if ok && strings.EqualFold(key, "CGO_ENABLED") {
			continue
		}
		clean = append(clean, entry)
	}
	return append(clean, "CGO_ENABLED=0")
}

// IsDocOnly reports whether filePath belongs solely to documentation, specs, or agent metadata.
func IsDocOnly(filePath string) bool {
	return isDocOnlyNormalized(normalizePath(filePath))
}

// Select classifies a slice of git-changed file paths into incremental or full gate targets.
func Select(changed []string) Selection {
	if len(changed) == 0 {
		return Selection{Full: true, LintAll: true, NonDocChanged: true}
	}
	var selection Selection
	dirs := make(map[string]bool)
	for _, rawPath := range changed {
		normalized := normalizePath(rawPath)
		if isFullTrigger(normalized) {
			selection.Full = true
		}
		if normalized == ".golangci.yml" {
			selection.LintAll = true
		}
		if isFormalTrigger(normalized) {
			selection.RunFormalCheck = true
		}
		if isDocOnlyNormalized(normalized) {
			continue
		}
		selection.NonDocChanged = true
		dirs[packageDir(normalized)] = true
	}
	selection.AddDirs = sortedKeys(dirs)
	return selection
}

// ExpandReverseDeps computes the transitive reverse-dependency closure of seedDirs.
func ExpandReverseDeps(pkgs []PackageMeta, seedDirs []string) (relTargets []string, fullFallback bool) {
	byDir := make(map[string]PackageMeta, len(pkgs))
	byImport := make(map[string]string, len(pkgs))
	for _, pkg := range pkgs {
		dir := normalizeDir(pkg.Dir)
		byDir[dir] = pkg
		if pkg.ImportPath != "" {
			byImport[pkg.ImportPath] = dir
		}
	}
	seeds := make([]string, 0, len(seedDirs))
	for _, seed := range seedDirs {
		dir := normalizeDir(seed)
		if _, ok := byDir[dir]; !ok {
			return nil, true
		}
		seeds = append(seeds, dir)
	}
	reverse := buildReverseGraph(pkgs, byImport)
	visited := make(map[string]bool, len(pkgs))
	queue := make([]string, 0, len(seeds))
	for _, seed := range seeds {
		if !visited[seed] {
			visited[seed] = true
			queue = append(queue, seed)
		}
	}
	for head := 0; head < len(queue); head++ {
		for _, dependent := range reverse[queue[head]] {
			if visited[dependent] {
				continue
			}
			visited[dependent] = true
			queue = append(queue, dependent)
		}
	}
	targets := make([]string, 0, len(visited))
	for dir := range visited {
		if dir == "." {
			targets = append(targets, ".")
			continue
		}
		targets = append(targets, "./"+dir)
	}
	sort.Strings(targets)
	return targets, false
}

// PlanOverlapChecks returns the concurrent analyzer schedule.
func PlanOverlapChecks(hasHooksPurity bool) OverlapChecks {
	return OverlapChecks{Deadcode: true, HooksPurity: hasHooksPurity, FormalLock: true}
}

func normalizePath(filePath string) string {
	normalized := strings.ReplaceAll(filePath, "\\", "/")
	return strings.TrimPrefix(normalized, "./")
}

func normalizeDir(dir string) string {
	normalized := strings.ReplaceAll(dir, "\\", "/")
	normalized = strings.TrimPrefix(normalized, "./")
	normalized = strings.TrimSuffix(normalized, "/")
	if normalized == "" {
		return "."
	}
	return normalized
}

func isDocOnlyNormalized(normalized string) bool {
	if strings.HasSuffix(normalized, ".md") {
		return true
	}
	return hasAnyPrefix(normalized, docPrefixes)
}

func isFullTrigger(normalized string) bool {
	return fullExact[normalized] || hasAnyPrefix(normalized, fullPrefixes)
}

func isFormalTrigger(normalized string) bool {
	return formalExact[normalized] || hasAnyPrefix(normalized, formalPrefixes)
}

func hasAnyPrefix(value string, prefixes []string) bool {
	for _, prefix := range prefixes {
		if strings.HasPrefix(value, prefix) {
			return true
		}
	}
	return false
}

func packageDir(normalized string) string {
	if strings.HasPrefix(normalized, "testdata/") {
		return "."
	}
	if before, _, ok := strings.Cut(normalized, "/testdata/"); ok {
		return before
	}
	return path.Dir(normalized)
}

func sortedKeys(set map[string]bool) []string {
	if len(set) == 0 {
		return nil
	}
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func buildReverseGraph(pkgs []PackageMeta, importToDir map[string]string) map[string][]string {
	reverse := make(map[string][]string, len(pkgs))
	seen := make(map[string]map[string]bool, len(pkgs))
	for _, pkg := range pkgs {
		importer := normalizeDir(pkg.Dir)
		addEdges(reverse, seen, importToDir, importer, pkg.Imports)
		addEdges(reverse, seen, importToDir, importer, pkg.TestImports)
		addEdges(reverse, seen, importToDir, importer, pkg.XTestImports)
	}
	for dep := range reverse {
		sort.Strings(reverse[dep])
	}
	return reverse
}

func addEdges(
	reverse map[string][]string,
	seen map[string]map[string]bool,
	importToDir map[string]string,
	importer string,
	imports []string,
) {
	for _, imp := range imports {
		dep, ok := importToDir[imp]
		if !ok || dep == importer {
			continue
		}
		if seen[dep] == nil {
			seen[dep] = make(map[string]bool)
		}
		if seen[dep][importer] {
			continue
		}
		seen[dep][importer] = true
		reverse[dep] = append(reverse[dep], importer)
	}
}
