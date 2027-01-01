// Package actors holds the model-driven actor specifications consumed by
// tools/specgen. This file is the single source of truth for
// internal/phasegate/gen and verification/tla/generated/ResearchPhaseGate.
package actors

import "github.com/lonegunmanb/sofa/nib/actorspec"

//sofa:actor name=ResearchPhaseGate type=ResearchPhaseGateActor package=phasegate domain_type=ResearchPhaseGateDomain runtime=memory
//tla:model_set PhaseModes = {FULL, COLLECTION_ONLY, RESEARCH_ONLY}
//tla:model_set Verdicts = {sufficient, needs_more, pass, revise, ALL_DOWNGRADED, HAS_BLOCKER, TRIAGE_FAIL_OPEN}
//tla:bound MaxCollectionRounds = 2
//tla:bound MaxFinalQCRounds = 2
//tla:bound MaxUnreviewedCount = 2
//tla:bound MaxDecisionEpoch = 2
//tla:bound MaxSuspendedUnreviewedCount = 2
//tla:bound MaxProofCollectionHorizon = 2
//tla:bound MaxProofFinalQCHorizon = 2
//tla:bound MaxProofBatchHorizon = 2
//tla:bound MaxProofDecisionHorizon = 2
//tla:bound MaxProofResumedEpoch = 2

// ResearchPhaseGateCtrl is the finite control projection of one research unit.
type ResearchPhaseGateCtrl struct {
	Phase                      string `tla:"kind=Scalar, values={IDLE,COLLECTION,COLLECTION_QC,RESEARCH,FINAL_QC,REVISE_TRIAGE,WAITING_DECISION,PAUSED,COMPLETE,FAILED}, desc=Lifecycle phase" json:"phase,omitempty"`
	PhaseMode                  string `tla:"kind=Scalar, values={FULL,COLLECTION_ONLY,RESEARCH_ONLY}, desc=Configured phase mode" json:"phase_mode,omitempty"`
	TerminalPhase              string `tla:"kind=Scalar, values={NONE,COMPLETE,FAILED}, desc=Sticky terminal witness" json:"terminal_phase,omitempty"`
	TerminalReason             string `tla:"kind=Scalar, values={NONE,FINAL_QC_BUDGET_EXHAUSTED,CANCELLED}, desc=Reason a terminal state was entered" json:"terminal_reason,omitempty"`
	FinalQCEnabled             bool   `tla:"kind=Scalar, desc=Whether Final QC is enabled" json:"final_qc_enabled,omitempty"`
	ReviseTriageEnabled        bool   `tla:"kind=Scalar, desc=Whether revise triage is enabled" json:"revise_triage_enabled,omitempty"`
	CheckpointPending          bool   `tla:"kind=Scalar, desc=Whether the collection batch lock is held" json:"checkpoint_pending,omitempty"`
	PausePending               bool   `tla:"kind=Scalar, desc=Whether a cooperative pause was requested" json:"pause_pending,omitempty"`
	SuspendedFromPhase         string `tla:"kind=Scalar, values={NONE,COLLECTION,RESEARCH}, desc=Phase suspended by a decision request" json:"suspended_from_phase,omitempty"`
	PausedNextPhase            string `tla:"kind=Scalar, values={NONE,COLLECTION,COLLECTION_QC,RESEARCH,FINAL_QC}, desc=Phase restored by pause resume" json:"paused_next_phase,omitempty"`
	CollectionRounds           int    `tla:"kind=Scalar, desc=Collection QC rounds consumed" json:"collection_rounds,omitempty"`
	FinalQCRounds              int    `tla:"kind=Scalar, desc=Final QC rounds consumed" json:"final_qc_rounds,omitempty"`
	UnreviewedCount            int    `tla:"kind=Scalar, desc=Evidence items registered since the last checkpoint" json:"unreviewed_count,omitempty"`
	SuspendedUnreviewedCount   int    `tla:"kind=Scalar, desc=Collection items preserved while a decision is pending" json:"suspended_unreviewed_count,omitempty"`
	SuspendedCheckpointPending bool   `tla:"kind=Scalar, desc=Checkpoint lock preserved while a decision is pending" json:"suspended_checkpoint_pending,omitempty"`
	DecisionEpoch              int    `tla:"kind=Scalar, desc=Monotonic decision resume epoch" json:"decision_epoch,omitempty"`
	UnresolvedCollectionGaps   bool   `tla:"kind=Scalar, desc=Whether Collection QC exhausted with unmet gaps" json:"unresolved_collection_gaps,omitempty"`
	ProofCollectionHorizon     int    `tla:"kind=Scalar, desc=Finite proof horizon for collection rounds" json:"proof_collection_horizon,omitempty"`
	ProofFinalQCHorizon        int    `tla:"kind=Scalar, desc=Finite proof horizon for final QC rounds" json:"proof_final_qc_horizon,omitempty"`
	ProofBatchHorizon          int    `tla:"kind=Scalar, desc=Finite proof horizon for collection batch size" json:"proof_batch_horizon,omitempty"`
	ProofDecisionHorizon       int    `tla:"kind=Scalar, desc=Finite proof horizon for decision epochs" json:"proof_decision_horizon,omitempty"`
	ProofResumedEpoch          int    `tla:"kind=Scalar, desc=Finite proof witness for the last resumed decision epoch" json:"proof_resumed_epoch,omitempty"`
}

// StartRequest carries the one-shot run configuration.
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

// StartOutcome is the one-shot start verdict enum.
type StartOutcome string

const (
	StartCollectionFull StartOutcome = "collection_full"
	StartCollectionOnly StartOutcome = "collection_only"
	StartResearchOnly   StartOutcome = "research_only"
	StartRejected       StartOutcome = "rejected"
)

// EvidenceOutcome is the evidence registration verdict enum.
type EvidenceOutcome string

const (
	EvidenceAccepted          EvidenceOutcome = "accepted"
	EvidenceCheckpointPending EvidenceOutcome = "checkpoint_pending"
	EvidenceRejected          EvidenceOutcome = "rejected"
)

// CheckpointOutcome is the collection checkpoint verdict enum.
type CheckpointOutcome string

const (
	CheckpointAccepted CheckpointOutcome = "accepted"
	CheckpointRejected CheckpointOutcome = "rejected"
)

// CompleteCollectionOutcome is the collection completion verdict enum.
type CompleteCollectionOutcome string

const (
	CollectionCompleted        CompleteCollectionOutcome = "completed"
	CollectionCompleteRejected CompleteCollectionOutcome = "rejected"
)

// CollectionQCOutcome is the Collection QC verdict enum.
type CollectionQCOutcome string

const (
	CollectionQCSufficientResearch CollectionQCOutcome = "sufficient_research"
	CollectionQCSufficientComplete CollectionQCOutcome = "sufficient_complete"
	CollectionQCRetry              CollectionQCOutcome = "retry_collection"
	CollectionQCExhaustedResearch  CollectionQCOutcome = "exhausted_research"
	CollectionQCExhaustedComplete  CollectionQCOutcome = "exhausted_complete"
	CollectionQCRejected           CollectionQCOutcome = "rejected"
)

// CompleteResearchOutcome is the research completion verdict enum.
type CompleteResearchOutcome string

const (
	ResearchNeedsFinalQC     CompleteResearchOutcome = "needs_final_qc"
	ResearchComplete         CompleteResearchOutcome = "complete"
	ResearchCompleteRejected CompleteResearchOutcome = "rejected"
)

// FinalQCOutcome is the Final QC verdict enum.
type FinalQCOutcome string

const (
	FinalQCPass            FinalQCOutcome = "pass"
	FinalQCTriage          FinalQCOutcome = "triage"
	FinalQCRetryResearch   FinalQCOutcome = "retry_research"
	FinalQCBudgetExhausted FinalQCOutcome = "budget_exhausted"
	FinalQCRejected        FinalQCOutcome = "rejected"
)

// TriageOutcome is the revise_triage verdict enum.
type TriageOutcome string

const (
	TriageAllDowngraded   TriageOutcome = "all_downgraded"
	TriageNeedsRepair     TriageOutcome = "needs_repair"
	TriageBudgetExhausted TriageOutcome = "budget_exhausted"
	TriageRejected        TriageOutcome = "rejected"
)

// DecisionRequestOutcome is the decision suspension verdict enum.
type DecisionRequestOutcome string

const (
	DecisionRequested       DecisionRequestOutcome = "requested"
	DecisionRequestRejected DecisionRequestOutcome = "rejected"
)

// DecisionResumeOutcome is the decision resume verdict enum.
type DecisionResumeOutcome string

const (
	DecisionResumed        DecisionResumeOutcome = "resumed"
	DecisionResumeRejected DecisionResumeOutcome = "rejected"
)

// PauseRequestOutcome is the cooperative pause request verdict enum.
type PauseRequestOutcome string

const (
	PauseRequested PauseRequestOutcome = "requested"
	PauseRejected  PauseRequestOutcome = "rejected"
)

// PauseResumeOutcome is the cooperative pause resume verdict enum.
type PauseResumeOutcome string

const (
	PauseResumed        PauseResumeOutcome = "resumed"
	PauseResumeRejected PauseResumeOutcome = "rejected"
)

// CancelOutcome is the preemptive cancel verdict enum.
type CancelOutcome string

const (
	Cancelled      CancelOutcome = "cancelled"
	CancelRejected CancelOutcome = "rejected"
)

// ResearchPhaseGateDomain is the pure decision surface of the phase gate.
type ResearchPhaseGateDomain interface {
	actorspec.Domain
	Start(req StartRequest) StartOutcome
	RegisterEvidence(req RegisterEvidenceRequest) EvidenceOutcome
	AcceptCollectionCheckpoint(req AcceptCollectionCheckpointRequest) CheckpointOutcome
	CompleteCollection(req CompleteCollectionRequest) CompleteCollectionOutcome
	SubmitCollectionQC(req CollectionQCRequest) CollectionQCOutcome
	CompleteResearch(req CompleteResearchRequest) CompleteResearchOutcome
	SubmitFinalQC(req FinalQCRequest) FinalQCOutcome
	SubmitTriage(req ReviseTriageRequest) TriageOutcome
	RequestDecision(req RequestDecisionRequest) DecisionRequestOutcome
	ResumeFromDecision(req ResumeFromDecisionRequest) DecisionResumeOutcome
	RequestPause(req RequestPauseRequest) PauseRequestOutcome
	ResumeFromPause(req ResumeFromPauseRequest) PauseResumeOutcome
	Cancel(req CancelRequest) CancelOutcome
}

//sofa:rpc method=Start req=StartRequest resp=StartResponse
func OnStart(s *actorspec.Ctx, ctrl *ResearchPhaseGateCtrl, dom ResearchPhaseGateDomain, req StartRequest) StartResponse {
	s.Require(ctrl.Phase == "IDLE" && ctrl.TerminalPhase == "NONE")
	outcome := actorspec.Eval[StartOutcome](dom.Start(req))
	switch outcome {
	case StartCollectionFull:
		s.BranchRequire(req.PhaseMode == "FULL")
		ctrl.Phase = "COLLECTION"
		ctrl.PhaseMode = req.PhaseMode
		ctrl.FinalQCEnabled = req.FinalQCEnabled
		ctrl.ReviseTriageEnabled = req.ReviseTriageEnabled
		ctrl.ProofCollectionHorizon = 2147483647
		ctrl.ProofFinalQCHorizon = 2147483647
		ctrl.ProofBatchHorizon = 2147483647
		ctrl.ProofDecisionHorizon = 2147483647
	case StartCollectionOnly:
		s.BranchRequire(req.PhaseMode == "COLLECTION_ONLY")
		ctrl.Phase = "COLLECTION"
		ctrl.PhaseMode = req.PhaseMode
		ctrl.FinalQCEnabled = req.FinalQCEnabled
		ctrl.ReviseTriageEnabled = req.ReviseTriageEnabled
		ctrl.ProofCollectionHorizon = 2147483647
		ctrl.ProofFinalQCHorizon = 2147483647
		ctrl.ProofBatchHorizon = 2147483647
		ctrl.ProofDecisionHorizon = 2147483647
	case StartResearchOnly:
		s.BranchRequire(req.PhaseMode == "RESEARCH_ONLY")
		ctrl.Phase = "RESEARCH"
		ctrl.PhaseMode = req.PhaseMode
		ctrl.FinalQCEnabled = req.FinalQCEnabled
		ctrl.ReviseTriageEnabled = req.ReviseTriageEnabled
		ctrl.ProofCollectionHorizon = 2147483647
		ctrl.ProofFinalQCHorizon = 2147483647
		ctrl.ProofBatchHorizon = 2147483647
		ctrl.ProofDecisionHorizon = 2147483647
	case StartRejected:
	}
	return actorspec.DomainResp[StartResponse]()
}

//sofa:rpc method=RegisterEvidence req=RegisterEvidenceRequest resp=RegisterEvidenceResponse
func OnRegisterEvidence(s *actorspec.Ctx, ctrl *ResearchPhaseGateCtrl, dom ResearchPhaseGateDomain, req RegisterEvidenceRequest) RegisterEvidenceResponse {
	s.Require(ctrl.Phase == "COLLECTION" && !ctrl.CheckpointPending)
	outcome := actorspec.Eval[EvidenceOutcome](dom.RegisterEvidence(req))
	switch outcome {
	case EvidenceAccepted:
		s.BranchRequire(ctrl.Phase == "COLLECTION" && !ctrl.CheckpointPending &&
			((ctrl.UnreviewedCount+1 < ctrl.ProofBatchHorizon) || ctrl.ProofBatchHorizon > 2))
		ctrl.UnreviewedCount = ctrl.UnreviewedCount + 1 //nolint:gocritic // specgen requires explicit additive assignment.
	case EvidenceCheckpointPending:
		s.BranchRequire(ctrl.Phase == "COLLECTION" && !ctrl.CheckpointPending &&
			((ctrl.UnreviewedCount+1 >= ctrl.ProofBatchHorizon) || ctrl.ProofBatchHorizon > 2))
		ctrl.UnreviewedCount = ctrl.UnreviewedCount + 1 //nolint:gocritic // specgen requires explicit additive assignment.
		ctrl.CheckpointPending = true
	case EvidenceRejected:
	}
	return actorspec.DomainResp[RegisterEvidenceResponse]()
}

//sofa:rpc method=AcceptCollectionCheckpoint req=AcceptCollectionCheckpointRequest resp=AcceptCollectionCheckpointResponse
func OnAcceptCollectionCheckpoint(s *actorspec.Ctx, ctrl *ResearchPhaseGateCtrl, dom ResearchPhaseGateDomain, req AcceptCollectionCheckpointRequest) AcceptCollectionCheckpointResponse {
	s.Require(ctrl.Phase == "COLLECTION" && ctrl.CheckpointPending)
	outcome := actorspec.Eval[CheckpointOutcome](dom.AcceptCollectionCheckpoint(req))
	switch outcome {
	case CheckpointAccepted:
		s.BranchRequire(ctrl.Phase == "COLLECTION" && ctrl.CheckpointPending)
		ctrl.UnreviewedCount = 0
		ctrl.CheckpointPending = false
		if ctrl.PausePending {
			ctrl.PausePending = false
			ctrl.PausedNextPhase = "COLLECTION"
			ctrl.Phase = "PAUSED"
		}
	case CheckpointRejected:
	}
	return actorspec.DomainResp[AcceptCollectionCheckpointResponse]()
}

//sofa:rpc method=CompleteCollection req=CompleteCollectionRequest resp=CompleteCollectionResponse
func OnCompleteCollection(s *actorspec.Ctx, ctrl *ResearchPhaseGateCtrl, dom ResearchPhaseGateDomain, req CompleteCollectionRequest) CompleteCollectionResponse {
	s.Require(ctrl.Phase == "COLLECTION" && !ctrl.CheckpointPending)
	outcome := actorspec.Eval[CompleteCollectionOutcome](dom.CompleteCollection(req))
	switch outcome {
	case CollectionCompleted:
		s.BranchRequire(ctrl.Phase == "COLLECTION" && !ctrl.CheckpointPending)
		ctrl.UnreviewedCount = 0
		ctrl.CheckpointPending = false
		if ctrl.PausePending {
			ctrl.PausePending = false
			ctrl.PausedNextPhase = "COLLECTION_QC"
			ctrl.Phase = "PAUSED"
		} else {
			ctrl.Phase = "COLLECTION_QC"
		}
	case CollectionCompleteRejected:
	}
	return actorspec.DomainResp[CompleteCollectionResponse]()
}

//sofa:rpc method=SubmitCollectionQC req=CollectionQCRequest resp=CollectionQCResponse
func OnSubmitCollectionQC(s *actorspec.Ctx, ctrl *ResearchPhaseGateCtrl, dom ResearchPhaseGateDomain, req CollectionQCRequest) CollectionQCResponse {
	s.Require(ctrl.Phase == "COLLECTION_QC" && ctrl.PhaseMode != "RESEARCH_ONLY")
	outcome := actorspec.Eval[CollectionQCOutcome](dom.SubmitCollectionQC(req))
	switch outcome {
	case CollectionQCSufficientResearch:
		s.BranchRequire(req.Verdict == "sufficient" && ctrl.PhaseMode == "FULL" &&
			((ctrl.CollectionRounds+1 <= ctrl.ProofCollectionHorizon) || ctrl.ProofCollectionHorizon > 2))
		ctrl.CollectionRounds = ctrl.CollectionRounds + 1 //nolint:gocritic // specgen requires explicit additive assignment.
		ctrl.UnreviewedCount = 0
		ctrl.CheckpointPending = false
		ctrl.UnresolvedCollectionGaps = false
		if ctrl.PausePending {
			ctrl.PausePending = false
			ctrl.PausedNextPhase = "RESEARCH"
			ctrl.Phase = "PAUSED"
		} else {
			ctrl.Phase = "RESEARCH"
		}
	case CollectionQCSufficientComplete:
		s.BranchRequire(req.Verdict == "sufficient" && ctrl.PhaseMode == "COLLECTION_ONLY" &&
			((ctrl.CollectionRounds+1 <= ctrl.ProofCollectionHorizon) || ctrl.ProofCollectionHorizon > 2))
		ctrl.CollectionRounds = ctrl.CollectionRounds + 1 //nolint:gocritic // specgen requires explicit additive assignment.
		ctrl.UnreviewedCount = 0
		ctrl.CheckpointPending = false
		ctrl.UnresolvedCollectionGaps = false
		ctrl.PausePending = false
		ctrl.SuspendedFromPhase = "NONE"
		ctrl.PausedNextPhase = "NONE"
		ctrl.SuspendedUnreviewedCount = 0
		ctrl.SuspendedCheckpointPending = false
		ctrl.TerminalReason = "NONE"
		ctrl.TerminalPhase = "COMPLETE"
		ctrl.Phase = "COMPLETE"
	case CollectionQCRetry:
		s.BranchRequire(req.Verdict == "needs_more" &&
			((ctrl.CollectionRounds+1 < ctrl.ProofCollectionHorizon) || ctrl.ProofCollectionHorizon > 2))
		ctrl.CollectionRounds = ctrl.CollectionRounds + 1 //nolint:gocritic // specgen requires explicit additive assignment.
		ctrl.UnreviewedCount = 0
		ctrl.CheckpointPending = false
		ctrl.UnresolvedCollectionGaps = false
		if ctrl.PausePending {
			ctrl.PausePending = false
			ctrl.PausedNextPhase = "COLLECTION"
			ctrl.Phase = "PAUSED"
		} else {
			ctrl.Phase = "COLLECTION"
		}
	case CollectionQCExhaustedResearch:
		s.BranchRequire(req.Verdict == "needs_more" && ctrl.PhaseMode == "FULL" &&
			((ctrl.CollectionRounds+1 >= ctrl.ProofCollectionHorizon) || ctrl.ProofCollectionHorizon > 2))
		ctrl.CollectionRounds = ctrl.CollectionRounds + 1 //nolint:gocritic // specgen requires explicit additive assignment.
		ctrl.UnreviewedCount = 0
		ctrl.CheckpointPending = false
		ctrl.UnresolvedCollectionGaps = true
		if ctrl.PausePending {
			ctrl.PausePending = false
			ctrl.PausedNextPhase = "RESEARCH"
			ctrl.Phase = "PAUSED"
		} else {
			ctrl.Phase = "RESEARCH"
		}
	case CollectionQCExhaustedComplete:
		s.BranchRequire(req.Verdict == "needs_more" && ctrl.PhaseMode == "COLLECTION_ONLY" &&
			((ctrl.CollectionRounds+1 >= ctrl.ProofCollectionHorizon) || ctrl.ProofCollectionHorizon > 2))
		ctrl.CollectionRounds = ctrl.CollectionRounds + 1 //nolint:gocritic // specgen requires explicit additive assignment.
		ctrl.UnreviewedCount = 0
		ctrl.CheckpointPending = false
		ctrl.UnresolvedCollectionGaps = true
		ctrl.PausePending = false
		ctrl.SuspendedFromPhase = "NONE"
		ctrl.PausedNextPhase = "NONE"
		ctrl.SuspendedUnreviewedCount = 0
		ctrl.SuspendedCheckpointPending = false
		ctrl.TerminalReason = "NONE"
		ctrl.TerminalPhase = "COMPLETE"
		ctrl.Phase = "COMPLETE"
	case CollectionQCRejected:
	}
	return actorspec.DomainResp[CollectionQCResponse]()
}

//sofa:rpc method=CompleteResearch req=CompleteResearchRequest resp=CompleteResearchResponse
func OnCompleteResearch(s *actorspec.Ctx, ctrl *ResearchPhaseGateCtrl, dom ResearchPhaseGateDomain, req CompleteResearchRequest) CompleteResearchResponse {
	s.Require(ctrl.Phase == "RESEARCH")
	outcome := actorspec.Eval[CompleteResearchOutcome](dom.CompleteResearch(req))
	switch outcome {
	case ResearchNeedsFinalQC:
		s.BranchRequire(ctrl.FinalQCEnabled)
		if ctrl.PausePending {
			ctrl.PausePending = false
			ctrl.PausedNextPhase = "FINAL_QC"
			ctrl.Phase = "PAUSED"
		} else {
			ctrl.Phase = "FINAL_QC"
		}
	case ResearchComplete:
		s.BranchRequire(!ctrl.FinalQCEnabled)
		ctrl.UnreviewedCount = 0
		ctrl.CheckpointPending = false
		ctrl.PausePending = false
		ctrl.SuspendedFromPhase = "NONE"
		ctrl.PausedNextPhase = "NONE"
		ctrl.SuspendedUnreviewedCount = 0
		ctrl.SuspendedCheckpointPending = false
		ctrl.TerminalReason = "NONE"
		ctrl.TerminalPhase = "COMPLETE"
		ctrl.Phase = "COMPLETE"
	case ResearchCompleteRejected:
	}
	return actorspec.DomainResp[CompleteResearchResponse]()
}

//sofa:rpc method=SubmitFinalQC req=FinalQCRequest resp=FinalQCResponse
func OnSubmitFinalQC(s *actorspec.Ctx, ctrl *ResearchPhaseGateCtrl, dom ResearchPhaseGateDomain, req FinalQCRequest) FinalQCResponse {
	s.Require(ctrl.Phase == "FINAL_QC" && ctrl.FinalQCEnabled &&
		((ctrl.FinalQCRounds < ctrl.ProofFinalQCHorizon) || ctrl.ProofFinalQCHorizon > 2))
	outcome := actorspec.Eval[FinalQCOutcome](dom.SubmitFinalQC(req))
	switch outcome {
	case FinalQCPass:
		s.BranchRequire(req.Verdict == "pass")
		ctrl.FinalQCRounds = ctrl.FinalQCRounds + 1 //nolint:gocritic // specgen requires explicit additive assignment.
		ctrl.UnreviewedCount = 0
		ctrl.CheckpointPending = false
		ctrl.PausePending = false
		ctrl.SuspendedFromPhase = "NONE"
		ctrl.PausedNextPhase = "NONE"
		ctrl.SuspendedUnreviewedCount = 0
		ctrl.SuspendedCheckpointPending = false
		ctrl.TerminalReason = "NONE"
		ctrl.TerminalPhase = "COMPLETE"
		ctrl.Phase = "COMPLETE"
	case FinalQCTriage:
		s.BranchRequire(req.Verdict == "revise" && ctrl.ReviseTriageEnabled)
		ctrl.FinalQCRounds = ctrl.FinalQCRounds + 1 //nolint:gocritic // specgen requires explicit additive assignment.
		ctrl.UnreviewedCount = 0
		ctrl.CheckpointPending = false
		ctrl.Phase = "REVISE_TRIAGE"
	case FinalQCRetryResearch:
		s.BranchRequire(req.Verdict == "revise" && !ctrl.ReviseTriageEnabled &&
			((ctrl.FinalQCRounds+1 < ctrl.ProofFinalQCHorizon) || ctrl.ProofFinalQCHorizon > 2))
		ctrl.FinalQCRounds = ctrl.FinalQCRounds + 1 //nolint:gocritic // specgen requires explicit additive assignment.
		ctrl.UnreviewedCount = 0
		ctrl.CheckpointPending = false
		if ctrl.PausePending {
			ctrl.PausePending = false
			ctrl.PausedNextPhase = "RESEARCH"
			ctrl.Phase = "PAUSED"
		} else {
			ctrl.Phase = "RESEARCH"
		}
	case FinalQCBudgetExhausted:
		s.BranchRequire(req.Verdict == "revise" && !ctrl.ReviseTriageEnabled &&
			((ctrl.FinalQCRounds+1 >= ctrl.ProofFinalQCHorizon) || ctrl.ProofFinalQCHorizon > 2))
		ctrl.FinalQCRounds = ctrl.FinalQCRounds + 1 //nolint:gocritic // specgen requires explicit additive assignment.
		ctrl.UnreviewedCount = 0
		ctrl.CheckpointPending = false
		ctrl.PausePending = false
		ctrl.SuspendedFromPhase = "NONE"
		ctrl.PausedNextPhase = "NONE"
		ctrl.SuspendedUnreviewedCount = 0
		ctrl.SuspendedCheckpointPending = false
		ctrl.TerminalReason = "FINAL_QC_BUDGET_EXHAUSTED"
		ctrl.TerminalPhase = "FAILED"
		ctrl.Phase = "FAILED"
	case FinalQCRejected:
	}
	return actorspec.DomainResp[FinalQCResponse]()
}

//sofa:rpc method=SubmitTriage req=ReviseTriageRequest resp=ReviseTriageResponse
func OnSubmitTriage(s *actorspec.Ctx, ctrl *ResearchPhaseGateCtrl, dom ResearchPhaseGateDomain, req ReviseTriageRequest) ReviseTriageResponse {
	s.Require(ctrl.Phase == "REVISE_TRIAGE" && ctrl.ReviseTriageEnabled && ctrl.FinalQCEnabled)
	outcome := actorspec.Eval[TriageOutcome](dom.SubmitTriage(req))
	switch outcome {
	case TriageAllDowngraded:
		s.BranchRequire(req.Verdict == "ALL_DOWNGRADED")
		ctrl.UnreviewedCount = 0
		ctrl.CheckpointPending = false
		ctrl.PausePending = false
		ctrl.SuspendedFromPhase = "NONE"
		ctrl.PausedNextPhase = "NONE"
		ctrl.SuspendedUnreviewedCount = 0
		ctrl.SuspendedCheckpointPending = false
		ctrl.TerminalReason = "NONE"
		ctrl.TerminalPhase = "COMPLETE"
		ctrl.Phase = "COMPLETE"
	case TriageNeedsRepair:
		s.BranchRequire((req.Verdict == "HAS_BLOCKER" || req.Verdict == "TRIAGE_FAIL_OPEN") &&
			((ctrl.FinalQCRounds < ctrl.ProofFinalQCHorizon) || ctrl.ProofFinalQCHorizon > 2))
		if ctrl.PausePending {
			ctrl.PausePending = false
			ctrl.PausedNextPhase = "RESEARCH"
			ctrl.Phase = "PAUSED"
		} else {
			ctrl.Phase = "RESEARCH"
		}
	case TriageBudgetExhausted:
		s.BranchRequire((req.Verdict == "HAS_BLOCKER" || req.Verdict == "TRIAGE_FAIL_OPEN") &&
			((ctrl.FinalQCRounds >= ctrl.ProofFinalQCHorizon) || ctrl.ProofFinalQCHorizon > 2))
		ctrl.UnreviewedCount = 0
		ctrl.CheckpointPending = false
		ctrl.PausePending = false
		ctrl.SuspendedFromPhase = "NONE"
		ctrl.PausedNextPhase = "NONE"
		ctrl.SuspendedUnreviewedCount = 0
		ctrl.SuspendedCheckpointPending = false
		ctrl.TerminalReason = "FINAL_QC_BUDGET_EXHAUSTED"
		ctrl.TerminalPhase = "FAILED"
		ctrl.Phase = "FAILED"
	case TriageRejected:
	}
	return actorspec.DomainResp[ReviseTriageResponse]()
}

//sofa:rpc method=RequestDecision req=RequestDecisionRequest resp=RequestDecisionResponse
func OnRequestDecision(s *actorspec.Ctx, ctrl *ResearchPhaseGateCtrl, dom ResearchPhaseGateDomain, req RequestDecisionRequest) RequestDecisionResponse {
	s.Require((ctrl.Phase == "COLLECTION" || ctrl.Phase == "RESEARCH") &&
		((ctrl.DecisionEpoch < ctrl.ProofDecisionHorizon) || ctrl.ProofDecisionHorizon > 2))
	outcome := actorspec.Eval[DecisionRequestOutcome](dom.RequestDecision(req))
	switch outcome {
	case DecisionRequested:
		s.BranchRequire(ctrl.Phase == "COLLECTION" || ctrl.Phase == "RESEARCH")
		if ctrl.Phase == "COLLECTION" {
			ctrl.SuspendedUnreviewedCount = ctrl.UnreviewedCount
			ctrl.SuspendedCheckpointPending = ctrl.CheckpointPending
			ctrl.UnreviewedCount = 0
			ctrl.CheckpointPending = false
		} else {
			ctrl.SuspendedUnreviewedCount = 0
			ctrl.SuspendedCheckpointPending = false
		}
		ctrl.SuspendedFromPhase = ctrl.Phase
		ctrl.Phase = "WAITING_DECISION"
	case DecisionRequestRejected:
	}
	return actorspec.DomainResp[RequestDecisionResponse]()
}

//sofa:rpc method=ResumeFromDecision req=ResumeFromDecisionRequest resp=ResumeFromDecisionResponse
func OnResumeFromDecision(s *actorspec.Ctx, ctrl *ResearchPhaseGateCtrl, dom ResearchPhaseGateDomain, req ResumeFromDecisionRequest) ResumeFromDecisionResponse {
	s.Require(ctrl.Phase == "WAITING_DECISION" && ctrl.SuspendedFromPhase != "NONE")
	outcome := actorspec.Eval[DecisionResumeOutcome](dom.ResumeFromDecision(req))
	switch outcome {
	case DecisionResumed:
		s.BranchRequire(req.DecisionEpoch == ctrl.DecisionEpoch)
		ctrl.DecisionEpoch = ctrl.DecisionEpoch + 1 //nolint:gocritic // specgen requires explicit additive assignment.
		ctrl.ProofResumedEpoch = req.DecisionEpoch
		ctrl.Phase = ctrl.SuspendedFromPhase
		if ctrl.SuspendedFromPhase == "COLLECTION" {
			ctrl.UnreviewedCount = ctrl.SuspendedUnreviewedCount
			ctrl.CheckpointPending = ctrl.SuspendedCheckpointPending
		}
		ctrl.SuspendedUnreviewedCount = 0
		ctrl.SuspendedCheckpointPending = false
		ctrl.SuspendedFromPhase = "NONE"
	case DecisionResumeRejected:
	}
	return actorspec.DomainResp[ResumeFromDecisionResponse]()
}

//sofa:rpc method=RequestPause req=RequestPauseRequest resp=RequestPauseResponse
func OnRequestPause(s *actorspec.Ctx, ctrl *ResearchPhaseGateCtrl, dom ResearchPhaseGateDomain, req RequestPauseRequest) RequestPauseResponse {
	s.Require(ctrl.Phase == "COLLECTION" || ctrl.Phase == "COLLECTION_QC" || ctrl.Phase == "RESEARCH" ||
		ctrl.Phase == "FINAL_QC" || ctrl.Phase == "REVISE_TRIAGE" || ctrl.Phase == "WAITING_DECISION" ||
		ctrl.Phase == "PAUSED")
	outcome := actorspec.Eval[PauseRequestOutcome](dom.RequestPause(req))
	switch outcome {
	case PauseRequested:
		if ctrl.Phase != "PAUSED" {
			ctrl.PausePending = true
		}
	case PauseRejected:
	}
	return actorspec.DomainResp[RequestPauseResponse]()
}

//sofa:rpc method=ResumeFromPause req=ResumeFromPauseRequest resp=ResumeFromPauseResponse
func OnResumeFromPause(s *actorspec.Ctx, ctrl *ResearchPhaseGateCtrl, dom ResearchPhaseGateDomain, req ResumeFromPauseRequest) ResumeFromPauseResponse {
	s.Require(ctrl.Phase == "PAUSED" && ctrl.PausedNextPhase != "NONE")
	outcome := actorspec.Eval[PauseResumeOutcome](dom.ResumeFromPause(req))
	switch outcome {
	case PauseResumed:
		s.BranchRequire(ctrl.Phase == "PAUSED" && ctrl.PausedNextPhase != "NONE")
		ctrl.Phase = ctrl.PausedNextPhase
		ctrl.PausedNextPhase = "NONE"
		ctrl.PausePending = false
	case PauseResumeRejected:
	}
	return actorspec.DomainResp[ResumeFromPauseResponse]()
}

//sofa:rpc method=Cancel req=CancelRequest resp=CancelResponse
func OnCancel(s *actorspec.Ctx, ctrl *ResearchPhaseGateCtrl, dom ResearchPhaseGateDomain, req CancelRequest) CancelResponse {
	s.Require(ctrl.TerminalPhase == "NONE" && ctrl.Phase != "COMPLETE" && ctrl.Phase != "FAILED")
	outcome := actorspec.Eval[CancelOutcome](dom.Cancel(req))
	switch outcome {
	case Cancelled:
		ctrl.UnreviewedCount = 0
		ctrl.CheckpointPending = false
		ctrl.PausePending = false
		ctrl.SuspendedFromPhase = "NONE"
		ctrl.PausedNextPhase = "NONE"
		ctrl.SuspendedUnreviewedCount = 0
		ctrl.SuspendedCheckpointPending = false
		ctrl.TerminalReason = "CANCELLED"
		ctrl.TerminalPhase = "FAILED"
		ctrl.Phase = "FAILED"
	case CancelRejected:
	}
	return actorspec.DomainResp[CancelResponse]()
}

// Inv_CheckpointPendingOnlyInCollection asserts the batch lock only survives in
// collection or a suspension that can resume into collection.
func Inv_CheckpointPendingOnlyInCollection(ctrl *ResearchPhaseGateCtrl) bool {
	return actorspec.Implies(ctrl.CheckpointPending,
		ctrl.Phase == "COLLECTION" || ctrl.Phase == "WAITING_DECISION" || ctrl.Phase == "PAUSED")
}

// Inv_CollectionBudgetRespected asserts the collection round budget stays
// within the finite proof horizon and RESEARCH_ONLY never consumes rounds.
func Inv_CollectionBudgetRespected(ctrl *ResearchPhaseGateCtrl) bool {
	return ctrl.CollectionRounds <= ctrl.ProofCollectionHorizon &&
		actorspec.Implies(ctrl.PhaseMode == "RESEARCH_ONLY", ctrl.CollectionRounds == 0)
}

// Inv_CollectionProofBudget asserts bounded Collection QC routing at the proof
// horizon: retries stay below the cap and exhaustion is recorded only at it.
func Inv_CollectionProofBudget(ctrl *ResearchPhaseGateCtrl) bool {
	return actorspec.Implies(
		ctrl.Phase == "COLLECTION" || ctrl.Phase == "COLLECTION_QC" ||
			(ctrl.Phase == "PAUSED" && (ctrl.PausedNextPhase == "COLLECTION" || ctrl.PausedNextPhase == "COLLECTION_QC")),
		ctrl.CollectionRounds < ctrl.ProofCollectionHorizon,
	) &&
		actorspec.Implies(
			ctrl.ProofCollectionHorizon == 2 && ctrl.UnresolvedCollectionGaps,
			ctrl.CollectionRounds == ctrl.ProofCollectionHorizon,
		)
}

// Inv_CollectionTransientsOnlyInCollection asserts live collection counters and
// the batch lock are cleared whenever the unit leaves COLLECTION.
func Inv_CollectionTransientsOnlyInCollection(ctrl *ResearchPhaseGateCtrl) bool {
	return actorspec.Implies(ctrl.Phase != "COLLECTION",
		ctrl.UnreviewedCount == 0 && !ctrl.CheckpointPending)
}

// Inv_FinalQCBudgetRespected asserts the Final QC round budget stays within
// the finite proof horizon and disabled Final QC never consumes rounds.
func Inv_FinalQCBudgetRespected(ctrl *ResearchPhaseGateCtrl) bool {
	return ctrl.FinalQCRounds <= ctrl.ProofFinalQCHorizon &&
		actorspec.Implies(!ctrl.FinalQCEnabled, ctrl.FinalQCRounds == 0)
}

// Inv_FinalQCProofBudget asserts bounded Final QC retry and triage routing at
// the proof horizon and that budget exhaustion is terminal only at the cap.
func Inv_FinalQCProofBudget(ctrl *ResearchPhaseGateCtrl) bool {
	return actorspec.Implies(
		ctrl.Phase == "RESEARCH" || ctrl.Phase == "FINAL_QC" ||
			(ctrl.Phase == "PAUSED" && (ctrl.PausedNextPhase == "RESEARCH" || ctrl.PausedNextPhase == "FINAL_QC")),
		ctrl.FinalQCRounds < ctrl.ProofFinalQCHorizon,
	) &&
		actorspec.Implies(
			ctrl.ProofFinalQCHorizon == 2 && ctrl.TerminalReason == "FINAL_QC_BUDGET_EXHAUSTED",
			ctrl.FinalQCRounds == ctrl.ProofFinalQCHorizon,
		)
}

// Inv_BatchCheckpointAtProofBoundary asserts the modeled batch of two locks
// collection exactly at the boundary and clears the lock with the count.
func Inv_BatchCheckpointAtProofBoundary(ctrl *ResearchPhaseGateCtrl) bool {
	return actorspec.Implies(ctrl.ProofBatchHorizon == 2,
		ctrl.UnreviewedCount <= ctrl.ProofBatchHorizon &&
			(ctrl.CheckpointPending == (ctrl.UnreviewedCount == ctrl.ProofBatchHorizon)))
}

// Inv_WaitingDecisionBelowProofHorizon asserts the finite decision horizon
// stops minting new decisions so a saturated epoch cannot resume another.
func Inv_WaitingDecisionBelowProofHorizon(ctrl *ResearchPhaseGateCtrl) bool {
	return actorspec.Implies(ctrl.Phase == "WAITING_DECISION",
		ctrl.DecisionEpoch < ctrl.ProofDecisionHorizon)
}

// Inv_DecisionEpochProgress asserts every accepted resume advanced the epoch
// from the resumed value, so a completed epoch cannot resume the next decision
// and saturation cannot reuse an epoch.
func Inv_DecisionEpochProgress(ctrl *ResearchPhaseGateCtrl) bool {
	return ctrl.DecisionEpoch == 0 || ctrl.ProofResumedEpoch+1 == ctrl.DecisionEpoch
}

// Inv_TerminalImmutable asserts a terminal witness is sticky and leaves no
// transient suspension state behind.
func Inv_TerminalImmutable(ctrl *ResearchPhaseGateCtrl) bool {
	return actorspec.Implies(ctrl.TerminalPhase != "NONE",
		ctrl.Phase == ctrl.TerminalPhase && !ctrl.PausePending &&
			ctrl.SuspendedFromPhase == "NONE" && ctrl.PausedNextPhase == "NONE")
}

// Inv_TerminalReasonHygiene asserts terminal reasons match terminal outcomes.
func Inv_TerminalReasonHygiene(ctrl *ResearchPhaseGateCtrl) bool {
	return actorspec.Implies(ctrl.TerminalPhase == "COMPLETE", ctrl.TerminalReason == "NONE") &&
		actorspec.Implies(ctrl.TerminalPhase == "FAILED", ctrl.TerminalReason != "NONE") &&
		actorspec.Implies(ctrl.TerminalPhase == "NONE", ctrl.TerminalReason == "NONE")
}

// Inv_TriageOnlyFromFinalQC asserts revise_triage is only reachable from an
// enabled Final QC round.
func Inv_TriageOnlyFromFinalQC(ctrl *ResearchPhaseGateCtrl) bool {
	return actorspec.Implies(ctrl.Phase == "REVISE_TRIAGE",
		ctrl.ReviseTriageEnabled && ctrl.FinalQCEnabled && ctrl.FinalQCRounds >= 1)
}

// Inv_SuspensionHygiene asserts suspension witnesses always match the phase.
func Inv_SuspensionHygiene(ctrl *ResearchPhaseGateCtrl) bool {
	return (ctrl.Phase == "WAITING_DECISION") == (ctrl.SuspendedFromPhase != "NONE") &&
		(ctrl.Phase == "PAUSED") == (ctrl.PausedNextPhase != "NONE")
}
