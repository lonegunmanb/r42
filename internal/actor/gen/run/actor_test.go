package run

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"

	"github.com/lonegunmanb/sofa/nib/actorrt"

	"github.com/lonegunmanb/r42/internal/actor/run/domain"
)

var packageTestCleanup = func() {}

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m, goleak.Cleanup(func(exitCode int) {
		packageTestCleanup()
		os.Exit(exitCode)
	}))
}

func nodeSpec(addr string, upstreams ...string) domain.NodeSpec {
	return domain.NodeSpec{Addr: addr, UpstreamAddrs: upstreams}
}

func newRunTestActor(t *testing.T, runID string) (*RunActor, *actorrt.MemHarness) {
	t.Helper()
	harness := actorrt.NewMemHarness()
	actor := NewRunActor(runID, actorrt.Config[RunCtrl, RunDomain]{}, newRunLogic())
	actor.SetStateManager(harness.StateManager())
	return actor, harness
}

func initTestRun(t *testing.T, actor *RunActor, runID string, failFast bool, specs ...domain.NodeSpec) {
	t.Helper()
	ack, err := actor.InitRun(t.Context(), InitRunRequest{
		RunID:         runID,
		FailFast:      failFast,
		Nodes:         specs,
		CreatedAtUnix: 1000,
	})
	require.NoError(t, err)
	assert.True(t, ack.Applied)
}

func TestRunActor_LocalFaultIsolationVsFailFast(t *testing.T) {
	t.Parallel()

	t.Run("default isolates only failed descendants", func(t *testing.T) {
		t.Parallel()

		actor, _ := newRunTestActor(t, "run-1")
		initTestRun(t, actor, "run-1", false,
			nodeSpec("n1"),
			nodeSpec("n3", "n1"),
			nodeSpec("n2"),
		)
		ctx := t.Context()
		_, err := actor.DispatchNode(ctx, NodeActionRequest{NodeID: "n1"})
		require.NoError(t, err)
		_, err = actor.DispatchNode(ctx, NodeActionRequest{NodeID: "n2"})
		require.NoError(t, err)
		_, err = actor.TaskTerminal(ctx, TaskTerminalRequest{NodeID: "n1", Gen: 0, Attempt: 1, Outcome: "FAILED"})
		require.NoError(t, err)

		state, err := actor.GetRunState(ctx, GetRunStateRequest{})
		require.NoError(t, err)
		assert.Equal(t, "BLOCKED", findNode(t, state, "n3").Status)
		assert.Equal(t, "DISPATCHED", findNode(t, state, "n2").Status)

		_, err = actor.TaskTerminal(ctx, TaskTerminalRequest{NodeID: "n2", Gen: 0, Attempt: 1, Outcome: "SUCCEEDED"})
		require.NoError(t, err)
		_, err = actor.AckNodeTerminal(ctx, NodeActionRequest{NodeID: "n1"})
		require.NoError(t, err)
		_, err = actor.AckNodeTerminal(ctx, NodeActionRequest{NodeID: "n2"})
		require.NoError(t, err)
		ack, err := actor.FinishRun(ctx, FinishRunRequest{})
		require.NoError(t, err)
		assert.Equal(t, "FAILED", ack.RunStatus)
		assert.Equal(t, "FAILED", ack.TerminalOutcome)
	})

	t.Run("fail_fast rejects new dispatch and rerun", func(t *testing.T) {
		t.Parallel()

		actor, _ := newRunTestActor(t, "run-2")
		initTestRun(t, actor, "run-2", true,
			nodeSpec("n1"),
			nodeSpec("n2"),
			nodeSpec("n3", "n1"),
		)
		ctx := t.Context()
		_, err := actor.DispatchNode(ctx, NodeActionRequest{NodeID: "n1"})
		require.NoError(t, err)
		_, err = actor.TaskTerminal(ctx, TaskTerminalRequest{NodeID: "n1", Gen: 0, Attempt: 1, Outcome: "FAILED"})
		require.NoError(t, err)

		_, err = actor.DispatchNode(ctx, NodeActionRequest{NodeID: "n2"})
		require.ErrorIs(t, err, actorrt.ErrGuardRejected)
		_, err = actor.RerunNode(ctx, NodeActionRequest{NodeID: "n1"})
		require.ErrorIs(t, err, actorrt.ErrGuardRejected)

		_, err = actor.AckNodeTerminal(ctx, NodeActionRequest{NodeID: "n1"})
		require.NoError(t, err)
		ack, err := actor.FinishRun(ctx, FinishRunRequest{})
		require.NoError(t, err)
		assert.Equal(t, "FAILED", ack.RunStatus)
	})
}

func TestRunActor_GenAttemptFencing(t *testing.T) {
	t.Parallel()

	actor, _ := newRunTestActor(t, "run-fence")
	initTestRun(t, actor, "run-fence", false, nodeSpec("n1"))
	ctx := t.Context()

	_, err := actor.DispatchNode(ctx, NodeActionRequest{NodeID: "n1"})
	require.NoError(t, err)
	_, err = actor.TaskTerminal(ctx, TaskTerminalRequest{NodeID: "n1", Gen: 0, Attempt: 1, Outcome: "SUCCEEDED"})
	require.NoError(t, err)
	_, err = actor.AckNodeTerminal(ctx, NodeActionRequest{NodeID: "n1"})
	require.NoError(t, err)
	_, err = actor.RerunNode(ctx, NodeActionRequest{NodeID: "n1"})
	require.NoError(t, err)

	_, err = actor.TaskTerminal(ctx, TaskTerminalRequest{NodeID: "n1", Gen: 0, Attempt: 1, Outcome: "SUCCEEDED"})
	require.ErrorIs(t, err, actorrt.ErrGuardRejected)
	_, err = actor.TaskTerminal(ctx, TaskTerminalRequest{NodeID: "n1", Gen: 99, Attempt: 1, Outcome: "SUCCEEDED"})
	require.ErrorIs(t, err, actorrt.ErrGuardRejected)

	_, err = actor.DispatchNode(ctx, NodeActionRequest{NodeID: "n1"})
	require.NoError(t, err)
	_, err = actor.TaskTerminal(ctx, TaskTerminalRequest{NodeID: "n1", Gen: 1, Attempt: 1, Outcome: "SUCCEEDED"})
	require.NoError(t, err)
}

func TestRunActor_ProductionAllowsAboveModelBounds(t *testing.T) {
	t.Parallel()

	actor, harness := newRunTestActor(t, "run-bounds")
	initTestRun(t, actor, "run-bounds", false, nodeSpec("n1"))
	ctx := t.Context()

	for generation := range 2 {
		_, err := actor.DispatchNode(ctx, NodeActionRequest{NodeID: "n1"})
		require.NoError(t, err)
		_, err = actor.TaskTerminal(ctx, TaskTerminalRequest{NodeID: "n1", Gen: generation, Attempt: 1, Outcome: "SUCCEEDED"})
		require.NoError(t, err)
		_, err = actor.AckNodeTerminal(ctx, NodeActionRequest{NodeID: "n1"})
		require.NoError(t, err)
		_, err = actor.RerunNode(ctx, NodeActionRequest{NodeID: "n1"})
		require.NoError(t, err)
	}
	state, err := actor.GetRunState(ctx, GetRunStateRequest{})
	require.NoError(t, err)
	assert.Equal(t, 2, findNode(t, state, "n1").Gen, "production generation must exceed the TLA+ model bound")

	seeded := domain.NewState()
	require.NoError(t, domain.InitRun(&seeded, domain.InitRunRequest{
		RunID:         "run-bounds",
		Nodes:         []domain.NodeSpec{nodeSpec("n1")},
		CreatedAtUnix: 1000,
	}))
	rec := seeded.Nodes["n1"]
	rec.Gen = 2
	rec.Attempt = 2
	seeded.Nodes["n1"] = rec
	ctrl := defaultRunCtrl()
	ctrl.RunStatus = "RUNNING"
	ctrl.TerminalOutcome = "NONE"
	ctrl.NodeState = map[string]string{"n1": "PENDING"}
	ctrl.Gen = map[string]int{"n1": 2}
	ctrl.Attempt = map[string]int{"n1": 2}
	require.NoError(t, harness.StateManager().Set(ctx, actorrt.KeyActorEnvelope, actorrt.PersistedEnvelope[RunCtrl, RunDomain]{
		Control: ctrl,
		Domain:  seeded,
	}))
	require.NoError(t, harness.StateManager().Save(ctx))

	_, err = actor.DispatchNode(ctx, NodeActionRequest{NodeID: "n1"})
	require.NoError(t, err)
	_, err = actor.TaskTerminal(ctx, TaskTerminalRequest{NodeID: "n1", Gen: 2, Attempt: 3, Outcome: "SUCCEEDED"})
	require.NoError(t, err)
}

func TestRunActor_FinishRunRequiresAckAndCompleteDAG(t *testing.T) {
	t.Parallel()

	actor, harness := newRunTestActor(t, "run-finish")
	initTestRun(t, actor, "run-finish", false, nodeSpec("n1"), nodeSpec("n2", "n1"))
	ctx := t.Context()

	_, err := actor.FinishRun(ctx, FinishRunRequest{})
	require.ErrorIs(t, err, domain.ErrDAGIncomplete, "pending DAG nodes must surface ErrDAGIncomplete")
	var env actorrt.PersistedEnvelope[RunCtrl, RunDomain]
	require.NoError(t, harness.StateManager().Get(ctx, actorrt.KeyActorEnvelope, &env))
	assert.Equal(t, "RUNNING", env.Control.RunStatus)
	assert.Equal(t, domain.RunStatusRunning, env.Domain.Status)

	_, err = actor.DispatchNode(ctx, NodeActionRequest{NodeID: "n1"})
	require.NoError(t, err)
	_, err = actor.TaskTerminal(ctx, TaskTerminalRequest{NodeID: "n1", Gen: 0, Attempt: 1, Outcome: "SUCCEEDED"})
	require.NoError(t, err)
	_, err = actor.FinishRun(ctx, FinishRunRequest{})
	require.ErrorIs(t, err, actorrt.ErrGuardRejected, "pending AckNodeTerminal must block FinishRun")

	_, err = actor.AckNodeTerminal(ctx, NodeActionRequest{NodeID: "n1"})
	require.NoError(t, err)
	_, err = actor.FinishRun(ctx, FinishRunRequest{})
	require.ErrorIs(t, err, domain.ErrDAGIncomplete, "pending DAG node must block FinishRun")

	_, err = actor.DispatchNode(ctx, NodeActionRequest{NodeID: "n2"})
	require.NoError(t, err)
	_, err = actor.TaskTerminal(ctx, TaskTerminalRequest{NodeID: "n2", Gen: 0, Attempt: 1, Outcome: "SUCCEEDED"})
	require.NoError(t, err)
	_, err = actor.AckNodeTerminal(ctx, NodeActionRequest{NodeID: "n2"})
	require.NoError(t, err)
	ack, err := actor.FinishRun(ctx, FinishRunRequest{})
	require.NoError(t, err)
	assert.Equal(t, "SUCCEEDED", ack.RunStatus)
	assert.Equal(t, "SUCCEEDED", ack.TerminalOutcome)
}

func TestRunActor_RerunRejectsPendingDescendantAck(t *testing.T) {
	t.Parallel()

	actor, harness := newRunTestActor(t, "run-rerun-ack")
	initTestRun(t, actor, "run-rerun-ack", false, nodeSpec("n1"), nodeSpec("n2", "n1"))
	ctx := t.Context()

	_, err := actor.DispatchNode(ctx, NodeActionRequest{NodeID: "n1"})
	require.NoError(t, err)
	_, err = actor.TaskTerminal(ctx, TaskTerminalRequest{NodeID: "n1", Gen: 0, Attempt: 1, Outcome: "SUCCEEDED"})
	require.NoError(t, err)
	_, err = actor.AckNodeTerminal(ctx, NodeActionRequest{NodeID: "n1"})
	require.NoError(t, err)

	_, err = actor.DispatchNode(ctx, NodeActionRequest{NodeID: "n2"})
	require.NoError(t, err)
	_, err = actor.TaskTerminal(ctx, TaskTerminalRequest{NodeID: "n2", Gen: 0, Attempt: 1, Outcome: "SUCCEEDED"})
	require.NoError(t, err)

	_, err = actor.RerunNode(ctx, NodeActionRequest{NodeID: "n1"})
	require.ErrorIs(t, err, domain.ErrAckPending, "pending descendant terminal acknowledgement must block rerun")

	var env actorrt.PersistedEnvelope[RunCtrl, RunDomain]
	require.NoError(t, harness.StateManager().Get(ctx, actorrt.KeyActorEnvelope, &env))
	for _, nodeID := range []string{"n1", "n2"} {
		rec := env.Domain.Nodes[nodeID]
		assert.Equal(t, domain.NodeStatusSucceeded, rec.Status, nodeID)
		assert.Zero(t, rec.Gen, nodeID)
		assert.Equal(t, 1, rec.Attempt, nodeID)
		assert.Equal(t, "SUCCEEDED", env.Control.NodeState[nodeID], nodeID)
		assert.Zero(t, env.Control.Gen[nodeID], nodeID)
		assert.Equal(t, 1, env.Control.Attempt[nodeID], nodeID)
	}
	assert.True(t, env.Domain.Nodes["n2"].AckPending)
	assert.True(t, env.Control.AckPending["n2"])

	_, err = actor.AckNodeTerminal(ctx, NodeActionRequest{NodeID: "n2"})
	require.NoError(t, err)
	ack, err := actor.RerunNode(ctx, NodeActionRequest{NodeID: "n1"})
	require.NoError(t, err)
	assert.Equal(t, 1, ack.Gen)

	require.NoError(t, harness.StateManager().Get(ctx, actorrt.KeyActorEnvelope, &env))
	for _, nodeID := range []string{"n1", "n2"} {
		rec := env.Domain.Nodes[nodeID]
		assert.Equal(t, domain.NodeStatusPending, rec.Status, nodeID)
		assert.Equal(t, 1, rec.Gen, nodeID)
		assert.Zero(t, rec.Attempt, nodeID)
		assert.Equal(t, "PENDING", env.Control.NodeState[nodeID], nodeID)
		assert.Equal(t, 1, env.Control.Gen[nodeID], nodeID)
		assert.Zero(t, env.Control.Attempt[nodeID], nodeID)
	}
}

func TestRunActor_CooperativePauseQueuedResume(t *testing.T) {
	t.Parallel()

	actor, _ := newRunTestActor(t, "run-pause")
	initTestRun(t, actor, "run-pause", false, nodeSpec("n1"))
	ctx := t.Context()

	_, err := actor.DispatchNode(ctx, NodeActionRequest{NodeID: "n1"})
	require.NoError(t, err)
	ack, err := actor.PauseRun(ctx, PauseRunRequest{PauseMode: "COOPERATIVE"})
	require.NoError(t, err)
	assert.Equal(t, "PAUSING", ack.RunStatus)

	ack, err = actor.ResumeRun(ctx, ResumeRunRequest{})
	require.NoError(t, err)
	assert.True(t, ack.QueuedResume)
	_, err = actor.SettlePause(ctx, SettlePauseRequest{})
	require.ErrorIs(t, err, actorrt.ErrGuardRejected, "in-flight node must block pause settlement")

	_, err = actor.TaskTerminal(ctx, TaskTerminalRequest{NodeID: "n1", Gen: 0, Attempt: 1, Outcome: "SUCCEEDED"})
	require.NoError(t, err)
	_, err = actor.AckNodeTerminal(ctx, NodeActionRequest{NodeID: "n1"})
	require.NoError(t, err)
	ack, err = actor.SettlePause(ctx, SettlePauseRequest{})
	require.NoError(t, err)
	assert.Equal(t, "RUNNING", ack.RunStatus)
	assert.False(t, ack.QueuedResume)

	ack, err = actor.PauseRun(ctx, PauseRunRequest{PauseMode: "IMMEDIATE"})
	require.NoError(t, err)
	assert.Equal(t, "PAUSED", ack.RunStatus)
	ack, err = actor.ResumeRun(ctx, ResumeRunRequest{})
	require.NoError(t, err)
	assert.Equal(t, "RUNNING", ack.RunStatus)
}

func TestRunActor_CooperativePauseIdleAndInFlight(t *testing.T) {
	t.Parallel()

	t.Run("idle pause resumes directly", func(t *testing.T) {
		t.Parallel()

		actor, harness := newRunTestActor(t, "run-idle-pause")
		initTestRun(t, actor, "run-idle-pause", false, nodeSpec("n1"))
		ctx := t.Context()

		ack, err := actor.PauseRun(ctx, PauseRunRequest{PauseMode: "COOPERATIVE"})
		require.NoError(t, err)
		assert.Equal(t, "PAUSED", ack.RunStatus)

		var env actorrt.PersistedEnvelope[RunCtrl, RunDomain]
		require.NoError(t, harness.StateManager().Get(ctx, actorrt.KeyActorEnvelope, &env))
		assert.Equal(t, "PAUSED", env.Control.RunStatus)
		assert.Equal(t, "PAUSED", env.Domain.Status)

		ack, err = actor.ResumeRun(ctx, ResumeRunRequest{})
		require.NoError(t, err)
		assert.Equal(t, "RUNNING", ack.RunStatus)
		assert.False(t, ack.QueuedResume)
		require.NoError(t, harness.StateManager().Get(ctx, actorrt.KeyActorEnvelope, &env))
		assert.Equal(t, "RUNNING", env.Control.RunStatus)
		assert.Equal(t, "RUNNING", env.Domain.Status)
	})

	t.Run("in-flight pause drains and resumes", func(t *testing.T) {
		t.Parallel()

		actor, harness := newRunTestActor(t, "run-inflight-pause")
		initTestRun(t, actor, "run-inflight-pause", false, nodeSpec("n1"))
		ctx := t.Context()

		_, err := actor.DispatchNode(ctx, NodeActionRequest{NodeID: "n1"})
		require.NoError(t, err)
		ack, err := actor.PauseRun(ctx, PauseRunRequest{PauseMode: "COOPERATIVE"})
		require.NoError(t, err)
		assert.Equal(t, "PAUSING", ack.RunStatus)

		var env actorrt.PersistedEnvelope[RunCtrl, RunDomain]
		require.NoError(t, harness.StateManager().Get(ctx, actorrt.KeyActorEnvelope, &env))
		assert.Equal(t, "PAUSING", env.Control.RunStatus)
		assert.Equal(t, "PAUSING", env.Domain.Status)

		ack, err = actor.ResumeRun(ctx, ResumeRunRequest{})
		require.NoError(t, err)
		assert.True(t, ack.QueuedResume)
		_, err = actor.TaskTerminal(ctx, TaskTerminalRequest{NodeID: "n1", Gen: 0, Attempt: 1, Outcome: "SUCCEEDED"})
		require.NoError(t, err)
		_, err = actor.AckNodeTerminal(ctx, NodeActionRequest{NodeID: "n1"})
		require.NoError(t, err)
		ack, err = actor.SettlePause(ctx, SettlePauseRequest{})
		require.NoError(t, err)
		assert.Equal(t, "RUNNING", ack.RunStatus)
		assert.False(t, ack.QueuedResume)
	})
}

func TestRunActor_RerunCascadesToDescendants(t *testing.T) {
	t.Parallel()

	actor, harness := newRunTestActor(t, "run-rerun-cascade")
	initTestRun(t, actor, "run-rerun-cascade", false,
		nodeSpec("n1"),
		nodeSpec("n2", "n1"),
		nodeSpec("n3", "n2"),
	)
	ctx := t.Context()

	for _, nodeID := range []string{"n1", "n2", "n3"} {
		_, err := actor.DispatchNode(ctx, NodeActionRequest{NodeID: nodeID})
		require.NoError(t, err)
		_, err = actor.TaskTerminal(ctx, TaskTerminalRequest{NodeID: nodeID, Gen: 0, Attempt: 1, Outcome: "SUCCEEDED"})
		require.NoError(t, err)
		_, err = actor.AckNodeTerminal(ctx, NodeActionRequest{NodeID: nodeID})
		require.NoError(t, err)
	}

	ack, err := actor.RerunNode(ctx, NodeActionRequest{NodeID: "n1"})
	require.NoError(t, err)
	assert.Equal(t, 1, ack.Gen)

	var env actorrt.PersistedEnvelope[RunCtrl, RunDomain]
	require.NoError(t, harness.StateManager().Get(ctx, actorrt.KeyActorEnvelope, &env))
	for _, nodeID := range []string{"n1", "n2", "n3"} {
		rec := env.Domain.Nodes[nodeID]
		assert.Equal(t, "PENDING", rec.Status, nodeID)
		assert.Equal(t, 1, rec.Gen, nodeID)
		assert.Zero(t, rec.Attempt, nodeID)
		assert.Equal(t, "PENDING", env.Control.NodeState[nodeID], nodeID)
		assert.Equal(t, 1, env.Control.Gen[nodeID], nodeID)
		assert.Zero(t, env.Control.Attempt[nodeID], nodeID)
		assert.False(t, env.Control.AckPending[nodeID], nodeID)
	}

	_, err = actor.DispatchNode(ctx, NodeActionRequest{NodeID: "n1"})
	require.NoError(t, err)
	_, err = actor.TaskTerminal(ctx, TaskTerminalRequest{NodeID: "n1", Gen: 1, Attempt: 1, Outcome: "SUCCEEDED"})
	require.NoError(t, err)
	_, err = actor.AckNodeTerminal(ctx, NodeActionRequest{NodeID: "n1"})
	require.NoError(t, err)

	ack, err = actor.DispatchNode(ctx, NodeActionRequest{NodeID: "n2"})
	require.NoError(t, err)
	assert.Equal(t, 1, ack.Gen)
	assert.Equal(t, 1, ack.Attempt)
	state, err := actor.GetRunState(ctx, GetRunStateRequest{})
	require.NoError(t, err)
	n2 := findNode(t, state, "n2")
	assert.Equal(t, ack.Gen, n2.Gen)
	assert.Equal(t, ack.Attempt, n2.Attempt)
}

func TestRunActor_PersistenceReloadPreservesControlAndDomain(t *testing.T) {
	t.Parallel()

	actor, harness := newRunTestActor(t, "run-reload")
	initTestRun(t, actor, "run-reload", false,
		nodeSpec("n1"),
		nodeSpec("n2"),
		nodeSpec("n3", "n1"),
	)
	ctx := t.Context()

	_, err := actor.DispatchNode(ctx, NodeActionRequest{NodeID: "n1"})
	require.NoError(t, err)
	_, err = actor.TaskTerminal(ctx, TaskTerminalRequest{NodeID: "n1", Gen: 0, Attempt: 1, Outcome: "SUCCEEDED"})
	require.NoError(t, err)
	_, err = actor.AckNodeTerminal(ctx, NodeActionRequest{NodeID: "n1"})
	require.NoError(t, err)
	_, err = actor.RerunNode(ctx, NodeActionRequest{NodeID: "n1"})
	require.NoError(t, err)
	_, err = actor.DispatchNode(ctx, NodeActionRequest{NodeID: "n1"})
	require.NoError(t, err)
	_, err = actor.DispatchNode(ctx, NodeActionRequest{NodeID: "n2"})
	require.NoError(t, err)
	_, err = actor.TaskTerminal(ctx, TaskTerminalRequest{NodeID: "n1", Gen: 1, Attempt: 1, Outcome: "FAILED"})
	require.NoError(t, err)
	_, err = actor.PauseRun(ctx, PauseRunRequest{PauseMode: "COOPERATIVE"})
	require.NoError(t, err)
	_, err = actor.ResumeRun(ctx, ResumeRunRequest{})
	require.NoError(t, err)

	reloadedSM := harness.StateManager().SimulateDeactivate()
	reloaded := NewRunActor("run-reload", actorrt.Config[RunCtrl, RunDomain]{}, newRunLogic())
	reloaded.SetStateManager(reloadedSM)

	state, err := reloaded.GetRunState(ctx, GetRunStateRequest{})
	require.NoError(t, err)
	assert.Equal(t, "PAUSING", state.Status)
	assert.True(t, state.QueuedResume)
	n1 := findNode(t, state, "n1")
	assert.Equal(t, 1, n1.Gen)
	assert.Equal(t, 1, n1.Attempt)
	assert.True(t, n1.AckPending)
	assert.Equal(t, "FAILED", n1.Status)
	assert.Equal(t, "BLOCKED", findNode(t, state, "n3").Status)

	var env actorrt.PersistedEnvelope[RunCtrl, RunDomain]
	require.NoError(t, reloadedSM.Get(ctx, actorrt.KeyActorEnvelope, &env))
	assert.Equal(t, 1, env.Control.Gen["n1"])
	assert.Equal(t, 1, env.Control.Attempt["n1"])
	assert.True(t, env.Control.AckPending["n1"])
	assert.True(t, env.Control.QueuedResume)
	assert.Equal(t, "BLOCKED", env.Domain.Nodes["n3"].Status)
}

func TestRunActor_FailedSaveLeavesNoDirtyState(t *testing.T) {
	t.Parallel()

	actor, harness := newRunTestActor(t, "run-save")
	initTestRun(t, actor, "run-save", false, nodeSpec("n1"))
	ctx := t.Context()

	harness.StateManager().FailNextSave = true
	_, err := actor.DispatchNode(ctx, NodeActionRequest{NodeID: "n1"})
	require.Error(t, err)
	state, err := actor.GetRunState(ctx, GetRunStateRequest{})
	require.NoError(t, err)
	assert.Equal(t, "PENDING", findNode(t, state, "n1").Status)

	_, err = actor.DispatchNode(ctx, NodeActionRequest{NodeID: "n1"})
	require.NoError(t, err)
	_, err = actor.TaskTerminal(ctx, TaskTerminalRequest{NodeID: "n1", Gen: 0, Attempt: 1, Outcome: "SUCCEEDED"})
	require.NoError(t, err)
	_, err = actor.AckNodeTerminal(ctx, NodeActionRequest{NodeID: "n1"})
	require.NoError(t, err)

	harness.StateManager().FailNextSave = true
	_, err = actor.FinishRun(ctx, FinishRunRequest{})
	require.Error(t, err)
	state, err = actor.GetRunState(ctx, GetRunStateRequest{})
	require.NoError(t, err)
	assert.Equal(t, "RUNNING", state.Status)
	assert.Equal(t, "NONE", state.TerminalOutcome)

	cold := harness.StateManager().SimulateDeactivate()
	var env actorrt.PersistedEnvelope[RunCtrl, RunDomain]
	require.NoError(t, cold.Get(ctx, actorrt.KeyActorEnvelope, &env))
	assert.Equal(t, "RUNNING", env.Control.RunStatus)
	assert.Equal(t, "NONE", env.Control.TerminalOutcome)
}

func TestRunActor_CheckInvariants(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		mutate  func(*RunCtrl)
		wantErr string
	}{
		{
			name: "valid state",
			mutate: func(ctrl *RunCtrl) {
				ctrl.RunStatus = "SUCCEEDED"
				ctrl.TerminalOutcome = "SUCCEEDED"
				ctrl.NodeState["n1"] = "SUCCEEDED"
			},
		},
		{
			name: "terminal outcome mismatch",
			mutate: func(ctrl *RunCtrl) {
				ctrl.RunStatus = "SUCCEEDED"
				ctrl.TerminalOutcome = "FAILED"
			},
			wantErr: "Inv_TerminalRunImmutable",
		},
		{
			name: "terminal run with pending ack",
			mutate: func(ctrl *RunCtrl) {
				ctrl.RunStatus = "FAILED"
				ctrl.TerminalOutcome = "FAILED"
				ctrl.NodeState["n1"] = "FAILED"
				ctrl.AckPending["n1"] = true
			},
			wantErr: "Inv_TerminalRunNoPendingAck",
		},
		{
			name: "ack pending on non-terminal node",
			mutate: func(ctrl *RunCtrl) {
				ctrl.RunStatus = "RUNNING"
				ctrl.NodeState["n1"] = "DISPATCHED"
				ctrl.AckPending["n1"] = true
			},
			wantErr: "Inv_AckPendingOnlyOnTerminalNode",
		},
		{
			name: "stale callback accepted witness",
			mutate: func(ctrl *RunCtrl) {
				ctrl.RunStatus = "RUNNING"
				ctrl.StaleCallbackAccepted = true
			},
			wantErr: "Inv_NoStaleCallbackAccepted",
		},
		{
			name: "illegal dispatch witness",
			mutate: func(ctrl *RunCtrl) {
				ctrl.RunStatus = "RUNNING"
				ctrl.IllegalDispatch = true
			},
			wantErr: "Inv_NoIllegalDispatch",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctrl := defaultRunCtrl()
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

func findNode(t *testing.T, state *GetRunStateResp, addr string) domain.NodeRecord {
	t.Helper()
	for _, rec := range state.Nodes {
		if rec.Addr == addr {
			return rec
		}
	}
	require.FailNow(t, "node not found", addr)
	return domain.NodeRecord{}
}
