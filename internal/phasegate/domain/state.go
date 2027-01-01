// Package domain implements the deterministic four-phase ResearchPhaseGate
// state machine without persistence, transport, or runtime dependencies.
package domain

// PhaseMode selects which research phases are active for one unit.
type PhaseMode string

const (
	PhaseModeFull           PhaseMode = "FULL"
	PhaseModeCollectionOnly PhaseMode = "COLLECTION_ONLY"
	PhaseModeResearchOnly   PhaseMode = "RESEARCH_ONLY"
)

// Phase is the externally visible lifecycle phase.
type Phase string

const (
	PhaseNone            Phase = "NONE"
	PhaseIdle            Phase = "IDLE"
	PhaseCollection      Phase = "COLLECTION"
	PhaseCollectionQC    Phase = "COLLECTION_QC"
	PhaseResearch        Phase = "RESEARCH"
	PhaseFinalQC         Phase = "FINAL_QC"
	PhaseReviseTriage    Phase = "REVISE_TRIAGE"
	PhaseWaitingDecision Phase = "WAITING_DECISION"
	PhasePaused          Phase = "PAUSED"
	PhaseComplete        Phase = "COMPLETE"
	PhaseFailed          Phase = "FAILED"
)

// TerminalPhase records the sticky terminal outcome.
type TerminalPhase string

const (
	TerminalPhaseNone     TerminalPhase = "NONE"
	TerminalPhaseComplete TerminalPhase = "COMPLETE"
	TerminalPhaseFailed   TerminalPhase = "FAILED"
)

// TerminalReason records why a failed terminal state was entered.
type TerminalReason string

const (
	TerminalReasonNone                   TerminalReason = "NONE"
	TerminalReasonFinalQCBudgetExhausted TerminalReason = "FINAL_QC_BUDGET_EXHAUSTED"
	TerminalReasonCancelled              TerminalReason = "CANCELLED"
)

// CollectionQCVerdict is the Collection QC submission verdict.
type CollectionQCVerdict string

const (
	CollectionQCVerdictSufficient CollectionQCVerdict = "sufficient"
	CollectionQCVerdictNeedsMore  CollectionQCVerdict = "needs_more"
)

// FinalQCVerdict is the Final QC submission verdict.
type FinalQCVerdict string

const (
	FinalQCVerdictPass   FinalQCVerdict = "pass"
	FinalQCVerdictRevise FinalQCVerdict = "revise"
)

// TriageVerdict is the revise_triage submission verdict.
type TriageVerdict string

const (
	TriageVerdictAllDowngraded TriageVerdict = "ALL_DOWNGRADED"
	TriageVerdictHasBlocker    TriageVerdict = "HAS_BLOCKER"
	TriageVerdictFailOpen      TriageVerdict = "TRIAGE_FAIL_OPEN"
)

// Config contains run-scoped limits. It is stored in State and excluded from
// the generated finite control projection so limits never expand the TLA model.
type Config struct {
	MaxCollectionRounds int
	MaxFinalQCRounds    int
	BatchSize           int
	PhaseMode           PhaseMode
	FinalQCEnabled      bool
	ReviseTriageEnabled bool
}

// DefaultConfig returns the production defaults for a research unit.
func DefaultConfig() Config {
	return Config{
		MaxCollectionRounds: 2,
		MaxFinalQCRounds:    2,
		BatchSize:           10,
		PhaseMode:           PhaseModeFull,
		FinalQCEnabled:      true,
		ReviseTriageEnabled: false,
	}
}

// State is the complete persisted domain state. Its lifecycle fields mirror
// the generated control projection so both snapshots remain parity-checked.
type State struct {
	Config                     Config
	Phase                      Phase
	PhaseMode                  PhaseMode
	TerminalPhase              TerminalPhase
	FinalQCEnabled             bool
	ReviseTriageEnabled        bool
	CheckpointPending          bool
	PausePending               bool
	SuspendedFromPhase         Phase
	PausedNextPhase            Phase
	CollectionRounds           int
	FinalQCRounds              int
	UnreviewedCount            int
	SuspendedUnreviewedCount   int
	DecisionEpoch              int
	TerminalReason             TerminalReason
	UnresolvedCollectionGaps   bool
	SuspendedCheckpointPending bool
}

// StartRequest carries the one-shot run configuration.
type StartRequest struct {
	MaxCollectionRounds int
	MaxFinalQCRounds    int
	BatchSize           int
	PhaseMode           PhaseMode
	FinalQCEnabled      bool
	ReviseTriageEnabled bool
}

type StartResponse struct {
	Applied        bool
	Phase          Phase
	TerminalPhase  TerminalPhase
	TerminalReason TerminalReason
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
	Verdict CollectionQCVerdict
}

type CollectionQCResponse struct {
	Applied                  bool
	Phase                    Phase
	CollectionRounds         int
	UnresolvedCollectionGaps bool
}

type CompleteResearchRequest struct{}

type CompleteResearchResponse struct {
	Applied bool
}

type FinalQCRequest struct {
	Verdict FinalQCVerdict
}

type FinalQCResponse struct {
	Applied        bool
	Phase          Phase
	FinalQCRounds  int
	TerminalReason TerminalReason
}

type ReviseTriageRequest struct {
	Verdict TriageVerdict
}

type ReviseTriageResponse struct {
	Applied        bool
	Phase          Phase
	TerminalReason TerminalReason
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
	Phase   Phase
}

type CancelRequest struct{}

type CancelResponse struct {
	Applied bool
}

type StartOutcome string

const (
	StartCollectionFull StartOutcome = "collection_full"
	StartCollectionOnly StartOutcome = "collection_only"
	StartResearchOnly   StartOutcome = "research_only"
	StartRejected       StartOutcome = "rejected"
)

type EvidenceOutcome string

const (
	EvidenceAccepted          EvidenceOutcome = "accepted"
	EvidenceCheckpointPending EvidenceOutcome = "checkpoint_pending"
	EvidenceRejected          EvidenceOutcome = "rejected"
)

type CheckpointOutcome string

const (
	CheckpointAccepted CheckpointOutcome = "accepted"
	CheckpointRejected CheckpointOutcome = "rejected"
)

type CompleteCollectionOutcome string

const (
	CollectionCompleted        CompleteCollectionOutcome = "completed"
	CollectionCompleteRejected CompleteCollectionOutcome = "rejected"
)

type CollectionQCOutcome string

const (
	CollectionQCSufficientResearch CollectionQCOutcome = "sufficient_research"
	CollectionQCSufficientComplete CollectionQCOutcome = "sufficient_complete"
	CollectionQCRetry              CollectionQCOutcome = "retry_collection"
	CollectionQCExhaustedResearch  CollectionQCOutcome = "exhausted_research"
	CollectionQCExhaustedComplete  CollectionQCOutcome = "exhausted_complete"
	CollectionQCRejected           CollectionQCOutcome = "rejected"
)

type CompleteResearchOutcome string

const (
	ResearchNeedsFinalQC     CompleteResearchOutcome = "needs_final_qc"
	ResearchComplete         CompleteResearchOutcome = "complete"
	ResearchCompleteRejected CompleteResearchOutcome = "rejected"
)

type FinalQCOutcome string

const (
	FinalQCPass            FinalQCOutcome = "pass"
	FinalQCTriage          FinalQCOutcome = "triage"
	FinalQCRetryResearch   FinalQCOutcome = "retry_research"
	FinalQCBudgetExhausted FinalQCOutcome = "budget_exhausted"
	FinalQCRejected        FinalQCOutcome = "rejected"
)

type TriageOutcome string

const (
	TriageAllDowngraded   TriageOutcome = "all_downgraded"
	TriageNeedsRepair     TriageOutcome = "needs_repair"
	TriageBudgetExhausted TriageOutcome = "budget_exhausted"
	TriageRejected        TriageOutcome = "rejected"
)

type DecisionRequestOutcome string

const (
	DecisionRequested       DecisionRequestOutcome = "requested"
	DecisionRequestRejected DecisionRequestOutcome = "rejected"
)

type DecisionResumeOutcome string

const (
	DecisionResumed        DecisionResumeOutcome = "resumed"
	DecisionResumeRejected DecisionResumeOutcome = "rejected"
)

type PauseRequestOutcome string

const (
	PauseRequested PauseRequestOutcome = "requested"
	PauseRejected  PauseRequestOutcome = "rejected"
)

type PauseResumeOutcome string

const (
	PauseResumed        PauseResumeOutcome = "resumed"
	PauseResumeRejected PauseResumeOutcome = "rejected"
)

type CancelOutcome string

const (
	Cancelled      CancelOutcome = "cancelled"
	CancelRejected CancelOutcome = "rejected"
)

func phaseOrDefault(phase Phase) Phase {
	if phase == "" {
		return PhaseIdle
	}
	return phase
}

func terminalPhaseOrDefault(phase TerminalPhase) TerminalPhase {
	if phase == "" {
		return TerminalPhaseNone
	}
	return phase
}

func isTerminal(state *State) bool {
	phase := phaseOrDefault(state.Phase)
	return phase == PhaseComplete || phase == PhaseFailed ||
		terminalPhaseOrDefault(state.TerminalPhase) != TerminalPhaseNone
}

// ValidConfig reports whether cfg satisfies Start's run-limit and phase-mode
// validation rules.
func ValidConfig(cfg Config) bool {
	if cfg.MaxCollectionRounds <= 0 || cfg.MaxFinalQCRounds <= 0 || cfg.BatchSize <= 0 {
		return false
	}
	return cfg.PhaseMode == PhaseModeFull || cfg.PhaseMode == PhaseModeCollectionOnly || cfg.PhaseMode == PhaseModeResearchOnly
}

func clearCollectionTransients(state *State) {
	state.UnreviewedCount = 0
	state.CheckpointPending = false
}

func clearSuspendedCollectionBatch(state *State) {
	state.SuspendedUnreviewedCount = 0
	state.SuspendedCheckpointPending = false
}

func enterHandoffPhase(state *State, target Phase) {
	if state.PausePending {
		state.PausePending = false
		state.PausedNextPhase = target
		state.Phase = PhasePaused
		return
	}
	state.Phase = target
}

func enterTerminal(state *State, terminal TerminalPhase, reason TerminalReason) {
	clearCollectionTransients(state)
	clearSuspendedCollectionBatch(state)
	state.PausePending = false
	state.SuspendedFromPhase = PhaseNone
	state.PausedNextPhase = PhaseNone
	state.TerminalPhase = terminal
	state.TerminalReason = reason
	state.Phase = Phase(terminal)
}

// ApplyStart validates configuration once and enters the first business phase.
func ApplyStart(state *State, req StartRequest) (StartOutcome, StartResponse) {
	cfg := Config(req)
	if phaseOrDefault(state.Phase) != PhaseIdle || terminalPhaseOrDefault(state.TerminalPhase) != TerminalPhaseNone || !ValidConfig(cfg) {
		return StartRejected, StartResponse{Applied: false, Phase: state.Phase, TerminalPhase: state.TerminalPhase, TerminalReason: state.TerminalReason}
	}
	state.Config = cfg
	state.PhaseMode = cfg.PhaseMode
	state.TerminalPhase = TerminalPhaseNone
	state.TerminalReason = TerminalReasonNone
	state.FinalQCEnabled = cfg.FinalQCEnabled
	state.ReviseTriageEnabled = cfg.ReviseTriageEnabled
	state.CheckpointPending = false
	state.PausePending = false
	state.SuspendedFromPhase = PhaseNone
	state.PausedNextPhase = PhaseNone
	state.CollectionRounds = 0
	state.FinalQCRounds = 0
	state.UnreviewedCount = 0
	state.SuspendedUnreviewedCount = 0
	state.DecisionEpoch = 0
	state.UnresolvedCollectionGaps = false
	state.SuspendedCheckpointPending = false

	outcome := StartCollectionFull
	state.Phase = PhaseCollection
	switch cfg.PhaseMode {
	case PhaseModeCollectionOnly:
		outcome = StartCollectionOnly
	case PhaseModeResearchOnly:
		outcome = StartResearchOnly
		state.Phase = PhaseResearch
	}
	return outcome, StartResponse{Applied: true, Phase: state.Phase, TerminalPhase: state.TerminalPhase, TerminalReason: state.TerminalReason}
}

// ApplyRegisterEvidence increments the unreviewed batch and locks collection at
// the configured batch boundary.
func ApplyRegisterEvidence(state *State, req RegisterEvidenceRequest) (EvidenceOutcome, RegisterEvidenceResponse) {
	_ = req
	if isTerminal(state) || phaseOrDefault(state.Phase) != PhaseCollection || state.CheckpointPending || state.UnreviewedCount >= state.Config.BatchSize {
		return EvidenceRejected, RegisterEvidenceResponse{Accepted: false, UnreviewedCount: state.UnreviewedCount, CheckpointPending: state.CheckpointPending}
	}
	state.UnreviewedCount++
	if state.UnreviewedCount >= state.Config.BatchSize {
		state.CheckpointPending = true
		return EvidenceCheckpointPending, RegisterEvidenceResponse{Accepted: true, UnreviewedCount: state.UnreviewedCount, CheckpointPending: true}
	}
	return EvidenceAccepted, RegisterEvidenceResponse{Accepted: true, UnreviewedCount: state.UnreviewedCount, CheckpointPending: false}
}

// ApplyAcceptCheckpoint releases the batch lock and serves as a cooperative
// pause handoff when PausePending was requested.
func ApplyAcceptCheckpoint(state *State, req AcceptCollectionCheckpointRequest) (CheckpointOutcome, AcceptCollectionCheckpointResponse) {
	_ = req
	if isTerminal(state) || phaseOrDefault(state.Phase) != PhaseCollection || !state.CheckpointPending {
		return CheckpointRejected, AcceptCollectionCheckpointResponse{Applied: false}
	}
	clearCollectionTransients(state)
	if state.PausePending {
		state.PausePending = false
		state.PausedNextPhase = PhaseCollection
		state.Phase = PhasePaused
	}
	return CheckpointAccepted, AcceptCollectionCheckpointResponse{Applied: true}
}

// ApplyCompleteCollection closes the collection phase and hands off to
// Collection QC.
func ApplyCompleteCollection(state *State, req CompleteCollectionRequest) (CompleteCollectionOutcome, CompleteCollectionResponse) {
	_ = req
	if isTerminal(state) || phaseOrDefault(state.Phase) != PhaseCollection || state.CheckpointPending {
		return CollectionCompleteRejected, CompleteCollectionResponse{Applied: false}
	}
	clearCollectionTransients(state)
	enterHandoffPhase(state, PhaseCollectionQC)
	return CollectionCompleted, CompleteCollectionResponse{Applied: true}
}

// ApplyCollectionQC records one Collection QC verdict and chooses the next
// phase using the run-scoped collection round budget.
func ApplyCollectionQC(state *State, req CollectionQCRequest) (CollectionQCOutcome, CollectionQCResponse) {
	if isTerminal(state) || phaseOrDefault(state.Phase) != PhaseCollectionQC || state.PhaseMode == PhaseModeResearchOnly {
		return CollectionQCRejected, collectionQCResponse(false, state)
	}
	if req.Verdict != CollectionQCVerdictSufficient && req.Verdict != CollectionQCVerdictNeedsMore {
		return CollectionQCRejected, collectionQCResponse(false, state)
	}
	state.CollectionRounds++
	clearCollectionTransients(state)
	state.UnresolvedCollectionGaps = false

	if req.Verdict == CollectionQCVerdictSufficient {
		if state.PhaseMode == PhaseModeCollectionOnly {
			enterTerminal(state, TerminalPhaseComplete, TerminalReasonNone)
			return CollectionQCSufficientComplete, collectionQCResponse(true, state)
		}
		enterHandoffPhase(state, PhaseResearch)
		return CollectionQCSufficientResearch, collectionQCResponse(true, state)
	}

	if state.CollectionRounds < state.Config.MaxCollectionRounds {
		enterHandoffPhase(state, PhaseCollection)
		return CollectionQCRetry, collectionQCResponse(true, state)
	}
	state.UnresolvedCollectionGaps = true
	if state.PhaseMode == PhaseModeCollectionOnly {
		enterTerminal(state, TerminalPhaseComplete, TerminalReasonNone)
		return CollectionQCExhaustedComplete, collectionQCResponse(true, state)
	}
	enterHandoffPhase(state, PhaseResearch)
	return CollectionQCExhaustedResearch, collectionQCResponse(true, state)
}

func collectionQCResponse(applied bool, state *State) CollectionQCResponse {
	return CollectionQCResponse{
		Applied:                  applied,
		Phase:                    state.Phase,
		CollectionRounds:         state.CollectionRounds,
		UnresolvedCollectionGaps: state.UnresolvedCollectionGaps,
	}
}

// ApplyCompleteResearch enters Final QC when enabled, otherwise completes.
func ApplyCompleteResearch(state *State, req CompleteResearchRequest) (CompleteResearchOutcome, CompleteResearchResponse) {
	_ = req
	if isTerminal(state) || phaseOrDefault(state.Phase) != PhaseResearch {
		return ResearchCompleteRejected, CompleteResearchResponse{Applied: false}
	}
	if !state.FinalQCEnabled {
		enterTerminal(state, TerminalPhaseComplete, TerminalReasonNone)
		return ResearchComplete, CompleteResearchResponse{Applied: true}
	}
	enterHandoffPhase(state, PhaseFinalQC)
	return ResearchNeedsFinalQC, CompleteResearchResponse{Applied: true}
}

// ApplyFinalQC records one Final QC verdict and routes revise through triage or
// directly back to Closed Research according to the run configuration.
func ApplyFinalQC(state *State, req FinalQCRequest) (FinalQCOutcome, FinalQCResponse) {
	if isTerminal(state) || phaseOrDefault(state.Phase) != PhaseFinalQC || !state.FinalQCEnabled {
		return FinalQCRejected, finalQCResponse(false, state)
	}
	if req.Verdict != FinalQCVerdictPass && req.Verdict != FinalQCVerdictRevise {
		return FinalQCRejected, finalQCResponse(false, state)
	}
	state.FinalQCRounds++
	clearCollectionTransients(state)
	if req.Verdict == FinalQCVerdictPass {
		enterTerminal(state, TerminalPhaseComplete, TerminalReasonNone)
		return FinalQCPass, finalQCResponse(true, state)
	}
	if state.ReviseTriageEnabled {
		state.Phase = PhaseReviseTriage
		return FinalQCTriage, finalQCResponse(true, state)
	}
	if state.FinalQCRounds < state.Config.MaxFinalQCRounds {
		enterHandoffPhase(state, PhaseResearch)
		return FinalQCRetryResearch, finalQCResponse(true, state)
	}
	enterTerminal(state, TerminalPhaseFailed, TerminalReasonFinalQCBudgetExhausted)
	return FinalQCBudgetExhausted, finalQCResponse(true, state)
}

func finalQCResponse(applied bool, state *State) FinalQCResponse {
	return FinalQCResponse{
		Applied:        applied,
		Phase:          state.Phase,
		FinalQCRounds:  state.FinalQCRounds,
		TerminalReason: state.TerminalReason,
	}
}

// ApplyTriage records the revise_triage result and either completes or returns
// to Closed Research until the final QC budget is exhausted.
func ApplyTriage(state *State, req ReviseTriageRequest) (TriageOutcome, ReviseTriageResponse) {
	if isTerminal(state) || phaseOrDefault(state.Phase) != PhaseReviseTriage || !state.FinalQCEnabled || !state.ReviseTriageEnabled {
		return TriageRejected, triageResponse(false, state)
	}
	if req.Verdict != TriageVerdictAllDowngraded && req.Verdict != TriageVerdictHasBlocker && req.Verdict != TriageVerdictFailOpen {
		return TriageRejected, triageResponse(false, state)
	}
	if req.Verdict == TriageVerdictAllDowngraded {
		enterTerminal(state, TerminalPhaseComplete, TerminalReasonNone)
		return TriageAllDowngraded, triageResponse(true, state)
	}
	if state.FinalQCRounds < state.Config.MaxFinalQCRounds {
		enterHandoffPhase(state, PhaseResearch)
		return TriageNeedsRepair, triageResponse(true, state)
	}
	enterTerminal(state, TerminalPhaseFailed, TerminalReasonFinalQCBudgetExhausted)
	return TriageBudgetExhausted, triageResponse(true, state)
}

func triageResponse(applied bool, state *State) ReviseTriageResponse {
	return ReviseTriageResponse{Applied: applied, Phase: state.Phase, TerminalReason: state.TerminalReason}
}

// ApplyRequestDecision suspends Collection or Research without disturbing any
// concurrently pending cooperative pause.
func ApplyRequestDecision(state *State, req RequestDecisionRequest) (DecisionRequestOutcome, RequestDecisionResponse) {
	_ = req
	phase := phaseOrDefault(state.Phase)
	if isTerminal(state) || (phase != PhaseCollection && phase != PhaseResearch) {
		return DecisionRequestRejected, RequestDecisionResponse{Applied: false}
	}
	if phase == PhaseCollection {
		state.SuspendedUnreviewedCount = state.UnreviewedCount
		state.SuspendedCheckpointPending = state.CheckpointPending
		clearCollectionTransients(state)
	} else {
		clearSuspendedCollectionBatch(state)
	}
	state.SuspendedFromPhase = phase
	state.Phase = PhaseWaitingDecision
	return DecisionRequested, RequestDecisionResponse{Applied: true}
}

// ApplyResumeDecision validates the decision epoch, advances it, and restores
// the exact suspended business phase.
func ApplyResumeDecision(state *State, req ResumeFromDecisionRequest) (DecisionResumeOutcome, ResumeFromDecisionResponse) {
	if isTerminal(state) || phaseOrDefault(state.Phase) != PhaseWaitingDecision || state.SuspendedFromPhase == PhaseNone || req.DecisionEpoch != state.DecisionEpoch {
		return DecisionResumeRejected, ResumeFromDecisionResponse{Applied: false, DecisionEpoch: state.DecisionEpoch}
	}
	state.DecisionEpoch++
	state.Phase = state.SuspendedFromPhase
	if state.SuspendedFromPhase == PhaseCollection {
		state.UnreviewedCount = state.SuspendedUnreviewedCount
		state.CheckpointPending = state.SuspendedCheckpointPending
	}
	clearSuspendedCollectionBatch(state)
	state.SuspendedFromPhase = PhaseNone
	return DecisionResumed, ResumeFromDecisionResponse{Applied: true, DecisionEpoch: state.DecisionEpoch}
}

// ApplyRequestPause records a cooperative pause request. PAUSED is idempotent
// and terminal states reject the request.
func ApplyRequestPause(state *State, req RequestPauseRequest) (PauseRequestOutcome, RequestPauseResponse) {
	_ = req
	if isTerminal(state) {
		return PauseRejected, RequestPauseResponse{Applied: false}
	}
	phase := phaseOrDefault(state.Phase)
	if phase == PhasePaused {
		return PauseRequested, RequestPauseResponse{Applied: true}
	}
	switch phase {
	case PhaseCollection, PhaseCollectionQC, PhaseResearch, PhaseFinalQC, PhaseReviseTriage, PhaseWaitingDecision:
		state.PausePending = true
		return PauseRequested, RequestPauseResponse{Applied: true}
	default:
		return PauseRejected, RequestPauseResponse{Applied: false}
	}
}

// ApplyResumePause restores the exact phase recorded when the handoff paused.
func ApplyResumePause(state *State, req ResumeFromPauseRequest) (PauseResumeOutcome, ResumeFromPauseResponse) {
	_ = req
	if isTerminal(state) || phaseOrDefault(state.Phase) != PhasePaused || state.PausedNextPhase == PhaseNone {
		return PauseResumeRejected, ResumeFromPauseResponse{Applied: false, Phase: state.Phase}
	}
	state.Phase = state.PausedNextPhase
	state.PausedNextPhase = PhaseNone
	state.PausePending = false
	return PauseResumed, ResumeFromPauseResponse{Applied: true, Phase: state.Phase}
}

// ApplyCancel preempts every non-terminal state and clears all transient fields.
func ApplyCancel(state *State, req CancelRequest) (CancelOutcome, CancelResponse) {
	_ = req
	if isTerminal(state) {
		return CancelRejected, CancelResponse{Applied: false}
	}
	enterTerminal(state, TerminalPhaseFailed, TerminalReasonCancelled)
	return Cancelled, CancelResponse{Applied: true}
}
