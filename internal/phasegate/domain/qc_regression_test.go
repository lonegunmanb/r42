package domain

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestQC001_CollectionQCExhaustionPreservesUnresolvedGaps(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		mode        PhaseMode
		verdict     CollectionQCVerdict
		wantOutcome CollectionQCOutcome
		wantPhase   Phase
		wantGaps    bool
	}{
		{
			name:        "full needs_more exhaustion hands unresolved gaps to research",
			mode:        PhaseModeFull,
			verdict:     CollectionQCVerdictNeedsMore,
			wantOutcome: CollectionQCExhaustedResearch,
			wantPhase:   PhaseResearch,
			wantGaps:    true,
		},
		{
			name:        "collection only needs_more exhaustion completes with unresolved gaps",
			mode:        PhaseModeCollectionOnly,
			verdict:     CollectionQCVerdictNeedsMore,
			wantOutcome: CollectionQCExhaustedComplete,
			wantPhase:   PhaseComplete,
			wantGaps:    true,
		},
		{
			name:        "sufficient clears unresolved gaps in full mode",
			mode:        PhaseModeFull,
			verdict:     CollectionQCVerdictSufficient,
			wantOutcome: CollectionQCSufficientResearch,
			wantPhase:   PhaseResearch,
			wantGaps:    false,
		},
		{
			name:        "sufficient clears unresolved gaps in collection only mode",
			mode:        PhaseModeCollectionOnly,
			verdict:     CollectionQCVerdictSufficient,
			wantOutcome: CollectionQCSufficientComplete,
			wantPhase:   PhaseComplete,
			wantGaps:    false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var state State
			_, startResp := ApplyStart(&state, StartRequest{
				MaxCollectionRounds: 1,
				MaxFinalQCRounds:    2,
				BatchSize:           2,
				PhaseMode:           tt.mode,
				FinalQCEnabled:      true,
			})
			require.True(t, startResp.Applied)
			_, registerResp := ApplyRegisterEvidence(&state, RegisterEvidenceRequest{EvidenceID: "e1"})
			require.True(t, registerResp.Accepted)
			_, completeResp := ApplyCompleteCollection(&state, CompleteCollectionRequest{})
			require.True(t, completeResp.Applied)

			outcome, resp := ApplyCollectionQC(&state, CollectionQCRequest{Verdict: tt.verdict})
			assert.Equal(t, tt.wantOutcome, outcome)
			assert.True(t, resp.Applied)
			assert.Equal(t, tt.wantPhase, resp.Phase)
			assert.Equal(t, tt.wantGaps, resp.UnresolvedCollectionGaps)
			assert.Equal(t, tt.wantPhase, state.Phase)
			assert.Equal(t, tt.wantGaps, state.UnresolvedCollectionGaps)
		})
	}
}

func TestQC013_DecisionSuspensionClearsAndRestoresCollectionTransients(t *testing.T) {
	t.Parallel()

	for _, count := range []int{1, 2} {
		var state State
		_, startResp := ApplyStart(&state, StartRequest{
			MaxCollectionRounds: 2,
			MaxFinalQCRounds:    2,
			BatchSize:           2,
			PhaseMode:           PhaseModeFull,
			FinalQCEnabled:      true,
		})
		require.True(t, startResp.Applied)
		for range count {
			_, resp := ApplyRegisterEvidence(&state, RegisterEvidenceRequest{EvidenceID: "e"})
			require.True(t, resp.Accepted)
		}

		_, decisionResp := ApplyRequestDecision(&state, RequestDecisionRequest{DecisionID: "d1"})
		require.True(t, decisionResp.Applied)
		assert.Equal(t, PhaseWaitingDecision, state.Phase)
		assert.Zero(t, state.UnreviewedCount)
		assert.False(t, state.CheckpointPending)
		assert.Equal(t, count, state.SuspendedUnreviewedCount)
		assert.Equal(t, count == 2, state.SuspendedCheckpointPending)
		assert.False(t, state.PausePending)

		before := state
		_, staleResp := ApplyResumeDecision(&state, ResumeFromDecisionRequest{DecisionEpoch: 99})
		assert.False(t, staleResp.Applied)
		assert.Equal(t, before, state)

		_, resumeResp := ApplyResumeDecision(&state, ResumeFromDecisionRequest{DecisionEpoch: 0})
		require.True(t, resumeResp.Applied)
		assert.Equal(t, PhaseCollection, state.Phase)
		assert.Equal(t, count, state.UnreviewedCount)
		assert.Equal(t, count == 2, state.CheckpointPending)
		assert.Zero(t, state.SuspendedUnreviewedCount)
		assert.False(t, state.SuspendedCheckpointPending)

		if count == 2 {
			_, registerResp := ApplyRegisterEvidence(&state, RegisterEvidenceRequest{EvidenceID: "e3"})
			assert.False(t, registerResp.Accepted)
		}
	}
}

func TestQC010_ReachableBudgetBoundariesAndSnapshotHygiene(t *testing.T) {
	t.Parallel()

	t.Run("collection exhaustion boundary and cancel hygiene", func(t *testing.T) {
		t.Parallel()

		var state State
		_, startResp := ApplyStart(&state, StartRequest{
			MaxCollectionRounds: 2,
			MaxFinalQCRounds:    2,
			BatchSize:           2,
			PhaseMode:           PhaseModeFull,
			FinalQCEnabled:      true,
		})
		require.True(t, startResp.Applied)
		_, completeResp := ApplyCompleteCollection(&state, CompleteCollectionRequest{})
		require.True(t, completeResp.Applied)

		_, first := ApplyCollectionQC(&state, CollectionQCRequest{Verdict: CollectionQCVerdictNeedsMore})
		require.True(t, first.Applied)
		require.Equal(t, PhaseCollection, state.Phase)
		require.Equal(t, 1, state.CollectionRounds)
		_, completeResp = ApplyCompleteCollection(&state, CompleteCollectionRequest{})
		require.True(t, completeResp.Applied)
		_, pauseResp := ApplyRequestPause(&state, RequestPauseRequest{})
		require.True(t, pauseResp.Applied)
		require.True(t, state.PausePending)

		secondOutcome, second := ApplyCollectionQC(&state, CollectionQCRequest{Verdict: CollectionQCVerdictNeedsMore})
		require.Equal(t, CollectionQCExhaustedResearch, secondOutcome)
		assert.True(t, second.Applied)
		assert.Equal(t, PhasePaused, state.Phase)
		assert.Equal(t, PhaseResearch, state.PausedNextPhase)
		assert.Equal(t, 2, state.CollectionRounds)
		assert.True(t, state.UnresolvedCollectionGaps)

		_, cancelResp := ApplyCancel(&state, CancelRequest{})
		require.True(t, cancelResp.Applied)
		assert.Equal(t, PhaseFailed, state.Phase)
		assert.Equal(t, TerminalReasonCancelled, state.TerminalReason)
		assert.False(t, state.PausePending)
		assert.Equal(t, PhaseNone, state.SuspendedFromPhase)
		assert.Equal(t, PhaseNone, state.PausedNextPhase)
		assert.Zero(t, state.UnreviewedCount)
		assert.False(t, state.CheckpointPending)
	})

	t.Run("final qc triage boundary and cancel hygiene", func(t *testing.T) {
		t.Parallel()

		var state State
		_, startResp := ApplyStart(&state, StartRequest{
			MaxCollectionRounds: 2,
			MaxFinalQCRounds:    2,
			BatchSize:           2,
			PhaseMode:           PhaseModeResearchOnly,
			FinalQCEnabled:      true,
			ReviseTriageEnabled: true,
		})
		require.True(t, startResp.Applied)
		_, completeResp := ApplyCompleteResearch(&state, CompleteResearchRequest{})
		require.True(t, completeResp.Applied)
		_, first := ApplyFinalQC(&state, FinalQCRequest{Verdict: FinalQCVerdictRevise})
		require.True(t, first.Applied)
		require.Equal(t, PhaseReviseTriage, state.Phase)
		_, repair := ApplyTriage(&state, ReviseTriageRequest{Verdict: TriageVerdictHasBlocker})
		require.True(t, repair.Applied)
		require.Equal(t, PhaseResearch, state.Phase)
		_, completeResp = ApplyCompleteResearch(&state, CompleteResearchRequest{})
		require.True(t, completeResp.Applied)
		_, second := ApplyFinalQC(&state, FinalQCRequest{Verdict: FinalQCVerdictRevise})
		require.True(t, second.Applied)
		require.Equal(t, PhaseReviseTriage, state.Phase)
		require.Equal(t, 2, state.FinalQCRounds)

		_, pauseResp := ApplyRequestPause(&state, RequestPauseRequest{})
		require.True(t, pauseResp.Applied)
		assert.True(t, state.PausePending)

		exhaustedOutcome, exhausted := ApplyTriage(&state, ReviseTriageRequest{Verdict: TriageVerdictHasBlocker})
		require.Equal(t, TriageBudgetExhausted, exhaustedOutcome)
		assert.True(t, exhausted.Applied)
		assert.Equal(t, PhaseFailed, state.Phase)
		assert.Equal(t, TerminalReasonFinalQCBudgetExhausted, state.TerminalReason)
		assert.False(t, state.PausePending)
		assert.Zero(t, state.UnreviewedCount)
		assert.False(t, state.CheckpointPending)
	})

	t.Run("invalid verdict at legal collection qc leaves snapshot unchanged", func(t *testing.T) {
		t.Parallel()

		var state State
		_, startResp := ApplyStart(&state, StartRequest{
			MaxCollectionRounds: 2,
			MaxFinalQCRounds:    2,
			BatchSize:           2,
			PhaseMode:           PhaseModeFull,
			FinalQCEnabled:      true,
		})
		require.True(t, startResp.Applied)
		_, completeResp := ApplyCompleteCollection(&state, CompleteCollectionRequest{})
		require.True(t, completeResp.Applied)
		require.Equal(t, PhaseCollectionQC, state.Phase)

		before := state
		outcome, resp := ApplyCollectionQC(&state, CollectionQCRequest{Verdict: CollectionQCVerdict("invalid")})
		assert.Equal(t, CollectionQCRejected, outcome)
		assert.False(t, resp.Applied)
		assert.Equal(t, before.Phase, resp.Phase)
		assert.Equal(t, before, state)
		assert.Equal(t, PhaseCollectionQC, state.Phase)
		assert.Zero(t, state.CollectionRounds)
	})
}
