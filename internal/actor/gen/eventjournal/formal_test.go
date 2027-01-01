//go:build formal

package eventjournal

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

type countingEventJournalTLCVerifier struct {
	runner *tlcrunner.Runner
	calls  atomic.Int64
}

func (c *countingEventJournalTLCVerifier) Verify(ctx context.Context, model tlcrunner.ModelArtifact) (tlcrunner.Result, error) {
	c.calls.Add(1)
	if c.runner == nil {
		return tlcrunner.Result{}, fmt.Errorf("unexpected TLC verification of model %s", model.Name)
	}
	return c.runner.Verify(ctx, model)
}

func loadEventJournalModel(repoRoot string) (tlcrunner.ModelArtifact, error) {
	generatedDir := filepath.Join(repoRoot, filepath.FromSlash(tlcrunner.GeneratedRelDir))
	tlaPath := filepath.Join(generatedDir, "EventJournal.tla")
	cfgPath := filepath.Join(generatedDir, "EventJournal.cfg")
	tlaBytes, err := os.ReadFile(tlaPath)
	if err != nil {
		return tlcrunner.ModelArtifact{}, err
	}
	cfgBytes, err := os.ReadFile(cfgPath)
	if err != nil {
		return tlcrunner.ModelArtifact{}, err
	}
	return tlcrunner.ModelArtifact{
		Name:        "EventJournal",
		Kind:        "single",
		Actors:      []string{"EventJournalActor"},
		SourceSpecs: []string{filepath.Join(repoRoot, "contracts", "actors", "event_journal_spec.go")},
		GoFiles: []string{
			filepath.Join(repoRoot, "internal", "actor", "gen", "eventjournal", "domain_iface.gen.go"),
			filepath.Join(repoRoot, "internal", "actor", "gen", "eventjournal", "event_journal_actor.gen.go"),
		},
		TLAFile: tlaPath,
		CFGFile: cfgPath,
		Dir:     generatedDir,
		TLA:     tlaBytes,
		CFG:     cfgBytes,
	}, nil
}

func validateEventJournalProofLock(model tlcrunner.ModelArtifact, lockPath string, verifier tlcrunner.Verifier) (tlcrunner.Report, error) {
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
	eventJournalProvisionOnce   sync.Once
	eventJournalProvisionedRoot string
	eventJournalProvisionErr    error
)

func init() {
	packageTestCleanup = func() {
		if eventJournalProvisionedRoot != "" {
			_ = os.RemoveAll(eventJournalProvisionedRoot)
		}
	}
}

func eventJournalFormalRunner(t *testing.T) *tlcrunner.Runner {
	t.Helper()
	repoRoot, err := tlcrunner.FindRepoRoot()
	require.NoError(t, err)
	jarPath := tlcrunner.ResolveJarPath(repoRoot)
	if sum, hashErr := tlcrunner.FileSHA256(jarPath); hashErr == nil && sum == tla2tools.PinnedSHA256 {
		return &tlcrunner.Runner{RepoRoot: repoRoot, MaxHeap: "1536m", Workers: "2"}
	}
	eventJournalProvisionOnce.Do(func() {
		eventJournalProvisionedRoot, eventJournalProvisionErr = os.MkdirTemp("", "r42-eventjournal-formal-tla2tools-")
		if eventJournalProvisionErr != nil {
			return
		}
		_, eventJournalProvisionErr = tla2tools.EnsureWithOptions(context.Background(), tla2tools.Options{RepoRoot: eventJournalProvisionedRoot})
	})
	require.NoError(t, eventJournalProvisionErr)
	return &tlcrunner.Runner{RepoRoot: eventJournalProvisionedRoot, MaxHeap: "1536m", Workers: "2"}
}

func TestFormal_EventJournalPositive(t *testing.T) {
	t.Parallel()

	repoRoot, err := tlcrunner.FindRepoRoot()
	require.NoError(t, err)
	model, err := loadEventJournalModel(repoRoot)
	require.NoError(t, err)
	lockPath := filepath.Join(model.Dir, "proofs.lock.json")
	before := snapshotEventJournalTree(t, model.Dir)

	verifier := &countingEventJournalTLCVerifier{}
	report, err := validateEventJournalProofLock(model, lockPath, verifier)
	require.NoError(t, err)
	assert.Zero(t, report.Verified)
	assert.Equal(t, 1, report.Skipped)
	assert.Empty(t, report.Results)
	assert.Zero(t, verifier.calls.Load(), "an unchanged EventJournal model must hit the read-only lock and never invoke TLC")
	require.Len(t, report.Decisions, 1)
	assert.False(t, report.Decisions[0].Verify)
	assert.Equal(t, tlcrunner.SkipMessage, report.Decisions[0].Reason)
	assert.Equal(t, before, snapshotEventJournalTree(t, model.Dir), "positive verification must not mutate generated artifacts")

	lock, err := tlcrunner.LoadLock(lockPath)
	require.NoError(t, err)
	require.NotNil(t, lock)
	assert.Equal(t, tla2tools.PinnedSHA256, lock.TLA2ToolsSHA256)
	record, ok := lock.Models["EventJournal"]
	require.True(t, ok)
	assert.Positive(t, record.DistinctStates)
	assert.LessOrEqual(t, record.DistinctStates, int64(10_000), "EventJournal model must stay within the 10k-state budget")
}

func TestFormal_EventJournalPositive_DriftRejected(t *testing.T) {
	t.Parallel()

	repoRoot, err := tlcrunner.FindRepoRoot()
	require.NoError(t, err)
	model, err := loadEventJournalModel(repoRoot)
	require.NoError(t, err)
	lock, err := tlcrunner.LoadLock(filepath.Join(model.Dir, "proofs.lock.json"))
	require.NoError(t, err)
	require.NotNil(t, lock)

	lockPath := filepath.Join(t.TempDir(), "proofs.lock.json")
	shared := cloneEventJournalLock(lock)
	require.NoError(t, tlcrunner.SaveLock(lockPath, shared))

	verifier := &countingEventJournalTLCVerifier{}
	report, err := validateEventJournalProofLock(model, lockPath, verifier)
	require.NoError(t, err)
	assert.Equal(t, 1, report.Skipped)
	assert.Zero(t, verifier.calls.Load())

	altered := cloneEventJournalLock(shared)
	record := altered.Models["EventJournal"]
	record.ArtifactSHA256 = strings.Repeat("b", 64)
	altered.Models["EventJournal"] = record
	require.NoError(t, tlcrunner.SaveLock(lockPath, altered))
	_, err = validateEventJournalProofLock(model, lockPath, verifier)
	require.Error(t, err)
	assert.Zero(t, verifier.calls.Load())

	missing := cloneEventJournalLock(shared)
	delete(missing.Models, "EventJournal")
	require.NoError(t, tlcrunner.SaveLock(lockPath, missing))
	_, err = validateEventJournalProofLock(model, lockPath, verifier)
	require.Error(t, err)
	assert.Zero(t, verifier.calls.Load())
}

func TestFormal_EventJournalNegativeControl_RingCapOverflow(t *testing.T) {
	t.Parallel()

	runMutatedEventJournalModel(t, func(src string) string {
		return mutateEventJournalAction(t, src, "AppendEvent", "PruneExpired", func(section string) string {
			return replaceEventJournalAll(t, section, "     /\\ (state.retained_count < state.ring_cap)\n", "")
		})
	}, "Inv_RetainedBoundedByRingCap")
}

func TestFormal_EventJournalNegativeControl_PruneEmptyKeepsOldest(t *testing.T) {
	t.Parallel()

	runMutatedEventJournalModel(t, func(src string) string {
		return mutateEventJournalAction(t, src, "PruneExpired", "BumpEpoch", func(section string) string {
			return replaceEventJournalOnce(t, section,
				`[state EXCEPT !.oldest_seq = ClampMaxOldestSeq(0), !.retained_count = ClampMaxRetainedCount(0)]`,
				`[state EXCEPT !.retained_count = ClampMaxRetainedCount(0)]`)
		})
	}, "Inv_RetainedEmptyIffZeroOldest")
}

func runMutatedEventJournalModel(t *testing.T, mutate func(string) string, wantViolation string) {
	t.Helper()

	repoRoot, err := tlcrunner.FindRepoRoot()
	require.NoError(t, err)
	model, err := loadEventJournalModel(repoRoot)
	require.NoError(t, err)
	runner := eventJournalFormalRunner(t)
	mutatedTLA := mutateEventJournalTLA(t, model.TLA, mutate)
	mutatedModel := writeMutatedEventJournalModel(t, model, mutatedTLA, model.CFG)

	result, err := runner.Verify(t.Context(), mutatedModel)
	require.NoError(t, err)
	assert.NotZero(t, result.ExitCode)
	assert.Contains(t, result.Stdout+result.Stderr, fmt.Sprintf("Invariant %s is violated", wantViolation))
}

func mutateEventJournalAction(t *testing.T, src, action, nextAction string, mutate func(string) string) string {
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

func mutateEventJournalTLA(t *testing.T, original []byte, mutate func(string) string) []byte {
	t.Helper()
	mutated := mutate(string(original))
	require.NotEqual(t, string(original), mutated)
	return []byte(mutated)
}

func replaceEventJournalOnce(t *testing.T, src, old, replacement string) string {
	t.Helper()
	require.Equal(t, 1, strings.Count(src, old), "expected exactly one occurrence of %q", old)
	return strings.Replace(src, old, replacement, 1)
}

func replaceEventJournalAll(t *testing.T, src, old, replacement string) string {
	t.Helper()
	require.NotZero(t, strings.Count(src, old), "expected at least one occurrence of %q", old)
	return strings.ReplaceAll(src, old, replacement)
}

func cloneEventJournalLock(lock *tlcrunner.Lock) *tlcrunner.Lock {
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

func snapshotEventJournalTree(t *testing.T, root string) map[string]string {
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

func writeMutatedEventJournalModel(t *testing.T, base tlcrunner.ModelArtifact, tlaBytes, cfgBytes []byte) tlcrunner.ModelArtifact {
	t.Helper()
	dir := t.TempDir()
	tlaPath := filepath.Join(dir, "EventJournal.tla")
	cfgPath := filepath.Join(dir, "EventJournal.cfg")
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
