//go:build formal

package run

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

type countingRunTLCVerifier struct {
	runner *tlcrunner.Runner
	calls  atomic.Int64
}

func (c *countingRunTLCVerifier) Verify(ctx context.Context, model tlcrunner.ModelArtifact) (tlcrunner.Result, error) {
	c.calls.Add(1)
	if c.runner == nil {
		return tlcrunner.Result{}, fmt.Errorf("unexpected TLC verification of model %s", model.Name)
	}
	return c.runner.Verify(ctx, model)
}

func loadRunModel(repoRoot string) (tlcrunner.ModelArtifact, error) {
	generatedDir := filepath.Join(repoRoot, filepath.FromSlash(tlcrunner.GeneratedRelDir))
	tlaPath := filepath.Join(generatedDir, "Run.tla")
	cfgPath := filepath.Join(generatedDir, "Run.cfg")
	tlaBytes, err := os.ReadFile(tlaPath)
	if err != nil {
		return tlcrunner.ModelArtifact{}, err
	}
	cfgBytes, err := os.ReadFile(cfgPath)
	if err != nil {
		return tlcrunner.ModelArtifact{}, err
	}
	return tlcrunner.ModelArtifact{
		Name:        "Run",
		Kind:        "single",
		Actors:      []string{"RunActor"},
		SourceSpecs: []string{filepath.Join(repoRoot, "contracts", "actors", "run_spec.go")},
		GoFiles: []string{
			filepath.Join(repoRoot, "internal", "actor", "gen", "run", "domain_iface.gen.go"),
			filepath.Join(repoRoot, "internal", "actor", "gen", "run", "run_actor.gen.go"),
		},
		TLAFile: tlaPath,
		CFGFile: cfgPath,
		Dir:     generatedDir,
		TLA:     tlaBytes,
		CFG:     cfgBytes,
	}, nil
}

func validateRunProofLock(model tlcrunner.ModelArtifact, lockPath string, verifier tlcrunner.Verifier) (tlcrunner.Report, error) {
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
	runProvisionOnce   sync.Once
	runProvisionedRoot string
	runProvisionErr    error
)

func init() {
	packageTestCleanup = func() {
		if runProvisionedRoot != "" {
			_ = os.RemoveAll(runProvisionedRoot)
		}
	}
}

func runFormalRunner(t *testing.T) *tlcrunner.Runner {
	t.Helper()
	repoRoot, err := tlcrunner.FindRepoRoot()
	require.NoError(t, err)
	jarPath := tlcrunner.ResolveJarPath(repoRoot)
	if sum, hashErr := tlcrunner.FileSHA256(jarPath); hashErr == nil && sum == tla2tools.PinnedSHA256 {
		return &tlcrunner.Runner{RepoRoot: repoRoot, MaxHeap: "1536m", Workers: "2"}
	}
	runProvisionOnce.Do(func() {
		runProvisionedRoot, runProvisionErr = os.MkdirTemp("", "r42-run-formal-tla2tools-")
		if runProvisionErr != nil {
			return
		}
		_, runProvisionErr = tla2tools.EnsureWithOptions(context.Background(), tla2tools.Options{RepoRoot: runProvisionedRoot})
	})
	require.NoError(t, runProvisionErr)
	return &tlcrunner.Runner{RepoRoot: runProvisionedRoot, MaxHeap: "1536m", Workers: "2"}
}

func TestFormal_RunPositive(t *testing.T) {
	t.Parallel()

	repoRoot, err := tlcrunner.FindRepoRoot()
	require.NoError(t, err)
	model, err := loadRunModel(repoRoot)
	require.NoError(t, err)
	lockPath := filepath.Join(model.Dir, "proofs.lock.json")
	before := snapshotRunTree(t, model.Dir)

	verifier := &countingRunTLCVerifier{}
	report, err := validateRunProofLock(model, lockPath, verifier)
	require.NoError(t, err)
	assert.Zero(t, report.Verified)
	assert.Equal(t, 1, report.Skipped)
	assert.Empty(t, report.Results)
	assert.Zero(t, verifier.calls.Load(), "an unchanged Run model must hit the read-only lock and never invoke TLC")
	require.Len(t, report.Decisions, 1)
	assert.False(t, report.Decisions[0].Verify)
	assert.Equal(t, tlcrunner.SkipMessage, report.Decisions[0].Reason)
	assert.Equal(t, before, snapshotRunTree(t, model.Dir), "positive verification must not mutate generated artifacts")

	lock, err := tlcrunner.LoadLock(lockPath)
	require.NoError(t, err)
	require.NotNil(t, lock)
	assert.Equal(t, tla2tools.PinnedSHA256, lock.TLA2ToolsSHA256)
	record, ok := lock.Models["Run"]
	require.True(t, ok)
	assert.Positive(t, record.DistinctStates)
	assert.LessOrEqual(t, record.DistinctStates, int64(30_000), "Run model must stay within the 30k-state budget")
}

func TestFormal_RunPositive_DriftRejected(t *testing.T) {
	t.Parallel()

	repoRoot, err := tlcrunner.FindRepoRoot()
	require.NoError(t, err)
	model, err := loadRunModel(repoRoot)
	require.NoError(t, err)
	lock, err := tlcrunner.LoadLock(filepath.Join(model.Dir, "proofs.lock.json"))
	require.NoError(t, err)
	require.NotNil(t, lock)

	lockPath := filepath.Join(t.TempDir(), "proofs.lock.json")
	shared := cloneRunLock(lock)
	require.NoError(t, tlcrunner.SaveLock(lockPath, shared))

	verifier := &countingRunTLCVerifier{}
	report, err := validateRunProofLock(model, lockPath, verifier)
	require.NoError(t, err)
	assert.Equal(t, 1, report.Skipped)
	assert.Zero(t, verifier.calls.Load())

	altered := cloneRunLock(shared)
	record := altered.Models["Run"]
	record.ArtifactSHA256 = strings.Repeat("b", 64)
	altered.Models["Run"] = record
	require.NoError(t, tlcrunner.SaveLock(lockPath, altered))
	_, err = validateRunProofLock(model, lockPath, verifier)
	require.Error(t, err)
	assert.Zero(t, verifier.calls.Load())

	missing := cloneRunLock(shared)
	delete(missing.Models, "Run")
	require.NoError(t, tlcrunner.SaveLock(lockPath, missing))
	_, err = validateRunProofLock(model, lockPath, verifier)
	require.Error(t, err)
	assert.Zero(t, verifier.calls.Load())
}

func TestFormal_RunNegativeControl_StaleCallbackFence(t *testing.T) {
	t.Parallel()

	runMutatedModel(t, func(src string) string {
		return mutateRunAction(t, src, "TaskTerminal", "AckNodeTerminal", func(section string) string {
			old := "     /\\ ((req_gen = state.gen[req_node_id]) /\\ (req_attempt = state.attempt[req_node_id]))\n"
			require.Equal(t, 4, strings.Count(section, old), "expected the TaskTerminal Gen/Attempt fence in every branch")
			return strings.ReplaceAll(section, old, "")
		})
	}, "Inv_NoStaleCallbackAccepted")
}

func TestFormal_RunNegativeControl_IllegalDispatch(t *testing.T) {
	t.Parallel()

	runMutatedModel(t, func(src string) string {
		return mutateRunAction(t, src, "DispatchNode", "TaskTerminal", func(section string) string {
			old := "     /\\ ((state.run_status = \"RUNNING\") /\\ ~(state.fail_fast_triggered))\n"
			require.Equal(t, 2, strings.Count(section, old), "expected the DispatchNode running/fail-fast guard in both branches")
			return strings.ReplaceAll(section, old, "")
		})
	}, "Inv_NoIllegalDispatch")
}

func TestFormal_RunFinishRunRequiresCompleteDAG(t *testing.T) {
	t.Parallel()

	repoRoot, err := tlcrunner.FindRepoRoot()
	require.NoError(t, err)
	model, err := loadRunModel(repoRoot)
	require.NoError(t, err)
	runner := runFormalRunner(t)

	t.Run("pending nodes block FinishRun", func(t *testing.T) {
		t.Parallel()

		tla := replaceRunNext(t, string(model.TLA), "  \\/ InitRun\n  \\/ FinishRun")
		tla = addRunNoPrematureFinishInvariant(t, tla)
		cfg := addRunNoPrematureFinishCFG(t, string(model.CFG))
		probe := writeMutatedRunModel(t, model, []byte(tla), []byte(cfg))

		result, verifyErr := runner.Verify(t.Context(), probe)
		require.NoError(t, verifyErr)
		assert.Zero(t, result.ExitCode, result.Stdout+result.Stderr)
		assert.Greater(t, result.DistinctStates, int64(1), "InitRun must reach the RUNNING state with open pending nodes")
	})

	t.Run("removing the completeness guard is caught", func(t *testing.T) {
		t.Parallel()

		tla := replaceRunNext(t, string(model.TLA), "  \\/ InitRun\n  \\/ FinishRun")
		tla = replaceRunFragment(t, tla, "(state.fail_fast_triggered \\/ (Cardinality({tlaTrueKey \\in Nodes : state.node_open[tlaTrueKey]}) = 0))", "TRUE", 2)
		tla = addRunNoPrematureFinishInvariant(t, tla)
		cfg := addRunNoPrematureFinishCFG(t, string(model.CFG))
		probe := writeMutatedRunModel(t, model, []byte(tla), []byte(cfg))

		result, verifyErr := runner.Verify(t.Context(), probe)
		require.NoError(t, verifyErr)
		assert.NotZero(t, result.ExitCode)
		assert.Contains(t, result.Stdout+result.Stderr, "Invariant Inv_NoPrematureFinish is violated")
	})

	t.Run("FinishRun remains enabled after every node settles", func(t *testing.T) {
		t.Parallel()

		tla := replaceRunNext(t, string(model.TLA), strings.Join([]string{
			"  \\/ InitRun",
			"  \\/ DispatchNode",
			"  \\/ TaskTerminal",
			"  \\/ AckNodeTerminal",
			"  \\/ FinishRun",
			"  \\/ /\\ ((state.run_status = \"SUCCEEDED\") \\/ (state.run_status = \"FAILED\"))",
			"     /\\ UNCHANGED vars",
		}, "\n"))
		tla = addRunSealedOnlyWhenSettledInvariant(t, tla)
		cfg := strings.TrimRight(string(model.CFG), "\n") + "\n  Inv_SealedOnlyWhenSettled\n"
		probe := writeMutatedRunModel(t, model, []byte(tla), []byte(cfg))

		result, verifyErr := runner.Verify(t.Context(), probe)
		require.NoError(t, verifyErr)
		assert.Zero(t, result.ExitCode, result.Stdout+result.Stderr)
		assert.Greater(t, result.DistinctStates, int64(10), "real lifecycle transitions must reach the terminal state without deadlock")
	})

	t.Run("fail-fast drain exception remains enabled with open nodes", func(t *testing.T) {
		t.Parallel()

		tla := mutateRunAction(t, string(model.TLA), "Init", "InitRun", func(section string) string {
			section = replaceRunFragment(t, section, `run_status |-> "UNSET"`, `run_status |-> "RUNNING"`, 1)
			section = replaceRunFragment(t, section, `fail_fast |-> FALSE`, `fail_fast |-> TRUE`, 1)
			section = replaceRunFragment(t, section, `fail_fast_triggered |-> FALSE`, `fail_fast_triggered |-> TRUE`, 1)
			section = replaceRunFragment(t, section, `node_state |-> [k \in Nodes |-> "PENDING"]`, `node_state |-> [n1 |-> "FAILED", n2 |-> "PENDING"]`, 1)
			section = replaceRunFragment(t, section, `node_open |-> [k \in Nodes |-> FALSE]`, `node_open |-> [n1 |-> FALSE, n2 |-> TRUE]`, 1)
			return replaceRunFragment(t, section, `failed |-> [k \in Nodes |-> FALSE]`, `failed |-> [n1 |-> TRUE, n2 |-> FALSE]`, 1)
		})
		tla = replaceRunNext(t, tla, "  \\/ FinishRun")
		cfg := strings.TrimRight(string(model.CFG), "\n") + "\nCHECK_DEADLOCK FALSE\n"
		probe := writeMutatedRunModel(t, model, []byte(tla), []byte(cfg))

		result, verifyErr := runner.Verify(t.Context(), probe)
		require.NoError(t, verifyErr)
		assert.Zero(t, result.ExitCode, result.Stdout+result.Stderr)
		assert.Equal(t, int64(2), result.DistinctStates, "fail-fast drain must permit FinishRun with open nodes")
	})
}

func replaceRunNext(t *testing.T, src, body string) string {
	t.Helper()

	const startMarker = "Next ==\n"
	const endMarker = "\n\nSpec == "
	require.Equal(t, 1, strings.Count(src, startMarker), "expected exactly one Next action")
	require.Equal(t, 1, strings.Count(src, endMarker), "expected exactly one Spec definition")
	start := strings.Index(src, startMarker)
	endRel := strings.Index(src[start:], endMarker)
	require.NotEqual(t, -1, endRel)
	return src[:start] + startMarker + body + src[start+endRel:]
}

func addRunNoPrematureFinishInvariant(t *testing.T, src string) string {
	t.Helper()

	const marker = "\n====\n"
	require.Equal(t, 1, strings.Count(src, marker), "expected one module terminator")
	const invariant = "\nInv_NoPrematureFinish == ~((state.run_status = \"SUCCEEDED\") \\/ (state.run_status = \"FAILED\"))\n"
	return strings.Replace(src, marker, invariant+marker, 1)
}

func addRunNoPrematureFinishCFG(t *testing.T, cfg string) string {
	t.Helper()

	const marker = "  Inv_NoIllegalDispatch\n"
	require.Equal(t, 1, strings.Count(cfg, marker), "expected the generated invariant list")
	return strings.Replace(cfg, marker, marker+"  Inv_NoPrematureFinish\nCHECK_DEADLOCK FALSE\n", 1)
}

func addRunSealedOnlyWhenSettledInvariant(t *testing.T, src string) string {
	t.Helper()

	const marker = "\n====\n"
	require.Equal(t, 1, strings.Count(src, marker), "expected one module terminator")
	const invariant = `
Inv_SealedOnlyWhenSettled ==
  ((state.run_status = "SUCCEEDED") \/ (state.run_status = "FAILED")) =>
    /\ \A n \in Nodes : ~state.ack_pending[n]
    /\ (state.fail_fast_triggered \/ (
         /\ \A n \in Nodes : (state.node_state[n] = "SUCCEEDED") \/ (state.node_state[n] = "FAILED")
         /\ \A n \in Nodes : ~state.node_open[n]))
`
	return strings.Replace(src, marker, invariant+marker, 1)
}

func replaceRunFragment(t *testing.T, src, old, replacement string, want int) string {
	t.Helper()

	require.Equal(t, want, strings.Count(src, old), "unexpected occurrence count for %q", old)
	return strings.ReplaceAll(src, old, replacement)
}

func runMutatedModel(t *testing.T, mutate func(string) string, wantViolation string) {
	t.Helper()

	repoRoot, err := tlcrunner.FindRepoRoot()
	require.NoError(t, err)
	model, err := loadRunModel(repoRoot)
	require.NoError(t, err)
	runner := runFormalRunner(t)
	mutatedTLA := mutateRunTLA(t, model.TLA, mutate)
	mutatedModel := writeMutatedRunModel(t, model, mutatedTLA, model.CFG)

	result, err := runner.Verify(t.Context(), mutatedModel)
	require.NoError(t, err)
	assert.NotZero(t, result.ExitCode)
	assert.Contains(t, result.Stdout+result.Stderr, fmt.Sprintf("Invariant %s is violated", wantViolation))
}

func mutateRunAction(t *testing.T, src, action, nextAction string, mutate func(string) string) string {
	t.Helper()
	startMarker := action + " ==\n"
	start := strings.Index(src, startMarker)
	require.NotEqual(t, -1, start, "expected action %s", action)
	endRel := strings.Index(src[start:], "\n\n"+nextAction+" ==\n")
	require.NotEqual(t, -1, endRel, "expected next action %s", nextAction)
	end := start + endRel
	section := mutate(src[start:end])
	require.NotEqual(t, src[start:end], section, "mutation must change action %s", action)
	return src[:start] + section + src[end:]
}

func mutateRunTLA(t *testing.T, original []byte, mutate func(string) string) []byte {
	t.Helper()
	mutated := mutate(string(original))
	require.NotEqual(t, string(original), mutated)
	return []byte(mutated)
}

func cloneRunLock(lock *tlcrunner.Lock) *tlcrunner.Lock {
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

func snapshotRunTree(t *testing.T, root string) map[string]string {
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

func writeMutatedRunModel(t *testing.T, base tlcrunner.ModelArtifact, tlaBytes, cfgBytes []byte) tlcrunner.ModelArtifact {
	t.Helper()
	dir := t.TempDir()
	tlaPath := filepath.Join(dir, "Run.tla")
	cfgPath := filepath.Join(dir, "Run.cfg")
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
