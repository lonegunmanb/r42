package specgen

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"

	"github.com/lonegunmanb/sofa/nib/tlcrunner"
)

const stubJarBytes = "stub-tla2tools-jar-bytes"

func TestMain(m *testing.M) { goleak.VerifyTestMain(m) }

type stubVerifier struct {
	calls  atomic.Int64
	states int64
}

func (s *stubVerifier) Verify(_ context.Context, model tlcrunner.ModelArtifact) (tlcrunner.Result, error) {
	s.calls.Add(1)
	states := s.states
	if states == 0 {
		states = 3
	}
	return tlcrunner.Result{
		Model:          model.Name,
		ExitCode:       0,
		DistinctStates: states,
		Stdout:         "No error has been found",
	}, nil
}

func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	require.NoError(t, err)
	for {
		if _, statErr := os.Stat(filepath.Join(dir, "go.mod")); statErr == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		require.NotEqual(t, parent, dir, "go.mod not found above %s", dir)
		dir = parent
	}
}

func fixtureSpec(t *testing.T, name string) string {
	t.Helper()
	return filepath.Join(repoRoot(t), "tools", "specgen", "testdata", name, "spec.go")
}

func writeStubJar(t *testing.T, root string) string {
	t.Helper()
	jarPath := filepath.Join(root, "tools", "tla", "tla2tools.jar")
	require.NoError(t, os.MkdirAll(filepath.Dir(jarPath), 0o755))
	require.NoError(t, os.WriteFile(jarPath, []byte(stubJarBytes), 0o644))
	return jarPath
}

func runSpecgen(t *testing.T, opts Options, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := opts.Run(args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func readDirFiles(dir string) (map[string][]byte, error) {
	snapshot := map[string][]byte{}
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return snapshot, nil
	}
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		raw, readErr := os.ReadFile(filepath.Join(dir, entry.Name()))
		if readErr != nil {
			return nil, readErr
		}
		snapshot[entry.Name()] = raw
	}
	return snapshot, nil
}

func snapshotDir(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	snapshot, err := readDirFiles(dir)
	require.NoError(t, err)
	return snapshot
}

func TestSpecgen_DefaultModuleImportsAreNibOnly(t *testing.T) {
	t.Parallel()

	imports := DefaultModuleImports()
	require.Equal(t, map[string]string{
		"actorrt":  "github.com/lonegunmanb/sofa/nib/actorrt",
		"protocol": "github.com/lonegunmanb/sofa/nib/protocol",
		"turnrt":   "github.com/lonegunmanb/sofa/nib/turnrt",
		"actor":    "github.com/dapr/go-sdk/actor",
	}, imports)
	for qualifier, importPath := range imports {
		assert.NotContains(t, importPath, "sofa/internal", qualifier)
		assert.NotContains(t, importPath, "sofa/cmd", qualifier)
		assert.NotContains(t, importPath, "sofa/tools", qualifier)
		assert.NotContains(t, importPath, "sofa/pkg", qualifier)
		assert.True(t,
			strings.HasPrefix(importPath, "github.com/lonegunmanb/sofa/nib/") || importPath == "github.com/dapr/go-sdk/actor",
			"qualifier %s points at %s", qualifier, importPath)
	}
}

func TestSpecgen_CLIFlagsAndCheckLockReadOnly(t *testing.T) {
	t.Parallel()

	validSpec := fixtureSpec(t, "valid")
	invalidSpec := fixtureSpec(t, "invalid")

	t.Run("flag validation and exit codes", func(t *testing.T) {
		t.Parallel()

		cases := []struct {
			name     string
			args     []string
			wantCode int
			wantErr  string
		}{
			{name: "no args", args: nil, wantCode: 2, wantErr: "--spec is required"},
			{name: "unknown flag", args: []string{"--bogus"}, wantCode: 2, wantErr: "flag provided but not defined"},
			{name: "empty spec value", args: []string{"--spec", ""}, wantCode: 2, wantErr: "requires a non-empty path"},
			{name: "empty compose value", args: []string{"--compose", ""}, wantCode: 2, wantErr: "requires a non-empty path"},
			{name: "go-out requires single spec", args: []string{"--go-out", "out", "--spec", "a_spec.go", "--spec", "b_spec.go"}, wantCode: 2, wantErr: "single --spec"},
			{name: "go-out rejects compose", args: []string{"--go-out", "out", "--spec", "a_spec.go", "--compose", "b_compose.go"}, wantCode: 2, wantErr: "cannot be combined with --compose"},
			{name: "update-lock requires verify", args: []string{"--spec", "a_spec.go", "--update-lock"}, wantCode: 2, wantErr: "require --verify"},
			{name: "check-lock requires verify", args: []string{"--spec", "a_spec.go", "--check-lock"}, wantCode: 2, wantErr: "require --verify"},
			{name: "base-ref requires verify", args: []string{"--spec", "a_spec.go", "--base-ref", "main"}, wantCode: 2, wantErr: "require --verify"},
			{name: "force requires verify", args: []string{"--spec", "a_spec.go", "--force"}, wantCode: 2, wantErr: "require --verify"},
			{name: "complete-set requires update-lock", args: []string{"--spec", "a_spec.go", "--verify", "--complete-set"}, wantCode: 2, wantErr: "requires --update-lock"},
			{name: "empty go-out", args: []string{"--spec", "a_spec.go", "--go-out", ""}, wantCode: 2, wantErr: "non-empty directory"},
			{name: "empty tla-out", args: []string{"--spec", "a_spec.go", "--tla-out", ""}, wantCode: 2, wantErr: "non-empty directory"},
			{name: "missing spec", args: []string{"--spec", filepath.Join(t.TempDir(), "missing_spec.go"), "--check"}, wantCode: 1},
			{name: "valid check", args: []string{"--spec", validSpec, "--check"}, wantCode: 0},
			{name: "invalid check", args: []string{"--spec", invalidSpec, "--check"}, wantCode: 1, wantErr: "[SPEC001]"},
		}
		for _, testCase := range cases {
			t.Run(testCase.name, func(t *testing.T) {
				t.Parallel()

				code, stdout, stderr := runSpecgen(t, Options{RepoRoot: repoRoot(t)}, testCase.args...)
				assert.Equal(t, testCase.wantCode, code, "stdout=%s stderr=%s", stdout, stderr)
				if testCase.wantErr != "" {
					assert.Contains(t, stderr, testCase.wantErr)
				}
				if testCase.wantCode == 0 {
					assert.Contains(t, stdout, "Counter")
				}
			})
		}
	})

	t.Run("check writes nothing", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		goOut := filepath.Join(root, "go-out")
		tlaOut := filepath.Join(root, "tla-out")
		code, _, stderr := runSpecgen(t, Options{RepoRoot: root},
			"--spec", validSpec, "--check", "--go-out", goOut, "--tla-out", tlaOut)
		require.Equal(t, 0, code, stderr)
		assert.NoDirExists(t, goOut)
		assert.NoDirExists(t, tlaOut)
	})

	t.Run("go-out generates nib-only imports", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		goOut := filepath.Join(root, "go-out")
		code, _, stderr := runSpecgen(t, Options{RepoRoot: root}, "--spec", validSpec, "--go-out", goOut)
		require.Equal(t, 0, code, stderr)
		entries := snapshotDir(t, goOut)
		require.Contains(t, entries, "domain_iface.gen.go")
		require.Contains(t, entries, "counter_actor.gen.go")
		for name, raw := range entries {
			assert.NotContains(t, string(raw), "sofa/internal", name)
		}
		assert.Contains(t, string(entries["counter_actor.gen.go"]), "github.com/dapr/go-sdk/actor")
	})

	t.Run("check-lock is read-only and honors zero-second cache and force", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		writeStubJar(t, root)
		tlaOut := filepath.Join(root, "verification", "tla", "generated")

		code, _, stderr := runSpecgen(t, Options{RepoRoot: root}, "--spec", validSpec, "--tla-out", tlaOut)
		require.Equal(t, 0, code, stderr)
		require.FileExists(t, filepath.Join(tlaOut, "Counter.tla"))
		require.FileExists(t, filepath.Join(tlaOut, "Counter.cfg"))

		tlaBytes, err := os.ReadFile(filepath.Join(tlaOut, "Counter.tla"))
		require.NoError(t, err)
		cfgBytes, err := os.ReadFile(filepath.Join(tlaOut, "Counter.cfg"))
		require.NoError(t, err)
		jarSHA, err := tlcrunner.FileSHA256(filepath.Join(root, "tools", "tla", "tla2tools.jar"))
		require.NoError(t, err)
		lock := &tlcrunner.Lock{
			SchemaVersion:   1,
			TLA2ToolsSHA256: jarSHA,
			Models: map[string]tlcrunner.LockModel{
				"Counter": {
					Kind:           "single",
					Actors:         []string{"CounterActor"},
					SourceSpecs:    []string{validSpec},
					TLAFile:        "verification/tla/generated/Counter.tla",
					CFGFile:        "verification/tla/generated/Counter.cfg",
					ArtifactSHA256: tlcrunner.ComputeModelArtifactSHA256(tlaBytes, cfgBytes),
					DistinctStates: 3,
				},
			},
		}
		lockPath := filepath.Join(tlaOut, "proofs.lock.json")
		require.NoError(t, tlcrunner.SaveLock(lockPath, lock))
		before := snapshotDir(t, tlaOut)

		verifier := &stubVerifier{}
		code, stdout, stderr := runSpecgen(t, Options{RepoRoot: root, Verifier: verifier},
			"--spec", validSpec, "--tla-out", tlaOut, "--verify", "--check-lock")
		require.Equal(t, 0, code, stderr)
		assert.Contains(t, stdout, "check-lock: 1 model(s) match")
		assert.Equal(t, int64(0), verifier.calls.Load(), "matching lock must skip TLC")
		assert.Equal(t, before, snapshotDir(t, tlaOut), "--check-lock must not write to the generated tree")

		code, _, stderr = runSpecgen(t, Options{RepoRoot: root, Verifier: verifier},
			"--spec", validSpec, "--tla-out", tlaOut, "--verify", "--check-lock", "--force")
		require.Equal(t, 0, code, stderr)
		assert.Equal(t, int64(1), verifier.calls.Load(), "--force must run TLC exactly once")
		assert.Equal(t, before, snapshotDir(t, tlaOut), "--check-lock --force must not write to the generated tree")

		// Hand-editing the generated .tla must fail the anti-forgery gate.
		require.NoError(t, os.WriteFile(filepath.Join(tlaOut, "Counter.tla"), append(tlaBytes, []byte("\n// hand edit\n")...), 0o644))
		code, _, stderr = runSpecgen(t, Options{RepoRoot: root, Verifier: verifier},
			"--spec", validSpec, "--tla-out", tlaOut, "--verify", "--check-lock")
		require.Equal(t, 1, code)
		assert.Contains(t, stderr, "hand-edited")
		assert.Equal(t, int64(1), verifier.calls.Load(), "disk drift must fail before TLC runs")

		// A missing ledger fails closed and is never recreated in check-lock mode.
		require.NoError(t, os.WriteFile(filepath.Join(tlaOut, "Counter.tla"), tlaBytes, 0o644))
		require.NoError(t, os.Remove(lockPath))
		code, _, stderr = runSpecgen(t, Options{RepoRoot: root, Verifier: verifier},
			"--spec", validSpec, "--tla-out", tlaOut, "--verify", "--check-lock")
		require.Equal(t, 1, code)
		assert.Contains(t, stderr, "proofs.lock.json")
		assert.NoFileExists(t, lockPath)
	})

	t.Run("update-lock verifies once then caches", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		writeStubJar(t, root)
		tlaOut := filepath.Join(root, "verification", "tla", "generated")
		verifier := &stubVerifier{}

		args := []string{"--spec", validSpec, "--tla-out", tlaOut, "--verify", "--update-lock"}
		code, stdout, stderr := runSpecgen(t, Options{RepoRoot: root, Verifier: verifier}, args...)
		require.Equal(t, 0, code, stderr)
		assert.Contains(t, stdout, "verify: 1 model(s) verified, 0 skipped")
		assert.Equal(t, int64(1), verifier.calls.Load())
		lockPath := filepath.Join(tlaOut, "proofs.lock.json")
		lock, err := tlcrunner.LoadLock(lockPath)
		require.NoError(t, err)
		require.Contains(t, lock.Models, "Counter")
		assert.Equal(t, int64(3), lock.Models["Counter"].DistinctStates)
		lockBytes, err := os.ReadFile(lockPath)
		require.NoError(t, err)

		code, stdout, stderr = runSpecgen(t, Options{RepoRoot: root, Verifier: verifier}, args...)
		require.Equal(t, 0, code, stderr)
		assert.Contains(t, stdout, "verify: 0 model(s) verified, 1 skipped")
		assert.Equal(t, int64(1), verifier.calls.Load(), "second run must hit the fingerprint cache")
		afterBytes, err := os.ReadFile(lockPath)
		require.NoError(t, err)
		assert.Equal(t, lockBytes, afterBytes)
	})
}

func TestSpecgen_Adversarial(t *testing.T) {
	t.Parallel()

	validSpec := fixtureSpec(t, "valid")
	invalidSpec := fixtureSpec(t, "invalid")

	// Probe 1: concurrent codegen into independent directories is byte-for-byte
	// deterministic.
	t.Run("probe 1 parallel deterministic codegen", func(t *testing.T) {
		t.Parallel()

		const runs = 4
		results := make([]map[string][]byte, runs)
		errs := make([]error, runs)
		var wait sync.WaitGroup
		for index := range runs {
			wait.Go(func() {
				root := t.TempDir()
				goOut := filepath.Join(root, "go")
				tlaOut := filepath.Join(root, "tla")
				var stdout, stderr bytes.Buffer
				code := Options{RepoRoot: root}.Run(
					[]string{"--spec", validSpec, "--go-out", goOut, "--tla-out", tlaOut},
					&stdout, &stderr,
				)
				if code != 0 {
					errs[index] = fmt.Errorf("specgen exited %d: %s", code, stderr.String())
					return
				}
				combined := map[string][]byte{}
				goFiles, err := readDirFiles(goOut)
				if err != nil {
					errs[index] = err
					return
				}
				tlaFiles, err := readDirFiles(tlaOut)
				if err != nil {
					errs[index] = err
					return
				}
				for name, raw := range goFiles {
					combined["go/"+name] = raw
				}
				for name, raw := range tlaFiles {
					combined["tla/"+name] = raw
				}
				results[index] = combined
			})
		}
		wait.Wait()
		for _, err := range errs {
			require.NoError(t, err)
		}
		require.NotEmpty(t, results[0])
		for index := 1; index < runs; index++ {
			assert.Equal(t, results[0], results[index])
		}
	})

	// Probe 2: an invalid spec exits 1 and leaves no generated artifacts behind.
	t.Run("probe 2 invalid spec rollback", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		goOut := filepath.Join(root, "go")
		tlaOut := filepath.Join(root, "tla")
		code, _, stderr := runSpecgen(t, Options{RepoRoot: root},
			"--spec", invalidSpec, "--go-out", goOut, "--tla-out", tlaOut)
		require.Equal(t, 1, code)
		assert.Contains(t, stderr, "[SPEC001]")
		assert.NoDirExists(t, goOut)
		assert.NoDirExists(t, tlaOut)
	})

	// Probe 3: an independent verifier counter proves the cache skips TLC while
	// --force invokes it once.
	t.Run("probe 3 verifier counter cache and force", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		writeStubJar(t, root)
		tlaOut := filepath.Join(root, "verification", "tla", "generated")
		verifier := &stubVerifier{}

		code, _, stderr := runSpecgen(t, Options{RepoRoot: root, Verifier: verifier},
			"--spec", validSpec, "--tla-out", tlaOut, "--verify", "--update-lock")
		require.Equal(t, 0, code, stderr)
		assert.Equal(t, int64(1), verifier.calls.Load())

		code, _, stderr = runSpecgen(t, Options{RepoRoot: root, Verifier: verifier},
			"--spec", validSpec, "--tla-out", tlaOut, "--verify", "--check-lock")
		require.Equal(t, 0, code, stderr)
		assert.Equal(t, int64(1), verifier.calls.Load(), "cache hit must not call Verify")

		code, _, stderr = runSpecgen(t, Options{RepoRoot: root, Verifier: verifier},
			"--spec", validSpec, "--tla-out", tlaOut, "--verify", "--check-lock", "--force")
		require.Equal(t, 0, code, stderr)
		assert.Equal(t, int64(2), verifier.calls.Load(), "--force must call Verify once")
	})

	// Probe 4: --check-lock never creates, deletes or rewrites files in the
	// generated tree even when models are absent on disk.
	t.Run("probe 4 check-lock preserves generated tree", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		writeStubJar(t, root)
		tlaOut := filepath.Join(root, "verification", "tla", "generated")
		require.NoError(t, os.MkdirAll(tlaOut, 0o755))
		sentinel := filepath.Join(tlaOut, "sentinel.txt")
		require.NoError(t, os.WriteFile(sentinel, []byte("keep"), 0o644))
		before := snapshotDir(t, tlaOut)

		verifier := &stubVerifier{}
		code, _, stderr := runSpecgen(t, Options{RepoRoot: root, Verifier: verifier},
			"--spec", validSpec, "--tla-out", tlaOut, "--verify", "--check-lock")
		require.Equal(t, 1, code)
		assert.Contains(t, stderr, "proofs.lock.json")
		assert.Equal(t, before, snapshotDir(t, tlaOut))
		assert.Equal(t, int64(0), verifier.calls.Load())
	})

	// Probe 5: both build-ignored scripts vet cleanly and the zero-spec verify
	// script exits 0 in an isolated module without touching the jar.
	t.Run("probe 5 scripts vet and zero spec skip", func(t *testing.T) {
		t.Parallel()

		root := repoRoot(t)
		for _, script := range []string{"./scripts/fetch-tla2tools.go", "./scripts/verify-tla.go"} {
			command := exec.CommandContext(t.Context(), "go", "vet", script)
			command.Dir = root
			output, err := command.CombinedOutput()
			require.NoError(t, err, "go vet %s failed: %s", script, output)
		}

		workDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(workDir, "go.mod"),
			[]byte("module example.com/zero-spec-test\n\ngo 1.27.3\n"), 0o600))
		binName := "verify-tla-bin"
		if runtime.GOOS == "windows" {
			binName += ".exe"
		}
		bin := filepath.Join(workDir, binName)
		build := exec.CommandContext(t.Context(), "go", "build", "-o", bin, "./scripts/verify-tla.go")
		build.Dir = root
		output, err := build.CombinedOutput()
		require.NoError(t, err, "build verify-tla.go failed: %s", output)

		invalidJar := filepath.Join(workDir, "must-not-be-touched.jar")
		runScript := func(args ...string) (int, string) {
			t.Helper()
			command := exec.CommandContext(t.Context(), bin, args...)
			command.Dir = workDir
			command.Env = append(os.Environ(),
				"TLA2TOOLS_JAR="+invalidJar,
				"R42_TLA2TOOLS_URL=http://127.0.0.1:1/never",
			)
			combined, runErr := command.CombinedOutput()
			if runErr == nil {
				return 0, string(combined)
			}
			var exitErr *exec.ExitError
			require.ErrorAs(t, runErr, &exitErr, "output: %s", combined)
			return exitErr.ExitCode(), string(combined)
		}

		code, outputText := runScript()
		require.Equal(t, 0, code, outputText)
		assert.Contains(t, outputText, "verify-tla: 0 formal specs under contracts/actors; skipping")
		assert.NoFileExists(t, invalidJar, "zero-spec discovery must not touch TLA2TOOLS_JAR")

		require.NoError(t, os.MkdirAll(filepath.Join(workDir, "contracts", "actors"), 0o755))
		code, outputText = runScript()
		require.Equal(t, 0, code, outputText)
		assert.Contains(t, outputText, "verify-tla: 0 formal specs under contracts/actors; skipping")
		assert.NoFileExists(t, invalidJar)

		code, outputText = runScript("--force", "--help")
		require.Equal(t, 0, code, outputText)
		assert.Contains(t, outputText, "Usage of verify-tla")
		assert.NotContains(t, outputText, "0 formal specs", "--help must exit before discovery")

		code, outputText = runScript("main")
		assert.Equal(t, 2, code, outputText)
		assert.Contains(t, outputText, `unexpected argument "main"`)
	})
}

type recordingVerifier struct {
	mu     sync.Mutex
	calls  atomic.Int64
	models []tlcrunner.ModelArtifact
}

func (r *recordingVerifier) Verify(_ context.Context, model tlcrunner.ModelArtifact) (tlcrunner.Result, error) {
	r.calls.Add(1)
	r.mu.Lock()
	r.models = append(r.models, model)
	r.mu.Unlock()
	return tlcrunner.Result{
		Model:          model.Name,
		ExitCode:       0,
		DistinctStates: 7,
		Stdout:         "No error has been found",
	}, nil
}

func (r *recordingVerifier) count() int64 { return r.calls.Load() }

func (r *recordingVerifier) snapshot() []tlcrunner.ModelArtifact {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]tlcrunner.ModelArtifact(nil), r.models...)
}

func writeIsolatedModule(t *testing.T, root string) {
	t.Helper()
	srcRoot := repoRoot(t)
	for _, name := range []string{"go.mod", "go.sum"} {
		raw, err := os.ReadFile(filepath.Join(srcRoot, name))
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(root, name), raw, 0o600))
	}
}

func writeSpecFixture(t *testing.T, root, relDir, moduleName, bound string) string {
	t.Helper()
	src, err := os.ReadFile(fixtureSpec(t, "valid"))
	require.NoError(t, err)
	pkgName := filepath.Base(relDir)
	actorType := strings.ToUpper(pkgName[:1]) + pkgName[1:] + "Actor"
	content := string(src)
	content = strings.Replace(content, "package valid", "package "+pkgName, 1)
	content = strings.Replace(content, "name=Counter", "name="+moduleName, 1)
	content = strings.Replace(content, "type=CounterActor", "type="+actorType, 1)
	content = strings.Replace(content, "package=valid", "package="+pkgName, 1)
	content = strings.Replace(content, "MaxStep = 2", "MaxStep = "+bound, 1)
	content = strings.Replace(content, "<= 2", "<="+bound, 2)
	path := filepath.Join(root, relDir, "spec.go")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func generatedActorFile(t *testing.T, dir string) string {
	t.Helper()
	entries := snapshotDir(t, dir)
	var names []string
	for name := range entries {
		if strings.HasSuffix(name, "_actor.gen.go") || strings.HasSuffix(name, "_machine.gen.go") {
			names = append(names, name)
		}
	}
	require.Len(t, names, 1, "expected one generated actor file in %s", dir)
	return filepath.Join(dir, names[0])
}

func TestSpecgen_FullInventoryLockRefresh(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeIsolatedModule(t, root)
	specA := writeSpecFixture(t, root, "a", "Counter", "2")
	specB := writeSpecFixture(t, root, "b", "Second", "3")
	writeStubJar(t, root)
	tlaOut := filepath.Join(root, "verification", "tla", "generated")
	verifier := &recordingVerifier{}

	code, _, stderr := runSpecgen(t, Options{RepoRoot: root, Verifier: verifier},
		"--spec", specA, "--spec", specB, "--tla-out", tlaOut, "--verify", "--update-lock")
	require.Equal(t, 0, code, stderr)
	require.Equal(t, int64(2), verifier.count())
	lockPath := filepath.Join(tlaOut, "proofs.lock.json")
	lock, err := tlcrunner.LoadLock(lockPath)
	require.NoError(t, err)
	require.Contains(t, lock.Models, "Counter")
	require.Contains(t, lock.Models, "Second")
	require.Positive(t, lock.Models["Counter"].DistinctStates)
	require.Positive(t, lock.Models["Second"].DistinctStates)
	counterRecord := lock.Models["Counter"]

	// A partial per-model update must preserve the unrelated live record.
	code, _, stderr = runSpecgen(t, Options{RepoRoot: root, Verifier: verifier},
		"--spec", specA, "--tla-out", tlaOut, "--verify", "--update-lock")
	require.Equal(t, 0, code, stderr)
	require.Equal(t, int64(2), verifier.count(), "cached partial update must not invoke TLC")
	lock, err = tlcrunner.LoadLock(lockPath)
	require.NoError(t, err)
	require.Contains(t, lock.Models, "Second", "partial update must preserve unrelated live record")
	assert.Positive(t, lock.Models["Second"].DistinctStates)

	// A complete-set refresh after B is removed must drop the stale record and
	// retain A's cached proof without invoking TLC again.
	require.NoError(t, os.Remove(specB))
	code, _, stderr = runSpecgen(t, Options{RepoRoot: root, Verifier: verifier},
		"--spec", specA, "--tla-out", tlaOut, "--verify", "--update-lock", "--complete-set")
	require.Equal(t, 0, code, stderr)
	require.Equal(t, int64(2), verifier.count(), "complete-set refresh must retain cached proof")
	lock, err = tlcrunner.LoadLock(lockPath)
	require.NoError(t, err)
	assert.Equal(t, map[string]tlcrunner.LockModel{"Counter": counterRecord}, lock.Models)

	code, _, stderr = runSpecgen(t, Options{RepoRoot: root, Verifier: verifier},
		"--spec", specA, "--tla-out", tlaOut, "--verify", "--check-lock")
	require.Equal(t, 0, code, stderr)
	require.Equal(t, int64(2), verifier.count(), "default check must hit cache after refresh")
}

func TestSpecgen_DuplicateModelIdentity(t *testing.T) {
	t.Parallel()

	t.Run("conflicting module names reject before writes", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		writeIsolatedModule(t, root)
		specA := writeSpecFixture(t, root, "a", "Counter", "2")
		specC := writeSpecFixture(t, root, "c", "Counter", "3")
		writeStubJar(t, root)
		tlaOut := filepath.Join(root, "verification", "tla", "generated")
		verifier := &recordingVerifier{}

		code, _, stderr := runSpecgen(t, Options{RepoRoot: root, Verifier: verifier},
			"--spec", specA, "--spec", specC, "--tla-out", tlaOut, "--verify", "--update-lock")
		require.Equal(t, 1, code)
		assert.Contains(t, stderr, "duplicate")
		assert.Contains(t, stderr, repoRelative(root, specA))
		assert.Contains(t, stderr, repoRelative(root, specC))
		assert.Equal(t, int64(0), verifier.count(), "conflicting models must not reach TLC")
		assert.NoDirExists(t, tlaOut, "conflicting models must not write outputs")
	})

	t.Run("identical repeats dedupe and distinct names verify once", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		writeIsolatedModule(t, root)
		specA := writeSpecFixture(t, root, "a", "Counter", "2")
		specB := writeSpecFixture(t, root, "b", "Second", "3")
		writeStubJar(t, root)
		tlaOut := filepath.Join(root, "verification", "tla", "generated")
		verifier := &recordingVerifier{}

		code, _, stderr := runSpecgen(t, Options{RepoRoot: root, Verifier: verifier},
			"--spec", specA, "--spec", specA, "--spec", specB, "--tla-out", tlaOut, "--verify", "--update-lock")
		require.Equal(t, 0, code, stderr)
		require.Equal(t, int64(2), verifier.count(), "each distinct model must reach TLC exactly once")
		names := map[string]int{}
		for _, model := range verifier.snapshot() {
			names[model.Name]++
		}
		assert.Equal(t, map[string]int{"Counter": 1, "Second": 1}, names)
	})

	t.Run("actor and compose sharing a module name reject", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		writeIsolatedModule(t, root)
		specA := writeSpecFixture(t, root, "a", "Counter", "2")
		composeDir := filepath.Join(root, "contracts", "actors")
		require.NoError(t, os.MkdirAll(composeDir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(composeDir, "controller_spec.go"), []byte(
			"package actors\n\n//sofa:actor name=Controller type=Controller package=controller domain_type=ControllerDomain\n",
		), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(composeDir, "task_spec.go"), []byte(
			"package actors\n\n//sofa:actor name=Task type=TaskActor package=task domain_type=TaskDomain\n",
		), 0o600))
		composePath := filepath.Join(composeDir, "controller_task_compose.go")
		require.NoError(t, os.WriteFile(composePath, []byte(`package actors

//sofa:compose name=Counter pattern=controller_task specs=controller_spec.go,task_spec.go
//tla:model_set Tasks = {t1, t2}
//tla:bound MaxTime = 8
//tla:bound MaxExecutions = 2
//tla:bound SubmitDeadline = 2
//tla:bound ResultHorizon = 7
//tla:logical_clock name=Now max=MaxTime

func ComposeControllerAndTask(c, ctrl, task any) {
	actorspec.WireRPC(c, ctrl.SubmitTask, task.OnSubmitTask)
	actorspec.WireRPC(c, ctrl.AckTerminal, task.OnAckTerminal)
	actorspec.WireOutbox(c, "TaskActor", "TASK_TO_CONTROLLER", "Controller", "OnTaskComplete")
}
`), 0o600))
		writeStubJar(t, root)
		tlaOut := filepath.Join(root, "verification", "tla", "generated")
		verifier := &recordingVerifier{}

		code, _, stderr := runSpecgen(t, Options{RepoRoot: root, Verifier: verifier},
			"--spec", specA, "--compose", composePath, "--tla-out", tlaOut, "--verify", "--update-lock")
		require.Equal(t, 1, code, stderr)
		assert.Contains(t, stderr, "duplicate")
		assert.Contains(t, stderr, repoRelative(root, specA))
		assert.Contains(t, stderr, repoRelative(root, composePath))
		assert.Equal(t, int64(0), verifier.count(), "actor/compose name collision must not reach TLC")
		assert.NoDirExists(t, tlaOut)
	})
}

func TestSpecgen_DefaultGoDriftAndBaseRefSelection(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeIsolatedModule(t, root)
	specA := writeSpecFixture(t, root, "a", "Counter", "2")
	specB := writeSpecFixture(t, root, "b", "Second", "3")
	specC := writeSpecFixture(t, root, "c", "Third", "4")
	writeStubJar(t, root)
	goOutA := filepath.Join(root, "internal", "actor", "gen", "a")
	goOutB := filepath.Join(root, "internal", "actor", "gen", "b")
	tlaOut := filepath.Join(root, "verification", "tla", "generated")

	verifier := &recordingVerifier{}
	for _, step := range []struct{ spec, goOut string }{
		{specA, goOutA},
		{specB, goOutB},
	} {
		code, _, stderr := runSpecgen(t, Options{RepoRoot: root, Verifier: verifier},
			"--spec", step.spec, "--go-out", step.goOut, "--tla-out", tlaOut, "--verify", "--update-lock")
		require.Equal(t, 0, code, stderr)
	}
	code, _, stderr := runSpecgen(t, Options{RepoRoot: root, Verifier: verifier},
		"--spec", specC, "--tla-out", tlaOut, "--verify", "--update-lock")
	require.Equal(t, 0, code, stderr)

	actorFileA := generatedActorFile(t, goOutA)
	originalActorA, err := os.ReadFile(actorFileA)
	require.NoError(t, err)
	beforeB := snapshotDir(t, goOutB)
	require.NoError(t, os.WriteFile(actorFileA, append(append([]byte{}, originalActorA...), []byte("\n// Manual edit\n")...), 0o600))
	editedA := snapshotDir(t, goOutA)

	checkArgs := []string{"--spec", specA, "--spec", specB, "--spec", specC, "--tla-out", tlaOut, "--verify", "--check-lock"}
	verifier2 := &recordingVerifier{}
	code, _, stderr = runSpecgen(t, Options{RepoRoot: root, Verifier: verifier2}, checkArgs...)
	require.Equal(t, 1, code)
	assert.Contains(t, stderr, "generated Go drifted")
	assert.Contains(t, stderr, filepath.ToSlash(actorFileA))
	assert.Equal(t, int64(0), verifier2.count(), "Go drift must fail before TLC")
	assert.Equal(t, editedA, snapshotDir(t, goOutA), "--check-lock must not rewrite generated Go")
	assert.Equal(t, beforeB, snapshotDir(t, goOutB))

	require.NoError(t, os.WriteFile(actorFileA, originalActorA, 0o600))
	code, _, stderr = runSpecgen(t, Options{RepoRoot: root, Verifier: verifier2}, checkArgs...)
	require.Equal(t, 0, code, stderr)
	assert.Equal(t, int64(0), verifier2.count(), "clean default check must hit cache and tolerate TLA-only models")

	forceArgs := append(append([]string{}, checkArgs[:len(checkArgs)-1]...), "--force")
	verifier3 := &recordingVerifier{}
	code, _, stderr = runSpecgen(t, Options{RepoRoot: root, Verifier: verifier3}, forceArgs...)
	require.Equal(t, 0, code, stderr)
	require.Equal(t, int64(3), verifier3.count())
	models := verifier3.snapshot()
	byName := map[string]tlcrunner.ModelArtifact{}
	for _, model := range models {
		byName[model.Name] = model
	}
	assert.Contains(t, byName["Counter"].GoFiles, "internal/actor/gen/a/domain_iface.gen.go")
	assert.Contains(t, byName["Counter"].GoFiles, "internal/actor/gen/a/a_actor.gen.go")
	assert.Contains(t, byName["Second"].GoFiles, "internal/actor/gen/b/domain_iface.gen.go")
	assert.Empty(t, byName["Third"].GoFiles, "TLA-only model must have no Go files")

	lockPath := filepath.Join(tlaOut, "proofs.lock.json")
	lock, err := tlcrunner.LoadLock(lockPath)
	require.NoError(t, err)
	decisions := tlcrunner.SelectAffectedModels(models, tlcrunner.SelectOptions{
		Lock:         lock,
		BaselineLock: lock,
		ChangedPaths: []string{"internal/actor/gen/a/a_actor.gen.go"},
	})
	decisionByName := map[string]bool{}
	for _, decision := range decisions {
		decisionByName[decision.Name] = decision.Verify
	}
	assert.True(t, decisionByName["Counter"], "generated Go-only change must select its model")
	assert.False(t, decisionByName["Second"])
	assert.False(t, decisionByName["Third"])

	origDiff, origShow := gitDiffNames, gitShow
	t.Cleanup(func() {
		gitDiffNames, gitShow = origDiff, origShow
	})
	lockRaw, err := os.ReadFile(lockPath)
	require.NoError(t, err)
	gitDiffNames = func(_, _ string) ([]string, error) {
		return []string{"internal/actor/gen/a/a_actor.gen.go"}, nil
	}
	gitShow = func(_, _, _ string) ([]byte, error) {
		return lockRaw, nil
	}
	verifier4 := &recordingVerifier{}
	code, _, stderr = runSpecgen(t, Options{RepoRoot: root, Verifier: verifier4},
		"--spec", specA, "--spec", specB, "--spec", specC,
		"--tla-out", tlaOut, "--verify", "--check-lock", "--base-ref", "main")
	require.Equal(t, 0, code, stderr)
	require.Equal(t, int64(1), verifier4.count(), "Go-only base-ref change must verify only the affected model")
	assert.Equal(t, "Counter", verifier4.snapshot()[0].Name)
}

func TestSpecgen_TLAOnlySkipsFailingGoBackend(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeIsolatedModule(t, root)
	spec := writeSpecFixture(t, root, "a", "Counter", "2")
	source, err := os.ReadFile(spec)
	require.NoError(t, err)
	source = append(source, []byte(`
//sofa:rpc method=Record req=AdvanceRequest resp=RecordResponse
func OnRecord(s *actorspec.Ctx, ctrl *CounterCtrl, dom CounterDomain, req AdvanceRequest) RecordResponse {
	s.SingleFlight()
	s.Require(!ctrl.Done)
	dom.RecordAdvance(req.WorkerID)
	return RecordResponse{Recorded: true}
}

type RecordResponse struct { Recorded bool }
`)...)
	require.NoError(t, os.WriteFile(spec, source, 0o600))
	writeStubJar(t, root)
	tlaOut := filepath.Join(root, "verification", "tla", "generated")

	verifier := &recordingVerifier{}
	code, _, stderr := runSpecgen(t, Options{RepoRoot: root, Verifier: verifier},
		"--spec", spec, "--tla-out", tlaOut, "--verify", "--update-lock")
	require.Equal(t, 0, code, stderr)
	require.Equal(t, int64(1), verifier.count(), "TLA-only verification must reach the verifier")

	lockPath := filepath.Join(tlaOut, "proofs.lock.json")
	lock, err := tlcrunner.LoadLock(lockPath)
	require.NoError(t, err)
	require.Contains(t, lock.Models, "Counter")
	require.Positive(t, lock.Models["Counter"].DistinctStates)

	checkVerifier := &recordingVerifier{}
	code, _, stderr = runSpecgen(t, Options{RepoRoot: root, Verifier: checkVerifier},
		"--spec", spec, "--tla-out", tlaOut, "--verify", "--check-lock")
	require.Equal(t, 0, code, stderr)
	assert.Equal(t, int64(0), checkVerifier.count(), "read-only check must use the recorded proof")

	goOut := filepath.Join(root, "internal", "actor", "gen", "a")
	code, _, stderr = runSpecgen(t, Options{RepoRoot: root, Verifier: verifier},
		"--spec", spec, "--go-out", goOut)
	require.Equal(t, 1, code)
	assert.Contains(t, stderr, "different request/response types")
}

func TestSpecgen_DefaultGoPackageOwnership(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeIsolatedModule(t, root)
	fixture, err := os.ReadFile(fixtureSpec(t, "valid"))
	require.NoError(t, err)
	writeSpec := func(relDir, fileName, moduleName, actorType string) string {
		t.Helper()
		content := strings.Replace(string(fixture), "name=Counter", "name="+moduleName, 1)
		content = strings.Replace(content, "type=CounterActor", "type="+actorType, 1)
		path := filepath.Join(root, relDir, fileName)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
		return path
	}
	specCounter := writeSpec("a", "counter_spec.go", "Counter", "CounterActor")
	specSecond := writeSpec("b", "second_spec.go", "Second", "SecondActor")
	writeStubJar(t, root)
	goOut := filepath.Join(root, "internal", "actor", "gen", "valid")
	tlaOut := filepath.Join(root, "verification", "tla", "generated")

	verifier := &recordingVerifier{}
	code, _, stderr := runSpecgen(t, Options{RepoRoot: root, Verifier: verifier},
		"--spec", specCounter, "--go-out", goOut, "--tla-out", tlaOut, "--verify", "--update-lock")
	require.Equal(t, 0, code, stderr)
	code, _, stderr = runSpecgen(t, Options{RepoRoot: root, Verifier: verifier},
		"--spec", specSecond, "--tla-out", tlaOut, "--verify", "--update-lock")
	require.Equal(t, 0, code, stderr)
	require.Equal(t, int64(2), verifier.count())

	checkArgs := []string{
		"--spec", specCounter, "--spec", specSecond,
		"--tla-out", tlaOut, "--verify", "--check-lock",
	}
	checkVerifier := &recordingVerifier{}
	code, _, stderr = runSpecgen(t, Options{RepoRoot: root, Verifier: checkVerifier}, checkArgs...)
	require.Equal(t, 0, code, stderr)
	assert.Equal(t, int64(0), checkVerifier.count(), "TLA-only actor must not inherit another actor's Go package")

	actorFile := generatedActorFile(t, goOut)
	require.Equal(t, "counter_actor.gen.go", filepath.Base(actorFile))
	originalActor, err := os.ReadFile(actorFile)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(actorFile, append(append([]byte{}, originalActor...), []byte("\n// Manual edit\n")...), 0o600))
	edited := snapshotDir(t, goOut)

	code, _, stderr = runSpecgen(t, Options{RepoRoot: root, Verifier: checkVerifier}, checkArgs...)
	require.Equal(t, 1, code)
	assert.Contains(t, stderr, "generated Go drifted")
	assert.Contains(t, stderr, filepath.ToSlash(actorFile))
	assert.Equal(t, int64(0), checkVerifier.count())
	assert.Equal(t, edited, snapshotDir(t, goOut), "check-lock must not rewrite generated Go")

	require.NoError(t, os.WriteFile(actorFile, originalActor, 0o600))
	require.NoError(t, os.Remove(actorFile))
	missingSnapshot := snapshotDir(t, goOut)
	code, _, stderr = runSpecgen(t, Options{RepoRoot: root, Verifier: checkVerifier}, checkArgs...)
	require.Equal(t, 1, code)
	assert.Contains(t, stderr, "missing")
	assert.Contains(t, stderr, filepath.ToSlash(actorFile))
	assert.Equal(t, int64(0), checkVerifier.count())
	assert.Equal(t, missingSnapshot, snapshotDir(t, goOut), "missing counter file must not be recreated")
}

func TestSpecgen_SpecDirectorySourcePath(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeIsolatedModule(t, root)
	specA := writeSpecFixture(t, root, "a", "Counter", "2")
	writeStubJar(t, root)
	verifier := &recordingVerifier{}
	dirOut := filepath.Join(root, "dir-out")

	code, _, stderr := runSpecgen(t, Options{RepoRoot: root, Verifier: verifier},
		"--spec", filepath.Dir(specA), "--tla-out", dirOut, "--verify", "--update-lock")
	require.Equal(t, 0, code, stderr)
	require.Equal(t, int64(1), verifier.count())
	lock, err := tlcrunner.LoadLock(filepath.Join(dirOut, "proofs.lock.json"))
	require.NoError(t, err)
	require.Contains(t, lock.Models, "Counter")
	assert.Equal(t, []string{"a/spec.go"}, lock.Models["Counter"].SourceSpecs)
	models := verifier.snapshot()
	require.Len(t, models, 1)
	assert.Equal(t, []string{"a/spec.go"}, models[0].SourceSpecs)

	decisions := tlcrunner.SelectAffectedModels(models, tlcrunner.SelectOptions{
		Lock:         lock,
		BaselineLock: lock,
		ChangedPaths: []string{"a/spec.go"},
	})
	require.Len(t, decisions, 1)
	assert.True(t, decisions[0].Verify, "directory spec must record the exact parsed source file")
	unrelated := tlcrunner.SelectAffectedModels(models, tlcrunner.SelectOptions{
		Lock:         lock,
		BaselineLock: lock,
		ChangedPaths: []string{"a/other.go"},
	})
	require.Len(t, unrelated, 1)
	assert.False(t, unrelated[0].Verify, "unrelated path must not select the model")

	// Single-file spelling control.
	verifier2 := &recordingVerifier{}
	fileOut := filepath.Join(root, "file-out")
	code, _, stderr = runSpecgen(t, Options{RepoRoot: root, Verifier: verifier2},
		"--spec", specA, "--tla-out", fileOut, "--verify", "--update-lock")
	require.Equal(t, 0, code, stderr)
	fileLock, err := tlcrunner.LoadLock(filepath.Join(fileOut, "proofs.lock.json"))
	require.NoError(t, err)
	assert.Equal(t, []string{"a/spec.go"}, fileLock.Models["Counter"].SourceSpecs)
	require.Len(t, verifier2.snapshot(), 1)
	assert.Equal(t, []string{"a/spec.go"}, verifier2.snapshot()[0].SourceSpecs)
}

func TestSpecgen_PinnedJarEnforcement(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeIsolatedModule(t, root)
	specA := writeSpecFixture(t, root, "a", "Counter", "2")
	repoJar := writeStubJar(t, root)
	tlaOut := filepath.Join(root, "verification", "tla", "generated")
	seed := &recordingVerifier{}
	code, _, stderr := runSpecgen(t, Options{RepoRoot: root, Verifier: seed},
		"--spec", specA, "--tla-out", tlaOut, "--verify", "--update-lock")
	require.Equal(t, 0, code, stderr)
	lockPath := filepath.Join(tlaOut, "proofs.lock.json")
	lockBefore, err := os.ReadFile(lockPath)
	require.NoError(t, err)

	externalJar := filepath.Join(root, "external-tla2tools.jar")
	jarBytes, err := os.ReadFile(repoJar)
	require.NoError(t, err)
	require.NoError(t, os.Remove(repoJar))
	require.NoError(t, os.WriteFile(externalJar, jarBytes, 0o600))

	binName := "specgen-bin"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	bin := filepath.Join(root, binName)
	build := exec.CommandContext(t.Context(), "go", "build", "-o", bin, "./tools/specgen/cmd/specgen")
	build.Dir = repoRoot(t)
	output, err := build.CombinedOutput()
	require.NoError(t, err, "build specgen CLI: %s", output)

	runCLI := func(args ...string) (int, string) {
		t.Helper()
		command := exec.CommandContext(t.Context(), bin, args...)
		command.Dir = root
		command.Env = append(os.Environ(),
			"TLA2TOOLS_JAR="+externalJar,
			"R42_TLA2TOOLS_URL=http://127.0.0.1:1/never",
		)
		var stdout, stderr bytes.Buffer
		command.Stdout = &stdout
		command.Stderr = &stderr
		runErr := command.Run()
		if runErr == nil {
			return 0, stdout.String() + stderr.String()
		}
		var exitErr *exec.ExitError
		require.ErrorAs(t, runErr, &exitErr)
		return exitErr.ExitCode(), stdout.String() + stderr.String()
	}

	for _, mode := range []string{"--check-lock", "--update-lock"} {
		exitCode, combined := runCLI("--spec", "a/spec.go", "--tla-out", "verification/tla/generated", "--verify", mode)
		assert.Equal(t, 1, exitCode, "mode %s: %s", mode, combined)
		assert.Contains(t, combined, "pinned", "mode %s", mode)
		afterLock, readErr := os.ReadFile(lockPath)
		require.NoError(t, readErr)
		assert.Equal(t, lockBefore, afterLock, "mode %s must leave the lock untouched", mode)
		afterJar, readErr := os.ReadFile(externalJar)
		require.NoError(t, readErr)
		assert.Equal(t, jarBytes, afterJar, "mode %s must leave the external jar untouched", mode)
	}
	exitCode, combined := runCLI("--spec", "a/spec.go", "--tla-out", "verification/tla/generated", "--verify", "--check-lock", "--force")
	assert.Equal(t, 1, exitCode)
	assert.Contains(t, combined, "pinned")

	// Repo-local precedence: when a repository-local jar exists it wins over
	// TLA2TOOLS_JAR and is the digest that gets validated.
	require.NoError(t, os.WriteFile(repoJar, []byte("repo-local-corrupt"), 0o600))
	exitCode, combined = runCLI("--spec", "a/spec.go", "--tla-out", "verification/tla/generated", "--verify", "--check-lock")
	assert.Equal(t, 1, exitCode)
	assert.Contains(t, combined, repoJar)
}

func TestSpecgen_JarRestampPartial(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeIsolatedModule(t, root)
	specA := writeSpecFixture(t, root, "a", "Counter", "2")
	specB := writeSpecFixture(t, root, "b", "Second", "3")
	jarPath := writeStubJar(t, root)
	require.NoError(t, os.WriteFile(jarPath, []byte("jar-j1"), 0o600))
	tlaOut := filepath.Join(root, "verification", "tla", "generated")
	lockPath := filepath.Join(tlaOut, "proofs.lock.json")
	verifier := &recordingVerifier{}

	code, _, stderr := runSpecgen(t, Options{RepoRoot: root, Verifier: verifier},
		"--spec", specA, "--spec", specB, "--tla-out", tlaOut, "--verify", "--update-lock")
	require.Equal(t, 0, code, stderr)
	require.Equal(t, int64(2), verifier.count())
	lockBefore, err := os.ReadFile(lockPath)
	require.NoError(t, err)

	require.NoError(t, os.WriteFile(jarPath, []byte("jar-j2"), 0o600))
	jarSHA2, err := tlcrunner.FileSHA256(jarPath)
	require.NoError(t, err)

	partial := &recordingVerifier{}
	code, _, stderr = runSpecgen(t, Options{RepoRoot: root, Verifier: partial},
		"--spec", specA, "--tla-out", tlaOut, "--verify", "--update-lock")
	require.Equal(t, 1, code, "partial cross-digest update must fail closed")
	assert.Contains(t, stderr, "complete")
	afterReject, err := os.ReadFile(lockPath)
	require.NoError(t, err)
	assert.Equal(t, lockBefore, afterReject, "rejected partial update must leave the lock untouched")

	full := &recordingVerifier{}
	code, _, stderr = runSpecgen(t, Options{RepoRoot: root, Verifier: full},
		"--spec", specA, "--spec", specB, "--tla-out", tlaOut, "--verify", "--update-lock", "--complete-set")
	require.Equal(t, 0, code, stderr)
	require.Equal(t, int64(2), full.count(), "full refresh must verify both models under the new jar")
	lock, err := tlcrunner.LoadLock(lockPath)
	require.NoError(t, err)
	assert.Equal(t, jarSHA2, lock.TLA2ToolsSHA256)
	require.Contains(t, lock.Models, "Counter")
	require.Contains(t, lock.Models, "Second")
	assert.Positive(t, lock.Models["Counter"].DistinctStates)
	assert.Positive(t, lock.Models["Second"].DistinctStates)

	// Same-digest partial updates must still preserve unrelated live proofs.
	cached := &recordingVerifier{}
	code, _, stderr = runSpecgen(t, Options{RepoRoot: root, Verifier: cached},
		"--spec", specA, "--tla-out", tlaOut, "--verify", "--update-lock")
	require.Equal(t, 0, code, stderr)
	assert.Equal(t, int64(0), cached.count(), "same-digest partial update must reuse cached A")
	lock, err = tlcrunner.LoadLock(lockPath)
	require.NoError(t, err)
	require.Contains(t, lock.Models, "Second", "same-digest partial update must preserve B")
	assert.Positive(t, lock.Models["Second"].DistinctStates)
}

func TestSpecgen_CheckFlagConflicts(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeIsolatedModule(t, root)
	specA := writeSpecFixture(t, root, "a", "Counter", "2")
	writeStubJar(t, root)
	tlaOut := filepath.Join(root, "verification", "tla", "generated")
	verifier := &recordingVerifier{}

	for _, args := range [][]string{
		{"--spec", specA, "--check", "--verify", "--check-lock", "--force"},
		{"--spec", specA, "--check", "--verify", "--update-lock"},
	} {
		code, _, stderr := runSpecgen(t, Options{RepoRoot: root, Verifier: verifier}, args...)
		assert.Equal(t, 2, code, "args=%v stderr=%s", args, stderr)
		assert.Contains(t, stderr, "--check")
		assert.Equal(t, int64(0), verifier.count(), "conflicting --check must not run TLC")
		assert.NoDirExists(t, tlaOut, "conflicting --check must not write outputs")
	}

	code, _, stderr := runSpecgen(t, Options{RepoRoot: root, Verifier: verifier}, "--spec", specA, "--check")
	assert.Equal(t, 0, code, stderr)
	assert.Equal(t, int64(0), verifier.count())

	code, _, stderr = runSpecgen(t, Options{RepoRoot: root, Verifier: verifier},
		"--spec", specA, "--tla-out", tlaOut, "--verify", "--check-lock")
	assert.Equal(t, 1, code, stderr)
	assert.Contains(t, stderr, "proofs.lock.json")
	assert.Equal(t, int64(0), verifier.count())
	assert.NoFileExists(t, filepath.Join(tlaOut, "proofs.lock.json"))
}
