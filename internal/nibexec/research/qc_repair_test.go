package research_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/lonegunmanb/r42/internal/nibexec/research"
	"github.com/lonegunmanb/r42/internal/nibexec/taskapi"
	researchspec "github.com/lonegunmanb/r42/internal/research/spec"
	"github.com/lonegunmanb/sofa/nib/harness/runtime"
	"github.com/lonegunmanb/sofa/nib/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResearchExecutor_RejectsInvalidCollectionQCVerdict(t *testing.T) {
	t.Parallel()

	for _, summary := range []string{
		"does not pass",
		"insufficient",
		"looks sufficient",
		"audit complete without verdict",
	} {
		t.Run(summary, func(t *testing.T) {
			t.Parallel()

			opener := &fakeSessionOpener{
				behavior: func(_ context.Context, call fakeTurnCall) (runtime.TurnSummary, error) {
					if call.Phase == research.PhaseCollectionQC {
						_, err := invokeTool(call.Config, "complete", map[string]any{"summary": summary})
						require.NoError(t, err)
						return runtime.TurnSummary{FinalContent: summary}, nil
					}
					_, err := invokeTool(call.Config, "complete", map[string]any{"summary": "done"})
					require.NoError(t, err)
					return runtime.TurnSummary{FinalContent: "done"}, nil
				},
			}
			executor := research.NewResearchExecutor(opener)
			stream := &recordingStream{}
			req := testExecutionRequest(t, testPlan(researchspec.PhaseModeFull, 2, 2), t.TempDir(), nil)

			err := executor.Execute(context.Background(), req, taskapi.NewEventEmitter(stream, nil))
			require.Error(t, err, "collection QC summary %q must not approve", summary)
			if outcome := stream.outcome(); outcome != nil {
				assert.NotEqual(t, string(model.TaskStatusSucceeded), outcome.GetStatus())
			}
		})
	}
}

func TestResearchExecutor_RejectsInvalidFinalQCVerdict(t *testing.T) {
	t.Parallel()

	for _, summary := range []string{
		"does not pass",
		"insufficient",
		"looks like pass",
		"audit complete without verdict",
	} {
		t.Run(summary, func(t *testing.T) {
			t.Parallel()

			opener := &fakeSessionOpener{
				behavior: func(_ context.Context, call fakeTurnCall) (runtime.TurnSummary, error) {
					if call.Phase == research.PhaseFinalQC {
						_, err := invokeTool(call.Config, "complete", map[string]any{"summary": summary})
						require.NoError(t, err)
						return runtime.TurnSummary{FinalContent: summary}, nil
					}
					_, err := invokeTool(call.Config, "complete", map[string]any{"summary": "sufficient"})
					require.NoError(t, err)
					return runtime.TurnSummary{FinalContent: "done"}, nil
				},
			}
			executor := research.NewResearchExecutor(opener)
			stream := &recordingStream{}
			req := testExecutionRequest(t, testPlan(researchspec.PhaseModeFull, 2, 2), t.TempDir(), nil)

			err := executor.Execute(context.Background(), req, taskapi.NewEventEmitter(stream, nil))
			require.Error(t, err, "final QC summary %q must not approve", summary)
			if outcome := stream.outcome(); outcome != nil {
				assert.NotEqual(t, string(model.TaskStatusSucceeded), outcome.GetStatus())
			}
		})
	}
}

func TestResearchExecutor_RejectsUnknownFinalQCHookVerdict(t *testing.T) {
	t.Parallel()

	hook := &fakeFinalQCHook{verdicts: []string{"unknown"}}
	opener := &fakeSessionOpener{
		behavior: func(_ context.Context, call fakeTurnCall) (runtime.TurnSummary, error) {
			summary := "sufficient"
			if call.Phase == research.PhaseFinalQC {
				summary = "pass"
			}
			_, err := invokeTool(call.Config, "complete", map[string]any{"summary": summary})
			require.NoError(t, err)
			return runtime.TurnSummary{FinalContent: "done"}, nil
		},
	}
	executor := research.NewResearchExecutorWithOptions(opener, nil, hook)
	stream := &recordingStream{}
	req := testExecutionRequest(t, testPlan(researchspec.PhaseModeFull, 2, 2), t.TempDir(), nil)

	err := executor.Execute(context.Background(), req, taskapi.NewEventEmitter(stream, nil))
	require.Error(t, err, "unknown authoritative hook verdict must not fall back to model pass")
	if outcome := stream.outcome(); outcome != nil {
		assert.NotEqual(t, string(model.TaskStatusSucceeded), outcome.GetStatus())
	}
}

func TestResearchExecutor_ExactVerdictTokensStillRoute(t *testing.T) {
	t.Parallel()

	var collectionQCAttempts int
	opener := &fakeSessionOpener{
		behavior: func(_ context.Context, call fakeTurnCall) (runtime.TurnSummary, error) {
			summary := "done"
			switch call.Phase {
			case research.PhaseCollectionQC:
				collectionQCAttempts++
				if collectionQCAttempts == 1 {
					summary = "needs_more"
				} else {
					summary = "sufficient"
				}
			case research.PhaseFinalQC:
				summary = "pass"
			}
			_, err := invokeTool(call.Config, "complete", map[string]any{"summary": summary})
			require.NoError(t, err)
			return runtime.TurnSummary{FinalContent: summary}, nil
		},
	}
	executor := research.NewResearchExecutor(opener)
	stream := &recordingStream{}
	req := testExecutionRequest(t, testPlan(researchspec.PhaseModeFull, 2, 2), t.TempDir(), nil)

	require.NoError(t, executor.Execute(context.Background(), req, taskapi.NewEventEmitter(stream, nil)))
	assert.Equal(t, 2, collectionQCAttempts)
	outcome := stream.outcome()
	require.NotNil(t, outcome)
	assert.Equal(t, string(model.TaskStatusSucceeded), outcome.GetStatus())
}
