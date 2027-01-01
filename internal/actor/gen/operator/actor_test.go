package operator

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"

	"github.com/lonegunmanb/sofa/nib/actorrt"
)

var packageTestCleanup = func() {}

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m, goleak.Cleanup(func(exitCode int) {
		packageTestCleanup()
		os.Exit(exitCode)
	}))
}

func newOperatorTestActor(t *testing.T) (*OperatorActor, *actorrt.MemHarness) {
	t.Helper()
	harness := actorrt.NewMemHarness()
	actor := NewOperatorActor("global", actorrt.Config[OperatorCtrl, OperatorDomain]{}, NewOperatorLogic())
	actor.SetStateManager(harness.StateManager())
	return actor, harness
}

func TestOperatorActor_LockRejectsAdmission(t *testing.T) {
	t.Parallel()

	actor, _ := newOperatorTestActor(t)
	ctx := t.Context()

	_, err := actor.AdmitRun(ctx, AdmitRunRequest{RunID: "r1", CreatedAtUnix: 100})
	require.NoError(t, err)

	_, err = actor.AdmitRun(ctx, AdmitRunRequest{RunID: "r1", CreatedAtUnix: 101})
	require.ErrorIs(t, err, actorrt.ErrGuardRejected, "duplicate admission is rejected at the actor guard")
	_, err = actor.TriggerGlobalPause(ctx, GlobalModeRequest{})
	require.NoError(t, err)
	_, err = actor.AdmitRun(ctx, AdmitRunRequest{RunID: "r2", CreatedAtUnix: 200})
	require.ErrorIs(t, err, actorrt.ErrGuardRejected)

	_, err = actor.TriggerGlobalEStop(ctx, GlobalModeRequest{})
	require.NoError(t, err)
	_, err = actor.AdmitRun(ctx, AdmitRunRequest{RunID: "r3", CreatedAtUnix: 300})
	require.ErrorIs(t, err, actorrt.ErrGuardRejected)

	_, err = actor.TriggerGlobalResume(ctx, GlobalModeRequest{})
	require.NoError(t, err)
	ack, err := actor.AdmitRun(ctx, AdmitRunRequest{RunID: "r2", CreatedAtUnix: 400})
	require.NoError(t, err)
	assert.True(t, ack.Admitted)
	assert.Equal(t, "r2", ack.RunID)
	assert.Equal(t, 1, ack.IndexRev)

	state, err := actor.GetGlobalState(ctx, GetGlobalStateRequest{})
	require.NoError(t, err)
	assert.Equal(t, "NONE", state.GlobalMode)
	assert.Equal(t, 3, state.GlobalEpoch)
	assert.NotContains(t, state.RunIndex, "r3")
	assert.Equal(t, "QUEUED", state.RunIndex["r2"])
	assert.Equal(t, 1, state.IndexRev["r2"])
}

func TestOperatorActor_GlobalEpochMonotonicBeyondModelBound(t *testing.T) {
	t.Parallel()

	actor, _ := newOperatorTestActor(t)
	ctx := t.Context()

	for range 3 {
		_, err := actor.TriggerGlobalPause(ctx, GlobalModeRequest{})
		require.NoError(t, err)
		_, err = actor.TriggerGlobalResume(ctx, GlobalModeRequest{})
		require.NoError(t, err)
	}
	_, err := actor.TriggerGlobalEStop(ctx, GlobalModeRequest{})
	require.NoError(t, err)
	ack, err := actor.TriggerGlobalResume(ctx, GlobalModeRequest{})
	require.NoError(t, err)
	assert.Equal(t, "NONE", ack.GlobalMode)
	assert.Equal(t, 8, ack.GlobalEpoch, "production epoch must not be clamped to the TLA+ model bound")

	state, err := actor.GetGlobalState(ctx, GetGlobalStateRequest{})
	require.NoError(t, err)
	assert.Equal(t, "NONE", state.GlobalMode)
	assert.Equal(t, 8, state.GlobalEpoch)
}

func TestOperatorActor_ReconcileAndAckEpochFencing(t *testing.T) {
	t.Parallel()

	actor, _ := newOperatorTestActor(t)
	ctx := t.Context()
	_, err := actor.AdmitRun(ctx, AdmitRunRequest{RunID: "r1", CreatedAtUnix: 100})
	require.NoError(t, err)
	_, err = actor.ReportRunStatus(ctx, ReportRunStatusRequest{RunID: "r1", RunState: "RUNNING", Rev: 2, UpdatedAtUnix: 120})
	require.NoError(t, err)

	_, err = actor.ReconcileRunIntent(ctx, ReconcileRunIntentRequest{RunID: "r1"})
	require.ErrorIs(t, err, actorrt.ErrGuardRejected, "epoch zero cannot dispatch an intent")

	_, err = actor.TriggerGlobalEStop(ctx, GlobalModeRequest{})
	require.NoError(t, err)
	_, err = actor.ReconcileRunIntent(ctx, ReconcileRunIntentRequest{RunID: "r1"})
	require.NoError(t, err)
	state, err := actor.GetGlobalState(ctx, GetGlobalStateRequest{})
	require.NoError(t, err)
	assert.Equal(t, "ESTOP", state.PendingIntent["r1"])
	assert.Equal(t, 1, state.IntentEpoch["r1"])

	_, err = actor.ReconcileRunIntent(ctx, ReconcileRunIntentRequest{RunID: "r1"})
	require.ErrorIs(t, err, actorrt.ErrGuardRejected, "same epoch cannot re-dispatch")

	_, err = actor.TriggerGlobalResume(ctx, GlobalModeRequest{})
	require.NoError(t, err)
	_, err = actor.ReconcileRunIntent(ctx, ReconcileRunIntentRequest{RunID: "r1"})
	require.NoError(t, err)
	state, err = actor.GetGlobalState(ctx, GetGlobalStateRequest{})
	require.NoError(t, err)
	assert.Equal(t, "RESUME", state.PendingIntent["r1"])
	assert.Equal(t, 2, state.IntentEpoch["r1"])

	_, err = actor.AckRunIntent(ctx, AckRunIntentRequest{RunID: "r1", Epoch: 1})
	require.ErrorIs(t, err, actorrt.ErrGuardRejected, "stale ack must be fenced")
	state, err = actor.GetGlobalState(ctx, GetGlobalStateRequest{})
	require.NoError(t, err)
	assert.Equal(t, "RESUME", state.PendingIntent["r1"])

	ack, err := actor.AckRunIntent(ctx, AckRunIntentRequest{RunID: "r1", Epoch: 2})
	require.NoError(t, err)
	assert.True(t, ack.Cleared)
	state, err = actor.GetGlobalState(ctx, GetGlobalStateRequest{})
	require.NoError(t, err)
	assert.Equal(t, "NONE", state.PendingIntent["r1"])
	_, err = actor.AckRunIntent(ctx, AckRunIntentRequest{RunID: "r1", Epoch: 2})
	require.ErrorIs(t, err, actorrt.ErrGuardRejected)
}

func TestOperatorActor_ReportRunStatusMonotonicAndTerminalImmune(t *testing.T) {
	t.Parallel()

	actor, _ := newOperatorTestActor(t)
	ctx := t.Context()
	_, err := actor.AdmitRun(ctx, AdmitRunRequest{RunID: "r1", CreatedAtUnix: 100})
	require.NoError(t, err)

	_, err = actor.ReportRunStatus(ctx, ReportRunStatusRequest{RunID: "r1", RunState: "RUNNING", Rev: 2, UpdatedAtUnix: 200})
	require.NoError(t, err)
	_, err = actor.ReportRunStatus(ctx, ReportRunStatusRequest{RunID: "r1", RunState: "PAUSED", Rev: 1, UpdatedAtUnix: 210})
	require.ErrorIs(t, err, actorrt.ErrGuardRejected)
	_, err = actor.ReportRunStatus(ctx, ReportRunStatusRequest{RunID: "r1", RunState: "PAUSED", Rev: 2, UpdatedAtUnix: 220})
	require.ErrorIs(t, err, actorrt.ErrGuardRejected)

	_, err = actor.TriggerGlobalEStop(ctx, GlobalModeRequest{})
	require.NoError(t, err)
	_, err = actor.ReconcileRunIntent(ctx, ReconcileRunIntentRequest{RunID: "r1"})
	require.NoError(t, err)

	ack, err := actor.ReportRunStatus(ctx, ReportRunStatusRequest{RunID: "r1", RunState: "SUCCEEDED", Rev: 3, UpdatedAtUnix: 300})
	require.NoError(t, err)
	assert.Equal(t, "SUCCEEDED", ack.RunState)
	assert.Equal(t, 3, ack.IndexRev)

	state, err := actor.GetGlobalState(ctx, GetGlobalStateRequest{})
	require.NoError(t, err)
	assert.Equal(t, "SUCCEEDED", state.RunIndex["r1"])
	assert.Equal(t, 3, state.IndexRev["r1"])
	assert.Equal(t, "NONE", state.PendingIntent["r1"])

	_, err = actor.ReportRunStatus(ctx, ReportRunStatusRequest{RunID: "r1", RunState: "FAILED", Rev: 4, UpdatedAtUnix: 400})
	require.ErrorIs(t, err, actorrt.ErrGuardRejected)
	_, err = actor.ReconcileRunIntent(ctx, ReconcileRunIntentRequest{RunID: "r1"})
	require.ErrorIs(t, err, actorrt.ErrGuardRejected)

	state, err = actor.GetGlobalState(ctx, GetGlobalStateRequest{})
	require.NoError(t, err)
	assert.Equal(t, "SUCCEEDED", state.RunIndex["r1"])
	assert.Equal(t, 3, state.IndexRev["r1"])
}

func TestOperatorActor_DeactivateRestoresPersistedState(t *testing.T) {
	t.Parallel()

	actor, harness := newOperatorTestActor(t)
	ctx := t.Context()
	_, err := actor.AdmitRun(ctx, AdmitRunRequest{RunID: "r1", CreatedAtUnix: 100})
	require.NoError(t, err)
	_, err = actor.AdmitRun(ctx, AdmitRunRequest{RunID: "r2", CreatedAtUnix: 110})
	require.NoError(t, err)
	_, err = actor.ReportRunStatus(ctx, ReportRunStatusRequest{RunID: "r2", RunState: "RUNNING", Rev: 2, UpdatedAtUnix: 220})
	require.NoError(t, err)
	_, err = actor.TriggerGlobalEStop(ctx, GlobalModeRequest{})
	require.NoError(t, err)
	_, err = actor.ReconcileRunIntent(ctx, ReconcileRunIntentRequest{RunID: "r2"})
	require.NoError(t, err)

	cold := harness.StateManager().SimulateDeactivate()
	var env actorrt.PersistedEnvelope[OperatorCtrl, OperatorDomain]
	require.NoError(t, cold.Get(ctx, actorrt.KeyActorEnvelope, &env))
	assert.Equal(t, "ESTOP", env.Control.GlobalMode)
	assert.Equal(t, 1, env.Control.GlobalEpoch)
	assert.Equal(t, "ESTOP", env.Control.PendingIntent["r2"])

	reloaded := NewOperatorActor("global", actorrt.Config[OperatorCtrl, OperatorDomain]{}, NewOperatorLogic())
	reloaded.SetStateManager(harness.StateManager())
	state, err := reloaded.GetGlobalState(ctx, GetGlobalStateRequest{})
	require.NoError(t, err)
	assert.Equal(t, "ESTOP", state.GlobalMode)
	assert.Equal(t, 1, state.GlobalEpoch)
	assert.Equal(t, "QUEUED", state.RunIndex["r1"])
	assert.Equal(t, "RUNNING", state.RunIndex["r2"])
	assert.Equal(t, 2, state.IndexRev["r2"])
	assert.Equal(t, "ESTOP", state.PendingIntent["r2"])
	assert.Equal(t, 1, state.IntentEpoch["r2"])
	_, err = reloaded.AdmitRun(ctx, AdmitRunRequest{RunID: "r3", CreatedAtUnix: 300})
	require.ErrorIs(t, err, actorrt.ErrGuardRejected)

	runs, err := reloaded.ListRuns(ctx, ListRunsRequest{})
	require.NoError(t, err)
	require.Len(t, runs.Runs, 2)
	assert.Equal(t, "r1", runs.Runs[0].RunID)
	assert.Equal(t, "r2", runs.Runs[1].RunID)
}

func TestOperatorActor_TimestampsSurviveProjectionsAndDeactivation(t *testing.T) {
	t.Parallel()

	actor, harness := newOperatorTestActor(t)
	ctx := t.Context()
	_, err := actor.AdmitRun(ctx, AdmitRunRequest{RunID: "r1", CreatedAtUnix: 100, UpdatedAtUnix: 100})
	require.NoError(t, err)
	_, err = actor.ReportRunStatus(ctx, ReportRunStatusRequest{RunID: "r1", RunState: "RUNNING", Rev: 2, UpdatedAtUnix: 220})
	require.NoError(t, err)

	assertTimestamps := func(t *testing.T, runs *ListRunsResp, global *GetGlobalStateResp) {
		t.Helper()
		require.Len(t, runs.Runs, 1)
		assert.Equal(t, "r1", runs.Runs[0].RunID)
		assert.Equal(t, "RUNNING", runs.Runs[0].Status)
		assert.Equal(t, 2, runs.Runs[0].IndexRev)
		assert.Equal(t, int64(100), runs.Runs[0].CreatedAtUnix)
		assert.Equal(t, int64(220), runs.Runs[0].UpdatedAtUnix)
		require.Len(t, global.Runs, 1)
		assert.Equal(t, runs.Runs[0], global.Runs[0])
	}

	runs, err := actor.ListRuns(ctx, ListRunsRequest{})
	require.NoError(t, err)
	global, err := actor.GetGlobalState(ctx, GetGlobalStateRequest{})
	require.NoError(t, err)
	assertTimestamps(t, runs, global)

	harness.StateManager().SimulateDeactivate()
	reloaded := NewOperatorActor("global", actorrt.Config[OperatorCtrl, OperatorDomain]{}, NewOperatorLogic())
	reloaded.SetStateManager(harness.StateManager())

	runs, err = reloaded.ListRuns(ctx, ListRunsRequest{})
	require.NoError(t, err)
	global, err = reloaded.GetGlobalState(ctx, GetGlobalStateRequest{})
	require.NoError(t, err)
	assertTimestamps(t, runs, global)
}

func TestOperatorActor_ReportRunStatusFoldsPausingAndRejectsUnsupported(t *testing.T) {
	t.Parallel()

	actor, _ := newOperatorTestActor(t)
	ctx := t.Context()
	_, err := actor.AdmitRun(ctx, AdmitRunRequest{RunID: "r1", CreatedAtUnix: 100, UpdatedAtUnix: 100})
	require.NoError(t, err)

	ack, err := actor.ReportRunStatus(ctx, ReportRunStatusRequest{RunID: "r1", RunState: "PAUSING", Rev: 2, UpdatedAtUnix: 220})
	require.NoError(t, err)
	assert.Equal(t, "PAUSED", ack.RunState, "PAUSING must be folded to PAUSED at the actor boundary")
	assert.Equal(t, 2, ack.IndexRev)

	runs, err := actor.ListRuns(ctx, ListRunsRequest{})
	require.NoError(t, err)
	require.Len(t, runs.Runs, 1)
	assert.Equal(t, "PAUSED", runs.Runs[0].Status)
	assert.Equal(t, 2, runs.Runs[0].IndexRev)
	assert.Equal(t, int64(220), runs.Runs[0].UpdatedAtUnix)

	_, err = actor.ReportRunStatus(ctx, ReportRunStatusRequest{RunID: "r1", RunState: "QUEUED", Rev: 3, UpdatedAtUnix: 230})
	require.ErrorIs(t, err, actorrt.ErrGuardRejected)
	_, err = actor.ReportRunStatus(ctx, ReportRunStatusRequest{RunID: "r1", RunState: "BOGUS", Rev: 3, UpdatedAtUnix: 240})
	require.ErrorIs(t, err, actorrt.ErrGuardRejected)

	runs, err = actor.ListRuns(ctx, ListRunsRequest{})
	require.NoError(t, err)
	require.Len(t, runs.Runs, 1)
	assert.Equal(t, "PAUSED", runs.Runs[0].Status, "rejected report must leave prior status unchanged")
	assert.Equal(t, 2, runs.Runs[0].IndexRev, "rejected report must leave prior revision unchanged")
	assert.Equal(t, int64(220), runs.Runs[0].UpdatedAtUnix)

	global, err := actor.GetGlobalState(ctx, GetGlobalStateRequest{})
	require.NoError(t, err)
	assert.Equal(t, "PAUSED", global.RunIndex["r1"])
	assert.Equal(t, 2, global.IndexRev["r1"])

	_, err = actor.TriggerGlobalEStop(ctx, GlobalModeRequest{})
	require.NoError(t, err)
	_, err = actor.ReconcileRunIntent(ctx, ReconcileRunIntentRequest{RunID: "r1"})
	require.NoError(t, err)
	ack, err = actor.ReportRunStatus(ctx, ReportRunStatusRequest{RunID: "r1", RunState: "SUCCEEDED", Rev: 3, UpdatedAtUnix: 300})
	require.NoError(t, err)
	assert.Equal(t, "SUCCEEDED", ack.RunState)
	_, err = actor.ReportRunStatus(ctx, ReportRunStatusRequest{RunID: "r1", RunState: "FAILED", Rev: 4, UpdatedAtUnix: 400})
	require.ErrorIs(t, err, actorrt.ErrGuardRejected)
	global, err = actor.GetGlobalState(ctx, GetGlobalStateRequest{})
	require.NoError(t, err)
	assert.Equal(t, "SUCCEEDED", global.RunIndex["r1"])
	assert.Equal(t, 3, global.IndexRev["r1"])
	assert.Equal(t, "NONE", global.PendingIntent["r1"])

	_, err = actor.AdmitRun(ctx, AdmitRunRequest{RunID: "r2", CreatedAtUnix: 500, UpdatedAtUnix: 500})
	require.ErrorIs(t, err, actorrt.ErrGuardRejected, "ESTOP still blocks admission")
	_, err = actor.TriggerGlobalResume(ctx, GlobalModeRequest{})
	require.NoError(t, err)
	_, err = actor.AdmitRun(ctx, AdmitRunRequest{RunID: "r2", CreatedAtUnix: 500, UpdatedAtUnix: 500})
	require.NoError(t, err)
	ack, err = actor.ReportRunStatus(ctx, ReportRunStatusRequest{RunID: "r2", RunState: "FAILED", Rev: 2, UpdatedAtUnix: 600})
	require.NoError(t, err)
	assert.Equal(t, "FAILED", ack.RunState)
	_, err = actor.ReportRunStatus(ctx, ReportRunStatusRequest{RunID: "r2", RunState: "RUNNING", Rev: 3, UpdatedAtUnix: 700})
	require.ErrorIs(t, err, actorrt.ErrGuardRejected)
	global, err = actor.GetGlobalState(ctx, GetGlobalStateRequest{})
	require.NoError(t, err)
	assert.Equal(t, "FAILED", global.RunIndex["r2"])
	assert.Equal(t, 2, global.IndexRev["r2"])
}

func TestOperatorActor_FailedSaveLeavesNoDirtyState(t *testing.T) {
	t.Parallel()

	actor, harness := newOperatorTestActor(t)
	ctx := t.Context()
	_, err := actor.AdmitRun(ctx, AdmitRunRequest{RunID: "r1", CreatedAtUnix: 100})
	require.NoError(t, err)

	harness.StateManager().FailNextSave = true
	_, err = actor.TriggerGlobalPause(ctx, GlobalModeRequest{})
	require.Error(t, err)

	state, err := actor.GetGlobalState(ctx, GetGlobalStateRequest{})
	require.NoError(t, err)
	assert.Equal(t, "NONE", state.GlobalMode)
	assert.Equal(t, 0, state.GlobalEpoch)

	harness.StateManager().FailNextSave = true
	_, err = actor.AdmitRun(ctx, AdmitRunRequest{RunID: "r2", CreatedAtUnix: 200})
	require.Error(t, err)

	runs, err := actor.ListRuns(ctx, ListRunsRequest{})
	require.NoError(t, err)
	require.Len(t, runs.Runs, 1)
	assert.Equal(t, "r1", runs.Runs[0].RunID)

	cold := harness.StateManager().SimulateDeactivate()
	var env actorrt.PersistedEnvelope[OperatorCtrl, OperatorDomain]
	require.NoError(t, cold.Get(ctx, actorrt.KeyActorEnvelope, &env))
	assert.Equal(t, "NONE", env.Control.GlobalMode)
	assert.Equal(t, 0, env.Control.GlobalEpoch)
	assert.NotContains(t, env.Control.RunIndex, "r2")
	require.Contains(t, env.Control.RunIndex, "r1")
}

func TestOperatorActor_CheckInvariants(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		mutate  func(*OperatorCtrl)
		wantErr string
	}{
		{
			name: "valid state",
			mutate: func(ctrl *OperatorCtrl) {
				ctrl.GlobalMode = "ESTOP"
				ctrl.GlobalEpoch = 3
				ctrl.RunIndex["r1"] = "RUNNING"
				ctrl.IndexRev["r1"] = 2
				ctrl.PendingIntent["r1"] = "ESTOP"
				ctrl.IntentEpoch["r1"] = 1
				ctrl.TerminalOutcome["r1"] = "NONE"
			},
		},
		{
			name:    "admission under lock witness",
			mutate:  func(ctrl *OperatorCtrl) { ctrl.AdmissionUnderLock = true },
			wantErr: "Inv_NoAdmissionUnderLock",
		},
		{
			name: "intent epoch above global epoch",
			mutate: func(ctrl *OperatorCtrl) {
				ctrl.GlobalEpoch = 1
				ctrl.IntentEpoch["r1"] = 2
			},
			wantErr: "Inv_IntentEpochBoundedByGlobal",
		},
		{
			name: "terminal run still targeted",
			mutate: func(ctrl *OperatorCtrl) {
				ctrl.RunIndex["r1"] = "SUCCEEDED"
				ctrl.IndexRev["r1"] = 1
				ctrl.PendingIntent["r1"] = "ESTOP"
			},
			wantErr: "Inv_TerminalRunNeverTargeted",
		},
		{
			name: "terminal outcome overwritten",
			mutate: func(ctrl *OperatorCtrl) {
				ctrl.RunIndex["r1"] = "FAILED"
				ctrl.IndexRev["r1"] = 1
				ctrl.TerminalOutcome["r1"] = "SUCCEEDED"
			},
			wantErr: "Inv_TerminalOutcomeImmutable",
		},
		{
			name: "active run has zero revision",
			mutate: func(ctrl *OperatorCtrl) {
				ctrl.RunIndex["r1"] = "RUNNING"
			},
			wantErr: "Inv_ActiveRunHasPositiveRev",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctrl := defaultOperatorCtrl()
			tc.mutate(&ctrl)
			err := CheckInvariants(ctrl)
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
		})
	}
}
