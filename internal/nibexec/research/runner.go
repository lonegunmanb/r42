package research

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/lonegunmanb/r42/internal/config"
	"github.com/lonegunmanb/r42/internal/harness"
	modulespec "github.com/lonegunmanb/r42/internal/module/spec"
	"github.com/lonegunmanb/r42/internal/nibexec/taskapi"
	phasegate "github.com/lonegunmanb/r42/internal/phasegate/gen"
	"github.com/lonegunmanb/r42/internal/provider"
	researchspec "github.com/lonegunmanb/r42/internal/research/spec"
	"github.com/lonegunmanb/r42/internal/sandbox"
	nibharness "github.com/lonegunmanb/sofa/nib/harness"
	"github.com/lonegunmanb/sofa/nib/harness/runtime"
	"github.com/lonegunmanb/sofa/nib/model"
	nibexecutorv1 "github.com/lonegunmanb/sofa/nib/pkg/nibexecutor/v1"
	sandboxruntime "github.com/lonegunmanb/sofa/nib/sandbox/runtime"
	"github.com/lonegunmanb/sofa/nib/session"
	"github.com/lonegunmanb/sofa/nib/turnrt"
	"github.com/zclconf/go-cty/cty"
	ctyjson "github.com/zclconf/go-cty/cty/json"
)

const (
	// ExecutorResearchV1 is the executor identifier registered for research tasks.
	ExecutorResearchV1 = "r42.research.v1"
)

// ResearchTaskPayload is the JSON payload carried by r42.research.v1 tasks.
// The research plan is transported through the lossless cty snapshot codec so
// typed fields such as provider headers and QC criteria survive the task JSON
// boundary.
type ResearchTaskPayload struct {
	ResearchPlan    modulespec.ResearchPlan     `json:"-"`
	WorkspaceDir    string                      `json:"workspace_dir"`
	ResumeFromPhase string                      `json:"resume_from_phase,omitempty"`
	PluginLock      *nibharness.PluginLockFile  `json:"plugins_lock,omitempty"`
}

type encodedResearchPlan struct {
	Type  json.RawMessage `json:"type"`
	Value json.RawMessage `json:"value"`
}

func (p ResearchTaskPayload) MarshalJSON() ([]byte, error) {
	var snapshot *encodedResearchPlan
	if !isZeroResearchPlan(p.ResearchPlan) {
		encoded, err := encodeResearchPlanSnapshot(p.ResearchPlan)
		if err != nil {
			return nil, err
		}
		snapshot = encoded
	}
	return json.Marshal(struct {
		ResearchPlanSnapshot *encodedResearchPlan   `json:"research_plan_snapshot,omitempty"`
		WorkspaceDir         string                 `json:"workspace_dir"`
		ResumeFromPhase      string                 `json:"resume_from_phase,omitempty"`
		PluginLock           *nibharness.PluginLockFile `json:"plugins_lock,omitempty"`
	}{
		ResearchPlanSnapshot: snapshot,
		WorkspaceDir:         p.WorkspaceDir,
		ResumeFromPhase:      p.ResumeFromPhase,
		PluginLock:           p.PluginLock,
	})
}

func (p *ResearchTaskPayload) UnmarshalJSON(data []byte) error {
	var raw struct {
		ResearchPlanSnapshot *encodedResearchPlan   `json:"research_plan_snapshot"`
		ResearchPlan         json.RawMessage        `json:"research_plan"`
		WorkspaceDir         string                 `json:"workspace_dir"`
		ResumeFromPhase      string                 `json:"resume_from_phase,omitempty"`
		PluginLock           *nibharness.PluginLockFile `json:"plugins_lock,omitempty"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	p.WorkspaceDir = raw.WorkspaceDir
	p.ResumeFromPhase = raw.ResumeFromPhase
	p.PluginLock = raw.PluginLock
	switch {
	case raw.ResearchPlanSnapshot != nil:
		plan, err := decodeResearchPlanSnapshot(*raw.ResearchPlanSnapshot)
		if err != nil {
			return err
		}
		p.ResearchPlan = plan
	case len(raw.ResearchPlan) > 0 && string(raw.ResearchPlan) != "null":
		var plan modulespec.ResearchPlan
		if err := json.Unmarshal(raw.ResearchPlan, &plan); err != nil {
			return fmt.Errorf("research: decode legacy research_plan: %w", err)
		}
		p.ResearchPlan = plan
	}
	return nil
}

func isZeroResearchPlan(plan modulespec.ResearchPlan) bool {
	return plan.Config.PhaseMode == "" && plan.Config.Model == "" && plan.Provider == nil &&
		plan.CollectionProvider == nil && plan.QCProvider == nil && plan.CollectionQCProvider == nil &&
		plan.Harness == nil && plan.Sandbox == nil && plan.CollectionPhase == nil &&
		plan.CollectionQCPhase == nil && plan.QCPhase == nil && plan.Config.QC == nil
}

func encodeResearchPlanSnapshot(plan modulespec.ResearchPlan) (*encodedResearchPlan, error) {
	if plan.Config.QC != nil {
		qc := *plan.Config.QC
		if qc.Criteria.Type().Equals(cty.NilType) || qc.Criteria.IsNull() {
			qc.Criteria = cty.MapValEmpty(cty.String)
		}
		plan.Config.QC = &qc
	}
	value, err := modulespec.EncodeResearchPlanValue(plan, false)
	if err != nil {
		return nil, fmt.Errorf("research: encode research plan snapshot: %w", err)
	}
	if value.IsMarked() {
		value, _ = value.Unmark()
	}
	typeJSON, err := ctyjson.MarshalType(value.Type())
	if err != nil {
		return nil, fmt.Errorf("research: encode research plan type: %w", err)
	}
	valueJSON, err := ctyjson.Marshal(value, value.Type())
	if err != nil {
		return nil, fmt.Errorf("research: encode research plan value: %w", err)
	}
	return &encodedResearchPlan{Type: typeJSON, Value: valueJSON}, nil
}

func decodeResearchPlanSnapshot(encoded encodedResearchPlan) (modulespec.ResearchPlan, error) {
	planType, err := ctyjson.UnmarshalType(encoded.Type)
	if err != nil {
		return modulespec.ResearchPlan{}, fmt.Errorf("research: decode research plan type: %w", err)
	}
	value, err := ctyjson.Unmarshal(encoded.Value, planType)
	if err != nil {
		return modulespec.ResearchPlan{}, fmt.Errorf("research: decode research plan value: %w", err)
	}
	plan, err := modulespec.DecodeResearchPlan(value)
	if err != nil {
		return modulespec.ResearchPlan{}, fmt.Errorf("research: decode research plan: %w", err)
	}
	return plan, nil
}

// PhaseToolRegistry supplies the phase-specific host tools exposed to a
// research session. Implementations from later slices inject the real
// Collection, Research, and QC tools; the default implementation is a no-op.
type PhaseToolRegistry interface {
	ToolsForPhase(ctx context.Context, phase string, plan modulespec.ResearchPlan, workDir string) ([]runtime.HostToolSpec, map[string]runtime.ToolHandler, error)
}

// FinalQCHook consumes the Final QC phase outcome and returns the authoritative
// pass/revise verdict plus optional feedback. The default implementation passes
// through the outcome's verdict.
type FinalQCHook interface {
	AfterFinalQC(ctx context.Context, plan modulespec.ResearchPlan, outcome session.PhaseOutcome) (verdict, feedback string, err error)
}

// NoopPhaseToolRegistry returns no domain-specific host tools.
type NoopPhaseToolRegistry struct{}

// ToolsForPhase implements PhaseToolRegistry with no additional tools.
func (NoopPhaseToolRegistry) ToolsForPhase(context.Context, string, modulespec.ResearchPlan, string) ([]runtime.HostToolSpec, map[string]runtime.ToolHandler, error) {
	return nil, nil, nil
}

// PassThroughFinalQCHook passes the Final QC outcome verdict through unchanged.
type PassThroughFinalQCHook struct{}

// AfterFinalQC implements FinalQCHook by extracting the outcome's verdict.
func (PassThroughFinalQCHook) AfterFinalQC(_ context.Context, _ modulespec.ResearchPlan, outcome session.PhaseOutcome) (string, string, error) {
	verdict := extractVerdict(outcome, "revise", "pass")
	if verdict == "" {
		verdict = "pass"
	}
	return verdict, strings.TrimSpace(outcome.Summary), nil
}

// ResearchExecutor drives one r42.research.v1 task through the four-phase
// ResearchPhaseGateActor using nib/session.RunGenericPhase.
type ResearchExecutor struct {
	Opener  SessionOpener
	Tools   PhaseToolRegistry
	FinalQC FinalQCHook
	Now     func() time.Time
}

var _ taskapi.TaskHandler = (*ResearchExecutor)(nil)

// NewResearchExecutor returns an executor using the no-op tool registry and
// pass-through Final QC hook.
func NewResearchExecutor(opener SessionOpener) *ResearchExecutor {
	return &ResearchExecutor{
		Opener:  opener,
		Tools:   NoopPhaseToolRegistry{},
		FinalQC: PassThroughFinalQCHook{},
	}
}

// NewResearchExecutorWithOptions returns an executor with explicit extension
// points. Nil extension points fall back to the defaults.
func NewResearchExecutorWithOptions(opener SessionOpener, tools PhaseToolRegistry, finalQC FinalQCHook) *ResearchExecutor {
	executor := NewResearchExecutor(opener)
	if tools != nil {
		executor.Tools = tools
	}
	if finalQC != nil {
		executor.FinalQC = finalQC
	}
	return executor
}

// Execute decodes the research payload, starts the phase gate actor, and drives
// each active phase until completion, pause, failure, or cancellation.
func (e *ResearchExecutor) Execute(ctx context.Context, req *taskapi.ExecutionRequest, emit *taskapi.EventEmitter) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if req == nil {
		return errors.New("research: execution request is required")
	}
	if e == nil || e.Opener == nil {
		return errors.New("research: session opener is required")
	}
	payload, err := decodeResearchTaskPayload(req.Spec.Payload)
	if err != nil {
		return err
	}
	plan := payload.ResearchPlan
	if plan.Sandbox == nil {
		fallback := sandbox.ImplicitHostSandboxSpec()
		plan.Sandbox = &fallback
	}
	if plan.Harness == nil {
		fallback := harness.ImplicitCopilotHarnessSpec()
		plan.Harness = &fallback
	}
	actor, err := newResearchPhaseActor(req)
	if err != nil {
		return err
	}
	defer actor.Close()

	if _, err := actor.Start(ctx, startRequestForPlan(plan)); err != nil {
		return fmt.Errorf("research: start phase gate: %w", err)
	}
	if err := advanceToResumePhase(ctx, actor, payload.ResumeFromPhase); err != nil {
		return err
	}

	tools := e.Tools
	if tools == nil {
		tools = NoopPhaseToolRegistry{}
	}
	finalQCHook := e.FinalQC
	if finalQCHook == nil {
		finalQCHook = PassThroughFinalQCHook{}
	}
	now := e.Now
	if now == nil {
		now = time.Now
	}
	taskID := taskIDForRequest(req)
	var progressSeq atomic.Uint64
	emitProgress := func(message string) {
		if emit == nil {
			return
		}
		_ = emit.Progress(taskID, progressSeq.Add(1), message)
	}

	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		ctrl, _ := actor.Snapshot()
		phase := strings.ToLower(strings.TrimSpace(ctrl.Phase))
		switch phase {
		case PhaseCollection, PhaseCollectionQC, PhaseResearch, PhaseFinalQC:
		case "complete":
			return emitTerminalOutcome(emit, now, model.TaskStatusSucceeded, "COMPLETE")
		case "failed":
			reason := ctrl.TerminalReason
			if reason == "" || reason == "NONE" {
				reason = "FAILED"
			}
			return emitTerminalOutcome(emit, now, model.TaskStatusFailed, reason)
		case "paused":
			return emitTerminalOutcome(emit, now, model.TaskStatusPaused, "PAUSED")
		default:
			return fmt.Errorf("research: unexpected phase gate state %q", ctrl.Phase)
		}

		emitProgress("phase:" + phase)
		outcome, err := e.runPhase(ctx, req, plan, payload.WorkspaceDir, phase, tools, emit, taskID, &progressSeq)
		if err != nil {
			return err
		}
		switch outcome.Status {
		case session.OutcomePaused:
			if _, err := actor.RequestPause(ctx, phasegate.RequestPauseRequest{}); err != nil {
				return fmt.Errorf("research: record pause: %w", err)
			}
			return emitTerminalOutcome(emit, now, model.TaskStatusPaused, "PAUSED")
		case session.OutcomeWaitingHuman:
			return emitTerminalOutcome(emit, now, model.TaskStatusWaitingHuman, "WAITING_HUMAN")
		case session.OutcomeAgentEscalated:
			return emitTerminalOutcome(emit, now, model.TaskStatusFailed, "AGENT_ESCALATED")
		}

		if err := advanceActorAfterPhase(ctx, actor, plan, phase, outcome, finalQCHook); err != nil {
			return err
		}
	}
}

func decodeResearchTaskPayload(raw json.RawMessage) (ResearchTaskPayload, error) {
	if len(raw) == 0 {
		return ResearchTaskPayload{}, errors.New("research: task payload is required")
	}
	var payload ResearchTaskPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return ResearchTaskPayload{}, fmt.Errorf("research: decode task payload: %w", err)
	}
	if strings.TrimSpace(payload.WorkspaceDir) == "" {
		return ResearchTaskPayload{}, errors.New("research: workspace_dir is required")
	}
	return payload, nil
}

func newResearchPhaseActor(req *taskapi.ExecutionRequest) (*phasegate.ResearchPhaseGateActor, error) {
	machineID := taskIDForRequest(req)
	cfg := turnrt.Config[phasegate.ResearchPhaseGateCtrl, phasegate.ResearchPhaseGateDomain]{
		MachineType: "ResearchPhaseGate",
		MachineID:   machineID,
		InvariantHook: func(phasegate.ResearchPhaseGateCtrl, phasegate.ResearchPhaseGateDomain) error {
			return nil
		},
	}
	actor, err := phasegate.NewResearchPhaseGateActor(cfg, phasegate.NewResearchPhaseGateLogic())
	if err != nil {
		return nil, fmt.Errorf("research: create phase gate actor: %w", err)
	}
	return actor, nil
}

func taskIDForRequest(req *taskapi.ExecutionRequest) string {
	if req == nil || req.Task == nil {
		return ""
	}
	return req.Task.GetTaskId()
}

func startRequestForPlan(plan modulespec.ResearchPlan) phasegate.StartRequest {
	maxCollectionRounds := researchspec.DefaultMaxCollectionRounds
	if plan.Config.MaxCollectionRounds != nil && *plan.Config.MaxCollectionRounds > 0 {
		maxCollectionRounds = *plan.Config.MaxCollectionRounds
	}
	maxFinalQCRounds := researchspec.DefaultMaxQCRounds
	finalQCEnabled := plan.Config.QC != nil
	reviseTriageEnabled := false
	if plan.Config.QC != nil {
		if plan.Config.QC.MaxRounds > 0 {
			maxFinalQCRounds = plan.Config.QC.MaxRounds
		}
		reviseTriageEnabled = plan.Config.QC.ReviseTriage != nil
	}
	batchSize := plan.Config.CollectionBatchSize
	if batchSize <= 0 {
		batchSize = researchspec.DefaultCollectionBatchSize
	}
	phaseMode := strings.ToUpper(string(plan.Config.EffectivePhaseMode()))
	return phasegate.StartRequest{
		MaxCollectionRounds: maxCollectionRounds,
		MaxFinalQCRounds:    maxFinalQCRounds,
		BatchSize:           batchSize,
		PhaseMode:           phaseMode,
		FinalQCEnabled:      finalQCEnabled,
		ReviseTriageEnabled: reviseTriageEnabled,
	}
}

func advanceToResumePhase(ctx context.Context, actor *phasegate.ResearchPhaseGateActor, resume string) error {
	target := strings.ToLower(strings.TrimSpace(resume))
	if target == "" {
		return nil
	}
	switch target {
	case PhaseCollection, PhaseCollectionQC, PhaseResearch, PhaseFinalQC:
	default:
		return fmt.Errorf("research: unsupported resume_from_phase %q", resume)
	}
	for range 8 {
		ctrl, _ := actor.Snapshot()
		current := strings.ToLower(strings.TrimSpace(ctrl.Phase))
		if current == target {
			return nil
		}
		switch current {
		case PhaseCollection:
			if _, err := actor.CompleteCollection(ctx, phasegate.CompleteCollectionRequest{}); err != nil {
				return fmt.Errorf("research: resume past collection: %w", err)
			}
		case PhaseCollectionQC:
			if _, err := actor.SubmitCollectionQC(ctx, phasegate.CollectionQCRequest{Verdict: "sufficient"}); err != nil {
				return fmt.Errorf("research: resume past collection_qc: %w", err)
			}
		case PhaseResearch:
			if _, err := actor.CompleteResearch(ctx, phasegate.CompleteResearchRequest{}); err != nil {
				return fmt.Errorf("research: resume past research: %w", err)
			}
		default:
			return fmt.Errorf("research: cannot resume at %q from phase %q", target, ctrl.Phase)
		}
	}
	return fmt.Errorf("research: unable to reach resume phase %q", resume)
}

func advanceActorAfterPhase(
	ctx context.Context,
	actor *phasegate.ResearchPhaseGateActor,
	plan modulespec.ResearchPlan,
	phase string,
	outcome session.PhaseOutcome,
	finalQCHook FinalQCHook,
) error {
	switch phase {
	case PhaseCollection:
		if _, err := actor.CompleteCollection(ctx, phasegate.CompleteCollectionRequest{}); err != nil {
			return fmt.Errorf("research: complete collection: %w", err)
		}
	case PhaseCollectionQC:
		verdict := extractVerdict(outcome, "needs_more", "sufficient")
		if verdict == "" {
			verdict = "sufficient"
		}
		if _, err := actor.SubmitCollectionQC(ctx, phasegate.CollectionQCRequest{Verdict: verdict}); err != nil {
			return fmt.Errorf("research: submit collection qc: %w", err)
		}
	case PhaseResearch:
		if _, err := actor.CompleteResearch(ctx, phasegate.CompleteResearchRequest{}); err != nil {
			return fmt.Errorf("research: complete research: %w", err)
		}
	case PhaseFinalQC:
		verdict, _, err := finalQCHook.AfterFinalQC(ctx, plan, outcome)
		if err != nil {
			return fmt.Errorf("research: final qc hook: %w", err)
		}
		verdict = normalizeFinalQCVerdict(verdict, outcome)
		if _, err := actor.SubmitFinalQC(ctx, phasegate.FinalQCRequest{Verdict: verdict}); err != nil {
			return fmt.Errorf("research: submit final qc: %w", err)
		}
	}
	ctrl, _ := actor.Snapshot()
	if strings.EqualFold(ctrl.Phase, "REVISE_TRIAGE") {
		if _, err := actor.SubmitTriage(ctx, phasegate.ReviseTriageRequest{Verdict: "HAS_BLOCKER"}); err != nil {
			return fmt.Errorf("research: default revise triage: %w", err)
		}
	}
	return nil
}

func normalizeFinalQCVerdict(verdict string, outcome session.PhaseOutcome) string {
	normalized := strings.ToLower(strings.TrimSpace(verdict))
	if normalized == "pass" || normalized == "revise" {
		return normalized
	}
	if extracted := extractVerdict(outcome, "revise", "pass"); extracted != "" {
		return extracted
	}
	return "pass"
}

func (e *ResearchExecutor) runPhase(
	ctx context.Context,
	req *taskapi.ExecutionRequest,
	plan modulespec.ResearchPlan,
	workDir string,
	phase string,
	tools PhaseToolRegistry,
	emit *taskapi.EventEmitter,
	taskID string,
	progressSeq *atomic.Uint64,
) (outcome session.PhaseOutcome, err error) {
	customSpecs, customHandlers, err := tools.ToolsForPhase(ctx, phase, plan, workDir)
	if err != nil {
		return session.PhaseOutcome{}, fmt.Errorf("research: build tools for phase %q: %w", phase, err)
	}
	phaseHarness, phaseProvider, phaseModel := phaseExecution(plan, phase)
	sessionProvider, err := phaseRuntimeProvider(phaseProvider, phaseModel)
	if err != nil {
		return session.PhaseOutcome{}, err
	}
	openReq := PhaseOpenRequest{
		Phase:        phase,
		Harness:      phaseHarness,
		Provider:     phaseProvider,
		Model:        phaseModel,
		Sandbox:      plan.Sandbox.Clone(),
		WorkspaceDir: workDir,
	}
	opener, cleanup, err := e.Opener.OpenPhase(ctx, openReq)
	if err != nil {
		return session.PhaseOutcome{}, fmt.Errorf("research: open phase %q: %w", phase, err)
	}
	if cleanup != nil {
		defer func() {
			if cleanupErr := cleanup(); cleanupErr != nil && err == nil {
				err = fmt.Errorf("research: cleanup phase %q: %w", phase, cleanupErr)
			}
		}()
	}
	if opener == nil {
		return session.PhaseOutcome{}, fmt.Errorf("research: phase %q opener is nil", phase)
	}

	blocked := BlockedToolsForPhase(phase)
	wrapped := WrapClosedWorldOpener(opener, blocked)
	wrapped = NewContextGovernor(
		wrapped,
		int64(plan.Config.ContextGovernor.ContextWindow),
		int64(plan.Config.ContextGovernor.AutoCompactTokenLimit),
	)

	initialPrompt := phasePrompt(plan, phase)
	readOnly := IsReadOnlyPhase(phase)
	baseSession := runtime.SessionConfig{
		Model:                 phaseModel,
		Profile:               plan.Config.Profile,
		SystemPrompt:          plan.Config.SystemPrompt,
		WorkingDirectory:      workDir,
		Provider:              sessionProvider,
		ContextWindowTokens:   int64(plan.Config.ContextGovernor.ContextWindow),
		AutoCompactTokenLimit: int64(plan.Config.ContextGovernor.AutoCompactTokenLimit),
		ExcludedTools: runtime.ToolFilter{
			Configured: true,
			Names:      append([]string(nil), blocked...),
		},
	}
	phaseCfg := session.GenericPhaseConfig{
		Opener:                 wrapped,
		BaseSession:            baseSession,
		Prompt:                 initialPrompt,
		ReadOnly:               readOnly,
		ReadOnlyCallCap:        plan.Config.ContextGovernor.ReadOnlyCallCap,
		ReadOnlyBudgetExempt:   readOnly,
		MaxProtocolAttempts:    plan.Config.MaxProtocolAttempts,
		SessionRole:            phase,
		Model:                  phaseModel,
		SuppressHumanBoardGate: true,
		InterjectionPolicy:     session.InterjectionPolicy{SuppressWaitForConfirmation: true},
		PauseRequested: func() bool {
			return pauseRequested(req.Pause)
		},
		OnEvent: func(ev runtime.Event) {
			if emit == nil {
				return
			}
			message := fmt.Sprintf("%s: %s", phase, summarizeRuntimeEvent(ev))
			_ = emit.Progress(taskID, progressSeq.Add(1), message)
		},
		BuildProtocolTools: func(gates *session.GateController) ([]runtime.HostToolSpec, map[string]runtime.ToolHandler) {
			return buildPhaseProtocolTools(gates, customSpecs, customHandlers)
		},
		BuildHandoffPromptWithContext: func(hctx context.Context, gates *session.GateController, forcedLedgerHandoff bool) string {
			return session.BuildWatermarkHandoffPrompt(initialPrompt, gates, gates.SampleHandoffWorkspaceSnapshot(hctx), forcedLedgerHandoff)
		},
	}
	result, runErr := session.RunGenericPhase(ctx, phaseCfg)
	if runErr != nil {
		return session.PhaseOutcome{}, fmt.Errorf("research: run phase %q: %w", phase, runErr)
	}
	return result.Outcome, nil
}

func phaseExecution(plan modulespec.ResearchPlan, phase string) (harness.Spec, *provider.Config, string) {
	var phaseHarness harness.Spec
	if plan.Harness != nil {
		phaseHarness = plan.Harness.Clone()
	} else {
		phaseHarness = harness.ImplicitCopilotHarnessSpec()
	}
	phaseProvider := plan.Provider
	phaseModel := plan.Config.Model
	switch phase {
	case PhaseCollection:
		if plan.CollectionPhase != nil {
			if plan.CollectionPhase.Harness != nil {
				phaseHarness = plan.CollectionPhase.Harness.Clone()
			}
			if plan.CollectionPhase.Model != "" {
				phaseModel = plan.CollectionPhase.Model
			}
		}
		if plan.CollectionProvider != nil {
			phaseProvider = plan.CollectionProvider
		}
	case PhaseCollectionQC:
		if plan.CollectionQCPhase != nil {
			if plan.CollectionQCPhase.Harness != nil {
				phaseHarness = plan.CollectionQCPhase.Harness.Clone()
			}
			if plan.CollectionQCPhase.Model != "" {
				phaseModel = plan.CollectionQCPhase.Model
			}
		}
		if plan.CollectionQCProvider != nil {
			phaseProvider = plan.CollectionQCProvider
		}
	case PhaseFinalQC:
		if plan.QCPhase != nil {
			if plan.QCPhase.Harness != nil {
				phaseHarness = plan.QCPhase.Harness.Clone()
			}
			if plan.QCPhase.Model != "" {
				phaseModel = plan.QCPhase.Model
			}
		}
		if plan.QCProvider != nil {
			phaseProvider = plan.QCProvider
		}
	}
	return phaseHarness, phaseProvider, phaseModel
}

func phaseRuntimeProvider(cfg *provider.Config, model string) (*runtime.ProviderConfig, error) {
	if cfg == nil {
		return nil, nil
	}
	materialized, err := cfg.Materialize(os.LookupEnv)
	if err != nil {
		return nil, fmt.Errorf("research: materialize phase provider: %w", err)
	}
	out := &runtime.ProviderConfig{
		Type:      string(materialized.Type),
		BaseURL:   materialized.Endpoint,
		Headers:   materialized.Headers,
		ModelID:   model,
		WireModel: model,
	}
	if materialized.WireAPI != nil {
		out.WireAPI = string(*materialized.WireAPI)
	}
	if materialized.Transport != nil {
		out.Transport = string(*materialized.Transport)
	}
	switch materialized.Auth.Kind {
	case provider.AuthAPIKey:
		out.APIKey = materialized.Auth.Value
	case provider.AuthBearerToken:
		out.BearerToken = materialized.Auth.Value
	}
	return out, nil
}

func phasePrompt(plan modulespec.ResearchPlan, phase string) string {
	if plan.Config.Prompt != nil && strings.TrimSpace(*plan.Config.Prompt) != "" {
		return strings.TrimSpace(*plan.Config.Prompt)
	}
	return fmt.Sprintf("Execute the %s phase.", phase)
}

func pauseRequested(ch <-chan struct{}) bool {
	if ch == nil {
		return false
	}
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func buildPhaseProtocolTools(
	gates *session.GateController,
	customSpecs []runtime.HostToolSpec,
	customHandlers map[string]runtime.ToolHandler,
) ([]runtime.HostToolSpec, map[string]runtime.ToolHandler) {
	names := session.DefaultProtocolToolNames()
	checkpointSpec, checkpointHandler := session.NewCheckpointTool(names.Checkpoint, "", gates, nil)
	pauseSpec, pauseHandler := session.NewPauseTool(names.Pause, "", gates, nil)
	completeSpec, completeHandler := session.NewCompleteTool(names.Complete, "", gates, nil)

	specs := make([]runtime.HostToolSpec, 0, len(customSpecs)+3)
	handlers := make(map[string]runtime.ToolHandler, len(customHandlers)+3)
	specs = append(specs, checkpointSpec, pauseSpec, completeSpec)
	handlers[names.Checkpoint] = checkpointHandler
	handlers[names.Pause] = pauseHandler
	handlers[names.Complete] = completeHandler
	specs = append(specs, customSpecs...)
	for name, handler := range customHandlers {
		handlers[name] = wrapRegistryToolHandler(gates, handler)
	}
	return specs, handlers
}

func wrapRegistryToolHandler(gates *session.GateController, handler runtime.ToolHandler) runtime.ToolHandler {
	if handler == nil {
		return nil
	}
	return func(ctx context.Context, call runtime.ToolInvocation) (runtime.ToolOutput, error) {
		output, err := handler(ctx, call)
		if err != nil {
			return output, err
		}
		if gates != nil && toolOutputCompletesPhase(output) {
			gates.CompleteRound(session.PhaseOutcome{
				Status:     session.OutcomeSucceeded,
				Summary:    output.TextResultForLLM,
				ResultJSON: json.RawMessage(output.TextResultForLLM),
				Payload:    parseJSONPayload(output.TextResultForLLM),
			})
		}
		return output, err
	}
}

func toolOutputCompletesPhase(output runtime.ToolOutput) bool {
	if output.ResultType == runtime.HostToolResultFailure {
		return false
	}
	text := strings.TrimSpace(output.TextResultForLLM)
	if !strings.HasPrefix(text, "{") {
		return false
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		return false
	}
	if _, ok := payload["verdict"]; ok {
		return true
	}
	if complete, ok := payload["complete"].(bool); ok && complete {
		return true
	}
	if complete, ok := payload["phase_complete"].(bool); ok && complete {
		return true
	}
	return false
}

func parseJSONPayload(text string) any {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	var payload any
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		return text
	}
	return payload
}

func summarizeRuntimeEvent(ev runtime.Event) string {
	switch ev.Kind {
	case runtime.EventToolExecutionStart:
		return "tool_start:" + ev.ToolName
	case runtime.EventToolExecutionComplete:
		return "tool_complete:" + ev.ToolName
	case runtime.EventAssistantMessage:
		return "assistant_message"
	case runtime.EventContextPressure:
		return "context_pressure"
	case runtime.EventCompactionCompleted:
		return "compaction_completed"
	case runtime.EventSessionWarning:
		return "session_warning"
	default:
		return fmt.Sprintf("event:%d", ev.Kind)
	}
}

func emitTerminalOutcome(emit *taskapi.EventEmitter, now func() time.Time, status model.TaskStatus, digest string) error {
	if emit == nil {
		return nil
	}
	return emit.Outcome(&nibexecutorv1.Outcome{
		Status:             string(status),
		OutcomeDigest:      digest,
		FinishedAtUnixNano: now().UnixNano(),
	})
}

func extractVerdict(outcome session.PhaseOutcome, allowed ...string) string {
	candidates := verdictCandidates(outcome)
	for _, candidate := range candidates {
		normalized := strings.ToLower(strings.TrimSpace(candidate))
		for _, want := range allowed {
			if normalized == want {
				return want
			}
		}
	}
	for _, candidate := range candidates {
		normalized := strings.ToLower(strings.TrimSpace(candidate))
		for _, want := range allowed {
			if strings.Contains(normalized, want) {
				return want
			}
		}
	}
	return ""
}

func verdictCandidates(outcome session.PhaseOutcome) []string {
	var candidates []string
	appendVerdictValues := func(value any) {
		switch typed := value.(type) {
		case string:
			candidates = append(candidates, typed)
		case map[string]any:
			for _, key := range []string{"verdict", "decision", "status"} {
				if text, ok := typed[key].(string); ok {
					candidates = append(candidates, text)
				}
			}
		}
	}
	if outcome.Payload != nil {
		if raw, err := json.Marshal(outcome.Payload); err == nil {
			var decoded any
			if err := json.Unmarshal(raw, &decoded); err == nil {
				appendVerdictValues(decoded)
			}
		} else {
			appendVerdictValues(outcome.Payload)
		}
	}
	if len(outcome.ResultJSON) > 0 {
		var decoded any
		if err := json.Unmarshal(outcome.ResultJSON, &decoded); err == nil {
			appendVerdictValues(decoded)
		} else {
			candidates = append(candidates, string(outcome.ResultJSON))
		}
	}
	candidates = append(candidates, outcome.Summary)
	return candidates
}
