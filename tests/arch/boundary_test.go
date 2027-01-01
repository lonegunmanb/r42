// Package arch pins repository-level architecture boundaries as executable tests.
package arch

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lonegunmanb/r42/scripts/qualityscope"
)

const (
	r42Module  = "github.com/lonegunmanb/r42"
	sofaModule = "github.com/lonegunmanb/sofa"
)

var forbiddenSofaRoots = []string{
	sofaModule + "/internal",
	sofaModule + "/cmd",
	sofaModule + "/tools",
	sofaModule + "/pkg",
}

type listedPackage struct {
	ImportPath   string   `json:"ImportPath"`
	Imports      []string `json:"Imports"`
	TestImports  []string `json:"TestImports"`
	XTestImports []string `json:"XTestImports"`
}

func TestArch_NoForbiddenSofaOrCGoImports(t *testing.T) {
	t.Parallel()

	repoRoot := findRepoRoot(t)
	for _, build := range []struct {
		name string
		tags string
	}{
		{name: "default"},
		{name: "integration", tags: "integration"},
	} {
		t.Run(build.name, func(t *testing.T) {
			t.Parallel()

			pkgs, err := listPackages(t, repoRoot, build.tags)
			require.NoError(t, err)
			require.NotEmpty(t, pkgs, "go list must return at least one package")
			require.NoError(t, validateAnchorPackages(pkgs), "go list must include known anchor packages")
			assert.NoError(t, validateBoundaryPackages(pkgs), "repository imports violate the sofa/CGo boundary")
			assert.NoError(t, validateSourceTree(repoRoot), "Go source files violate the sofa/CGo boundary")
		})
	}
}

func TestArch_SingleCmdBinary(t *testing.T) {
	t.Parallel()

	repoRoot := findRepoRoot(t)
	require.NoError(t, validateSingleCmdBinary(filepath.Join(repoRoot, "cmd")))
}

func TestBoundary_Adversarial(t *testing.T) {
	t.Parallel()

	// Probe 1: sibling import fields (Imports/TestImports/XTestImports) are all enforced.
	// Probe 2: sofa/nib/... paths are not confused with forbidden sofa/{internal,cmd,tools,pkg} roots.
	// Probe 3: the cmd/ single-binary guard rejects an extra directory and a stray file.
	// Probe 4: an empty package scan fails deterministically instead of passing blindly.
	// Probe 5: the real repository boundary is re-checked against go list and cmd/.
	// Probe 6: build-filtered source files are rejected even when go list ignores them.

	t.Run("probe 1 sibling import fields and nested test packages", func(t *testing.T) {
		t.Parallel()

		pkgs := []listedPackage{
			{
				ImportPath: r42Module + "/internal/example",
				Imports:    []string{sofaModule + "/internal/actor/run"},
			},
			{
				ImportPath:  r42Module + "/internal/example_test",
				TestImports: []string{sofaModule + "/cmd/sofa"},
			},
			{
				ImportPath:   r42Module + "/internal/example_test",
				XTestImports: []string{"C"},
			},
		}

		err := validateBoundaryPackages(pkgs)
		require.Error(t, err)
		for _, want := range []string{
			r42Module + `/internal/example Imports imports forbidden package "` + sofaModule + `/internal/actor/run"`,
			r42Module + `/internal/example_test TestImports imports forbidden package "` + sofaModule + `/cmd/sofa"`,
			r42Module + `/internal/example_test XTestImports imports forbidden package "C"`,
		} {
			assert.ErrorContains(t, err, want)
		}
	})

	t.Run("probe 2 path prefix collision", func(t *testing.T) {
		t.Parallel()

		allowed := []listedPackage{
			{
				ImportPath: r42Module + "/internal/example",
				Imports:    []string{sofaModule + "/nib/internal/jsoncodec"},
			},
		}
		require.NoError(t, validateBoundaryPackages(allowed))

		for _, forbidden := range []string{
			sofaModule + "/internal/actor/run",
			sofaModule + "/cmd/sofa",
			sofaModule + "/pkg/foo",
			sofaModule + "/tools/foo",
		} {
			pkgs := []listedPackage{
				{
					ImportPath: r42Module + "/internal/example",
					Imports:    []string{forbidden},
				},
			}
			err := validateBoundaryPackages(pkgs)
			require.Error(t, err, "expected %s to be rejected", forbidden)
			assert.ErrorContains(t, err, forbidden)
		}
	})

	t.Run("probe 3 independent cmd judge", func(t *testing.T) {
		t.Parallel()

		validRoot := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(validRoot, "cmd", "r42"), 0o750))
		require.NoError(t, validateSingleCmdBinary(filepath.Join(validRoot, "cmd")))

		extraDirRoot := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(extraDirRoot, "cmd", "r42"), 0o750))
		require.NoError(t, os.MkdirAll(filepath.Join(extraDirRoot, "cmd", "extra-tool"), 0o750))
		require.Error(t, validateSingleCmdBinary(filepath.Join(extraDirRoot, "cmd")))

		strayFileRoot := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(strayFileRoot, "cmd", "r42"), 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(strayFileRoot, "cmd", "stray.go"), []byte("package cmd\n"), 0o600))
		require.Error(t, validateSingleCmdBinary(filepath.Join(strayFileRoot, "cmd")))
	})

	t.Run("probe 4 empty package scan fails deterministically", func(t *testing.T) {
		t.Parallel()

		nilErr := validateBoundaryPackages(nil)
		emptyErr := validateBoundaryPackages([]listedPackage{})
		require.Error(t, nilErr)
		require.Error(t, emptyErr)
		assert.Equal(t, nilErr.Error(), emptyErr.Error())
		assert.Equal(t, "boundary validation failed: go list returned no packages", nilErr.Error())

		treeErr := validateSourceTree(t.TempDir())
		require.Error(t, treeErr)
		assert.Equal(t, "boundary validation failed: no Go source files found", treeErr.Error())
	})

	t.Run("probe 5 real repository boundary", func(t *testing.T) {
		t.Parallel()

		repoRoot := findRepoRoot(t)
		pkgs, err := listPackages(t, repoRoot, "")
		require.NoError(t, err)
		require.NoError(t, validateAnchorPackages(pkgs))
		assert.NoError(t, validateBoundaryPackages(pkgs))
		assert.NoError(t, validateSourceTree(repoRoot))
		assert.NoError(t, validateSingleCmdBinary(filepath.Join(repoRoot, "cmd")))
	})

	t.Run("probe 6 build-filtered imports fail under linux cgo=0", func(t *testing.T) {
		t.Parallel()

		fixtureRoot := t.TempDir()
		writeFixtureFile(t, fixtureRoot, "go.mod", "module "+r42Module+"\n\ngo 1.27.3\n")
		writeFixtureFile(t, fixtureRoot, "cmd/r42/main.go", "package main\n\nfunc main() {}\n")
		writeFixtureFile(t, fixtureRoot, "internal/brand/brand.go", "package brand\n")
		writeFixtureFile(t, fixtureRoot, "internal/bridge/bridge.go", "package bridge\n")
		writeFixtureFile(t, fixtureRoot, "internal/bridge/native_integration.go", `//go:build integration

package bridge

import "C"

func NativeSize() int { return int(C.sizeof_int) }
`)
		writeFixtureFile(t, fixtureRoot, "internal/bridge/bridge_windows_test.go", `package bridge_test

import (
	"testing"

	"github.com/lonegunmanb/sofa/tools/linters/nibboundary"
)

func TestAnalyzer(t *testing.T) {
	t.Parallel()
	if nibboundary.Analyzer == nil {
		t.Fatal("missing analyzer")
	}
}
`)

		env := setEnv(qualityscope.PureGoEnv(os.Environ()), "GOOS", "linux")
		env = setEnv(env, "GOWORK", "off")
		pkgs, err := listPackagesEnv(t, fixtureRoot, "integration", env)
		require.NoError(t, err)
		require.NoError(t, validateAnchorPackages(pkgs))
		require.NoError(t, validateBoundaryPackages(pkgs), "fixture files must be excluded from the live go list graph")

		err = validateSourceTree(fixtureRoot)
		require.Error(t, err)
		require.ErrorContains(t, err, `"C"`)
		require.ErrorContains(t, err, sofaModule+"/tools/linters/nibboundary")
	})
}

func findRepoRoot(t *testing.T) string {
	t.Helper()

	dir, err := os.Getwd()
	require.NoError(t, err)
	for {
		if _, statErr := os.Stat(filepath.Join(dir, "go.mod")); statErr == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("could not locate go.mod above tests/arch")
		}
		dir = parent
	}
}

func listPackages(t *testing.T, repoRoot, tags string) ([]listedPackage, error) {
	t.Helper()

	return listPackagesEnv(t, repoRoot, tags, qualityscope.PureGoEnv(os.Environ()))
}

func listPackagesEnv(t *testing.T, repoRoot, tags string, env []string) ([]listedPackage, error) {
	t.Helper()

	args := []string{"list", "-json"}
	if tags != "" {
		args = append(args, "-tags="+tags)
	}
	args = append(args, "./...")

	cmd := exec.CommandContext(t.Context(), "go", args...)
	cmd.Dir = repoRoot
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("go %s: %w\n%s", strings.Join(args, " "), err, stderr.String())
	}

	decoder := json.NewDecoder(&stdout)
	var pkgs []listedPackage
	for {
		var pkg listedPackage
		if err := decoder.Decode(&pkg); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, fmt.Errorf("decode go list output: %w", err)
		}
		pkgs = append(pkgs, pkg)
	}
	return pkgs, nil
}

func setEnv(env []string, key, value string) []string {
	out := make([]string, 0, len(env)+1)
	for _, entry := range env {
		k, _, ok := strings.Cut(entry, "=")
		if ok && strings.EqualFold(k, key) {
			continue
		}
		out = append(out, entry)
	}
	return append(out, key+"="+value)
}

func writeFixtureFile(t *testing.T, root, rel, content string) {
	t.Helper()

	path := filepath.Join(root, filepath.FromSlash(rel))
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

func validateAnchorPackages(pkgs []listedPackage) error {
	if len(pkgs) == 0 {
		return errors.New("boundary validation failed: go list returned no packages")
	}
	seen := make(map[string]bool, len(pkgs))
	for _, pkg := range pkgs {
		seen[pkg.ImportPath] = true
	}
	var missing []string
	for _, anchor := range []string{r42Module + "/cmd/r42", r42Module + "/internal/brand"} {
		if !seen[anchor] {
			missing = append(missing, anchor)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("go list missing anchor packages: %s", strings.Join(missing, ", "))
	}
	return nil
}

func validateBoundaryPackages(pkgs []listedPackage) error {
	if len(pkgs) == 0 {
		return errors.New("boundary validation failed: go list returned no packages")
	}
	var violations []string
	for _, pkg := range pkgs {
		for _, group := range []struct {
			field   string
			imports []string
		}{
			{field: "Imports", imports: pkg.Imports},
			{field: "TestImports", imports: pkg.TestImports},
			{field: "XTestImports", imports: pkg.XTestImports},
		} {
			for _, importPath := range group.imports {
				if forbiddenImport(importPath) {
					violations = append(
						violations,
						fmt.Sprintf("%s %s imports forbidden package %q", pkg.ImportPath, group.field, importPath),
					)
				}
			}
		}
	}
	if len(violations) > 0 {
		return fmt.Errorf("boundary violations:\n  %s", strings.Join(violations, "\n  "))
	}
	return nil
}

func validateSourceTree(repoRoot string) error {
	var violations []string
	scanned := 0
	err := filepath.WalkDir(repoRoot, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if path == repoRoot {
				return nil
			}
			name := entry.Name()
			if name == "vendor" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(entry.Name(), ".go") {
			return nil
		}
		scanned++

		rel, err := filepath.Rel(repoRoot, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)

		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return fmt.Errorf("parse %s: %w", rel, err)
		}
		for _, imp := range file.Imports {
			importPath, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				return fmt.Errorf("parse import path in %s: %w", rel, err)
			}
			if forbiddenImport(importPath) {
				violations = append(violations, fmt.Sprintf("%s imports forbidden package %q", rel, importPath))
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("scan Go source tree: %w", err)
	}
	if scanned == 0 {
		return errors.New("boundary validation failed: no Go source files found")
	}
	if len(violations) > 0 {
		sort.Strings(violations)
		return fmt.Errorf("source boundary violations:\n  %s", strings.Join(violations, "\n  "))
	}
	return nil
}

func forbiddenImport(importPath string) bool {
	if importPath == "C" {
		return true
	}
	for _, root := range forbiddenSofaRoots {
		if importPath == root || strings.HasPrefix(importPath, root+"/") {
			return true
		}
	}
	return false
}

func validateSingleCmdBinary(cmdDir string) error {
	entries, err := os.ReadDir(cmdDir)
	if err != nil {
		return fmt.Errorf("read cmd directory %s: %w", cmdDir, err)
	}
	if len(entries) != 1 || !entries[0].IsDir() || entries[0].Name() != "r42" {
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() {
				name += "/"
			}
			names = append(names, name)
		}
		return fmt.Errorf("cmd/ must contain only the r42 directory, got [%s]", strings.Join(names, ", "))
	}
	return nil
}
