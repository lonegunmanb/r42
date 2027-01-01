//go:build formal

package phasegate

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

type countingMachineTLCVerifier struct {
	runner *tlcrunner.Runner
	calls  atomic.Int64
}

func (c *countingMachineTLCVerifier) Verify(ctx context.Context, model tlcrunner.ModelArtifact) (tlcrunner.Result, error) {
	c.calls.Add(1)
	if c.runner == nil {
		return tlcrunner.Result{}, fmt.Errorf("unexpected TLC verification of model %s", model.Name)
	}
	return c.runner.Verify(ctx, model)
}

func loadResearchPhaseGateModel(repoRoot string) (tlcrunner.ModelArtifact, error) {
	generatedDir := filepath.Join(repoRoot, filepath.FromSlash(tlcrunner.GeneratedRelDir))
	tlaPath := filepath.Join(generatedDir, "ResearchPhaseGate.tla")
	cfgPath := filepath.Join(generatedDir, "ResearchPhaseGate.cfg")
	tlaBytes, err := os.ReadFile(tlaPath)
	if err != nil {
		return tlcrunner.ModelArtifact{}, err
	}
	cfgBytes, err := os.ReadFile(cfgPath)
	if err != nil {
		return tlcrunner.ModelArtifact{}, err
	}
	return tlcrunner.ModelArtifact{
		Name:        "ResearchPhaseGate",
		Kind:        "single",
		Actors:      []string{"ResearchPhaseGateActor"},
		SourceSpecs: []string{filepath.Join(repoRoot, "contracts", "actors", "research_phase_gate_spec.go")},
		GoFiles: []string{
			filepath.Join(repoRoot, "internal", "phasegate", "gen", "domain_iface.gen.go"),
			filepath.Join(repoRoot, "internal", "phasegate", "gen", "research_phase_gate_machine.gen.go"),
		},
		TLAFile: tlaPath,
		CFGFile: cfgPath,
		Dir:     generatedDir,
		TLA:     tlaBytes,
		CFG:     cfgBytes,
	}, nil
}

func validateResearchPhaseGateProofLock(model tlcrunner.ModelArtifact, lockPath string, verifier tlcrunner.Verifier) (tlcrunner.Report, error) {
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

func researchPhaseGateFormalRunner(t *testing.T) *tlcrunner.Runner {
	t.Helper()
	repoRoot, err := tlcrunner.FindRepoRoot()
	require.NoError(t, err)
	jarPath := tlcrunner.ResolveJarPath(repoRoot)
	if sum, hashErr := tlcrunner.FileSHA256(jarPath); hashErr == nil && sum == tla2tools.PinnedSHA256 {
		return &tlcrunner.Runner{RepoRoot: repoRoot, MaxHeap: "1536m", Workers: "2"}
	}
	provisionOnce.Do(func() {
		provisionedRoot, provisionErr = os.MkdirTemp("", "r42-formal-tla2tools-")
		if provisionErr != nil {
			return
		}
		_, provisionErr = tla2tools.EnsureWithOptions(context.Background(), tla2tools.Options{RepoRoot: provisionedRoot})
	})
	require.NoError(t, provisionErr)
	return &tlcrunner.Runner{RepoRoot: provisionedRoot, MaxHeap: "1536m", Workers: "2"}
}

func TestFormal_ResearchPhaseGatePositive(t *testing.T) {
	t.Parallel()

	repoRoot, err := tlcrunner.FindRepoRoot()
	require.NoError(t, err)
	model, err := loadResearchPhaseGateModel(repoRoot)
	require.NoError(t, err)
	lockPath := filepath.Join(model.Dir, "proofs.lock.json")

	verifier := &countingMachineTLCVerifier{}
	report, err := validateResearchPhaseGateProofLock(model, lockPath, verifier)
	require.NoError(t, err)
	assert.Zero(t, report.Verified)
	assert.Equal(t, 1, report.Skipped)
	assert.Empty(t, report.Results)
	assert.Zero(t, verifier.calls.Load())
	require.Len(t, report.Decisions, 1)
	assert.False(t, report.Decisions[0].Verify)
	assert.Equal(t, tlcrunner.SkipMessage, report.Decisions[0].Reason)

	lock, err := tlcrunner.LoadLock(lockPath)
	require.NoError(t, err)
	require.NotNil(t, lock)
	assert.Equal(t, tla2tools.PinnedSHA256, lock.TLA2ToolsSHA256)
	record, ok := lock.Models["ResearchPhaseGate"]
	require.True(t, ok)
	assert.Positive(t, record.DistinctStates)
	assert.LessOrEqual(t, record.DistinctStates, int64(100_000))
}

func TestFormal_ResearchPhaseGatePositive_SharedLedgerPerModelDrift(t *testing.T) {
	t.Parallel()

	repoRoot, err := tlcrunner.FindRepoRoot()
	require.NoError(t, err)
	model, err := loadResearchPhaseGateModel(repoRoot)
	require.NoError(t, err)
	lock, err := tlcrunner.LoadLock(filepath.Join(model.Dir, "proofs.lock.json"))
	require.NoError(t, err)

	lockDir := t.TempDir()
	lockPath := filepath.Join(lockDir, "proofs.lock.json")
	shared := cloneLock(lock)
	shared.Models["Config"] = tlcrunner.LockModel{
		Kind:           "single",
		Actors:         []string{"ConfigActor"},
		SourceSpecs:    []string{"contracts/actors/config_spec.go"},
		TLAFile:        "verification/tla/generated/Config.tla",
		CFGFile:        "verification/tla/generated/Config.cfg",
		ArtifactSHA256: strings.Repeat("a", 64),
		DistinctStates: 77,
	}
	require.NoError(t, tlcrunner.SaveLock(lockPath, shared))

	verifier := &countingMachineTLCVerifier{}
	report, err := validateResearchPhaseGateProofLock(model, lockPath, verifier)
	require.NoError(t, err)
	assert.Equal(t, 1, report.Skipped)
	assert.Zero(t, verifier.calls.Load())

	altered := cloneLock(shared)
	alterRecord := altered.Models["ResearchPhaseGate"]
	alterRecord.ArtifactSHA256 = strings.Repeat("b", 64)
	altered.Models["ResearchPhaseGate"] = alterRecord
	require.NoError(t, tlcrunner.SaveLock(lockPath, altered))
	_, err = validateResearchPhaseGateProofLock(model, lockPath, verifier)
	require.Error(t, err)
	assert.Zero(t, verifier.calls.Load())

	missing := cloneLock(shared)
	delete(missing.Models, "ResearchPhaseGate")
	require.NoError(t, tlcrunner.SaveLock(lockPath, missing))
	_, err = validateResearchPhaseGateProofLock(model, lockPath, verifier)
	require.Error(t, err)
	assert.Zero(t, verifier.calls.Load())
}

func TestFormal_ResearchPhaseGatePositive_ReadOnlySelectionWithoutProvisioning(t *testing.T) {
	t.Parallel()

	repoRoot, err := tlcrunner.FindRepoRoot()
	require.NoError(t, err)
	sourceModel, err := loadResearchPhaseGateModel(repoRoot)
	require.NoError(t, err)

	checkout := t.TempDir()
	generatedDir := filepath.Join(checkout, filepath.FromSlash(tlcrunner.GeneratedRelDir))
	require.NoError(t, os.MkdirAll(generatedDir, 0o755))
	tlaPath := filepath.Join(generatedDir, "ResearchPhaseGate.tla")
	cfgPath := filepath.Join(generatedDir, "ResearchPhaseGate.cfg")
	require.NoError(t, os.WriteFile(tlaPath, sourceModel.TLA, 0o600))
	require.NoError(t, os.WriteFile(cfgPath, sourceModel.CFG, 0o600))

	cleanModel := sourceModel
	cleanModel.Dir = generatedDir
	cleanModel.TLAFile = tlaPath
	cleanModel.CFGFile = cfgPath

	lock := &tlcrunner.Lock{
		SchemaVersion:   1,
		TLA2ToolsSHA256: tla2tools.PinnedSHA256,
		Models: map[string]tlcrunner.LockModel{
			"ResearchPhaseGate": {
				Kind:           "single",
				Actors:         []string{"ResearchPhaseGateActor"},
				SourceSpecs:    []string{"contracts/actors/research_phase_gate_spec.go"},
				TLAFile:        "verification/tla/generated/ResearchPhaseGate.tla",
				CFGFile:        "verification/tla/generated/ResearchPhaseGate.cfg",
				ArtifactSHA256: cleanModel.Fingerprint(),
				DistinctStates: 2473,
			},
		},
	}
	lockPath := filepath.Join(generatedDir, "proofs.lock.json")
	require.NoError(t, tlcrunner.SaveLock(lockPath, lock))
	assert.NoFileExists(t, filepath.Join(checkout, filepath.FromSlash(tlcrunner.JarRelPath)))
	before := snapshotTree(t, checkout)

	verifier := &countingMachineTLCVerifier{}
	report, err := validateResearchPhaseGateProofLock(cleanModel, lockPath, verifier)
	require.NoError(t, err)
	assert.Equal(t, 1, report.Skipped)
	assert.Zero(t, verifier.calls.Load())
	assert.Equal(t, before, snapshotTree(t, checkout))

	mismatched := cloneLock(lock)
	mismatched.TLA2ToolsSHA256 = strings.Repeat("c", 64)
	mismatchedPath := filepath.Join(generatedDir, "mismatched.lock.json")
	require.NoError(t, tlcrunner.SaveLock(mismatchedPath, mismatched))
	_, err = validateResearchPhaseGateProofLock(cleanModel, mismatchedPath, verifier)
	require.Error(t, err)
	assert.Zero(t, verifier.calls.Load())
}

func TestFormal_ResearchPhaseGateNegativeControl_BudgetOverflow(t *testing.T) {
	t.Parallel()

	runMutatedResearchPhaseGateModel(t, func(src string) string {
		src = replaceExactlyOnce(t, src,
			"final_qc_rounds : 0..MaxFinalQCRounds",
			"final_qc_rounds : 0..(MaxFinalQCRounds + 1)")
		return replaceExactlyOnce(t, src,
			"!.final_qc_rounds = ClampMaxFinalQCRounds((state.final_qc_rounds + 1)), !.pause_pending = FALSE, !.paused_next_phase = \"NONE\", !.phase = \"COMPLETE\"",
			"!.final_qc_rounds = (state.final_qc_rounds + 2), !.pause_pending = FALSE, !.paused_next_phase = \"NONE\", !.phase = \"COMPLETE\"")
	}, "Inv_FinalQCBudgetRespected")
}

func TestFormal_ResearchPhaseGateNegativeControl_TerminalMutation(t *testing.T) {
	t.Parallel()

	runMutatedResearchPhaseGateModel(t, func(src string) string {
		return replaceExactlyOnce(t, src,
			"!.checkpoint_pending = FALSE, !.pause_pending = FALSE, !.paused_next_phase = \"NONE\", !.phase = \"FAILED\", !.suspended_checkpoint_pending = FALSE, !.suspended_from_phase = \"NONE\", !.suspended_unreviewed_count = ClampMaxSuspendedUnreviewedCount(0), !.terminal_phase = \"FAILED\", !.terminal_reason = \"CANCELLED\"",
			"!.checkpoint_pending = FALSE, !.pause_pending = TRUE, !.paused_next_phase = \"NONE\", !.phase = \"FAILED\", !.suspended_checkpoint_pending = FALSE, !.suspended_from_phase = \"NONE\", !.suspended_unreviewed_count = ClampMaxSuspendedUnreviewedCount(0), !.terminal_phase = \"FAILED\", !.terminal_reason = \"CANCELLED\"")
	}, "Inv_TerminalImmutable")
}

func TestFormal_ResearchPhaseGateNegativeControl_CollectionRetryExtraRound(t *testing.T) {
	t.Parallel()

	runMutatedResearchPhaseGateModel(t, func(src string) string {
		return replaceAll(t, src,
			"(state.collection_rounds + 1) < state.proof_collection_horizon",
			"(state.collection_rounds + 1) <= state.proof_collection_horizon")
	}, "Inv_CollectionProofBudget")
}

func TestFormal_ResearchPhaseGateNegativeControl_CollectionPrematureExhaustion(t *testing.T) {
	t.Parallel()

	runMutatedResearchPhaseGateModel(t, func(src string) string {
		return replaceAll(t, src,
			"(state.collection_rounds + 1) >= state.proof_collection_horizon",
			"(state.collection_rounds + 1) <= state.proof_collection_horizon")
	}, "Inv_CollectionProofBudget")
}

func TestFormal_ResearchPhaseGateNegativeControl_FinalQCRetryExtraRound(t *testing.T) {
	t.Parallel()

	runMutatedResearchPhaseGateModel(t, func(src string) string {
		return replaceAll(t, src,
			"(state.final_qc_rounds + 1) < state.proof_final_qc_horizon",
			"(state.final_qc_rounds + 1) <= state.proof_final_qc_horizon")
	}, "Inv_FinalQCProofBudget")
}

func TestFormal_ResearchPhaseGateNegativeControl_FinalQCPrematureExhaustion(t *testing.T) {
	t.Parallel()

	runMutatedResearchPhaseGateModel(t, func(src string) string {
		return replaceAll(t, src,
			"(state.final_qc_rounds + 1) >= state.proof_final_qc_horizon",
			"(state.final_qc_rounds + 1) <= state.proof_final_qc_horizon")
	}, "Inv_FinalQCProofBudget")
}

func TestFormal_ResearchPhaseGateNegativeControl_TriageNeedsRepairPastCap(t *testing.T) {
	t.Parallel()

	runMutatedResearchPhaseGateModel(t, func(src string) string {
		return replaceAll(t, src,
			"(req_verdict = \"HAS_BLOCKER\") \\/ (req_verdict = \"TRIAGE_FAIL_OPEN\"))) /\\ ((((state.final_qc_rounds < state.proof_final_qc_horizon))",
			"(req_verdict = \"HAS_BLOCKER\") \\/ (req_verdict = \"TRIAGE_FAIL_OPEN\"))) /\\ ((((state.final_qc_rounds <= state.proof_final_qc_horizon))")
	}, "Inv_FinalQCProofBudget")
}

func TestFormal_ResearchPhaseGateNegativeControl_TriagePrematureExhaustion(t *testing.T) {
	t.Parallel()

	runMutatedResearchPhaseGateModel(t, func(src string) string {
		return replaceAll(t, src,
			"(req_verdict = \"HAS_BLOCKER\") \\/ (req_verdict = \"TRIAGE_FAIL_OPEN\"))) /\\ ((((state.final_qc_rounds >= state.proof_final_qc_horizon))",
			"(req_verdict = \"HAS_BLOCKER\") \\/ (req_verdict = \"TRIAGE_FAIL_OPEN\"))) /\\ ((((state.final_qc_rounds <= state.proof_final_qc_horizon))")
	}, "Inv_FinalQCProofBudget")
}

func TestFormal_ResearchPhaseGateNegativeControl_BatchSecondRegistrationUnlocked(t *testing.T) {
	t.Parallel()

	runMutatedResearchPhaseGateModel(t, func(src string) string {
		return replaceExactlyOnce(t, src,
			"!.checkpoint_pending = TRUE, !.unreviewed_count",
			"!.checkpoint_pending = FALSE, !.unreviewed_count")
	}, "Inv_BatchCheckpointAtProofBoundary")
}

func TestFormal_ResearchPhaseGateNegativeControl_BatchFirstRegistrationLocksEarly(t *testing.T) {
	t.Parallel()

	runMutatedResearchPhaseGateModel(t, func(src string) string {
		return replaceExactlyOnce(t, src,
			"[state EXCEPT !.unreviewed_count = ClampMaxUnreviewedCount((state.unreviewed_count + 1))]",
			"[state EXCEPT !.checkpoint_pending = TRUE, !.unreviewed_count = ClampMaxUnreviewedCount((state.unreviewed_count + 1))]")
	}, "Inv_BatchCheckpointAtProofBoundary")
}

func TestFormal_ResearchPhaseGateNegativeControl_DecisionEpochSaturation(t *testing.T) {
	t.Parallel()

	runMutatedResearchPhaseGateModel(t, func(src string) string {
		return replaceAll(t, src,
			"((((state.phase = \"COLLECTION\") \\/ (state.phase = \"RESEARCH\"))) /\\ ((((state.decision_epoch < state.proof_decision_horizon))",
			"((((state.phase = \"COLLECTION\") \\/ (state.phase = \"RESEARCH\"))) /\\ ((((state.decision_epoch <= state.proof_decision_horizon))")
	}, "Inv_WaitingDecisionBelowProofHorizon")
}

func TestFormal_ResearchPhaseGateNegativeControl_DecisionStaleEpochReplay(t *testing.T) {
	t.Parallel()

	runMutatedResearchPhaseGateModel(t, func(src string) string {
		return replaceAll(t, src,
			"(req_decision_epoch = state.decision_epoch)",
			"(req_decision_epoch <= state.decision_epoch)")
	}, "Inv_DecisionEpochProgress")
}

func runMutatedResearchPhaseGateModel(t *testing.T, mutate func(string) string, wantViolation string) {
	t.Helper()

	repoRoot, err := tlcrunner.FindRepoRoot()
	require.NoError(t, err)
	model, err := loadResearchPhaseGateModel(repoRoot)
	require.NoError(t, err)
	runner := researchPhaseGateFormalRunner(t)
	mutatedTLA := mutateResearchPhaseGateTLA(t, model.TLA, mutate)
	mutatedModel := writeMutatedResearchPhaseGateModel(t, model, mutatedTLA, model.CFG)

	result, err := runner.Verify(t.Context(), mutatedModel)
	require.NoError(t, err)
	assert.NotZero(t, result.ExitCode)
	assert.Contains(t, result.Stdout+result.Stderr, fmt.Sprintf("Invariant %s is violated", wantViolation))
}

func mutateResearchPhaseGateTLA(t *testing.T, original []byte, mutate func(string) string) []byte {
	t.Helper()
	mutated := mutate(string(original))
	require.NotEqual(t, string(original), mutated)
	return []byte(mutated)
}

func replaceExactlyOnce(t *testing.T, src, old, replacement string) string {
	t.Helper()
	require.Equal(t, 1, strings.Count(src, old), "expected exactly one occurrence of %q", old)
	return strings.Replace(src, old, replacement, 1)
}

func replaceAll(t *testing.T, src, old, replacement string) string {
	t.Helper()
	require.NotZero(t, strings.Count(src, old), "expected at least one occurrence of %q", old)
	return strings.ReplaceAll(src, old, replacement)
}

func cloneLock(lock *tlcrunner.Lock) *tlcrunner.Lock {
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

func snapshotTree(t *testing.T, root string) map[string]string {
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

func writeMutatedResearchPhaseGateModel(t *testing.T, base tlcrunner.ModelArtifact, tlaBytes, cfgBytes []byte) tlcrunner.ModelArtifact {
	t.Helper()
	dir := t.TempDir()
	tlaPath := filepath.Join(dir, "ResearchPhaseGate.tla")
	cfgPath := filepath.Join(dir, "ResearchPhaseGate.cfg")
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
