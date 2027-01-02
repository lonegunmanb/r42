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
	internalplan "github.com/lonegunmanb/r42/internal/plan"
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
	nibsecrets "github.com/lonegunmanb/sofa/nib/worker/secrets"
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
	ResearchPlan    modulespec.ResearchPlan          `json:"-"`
	WorkspaceDir    string                           `json:"workspace_dir"`
	ResumeFromPhase string                           `json:"resume_from_phase,omitempty"`
	PluginLock      *nibharness.PluginLockFile       `json:"plugins_lock,omitempty"`
	ToolDefinitions map[string]internalplan.ToolSpec `json:"tool_definitions,omitempty"`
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
		ResearchPlanSnapshot *encodedResearchPlan             `json:"research_plan_snapshot,omitempty"`
		WorkspaceDir         string                           `json:"workspace_dir"`
		ResumeFromPhase      string                           `json:"resume_from_phase,omitempty"`
		PluginLock           *nibharness.PluginLockFile       `json:"plugins_lock,omitempty"`
		ToolDefinitions      map[string]internalplan.ToolSpec `json:"tool_definitions,omitempty"`
	}{
		ResearchPlanSnapshot: snapshot,
		WorkspaceDir:         p.WorkspaceDir,
		ResumeFromPhase:      p.ResumeFromPhase,
		PluginLock:           p.PluginLock,
		ToolDefinitions:      p.ToolDefinitions,
	})
}

func (p *ResearchTaskPayload) UnmarshalJSON(data []byte) error {
	var raw struct {
		ResearchPlanSnapshot *encodedResearchPlan             `json:"research_plan_snapshot"`
		ResearchPlan         json.RawMessage                  `json:"research_plan"`
		WorkspaceDir         string                           `json:"workspace_dir"`
		ResumeFromPhase      string                           `json:"resume_from_phase,omitempty"`
		PluginLock           *nibharness.PluginLockFile       `json:"plugins_lock,omitempty"`
		ToolDefinitions      map[string]internalplan.ToolSpec `json:"tool_definitions,omitempty"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	p.WorkspaceDir = raw.WorkspaceDir
	p.ResumeFromPhase = raw.ResumeFromPhase
	p.PluginLock = raw.PluginLock
	p.ToolDefinitions = raw.ToolDefinitions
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
			qc.Criteria = cty.MapVal(map[string]cty.Value{"__r42_empty_criteria__": cty.StringVal("nil")})
		} else if qc.Criteria.IsKnown() && !qc.Criteria.IsNull() && qc.Criteria.Type().IsMapType() && qc.Criteria.LengthInt() == 0 {
			qc.Criteria = cty.MapVal(map[string]cty.Value{"__r42_empty_criteria__": cty.StringVal("empty")})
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
	if plan.Config.QC != nil && !plan.Config.QC.Criteria.Type().Equals(cty.NilType) && plan.Config.QC.Criteria.IsKnown() && !plan.Config.QC.Criteria.IsNull() && plan.Config.QC.Criteria.Type().IsMapType() && plan.Config.QC.Criteria.LengthInt() == 1 {
		criteria := plan.Config.QC.Criteria.AsValueMap()
		if marker, ok := criteria["__r42_empty_criteria__"]; ok && marker.Type().Equals(cty.String) {
			if marker.AsString() == "empty" {
				plan.Config.QC.Criteria = cty.MapValEmpty(cty.String)
			} else {
				plan.Config.QC.Criteria = cty.NilVal
			}
		}
	}
	return plan, nil
}

// PhaseToolRegistry supplies the phase-specific host tools exposed to a
// research session. Implementations from later slices inject the real
// Collection, Research, and QC tools; the default implementation is a no-op.
type PhaseToolRegistry interface {
	ToolsForPhase(ctx context.Context, phase string, plan modulespec.ResearchPlan, workDir string) ([]runtime.HostToolSpec, map[string]runtime.ToolHandler, error)
}

// PhaseToolRegistryFactory constructs a fresh phase tool registry for one
// task execution and returns its cleanup handle. The cleanup runs when the
// task exits, releasing task-scoped resources such as compiler temp dirs.
// Declared tool definitions come from the decoded task payload; resolved
// credentials come from the task-scoped host resolver keyed by authorized
// SecretRefs and are never serialized into the task payload.
type PhaseToolRegistryFactory func(plan modulespec.ResearchPlan, definitions map[string]internalplan.ToolSpec, resolvedSecrets *nibsecrets.ResolvedSecrets) (PhaseToolRegistry, func() error)

// FinalQCHook consumes the Final QC phase outcome and returns the authoritative
// pass/revise verdict plus optional feedback. The default implementation passes
// through the outcome's verdict.
type FinalQCHook interface {
	AfterFinalQC(ctx context.Context, plan modulespec.ResearchPlan, outcome session.PhaseOutcome) (verdict, feedback string, err error)
}

// PhaseToolRole classifies a registry-supplied host tool for TurnGate
// admission. Ordinary registry tools default to business admission.
type PhaseToolRole string

const (
	PhaseToolRoleBusiness PhaseToolRole = "business"
	PhaseToolRoleReadOnly PhaseToolRole = "read_only"
	PhaseToolRoleTerminal PhaseToolRole = "terminal"
)

// PhaseToolMetadata describes optional admission and completion metadata for a
// registry-supplied host tool.
type PhaseToolMetadata struct {
	Role     PhaseToolRole
	QuotaKey string
	Terminal bool
}

// PhaseToolMetadataProvider is an optional extension of PhaseToolRegistry that
// lets registries classify host tools and mark trusted terminal controls.
type PhaseToolMetadataProvider interface {
	ToolMetadata(phase, toolName string) PhaseToolMetadata
}

// PhaseMCPServerProvider optionally materializes phase-scoped MCP server
// configurations from task-resolved credentials. Only the collection phase may
// expose MCP servers; every other phase must receive an empty slice.
type PhaseMCPServerProvider interface {
	SessionMCPServers(phase string, plan modulespec.ResearchPlan) ([]runtime.MCPServerConfig, error)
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
		return "", "", errors.New("final QC outcome does not contain an exact pass or revise verdict")
	}
	return verdict, strings.TrimSpace(outcome.Summary), nil
}

// ResearchExecutor drives one r42.research.v1 task through the four-phase
// ResearchPhaseGateActor using nib/session.RunGenericPhase.
type ResearchExecutor struct {
	Opener         SessionOpener
	Tools          PhaseToolRegistry
	ToolsFactory   PhaseToolRegistryFactory
	SecretResolver nibsecrets.SecretResolver
	FinalQC        FinalQCHook
	Now            func() time.Time
}

type phaseHandoffState struct {
	collectionGaps   []string
	degradedGaps     []string
	researchFeedback string
	degraded         bool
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
	var resolvedSecrets *nibsecrets.ResolvedSecrets
	if len(req.Spec.SecretRefs) == 0 {
		resolvedSecrets = nibsecrets.NewEmpty()
	} else {
		if e.SecretResolver == nil {
			return errors.New("research: task secret resolver is not configured")
		}
		resolvedSecrets, err = e.SecretResolver.Resolve(ctx, req.Spec.Owner, req.Spec.SecretRefs)
		if err != nil {
			return fmt.Errorf("research: resolve task secrets: %w", err)
		}
		defer resolvedSecrets.Clear()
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
	if e.ToolsFactory != nil {
		factoryTools, cleanup := e.ToolsFactory(plan, payload.ToolDefinitions, resolvedSecrets)
		if cleanup != nil {
			defer func() { _ = cleanup() }()
		}
		if factoryTools != nil {
			tools = factoryTools
		}
	}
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
	handoff := phaseHandoffState{}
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
			if ctrl.UnresolvedCollectionGaps {
				handoff.degraded = true
				if len(handoff.degradedGaps) == 0 {
					handoff.degradedGaps = append([]string(nil), handoff.collectionGaps...)
				}
			}
			return emitTerminalOutcome(emit, now, model.TaskStatusSucceeded, completionDigest(handoff))
		case "failed":
			reason := ctrl.TerminalReason
			if reason == "" || reason == "NONE" {
				reason = "FAILED"
			}
			return emitTerminalOutcome(emit, now, model.TaskStatusFailed, reason)
		case "paused":
			// Raw PAUSED is observable from Execute clients. nib v0.3.0's worker-side
			// process host confirms cooperative pause through the checkpoint handoff
			// path (BlobStore/SaveCheckpoint), which is deferred to Slice 022.
			return emitTerminalOutcome(emit, now, model.TaskStatusPaused, "PAUSED")
		default:
			return fmt.Errorf("research: unexpected phase gate state %q", ctrl.Phase)
		}

		emitProgress("phase:" + phase)
		outcome, err := e.runPhase(ctx, req, plan, payload.WorkspaceDir, payload.PluginLock, phase, tools, handoff, emit, taskID, &progressSeq)
		if err != nil {
			return err
		}
		if phase == PhaseResearch {
			handoff.researchFeedback = ""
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

		if pauseRequested(req.Pause) {
			if _, err := actor.RequestPause(ctx, phasegate.RequestPauseRequest{}); err != nil {
				return fmt.Errorf("research: latch pause before handoff: %w", err)
			}
		}
		transition, err := advanceActorAfterPhase(ctx, actor, plan, phase, outcome, finalQCHook)
		if err != nil {
			return err
		}
		handoff.apply(phase, transition)
	}
}

func completionDigest(handoff phaseHandoffState) string {
	if !handoff.degraded {
		return "COMPLETE"
	}
	gaps := make([]string, 0, len(handoff.degradedGaps)+len(handoff.collectionGaps))
	source := handoff.degradedGaps
	if len(source) == 0 {
		source = handoff.collectionGaps
	}
	for _, gap := range source {
		if text := strings.TrimSpace(gap); text != "" {
			gaps = append(gaps, text)
		}
	}
	if len(gaps) == 0 {
		return "DEGRADED"
	}
	return "DEGRADED: " + strings.Join(gaps, "; ")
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

type phaseTransition struct {
	collectionGaps      []string
	collectionGapsSet   bool
	researchFeedback    string
	researchFeedbackSet bool
	degraded            bool
}

func (s *phaseHandoffState) apply(phase string, transition phaseTransition) {
	if transition.collectionGapsSet {
		s.collectionGaps = append([]string(nil), transition.collectionGaps...)
	}
	if transition.researchFeedbackSet {
		s.researchFeedback = transition.researchFeedback
	}
	if transition.degraded {
		s.degraded = true
		if len(transition.collectionGaps) > 0 {
			s.degradedGaps = append([]string(nil), transition.collectionGaps...)
		}
	}
	if phase == PhaseResearch {
		s.researchFeedback = ""
		s.collectionGaps = nil
	}
}

func advanceActorAfterPhase(
	ctx context.Context,
	actor *phasegate.ResearchPhaseGateActor,
	plan modulespec.ResearchPlan,
	phase string,
	outcome session.PhaseOutcome,
	finalQCHook FinalQCHook,
) (phaseTransition, error) {
	var transition phaseTransition
	switch phase {
	case PhaseCollection:
		if _, err := actor.CompleteCollection(ctx, phasegate.CompleteCollectionRequest{}); err != nil {
			return transition, fmt.Errorf("research: complete collection: %w", err)
		}
	case PhaseCollectionQC:
		verdict := extractVerdict(outcome, "needs_more", "sufficient")
		if verdict == "" {
			return transition, fmt.Errorf("research: collection QC outcome does not contain an exact needs_more or sufficient verdict")
		}
		resp, err := actor.SubmitCollectionQC(ctx, phasegate.CollectionQCRequest{Verdict: verdict})
		if err != nil {
			return transition, fmt.Errorf("research: submit collection qc: %w", err)
		}
		transition.collectionGapsSet = true
		transition.degraded = resp.UnresolvedCollectionGaps
		if verdict == "needs_more" {
			transition.collectionGaps = extractCollectionGaps(outcome)
		} else {
			transition.collectionGaps = nil
		}
	case PhaseResearch:
		if _, err := actor.CompleteResearch(ctx, phasegate.CompleteResearchRequest{}); err != nil {
			return transition, fmt.Errorf("research: complete research: %w", err)
		}
	case PhaseFinalQC:
		verdict, feedback, err := finalQCHook.AfterFinalQC(ctx, plan, outcome)
		if err != nil {
			return transition, fmt.Errorf("research: final qc hook: %w", err)
		}
		verdict, err = normalizeFinalQCVerdict(verdict)
		if err != nil {
			return transition, err
		}
		if _, err := actor.SubmitFinalQC(ctx, phasegate.FinalQCRequest{Verdict: verdict}); err != nil {
			return transition, fmt.Errorf("research: submit final qc: %w", err)
		}
		transition.researchFeedbackSet = true
		if verdict == "revise" {
			transition.researchFeedback = strings.TrimSpace(feedback)
		}
	}
	ctrl, _ := actor.Snapshot()
	if strings.EqualFold(ctrl.Phase, "REVISE_TRIAGE") {
		if _, err := actor.SubmitTriage(ctx, phasegate.ReviseTriageRequest{Verdict: "HAS_BLOCKER"}); err != nil {
			return transition, fmt.Errorf("research: default revise triage: %w", err)
		}
	}
	return transition, nil
}

func normalizeFinalQCVerdict(verdict string) (string, error) {
	normalized := strings.ToLower(strings.TrimSpace(verdict))
	if normalized == "pass" || normalized == "revise" {
		return normalized, nil
	}
	return "", fmt.Errorf("research: final QC verdict %q is not an exact pass or revise token", verdict)
}

func (e *ResearchExecutor) runPhase(
	ctx context.Context,
	req *taskapi.ExecutionRequest,
	plan modulespec.ResearchPlan,
	workDir string,
	pluginLock *nibharness.PluginLockFile,
	phase string,
	tools PhaseToolRegistry,
	handoff phaseHandoffState,
	emit *taskapi.EventEmitter,
	taskID string,
	progressSeq *atomic.Uint64,
) (outcome session.PhaseOutcome, err error) {
	customSpecs, customHandlers, err := tools.ToolsForPhase(ctx, phase, plan, workDir)
	if err != nil {
		return session.PhaseOutcome{}, fmt.Errorf("research: build tools for phase %q: %w", phase, err)
	}
	if err := validateRegistryToolNames(customSpecs, customHandlers); err != nil {
		return session.PhaseOutcome{}, fmt.Errorf("research: build tools for phase %q: %w", phase, err)
	}
	mcpServers, err := phaseMCPServers(tools, phase, plan)
	if err != nil {
		return session.PhaseOutcome{}, fmt.Errorf("research: build MCP servers for phase %q: %w", phase, err)
	}
	phaseHarness, phaseProvider, phaseModel := phaseExecution(plan, phase)
	sessionProvider, err := phaseRuntimeProvider(phaseProvider, phaseModel)
	if err != nil {
		return session.PhaseOutcome{}, err
	}
	harnessOptionsJSON, err := marshalHarnessOptions(phaseHarness.Options)
	if err != nil {
		return session.PhaseOutcome{}, fmt.Errorf("research: encode harness options for phase %q: %w", phase, err)
	}
	openReq := PhaseOpenRequest{
		Phase:        phase,
		Harness:      phaseHarness,
		Provider:     phaseProvider,
		Model:        phaseModel,
		Sandbox:      plan.Sandbox.Clone(),
		WorkspaceDir: workDir,
	}
	if pluginLock != nil {
		openReq.PluginLock = *pluginLock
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
	if caps, capsErr := opener.Capabilities(ctx); capsErr == nil {
		blocked = ExpandBlockedToolsForCapabilities(blocked, caps)
	}
	wrapped := WrapClosedWorldOpener(opener, blocked)
	wrapped = NewContextGovernor(
		wrapped,
		int64(plan.Config.ContextGovernor.ContextWindow),
		int64(plan.Config.ContextGovernor.AutoCompactTokenLimit),
	)

	initialPrompt := phasePrompt(plan, phase, handoff)
	readOnly := IsReadOnlyPhase(phase)
	sessionWorkDir := sessionWorkingDirectory(plan, workDir)
	baseSession := runtime.SessionConfig{
		Model:                 phaseModel,
		Profile:               plan.Config.Profile,
		SystemPrompt:          plan.Config.SystemPrompt,
		WorkingDirectory:      sessionWorkDir,
		HarnessOptionsJSON:    harnessOptionsJSON,
		Provider:              sessionProvider,
		ContextWindowTokens:   int64(plan.Config.ContextGovernor.ContextWindow),
		AutoCompactTokenLimit: int64(plan.Config.ContextGovernor.AutoCompactTokenLimit),
		MCPServers:            mcpServers,
		ExcludedTools: runtime.ToolFilter{
			Configured: true,
			Names:      append([]string(nil), blocked...),
		},
	}
	phaseCfg := session.GenericPhaseConfig{
		Opener:                 wrapped,
		BaseSession:            baseSession,
		Prompt:                 initialPrompt,
		WorkspaceProbe:         newHostWorkspaceProbe(workDir),
		SeedWorkspaceBaseline:  true,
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
			return buildPhaseProtocolTools(gates, phase, tools, customSpecs, customHandlers)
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

func phaseMCPServers(tools PhaseToolRegistry, phase string, plan modulespec.ResearchPlan) ([]runtime.MCPServerConfig, error) {
	if strings.ToLower(strings.TrimSpace(phase)) != PhaseCollection {
		return []runtime.MCPServerConfig{}, nil
	}
	provider, ok := tools.(PhaseMCPServerProvider)
	if !ok {
		return []runtime.MCPServerConfig{}, nil
	}
	servers, err := provider.SessionMCPServers(phase, plan)
	if err != nil {
		return nil, err
	}
	if servers == nil {
		return []runtime.MCPServerConfig{}, nil
	}
	return servers, nil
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
		phaseProvider = resolvePhaseProvider(plan.CollectionProvider, collectionProviderOverrideRef(plan), plan.Provider)
	case PhaseCollectionQC:
		if plan.CollectionQCPhase != nil {
			if plan.CollectionQCPhase.Harness != nil {
				phaseHarness = plan.CollectionQCPhase.Harness.Clone()
			}
			if plan.CollectionQCPhase.Model != "" {
				phaseModel = plan.CollectionQCPhase.Model
			}
		}
		phaseProvider = resolvePhaseProvider(plan.CollectionQCProvider, collectionQCProviderOverrideRef(plan), plan.Provider)
	case PhaseFinalQC:
		if plan.QCPhase != nil {
			if plan.QCPhase.Harness != nil {
				phaseHarness = plan.QCPhase.Harness.Clone()
			}
			if plan.QCPhase.Model != "" {
				phaseModel = plan.QCPhase.Model
			}
		}
		phaseProvider = resolvePhaseProvider(plan.QCProvider, qcProviderOverrideRef(plan), plan.Provider)
	}
	return phaseHarness, phaseProvider, phaseModel
}

func resolvePhaseProvider(resolved *provider.Config, overrideRef config.OptionalRef, fallback *provider.Config) *provider.Config {
	if resolved != nil {
		return resolved
	}
	switch overrideRef.State {
	case config.RefExplicitNull, config.RefAddress:
		return nil
	default:
		return fallback
	}
}

func effectiveProviderRef(value cty.Value, ref config.OptionalRef) config.OptionalRef {
	if ref.State != config.RefUnset {
		return ref
	}
	if value == cty.NilVal || value.Type().Equals(cty.NilType) {
		return ref
	}
	if value.IsNull() {
		return config.OptionalRef{State: config.RefExplicitNull}
	}
	return ref
}

func collectionProviderOverrideRef(plan modulespec.ResearchPlan) config.OptionalRef {
	var ref config.OptionalRef
	if plan.Config.Collection != nil {
		ref = effectiveProviderRef(plan.Config.Collection.ModelProvider, plan.Config.Collection.ModelProviderRef)
	}
	if ref.State == config.RefUnset {
		ref = effectiveProviderRef(plan.Config.CollectionModelProvider, plan.Config.CollectionModelProviderRef)
	}
	return ref
}

func collectionQCProviderOverrideRef(plan modulespec.ResearchPlan) config.OptionalRef {
	if plan.Config.CollectionQC == nil {
		return config.OptionalRef{}
	}
	return effectiveProviderRef(plan.Config.CollectionQC.ModelProvider, plan.Config.CollectionQC.ModelProviderRef)
}

func qcProviderOverrideRef(plan modulespec.ResearchPlan) config.OptionalRef {
	if plan.Config.QC == nil {
		return config.OptionalRef{}
	}
	return effectiveProviderRef(plan.Config.QC.ModelProvider, plan.Config.QC.ModelProviderRef)
}

// phaseRuntimeProvider materializes the selected provider for the v2 OpenSession RPC.
// AutoMTLS encrypts the transport, but the plugin process still receives these materialized
// credentials; SessionConfig.LLMProxy is intentionally not wired in Slice 018, so proxy-virtual
// credentials belong to later proxy integration.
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

func phasePrompt(plan modulespec.ResearchPlan, phase string, handoff phaseHandoffState) string {
	var prompt string
	if plan.Config.Prompt != nil && strings.TrimSpace(*plan.Config.Prompt) != "" {
		prompt = strings.TrimSpace(*plan.Config.Prompt)
	} else {
		prompt = fmt.Sprintf("Execute the %s phase.", phase)
	}
	if (phase == PhaseCollection || phase == PhaseResearch) && len(handoff.collectionGaps) > 0 {
		prompt += "\n\nUnresolved collection gaps:\n- " + strings.Join(handoff.collectionGaps, "\n- ")
	}
	if phase == PhaseResearch && strings.TrimSpace(handoff.researchFeedback) != "" {
		prompt += "\n\nFinal QC revision feedback:\n" + strings.TrimSpace(handoff.researchFeedback)
	}
	return prompt
}

func sessionWorkingDirectory(plan modulespec.ResearchPlan, hostWorkDir string) string {
	if plan.Sandbox != nil {
		runtimeName := strings.ToLower(strings.TrimSpace(plan.Sandbox.Runtime))
		if runtimeName != "" && runtimeName != "host" && runtimeName != "local" {
			return sandboxruntime.DefaultContainerWorkingDir
		}
	}
	return hostWorkDir
}

func marshalHarnessOptions(options map[string]any) ([]byte, error) {
	if len(options) == 0 {
		return nil, nil
	}
	raw, err := json.Marshal(options)
	if err != nil {
		return nil, err
	}
	return raw, nil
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
	phase string,
	registry PhaseToolRegistry,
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
	if gates != nil {
		gates.RegisterHostToolSpecs(customSpecs)
	}
	metadata := registryToolMetadata(phase, registry, customSpecs, customHandlers)
	for name, handler := range customHandlers {
		if handler == nil {
			continue
		}
		md := metadata[name]
		kind := session.HostToolBusiness
		switch md.Role {
		case PhaseToolRoleReadOnly:
			kind = session.HostToolReadOnly
		case PhaseToolRoleTerminal:
			kind = session.HostToolCompleteWork
		}
		wrapped := wrapRegistryToolHandler(gates, handler, md)
		if gates != nil {
			wrapped = gates.WrapHostTool(name, kind, md.QuotaKey, wrapped)
		}
		handlers[name] = wrapped
	}
	return specs, handlers
}

func validateRegistryToolNames(specs []runtime.HostToolSpec, handlers map[string]runtime.ToolHandler) error {
	reserved := reservedProtocolToolNames()
	for _, spec := range specs {
		name := strings.TrimSpace(spec.Name)
		if _, collision := reserved[name]; collision {
			return fmt.Errorf("registry tool %q collides with a reserved protocol tool name", name)
		}
	}
	for name := range handlers {
		name = strings.TrimSpace(name)
		if _, collision := reserved[name]; collision {
			return fmt.Errorf("registry tool %q collides with a reserved protocol tool name", name)
		}
	}
	return nil
}

func reservedProtocolToolNames() map[string]struct{} {
	names := session.DefaultProtocolToolNames().WithDefaults()
	return map[string]struct{}{
		names.Checkpoint:      {},
		names.Pause:           {},
		names.Complete:        {},
		names.RequestDecision: {},
		names.PauseForHuman:   {},
		names.Escalate:        {},
		names.PostMessage:     {},
	}
}

func registryToolMetadata(
	phase string,
	registry PhaseToolRegistry,
	specs []runtime.HostToolSpec,
	handlers map[string]runtime.ToolHandler,
) map[string]PhaseToolMetadata {
	out := make(map[string]PhaseToolMetadata, len(handlers))
	var provider PhaseToolMetadataProvider
	if typed, ok := registry.(PhaseToolMetadataProvider); ok {
		provider = typed
	}
	specByName := make(map[string]runtime.HostToolSpec, len(specs))
	for _, spec := range specs {
		specByName[strings.TrimSpace(spec.Name)] = spec
	}
	collect := func(name string) {
		name = strings.TrimSpace(name)
		if name == "" {
			return
		}
		md := PhaseToolMetadata{Role: PhaseToolRoleBusiness, QuotaKey: name}
		if provider != nil {
			md = provider.ToolMetadata(phase, name)
		}
		if md.Role == "" {
			md.Role = PhaseToolRoleBusiness
		}
		if md.Role == PhaseToolRoleTerminal {
			md.Terminal = true
		}
		if md.QuotaKey == "" {
			md.QuotaKey = name
		}
		if !md.Terminal && md.Role == PhaseToolRoleBusiness && isTrustedTerminalTool(name, specByName[name]) {
			md.Role = PhaseToolRoleTerminal
			md.Terminal = true
		}
		out[name] = md
	}
	for name := range handlers {
		collect(name)
	}
	for _, spec := range specs {
		if _, exists := out[strings.TrimSpace(spec.Name)]; !exists {
			collect(spec.Name)
		}
	}
	return out
}

func isTrustedTerminalTool(name string, spec runtime.HostToolSpec) bool {
	normalized := strings.ToLower(strings.TrimSpace(name))
	switch normalized {
	case "terminate", "submit_verdict", "submit_qc_verdict", "qc_verdict",
		"collection_qc_verdict", "final_qc_verdict", "complete_phase", "phase_complete":
		return true
	}
	return spec.RequiresNonHostDrain && strings.Contains(normalized, "verdict")
}

func wrapRegistryToolHandler(gates *session.GateController, handler runtime.ToolHandler, metadata PhaseToolMetadata) runtime.ToolHandler {
	if handler == nil {
		return nil
	}
	return func(ctx context.Context, call runtime.ToolInvocation) (runtime.ToolOutput, error) {
		output, err := handler(ctx, call)
		if err != nil {
			return output, err
		}
		if gates != nil && metadata.Terminal && output.ResultType != runtime.HostToolResultFailure {
			raw := strings.TrimSpace(output.TextResultForLLM)
			var resultJSON json.RawMessage
			if json.Valid([]byte(raw)) {
				resultJSON = json.RawMessage(raw)
			}
			gates.CompleteRound(session.PhaseOutcome{
				Status:     session.OutcomeSucceeded,
				Summary:    raw,
				ResultJSON: resultJSON,
				Payload:    parseJSONPayload(raw),
			})
		}
		return output, err
	}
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
	case runtime.EventAssistantMessageDelta, runtime.EventAssistantMessage:
		if text := boundedEventText(ev.Text, 1024); text != "" {
			return "assistant_message: " + text
		}
		return "assistant_message"
	case runtime.EventToolExecutionStart:
		return "tool_start: " + ev.ToolName
	case runtime.EventToolExecutionProgress, runtime.EventToolShellOutput:
		if text := boundedEventText(ev.Text, 1024); text != "" {
			return "tool_progress: " + ev.ToolName + ": " + text
		}
		return "tool_progress: " + ev.ToolName
	case runtime.EventToolExecutionComplete:
		detail := ev.Text
		if len(ev.ResultJSON) > 0 {
			detail = string(ev.ResultJSON)
		}
		if ev.ErrorMessage != "" {
			detail = ev.ErrorMessage
		}
		if text := boundedEventText(detail, 1024); text != "" {
			return "tool_complete: " + ev.ToolName + ": " + text
		}
		return "tool_complete: " + ev.ToolName
	case runtime.EventContextPressure:
		return "context_pressure"
	case runtime.EventCompactionCompleted:
		return "compaction_completed"
	case runtime.EventSessionWarning:
		if text := boundedEventText(ev.Text, 512); text != "" {
			return "session_warning: " + text
		}
		return "session_warning"
	default:
		if text := boundedEventText(ev.Text, 1024); text != "" {
			return fmt.Sprintf("event:%d: %s", ev.Kind, text)
		}
		return fmt.Sprintf("event:%d", ev.Kind)
	}
}

var (
	bearerSecretPattern = regexp.MustCompile(`(?i)(bearer\s+)[A-Za-z0-9._\-]+`)
	keySecretPattern    = regexp.MustCompile(`(?i)((?:api[_-]?key|token|secret|password)\s*[=:]\s*)[^\s,;]+`)
	skSecretPattern     = regexp.MustCompile(`\bsk-[A-Za-z0-9_\-]{8,}\b`)
)

func boundedEventText(text string, limit int) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	text = bearerSecretPattern.ReplaceAllString(text, "${1}[REDACTED]")
	text = keySecretPattern.ReplaceAllString(text, "${1}[REDACTED]")
	text = skSecretPattern.ReplaceAllString(text, "[REDACTED]")
	if limit <= 0 || utf8.RuneCountInString(text) <= limit {
		return text
	}
	runes := []rune(text)
	return string(runes[:limit]) + "...(truncated)"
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
	allowedSet := make(map[string]struct{}, len(allowed))
	for _, want := range allowed {
		allowedSet[strings.ToLower(strings.TrimSpace(want))] = struct{}{}
	}
	for _, candidate := range verdictCandidates(outcome) {
		normalized := strings.ToLower(strings.TrimSpace(candidate))
		if _, ok := allowedSet[normalized]; ok {
			return normalized
		}
		if strings.HasPrefix(normalized, "{") {
			if verdict := extractVerdictFromJSONString(candidate, allowedSet); verdict != "" {
				return verdict
			}
		}
	}
	return ""
}

func extractVerdictFromJSONString(text string, allowed map[string]struct{}) string {
	var decoded any
	if err := json.Unmarshal([]byte(text), &decoded); err != nil {
		return ""
	}
	return findVerdictInValue(decoded, allowed)
}

func findVerdictInValue(value any, allowed map[string]struct{}) string {
	switch typed := value.(type) {
	case map[string]any:
		for _, key := range []string{"verdict", "decision", "status"} {
			if text, ok := typed[key].(string); ok {
				normalized := strings.ToLower(strings.TrimSpace(text))
				if _, allowedToken := allowed[normalized]; allowedToken {
					return normalized
				}
			}
		}
		for _, nested := range typed {
			if verdict := findVerdictInValue(nested, allowed); verdict != "" {
				return verdict
			}
		}
	case []any:
		for _, nested := range typed {
			if verdict := findVerdictInValue(nested, allowed); verdict != "" {
				return verdict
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

func extractCollectionGaps(outcome session.PhaseOutcome) []string {
	var gaps []string
	seen := make(map[string]struct{})
	add := func(text string) {
		text = strings.TrimSpace(text)
		if text == "" {
			return
		}
		normalized := strings.ToLower(text)
		if normalized == "needs_more" || normalized == "sufficient" {
			return
		}
		if _, dup := seen[text]; dup {
			return
		}
		seen[text] = struct{}{}
		gaps = append(gaps, text)
	}
	if outcome.Payload != nil {
		if raw, err := json.Marshal(outcome.Payload); err == nil {
			var decoded any
			if json.Unmarshal(raw, &decoded) == nil {
				collectGapsFromValue(decoded, add)
			}
		} else {
			collectGapsFromValue(outcome.Payload, add)
		}
	}
	if len(outcome.ResultJSON) > 0 {
		var decoded any
		if json.Unmarshal(outcome.ResultJSON, &decoded) == nil {
			collectGapsFromValue(decoded, add)
		} else {
			add(string(outcome.ResultJSON))
		}
	}
	summary := strings.TrimSpace(outcome.Summary)
	if summary != "" {
		if strings.HasPrefix(summary, "{") {
			var decoded any
			if json.Unmarshal([]byte(summary), &decoded) == nil {
				collectGapsFromValue(decoded, add)
			} else {
				add(summary)
			}
		} else {
			add(summary)
		}
	}
	return gaps
}

func collectGapsFromValue(value any, add func(string)) {
	switch typed := value.(type) {
	case string:
		add(typed)
	case []string:
		for _, item := range typed {
			add(item)
		}
	case []any:
		for _, item := range typed {
			collectGapsFromValue(item, add)
		}
	case map[string]any:
		for _, key := range []string{
			"gaps", "unresolved_collection_gaps", "unresolved_gaps", "missing_evidence",
			"missing", "feedback", "required_evidence", "criteria", "payload",
		} {
			if nested, ok := typed[key]; ok {
				collectGapsFromValue(nested, add)
			}
		}
	}
}
