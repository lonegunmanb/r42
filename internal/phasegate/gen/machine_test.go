package phasegate

import (
	"encoding/json"
	"errors"
	"os"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"

	"github.com/lonegunmanb/r42/internal/phasegate/domain"
	"github.com/lonegunmanb/sofa/nib/actorrt"
	"github.com/lonegunmanb/sofa/nib/turnrt"
)

func newMachineTestActor(t *testing.T) *ResearchPhaseGateActor {
	t.Helper()
	actor, err := NewResearchPhaseGateActor(
		turnrt.Config[ResearchPhaseGateCtrl, ResearchPhaseGateDomain]{
			MachineType: "ResearchPhaseGate",
			MachineID:   t.Name(),
			InvariantHook: func(ResearchPhaseGateCtrl, ResearchPhaseGateDomain) error {
				return nil
			},
		},
		NewResearchPhaseGateLogic(),
	)
	require.NoError(t, err)
	t.Cleanup(func() {
		actor.Close()
	})
	return actor
}

var packageTestCleanup = func() {}

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m, goleak.Cleanup(func(exitCode int) {
		packageTestCleanup()
		os.Exit(exitCode)
	}))
}

func fullMachineStartRequest() StartRequest {
	return StartRequest{
		MaxCollectionRounds: 2,
		MaxFinalQCRounds:    2,
		BatchSize:           3,
		PhaseMode:           "FULL",
		FinalQCEnabled:      true,
		ReviseTriageEnabled: true,
	}
}

func assertCtrlMatchesDomain(t *testing.T, ctrl ResearchPhaseGateCtrl, dom ResearchPhaseGateDomain) {
	t.Helper()
	assert.Equal(t, ctrl.Phase, string(dom.Phase))
	assert.Equal(t, ctrl.PhaseMode, string(dom.PhaseMode))
	assert.Equal(t, ctrl.TerminalPhase, string(dom.TerminalPhase))
	assert.Equal(t, ctrl.FinalQCEnabled, dom.FinalQCEnabled)
	assert.Equal(t, ctrl.ReviseTriageEnabled, dom.ReviseTriageEnabled)
	assert.Equal(t, ctrl.CheckpointPending, dom.CheckpointPending)
	assert.Equal(t, ctrl.PausePending, dom.PausePending)
	assert.Equal(t, ctrl.SuspendedFromPhase, string(dom.SuspendedFromPhase))
	assert.Equal(t, ctrl.PausedNextPhase, string(dom.PausedNextPhase))
	assert.Equal(t, ctrl.CollectionRounds, dom.CollectionRounds)
	assert.Equal(t, ctrl.FinalQCRounds, dom.FinalQCRounds)
	assert.Equal(t, ctrl.UnreviewedCount, dom.UnreviewedCount)
	assert.Equal(t, ctrl.DecisionEpoch, dom.DecisionEpoch)
}

func requireMachinePhase(t *testing.T, actor *ResearchPhaseGateActor, want string) (ResearchPhaseGateCtrl, ResearchPhaseGateDomain) {
	t.Helper()
	ctrl, dom := actor.Snapshot()
	require.Equal(t, want, ctrl.Phase)
	require.NoError(t, CheckInvariants(ctrl))
	assertCtrlMatchesDomain(t, ctrl, dom)
	return ctrl, dom
}

func startMachine(t *testing.T, actor *ResearchPhaseGateActor, req StartRequest) StartResponse {
	t.Helper()
	resp, err := actor.Start(t.Context(), req)
	require.NoError(t, err)
	require.True(t, resp.Applied)
	return resp
}

func TestResearchPhaseGateActor_FullLifecycleAndBatchLock(t *testing.T) {
	t.Parallel()

	actor := newMachineTestActor(t)
	startMachine(t, actor, fullMachineStartRequest())
	ctrl, dom := requireMachinePhase(t, actor, "COLLECTION")
	assert.Equal(t, "FULL", ctrl.PhaseMode)
	assert.Equal(t, 3, dom.Config.BatchSize)

	for index := 1; index <= 3; index++ {
		resp, err := actor.RegisterEvidence(t.Context(), RegisterEvidenceRequest{EvidenceID: "evidence"})
		require.NoError(t, err)
		require.True(t, resp.Accepted)
		assert.Equal(t, index, resp.UnreviewedCount)
		assert.Equal(t, index == 3, resp.CheckpointPending)
	}
	lockedCtrl, lockedDom := requireMachinePhase(t, actor, "COLLECTION")
	assert.True(t, lockedCtrl.CheckpointPending)

	_, err := actor.RegisterEvidence(t.Context(), RegisterEvidenceRequest{EvidenceID: "overflow"})
	require.ErrorIs(t, err, actorrt.ErrGuardRejected)
	_, err = actor.CompleteCollection(t.Context(), CompleteCollectionRequest{})
	require.ErrorIs(t, err, actorrt.ErrGuardRejected)
	afterReject, afterRejectDom := actor.Snapshot()
	assert.Equal(t, lockedCtrl, afterReject)
	assert.Equal(t, lockedDom, afterRejectDom)

	checkpointResp, err := actor.AcceptCollectionCheckpoint(t.Context(), AcceptCollectionCheckpointRequest{})
	require.NoError(t, err)
	require.True(t, checkpointResp.Applied)
	ctrl, _ = requireMachinePhase(t, actor, "COLLECTION")
	assert.False(t, ctrl.CheckpointPending)
	assert.Zero(t, ctrl.UnreviewedCount)

	collectionResp, err := actor.CompleteCollection(t.Context(), CompleteCollectionRequest{})
	require.NoError(t, err)
	require.True(t, collectionResp.Applied)
	requireMachinePhase(t, actor, "COLLECTION_QC")

	qcResp, err := actor.SubmitCollectionQC(t.Context(), CollectionQCRequest{Verdict: "sufficient"})
	require.NoError(t, err)
	require.True(t, qcResp.Applied)
	ctrl, _ = requireMachinePhase(t, actor, "RESEARCH")
	assert.Equal(t, 1, ctrl.CollectionRounds)

	researchResp, err := actor.CompleteResearch(t.Context(), CompleteResearchRequest{})
	require.NoError(t, err)
	require.True(t, researchResp.Applied)
	requireMachinePhase(t, actor, "FINAL_QC")

	finalResp, err := actor.SubmitFinalQC(t.Context(), FinalQCRequest{Verdict: "revise"})
	require.NoError(t, err)
	require.True(t, finalResp.Applied)
	requireMachinePhase(t, actor, "REVISE_TRIAGE")

	triageResp, err := actor.SubmitTriage(t.Context(), ReviseTriageRequest{Verdict: "HAS_BLOCKER"})
	require.NoError(t, err)
	require.True(t, triageResp.Applied)
	requireMachinePhase(t, actor, "RESEARCH")

	_, err = actor.CompleteResearch(t.Context(), CompleteResearchRequest{})
	require.NoError(t, err)
	requireMachinePhase(t, actor, "FINAL_QC")

	passResp, err := actor.SubmitFinalQC(t.Context(), FinalQCRequest{Verdict: "pass"})
	require.NoError(t, err)
	require.True(t, passResp.Applied)
	ctrl, dom = requireMachinePhase(t, actor, "COMPLETE")
	assert.Equal(t, "COMPLETE", ctrl.TerminalPhase)
	assert.Equal(t, 2, ctrl.FinalQCRounds)
	assert.Equal(t, domain.TerminalPhaseComplete, dom.TerminalPhase)

	for name, action := range map[string]func() error{
		"cancel": func() error {
			_, cancelErr := actor.Cancel(t.Context(), CancelRequest{})
			return cancelErr
		},
		"request pause": func() error {
			_, pauseErr := actor.RequestPause(t.Context(), RequestPauseRequest{})
			return pauseErr
		},
		"complete research": func() error {
			_, completeErr := actor.CompleteResearch(t.Context(), CompleteResearchRequest{})
			return completeErr
		},
	} {
		t.Run("terminal rejects "+name, func(t *testing.T) {
			t.Parallel()
			require.ErrorIs(t, action(), actorrt.ErrGuardRejected)
		})
	}
}

func TestResearchPhaseGateActor_PhaseModes(t *testing.T) {
	t.Parallel()

	t.Run("collection only exhausts needs_more into complete", func(t *testing.T) {
		t.Parallel()
		actor := newMachineTestActor(t)
		req := fullMachineStartRequest()
		req.PhaseMode = "COLLECTION_ONLY"
		startMachine(t, actor, req)

		_, err := actor.CompleteCollection(t.Context(), CompleteCollectionRequest{})
		require.NoError(t, err)
		requireMachinePhase(t, actor, "COLLECTION_QC")

		qcResp, err := actor.SubmitCollectionQC(t.Context(), CollectionQCRequest{Verdict: "needs_more"})
		require.NoError(t, err)
		require.True(t, qcResp.Applied)
		requireMachinePhase(t, actor, "COLLECTION")

		_, err = actor.CompleteCollection(t.Context(), CompleteCollectionRequest{})
		require.NoError(t, err)
		requireMachinePhase(t, actor, "COLLECTION_QC")

		exhaustedResp, err := actor.SubmitCollectionQC(t.Context(), CollectionQCRequest{Verdict: "needs_more"})
		require.NoError(t, err)
		require.True(t, exhaustedResp.Applied)
		assert.True(t, exhaustedResp.UnresolvedCollectionGaps)
		ctrl, dom := requireMachinePhase(t, actor, "COMPLETE")
		assert.Equal(t, 2, ctrl.CollectionRounds)
		assert.Equal(t, "COMPLETE", ctrl.TerminalPhase)
		assert.True(t, dom.UnresolvedCollectionGaps)
	})

	t.Run("full exhausts needs_more into research", func(t *testing.T) {
		t.Parallel()
		actor := newMachineTestActor(t)
		startMachine(t, actor, fullMachineStartRequest())

		_, err := actor.CompleteCollection(t.Context(), CompleteCollectionRequest{})
		require.NoError(t, err)
		_, err = actor.SubmitCollectionQC(t.Context(), CollectionQCRequest{Verdict: "needs_more"})
		require.NoError(t, err)
		requireMachinePhase(t, actor, "COLLECTION")

		_, err = actor.CompleteCollection(t.Context(), CompleteCollectionRequest{})
		require.NoError(t, err)
		resp, err := actor.SubmitCollectionQC(t.Context(), CollectionQCRequest{Verdict: "needs_more"})
		require.NoError(t, err)
		require.True(t, resp.Applied)
		ctrl, _ := requireMachinePhase(t, actor, "RESEARCH")
		assert.Equal(t, 2, ctrl.CollectionRounds)
	})

	t.Run("research only without final qc completes directly", func(t *testing.T) {
		t.Parallel()
		actor := newMachineTestActor(t)
		req := fullMachineStartRequest()
		req.PhaseMode = "RESEARCH_ONLY"
		req.FinalQCEnabled = false
		req.ReviseTriageEnabled = false
		startMachine(t, actor, req)
		requireMachinePhase(t, actor, "RESEARCH")

		resp, err := actor.CompleteResearch(t.Context(), CompleteResearchRequest{})
		require.NoError(t, err)
		require.True(t, resp.Applied)
		ctrl, _ := requireMachinePhase(t, actor, "COMPLETE")
		assert.Zero(t, ctrl.FinalQCRounds)
	})

	t.Run("revise triage disabled retries then fails on budget", func(t *testing.T) {
		t.Parallel()
		actor := newMachineTestActor(t)
		req := fullMachineStartRequest()
		req.PhaseMode = "RESEARCH_ONLY"
		req.ReviseTriageEnabled = false
		startMachine(t, actor, req)

		_, err := actor.CompleteResearch(t.Context(), CompleteResearchRequest{})
		require.NoError(t, err)
		requireMachinePhase(t, actor, "FINAL_QC")

		retryResp, err := actor.SubmitFinalQC(t.Context(), FinalQCRequest{Verdict: "revise"})
		require.NoError(t, err)
		require.True(t, retryResp.Applied)
		requireMachinePhase(t, actor, "RESEARCH")

		_, err = actor.CompleteResearch(t.Context(), CompleteResearchRequest{})
		require.NoError(t, err)
		requireMachinePhase(t, actor, "FINAL_QC")

		failedResp, err := actor.SubmitFinalQC(t.Context(), FinalQCRequest{Verdict: "revise"})
		require.NoError(t, err)
		require.True(t, failedResp.Applied)
		ctrl, dom := requireMachinePhase(t, actor, "FAILED")
		assert.Equal(t, "FAILED", ctrl.TerminalPhase)
		assert.Equal(t, domain.TerminalReasonFinalQCBudgetExhausted, dom.TerminalReason)
	})

	t.Run("revise triage all downgraded completes", func(t *testing.T) {
		t.Parallel()
		actor := newMachineTestActor(t)
		req := fullMachineStartRequest()
		req.PhaseMode = "RESEARCH_ONLY"
		startMachine(t, actor, req)

		_, err := actor.CompleteResearch(t.Context(), CompleteResearchRequest{})
		require.NoError(t, err)
		_, err = actor.SubmitFinalQC(t.Context(), FinalQCRequest{Verdict: "revise"})
		require.NoError(t, err)
		requireMachinePhase(t, actor, "REVISE_TRIAGE")

		resp, err := actor.SubmitTriage(t.Context(), ReviseTriageRequest{Verdict: "ALL_DOWNGRADED"})
		require.NoError(t, err)
		require.True(t, resp.Applied)
		ctrl, _ := requireMachinePhase(t, actor, "COMPLETE")
		assert.Equal(t, 1, ctrl.FinalQCRounds)
	})

	t.Run("revise triage fail open repairs then exhausts", func(t *testing.T) {
		t.Parallel()
		actor := newMachineTestActor(t)
		req := fullMachineStartRequest()
		req.PhaseMode = "RESEARCH_ONLY"
		startMachine(t, actor, req)

		_, err := actor.CompleteResearch(t.Context(), CompleteResearchRequest{})
		require.NoError(t, err)
		_, err = actor.SubmitFinalQC(t.Context(), FinalQCRequest{Verdict: "revise"})
		require.NoError(t, err)

		repairResp, err := actor.SubmitTriage(t.Context(), ReviseTriageRequest{Verdict: "TRIAGE_FAIL_OPEN"})
		require.NoError(t, err)
		require.True(t, repairResp.Applied)
		requireMachinePhase(t, actor, "RESEARCH")

		_, err = actor.CompleteResearch(t.Context(), CompleteResearchRequest{})
		require.NoError(t, err)
		_, err = actor.SubmitFinalQC(t.Context(), FinalQCRequest{Verdict: "revise"})
		require.NoError(t, err)
		requireMachinePhase(t, actor, "REVISE_TRIAGE")

		exhaustedResp, err := actor.SubmitTriage(t.Context(), ReviseTriageRequest{Verdict: "HAS_BLOCKER"})
		require.NoError(t, err)
		require.True(t, exhaustedResp.Applied)
		ctrl, dom := requireMachinePhase(t, actor, "FAILED")
		assert.Equal(t, "FAILED", ctrl.TerminalPhase)
		assert.Equal(t, domain.TerminalReasonFinalQCBudgetExhausted, dom.TerminalReason)
	})
}

func TestResearchPhaseGateActor_StartValidation(t *testing.T) {
	t.Parallel()

	cases := map[string]func(*StartRequest){
		"zero max collection rounds":     func(req *StartRequest) { req.MaxCollectionRounds = 0 },
		"negative max collection rounds": func(req *StartRequest) { req.MaxCollectionRounds = -1 },
		"zero max final qc rounds":       func(req *StartRequest) { req.MaxFinalQCRounds = 0 },
		"negative max final qc rounds":   func(req *StartRequest) { req.MaxFinalQCRounds = -3 },
		"zero batch size":                func(req *StartRequest) { req.BatchSize = 0 },
		"negative batch size":            func(req *StartRequest) { req.BatchSize = -2 },
		"unknown phase mode":             func(req *StartRequest) { req.PhaseMode = "BOGUS" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			actor := newMachineTestActor(t)
			req := fullMachineStartRequest()
			mutate(&req)
			resp, err := actor.Start(t.Context(), req)
			require.NoError(t, err)
			assert.False(t, resp.Applied)
			ctrl, dom := actor.Snapshot()
			require.NoError(t, CheckInvariants(ctrl))
			assert.Equal(t, "IDLE", ctrl.Phase)
			assert.Equal(t, "FULL", ctrl.PhaseMode)
			assert.Equal(t, "NONE", ctrl.TerminalPhase)
			assert.Equal(t, ResearchPhaseGateDomain{}, dom)
		})
	}

	t.Run("second start is guard rejected", func(t *testing.T) {
		t.Parallel()
		actor := newMachineTestActor(t)
		startMachine(t, actor, fullMachineStartRequest())
		beforeCtrl, beforeDom := actor.Snapshot()
		_, err := actor.Start(t.Context(), fullMachineStartRequest())
		require.ErrorIs(t, err, actorrt.ErrGuardRejected)
		afterCtrl, afterDom := actor.Snapshot()
		assert.Equal(t, beforeCtrl, afterCtrl)
		assert.Equal(t, beforeDom, afterDom)
	})
}

func TestResearchPhaseGateActor_WaitingDecisionPreservesPausePending(t *testing.T) {
	t.Parallel()

	actor := newMachineTestActor(t)
	startMachine(t, actor, fullMachineStartRequest())
	_, err := actor.RegisterEvidence(t.Context(), RegisterEvidenceRequest{EvidenceID: "e1"})
	require.NoError(t, err)

	pauseResp, err := actor.RequestPause(t.Context(), RequestPauseRequest{})
	require.NoError(t, err)
	require.True(t, pauseResp.Applied)
	ctrl, _ := requireMachinePhase(t, actor, "COLLECTION")
	require.True(t, ctrl.PausePending)

	decisionResp, err := actor.RequestDecision(t.Context(), RequestDecisionRequest{DecisionID: "d1"})
	require.NoError(t, err)
	require.True(t, decisionResp.Applied)
	waitingCtrl, _ := requireMachinePhase(t, actor, "WAITING_DECISION")
	assert.Equal(t, "COLLECTION", waitingCtrl.SuspendedFromPhase)
	assert.True(t, waitingCtrl.PausePending)
	assert.Zero(t, waitingCtrl.UnreviewedCount)
	assert.False(t, waitingCtrl.CheckpointPending)
	assert.Equal(t, 1, waitingCtrl.SuspendedUnreviewedCount)

	staleResp, err := actor.ResumeFromDecision(t.Context(), ResumeFromDecisionRequest{DecisionEpoch: 1})
	require.NoError(t, err)
	assert.False(t, staleResp.Applied)
	afterStale, _ := actor.Snapshot()
	assert.Equal(t, waitingCtrl, afterStale)

	resumeResp, err := actor.ResumeFromDecision(t.Context(), ResumeFromDecisionRequest{DecisionEpoch: 0})
	require.NoError(t, err)
	require.True(t, resumeResp.Applied)
	assert.Equal(t, 1, resumeResp.DecisionEpoch)
	// The identity of the snapshot must be re-read because turns commit copies.
	resumedCtrl, _ := actor.Snapshot()
	require.Equal(t, "COLLECTION", resumedCtrl.Phase)
	assert.Equal(t, "NONE", resumedCtrl.SuspendedFromPhase)
	assert.True(t, resumedCtrl.PausePending)
	assert.Equal(t, 1, resumedCtrl.DecisionEpoch)
	assert.Equal(t, 1, resumedCtrl.UnreviewedCount)
	assert.Zero(t, resumedCtrl.SuspendedUnreviewedCount)

	collectionResp, err := actor.CompleteCollection(t.Context(), CompleteCollectionRequest{})
	require.NoError(t, err)
	require.True(t, collectionResp.Applied)
	pausedCtrl, _ := requireMachinePhase(t, actor, "PAUSED")
	assert.Equal(t, "COLLECTION_QC", pausedCtrl.PausedNextPhase)
	assert.False(t, pausedCtrl.PausePending)

	beforeIdempotent, _ := actor.Snapshot()
	idempotentResp, err := actor.RequestPause(t.Context(), RequestPauseRequest{})
	require.NoError(t, err)
	require.True(t, idempotentResp.Applied)
	afterIdempotent, _ := actor.Snapshot()
	assert.Equal(t, beforeIdempotent, afterIdempotent)

	unpauseResp, err := actor.ResumeFromPause(t.Context(), ResumeFromPauseRequest{})
	require.NoError(t, err)
	require.True(t, unpauseResp.Applied)
	resumedQC, _ := requireMachinePhase(t, actor, "COLLECTION_QC")
	assert.Equal(t, "NONE", resumedQC.PausedNextPhase)
	assert.False(t, resumedQC.PausePending)
}

func TestResearchPhaseGateActor_TerminalBeatsPausePending(t *testing.T) {
	t.Parallel()

	t.Run("complete clears pause pending", func(t *testing.T) {
		t.Parallel()
		actor := newMachineTestActor(t)
		req := fullMachineStartRequest()
		req.PhaseMode = "RESEARCH_ONLY"
		startMachine(t, actor, req)
		_, err := actor.CompleteResearch(t.Context(), CompleteResearchRequest{})
		require.NoError(t, err)
		_, err = actor.RequestPause(t.Context(), RequestPauseRequest{})
		require.NoError(t, err)

		passResp, err := actor.SubmitFinalQC(t.Context(), FinalQCRequest{Verdict: "pass"})
		require.NoError(t, err)
		require.True(t, passResp.Applied)
		ctrl, _ := requireMachinePhase(t, actor, "COMPLETE")
		assert.Equal(t, "COMPLETE", ctrl.TerminalPhase)
		assert.False(t, ctrl.PausePending)
		assert.Equal(t, "NONE", ctrl.PausedNextPhase)
	})

	t.Run("failed clears pause pending", func(t *testing.T) {
		t.Parallel()
		actor := newMachineTestActor(t)
		req := fullMachineStartRequest()
		req.PhaseMode = "RESEARCH_ONLY"
		req.ReviseTriageEnabled = false
		startMachine(t, actor, req)
		_, err := actor.CompleteResearch(t.Context(), CompleteResearchRequest{})
		require.NoError(t, err)
		_, err = actor.SubmitFinalQC(t.Context(), FinalQCRequest{Verdict: "revise"})
		require.NoError(t, err)
		_, err = actor.CompleteResearch(t.Context(), CompleteResearchRequest{})
		require.NoError(t, err)
		_, err = actor.RequestPause(t.Context(), RequestPauseRequest{})
		require.NoError(t, err)

		failedResp, err := actor.SubmitFinalQC(t.Context(), FinalQCRequest{Verdict: "revise"})
		require.NoError(t, err)
		require.True(t, failedResp.Applied)
		ctrl, _ := requireMachinePhase(t, actor, "FAILED")
		assert.Equal(t, "FAILED", ctrl.TerminalPhase)
		assert.False(t, ctrl.PausePending)
		assert.Equal(t, "NONE", ctrl.PausedNextPhase)
	})
}

func TestResearchPhaseGateActor_CancelPreemptsNonTerminal(t *testing.T) {
	t.Parallel()

	builders := map[string]func(*testing.T, *ResearchPhaseGateActor){
		"idle": func(*testing.T, *ResearchPhaseGateActor) {},
		"collection": func(t *testing.T, actor *ResearchPhaseGateActor) {
			t.Helper()
			startMachine(t, actor, fullMachineStartRequest())
		},
		"collection_qc": func(t *testing.T, actor *ResearchPhaseGateActor) {
			t.Helper()
			startMachine(t, actor, fullMachineStartRequest())
			_, err := actor.CompleteCollection(t.Context(), CompleteCollectionRequest{})
			require.NoError(t, err)
		},
		"research": func(t *testing.T, actor *ResearchPhaseGateActor) {
			t.Helper()
			startMachine(t, actor, fullMachineStartRequest())
			_, err := actor.CompleteCollection(t.Context(), CompleteCollectionRequest{})
			require.NoError(t, err)
			_, err = actor.SubmitCollectionQC(t.Context(), CollectionQCRequest{Verdict: "sufficient"})
			require.NoError(t, err)
		},
		"final_qc": func(t *testing.T, actor *ResearchPhaseGateActor) {
			t.Helper()
			req := fullMachineStartRequest()
			req.PhaseMode = "RESEARCH_ONLY"
			startMachine(t, actor, req)
			_, err := actor.CompleteResearch(t.Context(), CompleteResearchRequest{})
			require.NoError(t, err)
		},
		"revise_triage": func(t *testing.T, actor *ResearchPhaseGateActor) {
			t.Helper()
			req := fullMachineStartRequest()
			req.PhaseMode = "RESEARCH_ONLY"
			startMachine(t, actor, req)
			_, err := actor.CompleteResearch(t.Context(), CompleteResearchRequest{})
			require.NoError(t, err)
			_, err = actor.SubmitFinalQC(t.Context(), FinalQCRequest{Verdict: "revise"})
			require.NoError(t, err)
		},
		"waiting_decision": func(t *testing.T, actor *ResearchPhaseGateActor) {
			t.Helper()
			startMachine(t, actor, fullMachineStartRequest())
			_, err := actor.RequestDecision(t.Context(), RequestDecisionRequest{DecisionID: "d1"})
			require.NoError(t, err)
		},
		"paused": func(t *testing.T, actor *ResearchPhaseGateActor) {
			t.Helper()
			startMachine(t, actor, fullMachineStartRequest())
			_, err := actor.RequestPause(t.Context(), RequestPauseRequest{})
			require.NoError(t, err)
			_, err = actor.CompleteCollection(t.Context(), CompleteCollectionRequest{})
			require.NoError(t, err)
		},
	}

	for name, build := range builders {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			actor := newMachineTestActor(t)
			build(t, actor)

			cancelResp, err := actor.Cancel(t.Context(), CancelRequest{})
			require.NoError(t, err)
			require.True(t, cancelResp.Applied)
			ctrl, dom := actor.Snapshot()
			require.NoError(t, CheckInvariants(ctrl))
			assert.Equal(t, "FAILED", ctrl.Phase)
			assert.Equal(t, "FAILED", ctrl.TerminalPhase)
			assert.False(t, ctrl.CheckpointPending)
			assert.False(t, ctrl.PausePending)
			assert.Equal(t, "NONE", ctrl.SuspendedFromPhase)
			assert.Equal(t, "NONE", ctrl.PausedNextPhase)
			assert.Zero(t, ctrl.UnreviewedCount)
			assert.Equal(t, domain.TerminalReasonCancelled, dom.TerminalReason)

			beforeCtrl, beforeDom := actor.Snapshot()
			_, err = actor.Cancel(t.Context(), CancelRequest{})
			require.ErrorIs(t, err, actorrt.ErrGuardRejected)
			afterCtrl, afterDom := actor.Snapshot()
			assert.Equal(t, beforeCtrl, afterCtrl)
			assert.Equal(t, beforeDom, afterDom)
		})
	}
}

func TestResearchPhaseGateActor_ConcurrentTurnsAndSnapshotRestore(t *testing.T) {
	t.Parallel()

	actor := newMachineTestActor(t)
	req := fullMachineStartRequest()
	req.BatchSize = 10
	req.MaxCollectionRounds = 1
	startMachine(t, actor, req)

	const evidenceCalls = 16
	const pauseCalls = 8
	var waitGroup sync.WaitGroup
	evidenceErrs := make(chan error, evidenceCalls)
	pauseErrs := make(chan error, pauseCalls)
	for range evidenceCalls {
		waitGroup.Go(func() {
			_, err := actor.RegisterEvidence(t.Context(), RegisterEvidenceRequest{EvidenceID: "concurrent"})
			evidenceErrs <- err
		})
	}
	for range pauseCalls {
		waitGroup.Go(func() {
			_, err := actor.RequestPause(t.Context(), RequestPauseRequest{})
			pauseErrs <- err
		})
	}
	waitGroup.Wait()
	close(evidenceErrs)
	close(pauseErrs)

	accepted := 0
	rejected := 0
	for err := range evidenceErrs {
		switch {
		case err == nil:
			accepted++
		case errors.Is(err, actorrt.ErrGuardRejected):
			rejected++
		default:
			require.NoError(t, err)
		}
	}
	assert.Equal(t, 10, accepted)
	assert.Equal(t, 6, rejected)
	for err := range pauseErrs {
		require.NoError(t, err)
	}

	ctrl, dom := requireMachinePhase(t, actor, "COLLECTION")
	require.Equal(t, 10, ctrl.UnreviewedCount)
	require.True(t, ctrl.CheckpointPending)
	require.True(t, ctrl.PausePending)
	require.Equal(t, 10, dom.Config.BatchSize)
	require.Equal(t, 1, dom.Config.MaxCollectionRounds)

	ctrlRaw, err := json.Marshal(ctrl)
	require.NoError(t, err)
	domRaw, err := json.Marshal(dom)
	require.NoError(t, err)
	var restoredCtrl ResearchPhaseGateCtrl
	require.NoError(t, json.Unmarshal(ctrlRaw, &restoredCtrl))
	var restoredDom ResearchPhaseGateDomain
	require.NoError(t, json.Unmarshal(domRaw, &restoredDom))
	assert.Equal(t, ctrl, restoredCtrl)
	assert.Equal(t, dom, restoredDom)
	require.NoError(t, CheckInvariants(restoredCtrl))
	assertCtrlMatchesDomain(t, restoredCtrl, restoredDom)

	actor.Close()

	restored, err := RestoreResearchPhaseGateActor(
		turnrt.Config[ResearchPhaseGateCtrl, ResearchPhaseGateDomain]{
			MachineType: "ResearchPhaseGate",
			MachineID:   t.Name() + "-restored",
			InvariantHook: func(ResearchPhaseGateCtrl, ResearchPhaseGateDomain) error {
				return nil
			},
		},
		NewResearchPhaseGateLogic(),
		restoredCtrl,
		restoredDom,
	)
	require.NoError(t, err)
	t.Cleanup(restored.Close)

	restoredSnapshotCtrl, restoredSnapshotDom := restored.Snapshot()
	assert.Equal(t, restoredCtrl, restoredSnapshotCtrl)
	assert.Equal(t, restoredDom, restoredSnapshotDom)

	_, err = restored.RegisterEvidence(t.Context(), RegisterEvidenceRequest{EvidenceID: "overflow"})
	require.ErrorIs(t, err, actorrt.ErrGuardRejected)
	_, err = restored.CompleteCollection(t.Context(), CompleteCollectionRequest{})
	require.ErrorIs(t, err, actorrt.ErrGuardRejected)
	afterRejectCtrl, afterRejectDom := restored.Snapshot()
	assert.Equal(t, restoredCtrl, afterRejectCtrl)
	assert.Equal(t, restoredDom, afterRejectDom)

	checkpointResp, err := restored.AcceptCollectionCheckpoint(t.Context(), AcceptCollectionCheckpointRequest{})
	require.NoError(t, err)
	require.True(t, checkpointResp.Applied)
	pausedCtrl, _ := requireMachinePhase(t, restored, "PAUSED")
	assert.Equal(t, "COLLECTION", pausedCtrl.PausedNextPhase)
	assert.Zero(t, pausedCtrl.UnreviewedCount)
	assert.False(t, pausedCtrl.CheckpointPending)

	resumeResp, err := restored.ResumeFromPause(t.Context(), ResumeFromPauseRequest{})
	require.NoError(t, err)
	require.True(t, resumeResp.Applied)
	requireMachinePhase(t, restored, "COLLECTION")

	completeResp, err := restored.CompleteCollection(t.Context(), CompleteCollectionRequest{})
	require.NoError(t, err)
	require.True(t, completeResp.Applied)
	requireMachinePhase(t, restored, "COLLECTION_QC")

	qcResp, err := restored.SubmitCollectionQC(t.Context(), CollectionQCRequest{Verdict: "needs_more"})
	require.NoError(t, err)
	require.True(t, qcResp.Applied)
	assert.Equal(t, "RESEARCH", qcResp.Phase)
	assert.Equal(t, 1, qcResp.CollectionRounds)
	assert.True(t, qcResp.UnresolvedCollectionGaps)

	finalCtrl, finalDom := requireMachinePhase(t, restored, "RESEARCH")
	assert.Equal(t, 1, finalCtrl.CollectionRounds)
	assert.Equal(t, 1, finalDom.Config.MaxCollectionRounds)
	assert.Equal(t, 10, finalDom.Config.BatchSize)
	assert.True(t, finalDom.UnresolvedCollectionGaps)
}

func TestRestoreResearchPhaseGateActor_RejectsInvalidSnapshots(t *testing.T) {
	t.Parallel()

	actor := newMachineTestActor(t)
	startMachine(t, actor, fullMachineStartRequest())
	ctrl, dom := actor.Snapshot()

	cfg := turnrt.Config[ResearchPhaseGateCtrl, ResearchPhaseGateDomain]{
		MachineType: "ResearchPhaseGate",
		MachineID:   t.Name(),
	}
	logic := NewResearchPhaseGateLogic()

	t.Run("phase parity mismatch rejected", func(t *testing.T) {
		t.Parallel()
		mismatched := dom
		mismatched.Phase = domain.PhaseResearch
		_, err := RestoreResearchPhaseGateActor(cfg, logic, ctrl, mismatched)
		require.Error(t, err)
	})

	t.Run("configured collection limit violation rejected", func(t *testing.T) {
		t.Parallel()
		overLimit := dom
		overLimit.CollectionRounds = overLimit.Config.MaxCollectionRounds + 1
		overLimitCtrl := ctrl
		overLimitCtrl.CollectionRounds = overLimit.CollectionRounds
		_, err := RestoreResearchPhaseGateActor(cfg, logic, overLimitCtrl, overLimit)
		require.Error(t, err)
	})

	t.Run("suspended collection leak rejected", func(t *testing.T) {
		t.Parallel()
		leaked := ctrl
		leaked.Phase = "WAITING_DECISION"
		leaked.SuspendedFromPhase = "COLLECTION"
		leaked.UnreviewedCount = 1
		leakedDom := dom
		leakedDom.Phase = domain.PhaseWaitingDecision
		leakedDom.SuspendedFromPhase = domain.PhaseCollection
		leakedDom.UnreviewedCount = 1
		_, err := RestoreResearchPhaseGateActor(cfg, logic, leaked, leakedDom)
		require.Error(t, err)
	})
}
