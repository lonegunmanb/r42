package domain_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	operator "github.com/lonegunmanb/r42/internal/actor/gen/operator"
	"github.com/lonegunmanb/r42/internal/actor/operator/domain"
	"github.com/lonegunmanb/sofa/nib/actorrt"
)

func admittedState(t *testing.T, runIDs ...string) domain.State {
	t.Helper()
	state := domain.NewState()
	for index, runID := range runIDs {
		require.NoError(t, domain.AdmitRun(&state, runID, int64(100+index)))
	}
	return state
}

func TestAdmitRun_LockAndDuplicateIsolation(t *testing.T) {
	t.Parallel()

	state := domain.NewState()
	require.NoError(t, domain.AdmitRun(&state, "r1", 100))
	assert.Equal(t, domain.RunStatusQueued, state.RunIndex["r1"])
	assert.Equal(t, 1, state.IndexRev["r1"])
	assert.Equal(t, domain.IntentNone, domain.PendingIntentFor(state, "r1"))

	err := domain.AdmitRun(&state, "r1", 101)
	require.ErrorIs(t, err, domain.ErrRunAlreadyAdmitted)
	assert.Equal(t, int64(100), state.CreatedAtUnix["r1"])
	assert.Equal(t, int64(100), state.UpdatedAtUnix["r1"])

	require.NoError(t, domain.TriggerGlobalPause(&state))
	err = domain.AdmitRun(&state, "r2", 200)
	require.ErrorIs(t, err, domain.ErrGlobalAdmissionLocked)
	assert.NotContains(t, state.RunIndex, "r2")

	require.NoError(t, domain.TriggerGlobalEStop(&state))
	err = domain.AdmitRun(&state, "r3", 300)
	require.ErrorIs(t, err, domain.ErrGlobalAdmissionLocked)
	assert.NotContains(t, state.RunIndex, "r3")

	require.NoError(t, domain.TriggerGlobalResume(&state))
	require.NoError(t, domain.AdmitRun(&state, "r2", 400))
	assert.Equal(t, domain.RunStatusQueued, state.RunIndex["r2"])
	assert.Equal(t, 1, state.IndexRev["r2"])
	assert.Equal(t, int64(400), state.CreatedAtUnix["r2"])
}

func TestGlobalModeTransitions_EpochStrictlyIncreasesBeyondModelBound(t *testing.T) {
	t.Parallel()

	state := domain.NewState()
	assert.Equal(t, domain.GlobalModeNone, domain.EffectiveGlobalMode(state.GlobalMode))
	assert.Zero(t, state.GlobalEpoch)

	require.NoError(t, domain.TriggerGlobalPause(&state))
	assert.Equal(t, domain.GlobalModePaused, state.GlobalMode)
	assert.Equal(t, 1, state.GlobalEpoch)

	err := domain.TriggerGlobalPause(&state)
	require.ErrorIs(t, err, domain.ErrInvalidGlobalTransition)
	assert.Equal(t, 1, state.GlobalEpoch, "rejected transition must not bump epoch")

	require.NoError(t, domain.TriggerGlobalEStop(&state))
	assert.Equal(t, domain.GlobalModeEStop, state.GlobalMode)
	assert.Equal(t, 2, state.GlobalEpoch)

	err = domain.TriggerGlobalEStop(&state)
	require.ErrorIs(t, err, domain.ErrInvalidGlobalTransition)
	assert.Equal(t, 2, state.GlobalEpoch)

	require.NoError(t, domain.TriggerGlobalResume(&state))
	assert.Equal(t, domain.GlobalModeNone, state.GlobalMode)
	assert.Equal(t, 3, state.GlobalEpoch)

	err = domain.TriggerGlobalResume(&state)
	require.ErrorIs(t, err, domain.ErrInvalidGlobalTransition)
	assert.Equal(t, 3, state.GlobalEpoch)

	for want := 4; want <= 8; want += 2 {
		require.NoError(t, domain.TriggerGlobalPause(&state))
		assert.Equal(t, want, state.GlobalEpoch)
		require.NoError(t, domain.TriggerGlobalResume(&state))
		assert.Equal(t, want+1, state.GlobalEpoch)
	}
	assert.Greater(t, state.GlobalEpoch, 3, "production epoch must not be clamped to the TLA+ model bound")
}

func TestReconcileAndAckRunIntent_EpochFencing(t *testing.T) {
	t.Parallel()

	state := admittedState(t, "r1", "r2")
	require.NoError(t, domain.ReportRunStatus(&state, "r1", domain.RunStatusSucceeded, 2, 110))

	err := domain.ReconcileRunIntent(&state, "r2")
	require.ErrorIs(t, err, domain.ErrIntentEpochStale, "epoch zero cannot dispatch an intent")

	require.NoError(t, domain.TriggerGlobalEStop(&state))
	err = domain.ReconcileRunIntent(&state, "r1")
	require.ErrorIs(t, err, domain.ErrTerminalRunImmutable)
	assert.Equal(t, domain.IntentNone, domain.PendingIntentFor(state, "r1"))

	require.NoError(t, domain.ReconcileRunIntent(&state, "r2"))
	assert.Equal(t, domain.IntentEStop, domain.PendingIntentFor(state, "r2"))
	assert.Equal(t, 1, state.IntentEpoch["r2"])

	err = domain.ReconcileRunIntent(&state, "r2")
	require.ErrorIs(t, err, domain.ErrIntentEpochStale, "reconcile is idempotent within the same epoch")
	assert.Equal(t, domain.IntentEStop, domain.PendingIntentFor(state, "r2"))

	require.NoError(t, domain.TriggerGlobalResume(&state))
	require.NoError(t, domain.ReconcileRunIntent(&state, "r2"))
	assert.Equal(t, domain.IntentResume, domain.PendingIntentFor(state, "r2"))
	assert.Equal(t, 2, state.IntentEpoch["r2"])

	err = domain.AckRunIntent(&state, "r2", 1)
	require.ErrorIs(t, err, domain.ErrIntentEpochStale)
	assert.Equal(t, domain.IntentResume, domain.PendingIntentFor(state, "r2"))

	require.NoError(t, domain.AckRunIntent(&state, "r2", 2))
	assert.Equal(t, domain.IntentNone, domain.PendingIntentFor(state, "r2"))
	require.ErrorIs(t, domain.AckRunIntent(&state, "r2", 2), domain.ErrNoPendingIntent)
}

func TestReportRunStatus_MonotonicRevisionAndTerminalImmutability(t *testing.T) {
	t.Parallel()

	state := admittedState(t, "r1")
	require.NoError(t, domain.ReportRunStatus(&state, "r1", domain.RunStatusRunning, 2, 200))
	assert.Equal(t, domain.RunStatusRunning, state.RunIndex["r1"])
	assert.Equal(t, 2, state.IndexRev["r1"])
	assert.Equal(t, int64(200), state.UpdatedAtUnix["r1"])

	for _, rev := range []int{1, 2} {
		err := domain.ReportRunStatus(&state, "r1", domain.RunStatusPaused, rev, 210)
		require.ErrorIs(t, err, domain.ErrRunRevisionNotMonotonic)
	}
	assert.Equal(t, domain.RunStatusRunning, state.RunIndex["r1"])
	assert.Equal(t, 2, state.IndexRev["r1"])

	require.NoError(t, domain.ReportRunStatus(&state, "r1", domain.RunStatusPaused, 3, 300))
	require.NoError(t, domain.TriggerGlobalEStop(&state))
	require.NoError(t, domain.ReconcileRunIntent(&state, "r1"))
	assert.Equal(t, domain.IntentEStop, domain.PendingIntentFor(state, "r1"))

	require.NoError(t, domain.ReportRunStatus(&state, "r1", domain.RunStatusSucceeded, 4, 400))
	assert.Equal(t, domain.RunStatusSucceeded, state.RunIndex["r1"])
	assert.Equal(t, 4, state.IndexRev["r1"])
	assert.Equal(t, domain.IntentNone, domain.PendingIntentFor(state, "r1"))
	assert.Equal(t, domain.RunStatusSucceeded, state.TerminalOutcome["r1"])

	err := domain.ReportRunStatus(&state, "r1", domain.RunStatusFailed, 5, 500)
	require.ErrorIs(t, err, domain.ErrTerminalRunImmutable)
	assert.Equal(t, domain.RunStatusSucceeded, state.RunIndex["r1"])
	assert.Equal(t, 4, state.IndexRev["r1"])
	assert.Equal(t, int64(400), state.UpdatedAtUnix["r1"])

	require.ErrorIs(t, domain.ReportRunStatus(&state, "missing", domain.RunStatusRunning, 2, 600), domain.ErrRunNotFound)
}

func TestNormalizeRunStatus_FoldsPausingAndRejectsUnsupported(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		input   string
		want    string
		wantErr error
	}{
		{name: "running", input: domain.RunStatusRunning, want: domain.RunStatusRunning},
		{name: "paused", input: domain.RunStatusPaused, want: domain.RunStatusPaused},
		{name: "pausing folds to paused", input: domain.RunStatusPausing, want: domain.RunStatusPaused},
		{name: "succeeded", input: domain.RunStatusSucceeded, want: domain.RunStatusSucceeded},
		{name: "failed", input: domain.RunStatusFailed, want: domain.RunStatusFailed},
		{name: "queued unsupported", input: domain.RunStatusQueued, wantErr: domain.ErrInvalidRunStatus},
		{name: "empty unsupported", input: "", wantErr: domain.ErrInvalidRunStatus},
		{name: "unknown unsupported", input: "BOGUS", wantErr: domain.ErrInvalidRunStatus},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := domain.NormalizeRunStatus(tc.input)
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				assert.Empty(t, got)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestReportRunStatus_PausingFoldAndUnsupportedRejectionPreserveState(t *testing.T) {
	t.Parallel()

	state := admittedState(t, "r1")
	require.NoError(t, domain.ReportRunStatus(&state, "r1", domain.RunStatusPausing, 2, 220))
	assert.Equal(t, domain.RunStatusPaused, state.RunIndex["r1"])
	assert.Equal(t, 2, state.IndexRev["r1"])
	assert.Equal(t, int64(220), state.UpdatedAtUnix["r1"])

	err := domain.ReportRunStatus(&state, "r1", "BOGUS", 3, 230)
	require.ErrorIs(t, err, domain.ErrInvalidRunStatus)
	assert.Equal(t, domain.RunStatusPaused, state.RunIndex["r1"])
	assert.Equal(t, 2, state.IndexRev["r1"])
	assert.Equal(t, int64(220), state.UpdatedAtUnix["r1"])
}

func TestListRunsAndGlobalState_DeterministicCopies(t *testing.T) {
	t.Parallel()

	state := admittedState(t, "r2", "r1")
	require.NoError(t, domain.ReportRunStatus(&state, "r2", domain.RunStatusRunning, 2, 250))

	runs := domain.ListRuns(state)
	require.Len(t, runs, 2)
	assert.Equal(t, "r1", runs[0].RunID)
	assert.Equal(t, domain.RunStatusQueued, runs[0].Status)
	assert.Equal(t, 1, runs[0].IndexRev)
	assert.Equal(t, int64(101), runs[0].CreatedAtUnix)
	assert.Equal(t, "r2", runs[1].RunID)
	assert.Equal(t, domain.RunStatusRunning, runs[1].Status)
	assert.Equal(t, 2, runs[1].IndexRev)
	assert.Equal(t, int64(250), runs[1].UpdatedAtUnix)

	runs[0].Status = domain.RunStatusFailed
	assert.Equal(t, domain.RunStatusQueued, domain.ListRuns(state)[0].Status)

	global := domain.GetGlobalState(state)
	assert.Equal(t, domain.GlobalModeNone, global.GlobalMode)
	assert.Equal(t, 0, global.GlobalEpoch)
	assert.Len(t, global.Runs, 2)
	global.PendingIntent["r1"] = domain.IntentEStop
	assert.Equal(t, domain.IntentNone, domain.PendingIntentFor(state, "r1"))
}

// TestOperatorDomain_Adversarial exercises the five adversarial probes for the
// operator domain and generated actor boundary.
// Probe 1: terminal run is never targeted while an active run receives ESTOP.
// Probe 2: out-of-order status reports never roll back RunIndex/IndexRev.
// Probe 3: covered below through MemHarness deactivation.
// Probe 4: covered below through FailNextSave rollback.
// Probe 5: stale AckRunIntent cannot clear a newer pending intent.
func TestOperatorDomain_Adversarial(t *testing.T) {
	t.Parallel()

	t.Run("probe 1 terminal run is never targeted", func(t *testing.T) {
		t.Parallel()

		state := admittedState(t, "r1", "r2")
		require.NoError(t, domain.ReportRunStatus(&state, "r1", domain.RunStatusSucceeded, 2, 110))
		require.NoError(t, domain.ReportRunStatus(&state, "r2", domain.RunStatusRunning, 2, 120))
		require.NoError(t, domain.TriggerGlobalEStop(&state))
		require.NoError(t, domain.ReconcileRunIntent(&state, "r2"))

		assert.Equal(t, domain.IntentEStop, domain.PendingIntentFor(state, "r2"))
		assert.Equal(t, domain.IntentNone, domain.PendingIntentFor(state, "r1"))
		assert.Equal(t, domain.RunStatusSucceeded, state.RunIndex["r1"])
	})

	t.Run("probe 2 out-of-order report never regresses catalog", func(t *testing.T) {
		t.Parallel()

		state := admittedState(t, "r1")
		require.NoError(t, domain.ReportRunStatus(&state, "r1", domain.RunStatusPaused, 3, 130))
		err := domain.ReportRunStatus(&state, "r1", domain.RunStatusRunning, 2, 140)
		require.ErrorIs(t, err, domain.ErrRunRevisionNotMonotonic)
		assert.Equal(t, domain.RunStatusPaused, state.RunIndex["r1"])
		assert.Equal(t, 3, state.IndexRev["r1"])
		assert.Equal(t, int64(130), state.UpdatedAtUnix["r1"])
	})

	t.Run("probe 3 deactivation preserves control and catalog state", func(t *testing.T) {
		t.Parallel()

		harness := actorrt.NewMemHarness()
		actor := operator.NewOperatorActor("global", actorrt.Config[operator.OperatorCtrl, operator.OperatorDomain]{}, operator.NewOperatorLogic())
		actor.SetStateManager(harness.StateManager())
		ctx := t.Context()

		_, err := actor.AdmitRun(ctx, operator.AdmitRunRequest{RunID: "r1", CreatedAtUnix: 100})
		require.NoError(t, err)
		_, err = actor.AdmitRun(ctx, operator.AdmitRunRequest{RunID: "r2", CreatedAtUnix: 110})
		require.NoError(t, err)
		_, err = actor.ReportRunStatus(ctx, operator.ReportRunStatusRequest{RunID: "r2", RunState: domain.RunStatusRunning, Rev: 2, UpdatedAtUnix: 220})
		require.NoError(t, err)
		_, err = actor.TriggerGlobalEStop(ctx, operator.GlobalModeRequest{})
		require.NoError(t, err)
		_, err = actor.ReconcileRunIntent(ctx, operator.ReconcileRunIntentRequest{RunID: "r2"})
		require.NoError(t, err)

		cold := harness.StateManager().SimulateDeactivate()
		reloaded := operator.NewOperatorActor("global", actorrt.Config[operator.OperatorCtrl, operator.OperatorDomain]{}, operator.NewOperatorLogic())
		reloaded.SetStateManager(harness.StateManager())

		state, err := reloaded.GetGlobalState(ctx, operator.GetGlobalStateRequest{})
		require.NoError(t, err)
		assert.Equal(t, domain.GlobalModeEStop, state.GlobalMode)
		assert.Equal(t, 1, state.GlobalEpoch)
		assert.Equal(t, domain.RunStatusQueued, state.RunIndex["r1"])
		assert.Equal(t, domain.RunStatusRunning, state.RunIndex["r2"])
		assert.Equal(t, 2, state.IndexRev["r2"])
		assert.Equal(t, domain.IntentEStop, state.PendingIntent["r2"])
		assert.Equal(t, 1, state.IntentEpoch["r2"])

		var env actorrt.PersistedEnvelope[operator.OperatorCtrl, operator.OperatorDomain]
		require.NoError(t, cold.Get(ctx, actorrt.KeyActorEnvelope, &env))
		assert.Equal(t, domain.GlobalModeEStop, env.Control.GlobalMode)
		assert.Equal(t, 1, env.Control.GlobalEpoch)
	})

	t.Run("probe 4 failed save exposes no dirty state", func(t *testing.T) {
		t.Parallel()

		harness := actorrt.NewMemHarness()
		actor := operator.NewOperatorActor("global", actorrt.Config[operator.OperatorCtrl, operator.OperatorDomain]{}, operator.NewOperatorLogic())
		actor.SetStateManager(harness.StateManager())
		ctx := t.Context()

		_, err := actor.AdmitRun(ctx, operator.AdmitRunRequest{RunID: "r1", CreatedAtUnix: 100})
		require.NoError(t, err)

		harness.StateManager().FailNextSave = true
		_, err = actor.TriggerGlobalPause(ctx, operator.GlobalModeRequest{})
		require.Error(t, err)
		state, err := actor.GetGlobalState(ctx, operator.GetGlobalStateRequest{})
		require.NoError(t, err)
		assert.Equal(t, domain.GlobalModeNone, state.GlobalMode)
		assert.Equal(t, 0, state.GlobalEpoch)

		harness.StateManager().FailNextSave = true
		_, err = actor.AdmitRun(ctx, operator.AdmitRunRequest{RunID: "r2", CreatedAtUnix: 200})
		require.Error(t, err)
		runs, err := actor.ListRuns(ctx, operator.ListRunsRequest{})
		require.NoError(t, err)
		require.Len(t, runs.Runs, 1)
		assert.Equal(t, "r1", runs.Runs[0].RunID)

		cold := harness.StateManager().SimulateDeactivate()
		var env actorrt.PersistedEnvelope[operator.OperatorCtrl, operator.OperatorDomain]
		require.NoError(t, cold.Get(ctx, actorrt.KeyActorEnvelope, &env))
		assert.Equal(t, domain.GlobalModeNone, env.Control.GlobalMode)
		assert.Equal(t, 0, env.Control.GlobalEpoch)
		assert.NotContains(t, env.Control.RunIndex, "r2")
		require.Contains(t, env.Control.RunIndex, "r1")
	})

	t.Run("probe 5 stale ack is fenced by epoch", func(t *testing.T) {
		t.Parallel()

		state := admittedState(t, "r1")
		require.NoError(t, domain.TriggerGlobalPause(&state))
		require.NoError(t, domain.ReconcileRunIntent(&state, "r1"))
		require.NoError(t, domain.TriggerGlobalResume(&state))
		require.NoError(t, domain.ReconcileRunIntent(&state, "r1"))
		require.Equal(t, domain.IntentResume, domain.PendingIntentFor(state, "r1"))

		err := domain.AckRunIntent(&state, "r1", 1)
		require.ErrorIs(t, err, domain.ErrIntentEpochStale)
		assert.Equal(t, domain.IntentResume, domain.PendingIntentFor(state, "r1"))
		assert.Equal(t, 2, state.IntentEpoch["r1"])
	})
}
