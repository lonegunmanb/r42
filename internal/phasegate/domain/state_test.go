package domain_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lonegunmanb/r42/internal/phasegate/domain"
	phasegate "github.com/lonegunmanb/r42/internal/phasegate/gen"
	"github.com/lonegunmanb/sofa/nib/turnrt"
)

const (
	testMaxCollectionRounds = 2
	testMaxFinalQCRounds    = 2
	testBatchSize           = 3
)

func baseStartRequest(mode domain.PhaseMode) domain.StartRequest {
	return domain.StartRequest{
		MaxCollectionRounds: testMaxCollectionRounds,
		MaxFinalQCRounds:    testMaxFinalQCRounds,
		BatchSize:           testBatchSize,
		PhaseMode:           mode,
		FinalQCEnabled:      true,
		ReviseTriageEnabled: true,
	}
}

func requireStart(t *testing.T, req domain.StartRequest) domain.State {
	t.Helper()
	var state domain.State
	outcome, resp := domain.ApplyStart(&state, req)
	require.NotEqual(t, domain.StartRejected, outcome)
	require.True(t, resp.Applied)
	requireInvariants(t, state)
	return state
}

func requireInvariants(t *testing.T, state domain.State) {
	t.Helper()
	if state.CheckpointPending {
		assert.True(t, state.Phase == domain.PhaseCollection || state.Phase == domain.PhaseWaitingDecision || state.Phase == domain.PhasePaused)
	}
	assert.LessOrEqual(t, state.CollectionRounds, testMaxCollectionRounds)
	if state.PhaseMode == domain.PhaseModeResearchOnly {
		assert.Zero(t, state.CollectionRounds)
	}
	assert.LessOrEqual(t, state.FinalQCRounds, testMaxFinalQCRounds)
	if !state.FinalQCEnabled {
		assert.Zero(t, state.FinalQCRounds)
	}
	if state.TerminalPhase != domain.TerminalPhaseNone {
		assert.Equal(t, domain.Phase(state.TerminalPhase), state.Phase)
		assert.False(t, state.PausePending)
		assert.Equal(t, domain.PhaseNone, state.SuspendedFromPhase)
		assert.Equal(t, domain.PhaseNone, state.PausedNextPhase)
	}
	if state.TerminalPhase == domain.TerminalPhaseComplete {
		assert.Equal(t, domain.TerminalReasonNone, state.TerminalReason)
	}
	if state.TerminalPhase == domain.TerminalPhaseFailed {
		assert.NotEqual(t, domain.TerminalReasonNone, state.TerminalReason)
	}
	if state.Phase != domain.PhaseCollection && state.Phase != "" {
		assert.Zero(t, state.UnreviewedCount)
		assert.False(t, state.CheckpointPending)
	}
	if state.Config.BatchSize > 0 && state.SuspendedCheckpointPending {
		assert.Equal(t, state.Config.BatchSize, state.SuspendedUnreviewedCount)
	}
	if state.UnresolvedCollectionGaps {
		assert.Equal(t, state.Config.MaxCollectionRounds, state.CollectionRounds)
	}
	if state.Phase == domain.PhaseReviseTriage {
		assert.True(t, state.ReviseTriageEnabled)
		assert.True(t, state.FinalQCEnabled)
		assert.GreaterOrEqual(t, state.FinalQCRounds, 1)
	}
	assert.Equal(t, state.Phase == domain.PhaseWaitingDecision, state.SuspendedFromPhase != domain.PhaseNone)
	assert.Equal(t, state.Phase == domain.PhasePaused, state.PausedNextPhase != domain.PhaseNone)
}

func applyCollectionQC(t *testing.T, state *domain.State, verdict domain.CollectionQCVerdict) domain.CollectionQCOutcome {
	t.Helper()
	outcome, _ := domain.ApplyCollectionQC(state, domain.CollectionQCRequest{Verdict: verdict})
	requireInvariants(t, *state)
	return outcome
}

func applyFinalQC(t *testing.T, state *domain.State, verdict domain.FinalQCVerdict) domain.FinalQCOutcome {
	t.Helper()
	outcome, _ := domain.ApplyFinalQC(state, domain.FinalQCRequest{Verdict: verdict})
	requireInvariants(t, *state)
	return outcome
}

func applyTriage(t *testing.T, state *domain.State, verdict domain.TriageVerdict) domain.TriageOutcome {
	t.Helper()
	outcome, _ := domain.ApplyTriage(state, domain.ReviseTriageRequest{Verdict: verdict})
	requireInvariants(t, *state)
	return outcome
}

func TestPhaseGateDomain_StartModesAndValidation(t *testing.T) {
	t.Parallel()

	t.Run("FULL enters collection", func(t *testing.T) {
		t.Parallel()
		state := requireStart(t, baseStartRequest(domain.PhaseModeFull))
		assert.Equal(t, domain.PhaseCollection, state.Phase)
		assert.Equal(t, domain.PhaseModeFull, state.PhaseMode)
		assert.True(t, state.FinalQCEnabled)
		assert.True(t, state.ReviseTriageEnabled)
	})

	t.Run("COLLECTION_ONLY enters collection", func(t *testing.T) {
		t.Parallel()
		state := requireStart(t, baseStartRequest(domain.PhaseModeCollectionOnly))
		assert.Equal(t, domain.PhaseCollection, state.Phase)
		assert.Equal(t, domain.PhaseModeCollectionOnly, state.PhaseMode)
	})

	t.Run("RESEARCH_ONLY skips collection", func(t *testing.T) {
		t.Parallel()
		state := requireStart(t, baseStartRequest(domain.PhaseModeResearchOnly))
		assert.Equal(t, domain.PhaseResearch, state.Phase)
		assert.Equal(t, domain.PhaseModeResearchOnly, state.PhaseMode)
		assert.Zero(t, state.CollectionRounds)
	})

	t.Run("default config uses batch size ten", func(t *testing.T) {
		t.Parallel()
		cfg := domain.DefaultConfig()
		assert.Equal(t, 10, cfg.BatchSize)
		assert.GreaterOrEqual(t, cfg.MaxCollectionRounds, 1)
		assert.GreaterOrEqual(t, cfg.MaxFinalQCRounds, 1)
	})

	t.Run("invalid config is rejected without mutation", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name   string
			mutate func(*domain.StartRequest)
		}{
			{name: "zero max collection rounds", mutate: func(req *domain.StartRequest) { req.MaxCollectionRounds = 0 }},
			{name: "negative max collection rounds", mutate: func(req *domain.StartRequest) { req.MaxCollectionRounds = -1 }},
			{name: "zero max final qc rounds", mutate: func(req *domain.StartRequest) { req.MaxFinalQCRounds = 0 }},
			{name: "negative max final qc rounds", mutate: func(req *domain.StartRequest) { req.MaxFinalQCRounds = -2 }},
			{name: "zero batch size", mutate: func(req *domain.StartRequest) { req.BatchSize = 0 }},
			{name: "negative batch size", mutate: func(req *domain.StartRequest) { req.BatchSize = -1 }},
			{name: "unknown phase mode", mutate: func(req *domain.StartRequest) { req.PhaseMode = domain.PhaseMode("BOGUS") }},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				req := baseStartRequest(domain.PhaseModeFull)
				tc.mutate(&req)
				var before domain.State
				after := before
				outcome, resp := domain.ApplyStart(&after, req)
				assert.Equal(t, domain.StartRejected, outcome)
				assert.False(t, resp.Applied)
				assert.Equal(t, before, after)
			})
		}
	})

	t.Run("second start is rejected", func(t *testing.T) {
		t.Parallel()
		state := requireStart(t, baseStartRequest(domain.PhaseModeFull))
		before := state
		outcome, resp := domain.ApplyStart(&state, baseStartRequest(domain.PhaseModeResearchOnly))
		assert.Equal(t, domain.StartRejected, outcome)
		assert.False(t, resp.Applied)
		assert.Equal(t, before, state)
	})
}

func TestPhaseGateDomain_CollectionBatchGate(t *testing.T) {
	t.Parallel()

	state := requireStart(t, baseStartRequest(domain.PhaseModeFull))
	for i := 1; i <= testBatchSize; i++ {
		outcome, resp := domain.ApplyRegisterEvidence(&state, domain.RegisterEvidenceRequest{EvidenceID: "e"})
		require.True(t, resp.Accepted)
		require.Equal(t, i, state.UnreviewedCount)
		if i < testBatchSize {
			assert.Equal(t, domain.EvidenceAccepted, outcome)
			assert.False(t, state.CheckpointPending)
		} else {
			assert.Equal(t, domain.EvidenceCheckpointPending, outcome)
			assert.True(t, state.CheckpointPending)
		}
		requireInvariants(t, state)
	}

	before := state
	outcome, registerResp := domain.ApplyRegisterEvidence(&state, domain.RegisterEvidenceRequest{EvidenceID: "overflow"})
	assert.Equal(t, domain.EvidenceRejected, outcome)
	assert.False(t, registerResp.Accepted)
	assert.Equal(t, before, state)

	before = state
	completeOutcome, completeResp := domain.ApplyCompleteCollection(&state, domain.CompleteCollectionRequest{})
	assert.Equal(t, domain.CollectionCompleteRejected, completeOutcome)
	assert.False(t, completeResp.Applied)
	assert.Equal(t, before, state)

	checkpointOutcome, acceptResp := domain.ApplyAcceptCheckpoint(&state, domain.AcceptCollectionCheckpointRequest{})
	assert.Equal(t, domain.CheckpointAccepted, checkpointOutcome)
	assert.True(t, acceptResp.Applied)
	assert.Zero(t, state.UnreviewedCount)
	assert.False(t, state.CheckpointPending)
	assert.Equal(t, domain.PhaseCollection, state.Phase)
	requireInvariants(t, state)

	afterOutcome, afterResp := domain.ApplyRegisterEvidence(&state, domain.RegisterEvidenceRequest{EvidenceID: "after-checkpoint"})
	assert.Equal(t, domain.EvidenceAccepted, afterOutcome)
	assert.True(t, afterResp.Accepted)
	assert.Equal(t, 1, state.UnreviewedCount)
}

func TestPhaseGateDomain_FullTransitions(t *testing.T) {
	t.Parallel()

	t.Run("sufficient advances all phases", func(t *testing.T) {
		t.Parallel()
		state := requireStart(t, baseStartRequest(domain.PhaseModeFull))
		_, resp := domain.ApplyCompleteCollection(&state, domain.CompleteCollectionRequest{})
		require.True(t, resp.Applied)
		require.Equal(t, domain.PhaseCollectionQC, state.Phase)

		assert.Equal(t, domain.CollectionQCSufficientResearch, applyCollectionQC(t, &state, domain.CollectionQCVerdictSufficient))
		assert.Equal(t, 1, state.CollectionRounds)
		require.Equal(t, domain.PhaseResearch, state.Phase)

		_, researchResp := domain.ApplyCompleteResearch(&state, domain.CompleteResearchRequest{})
		require.True(t, researchResp.Applied)
		require.Equal(t, domain.PhaseFinalQC, state.Phase)

		assert.Equal(t, domain.FinalQCPass, applyFinalQC(t, &state, domain.FinalQCVerdictPass))
		assert.Equal(t, 1, state.FinalQCRounds)
		assert.Equal(t, domain.PhaseComplete, state.Phase)
		assert.Equal(t, domain.TerminalPhaseComplete, state.TerminalPhase)
	})

	t.Run("needs_more retries then exhausts into research", func(t *testing.T) {
		t.Parallel()
		state := requireStart(t, baseStartRequest(domain.PhaseModeFull))
		_, _ = domain.ApplyCompleteCollection(&state, domain.CompleteCollectionRequest{})
		assert.Equal(t, domain.CollectionQCRetry, applyCollectionQC(t, &state, domain.CollectionQCVerdictNeedsMore))
		assert.Equal(t, domain.PhaseCollection, state.Phase)
		assert.Equal(t, 1, state.CollectionRounds)

		_, _ = domain.ApplyCompleteCollection(&state, domain.CompleteCollectionRequest{})
		assert.Equal(t, domain.CollectionQCExhaustedResearch, applyCollectionQC(t, &state, domain.CollectionQCVerdictNeedsMore))
		assert.Equal(t, domain.PhaseResearch, state.Phase)
		assert.Equal(t, testMaxCollectionRounds, state.CollectionRounds)
		assert.True(t, state.UnresolvedCollectionGaps)
	})
}

func TestPhaseGateDomain_CollectionOnlyExhaustion(t *testing.T) {
	t.Parallel()

	state := requireStart(t, baseStartRequest(domain.PhaseModeCollectionOnly))
	_, _ = domain.ApplyCompleteCollection(&state, domain.CompleteCollectionRequest{})
	require.Equal(t, domain.CollectionQCRetry, applyCollectionQC(t, &state, domain.CollectionQCVerdictNeedsMore))
	_, _ = domain.ApplyCompleteCollection(&state, domain.CompleteCollectionRequest{})
	require.Equal(t, domain.CollectionQCExhaustedComplete, applyCollectionQC(t, &state, domain.CollectionQCVerdictNeedsMore))
	assert.Equal(t, domain.PhaseComplete, state.Phase)
	assert.Equal(t, domain.TerminalPhaseComplete, state.TerminalPhase)
	assert.True(t, state.UnresolvedCollectionGaps)
	assert.Equal(t, testMaxCollectionRounds, state.CollectionRounds)
	requireInvariants(t, state)

	state = requireStart(t, baseStartRequest(domain.PhaseModeCollectionOnly))
	_, _ = domain.ApplyCompleteCollection(&state, domain.CompleteCollectionRequest{})
	require.Equal(t, domain.CollectionQCSufficientComplete, applyCollectionQC(t, &state, domain.CollectionQCVerdictSufficient))
	assert.Equal(t, domain.PhaseComplete, state.Phase)
	assert.False(t, state.UnresolvedCollectionGaps)
}

func TestPhaseGateDomain_ResearchOnly(t *testing.T) {
	t.Parallel()

	state := requireStart(t, baseStartRequest(domain.PhaseModeResearchOnly))
	for name, invoke := range map[string]func(*domain.State) bool{
		"register": func(s *domain.State) bool {
			_, resp := domain.ApplyRegisterEvidence(s, domain.RegisterEvidenceRequest{})
			return resp.Accepted
		},
		"accept checkpoint": func(s *domain.State) bool {
			_, resp := domain.ApplyAcceptCheckpoint(s, domain.AcceptCollectionCheckpointRequest{})
			return resp.Applied
		},
		"complete collection": func(s *domain.State) bool {
			_, resp := domain.ApplyCompleteCollection(s, domain.CompleteCollectionRequest{})
			return resp.Applied
		},
		"collection qc": func(s *domain.State) bool {
			_, resp := domain.ApplyCollectionQC(s, domain.CollectionQCRequest{Verdict: domain.CollectionQCVerdictSufficient})
			return resp.Applied
		},
	} {
		expected := state
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			candidate := expected
			assert.False(t, invoke(&candidate))
			assert.Equal(t, expected, candidate)
		})
	}

	state.FinalQCEnabled = false
	outcome, resp := domain.ApplyCompleteResearch(&state, domain.CompleteResearchRequest{})
	assert.Equal(t, domain.ResearchComplete, outcome)
	assert.True(t, resp.Applied)
	assert.Equal(t, domain.PhaseComplete, state.Phase)
	assert.Equal(t, domain.TerminalPhaseComplete, state.TerminalPhase)
}

func TestPhaseGateDomain_FinalQCPaths(t *testing.T) {
	t.Parallel()

	startInFinalQC := func(t *testing.T, finalQCEnabled, triageEnabled bool) domain.State {
		t.Helper()
		req := baseStartRequest(domain.PhaseModeResearchOnly)
		req.FinalQCEnabled = finalQCEnabled
		req.ReviseTriageEnabled = triageEnabled
		state := requireStart(t, req)
		if finalQCEnabled {
			_, resp := domain.ApplyCompleteResearch(&state, domain.CompleteResearchRequest{})
			require.True(t, resp.Applied)
			require.Equal(t, domain.PhaseFinalQC, state.Phase)
		}
		return state
	}

	t.Run("revise triage all downgraded completes", func(t *testing.T) {
		t.Parallel()
		state := startInFinalQC(t, true, true)
		assert.Equal(t, domain.FinalQCTriage, applyFinalQC(t, &state, domain.FinalQCVerdictRevise))
		require.Equal(t, domain.PhaseReviseTriage, state.Phase)
		assert.Equal(t, 1, state.FinalQCRounds)
		assert.Equal(t, domain.TriageAllDowngraded, applyTriage(t, &state, domain.TriageVerdictAllDowngraded))
		assert.Equal(t, domain.PhaseComplete, state.Phase)
	})

	t.Run("revise triage blocker repairs then exhausts budget", func(t *testing.T) {
		t.Parallel()
		state := startInFinalQC(t, true, true)
		assert.Equal(t, domain.FinalQCTriage, applyFinalQC(t, &state, domain.FinalQCVerdictRevise))
		assert.Equal(t, domain.TriageNeedsRepair, applyTriage(t, &state, domain.TriageVerdictHasBlocker))
		require.Equal(t, domain.PhaseResearch, state.Phase)

		_, resp := domain.ApplyCompleteResearch(&state, domain.CompleteResearchRequest{})
		require.True(t, resp.Applied)
		require.Equal(t, domain.PhaseFinalQC, state.Phase)
		assert.Equal(t, domain.FinalQCTriage, applyFinalQC(t, &state, domain.FinalQCVerdictRevise))
		require.Equal(t, domain.PhaseReviseTriage, state.Phase)
		assert.Equal(t, domain.TriageBudgetExhausted, applyTriage(t, &state, domain.TriageVerdictFailOpen))
		assert.Equal(t, domain.PhaseFailed, state.Phase)
		assert.Equal(t, domain.TerminalPhaseFailed, state.TerminalPhase)
		assert.Equal(t, domain.TerminalReasonFinalQCBudgetExhausted, state.TerminalReason)
	})

	t.Run("revise with triage disabled retries then fails", func(t *testing.T) {
		t.Parallel()
		state := startInFinalQC(t, true, false)
		assert.Equal(t, domain.FinalQCRetryResearch, applyFinalQC(t, &state, domain.FinalQCVerdictRevise))
		assert.Equal(t, domain.PhaseResearch, state.Phase)
		assert.Equal(t, 1, state.FinalQCRounds)

		_, resp := domain.ApplyCompleteResearch(&state, domain.CompleteResearchRequest{})
		require.True(t, resp.Applied)
		assert.Equal(t, domain.FinalQCBudgetExhausted, applyFinalQC(t, &state, domain.FinalQCVerdictRevise))
		assert.Equal(t, domain.PhaseFailed, state.Phase)
		assert.Equal(t, domain.TerminalReasonFinalQCBudgetExhausted, state.TerminalReason)
	})
}

func TestPhaseGateDomain_DecisionSuspension(t *testing.T) {
	t.Parallel()

	state := requireStart(t, baseStartRequest(domain.PhaseModeFull))
	_, _ = domain.ApplyRegisterEvidence(&state, domain.RegisterEvidenceRequest{EvidenceID: "e1"})
	_, pauseResp := domain.ApplyRequestPause(&state, domain.RequestPauseRequest{})
	require.True(t, pauseResp.Applied)
	require.True(t, state.PausePending)
	before := state

	outcome, resp := domain.ApplyRequestDecision(&state, domain.RequestDecisionRequest{DecisionID: "d1"})
	require.Equal(t, domain.DecisionRequested, outcome)
	require.True(t, resp.Applied)
	assert.Equal(t, domain.PhaseWaitingDecision, state.Phase)
	assert.Equal(t, domain.PhaseCollection, state.SuspendedFromPhase)
	assert.True(t, state.PausePending)
	assert.Zero(t, state.UnreviewedCount)
	assert.False(t, state.CheckpointPending)
	assert.Equal(t, 1, state.SuspendedUnreviewedCount)
	requireInvariants(t, state)

	waiting := state
	staleOutcome, staleResp := domain.ApplyResumeDecision(&state, domain.ResumeFromDecisionRequest{DecisionEpoch: 1})
	assert.Equal(t, domain.DecisionResumeRejected, staleOutcome)
	assert.False(t, staleResp.Applied)
	assert.Equal(t, waiting, state)

	resumeOutcome, resumeResp := domain.ApplyResumeDecision(&state, domain.ResumeFromDecisionRequest{DecisionEpoch: 0})
	assert.Equal(t, domain.DecisionResumed, resumeOutcome)
	assert.True(t, resumeResp.Applied)
	assert.Equal(t, domain.PhaseCollection, state.Phase)
	assert.Equal(t, domain.PhaseNone, state.SuspendedFromPhase)
	assert.Equal(t, 1, state.DecisionEpoch)
	assert.True(t, state.PausePending)
	assert.Equal(t, before.UnreviewedCount, state.UnreviewedCount)
	assert.Zero(t, state.SuspendedUnreviewedCount)

	t.Run("request decision only from collection or research", func(t *testing.T) {
		t.Parallel()
		invalid := requireStart(t, baseStartRequest(domain.PhaseModeResearchOnly))
		invalid.FinalQCEnabled = true
		_, _ = domain.ApplyCompleteResearch(&invalid, domain.CompleteResearchRequest{})
		before := invalid
		got, _ := domain.ApplyRequestDecision(&invalid, domain.RequestDecisionRequest{})
		assert.Equal(t, domain.DecisionRequestRejected, got)
		assert.Equal(t, before, invalid)
	})
}

func TestPhaseGateDomain_PauseResumeAndTerminalPriority(t *testing.T) {
	t.Parallel()

	t.Run("pause at handoff and resume to exact target", func(t *testing.T) {
		t.Parallel()
		state := requireStart(t, baseStartRequest(domain.PhaseModeFull))
		_, _ = domain.ApplyCompleteCollection(&state, domain.CompleteCollectionRequest{})
		require.Equal(t, domain.PhaseCollectionQC, state.Phase)

		_, resp := domain.ApplyRequestPause(&state, domain.RequestPauseRequest{})
		require.True(t, resp.Applied)
		require.True(t, state.PausePending)
		require.Equal(t, domain.PhaseCollectionQC, state.Phase)

		assert.Equal(t, domain.CollectionQCSufficientResearch, applyCollectionQC(t, &state, domain.CollectionQCVerdictSufficient))
		assert.Equal(t, domain.PhasePaused, state.Phase)
		assert.Equal(t, domain.PhaseResearch, state.PausedNextPhase)
		assert.False(t, state.PausePending)
		requireInvariants(t, state)

		before := state
		outcome, resp := domain.ApplyRequestPause(&state, domain.RequestPauseRequest{})
		assert.Equal(t, domain.PauseRequested, outcome)
		assert.True(t, resp.Applied)
		assert.Equal(t, before, state)

		resumeOutcome, resumeResp := domain.ApplyResumePause(&state, domain.ResumeFromPauseRequest{})
		assert.Equal(t, domain.PauseResumed, resumeOutcome)
		assert.True(t, resumeResp.Applied)
		assert.Equal(t, domain.PhaseResearch, state.Phase)
		assert.Equal(t, domain.PhaseNone, state.PausedNextPhase)
		assert.False(t, state.PausePending)
	})

	t.Run("terminal completion beats pause pending", func(t *testing.T) {
		t.Parallel()
		state := requireStart(t, baseStartRequest(domain.PhaseModeResearchOnly))
		_, _ = domain.ApplyCompleteResearch(&state, domain.CompleteResearchRequest{})
		require.Equal(t, domain.PhaseFinalQC, state.Phase)
		_, _ = domain.ApplyRequestPause(&state, domain.RequestPauseRequest{})

		assert.Equal(t, domain.FinalQCPass, applyFinalQC(t, &state, domain.FinalQCVerdictPass))
		assert.Equal(t, domain.PhaseComplete, state.Phase)
		assert.False(t, state.PausePending)
		assert.Equal(t, domain.PhaseNone, state.PausedNextPhase)
		requireInvariants(t, state)
	})

	t.Run("terminal failure beats pause pending", func(t *testing.T) {
		t.Parallel()
		req := baseStartRequest(domain.PhaseModeResearchOnly)
		req.ReviseTriageEnabled = false
		state := requireStart(t, req)
		state.FinalQCRounds = testMaxFinalQCRounds - 1
		_, _ = domain.ApplyCompleteResearch(&state, domain.CompleteResearchRequest{})
		require.Equal(t, domain.PhaseFinalQC, state.Phase)
		_, _ = domain.ApplyRequestPause(&state, domain.RequestPauseRequest{})

		assert.Equal(t, domain.FinalQCBudgetExhausted, applyFinalQC(t, &state, domain.FinalQCVerdictRevise))
		assert.Equal(t, domain.PhaseFailed, state.Phase)
		assert.False(t, state.PausePending)
		assert.Equal(t, domain.PhaseNone, state.PausedNextPhase)
		requireInvariants(t, state)
	})

	t.Run("resume pause rejected outside paused", func(t *testing.T) {
		t.Parallel()
		state := requireStart(t, baseStartRequest(domain.PhaseModeFull))
		before := state
		outcome, resp := domain.ApplyResumePause(&state, domain.ResumeFromPauseRequest{})
		assert.Equal(t, domain.PauseResumeRejected, outcome)
		assert.False(t, resp.Applied)
		assert.Equal(t, before, state)
	})
}

func TestPhaseGateDomain_CancelAnyNonterminal(t *testing.T) {
	t.Parallel()

	startCollection := func(t *testing.T, mode domain.PhaseMode) domain.State {
		t.Helper()
		return requireStart(t, baseStartRequest(mode))
	}
	build := map[string]func(t *testing.T) domain.State{
		"idle": func(t *testing.T) domain.State {
			t.Helper()
			return domain.State{Phase: domain.PhaseIdle}
		},
		"collection": func(t *testing.T) domain.State {
			t.Helper()
			return startCollection(t, domain.PhaseModeFull)
		},
		"collection_qc": func(t *testing.T) domain.State {
			t.Helper()
			state := startCollection(t, domain.PhaseModeFull)
			_, _ = domain.ApplyCompleteCollection(&state, domain.CompleteCollectionRequest{})
			return state
		},
		"research": func(t *testing.T) domain.State {
			t.Helper()
			state := startCollection(t, domain.PhaseModeFull)
			_, _ = domain.ApplyCompleteCollection(&state, domain.CompleteCollectionRequest{})
			_, _ = domain.ApplyCollectionQC(&state, domain.CollectionQCRequest{Verdict: domain.CollectionQCVerdictSufficient})
			return state
		},
		"final_qc": func(t *testing.T) domain.State {
			t.Helper()
			state := startCollection(t, domain.PhaseModeResearchOnly)
			_, _ = domain.ApplyCompleteResearch(&state, domain.CompleteResearchRequest{})
			return state
		},
		"revise_triage": func(t *testing.T) domain.State {
			t.Helper()
			state := startCollection(t, domain.PhaseModeResearchOnly)
			_, _ = domain.ApplyCompleteResearch(&state, domain.CompleteResearchRequest{})
			_, _ = domain.ApplyFinalQC(&state, domain.FinalQCRequest{Verdict: domain.FinalQCVerdictRevise})
			return state
		},
		"waiting_decision": func(t *testing.T) domain.State {
			t.Helper()
			state := startCollection(t, domain.PhaseModeFull)
			_, _ = domain.ApplyRequestDecision(&state, domain.RequestDecisionRequest{})
			return state
		},
		"paused": func(t *testing.T) domain.State {
			t.Helper()
			state := startCollection(t, domain.PhaseModeFull)
			state.Phase = domain.PhasePaused
			state.PausedNextPhase = domain.PhaseResearch
			state.PausePending = false
			return state
		},
	}

	for name, factory := range build {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			state := factory(t)
			outcome, resp := domain.ApplyCancel(&state, domain.CancelRequest{})
			assert.Equal(t, domain.Cancelled, outcome)
			assert.True(t, resp.Applied)
			assert.Equal(t, domain.PhaseFailed, state.Phase)
			assert.Equal(t, domain.TerminalPhaseFailed, state.TerminalPhase)
			assert.Equal(t, domain.TerminalReasonCancelled, state.TerminalReason)
			assert.False(t, state.CheckpointPending)
			assert.False(t, state.PausePending)
			assert.Equal(t, domain.PhaseNone, state.SuspendedFromPhase)
			assert.Equal(t, domain.PhaseNone, state.PausedNextPhase)
			assert.Zero(t, state.UnreviewedCount)
			requireInvariants(t, state)

			before := state
			outcome, resp = domain.ApplyCancel(&state, domain.CancelRequest{})
			assert.Equal(t, domain.CancelRejected, outcome)
			assert.False(t, resp.Applied)
			assert.Equal(t, before, state)
		})
	}
}

func TestPhaseGateDomain_Adversarial(t *testing.T) {
	// Probe 1: sibling operations under REVISE_TRIAGE/WAITING_DECISION/PAUSED.
	// Probe 2: quota collisions still permit control-path preemption.
	// Probe 3: JSON snapshot round-trip then continued transitions.
	// Probe 4: invalid input and stale DecisionEpoch roll back with zero dirty writes.
	// Probe 5: real generated turnrt actor full phase cycle (exercised in gen machine tests too).
	t.Parallel()

	assertRejectedUnchanged := func(t *testing.T, state domain.State, invoke func(*domain.State) bool) {
		t.Helper()
		before := state
		if invoke(&state) {
			t.Fatalf("operation unexpectedly succeeded; state=%+v", state)
		}
		assert.Equal(t, before, state)
	}

	t.Run("Probe1_sibling_operations_rejected_without_pollution", func(t *testing.T) {
		t.Parallel()

		revise := requireStart(t, baseStartRequest(domain.PhaseModeResearchOnly))
		_, _ = domain.ApplyCompleteResearch(&revise, domain.CompleteResearchRequest{})
		_, _ = domain.ApplyFinalQC(&revise, domain.FinalQCRequest{Verdict: domain.FinalQCVerdictRevise})
		require.Equal(t, domain.PhaseReviseTriage, revise.Phase)
		for name, invoke := range map[string]func(*domain.State) bool{
			"register": func(s *domain.State) bool {
				_, r := domain.ApplyRegisterEvidence(s, domain.RegisterEvidenceRequest{})
				return r.Accepted
			},
			"accept checkpoint": func(s *domain.State) bool {
				_, r := domain.ApplyAcceptCheckpoint(s, domain.AcceptCollectionCheckpointRequest{})
				return r.Applied
			},
			"complete collection": func(s *domain.State) bool {
				_, r := domain.ApplyCompleteCollection(s, domain.CompleteCollectionRequest{})
				return r.Applied
			},
			"collection qc": func(s *domain.State) bool {
				_, r := domain.ApplyCollectionQC(s, domain.CollectionQCRequest{Verdict: domain.CollectionQCVerdictSufficient})
				return r.Applied
			},
			"complete research": func(s *domain.State) bool {
				_, r := domain.ApplyCompleteResearch(s, domain.CompleteResearchRequest{})
				return r.Applied
			},
			"final qc": func(s *domain.State) bool {
				_, r := domain.ApplyFinalQC(s, domain.FinalQCRequest{Verdict: domain.FinalQCVerdictPass})
				return r.Applied
			},
			"request decision": func(s *domain.State) bool {
				_, r := domain.ApplyRequestDecision(s, domain.RequestDecisionRequest{})
				return r.Applied
			},
			"resume decision": func(s *domain.State) bool {
				_, r := domain.ApplyResumeDecision(s, domain.ResumeFromDecisionRequest{})
				return r.Applied
			},
			"resume pause": func(s *domain.State) bool {
				_, r := domain.ApplyResumePause(s, domain.ResumeFromPauseRequest{})
				return r.Applied
			},
		} {
			t.Run("revise/"+name, func(t *testing.T) {
				t.Parallel()
				assertRejectedUnchanged(t, revise, invoke)
			})
		}

		waiting := requireStart(t, baseStartRequest(domain.PhaseModeFull))
		_, _ = domain.ApplyRequestDecision(&waiting, domain.RequestDecisionRequest{})
		for name, invoke := range map[string]func(*domain.State) bool{
			"register": func(s *domain.State) bool {
				_, r := domain.ApplyRegisterEvidence(s, domain.RegisterEvidenceRequest{})
				return r.Accepted
			},
			"accept checkpoint": func(s *domain.State) bool {
				_, r := domain.ApplyAcceptCheckpoint(s, domain.AcceptCollectionCheckpointRequest{})
				return r.Applied
			},
			"complete collection": func(s *domain.State) bool {
				_, r := domain.ApplyCompleteCollection(s, domain.CompleteCollectionRequest{})
				return r.Applied
			},
			"collection qc": func(s *domain.State) bool {
				_, r := domain.ApplyCollectionQC(s, domain.CollectionQCRequest{Verdict: domain.CollectionQCVerdictSufficient})
				return r.Applied
			},
			"complete research": func(s *domain.State) bool {
				_, r := domain.ApplyCompleteResearch(s, domain.CompleteResearchRequest{})
				return r.Applied
			},
			"final qc": func(s *domain.State) bool {
				_, r := domain.ApplyFinalQC(s, domain.FinalQCRequest{Verdict: domain.FinalQCVerdictPass})
				return r.Applied
			},
			"triage": func(s *domain.State) bool {
				_, r := domain.ApplyTriage(s, domain.ReviseTriageRequest{Verdict: domain.TriageVerdictAllDowngraded})
				return r.Applied
			},
			"request decision": func(s *domain.State) bool {
				_, r := domain.ApplyRequestDecision(s, domain.RequestDecisionRequest{})
				return r.Applied
			},
			"resume pause": func(s *domain.State) bool {
				_, r := domain.ApplyResumePause(s, domain.ResumeFromPauseRequest{})
				return r.Applied
			},
		} {
			t.Run("waiting/"+name, func(t *testing.T) {
				t.Parallel()
				assertRejectedUnchanged(t, waiting, invoke)
			})
		}

		paused := requireStart(t, baseStartRequest(domain.PhaseModeFull))
		paused.Phase = domain.PhasePaused
		paused.PausedNextPhase = domain.PhaseCollection
		for name, invoke := range map[string]func(*domain.State) bool{
			"register": func(s *domain.State) bool {
				_, r := domain.ApplyRegisterEvidence(s, domain.RegisterEvidenceRequest{})
				return r.Accepted
			},
			"accept checkpoint": func(s *domain.State) bool {
				_, r := domain.ApplyAcceptCheckpoint(s, domain.AcceptCollectionCheckpointRequest{})
				return r.Applied
			},
			"complete collection": func(s *domain.State) bool {
				_, r := domain.ApplyCompleteCollection(s, domain.CompleteCollectionRequest{})
				return r.Applied
			},
			"collection qc": func(s *domain.State) bool {
				_, r := domain.ApplyCollectionQC(s, domain.CollectionQCRequest{Verdict: domain.CollectionQCVerdictSufficient})
				return r.Applied
			},
			"complete research": func(s *domain.State) bool {
				_, r := domain.ApplyCompleteResearch(s, domain.CompleteResearchRequest{})
				return r.Applied
			},
			"final qc": func(s *domain.State) bool {
				_, r := domain.ApplyFinalQC(s, domain.FinalQCRequest{Verdict: domain.FinalQCVerdictPass})
				return r.Applied
			},
			"triage": func(s *domain.State) bool {
				_, r := domain.ApplyTriage(s, domain.ReviseTriageRequest{Verdict: domain.TriageVerdictAllDowngraded})
				return r.Applied
			},
			"request decision": func(s *domain.State) bool {
				_, r := domain.ApplyRequestDecision(s, domain.RequestDecisionRequest{})
				return r.Applied
			},
			"resume decision": func(s *domain.State) bool {
				_, r := domain.ApplyResumeDecision(s, domain.ResumeFromDecisionRequest{})
				return r.Applied
			},
		} {
			t.Run("paused/"+name, func(t *testing.T) {
				t.Parallel()
				assertRejectedUnchanged(t, paused, invoke)
			})
		}
	})

	t.Run("Probe2_quota_collision_control_path_preemption", func(t *testing.T) {
		t.Parallel()

		// Batch boundary collision: checkpoint acceptance, pause, and cancel all
		// preempt a full collection batch.
		collection := requireStart(t, baseStartRequest(domain.PhaseModeFull))
		for range testBatchSize {
			_, _ = domain.ApplyRegisterEvidence(&collection, domain.RegisterEvidenceRequest{})
		}
		require.True(t, collection.CheckpointPending)
		require.Equal(t, testBatchSize, collection.UnreviewedCount)

		accepted := collection
		outcome, resp := domain.ApplyAcceptCheckpoint(&accepted, domain.AcceptCollectionCheckpointRequest{})
		assert.Equal(t, domain.CheckpointAccepted, outcome)
		assert.True(t, resp.Applied)
		assert.Zero(t, accepted.UnreviewedCount)
		assert.False(t, accepted.CheckpointPending)
		requireInvariants(t, accepted)

		cancelled := collection
		cancelOutcome, cancelResp := domain.ApplyCancel(&cancelled, domain.CancelRequest{})
		assert.Equal(t, domain.Cancelled, cancelOutcome)
		assert.True(t, cancelResp.Applied)
		assert.Equal(t, domain.PhaseFailed, cancelled.Phase)
		assert.Zero(t, cancelled.UnreviewedCount)
		assert.False(t, cancelled.CheckpointPending)
		requireInvariants(t, cancelled)

		// Collection QC budget boundary reached by real transitions: two
		// needs_more verdicts exhaust the budget and hand FULL to Research; with
		// a pending pause it lands in PAUSED with next RESEARCH, where cancel
		// still preempts.
		collectionQC := requireStart(t, baseStartRequest(domain.PhaseModeFull))
		_, _ = domain.ApplyCompleteCollection(&collectionQC, domain.CompleteCollectionRequest{})
		_, _ = domain.ApplyCollectionQC(&collectionQC, domain.CollectionQCRequest{Verdict: domain.CollectionQCVerdictNeedsMore})
		require.Equal(t, domain.PhaseCollection, collectionQC.Phase)
		_, _ = domain.ApplyCompleteCollection(&collectionQC, domain.CompleteCollectionRequest{})
		pauseOutcome, pauseResp := domain.ApplyRequestPause(&collectionQC, domain.RequestPauseRequest{})
		assert.Equal(t, domain.PauseRequested, pauseOutcome)
		assert.True(t, pauseResp.Applied)
		exhaustOutcome, exhaustResp := domain.ApplyCollectionQC(&collectionQC, domain.CollectionQCRequest{Verdict: domain.CollectionQCVerdictNeedsMore})
		require.Equal(t, domain.CollectionQCExhaustedResearch, exhaustOutcome)
		require.True(t, exhaustResp.Applied)
		assert.Equal(t, domain.PhasePaused, collectionQC.Phase)
		assert.Equal(t, domain.PhaseResearch, collectionQC.PausedNextPhase)
		assert.Equal(t, testMaxCollectionRounds, collectionQC.CollectionRounds)
		assert.True(t, collectionQC.UnresolvedCollectionGaps)
		requireInvariants(t, collectionQC)

		collectedCancel := collectionQC
		ccOutcome, ccResp := domain.ApplyCancel(&collectedCancel, domain.CancelRequest{})
		assert.Equal(t, domain.Cancelled, ccOutcome)
		assert.True(t, ccResp.Applied)
		assert.Equal(t, domain.PhaseFailed, collectedCancel.Phase)
		assert.False(t, collectedCancel.PausePending)
		assert.Equal(t, domain.PhaseNone, collectedCancel.PausedNextPhase)
		assert.Zero(t, collectedCancel.UnreviewedCount)
		assert.False(t, collectedCancel.CheckpointPending)
		requireInvariants(t, collectedCancel)

		// Final QC budget boundary reached by real transitions with triage
		// enabled: two revise verdicts reach REVISE_TRIAGE at the cap, where
		// pause and cancel remain available and cancel cleans every transient.
		finalQC := requireStart(t, baseStartRequest(domain.PhaseModeResearchOnly))
		_, _ = domain.ApplyCompleteResearch(&finalQC, domain.CompleteResearchRequest{})
		_, _ = domain.ApplyFinalQC(&finalQC, domain.FinalQCRequest{Verdict: domain.FinalQCVerdictRevise})
		require.Equal(t, domain.PhaseReviseTriage, finalQC.Phase)
		_, _ = domain.ApplyTriage(&finalQC, domain.ReviseTriageRequest{Verdict: domain.TriageVerdictHasBlocker})
		require.Equal(t, domain.PhaseResearch, finalQC.Phase)
		_, _ = domain.ApplyCompleteResearch(&finalQC, domain.CompleteResearchRequest{})
		pauseOutcome, pauseResp = domain.ApplyRequestPause(&finalQC, domain.RequestPauseRequest{})
		assert.Equal(t, domain.PauseRequested, pauseOutcome)
		assert.True(t, pauseResp.Applied)
		_, _ = domain.ApplyFinalQC(&finalQC, domain.FinalQCRequest{Verdict: domain.FinalQCVerdictRevise})
		require.Equal(t, domain.PhaseReviseTriage, finalQC.Phase)
		assert.Equal(t, testMaxFinalQCRounds, finalQC.FinalQCRounds)
		assert.True(t, finalQC.PausePending)
		requireInvariants(t, finalQC)

		finalCancel := finalQC
		fcOutcome, fcResp := domain.ApplyCancel(&finalCancel, domain.CancelRequest{})
		assert.Equal(t, domain.Cancelled, fcOutcome)
		assert.True(t, fcResp.Applied)
		assert.Equal(t, domain.PhaseFailed, finalCancel.Phase)
		assert.Equal(t, domain.TerminalReasonCancelled, finalCancel.TerminalReason)
		assert.False(t, finalCancel.PausePending)
		assert.Zero(t, finalCancel.UnreviewedCount)
		assert.False(t, finalCancel.CheckpointPending)
		requireInvariants(t, finalCancel)
	})

	t.Run("Probe3_snapshot_roundtrip_continues_transitions", func(t *testing.T) {
		t.Parallel()

		state := requireStart(t, baseStartRequest(domain.PhaseModeFull))
		_, _ = domain.ApplyRegisterEvidence(&state, domain.RegisterEvidenceRequest{EvidenceID: "persisted"})

		raw, err := json.Marshal(state)
		require.NoError(t, err)
		path := filepath.Join(t.TempDir(), "phasegate-state.json")
		require.NoError(t, os.WriteFile(path, raw, 0o600))
		raw, err = os.ReadFile(path)
		require.NoError(t, err)
		var restored domain.State
		require.NoError(t, json.Unmarshal(raw, &restored))
		require.Equal(t, state, restored)

		_, _ = domain.ApplyCompleteCollection(&restored, domain.CompleteCollectionRequest{})
		require.Equal(t, domain.PhaseCollectionQC, restored.Phase)
		_, _ = domain.ApplyCollectionQC(&restored, domain.CollectionQCRequest{Verdict: domain.CollectionQCVerdictSufficient})
		require.Equal(t, domain.PhaseResearch, restored.Phase)
		_, _ = domain.ApplyCompleteResearch(&restored, domain.CompleteResearchRequest{})
		require.Equal(t, domain.PhaseFinalQC, restored.Phase)
		_, _ = domain.ApplyFinalQC(&restored, domain.FinalQCRequest{Verdict: domain.FinalQCVerdictPass})
		assert.Equal(t, domain.PhaseComplete, restored.Phase)
		assert.Equal(t, domain.TerminalPhaseComplete, restored.TerminalPhase)
		assert.Equal(t, 1, restored.CollectionRounds)
		assert.Equal(t, 1, restored.FinalQCRounds)
		assert.Zero(t, restored.UnreviewedCount)
		assert.False(t, restored.CheckpointPending)
		requireInvariants(t, restored)
	})

	t.Run("Probe4_invalid_and_stale_rollback_zero_dirty_writes", func(t *testing.T) {
		t.Parallel()

		collection := requireStart(t, baseStartRequest(domain.PhaseModeFull))
		before := collection
		_, acceptResp := domain.ApplyAcceptCheckpoint(&collection, domain.AcceptCollectionCheckpointRequest{})
		assert.False(t, acceptResp.Applied)
		assert.Equal(t, before, collection)

		_, qcResp := domain.ApplyCollectionQC(&collection, domain.CollectionQCRequest{Verdict: domain.CollectionQCVerdict("bogus")})
		assert.False(t, qcResp.Applied)
		assert.Equal(t, before, collection)

		legalQC := requireStart(t, baseStartRequest(domain.PhaseModeFull))
		_, _ = domain.ApplyCompleteCollection(&legalQC, domain.CompleteCollectionRequest{})
		require.Equal(t, domain.PhaseCollectionQC, legalQC.Phase)
		beforeLegalQC := legalQC
		_, legalQCResp := domain.ApplyCollectionQC(&legalQC, domain.CollectionQCRequest{Verdict: domain.CollectionQCVerdict("bogus")})
		assert.False(t, legalQCResp.Applied)
		assert.Equal(t, beforeLegalQC, legalQC)
		assert.Zero(t, legalQC.CollectionRounds)

		waiting := requireStart(t, baseStartRequest(domain.PhaseModeFull))
		_, _ = domain.ApplyRequestDecision(&waiting, domain.RequestDecisionRequest{})
		beforeWaiting := waiting
		_, resumeResp := domain.ApplyResumeDecision(&waiting, domain.ResumeFromDecisionRequest{DecisionEpoch: 2})
		assert.False(t, resumeResp.Applied)
		assert.Equal(t, beforeWaiting, waiting)

		finalQC := requireStart(t, baseStartRequest(domain.PhaseModeResearchOnly))
		_, _ = domain.ApplyCompleteResearch(&finalQC, domain.CompleteResearchRequest{})
		beforeFinal := finalQC
		_, finalResp := domain.ApplyFinalQC(&finalQC, domain.FinalQCRequest{Verdict: domain.FinalQCVerdict("bogus")})
		assert.False(t, finalResp.Applied)
		assert.Equal(t, beforeFinal, finalQC)

		revise := requireStart(t, baseStartRequest(domain.PhaseModeResearchOnly))
		_, _ = domain.ApplyCompleteResearch(&revise, domain.CompleteResearchRequest{})
		_, _ = domain.ApplyFinalQC(&revise, domain.FinalQCRequest{Verdict: domain.FinalQCVerdictRevise})
		beforeRevise := revise
		_, triageResp := domain.ApplyTriage(&revise, domain.ReviseTriageRequest{Verdict: domain.TriageVerdict("bogus")})
		assert.False(t, triageResp.Applied)
		assert.Equal(t, beforeRevise, revise)
	})

	t.Run("Probe5_generated_turnrt_actor_full_cycle", func(t *testing.T) {
		t.Parallel()

		actor, err := phasegate.NewResearchPhaseGateActor(
			turnrt.Config[phasegate.ResearchPhaseGateCtrl, phasegate.ResearchPhaseGateDomain]{
				MachineType: "ResearchPhaseGate",
				MachineID:   "probe-5",
				InvariantHook: func(phasegate.ResearchPhaseGateCtrl, phasegate.ResearchPhaseGateDomain) error {
					return nil
				},
			},
			phasegate.NewResearchPhaseGateLogic(),
		)
		require.NoError(t, err)
		defer actor.Close()

		ctx := context.Background()
		requirePhase := func(want string) {
			t.Helper()
			ctrl, dom := actor.Snapshot()
			assert.Equal(t, want, ctrl.Phase)
			assert.Equal(t, want, string(dom.Phase))
			assert.NoError(t, phasegate.CheckInvariants(ctrl))
		}

		initialCtrl, initialDom := actor.Snapshot()
		require.Equal(t, "IDLE", initialCtrl.Phase)
		require.Equal(t, domain.State{}, initialDom)
		require.NoError(t, phasegate.CheckInvariants(initialCtrl))
		startResp, err := actor.Start(ctx, phasegate.StartRequest{
			MaxCollectionRounds: 2,
			MaxFinalQCRounds:    2,
			BatchSize:           3,
			PhaseMode:           "FULL",
			FinalQCEnabled:      true,
			ReviseTriageEnabled: true,
		})
		require.NoError(t, err)
		require.True(t, startResp.Applied)
		requirePhase("COLLECTION")

		_, err = actor.CompleteCollection(ctx, phasegate.CompleteCollectionRequest{})
		require.NoError(t, err)
		requirePhase("COLLECTION_QC")

		_, err = actor.SubmitCollectionQC(ctx, phasegate.CollectionQCRequest{Verdict: "sufficient"})
		require.NoError(t, err)
		requirePhase("RESEARCH")

		_, err = actor.CompleteResearch(ctx, phasegate.CompleteResearchRequest{})
		require.NoError(t, err)
		requirePhase("FINAL_QC")

		_, err = actor.SubmitFinalQC(ctx, phasegate.FinalQCRequest{Verdict: "revise"})
		require.NoError(t, err)
		requirePhase("REVISE_TRIAGE")

		_, err = actor.SubmitTriage(ctx, phasegate.ReviseTriageRequest{Verdict: "HAS_BLOCKER"})
		require.NoError(t, err)
		requirePhase("RESEARCH")

		_, err = actor.CompleteResearch(ctx, phasegate.CompleteResearchRequest{})
		require.NoError(t, err)
		requirePhase("FINAL_QC")

		_, err = actor.SubmitFinalQC(ctx, phasegate.FinalQCRequest{Verdict: "pass"})
		require.NoError(t, err)
		requirePhase("COMPLETE")

		ctrl, dom := actor.Snapshot()
		assert.Equal(t, "COMPLETE", ctrl.TerminalPhase)
		assert.Equal(t, 2, ctrl.FinalQCRounds)
		assert.Equal(t, domain.TerminalPhaseComplete, dom.TerminalPhase)
	})
}
