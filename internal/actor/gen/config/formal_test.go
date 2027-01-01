//go:build formal

package config

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lonegunmanb/sofa/nib/tlcrunner"

	"github.com/lonegunmanb/r42/tools/tla2tools"
)

type countingConfigTLCVerifier struct {
	runner *tlcrunner.Runner
	calls  atomic.Int64
}

func (c *countingConfigTLCVerifier) Verify(ctx context.Context, model tlcrunner.ModelArtifact) (tlcrunner.Result, error) {
	c.calls.Add(1)
	if c.runner == nil {
		return tlcrunner.Result{}, fmt.Errorf("unexpected TLC verification of model %s", model.Name)
	}
	return c.runner.Verify(ctx, model)
}

func loadConfigModel(repoRoot string) (tlcrunner.ModelArtifact, error) {
	generatedDir := filepath.Join(repoRoot, filepath.FromSlash(tlcrunner.GeneratedRelDir))
	tlaPath := filepath.Join(generatedDir, "Config.tla")
	cfgPath := filepath.Join(generatedDir, "Config.cfg")
	tlaBytes, err := os.ReadFile(tlaPath)
	if err != nil {
		return tlcrunner.ModelArtifact{}, err
	}
	cfgBytes, err := os.ReadFile(cfgPath)
	if err != nil {
		return tlcrunner.ModelArtifact{}, err
	}
	return tlcrunner.ModelArtifact{
		Name:        "Config",
		Kind:        "single",
		Actors:      []string{"ConfigActor"},
		SourceSpecs: []string{filepath.Join(repoRoot, "contracts", "actors", "config_spec.go")},
		GoFiles: []string{
			filepath.Join(repoRoot, "internal", "actor", "gen", "config", "domain_iface.gen.go"),
			filepath.Join(repoRoot, "internal", "actor", "gen", "config", "config_actor.gen.go"),
		},
		TLAFile: tlaPath,
		CFGFile: cfgPath,
		Dir:     generatedDir,
		TLA:     tlaBytes,
		CFG:     cfgBytes,
	}, nil
}

func validateConfigProofLock(model tlcrunner.ModelArtifact, lockPath string, verifier tlcrunner.Verifier) (tlcrunner.Report, error) {
	lock, err := tlcrunner.LoadLock(lockPath)
	if err != nil {
		return tlcrunner.Report{}, err
	}
	if lock == nil {
		return tlcrunner.Report{}, fmt.Errorf("tlcrunner: %s is missing", lockPath)
	}
	if lock.TLA2ToolsSHA256 != tla2tools.PinnedSHA256 {
		return tlcrunner.Report{}, fmt.Errorf("tlcrunner: %s pins tla2tools %s, want %s", lockPath, lock.TLA2ToolsSHA256, tla2tools.PinnedSHA256)
	}
	if err := tlcrunner.CheckModelDrift([]tlcrunner.ModelArtifact{model}, lock, lockPath); err != nil {
		return tlcrunner.Report{}, err
	}
	smart := &tlcrunner.SmartRunner{
		Verifier: verifier,
		Options: tlcrunner.SelectOptions{
			TLA2ToolsSHA256: tla2tools.PinnedSHA256,
			Lock:            lock,
		},
	}
	return smart.Execute(context.Background(), []tlcrunner.ModelArtifact{model})
}

var (
	provisionOnce   sync.Once
	provisionedRoot string
	provisionErr    error
)

func init() {
	packageTestCleanup = func() {
		if provisionedRoot != "" {
			_ = os.RemoveAll(provisionedRoot)
		}
	}
}

func configFormalRunner(t *testing.T) *tlcrunner.Runner {
	t.Helper()
	repoRoot, err := tlcrunner.FindRepoRoot()
	require.NoError(t, err)
	jarPath := tlcrunner.ResolveJarPath(repoRoot)
	if sum, hashErr := tlcrunner.FileSHA256(jarPath); hashErr == nil && sum == tla2tools.PinnedSHA256 {
		return &tlcrunner.Runner{RepoRoot: repoRoot, MaxHeap: "1536m", Workers: "2"}
	}
	provisionOnce.Do(func() {
		provisionedRoot, provisionErr = os.MkdirTemp("", "r42-config-formal-tla2tools-")
		if provisionErr != nil {
			return
		}
		_, provisionErr = tla2tools.EnsureWithOptions(context.Background(), tla2tools.Options{RepoRoot: provisionedRoot})
	})
	require.NoError(t, provisionErr)
	return &tlcrunner.Runner{RepoRoot: provisionedRoot, MaxHeap: "1536m", Workers: "2"}
}

func TestFormal_ConfigPositive(t *testing.T) {
	t.Parallel()

	repoRoot, err := tlcrunner.FindRepoRoot()
	require.NoError(t, err)
	model, err := loadConfigModel(repoRoot)
	require.NoError(t, err)
	lockPath := filepath.Join(model.Dir, "proofs.lock.json")
	before := snapshotConfigTree(t, model.Dir)

	verifier := &countingConfigTLCVerifier{}
	report, err := validateConfigProofLock(model, lockPath, verifier)
	require.NoError(t, err)
	assert.Zero(t, report.Verified)
	assert.Equal(t, 1, report.Skipped)
	assert.Empty(t, report.Results)
	assert.Zero(t, verifier.calls.Load(), "an unchanged Config model must hit the read-only lock and never invoke TLC")
	require.Len(t, report.Decisions, 1)
	assert.False(t, report.Decisions[0].Verify)
	assert.Equal(t, tlcrunner.SkipMessage, report.Decisions[0].Reason)
	assert.Equal(t, before, snapshotConfigTree(t, model.Dir), "positive verification must not mutate generated artifacts")

	lock, err := tlcrunner.LoadLock(lockPath)
	require.NoError(t, err)
	require.NotNil(t, lock)
	assert.Equal(t, tla2tools.PinnedSHA256, lock.TLA2ToolsSHA256)
	record, ok := lock.Models["Config"]
	require.True(t, ok)
	assert.Positive(t, record.DistinctStates)
	assert.LessOrEqual(t, record.DistinctStates, int64(50_000), "Config model must stay within the 50k-state budget")
}

func TestFormal_ConfigPositive_DriftRejected(t *testing.T) {
	t.Parallel()

	repoRoot, err := tlcrunner.FindRepoRoot()
	require.NoError(t, err)
	model, err := loadConfigModel(repoRoot)
	require.NoError(t, err)
	lock, err := tlcrunner.LoadLock(filepath.Join(model.Dir, "proofs.lock.json"))
	require.NoError(t, err)
	require.NotNil(t, lock)

	lockPath := filepath.Join(t.TempDir(), "proofs.lock.json")
	shared := cloneConfigLock(lock)
	require.NoError(t, tlcrunner.SaveLock(lockPath, shared))

	verifier := &countingConfigTLCVerifier{}
	report, err := validateConfigProofLock(model, lockPath, verifier)
	require.NoError(t, err)
	assert.Equal(t, 1, report.Skipped)
	assert.Zero(t, verifier.calls.Load())

	altered := cloneConfigLock(shared)
	record := altered.Models["Config"]
	record.ArtifactSHA256 = strings.Repeat("b", 64)
	altered.Models["Config"] = record
	require.NoError(t, tlcrunner.SaveLock(lockPath, altered))
	_, err = validateConfigProofLock(model, lockPath, verifier)
	require.Error(t, err)
	assert.Zero(t, verifier.calls.Load())

	missing := cloneConfigLock(shared)
	delete(missing.Models, "Config")
	require.NoError(t, tlcrunner.SaveLock(lockPath, missing))
	_, err = validateConfigProofLock(model, lockPath, verifier)
	require.Error(t, err)
	assert.Zero(t, verifier.calls.Load())
}

func TestFormal_ConfigNegativeControl_ClusterDevFallback(t *testing.T) {
	t.Parallel()

	runMutatedConfigModel(t, func(src string) string {
		return replaceConfigExactlyOnce(t, src,
			`((state.mode = "DEV") /\ ~(state.secret_present[req_secret_key]))`,
			`(~(state.secret_present[req_secret_key]))`)
	}, "Inv_ClusterNeverUsesDevFallback")
}

func TestFormal_ConfigNegativeControl_DeletedRunTombstoneBypass(t *testing.T) {
	t.Parallel()

	runMutatedConfigModel(t, func(src string) string {
		return replaceConfigAll(t, src,
			`((req_scope # "RUN") \/ ~(state.run_scope_deleted[req_run_id]))`,
			`(TRUE)`)
	}, "Inv_DeletedRunHasNoActiveVars")
}

func TestFormal_ConfigNegativeControl_RevisionBound(t *testing.T) {
	t.Parallel()

	runMutatedConfigModel(t, func(src string) string {
		src = replaceConfigExactlyOnce(t, src,
			`revision : 0..MaxRevision`,
			`revision : 0..(MaxRevision + 1)`)
		return replaceConfigExactlyOnce(t, src,
			`ClampMaxRevision(v) == IF v <= MaxRevision THEN v ELSE MaxRevision`,
			`ClampMaxRevision(v) == IF v <= MaxRevision + 1 THEN v ELSE MaxRevision + 1`)
	}, "Inv_RevisionBounded")
}

func runMutatedConfigModel(t *testing.T, mutate func(string) string, wantViolation string) {
	t.Helper()

	repoRoot, err := tlcrunner.FindRepoRoot()
	require.NoError(t, err)
	model, err := loadConfigModel(repoRoot)
	require.NoError(t, err)
	runner := configFormalRunner(t)
	mutatedTLA := mutateConfigTLA(t, model.TLA, mutate)
	mutatedModel := writeMutatedConfigModel(t, model, mutatedTLA, model.CFG)

	result, err := runner.Verify(t.Context(), mutatedModel)
	require.NoError(t, err)
	assert.NotZero(t, result.ExitCode)
	assert.Contains(t, result.Stdout+result.Stderr, fmt.Sprintf("Invariant %s is violated", wantViolation))
}

func mutateConfigTLA(t *testing.T, original []byte, mutate func(string) string) []byte {
	t.Helper()
	mutated := mutate(string(original))
	require.NotEqual(t, string(original), mutated)
	return []byte(mutated)
}

func replaceConfigExactlyOnce(t *testing.T, src, old, replacement string) string {
	t.Helper()
	require.Equal(t, 1, strings.Count(src, old), "expected exactly one occurrence of %q", old)
	return strings.Replace(src, old, replacement, 1)
}

func replaceConfigAll(t *testing.T, src, old, replacement string) string {
	t.Helper()
	require.NotZero(t, strings.Count(src, old), "expected at least one occurrence of %q", old)
	return strings.ReplaceAll(src, old, replacement)
}

func cloneConfigLock(lock *tlcrunner.Lock) *tlcrunner.Lock {
	cloned := &tlcrunner.Lock{
		SchemaVersion:   lock.SchemaVersion,
		TLA2ToolsSHA256: lock.TLA2ToolsSHA256,
		Models:          make(map[string]tlcrunner.LockModel, len(lock.Models)),
	}
	for name, record := range lock.Models {
		cloned.Models[name] = record
	}
	return cloned
}

func snapshotConfigTree(t *testing.T, root string) map[string]string {
	t.Helper()
	entries := map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		entries[rel] = fmt.Sprintf("%v:%d:%d", entry.IsDir(), info.Size(), info.ModTime().UnixNano())
		return nil
	})
	require.NoError(t, err)
	return entries
}

func writeMutatedConfigModel(t *testing.T, base tlcrunner.ModelArtifact, tlaBytes, cfgBytes []byte) tlcrunner.ModelArtifact {
	t.Helper()
	dir := t.TempDir()
	tlaPath := filepath.Join(dir, "Config.tla")
	cfgPath := filepath.Join(dir, "Config.cfg")
	require.NoError(t, os.WriteFile(tlaPath, tlaBytes, 0o600))
	require.NoError(t, os.WriteFile(cfgPath, cfgBytes, 0o600))

	mutated := base
	mutated.Dir = dir
	mutated.TLAFile = tlaPath
	mutated.CFGFile = cfgPath
	mutated.TLA = tlaBytes
	mutated.CFG = cfgBytes
	return mutated
}
