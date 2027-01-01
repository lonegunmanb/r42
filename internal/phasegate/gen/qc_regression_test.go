package phasegate

import (
	"encoding/json"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lonegunmanb/sofa/nib/actorrt"
	"github.com/lonegunmanb/sofa/nib/turnrt"
)

func newQCConfiguredActor(t *testing.T, hook func(ResearchPhaseGateCtrl, ResearchPhaseGateDomain) error) *ResearchPhaseGateActor {
	t.Helper()
	if hook == nil {
		hook = func(ResearchPhaseGateCtrl, ResearchPhaseGateDomain) error { return nil }
	}
	actor, err := NewResearchPhaseGateActor(
		turnrt.Config[ResearchPhaseGateCtrl, ResearchPhaseGateDomain]{
			MachineType:   "ResearchPhaseGate",
			MachineID:     t.Name(),
			InvariantHook: hook,
		},
		NewResearchPhaseGateLogic(),
	)
	require.NoError(t, err)
	t.Cleanup(actor.Close)
	return actor
}

func TestQC001_GeneratedActorPreservesGapContextAtCollectionExhaustion(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		mode      string
		verdict   string
		wantPhase string
		wantGaps  bool
	}{
		{
			name:      "full needs_more exhaustion routes to research with unresolved gaps",
			mode:      "FULL",
			verdict:   "needs_more",
			wantPhase: "RESEARCH",
			wantGaps:  true,
		},
		{
			name:      "collection only needs_more exhaustion completes with unresolved gaps",
			mode:      "COLLECTION_ONLY",
			verdict:   "needs_more",
			wantPhase: "COMPLETE",
			wantGaps:  true,
		},
		{
			name:      "full sufficient clears unresolved gaps",
			mode:      "FULL",
			verdict:   "sufficient",
			wantPhase: "RESEARCH",
			wantGaps:  false,
		},
		{
			name:      "collection only sufficient completes without unresolved gaps",
			mode:      "COLLECTION_ONLY",
			verdict:   "sufficient",
			wantPhase: "COMPLETE",
			wantGaps:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			actor := newQCConfiguredActor(t, nil)
			startMachine(t, actor, StartRequest{
				MaxCollectionRounds: 1,
				MaxFinalQCRounds:    2,
				BatchSize:           2,
				PhaseMode:           tt.mode,
				FinalQCEnabled:      true,
			})
			registerResp, err := actor.RegisterEvidence(t.Context(), RegisterEvidenceRequest{EvidenceID: "e1"})
			require.NoError(t, err)
			require.True(t, registerResp.Accepted)
			completeResp, err := actor.CompleteCollection(t.Context(), CompleteCollectionRequest{})
			require.NoError(t, err)
			require.True(t, completeResp.Applied)

			resp, err := actor.SubmitCollectionQC(t.Context(), CollectionQCRequest{Verdict: tt.verdict})
			require.NoError(t, err)
			assert.True(t, resp.Applied)
			assert.Equal(t, tt.wantPhase, resp.Phase)
			assert.Equal(t, tt.wantGaps, resp.UnresolvedCollectionGaps)
			assert.Equal(t, 1, resp.CollectionRounds)

			ctrl, dom := actor.Snapshot()
			assert.Equal(t, tt.wantPhase, ctrl.Phase)
			assert.Equal(t, tt.wantGaps, dom.UnresolvedCollectionGaps)
			assert.Equal(t, tt.wantPhase, string(dom.Phase))
			assert.Equal(t, 1, dom.CollectionRounds)
		})
	}
}

func TestQC014_RestoreRejectsMissingRunBudget(t *testing.T) {
	t.Parallel()

	cfg := turnrt.Config[ResearchPhaseGateCtrl, ResearchPhaseGateDomain]{}
	logic := NewResearchPhaseGateLogic()

	original, err := NewResearchPhaseGateActor(cfg, logic)
	require.NoError(t, err)
	t.Cleanup(original.Close)
	startResp, err := original.Start(t.Context(), StartRequest{
		PhaseMode:           "RESEARCH_ONLY",
		MaxCollectionRounds: 2,
		MaxFinalQCRounds:    2,
		BatchSize:           10,
		FinalQCEnabled:      true,
	})
	require.NoError(t, err)
	require.True(t, startResp.Applied)
	completeResp, err := original.CompleteResearch(t.Context(), CompleteResearchRequest{})
	require.NoError(t, err)
	require.True(t, completeResp.Applied)

	ctrl, dom := original.Snapshot()
	require.Equal(t, "FINAL_QC", ctrl.Phase)
	require.Zero(t, ctrl.FinalQCRounds)
	original.Close()

	domRaw, err := json.Marshal(dom)
	require.NoError(t, err)
	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(domRaw, &fields))
	var config map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(fields["Config"], &config))
	_, ok := config["MaxFinalQCRounds"]
	require.True(t, ok)
	delete(config, "MaxFinalQCRounds")
	fields["Config"], err = json.Marshal(config)
	require.NoError(t, err)
	domRaw, err = json.Marshal(fields)
	require.NoError(t, err)
	var partialDom ResearchPhaseGateDomain
	require.NoError(t, json.Unmarshal(domRaw, &partialDom))
	require.Zero(t, partialDom.Config.MaxFinalQCRounds)

	missing, err := RestoreResearchPhaseGateActor(cfg, logic, ctrl, partialDom)
	require.Error(t, err)
	assert.Nil(t, missing)

	intact, err := RestoreResearchPhaseGateActor(cfg, logic, ctrl, dom)
	require.NoError(t, err)
	t.Cleanup(intact.Close)
	reviseResp, err := intact.SubmitFinalQC(t.Context(), FinalQCRequest{Verdict: "revise"})
	require.NoError(t, err)
	assert.True(t, reviseResp.Applied)
	assert.Equal(t, "RESEARCH", reviseResp.Phase)
	assert.Equal(t, 1, reviseResp.FinalQCRounds)

	idle, err := NewResearchPhaseGateActor(cfg, logic)
	require.NoError(t, err)
	idleCtrl, idleDom := idle.Snapshot()
	idle.Close()
	restoredIdle, err := RestoreResearchPhaseGateActor(cfg, logic, idleCtrl, idleDom)
	require.NoError(t, err)
	t.Cleanup(restoredIdle.Close)
	restoredIdleCtrl, _ := restoredIdle.Snapshot()
	assert.Equal(t, "IDLE", restoredIdleCtrl.Phase)

	cancelled, err := NewResearchPhaseGateActor(cfg, logic)
	require.NoError(t, err)
	cancelResp, err := cancelled.Cancel(t.Context(), CancelRequest{})
	require.NoError(t, err)
	require.True(t, cancelResp.Applied)
	cancelCtrl, cancelDom := cancelled.Snapshot()
	cancelled.Close()
	restoredCancelled, err := RestoreResearchPhaseGateActor(cfg, logic, cancelCtrl, cancelDom)
	require.NoError(t, err)
	t.Cleanup(restoredCancelled.Close)
	restoredCancelCtrl, restoredCancelDom := restoredCancelled.Snapshot()
	assert.Equal(t, "FAILED", restoredCancelCtrl.Phase)
	assert.Equal(t, "FAILED", restoredCancelCtrl.TerminalPhase)
	assert.Equal(t, "CANCELLED", restoredCancelCtrl.TerminalReason)
	assert.Equal(t, "CANCELLED", string(restoredCancelDom.TerminalReason))
}

func TestQC002_GeneratedActorHonorsConfiguredBudgetsWithInvariantHook(t *testing.T) {
	t.Parallel()

	t.Run("collection rounds three reach complete in collection only mode", func(t *testing.T) {
		t.Parallel()

		var hookCalls atomic.Int64
		actor := newQCConfiguredActor(t, func(ResearchPhaseGateCtrl, ResearchPhaseGateDomain) error {
			hookCalls.Add(1)
			return nil
		})
		startMachine(t, actor, StartRequest{
			MaxCollectionRounds: 3,
			MaxFinalQCRounds:    3,
			BatchSize:           2,
			PhaseMode:           "COLLECTION_ONLY",
			FinalQCEnabled:      false,
		})

		for round := 1; round <= 3; round++ {
			completeResp, err := actor.CompleteCollection(t.Context(), CompleteCollectionRequest{})
			require.NoError(t, err)
			require.True(t, completeResp.Applied)

			qcResp, err := actor.SubmitCollectionQC(t.Context(), CollectionQCRequest{Verdict: "needs_more"})
			require.NoError(t, err)
			require.True(t, qcResp.Applied)
			assert.Equal(t, round, qcResp.CollectionRounds)
			if round < 3 {
				assert.Equal(t, "COLLECTION", qcResp.Phase)
				assert.False(t, qcResp.UnresolvedCollectionGaps)
			} else {
				assert.Equal(t, "COMPLETE", qcResp.Phase)
				assert.True(t, qcResp.UnresolvedCollectionGaps)
			}
		}

		ctrl, dom := actor.Snapshot()
		assert.Equal(t, "COMPLETE", ctrl.Phase)
		assert.Equal(t, 3, ctrl.CollectionRounds)
		assert.Equal(t, 3, dom.CollectionRounds)
		assert.Positive(t, hookCalls.Load())
	})

	t.Run("final qc rounds three exhaust configured budget", func(t *testing.T) {
		t.Parallel()

		var hookCalls atomic.Int64
		actor := newQCConfiguredActor(t, func(ResearchPhaseGateCtrl, ResearchPhaseGateDomain) error {
			hookCalls.Add(1)
			return nil
		})
		startMachine(t, actor, StartRequest{
			MaxCollectionRounds: 3,
			MaxFinalQCRounds:    3,
			BatchSize:           2,
			PhaseMode:           "RESEARCH_ONLY",
			FinalQCEnabled:      true,
		})

		for round := 1; round <= 3; round++ {
			completeResp, err := actor.CompleteResearch(t.Context(), CompleteResearchRequest{})
			require.NoError(t, err)
			require.True(t, completeResp.Applied)
			requireMachinePhase(t, actor, "FINAL_QC")

			qcResp, err := actor.SubmitFinalQC(t.Context(), FinalQCRequest{Verdict: "revise"})
			require.NoError(t, err)
			require.True(t, qcResp.Applied)
			assert.Equal(t, round, qcResp.FinalQCRounds)
			if round < 3 {
				assert.Equal(t, "RESEARCH", qcResp.Phase)
				assert.Equal(t, "NONE", qcResp.TerminalReason)
			} else {
				assert.Equal(t, "FAILED", qcResp.Phase)
				assert.Equal(t, "FINAL_QC_BUDGET_EXHAUSTED", qcResp.TerminalReason)
			}
		}

		ctrl, dom := actor.Snapshot()
		assert.Equal(t, "FAILED", ctrl.Phase)
		assert.Equal(t, 3, ctrl.FinalQCRounds)
		assert.Equal(t, 3, dom.FinalQCRounds)
		assert.Positive(t, hookCalls.Load())
	})
}

func TestQC005_GeneratedActorDecisionEpochStaysMonotonicAgainstStaleReplay(t *testing.T) {
	t.Parallel()

	actor := newQCConfiguredActor(t, nil)
	startMachine(t, actor, StartRequest{
		MaxCollectionRounds: 2,
		MaxFinalQCRounds:    2,
		BatchSize:           2,
		PhaseMode:           "RESEARCH_ONLY",
		FinalQCEnabled:      false,
	})

	for decision := range 3 {
		requestResp, err := actor.RequestDecision(t.Context(), RequestDecisionRequest{DecisionID: "decision"})
		require.NoError(t, err)
		require.True(t, requestResp.Applied)

		resumeResp, err := actor.ResumeFromDecision(t.Context(), ResumeFromDecisionRequest{DecisionEpoch: decision})
		require.NoError(t, err)
		require.True(t, resumeResp.Applied)
		assert.Equal(t, decision+1, resumeResp.DecisionEpoch)

		ctrl, dom := actor.Snapshot()
		assert.Equal(t, decision+1, ctrl.DecisionEpoch)
		assert.Equal(t, decision+1, dom.DecisionEpoch)
	}

	requestResp, err := actor.RequestDecision(t.Context(), RequestDecisionRequest{DecisionID: "next"})
	require.NoError(t, err)
	require.True(t, requestResp.Applied)
	beforeCtrl, beforeDom := actor.Snapshot()

	staleResp, err := actor.ResumeFromDecision(t.Context(), ResumeFromDecisionRequest{DecisionEpoch: 2})
	require.NoError(t, err)
	assert.False(t, staleResp.Applied)
	afterCtrl, afterDom := actor.Snapshot()
	assert.Equal(t, beforeCtrl, afterCtrl)
	assert.Equal(t, beforeDom, afterDom)

	currentResp, err := actor.ResumeFromDecision(t.Context(), ResumeFromDecisionRequest{DecisionEpoch: 3})
	require.NoError(t, err)
	require.True(t, currentResp.Applied)
	assert.Equal(t, 4, currentResp.DecisionEpoch)
}

func TestQC013_GeneratedActorClearsAndRestoresCollectionTransientsAcrossDecision(t *testing.T) {
	t.Parallel()

	for _, count := range []int{1, 2} {
		t.Run(map[int]string{1: "one item", 2: "full batch"}[count], func(t *testing.T) {
			t.Parallel()

			actor := newQCConfiguredActor(t, nil)
			startMachine(t, actor, StartRequest{
				MaxCollectionRounds: 2,
				MaxFinalQCRounds:    2,
				BatchSize:           2,
				PhaseMode:           "FULL",
				FinalQCEnabled:      true,
			})
			for range count {
				resp, err := actor.RegisterEvidence(t.Context(), RegisterEvidenceRequest{EvidenceID: "e"})
				require.NoError(t, err)
				require.True(t, resp.Accepted)
			}
			pauseResp, err := actor.RequestPause(t.Context(), RequestPauseRequest{})
			require.NoError(t, err)
			require.True(t, pauseResp.Applied)

			decisionResp, err := actor.RequestDecision(t.Context(), RequestDecisionRequest{DecisionID: "d1"})
			require.NoError(t, err)
			require.True(t, decisionResp.Applied)

			waitingCtrl, waitingDom := actor.Snapshot()
			assert.Equal(t, "WAITING_DECISION", waitingCtrl.Phase)
			assert.Zero(t, waitingCtrl.UnreviewedCount)
			assert.False(t, waitingCtrl.CheckpointPending)
			assert.True(t, waitingCtrl.PausePending)
			assert.Equal(t, count, waitingDom.SuspendedUnreviewedCount)
			assert.Equal(t, count == 2, waitingDom.SuspendedCheckpointPending)

			staleResp, err := actor.ResumeFromDecision(t.Context(), ResumeFromDecisionRequest{DecisionEpoch: 99})
			require.NoError(t, err)
			assert.False(t, staleResp.Applied)
			afterStaleCtrl, afterStaleDom := actor.Snapshot()
			assert.Equal(t, waitingCtrl, afterStaleCtrl)
			assert.Equal(t, waitingDom, afterStaleDom)

			resumeResp, err := actor.ResumeFromDecision(t.Context(), ResumeFromDecisionRequest{DecisionEpoch: 0})
			require.NoError(t, err)
			require.True(t, resumeResp.Applied)
			resumedCtrl, resumedDom := actor.Snapshot()
			assert.Equal(t, "COLLECTION", resumedCtrl.Phase)
			assert.Equal(t, count, resumedCtrl.UnreviewedCount)
			assert.Equal(t, count == 2, resumedCtrl.CheckpointPending)
			assert.True(t, resumedCtrl.PausePending)
			assert.Equal(t, count, resumedDom.UnreviewedCount)
			assert.Equal(t, count == 2, resumedDom.CheckpointPending)

			if count == 2 {
				_, err = actor.RegisterEvidence(t.Context(), RegisterEvidenceRequest{EvidenceID: "overflow"})
				require.ErrorIs(t, err, actorrt.ErrGuardRejected)
			}
		})
	}
}

func TestQC003_GeneratedActorBudgetRoutingAtModelCap(t *testing.T) {
	t.Parallel()

	t.Run("collection first needs_more retries and second exhausts full to research", func(t *testing.T) {
		t.Parallel()
		actor := newQCConfiguredActor(t, nil)
		startMachine(t, actor, StartRequest{
			MaxCollectionRounds: 2,
			MaxFinalQCRounds:    2,
			BatchSize:           2,
			PhaseMode:           "FULL",
			FinalQCEnabled:      true,
		})
		for round := 1; round <= 2; round++ {
			completeResp, err := actor.CompleteCollection(t.Context(), CompleteCollectionRequest{})
			require.NoError(t, err)
			require.True(t, completeResp.Applied)
			qcResp, err := actor.SubmitCollectionQC(t.Context(), CollectionQCRequest{Verdict: "needs_more"})
			require.NoError(t, err)
			require.True(t, qcResp.Applied)
			assert.Equal(t, round, qcResp.CollectionRounds)
			if round == 1 {
				assert.Equal(t, "COLLECTION", qcResp.Phase)
				assert.False(t, qcResp.UnresolvedCollectionGaps)
			} else {
				assert.Equal(t, "RESEARCH", qcResp.Phase)
				assert.True(t, qcResp.UnresolvedCollectionGaps)
			}
		}
	})

	t.Run("collection first needs_more retries and second exhausts collection only to complete", func(t *testing.T) {
		t.Parallel()
		actor := newQCConfiguredActor(t, nil)
		startMachine(t, actor, StartRequest{
			MaxCollectionRounds: 2,
			MaxFinalQCRounds:    2,
			BatchSize:           2,
			PhaseMode:           "COLLECTION_ONLY",
			FinalQCEnabled:      false,
		})
		for round := 1; round <= 2; round++ {
			completeResp, err := actor.CompleteCollection(t.Context(), CompleteCollectionRequest{})
			require.NoError(t, err)
			require.True(t, completeResp.Applied)
			qcResp, err := actor.SubmitCollectionQC(t.Context(), CollectionQCRequest{Verdict: "needs_more"})
			require.NoError(t, err)
			require.True(t, qcResp.Applied)
			assert.Equal(t, round, qcResp.CollectionRounds)
			if round == 1 {
				assert.Equal(t, "COLLECTION", qcResp.Phase)
				assert.False(t, qcResp.UnresolvedCollectionGaps)
			} else {
				assert.Equal(t, "COMPLETE", qcResp.Phase)
				assert.True(t, qcResp.UnresolvedCollectionGaps)
			}
		}
	})

	t.Run("final qc direct revise first retries and second fails", func(t *testing.T) {
		t.Parallel()
		actor := newQCConfiguredActor(t, nil)
		startMachine(t, actor, StartRequest{
			MaxCollectionRounds: 2,
			MaxFinalQCRounds:    2,
			BatchSize:           2,
			PhaseMode:           "RESEARCH_ONLY",
			FinalQCEnabled:      true,
			ReviseTriageEnabled: false,
		})
		for round := 1; round <= 2; round++ {
			completeResp, err := actor.CompleteResearch(t.Context(), CompleteResearchRequest{})
			require.NoError(t, err)
			require.True(t, completeResp.Applied)
			qcResp, err := actor.SubmitFinalQC(t.Context(), FinalQCRequest{Verdict: "revise"})
			require.NoError(t, err)
			require.True(t, qcResp.Applied)
			assert.Equal(t, round, qcResp.FinalQCRounds)
			if round == 1 {
				assert.Equal(t, "RESEARCH", qcResp.Phase)
				assert.Equal(t, "NONE", qcResp.TerminalReason)
			} else {
				assert.Equal(t, "FAILED", qcResp.Phase)
				assert.Equal(t, "FINAL_QC_BUDGET_EXHAUSTED", qcResp.TerminalReason)
			}
		}
	})

	for _, verdict := range []string{"HAS_BLOCKER", "TRIAGE_FAIL_OPEN"} {
		t.Run("final qc triage "+verdict+" second consume fails", func(t *testing.T) {
			t.Parallel()
			actor := newQCConfiguredActor(t, nil)
			startMachine(t, actor, StartRequest{
				MaxCollectionRounds: 2,
				MaxFinalQCRounds:    2,
				BatchSize:           2,
				PhaseMode:           "RESEARCH_ONLY",
				FinalQCEnabled:      true,
				ReviseTriageEnabled: true,
			})
			for round := 1; round <= 2; round++ {
				completeResp, err := actor.CompleteResearch(t.Context(), CompleteResearchRequest{})
				require.NoError(t, err)
				require.True(t, completeResp.Applied)
				qcResp, err := actor.SubmitFinalQC(t.Context(), FinalQCRequest{Verdict: "revise"})
				require.NoError(t, err)
				require.True(t, qcResp.Applied)
				assert.Equal(t, "REVISE_TRIAGE", qcResp.Phase)
				assert.Equal(t, round, qcResp.FinalQCRounds)

				triageResp, err := actor.SubmitTriage(t.Context(), ReviseTriageRequest{Verdict: verdict})
				require.NoError(t, err)
				require.True(t, triageResp.Applied)
				if round == 1 {
					assert.Equal(t, "RESEARCH", triageResp.Phase)
					assert.Equal(t, "NONE", triageResp.TerminalReason)
				} else {
					assert.Equal(t, "FAILED", triageResp.Phase)
					assert.Equal(t, "FINAL_QC_BUDGET_EXHAUSTED", triageResp.TerminalReason)
				}
			}
		})
	}
}

func TestQC004_GeneratedActorBatchLockAtModelBoundary(t *testing.T) {
	t.Parallel()

	actor := newQCConfiguredActor(t, nil)
	startMachine(t, actor, StartRequest{
		MaxCollectionRounds: 2,
		MaxFinalQCRounds:    2,
		BatchSize:           2,
		PhaseMode:           "FULL",
		FinalQCEnabled:      true,
	})

	first, err := actor.RegisterEvidence(t.Context(), RegisterEvidenceRequest{EvidenceID: "e1"})
	require.NoError(t, err)
	assert.True(t, first.Accepted)
	assert.Equal(t, 1, first.UnreviewedCount)
	assert.False(t, first.CheckpointPending)

	second, err := actor.RegisterEvidence(t.Context(), RegisterEvidenceRequest{EvidenceID: "e2"})
	require.NoError(t, err)
	assert.True(t, second.Accepted)
	assert.Equal(t, 2, second.UnreviewedCount)
	assert.True(t, second.CheckpointPending)

	lockedCtrl, lockedDom := actor.Snapshot()
	_, err = actor.RegisterEvidence(t.Context(), RegisterEvidenceRequest{EvidenceID: "e3"})
	require.ErrorIs(t, err, actorrt.ErrGuardRejected)
	_, err = actor.CompleteCollection(t.Context(), CompleteCollectionRequest{})
	require.ErrorIs(t, err, actorrt.ErrGuardRejected)
	afterRejectCtrl, afterRejectDom := actor.Snapshot()
	assert.Equal(t, lockedCtrl, afterRejectCtrl)
	assert.Equal(t, lockedDom, afterRejectDom)

	acceptedCheckpoint, err := actor.AcceptCollectionCheckpoint(t.Context(), AcceptCollectionCheckpointRequest{})
	require.NoError(t, err)
	require.True(t, acceptedCheckpoint.Applied)
	unlockedCtrl, unlockedDom := requireMachinePhase(t, actor, "COLLECTION")
	assert.Zero(t, unlockedCtrl.UnreviewedCount)
	assert.False(t, unlockedCtrl.CheckpointPending)
	assert.Zero(t, unlockedDom.UnreviewedCount)
	assert.False(t, unlockedDom.CheckpointPending)

	resumed, err := actor.RegisterEvidence(t.Context(), RegisterEvidenceRequest{EvidenceID: "e4"})
	require.NoError(t, err)
	assert.True(t, resumed.Accepted)
	assert.Equal(t, 1, resumed.UnreviewedCount)
	assert.False(t, resumed.CheckpointPending)
}
