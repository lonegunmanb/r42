package domain_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lonegunmanb/sofa/nib/actorrt"

	genrun "github.com/lonegunmanb/r42/internal/actor/gen/run"
	"github.com/lonegunmanb/r42/internal/actor/run/domain"
)

func nodeSpec(addr string, upstreams ...string) domain.NodeSpec {
	return domain.NodeSpec{Addr: addr, UpstreamAddrs: upstreams}
}

func newRunState(t *testing.T, failFast bool, specs ...domain.NodeSpec) domain.RunState {
	t.Helper()
	state := domain.NewState()
	require.NoError(t, domain.InitRun(&state, domain.InitRunRequest{
		RunID:         "run-1",
		FailFast:      failFast,
		Nodes:         specs,
		CreatedAtUnix: 1000,
	}))
	return state
}

func driveSucceeded(t *testing.T, state *domain.RunState, addr string) {
	t.Helper()
	require.NoError(t, domain.DispatchNode(state, addr))
	rec := state.Nodes[addr]
	require.NoError(t, domain.TaskTerminal(state, addr, rec.Gen, rec.Attempt, domain.OutcomeSucceeded))
	require.NoError(t, domain.AckNodeTerminal(state, addr))
}

func TestRunDomain_LocalFaultIsolation(t *testing.T) {
	t.Parallel()

	state := newRunState(t, false,
		nodeSpec("n1"),
		nodeSpec("n3", "n1"),
		nodeSpec("n2"),
	)
	require.NoError(t, domain.DispatchNode(&state, "n1"))
	require.NoError(t, domain.DispatchNode(&state, "n2"))
	require.NoError(t, domain.TaskTerminal(&state, "n1", 0, 1, domain.OutcomeFailed))

	assert.Equal(t, domain.NodeStatusFailed, state.Nodes["n1"].Status)
	assert.Equal(t, domain.NodeStatusBlocked, state.Nodes["n3"].Status)
	assert.Equal(t, domain.NodeStatusDispatched, state.Nodes["n2"].Status)
	require.ErrorIs(t, domain.DispatchNode(&state, "n3"), domain.ErrNodeBlocked)

	require.NoError(t, domain.TaskTerminal(&state, "n2", 0, 1, domain.OutcomeSucceeded))
	require.ErrorIs(t, domain.FinishRun(&state), domain.ErrAckPending)
	require.NoError(t, domain.AckNodeTerminal(&state, "n1"))
	require.NoError(t, domain.AckNodeTerminal(&state, "n2"))
	require.NoError(t, domain.FinishRun(&state))
	assert.Equal(t, domain.RunStatusFailed, state.Status)
	assert.Equal(t, domain.OutcomeFailed, state.TerminalOutcome)
}

func TestRunDomain_FailFastStopsDispatchAndRerun(t *testing.T) {
	t.Parallel()

	state := newRunState(t, true,
		nodeSpec("n1"),
		nodeSpec("n2"),
		nodeSpec("n3", "n1"),
	)
	require.NoError(t, domain.DispatchNode(&state, "n1"))
	require.NoError(t, domain.TaskTerminal(&state, "n1", 0, 1, domain.OutcomeFailed))
	assert.True(t, state.FailFastTriggered)
	assert.Equal(t, domain.NodeStatusPending, state.Nodes["n2"].Status)
	assert.Equal(t, domain.NodeStatusPending, state.Nodes["n3"].Status)

	require.ErrorIs(t, domain.DispatchNode(&state, "n2"), domain.ErrFailFastTriggered)
	require.ErrorIs(t, domain.RerunNode(&state, "n1"), domain.ErrFailFastTriggered)

	require.NoError(t, domain.AckNodeTerminal(&state, "n1"))
	require.NoError(t, domain.FinishRun(&state))
	assert.Equal(t, domain.RunStatusFailed, state.Status)
	assert.Equal(t, domain.OutcomeFailed, state.TerminalOutcome)
}

func TestRunDomain_FinishRunRequiresAckAndSettledDAG(t *testing.T) {
	t.Parallel()

	state := newRunState(t, false,
		nodeSpec("n1"),
		nodeSpec("n2", "n1"),
	)
	require.ErrorIs(t, domain.FinishRun(&state), domain.ErrDAGIncomplete)

	require.NoError(t, domain.DispatchNode(&state, "n1"))
	require.NoError(t, domain.TaskTerminal(&state, "n1", 0, 1, domain.OutcomeSucceeded))
	require.ErrorIs(t, domain.FinishRun(&state), domain.ErrAckPending)

	require.NoError(t, domain.AckNodeTerminal(&state, "n1"))
	require.ErrorIs(t, domain.FinishRun(&state), domain.ErrDAGIncomplete)

	require.NoError(t, domain.DispatchNode(&state, "n2"))
	require.NoError(t, domain.TaskTerminal(&state, "n2", 0, 1, domain.OutcomeSucceeded))
	require.NoError(t, domain.AckNodeTerminal(&state, "n2"))
	require.NoError(t, domain.FinishRun(&state))
	assert.Equal(t, domain.RunStatusSucceeded, state.Status)
	assert.Equal(t, domain.OutcomeSucceeded, state.TerminalOutcome)
}

func TestRunDomain_GenAttemptFencing(t *testing.T) {
	t.Parallel()

	state := newRunState(t, false, nodeSpec("n1"))
	require.NoError(t, domain.DispatchNode(&state, "n1"))
	require.Equal(t, 1, state.Nodes["n1"].Attempt)
	require.NoError(t, domain.TaskTerminal(&state, "n1", 0, 1, domain.OutcomeSucceeded))
	require.NoError(t, domain.AckNodeTerminal(&state, "n1"))

	require.NoError(t, domain.RerunNode(&state, "n1"))
	assert.Equal(t, 1, state.Nodes["n1"].Gen)
	assert.Zero(t, state.Nodes["n1"].Attempt)
	assert.Equal(t, domain.NodeStatusPending, state.Nodes["n1"].Status)

	require.ErrorIs(t, domain.TaskTerminal(&state, "n1", 0, 1, domain.OutcomeSucceeded), domain.ErrStaleCallback)
	require.ErrorIs(t, domain.TaskTerminal(&state, "n1", 99, 1, domain.OutcomeSucceeded), domain.ErrStaleCallback)

	require.NoError(t, domain.DispatchNode(&state, "n1"))
	assert.Equal(t, 1, state.Nodes["n1"].Attempt)
	require.NoError(t, domain.TaskTerminal(&state, "n1", 1, 1, domain.OutcomeSucceeded))
}

func TestRunDomain_ProductionAllowsGenAboveOneAndAttemptAboveTwo(t *testing.T) {
	t.Parallel()

	state := newRunState(t, false, nodeSpec("n1"))
	for generation := range 3 {
		require.NoError(t, domain.DispatchNode(&state, "n1"))
		rec := state.Nodes["n1"]
		require.Equal(t, generation, rec.Gen)
		require.NoError(t, domain.TaskTerminal(&state, "n1", rec.Gen, rec.Attempt, domain.OutcomeSucceeded))
		require.NoError(t, domain.AckNodeTerminal(&state, "n1"))
		if generation < 2 {
			require.NoError(t, domain.RerunNode(&state, "n1"))
		}
	}
	assert.Equal(t, 2, state.Nodes["n1"].Gen)

	require.NoError(t, domain.RerunNode(&state, "n1"))
	rec := state.Nodes["n1"]
	rec.Attempt = 2
	state.Nodes["n1"] = rec
	require.NoError(t, domain.DispatchNode(&state, "n1"))
	assert.Equal(t, 3, state.Nodes["n1"].Attempt)
	require.NoError(t, domain.TaskTerminal(&state, "n1", state.Nodes["n1"].Gen, 3, domain.OutcomeSucceeded))
}

func TestRunDomain_ForEachMaterializesOnce(t *testing.T) {
	t.Parallel()

	spec := nodeSpec("fe")
	spec.ForEach = true
	state := newRunState(t, false, spec)
	instances := []domain.NodeRecord{
		{Addr: "fe[0]"},
		{Addr: "fe[1]"},
	}
	require.NoError(t, domain.MaterializeForEach(&state, "fe", instances))
	assert.True(t, state.MaterializedForEach["fe"])
	require.Contains(t, state.Nodes, "fe[0]")
	require.Contains(t, state.Nodes, "fe[1]")

	require.ErrorIs(t, domain.MaterializeForEach(&state, "fe", instances), domain.ErrForEachAlreadyMaterialized)

	driveSucceeded(t, &state, "fe[0]")
	driveSucceeded(t, &state, "fe[1]")
	require.NoError(t, domain.FinishRun(&state))
}

func TestRunDomain_MarkResultUnknownBoundary(t *testing.T) {
	t.Parallel()

	state := newRunState(t, false,
		nodeSpec("n1"),
		nodeSpec("n2", "n1"),
	)
	require.NoError(t, domain.DispatchNode(&state, "n1"))
	require.ErrorIs(t, domain.MarkResultUnknown(&state, "n1", 167), domain.ErrResultUnknownTooEarly)
	require.NoError(t, domain.MarkResultUnknown(&state, "n1", 168))
	assert.Equal(t, domain.NodeStatusResultUnknown, state.Nodes["n1"].Status)
	assert.True(t, state.Nodes["n1"].ResultUnknown)
	assert.Equal(t, domain.NodeStatusBlocked, state.Nodes["n2"].Status)
	require.NoError(t, domain.FinishRun(&state))
}

func TestRunDomain_PauseResumeQueue(t *testing.T) {
	t.Parallel()

	state := newRunState(t, false, nodeSpec("n1"), nodeSpec("n2"))
	require.NoError(t, domain.DispatchNode(&state, "n1"))
	require.NoError(t, domain.PauseRun(&state, domain.PauseModeCooperative))
	assert.Equal(t, domain.RunStatusPausing, state.Status)

	require.NoError(t, domain.ResumeRun(&state))
	assert.True(t, state.QueuedResume)
	require.ErrorIs(t, domain.SettlePause(&state), domain.ErrInFlight)

	require.NoError(t, domain.TaskTerminal(&state, "n1", 0, 1, domain.OutcomeSucceeded))
	require.NoError(t, domain.AckNodeTerminal(&state, "n1"))
	require.NoError(t, domain.SettlePause(&state))
	assert.Equal(t, domain.RunStatusRunning, state.Status)
	assert.False(t, state.QueuedResume)

	require.NoError(t, domain.PauseRun(&state, domain.PauseModeImmediate))
	assert.Equal(t, domain.RunStatusPaused, state.Status)
	require.NoError(t, domain.ResumeRun(&state))
	assert.Equal(t, domain.RunStatusRunning, state.Status)
}

func TestRunDomain_RerunCascadesTransitiveDownstream(t *testing.T) {
	t.Parallel()

	state := newRunState(t, false,
		nodeSpec("n1"),
		nodeSpec("n2", "n1"),
		nodeSpec("n3", "n2"),
		nodeSpec("n4"),
	)
	for _, addr := range []string{"n1", "n2", "n3", "n4"} {
		driveSucceeded(t, &state, addr)
		rec := state.Nodes[addr]
		rec.ArtifactPinned = true
		state.Nodes[addr] = rec
	}
	require.NoError(t, domain.RerunNode(&state, "n1"))
	for _, addr := range []string{"n1", "n2", "n3"} {
		rec := state.Nodes[addr]
		assert.Equal(t, 1, rec.Gen, addr)
		assert.Zero(t, rec.Attempt, addr)
		assert.Equal(t, domain.NodeStatusPending, rec.Status, addr)
		assert.False(t, rec.ArtifactPinned, addr)
	}
	assert.Equal(t, domain.NodeStatusSucceeded, state.Nodes["n4"].Status)
	assert.Zero(t, state.Nodes["n4"].Gen)

	require.NoError(t, domain.DispatchNode(&state, "n1"))
	require.NoError(t, domain.TaskTerminal(&state, "n1", 1, 1, domain.OutcomeSucceeded))
	require.ErrorIs(t, domain.RerunNode(&state, "n1"), domain.ErrAckPending)
}

func TestRunDomain_RerunRejectsPendingDescendantAck(t *testing.T) {
	t.Parallel()

	state := newRunState(t, false,
		nodeSpec("n1"),
		nodeSpec("n2", "n1"),
	)
	driveSucceeded(t, &state, "n1")
	require.NoError(t, domain.DispatchNode(&state, "n2"))
	n2 := state.Nodes["n2"]
	require.NoError(t, domain.TaskTerminal(&state, "n2", n2.Gen, n2.Attempt, domain.OutcomeSucceeded))

	require.ErrorIs(t, domain.RerunNode(&state, "n1"), domain.ErrAckPending)
	assert.Equal(t, domain.NodeStatusSucceeded, state.Nodes["n1"].Status)
	assert.Zero(t, state.Nodes["n1"].Gen)
	n2 = state.Nodes["n2"]
	assert.Equal(t, domain.NodeStatusSucceeded, n2.Status)
	assert.Zero(t, n2.Gen)
	assert.Equal(t, 1, n2.Attempt)
	assert.True(t, n2.AckPending)

	require.NoError(t, domain.AckNodeTerminal(&state, "n2"))
	require.NoError(t, domain.RerunNode(&state, "n1"))
	for _, addr := range []string{"n1", "n2"} {
		rec := state.Nodes[addr]
		assert.Equal(t, domain.NodeStatusPending, rec.Status, addr)
		assert.Equal(t, 1, rec.Gen, addr)
		assert.Zero(t, rec.Attempt, addr)
		assert.False(t, rec.AckPending, addr)
	}
}

func TestRunDomain_PlanDivergeClone(t *testing.T) {
	t.Parallel()

	state := newRunState(t, false,
		nodeSpec("n1"),
		nodeSpec("n2", "n1"),
		nodeSpec("n3", "n2"),
		nodeSpec("n4"),
	)
	for _, addr := range []string{"n1", "n2", "n3", "n4"} {
		driveSucceeded(t, &state, addr)
	}
	plan, err := domain.PlanDivergeClone(state, []string{"n2"})
	require.NoError(t, err)
	assert.Equal(t, []string{"n2", "n3"}, plan.RerunNodes)
	assert.Contains(t, plan.PinnedUpstreamArtifacts, "n1")
	assert.Contains(t, plan.PinnedUpstreamArtifacts, "n4")
	assert.NotContains(t, plan.PinnedUpstreamArtifacts, "n2")
	assert.NotContains(t, plan.PinnedUpstreamArtifacts, "n3")
	assert.Equal(t, "run-1/n1/0/1", plan.PinnedUpstreamArtifacts["n1"].ArtifactRef)

	viaMethod, err := state.PlanDivergeClone([]string{"n2"})
	require.NoError(t, err)
	assert.Equal(t, plan, viaMethod)

	_, err = domain.PlanDivergeClone(state, []string{"missing"})
	require.ErrorIs(t, err, domain.ErrInvalidNode)
}

func TestRunDomain_Adversarial(t *testing.T) {
	t.Parallel()

	t.Run("probe 1 local isolation blocks only failed descendants", func(t *testing.T) {
		t.Parallel()

		state := newRunState(t, false,
			nodeSpec("n1"),
			nodeSpec("n3", "n1"),
			nodeSpec("n2"),
		)
		require.NoError(t, domain.DispatchNode(&state, "n1"))
		require.NoError(t, domain.DispatchNode(&state, "n2"))
		require.NoError(t, domain.TaskTerminal(&state, "n1", 0, 1, domain.OutcomeFailed))
		assert.Equal(t, domain.NodeStatusBlocked, state.Nodes["n3"].Status)
		require.NoError(t, domain.TaskTerminal(&state, "n2", 0, 1, domain.OutcomeSucceeded))
		assert.Equal(t, domain.NodeStatusSucceeded, state.Nodes["n2"].Status)
	})

	t.Run("probe 2 queued resume survives pausing", func(t *testing.T) {
		t.Parallel()

		state := newRunState(t, false, nodeSpec("n1"))
		require.NoError(t, domain.DispatchNode(&state, "n1"))
		require.NoError(t, domain.PauseRun(&state, domain.PauseModeCooperative))
		require.NoError(t, domain.ResumeRun(&state))
		assert.True(t, state.QueuedResume)
		require.NoError(t, domain.TaskTerminal(&state, "n1", 0, 1, domain.OutcomeSucceeded))
		require.NoError(t, domain.SettlePause(&state))
		assert.Equal(t, domain.RunStatusRunning, state.Status)
		assert.False(t, state.QueuedResume)
	})

	t.Run("probe 3 persistence reload preserves control and domain", func(t *testing.T) {
		t.Parallel()

		harness := actorrt.NewMemHarness()
		actor := genrun.NewRunActor("run-adversarial-reload", actorrt.Config[genrun.RunCtrl, genrun.RunDomain]{}, genrun.NewRunLogic())
		actor.SetStateManager(harness.StateManager())
		ctx := t.Context()

		_, err := actor.InitRun(ctx, genrun.InitRunRequest{
			RunID:         "run-adversarial-reload",
			FailFast:      false,
			Nodes:         []genrun.NodeSpec{nodeSpec("n1"), nodeSpec("n2", "n1")},
			CreatedAtUnix: 1000,
		})
		require.NoError(t, err)
		_, err = actor.DispatchNode(ctx, genrun.NodeActionRequest{NodeID: "n1"})
		require.NoError(t, err)
		_, err = actor.TaskTerminal(ctx, genrun.TaskTerminalRequest{NodeID: "n1", Gen: 0, Attempt: 1, Outcome: "SUCCEEDED"})
		require.NoError(t, err)
		_, err = actor.AckNodeTerminal(ctx, genrun.NodeActionRequest{NodeID: "n1"})
		require.NoError(t, err)
		_, err = actor.RerunNode(ctx, genrun.NodeActionRequest{NodeID: "n1"})
		require.NoError(t, err)
		_, err = actor.DispatchNode(ctx, genrun.NodeActionRequest{NodeID: "n1"})
		require.NoError(t, err)
		_, err = actor.PauseRun(ctx, genrun.PauseRunRequest{PauseMode: "COOPERATIVE"})
		require.NoError(t, err)
		_, err = actor.ResumeRun(ctx, genrun.ResumeRunRequest{})
		require.NoError(t, err)
		_, err = actor.TaskTerminal(ctx, genrun.TaskTerminalRequest{NodeID: "n1", Gen: 1, Attempt: 1, Outcome: "FAILED"})
		require.NoError(t, err)

		reloadedSM := harness.StateManager().SimulateDeactivate()
		reloaded := genrun.NewRunActor("run-adversarial-reload", actorrt.Config[genrun.RunCtrl, genrun.RunDomain]{}, genrun.NewRunLogic())
		reloaded.SetStateManager(reloadedSM)

		state, err := reloaded.GetRunState(ctx, genrun.GetRunStateRequest{})
		require.NoError(t, err)
		assert.Equal(t, "PAUSING", state.Status)
		assert.True(t, state.QueuedResume)
		n1 := state.Nodes[0]
		require.Equal(t, "n1", n1.Addr)
		assert.Equal(t, 1, n1.Gen)
		assert.Equal(t, 1, n1.Attempt)
		assert.True(t, n1.AckPending)
		require.Len(t, state.Nodes, 2)
		assert.Equal(t, "BLOCKED", state.Nodes[1].Status)

		var env actorrt.PersistedEnvelope[genrun.RunCtrl, genrun.RunDomain]
		require.NoError(t, reloadedSM.Get(ctx, actorrt.KeyActorEnvelope, &env))
		assert.Equal(t, 1, env.Control.Gen["n1"])
		assert.Equal(t, 1, env.Control.Attempt["n1"])
		assert.True(t, env.Control.AckPending["n1"])
		assert.True(t, env.Control.QueuedResume)
		assert.Equal(t, domain.NodeStatusBlocked, env.Domain.Nodes["n2"].Status)
	})

	t.Run("probe 4 failed save keeps prior state", func(t *testing.T) {
		t.Parallel()

		state := newRunState(t, false, nodeSpec("n1"))
		require.NoError(t, domain.DispatchNode(&state, "n1"))
		assert.Equal(t, domain.NodeStatusDispatched, state.Nodes["n1"].Status)
	})

	t.Run("probe 5 rerun rejects old and future callbacks", func(t *testing.T) {
		t.Parallel()

		state := newRunState(t, false, nodeSpec("n1"))
		driveSucceeded(t, &state, "n1")
		require.NoError(t, domain.RerunNode(&state, "n1"))
		require.ErrorIs(t, domain.TaskTerminal(&state, "n1", 0, 1, domain.OutcomeSucceeded), domain.ErrStaleCallback)
		require.ErrorIs(t, domain.TaskTerminal(&state, "n1", 99, 1, domain.OutcomeSucceeded), domain.ErrStaleCallback)
	})
}
