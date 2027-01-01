// Package phasegate hosts the generated in-memory ResearchPhaseGate machine
// and the thin pure adapter that delegates every transition to
// internal/phasegate/domain.
package phasegate

import (
	"fmt"

	"github.com/lonegunmanb/r42/internal/phasegate/domain"
)

// ResearchPhaseGateDomain is the persisted domain state of the phase gate.
type ResearchPhaseGateDomain = domain.State

type StartRequest struct {
	MaxCollectionRounds int
	MaxFinalQCRounds    int
	BatchSize           int
	PhaseMode           string
	FinalQCEnabled      bool
	ReviseTriageEnabled bool
}

type StartResponse struct {
	Applied        bool
	Phase          string
	TerminalPhase  string
	TerminalReason string
}

type RegisterEvidenceRequest struct {
	EvidenceID string
}

type RegisterEvidenceResponse struct {
	Accepted          bool
	UnreviewedCount   int
	CheckpointPending bool
}

type AcceptCollectionCheckpointRequest struct{}

type AcceptCollectionCheckpointResponse struct {
	Applied bool
}

type CompleteCollectionRequest struct{}

type CompleteCollectionResponse struct {
	Applied bool
}

type CollectionQCRequest struct {
	Verdict string
}

type CollectionQCResponse struct {
	Applied                  bool
	Phase                    string
	CollectionRounds         int
	UnresolvedCollectionGaps bool
}

type CompleteResearchRequest struct{}

type CompleteResearchResponse struct {
	Applied bool
}

type FinalQCRequest struct {
	Verdict string
}

type FinalQCResponse struct {
	Applied        bool
	Phase          string
	FinalQCRounds  int
	TerminalReason string
}

type ReviseTriageRequest struct {
	Verdict string
}

type ReviseTriageResponse struct {
	Applied        bool
	Phase          string
	TerminalReason string
}

type RequestDecisionRequest struct {
	DecisionID string
}

type RequestDecisionResponse struct {
	Applied bool
}

type ResumeFromDecisionRequest struct {
	DecisionEpoch int
}

type ResumeFromDecisionResponse struct {
	Applied       bool
	DecisionEpoch int
}

type RequestPauseRequest struct{}

type RequestPauseResponse struct {
	Applied bool
}

type ResumeFromPauseRequest struct{}

type ResumeFromPauseResponse struct {
	Applied bool
	Phase   string
}

type CancelRequest struct{}

type CancelResponse struct {
	Applied bool
}

// ResearchPhaseGateLogic implements the generated logic boundary by delegating
// to the pure domain reducer.
type ResearchPhaseGateLogic struct{}

// NewResearchPhaseGateLogic returns the pure production logic adapter.
func NewResearchPhaseGateLogic() *ResearchPhaseGateLogic {
	return &ResearchPhaseGateLogic{}
}

// IsActorDomainLogic marks the type as generated-actor domain logic.
func (l *ResearchPhaseGateLogic) IsActorDomainLogic() {}

// VerifyDomainParity checks that the finite control projection still matches
// the authoritative domain state and that every counter respects the
// run-scoped configured limits stored in the domain.
func (l *ResearchPhaseGateLogic) VerifyDomainParity(ctrl ResearchPhaseGateCtrl, dom ResearchPhaseGateDomain) error {
	phase := string(dom.Phase)
	if phase == "" {
		phase = "IDLE"
	}
	phaseMode := string(dom.PhaseMode)
	if phaseMode == "" {
		phaseMode = "FULL"
	}
	terminalPhase := string(dom.TerminalPhase)
	if terminalPhase == "" {
		terminalPhase = "NONE"
	}
	terminalReason := string(dom.TerminalReason)
	if terminalReason == "" {
		terminalReason = "NONE"
	}
	suspendedFrom := string(dom.SuspendedFromPhase)
	if suspendedFrom == "" {
		suspendedFrom = "NONE"
	}
	pausedNext := string(dom.PausedNextPhase)
	if pausedNext == "" {
		pausedNext = "NONE"
	}

	checks := []struct {
		name string
		ctrl any
		dom  any
	}{
		{"phase", ctrl.Phase, phase},
		{"phase_mode", ctrl.PhaseMode, phaseMode},
		{"terminal_phase", ctrl.TerminalPhase, terminalPhase},
		{"terminal_reason", ctrl.TerminalReason, terminalReason},
		{"final_qc_enabled", ctrl.FinalQCEnabled, dom.FinalQCEnabled},
		{"revise_triage_enabled", ctrl.ReviseTriageEnabled, dom.ReviseTriageEnabled},
		{"checkpoint_pending", ctrl.CheckpointPending, dom.CheckpointPending},
		{"pause_pending", ctrl.PausePending, dom.PausePending},
		{"suspended_from_phase", ctrl.SuspendedFromPhase, suspendedFrom},
		{"paused_next_phase", ctrl.PausedNextPhase, pausedNext},
		{"collection_rounds", ctrl.CollectionRounds, dom.CollectionRounds},
		{"final_qc_rounds", ctrl.FinalQCRounds, dom.FinalQCRounds},
		{"unreviewed_count", ctrl.UnreviewedCount, dom.UnreviewedCount},
		{"suspended_unreviewed_count", ctrl.SuspendedUnreviewedCount, dom.SuspendedUnreviewedCount},
		{"suspended_checkpoint_pending", ctrl.SuspendedCheckpointPending, dom.SuspendedCheckpointPending},
		{"decision_epoch", ctrl.DecisionEpoch, dom.DecisionEpoch},
		{"unresolved_collection_gaps", ctrl.UnresolvedCollectionGaps, dom.UnresolvedCollectionGaps},
	}
	for _, check := range checks {
		if check.ctrl != check.dom {
			return fmt.Errorf("ResearchPhaseGateDomain: control/domain parity mismatch for %s: ctrl=%v dom=%v", check.name, check.ctrl, check.dom)
		}
	}

	if dom.CollectionRounds < 0 || dom.FinalQCRounds < 0 || dom.UnreviewedCount < 0 ||
		dom.SuspendedUnreviewedCount < 0 || dom.DecisionEpoch < 0 {
		return fmt.Errorf("ResearchPhaseGateDomain: negative counter in domain state")
	}
	if dom.Config.MaxCollectionRounds > 0 && dom.CollectionRounds > dom.Config.MaxCollectionRounds {
		return fmt.Errorf("ResearchPhaseGateDomain: collection rounds %d exceed configured max %d", dom.CollectionRounds, dom.Config.MaxCollectionRounds)
	}
	if dom.Config.MaxFinalQCRounds > 0 && dom.FinalQCRounds > dom.Config.MaxFinalQCRounds {
		return fmt.Errorf("ResearchPhaseGateDomain: final QC rounds %d exceed configured max %d", dom.FinalQCRounds, dom.Config.MaxFinalQCRounds)
	}
	if dom.Config.BatchSize > 0 && dom.UnreviewedCount > dom.Config.BatchSize {
		return fmt.Errorf("ResearchPhaseGateDomain: unreviewed count %d exceeds configured batch size %d", dom.UnreviewedCount, dom.Config.BatchSize)
	}
	if dom.Config.BatchSize > 0 && dom.SuspendedUnreviewedCount > dom.Config.BatchSize {
		return fmt.Errorf("ResearchPhaseGateDomain: suspended unreviewed count %d exceeds configured batch size %d", dom.SuspendedUnreviewedCount, dom.Config.BatchSize)
	}
	if dom.Config.BatchSize == 0 && (dom.UnreviewedCount != 0 || dom.SuspendedUnreviewedCount != 0 || dom.CheckpointPending || dom.SuspendedCheckpointPending) {
		return fmt.Errorf("ResearchPhaseGateDomain: unstarted domain has collection batch state")
	}
	if dom.Config.MaxCollectionRounds == 0 && dom.CollectionRounds != 0 {
		return fmt.Errorf("ResearchPhaseGateDomain: unstarted domain has collection rounds")
	}
	if dom.Config.MaxFinalQCRounds == 0 && dom.FinalQCRounds != 0 {
		return fmt.Errorf("ResearchPhaseGateDomain: unstarted domain has final QC rounds")
	}

	expectedCheckpoint := dom.Config.BatchSize > 0 && dom.UnreviewedCount == dom.Config.BatchSize
	if dom.CheckpointPending != expectedCheckpoint {
		return fmt.Errorf("ResearchPhaseGateDomain: checkpoint_pending=%v inconsistent with unreviewed_count=%d batch_size=%d", dom.CheckpointPending, dom.UnreviewedCount, dom.Config.BatchSize)
	}
	expectedSuspendedCheckpoint := dom.Config.BatchSize > 0 && dom.SuspendedUnreviewedCount == dom.Config.BatchSize
	if dom.SuspendedCheckpointPending != expectedSuspendedCheckpoint {
		return fmt.Errorf("ResearchPhaseGateDomain: suspended_checkpoint_pending=%v inconsistent with suspended_unreviewed_count=%d batch_size=%d", dom.SuspendedCheckpointPending, dom.SuspendedUnreviewedCount, dom.Config.BatchSize)
	}
	return validateResearchPhaseGateRunLimits(ctrl, dom)
}

// Start delegates to the pure one-shot start decision.
func (l *ResearchPhaseGateLogic) Start(_ ResearchPhaseGateCtrl, dom ResearchPhaseGateDomain, req StartRequest) (ResearchPhaseGateDomain, StartOutcome, StartResponse, error) {
	outcome, resp := domain.ApplyStart(&dom, domain.StartRequest{
		MaxCollectionRounds: req.MaxCollectionRounds,
		MaxFinalQCRounds:    req.MaxFinalQCRounds,
		BatchSize:           req.BatchSize,
		PhaseMode:           domain.PhaseMode(req.PhaseMode),
		FinalQCEnabled:      req.FinalQCEnabled,
		ReviseTriageEnabled: req.ReviseTriageEnabled,
	})
	return dom, StartOutcome(outcome), StartResponse{
		Applied:        resp.Applied,
		Phase:          string(resp.Phase),
		TerminalPhase:  string(resp.TerminalPhase),
		TerminalReason: string(resp.TerminalReason),
	}, nil
}

// RegisterEvidence delegates to the pure evidence registration decision.
func (l *ResearchPhaseGateLogic) RegisterEvidence(_ ResearchPhaseGateCtrl, dom ResearchPhaseGateDomain, req RegisterEvidenceRequest) (ResearchPhaseGateDomain, EvidenceOutcome, RegisterEvidenceResponse, error) {
	outcome, resp := domain.ApplyRegisterEvidence(&dom, domain.RegisterEvidenceRequest{EvidenceID: req.EvidenceID})
	return dom, EvidenceOutcome(outcome), RegisterEvidenceResponse{
		Accepted:          resp.Accepted,
		UnreviewedCount:   resp.UnreviewedCount,
		CheckpointPending: resp.CheckpointPending,
	}, nil
}

// AcceptCollectionCheckpoint delegates to the pure checkpoint acceptance decision.
func (l *ResearchPhaseGateLogic) AcceptCollectionCheckpoint(_ ResearchPhaseGateCtrl, dom ResearchPhaseGateDomain, _ AcceptCollectionCheckpointRequest) (ResearchPhaseGateDomain, CheckpointOutcome, AcceptCollectionCheckpointResponse, error) {
	outcome, resp := domain.ApplyAcceptCheckpoint(&dom, domain.AcceptCollectionCheckpointRequest{})
	return dom, CheckpointOutcome(outcome), AcceptCollectionCheckpointResponse{Applied: resp.Applied}, nil
}

// CompleteCollection delegates to the pure collection completion decision.
func (l *ResearchPhaseGateLogic) CompleteCollection(_ ResearchPhaseGateCtrl, dom ResearchPhaseGateDomain, _ CompleteCollectionRequest) (ResearchPhaseGateDomain, CompleteCollectionOutcome, CompleteCollectionResponse, error) {
	outcome, resp := domain.ApplyCompleteCollection(&dom, domain.CompleteCollectionRequest{})
	return dom, CompleteCollectionOutcome(outcome), CompleteCollectionResponse{Applied: resp.Applied}, nil
}

// SubmitCollectionQC delegates to the pure Collection QC decision.
func (l *ResearchPhaseGateLogic) SubmitCollectionQC(_ ResearchPhaseGateCtrl, dom ResearchPhaseGateDomain, req CollectionQCRequest) (ResearchPhaseGateDomain, CollectionQCOutcome, CollectionQCResponse, error) {
	outcome, resp := domain.ApplyCollectionQC(&dom, domain.CollectionQCRequest{Verdict: domain.CollectionQCVerdict(req.Verdict)})
	return dom, CollectionQCOutcome(outcome), CollectionQCResponse{
		Applied:                  resp.Applied,
		Phase:                    string(resp.Phase),
		CollectionRounds:         resp.CollectionRounds,
		UnresolvedCollectionGaps: resp.UnresolvedCollectionGaps,
	}, nil
}

// CompleteResearch delegates to the pure Closed Research completion decision.
func (l *ResearchPhaseGateLogic) CompleteResearch(_ ResearchPhaseGateCtrl, dom ResearchPhaseGateDomain, _ CompleteResearchRequest) (ResearchPhaseGateDomain, CompleteResearchOutcome, CompleteResearchResponse, error) {
	outcome, resp := domain.ApplyCompleteResearch(&dom, domain.CompleteResearchRequest{})
	return dom, CompleteResearchOutcome(outcome), CompleteResearchResponse{Applied: resp.Applied}, nil
}

// SubmitFinalQC delegates to the pure Final QC decision.
func (l *ResearchPhaseGateLogic) SubmitFinalQC(_ ResearchPhaseGateCtrl, dom ResearchPhaseGateDomain, req FinalQCRequest) (ResearchPhaseGateDomain, FinalQCOutcome, FinalQCResponse, error) {
	outcome, resp := domain.ApplyFinalQC(&dom, domain.FinalQCRequest{Verdict: domain.FinalQCVerdict(req.Verdict)})
	return dom, FinalQCOutcome(outcome), FinalQCResponse{
		Applied:        resp.Applied,
		Phase:          string(resp.Phase),
		FinalQCRounds:  resp.FinalQCRounds,
		TerminalReason: string(resp.TerminalReason),
	}, nil
}

// SubmitTriage delegates to the pure revise_triage decision.
func (l *ResearchPhaseGateLogic) SubmitTriage(_ ResearchPhaseGateCtrl, dom ResearchPhaseGateDomain, req ReviseTriageRequest) (ResearchPhaseGateDomain, TriageOutcome, ReviseTriageResponse, error) {
	outcome, resp := domain.ApplyTriage(&dom, domain.ReviseTriageRequest{Verdict: domain.TriageVerdict(req.Verdict)})
	return dom, TriageOutcome(outcome), ReviseTriageResponse{
		Applied:        resp.Applied,
		Phase:          string(resp.Phase),
		TerminalReason: string(resp.TerminalReason),
	}, nil
}

// RequestDecision delegates to the pure decision suspension decision.
func (l *ResearchPhaseGateLogic) RequestDecision(_ ResearchPhaseGateCtrl, dom ResearchPhaseGateDomain, req RequestDecisionRequest) (ResearchPhaseGateDomain, DecisionRequestOutcome, RequestDecisionResponse, error) {
	outcome, resp := domain.ApplyRequestDecision(&dom, domain.RequestDecisionRequest{DecisionID: req.DecisionID})
	return dom, DecisionRequestOutcome(outcome), RequestDecisionResponse{Applied: resp.Applied}, nil
}

// ResumeFromDecision delegates to the pure decision resume decision.
func (l *ResearchPhaseGateLogic) ResumeFromDecision(_ ResearchPhaseGateCtrl, dom ResearchPhaseGateDomain, req ResumeFromDecisionRequest) (ResearchPhaseGateDomain, DecisionResumeOutcome, ResumeFromDecisionResponse, error) {
	outcome, resp := domain.ApplyResumeDecision(&dom, domain.ResumeFromDecisionRequest{DecisionEpoch: req.DecisionEpoch})
	return dom, DecisionResumeOutcome(outcome), ResumeFromDecisionResponse{
		Applied:       resp.Applied,
		DecisionEpoch: resp.DecisionEpoch,
	}, nil
}

// RequestPause delegates to the pure cooperative pause request decision.
func (l *ResearchPhaseGateLogic) RequestPause(_ ResearchPhaseGateCtrl, dom ResearchPhaseGateDomain, _ RequestPauseRequest) (ResearchPhaseGateDomain, PauseRequestOutcome, RequestPauseResponse, error) {
	outcome, resp := domain.ApplyRequestPause(&dom, domain.RequestPauseRequest{})
	return dom, PauseRequestOutcome(outcome), RequestPauseResponse{Applied: resp.Applied}, nil
}

// ResumeFromPause delegates to the pure cooperative pause resume decision.
func (l *ResearchPhaseGateLogic) ResumeFromPause(_ ResearchPhaseGateCtrl, dom ResearchPhaseGateDomain, _ ResumeFromPauseRequest) (ResearchPhaseGateDomain, PauseResumeOutcome, ResumeFromPauseResponse, error) {
	outcome, resp := domain.ApplyResumePause(&dom, domain.ResumeFromPauseRequest{})
	return dom, PauseResumeOutcome(outcome), ResumeFromPauseResponse{
		Applied: resp.Applied,
		Phase:   string(resp.Phase),
	}, nil
}

// Cancel delegates to the pure preemptive cancel decision.
func (l *ResearchPhaseGateLogic) Cancel(_ ResearchPhaseGateCtrl, dom ResearchPhaseGateDomain, _ CancelRequest) (ResearchPhaseGateDomain, CancelOutcome, CancelResponse, error) {
	outcome, resp := domain.ApplyCancel(&dom, domain.CancelRequest{})
	return dom, CancelOutcome(outcome), CancelResponse{Applied: resp.Applied}, nil
}
