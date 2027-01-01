//go:build formal

package tla

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	nibspecgen "github.com/lonegunmanb/sofa/nib/specgen"
	"github.com/lonegunmanb/sofa/nib/tlcrunner"

	"github.com/lonegunmanb/r42/tools/tla2tools"
)

var stage1ModelNames = []string{
	"ResearchPhaseGate",
	"Config",
	"Operator",
	"Run",
	"EventJournal",
	"RunTaskCluster",
	"OperatorRunGlobal",
}

var stage1SingleSpecs = []string{
	"contracts/actors/research_phase_gate_spec.go",
	"contracts/actors/config_spec.go",
	"contracts/actors/operator_spec.go",
	"contracts/actors/run_spec.go",
	"contracts/actors/event_journal_spec.go",
	"contracts/actors/operator_run_global_spec.go",
}

var (
	stage1ProvisionOnce   sync.Once
	stage1ProvisionedRoot string
	stage1ProvisionErr    error
)

func TestMain(m *testing.M) {
	code := m.Run()
	if stage1ProvisionedRoot != "" {
		_ = os.RemoveAll(stage1ProvisionedRoot)
	}
	os.Exit(code)
}

func TestFormal_Stage1ComposeSevenModelLock(t *testing.T) {
	t.Parallel()

	repoRoot, err := tlcrunner.FindRepoRoot()
	require.NoError(t, err)
	models := buildStage1Models(t, repoRoot)
	require.Len(t, models, len(stage1ModelNames))

	generatedDir := filepath.Join(repoRoot, filepath.FromSlash(tlcrunner.GeneratedRelDir))
	lockPath := filepath.Join(generatedDir, "proofs.lock.json")
	before := snapshotStage1GeneratedTree(t, generatedDir)

	lock, err := tlcrunner.LoadLock(lockPath)
	require.NoError(t, err)
	require.NotNil(t, lock)
	assert.Equal(t, tla2tools.PinnedSHA256, lock.TLA2ToolsSHA256)
	assert.Len(t, lock.Models, len(stage1ModelNames))

	modelNames := make([]string, 0, len(models))
	for _, model := range models {
		modelNames = append(modelNames, model.Name)
	}
	assert.ElementsMatch(t, stage1ModelNames, modelNames)

	require.NoError(t, tlcrunner.CheckDiskDrift(repoRoot, models, lock, lockPath))
	require.NoError(t, tlcrunner.CheckDrift(models, lock, lockPath))
	assert.Equal(t, before, snapshotStage1GeneratedTree(t, generatedDir), "read-only lock verification must not mutate generated artifacts")

	for _, model := range models {
		record, ok := lock.Models[model.Name]
		require.Truef(t, ok, "proofs.lock.json is missing Stage 1 model %s", model.Name)
		assert.Equal(t, model.TLAFile, record.TLAFile)
		assert.Equal(t, model.CFGFile, record.CFGFile)
		assert.Equal(t, model.Fingerprint(), record.ArtifactSHA256)
		assert.Positivef(t, record.DistinctStates, "%s must record a TLC state count", model.Name)
	}
	require.LessOrEqual(t, lock.Models["OperatorRunGlobal"].DistinctStates, int64(80_000), "OperatorRunGlobal must stay within the 80k-state budget")
	assert.Positive(t, lock.Models["RunTaskCluster"].DistinctStates)
}

func TestRunTaskCluster_NegativeControl_LoseReceipt(t *testing.T) {
	t.Parallel()

	repoRoot, err := tlcrunner.FindRepoRoot()
	require.NoError(t, err)
	model, err := loadStage1GeneratedModel(repoRoot, "RunTaskCluster", "compose")
	require.NoError(t, err)

	const (
		currentSpec = "SPECIFICATION Spec"
		faultySpec  = "SPECIFICATION ControllerFaultySpec"
	)
	require.Contains(t, string(model.CFG), currentSpec)
	mutatedCFG := strings.Replace(string(model.CFG), currentSpec, faultySpec, 1)
	require.NotEqual(t, string(model.CFG), mutatedCFG)

	mutated := writeStage1Mutation(t, model, model.TLA, []byte(mutatedCFG))
	result, err := stage1FormalRunner(t).Verify(t.Context(), mutated)
	require.NoError(t, err)
	assert.NotZero(t, result.ExitCode)
	assert.Contains(t, result.Stdout+result.Stderr, "Invariant ClusterInv_NoDuplicateExecutionOnReauthorization is violated")
}

func TestOperatorRunGlobal_NegativeControl_StaleReplay(t *testing.T) {
	t.Parallel()

	repoRoot, err := tlcrunner.FindRepoRoot()
	require.NoError(t, err)
	model, err := loadStage1GeneratedModel(repoRoot, "OperatorRunGlobal", "single")
	require.NoError(t, err)
	runner := stage1FormalRunner(t)

	scenarioActions := []string{
		"OperatorAdmitRun",
		"RunStartDispatch",
		"GlobalPause",
		"GlobalResume",
		"DeliverOpToRunCmdR1",
		"ReplayPriorCmdR1",
		"Stutter",
	}

	positiveTLA := restrictStage1OperatorRunGlobalNext(t, model.TLA, scenarioActions...)
	positive := writeStage1Mutation(t, model, positiveTLA, model.CFG)
	positiveResult, err := runner.Verify(t.Context(), positive)
	require.NoError(t, err)
	require.Zero(t, positiveResult.ExitCode, "unmutated restricted model must remain valid:\n%s", positiveResult.Stdout+positiveResult.Stderr)

	staleEpochTLA := mutateStage1ReplayGuard(t, model.TLA, `((state.prior_cmd["r1"] = "PAUSE1") /\ (state.global_epoch = 2))`)
	staleEpochTLA = restrictStage1OperatorRunGlobalNext(t, staleEpochTLA, scenarioActions...)
	staleEpochModel := writeStage1Mutation(t, model, staleEpochTLA, model.CFG)
	result, err := runner.Verify(t.Context(), staleEpochModel)
	require.NoError(t, err)
	output := assertStage1InvariantViolation(t, result, "Inv_StaleReplayCannotRegressEpoch")
	assert.Contains(t, output, "GlobalPause")
	assert.Contains(t, output, "GlobalResume")
	assert.Contains(t, output, "ReplayPriorCmdR1")

	appliedEpochTLA := mutateStage1ReplayGuard(t, model.TLA, `((state.prior_cmd["r1"] = "PAUSE1") /\ (state.global_epoch = 1))`)
	appliedEpochTLA = restrictStage1OperatorRunGlobalNext(t, appliedEpochTLA,
		"OperatorAdmitRun", "RunStartDispatch", "GlobalPause", "DeliverOpToRunCmdR1",
		"RunSettlePausedR1", "ReplayPriorCmdR1", "Stutter")
	appliedEpochModel := writeStage1Mutation(t, model, appliedEpochTLA, model.CFG)
	appliedResult, err := runner.Verify(t.Context(), appliedEpochModel)
	require.NoError(t, err)
	assertStage1InvariantViolation(t, appliedResult, "Inv_StaleReplayCannotRegressEpoch")
}

func TestOperatorRunGlobal_NegativeControl_IndexRegression(t *testing.T) {
	t.Parallel()

	repoRoot, err := tlcrunner.FindRepoRoot()
	require.NoError(t, err)
	model, err := loadStage1GeneratedModel(repoRoot, "OperatorRunGlobal", "single")
	require.NoError(t, err)
	runner := stage1FormalRunner(t)
	scenarioActions := []string{
		"OperatorAdmitRun",
		"RunStartDispatch",
		"GlobalPause",
		"DeliverOpToRunCmdR1",
		"DrainRunToOpOutboxR1",
		"RunSettlePausedR1",
		"DrainPriorOutboxR1",
		"Stutter",
	}

	positiveTLA := restrictStage1OperatorRunGlobalNext(t, model.TLA, scenarioActions...)
	positive := writeStage1Mutation(t, model, positiveTLA, model.CFG)
	positiveResult, err := runner.Verify(t.Context(), positive)
	require.NoError(t, err)
	require.Zero(t, positiveResult.ExitCode, "unmutated old-report path must preserve PAUSED:\n%s", positiveResult.Stdout+positiveResult.Stderr)

	for _, keepSettled := range []bool{true, false} {
		mutatedTLA := mutateStage1PriorOutboxRegression(t, model.TLA, keepSettled)
		mutatedTLA = restrictStage1OperatorRunGlobalNext(t, mutatedTLA, scenarioActions...)
		mutated := writeStage1Mutation(t, model, mutatedTLA, model.CFG)
		result, err := runner.Verify(t.Context(), mutated)
		require.NoError(t, err)
		assertStage1InvariantViolation(t, result, "Inv_IndexRevMonotonic")
	}
}

func buildStage1Models(t *testing.T, repoRoot string) []tlcrunner.ModelArtifact {
	t.Helper()
	generatedDir := filepath.Join(repoRoot, filepath.FromSlash(tlcrunner.GeneratedRelDir))
	models := make([]tlcrunner.ModelArtifact, 0, len(stage1ModelNames))
	for _, rel := range stage1SingleSpecs {
		specPath := filepath.Join(repoRoot, filepath.FromSlash(rel))
		ir, err := nibspecgen.ParseFile(specPath)
		require.NoError(t, err, "parse %s", rel)
		require.Empty(t, nibspecgen.Validate(ir), "validate %s", rel)
		tlaBytes, cfgBytes, err := nibspecgen.GenerateTLA(ir)
		require.NoError(t, err, "generate TLA for %s", rel)
		models = append(models, tlcrunner.ModelArtifact{
			Name:    ir.Name,
			Kind:    "single",
			TLAFile: stage1GeneratedRelPath(ir.Name + ".tla"),
			CFGFile: stage1GeneratedRelPath(ir.Name + ".cfg"),
			Dir:     generatedDir,
			TLA:     tlaBytes,
			CFG:     cfgBytes,
		})
	}
	composePath := filepath.Join(repoRoot, "contracts", "actors", "run_task_compose.go")
	unit, err := nibspecgen.ParseComposeFile(composePath)
	require.NoError(t, err)
	tlaBytes, cfgBytes, err := nibspecgen.GenerateCompose(unit)
	require.NoError(t, err)
	models = append(models, tlcrunner.ModelArtifact{
		Name:    unit.Name,
		Kind:    "compose",
		TLAFile: stage1GeneratedRelPath(unit.Name + ".tla"),
		CFGFile: stage1GeneratedRelPath(unit.Name + ".cfg"),
		Dir:     generatedDir,
		TLA:     tlaBytes,
		CFG:     cfgBytes,
	})
	return models
}

func stage1GeneratedRelPath(name string) string {
	return filepath.ToSlash(filepath.Join(tlcrunner.GeneratedRelDir, name))
}

func loadStage1GeneratedModel(repoRoot, name, kind string) (tlcrunner.ModelArtifact, error) {
	generatedDir := filepath.Join(repoRoot, filepath.FromSlash(tlcrunner.GeneratedRelDir))
	tlaPath := filepath.Join(generatedDir, name+".tla")
	cfgPath := filepath.Join(generatedDir, name+".cfg")
	tlaBytes, err := os.ReadFile(tlaPath)
	if err != nil {
		return tlcrunner.ModelArtifact{}, err
	}
	cfgBytes, err := os.ReadFile(cfgPath)
	if err != nil {
		return tlcrunner.ModelArtifact{}, err
	}
	return tlcrunner.ModelArtifact{
		Name:    name,
		Kind:    kind,
		TLAFile: tlaPath,
		CFGFile: cfgPath,
		Dir:     generatedDir,
		TLA:     tlaBytes,
		CFG:     cfgBytes,
	}, nil
}

func writeStage1Mutation(t *testing.T, base tlcrunner.ModelArtifact, tlaBytes, cfgBytes []byte) tlcrunner.ModelArtifact {
	t.Helper()
	dir := t.TempDir()
	tlaPath := filepath.Join(dir, base.Name+".tla")
	cfgPath := filepath.Join(dir, base.Name+".cfg")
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

func assertStage1InvariantViolation(t *testing.T, result tlcrunner.Result, invariant string) string {
	t.Helper()
	output := result.Stdout + result.Stderr
	assert.NotZero(t, result.ExitCode)
	assert.Contains(t, output, "Invariant "+invariant+" is violated")
	return output
}

func stage1OperatorRunGlobalActionSection(t *testing.T, src, action, nextAction string) (int, int) {
	t.Helper()
	startMarker := action + " ==\n"
	start := strings.Index(src, startMarker)
	require.NotEqual(t, -1, start, "expected action %s", action)
	endRel := strings.Index(src[start:], "\n\n"+nextAction+" ==\n")
	require.NotEqual(t, -1, endRel, "expected action %s after %s", nextAction, action)
	return start, start + endRel
}

func restrictStage1OperatorRunGlobalNext(t *testing.T, original []byte, actions ...string) []byte {
	t.Helper()
	require.NotEmpty(t, actions)
	src := string(original)
	start := strings.Index(src, "Next ==\n")
	require.NotEqual(t, -1, start, "expected Next operator")
	endRel := strings.Index(src[start:], "\n\nSpec == ")
	require.NotEqual(t, -1, endRel, "expected Spec after Next")
	end := start + endRel
	var b strings.Builder
	b.WriteString("Next ==\n")
	for i, action := range actions {
		if i > 0 {
			b.WriteString("\n")
		}
		b.WriteString("  \\/ " + action)
	}
	mutated := src[:start] + b.String() + src[end:]
	require.NotEqual(t, src, mutated)
	return []byte(mutated)
}

func mutateStage1ReplayGuard(t *testing.T, original []byte, replacement string) []byte {
	t.Helper()
	const replayPauseGuard = `(((state.prior_cmd["r1"] = "PAUSE1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r1"]))`
	src := string(original)
	start, end := stage1OperatorRunGlobalActionSection(t, src, "ReplayPriorCmdR1", "RunSettlePausedR1")
	section := src[start:end]
	require.Equal(t, 3, strings.Count(section, replayPauseGuard), "expected the replay fence in both positive guards and the negated guard")
	section = strings.ReplaceAll(section, replayPauseGuard, replacement)
	mutated := src[:start] + section + src[end:]
	require.NotEqual(t, src, mutated)
	return []byte(mutated)
}

func mutateStage1PriorOutboxRegression(t *testing.T, original []byte, keepSettled bool) []byte {
	t.Helper()
	const (
		revGuard      = `(2 > state.op_index_rev["r1"])`
		revAssign     = `!.op_index_rev = [state.op_index_rev EXCEPT !["r1"] = ClampMaxOpIndexRev(2)], `
		settledAssign = `!.index_settled = [state.index_settled EXCEPT !["r1"] = FALSE], `
	)
	src := string(original)
	start, end := stage1OperatorRunGlobalActionSection(t, src, "DrainPriorOutboxR1", "ReconcileRedriveR1")
	section := src[start:end]
	require.Equal(t, 2, strings.Count(section, revGuard), "expected the PAUSING2 revision guard in both branches")
	section = strings.ReplaceAll(section, revGuard, "TRUE")
	require.Equal(t, 1, strings.Count(section, revAssign), "expected the PAUSING2 revision assignment")
	section = strings.Replace(section, revAssign, "", 1)
	if keepSettled {
		require.Contains(t, section, settledAssign, "expected the settled witness reset in the PAUSING2 branch")
		section = strings.Replace(section, settledAssign, "", 1)
	}
	mutated := src[:start] + section + src[end:]
	require.NotEqual(t, src, mutated)
	return []byte(mutated)
}

func stage1FormalRunner(t *testing.T) *tlcrunner.Runner {
	t.Helper()
	repoRoot, err := tlcrunner.FindRepoRoot()
	require.NoError(t, err)
	jarPath := tlcrunner.ResolveJarPath(repoRoot)
	if sum, hashErr := tlcrunner.FileSHA256(jarPath); hashErr == nil && sum == tla2tools.PinnedSHA256 {
		return &tlcrunner.Runner{RepoRoot: repoRoot, MaxHeap: "1536m", Workers: "2"}
	}
	stage1ProvisionOnce.Do(func() {
		stage1ProvisionedRoot, stage1ProvisionErr = os.MkdirTemp("", "r42-stage1-formal-tla2tools-")
		if stage1ProvisionErr != nil {
			return
		}
		_, stage1ProvisionErr = tla2tools.EnsureWithOptions(context.Background(), tla2tools.Options{RepoRoot: stage1ProvisionedRoot})
	})
	require.NoError(t, stage1ProvisionErr)
	return &tlcrunner.Runner{RepoRoot: stage1ProvisionedRoot, MaxHeap: "1536m", Workers: "2"}
}

func snapshotStage1GeneratedTree(t *testing.T, root string) map[string]string {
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
