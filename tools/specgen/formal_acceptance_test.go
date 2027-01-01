//go:build formal

package specgen

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lonegunmanb/sofa/nib/tlcrunner"

	"github.com/lonegunmanb/r42/tools/tla2tools"
)

type countingTLCVerifier struct {
	runner *tlcrunner.Runner
	calls  atomic.Int64
}

func (c *countingTLCVerifier) Verify(ctx context.Context, model tlcrunner.ModelArtifact) (tlcrunner.Result, error) {
	c.calls.Add(1)
	return c.runner.Verify(ctx, model)
}

func formalRefTicketModel(t *testing.T) (*tlcrunner.Runner, string, tlcrunner.ModelArtifact) {
	t.Helper()
	repoRoot, err := tlcrunner.FindRepoRoot()
	require.NoError(t, err)

	jarPath, err := tla2tools.Ensure(t.Context(), repoRoot)
	require.NoError(t, err)
	assert.Equal(t, tla2tools.ResolveJarPath(repoRoot), jarPath)
	jarSHA, err := tlcrunner.FileSHA256(jarPath)
	require.NoError(t, err)
	assert.Equal(t, tla2tools.PinnedSHA256, jarSHA)

	runner := &tlcrunner.Runner{RepoRoot: repoRoot, MaxHeap: "1536m", Workers: "2"}
	tmpTLA := t.TempDir()
	specPath := filepath.Join(repoRoot, "tools", "specgen", "testdata", "refticket", "ticket_spec.go")
	code, _, stderr := runSpecgen(t, Options{RepoRoot: repoRoot}, "--spec", specPath, "--tla-out", tmpTLA)
	require.Equal(t, 0, code, stderr)

	tlaBytes, err := os.ReadFile(filepath.Join(tmpTLA, "Ticket.tla"))
	require.NoError(t, err)
	cfgBytes, err := os.ReadFile(filepath.Join(tmpTLA, "Ticket.cfg"))
	require.NoError(t, err)

	model := tlcrunner.ModelArtifact{
		Name:        "Ticket",
		Kind:        "single",
		Actors:      []string{"Ticket"},
		SourceSpecs: []string{specPath},
		TLAFile:     filepath.Join(tmpTLA, "Ticket.tla"),
		CFGFile:     filepath.Join(tmpTLA, "Ticket.cfg"),
		Dir:         tmpTLA,
		TLA:         tlaBytes,
		CFG:         cfgBytes,
	}
	return runner, jarSHA, model
}

func TestFormal_RefTicketPositive(t *testing.T) {
	t.Parallel()

	runner, jarSHA, model := formalRefTicketModel(t)
	lockPath := filepath.Join(model.Dir, "proofs.lock.json")

	lock, err := tlcrunner.LoadLock(lockPath)
	if errors.Is(err, fs.ErrNotExist) {
		lock, err = nil, nil
	}
	require.NoError(t, err)
	assert.Nil(t, lock)

	verifier := &countingTLCVerifier{runner: runner}
	first := &tlcrunner.SmartRunner{
		Verifier: verifier,
		Options: tlcrunner.SelectOptions{
			TLA2ToolsSHA256: jarSHA,
			Lock:            lock,
		},
	}
	report, err := first.Execute(t.Context(), []tlcrunner.ModelArtifact{model})
	require.NoError(t, err)
	assert.Equal(t, 1, report.Verified)
	assert.Zero(t, report.Skipped)
	assert.Equal(t, int64(1), verifier.calls.Load())
	require.Len(t, report.Results, 1)
	firstResult := report.Results[0]
	t.Logf("first Ticket TLC run: distinct_states=%d duration=%s", firstResult.DistinctStates, firstResult.Duration)
	assert.Positive(t, firstResult.DistinctStates)
	assert.Less(t, firstResult.DistinctStates, int64(50))

	results := make(map[string]tlcrunner.Result, len(report.Results))
	for _, result := range report.Results {
		results[result.Model] = result
	}
	updated := tlcrunner.UpdateLock([]tlcrunner.ModelArtifact{model}, results, jarSHA)
	require.NoError(t, tlcrunner.SaveLock(lockPath, updated))

	reloaded, err := tlcrunner.LoadLock(lockPath)
	require.NoError(t, err)
	require.NotNil(t, reloaded)
	second := &tlcrunner.SmartRunner{
		Verifier: verifier,
		Options: tlcrunner.SelectOptions{
			TLA2ToolsSHA256: jarSHA,
			Lock:            reloaded,
		},
	}
	report, err = second.Execute(t.Context(), []tlcrunner.ModelArtifact{model})
	require.NoError(t, err)
	assert.Zero(t, report.Verified)
	assert.Equal(t, 1, report.Skipped)
	assert.Equal(t, int64(1), verifier.calls.Load())
	require.Len(t, report.Decisions, 1)
	assert.Equal(t, tlcrunner.SkipMessage, report.Decisions[0].Reason)
}

func TestFormal_RefTicketNegativeControl_SafetyBroken(t *testing.T) {
	t.Parallel()

	runner, _, model := formalRefTicketModel(t)
	mutatedTLA := mutateRefTicketTLA(t, model.TLA, func(src string) string {
		return replaceOnce(src,
			`!.epoch = ClampMaxEpoch((state.epoch + 1)), !.status = "DONE"`,
			`!.epoch = 0, !.status = "DONE"`)
	})
	mutatedModel := writeMutatedRefTicketModel(t, model, mutatedTLA, model.CFG)

	result, err := runner.Verify(t.Context(), mutatedModel)
	require.NoError(t, err)
	assert.NotZero(t, result.ExitCode)
	assert.Contains(t, result.Stdout+result.Stderr, "Invariant Inv_DoneHasPositiveEpoch is violated")
}

func TestFormal_RefTicketNegativeControl_LivenessViolated(t *testing.T) {
	t.Parallel()

	runner, _, model := formalRefTicketModel(t)
	mutatedTLA := mutateRefTicketTLA(t, model.TLA, func(src string) string {
		return replaceOnce(src,
			`!.epoch = ClampMaxEpoch((state.epoch + 1)), !.status = "DONE"`,
			`!.epoch = ClampMaxEpoch((state.epoch + 1)), !.status = "CLAIMED"`)
	})
	mutatedModel := writeMutatedRefTicketModel(t, model, mutatedTLA, model.CFG)

	result, err := runner.Verify(t.Context(), mutatedModel)
	require.NoError(t, err)
	assert.NotZero(t, result.ExitCode)
	assert.Contains(t, result.Stdout+result.Stderr, "Temporal properties were violated")
}

func mutateRefTicketTLA(t *testing.T, original []byte, mutate func(string) string) []byte {
	t.Helper()
	mutated := mutate(string(original))
	require.NotEqual(t, string(original), mutated)
	return []byte(mutated)
}

func writeMutatedRefTicketModel(t *testing.T, base tlcrunner.ModelArtifact, tlaBytes, cfgBytes []byte) tlcrunner.ModelArtifact {
	t.Helper()
	dir := t.TempDir()
	tlaPath := filepath.Join(dir, "Ticket.tla")
	cfgPath := filepath.Join(dir, "Ticket.cfg")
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
