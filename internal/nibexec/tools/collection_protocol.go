package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	artifactpkg "github.com/lonegunmanb/r42/internal/artifact"
	"github.com/lonegunmanb/r42/internal/collection"
	"github.com/lonegunmanb/r42/internal/evidence"
	modulespec "github.com/lonegunmanb/r42/internal/module/spec"
	"github.com/lonegunmanb/r42/internal/nibexec/research"
	researchspec "github.com/lonegunmanb/r42/internal/research/spec"
	corespec "github.com/lonegunmanb/r42/internal/spec"
	"github.com/lonegunmanb/sofa/nib/harness/runtime"
)

const (
	toolSetInformationNeeds  = "r42_set_information_needs"
	toolRegisterArtifact     = "r42_register_artifact"
	toolSaveArtifact         = "r42_save_artifact"
	toolCollectionCheckpoint = "r42_collection_checkpoint"
	toolCollectionQCVerdict  = "r42_collection_qc_verdict"
)

type protocolProvider struct {
	mu                  sync.Mutex
	artifacts           *artifactpkg.Registry
	quotes              *evidence.QuoteRegistry
	authorized          *AuthorizedArtifactSet
	collection          *collection.Context
	collectionWorkspace string
	collectionBatch     int
	lastCheckpoint      *collection.CheckpointOutput
	qcSubmitter         QCLedgerSubmitter
}

func newProtocolProvider() *protocolProvider {
	return &protocolProvider{
		artifacts:  artifactpkg.NewRegistry(),
		quotes:     evidence.NewQuoteRegistry(),
		authorized: NewAuthorizedArtifactSet(),
	}
}

func (p *protocolProvider) registry() *artifactpkg.Registry {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.artifacts == nil {
		p.artifacts = artifactpkg.NewRegistry()
	}
	return p.artifacts
}

func (p *protocolProvider) setArtifactRegistry(registry *artifactpkg.Registry) {
	if registry == nil {
		return
	}
	p.mu.Lock()
	p.artifacts = registry
	if p.collection != nil {
		p.collection.Artifacts = registry
	}
	p.mu.Unlock()
}

func (p *protocolProvider) setQCLedgerSubmitter(submitter QCLedgerSubmitter) {
	p.mu.Lock()
	p.qcSubmitter = submitter
	p.mu.Unlock()
}

func (p *protocolProvider) authorize(id string) {
	p.authorized.Add(id)
}

func (p *protocolProvider) ensureCollectionContext(workspace string, plan modulespec.ResearchPlan) *collection.Context {
	batch := plan.Config.CollectionBatchSize
	if batch <= 0 {
		batch = researchspec.DefaultCollectionBatchSize
	}
	p.mu.Lock()
	if p.collection != nil && p.collectionWorkspace == workspace {
		ctx := p.collection
		p.mu.Unlock()
		p.addCollectionTargets(ctx, workspace, plan)
		return ctx
	}
	if p.collection != nil && len(p.collection.InformationNeeds()) > 0 {
		ctx := p.collection
		p.mu.Unlock()
		p.addCollectionTargets(ctx, workspace, plan)
		return ctx
	}
	if p.artifacts == nil {
		p.artifacts = artifactpkg.NewRegistry()
	}
	ctx := collection.NewContextWithArtifactRegistry(workspace, batch, plan.Config.MaxCollectionRounds, p.artifacts)
	p.collection = ctx
	p.collectionWorkspace = workspace
	p.collectionBatch = batch
	p.mu.Unlock()
	p.addCollectionTargets(ctx, workspace, plan)
	return ctx
}

func (p *protocolProvider) addCollectionTargets(ctx *collection.Context, workspace string, plan modulespec.ResearchPlan) {
	if ctx == nil {
		return
	}
	for _, declared := range plan.Config.Artifacts {
		path := strings.TrimSpace(declared.Path)
		if path == "" {
			continue
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(workspace, path)
		}
		absolute, err := filepath.Abs(path)
		if err != nil {
			continue
		}
		_ = ctx.AddArtifactTarget(absolute, declared.Type == researchspec.ArtifactTypeDirectory)
	}
}

func (p *protocolProvider) syncPlanArtifacts(workspace string, plan modulespec.ResearchPlan) {
	registry := p.registry()
	for _, declared := range plan.Config.Artifacts {
		record, err := registry.Declare(workspace, declared)
		if err != nil {
			continue
		}
		p.authorized.Add(record.ID)
	}
}

func (p *protocolProvider) syncAuthorizedFromRegistry(workspace string) {
	registry := p.registry()
	seen := make(map[string]struct{})
	for _, purpose := range []artifactpkg.Purpose{artifactpkg.PurposeOutput, artifactpkg.PurposeEvidence} {
		for _, record := range registry.RecordsByPurpose(purpose) {
			if _, exists := seen[record.ID]; exists {
				continue
			}
			seen[record.ID] = struct{}{}
			if !pathWithinRoot(workspace, record.Path) {
				continue
			}
			p.authorized.Add(record.ID)
			if record.Type == researchspec.ArtifactTypeDirectory {
				files, err := registry.ListDirectoryFiles(record.ID)
				if err == nil {
					for _, file := range files {
						p.authorized.Add(file.ID)
					}
				}
			}
		}
	}
}

func (p *protocolProvider) setLastCheckpoint(output collection.CheckpointOutput) {
	cloned := output
	cloned.ArtifactIDs = append([]string(nil), output.ArtifactIDs...)
	cloned.NeedDispositions = append([]collection.NeedDisposition(nil), output.NeedDispositions...)
	p.mu.Lock()
	p.lastCheckpoint = &cloned
	p.mu.Unlock()
}

func (p *protocolProvider) lastCheckpointOutput() (collection.CheckpointOutput, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.lastCheckpoint == nil {
		return collection.CheckpointOutput{}, false
	}
	cloned := *p.lastCheckpoint
	cloned.ArtifactIDs = append([]string(nil), p.lastCheckpoint.ArtifactIDs...)
	cloned.NeedDispositions = append([]collection.NeedDisposition(nil), p.lastCheckpoint.NeedDispositions...)
	return cloned, true
}

func (p *protocolProvider) qcSubmitterValue() QCLedgerSubmitter {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.qcSubmitter
}

// ToolsForPhase implements ProtocolToolProvider for the 019b tools.
func (p *protocolProvider) ToolsForPhase(
	ctx context.Context,
	phase string,
	plan modulespec.ResearchPlan,
	workDir string,
) ([]runtime.HostToolSpec, map[string]runtime.ToolHandler, error) {
	_ = ctx
	normalized := normalizePhase(phase)
	switch normalized {
	case research.PhaseCollection:
		p.syncPlanArtifacts(workDir, plan)
		collectionContext := p.ensureCollectionContext(workDir, plan)
		specs, handlers, err := p.collectionProtocolToolSet(collectionContext)
		if err != nil {
			return nil, nil, err
		}
		projectionSpecs, projectionHandlers, err := p.projectionToolSet()
		if err != nil {
			return nil, nil, err
		}
		for name, handler := range handlers {
			handlers[name] = wrapCollectionRoundGate(collectionContext, handler)
		}
		for _, spec := range projectionSpecs {
			specs = append(specs, spec)
			handlers[spec.Name] = wrapCollectionRoundGate(collectionContext, projectionHandlers[spec.Name])
		}
		return specs, handlers, nil
	case research.PhaseCollectionQC:
		p.syncPlanArtifacts(workDir, plan)
		p.syncAuthorizedFromRegistry(workDir)
		collectionContext := p.ensureCollectionContext(workDir, plan)
		specs, handlers, err := p.projectionToolSet()
		if err != nil {
			return nil, nil, err
		}
		expandSpec, expandHandler, err := p.qcExpandQuoteTool()
		if err != nil {
			return nil, nil, err
		}
		specs = append(specs, expandSpec)
		handlers[expandSpec.Name] = expandHandler
		readSpec, readHandler := readInformationNeedsToolSpec(collectionContext)
		specs = append(specs, readSpec)
		handlers[readSpec.Name] = readHandler
		verdictSpec, verdictHandler := p.collectionQCVerdictTool(collectionContext)
		specs = append(specs, verdictSpec)
		handlers[verdictSpec.Name] = verdictHandler
		return specs, handlers, nil
	case research.PhaseResearch:
		p.syncPlanArtifacts(workDir, plan)
		p.syncAuthorizedFromRegistry(workDir)
		return p.projectionToolSet()
	case research.PhaseFinalQC:
		p.syncPlanArtifacts(workDir, plan)
		p.syncAuthorizedFromRegistry(workDir)
		specs, handlers, err := p.projectionToolSet()
		if err != nil {
			return nil, nil, err
		}
		expandSpec, expandHandler, err := p.qcExpandQuoteTool()
		if err != nil {
			return nil, nil, err
		}
		specs = append(specs, expandSpec)
		handlers[expandSpec.Name] = expandHandler
		if submitter := p.qcSubmitterValue(); submitter != nil {
			submitSpec, submitHandler, err := p.submitFinalQCTool(submitter)
			if err != nil {
				return nil, nil, err
			}
			specs = append(specs, submitSpec)
			handlers[submitSpec.Name] = submitHandler
		}
		return specs, handlers, nil
	default:
		return nil, nil, nil
	}
}

func (p *protocolProvider) collectionProtocolToolSet(collectionContext *collection.Context) ([]runtime.HostToolSpec, map[string]runtime.ToolHandler, error) {
	specs := make([]runtime.HostToolSpec, 0, 5)
	handlers := make(map[string]runtime.ToolHandler, 5)
	add := func(name, description string, schema map[string]any, handler runtime.ToolHandler) error {
		encoded, err := json.Marshal(schema)
		if err != nil {
			return err
		}
		specs = append(specs, runtime.HostToolSpec{Name: name, Description: description, ParametersJSONSchema: encoded})
		handlers[name] = handler
		return nil
	}
	setNeeds := collection.NewInformationNeedsHandler(collectionContext)
	if err := add(toolSetInformationNeeds,
		"Before any collection or artifact-writing tool call, freeze this Collection task's complete search plan. List every information need and its objective stop conditions. R42 assigns canonical IDs. This successful call is permanent: later rounds may not add, edit, rename, delete, or split needs or conditions.",
		toolObjectSchema(map[string]any{
			"information_needs": map[string]any{"type": "array", "items": toolObjectSchema(map[string]any{
				"question": map[string]any{"type": "string", "description": "The fixed question Collection will investigate"},
				"stop_conditions": map[string]any{"type": "array", "items": toolObjectSchema(map[string]any{
					"condition": map[string]any{"type": "string", "description": "Evidence condition that makes this question sufficient"},
				}, []string{"condition"})},
			}, []string{"question", "stop_conditions"})},
		}, []string{"information_needs"}),
		func(ctx context.Context, call runtime.ToolInvocation) (runtime.ToolOutput, error) {
			_ = ctx
			var args collection.InformationNeedsArgs
			if err := decodeToolArguments(call.ArgumentsJSON, &args); err != nil {
				return encodeToolRejection[collection.InformationNeedsOutput]("invalid_arguments", err.Error()), nil
			}
			return encodeToolResponse(setNeeds.Set(args)), nil
		},
	); err != nil {
		return nil, nil, err
	}
	readSpec, readHandler := readInformationNeedsToolSpec(collectionContext)
	specs = append(specs, readSpec)
	handlers[readSpec.Name] = readHandler
	register := collection.NewRegisterHandler(collectionContext)
	if err := add(toolRegisterArtifact,
		"Register an existing workspace evidence artifact path or retained source tool call result. Optional source may be a URL or any other source identifier; when supplied, it is added as a compatible Source header only if the artifact has no non-empty Source or legacy URL header. Do not call this after r42_save_artifact because that tool already registers its saved artifact.",
		toolObjectSchema(map[string]any{
			"path":                map[string]any{"type": "string"},
			"source_tool_call_id": map[string]any{"type": "string"},
			"source":              map[string]any{"type": "string", "description": "Optional source identifier; may be a URL or a non-URL value"},
			"description":         map[string]any{"type": "string", "description": "Optional concise semantic summary of what this evidence artifact contains"},
		}, nil),
		func(ctx context.Context, call runtime.ToolInvocation) (runtime.ToolOutput, error) {
			_ = ctx
			var args collection.RegisterArgs
			if err := decodeToolArguments(call.ArgumentsJSON, &args); err != nil {
				return encodeToolRejection[collection.RegistrationOutput]("invalid_arguments", err.Error()), nil
			}
			resp := register.Register(args)
			if resp.Accepted && resp.Output != nil {
				p.authorized.Add(resp.Output.ID)
			}
			return encodeToolResponse(resp), nil
		},
	); err != nil {
		return nil, nil, err
	}
	if err := add(toolSaveArtifact,
		"Save and register complete source material as Markdown at a declared evidence artifact file target or below a declared evidence artifact directory target, then return path and artifact_id. source is required and may be a URL or any other source identifier; it is written to the artifact header. Provide description when possible to summarize the artifact's semantic contents for downstream research planning. After a successful call, use the returned artifact_id directly. Do not call r42_register_artifact for the returned path. When the Collection batch gate is reached, next_action will be r42_collection_checkpoint; call it before acquiring more sources.",
		toolObjectSchema(map[string]any{
			"artifact_path": map[string]any{"type": "string", "description": "Absolute or workspace-relative .md path at a declared evidence artifact file target or below a declared evidence artifact directory target"},
			"content":       map[string]any{"type": "string", "description": "Complete source material in Markdown"},
			"source":        map[string]any{"type": "string", "description": "Non-empty source identifier; may be a URL or a non-URL value"},
			"description":   map[string]any{"type": "string", "description": "Optional concise semantic summary of what the saved source material contains"},
		}, []string{"artifact_path", "content", "source"}),
		func(ctx context.Context, call runtime.ToolInvocation) (runtime.ToolOutput, error) {
			_ = ctx
			var args saveArtifactArgs
			if err := decodeToolArguments(call.ArgumentsJSON, &args); err != nil {
				return encodeToolRejection[saveArtifactOutput]("invalid_arguments", err.Error()), nil
			}
			return p.saveCollectionArtifact(collectionContext, args), nil
		},
	); err != nil {
		return nil, nil, err
	}
	checkpoint := collection.NewCheckpointHandler(collectionContext)
	if err := add(toolCollectionCheckpoint,
		"Exactly once in each Collection round, submit all unreviewed evidence artifacts and one continue or stalled disposition for every active information need. Read active_information_need_states first when unsure of canonical IDs. Provide empty_reason only when there are no pending evidence artifacts.",
		toolObjectSchema(map[string]any{
			"empty_reason": map[string]any{"type": "string"},
			"need_dispositions": map[string]any{"type": "array", "items": toolObjectSchema(map[string]any{
				"information_need_id": map[string]any{"type": "string"},
				"search_disposition":  map[string]any{"type": "string", "enum": []string{"continue", "stalled"}},
			}, []string{"information_need_id", "search_disposition"})},
		}, []string{"need_dispositions"}),
		func(ctx context.Context, call runtime.ToolInvocation) (runtime.ToolOutput, error) {
			_ = ctx
			var args collection.CheckpointArgs
			if err := decodeToolArguments(call.ArgumentsJSON, &args); err != nil {
				return encodeToolRejection[collection.CheckpointOutput]("invalid_arguments", err.Error()), nil
			}
			resp := checkpoint.Submit(args)
			if resp.Accepted && resp.Output != nil {
				p.setLastCheckpoint(*resp.Output)
			}
			return encodeToolResponse(resp), nil
		},
	); err != nil {
		return nil, nil, err
	}
	return specs, handlers, nil
}

type saveArtifactArgs struct {
	ArtifactPath string `json:"artifact_path"`
	Content      string `json:"content"`
	Source       string `json:"source"`
	Description  string `json:"description"`
}

type saveArtifactOutput struct {
	Path       string `json:"path"`
	ArtifactID string `json:"artifact_id"`
	NextAction string `json:"next_action,omitempty"`
}

func (p *protocolProvider) saveCollectionArtifact(collectionContext *collection.Context, args saveArtifactArgs) runtime.ToolOutput {
	if collectionContext == nil {
		return encodeToolRejection[saveArtifactOutput]("context_validation", "collection context is required")
	}
	if err := collectionContext.BeginWorkflow(); err != nil {
		return encodeToolRejection[saveArtifactOutput]("context_validation", err.Error())
	}
	release, err := collectionContext.BeginCollectionToolCall()
	if err != nil {
		return encodeToolRejection[saveArtifactOutput]("collection_tool_gate", err.Error())
	}
	defer release()
	issues := make([]corespec.Issue, 0, 3)
	path, validPath := collectionArtifactPath(collectionContext, args.ArtifactPath)
	if !validPath {
		issues = append(issues, corespec.Issue{
			Code: "artifact_path", Message: "artifact_path must be a .md path at a declared evidence artifact file target or below a declared evidence artifact directory target",
		})
	}
	source := strings.Join(strings.Fields(args.Source), " ")
	if source == "" {
		issues = append(issues, corespec.Issue{Code: "artifact_source", Message: "source must not be empty"})
	}
	if strings.TrimSpace(args.Content) == "" {
		issues = append(issues, corespec.Issue{Code: "artifact_content", Message: "content must not be empty"})
	}
	if len(issues) > 0 {
		return encodeToolResponse(corespec.ToolResponse[saveArtifactOutput]{Issues: issues})
	}
	writer, err := evidence.NewMarkdownWriter(collectionContext.Workspace)
	if err != nil {
		return encodeToolRejection[saveArtifactOutput]("artifact_write_failed", err.Error())
	}
	written, err := writer.WriteNew(path, "- Source: "+source+"\n\n"+args.Content)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return encodeToolRejection[saveArtifactOutput]("artifact_write_failed", "artifact_path already exists; use a new path")
		}
		return encodeToolRejection[saveArtifactOutput]("artifact_write_failed", err.Error())
	}
	registration := collection.NewRegisterHandler(collectionContext).Register(collection.RegisterArgs{
		Path: written, Description: args.Description,
	})
	if !registration.Accepted || registration.Output == nil {
		return encodeToolResponse(corespec.ToolResponse[saveArtifactOutput]{Issues: registration.Issues})
	}
	p.authorized.Add(registration.Output.ID)
	output := saveArtifactOutput{
		Path:       registration.Output.Path,
		ArtifactID: registration.Output.ID,
	}
	if collectionContext.State.CheckpointPending() {
		output.NextAction = toolCollectionCheckpoint
	}
	return encodeToolResponse(corespec.ToolResponse[saveArtifactOutput]{Accepted: true, Output: &output})
}

func collectionArtifactPath(collectionContext *collection.Context, raw string) (string, bool) {
	if collectionContext == nil || strings.TrimSpace(collectionContext.Workspace) == "" || strings.TrimSpace(raw) == "" {
		return "", false
	}
	path := filepath.Clean(strings.TrimSpace(raw))
	if !filepath.IsAbs(path) {
		path = filepath.Join(collectionContext.Workspace, path)
	}
	absolute, err := filepath.Abs(path)
	if err != nil || !strings.HasSuffix(strings.ToLower(absolute), ".md") {
		return "", false
	}
	return absolute, collectionContext.AllowsArtifactPath(absolute)
}

func readInformationNeedsToolSpec(collectionContext *collection.Context) (runtime.HostToolSpec, runtime.ToolHandler) {
	type output struct {
		ActiveInformationNeedStates []collection.ActiveInformationNeedState `json:"active_information_need_states"`
	}
	schema, _ := json.Marshal(toolObjectSchema(map[string]any{}, nil))
	spec := runtime.HostToolSpec{
		Name: collection.ReadInformationNeedsToolName,
		Description: "Read the current active frozen information needs and their canonical IDs. " +
			"Call this after context compaction or whenever a checkpoint or Collection QC verdict rejects an information_need_id.",
		ParametersJSONSchema: schema,
	}
	handler := func(ctx context.Context, call runtime.ToolInvocation) (runtime.ToolOutput, error) {
		_ = ctx
		_ = call
		if collectionContext == nil {
			return encodeToolRejection[output]("context_validation", "collection context is required"), nil
		}
		result := output{ActiveInformationNeedStates: collectionContext.ActiveInformationNeedStates()}
		return encodeToolResponse(corespec.ToolResponse[output]{Accepted: true, Output: &result}), nil
	}
	return spec, handler
}

type collectionQCVerdictArgs struct {
	Assessments []collection.QCAssessment `json:"assessments"`
}

type collectionQCVerdictOutput struct {
	Verdict                  string                              `json:"verdict"`
	AllTerminal              bool                                `json:"all_terminal"`
	Outcomes                 []collection.InformationNeedOutcome `json:"outcomes"`
	CollectionLimitExhausted bool                                `json:"collection_limit_exhausted"`
	UnresolvedCollectionGaps []string                            `json:"unresolved_collection_gaps,omitempty"`
}

func (p *protocolProvider) collectionQCVerdictTool(collectionContext *collection.Context) (runtime.HostToolSpec, runtime.ToolHandler) {
	schema, _ := json.Marshal(toolObjectSchema(map[string]any{
		"assessments": map[string]any{"type": "array", "items": toolObjectSchema(map[string]any{
			"information_need_id":       map[string]any{"type": "string"},
			"status":                    map[string]any{"type": "string", "enum": []string{"sufficient", "needs_more"}},
			"unsatisfied_condition_ids": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"evidence_progress":         map[string]any{"type": "string", "enum": []string{"material", "none"}},
		}, []string{"information_need_id", "status", "unsatisfied_condition_ids", "evidence_progress"})},
	}, []string{"assessments"}))
	spec := runtime.HostToolSpec{
		Name: toolCollectionQCVerdict,
		Description: "Exactly once in each Collection QC round, assess every active information need against only its frozen stop-condition IDs. " +
			"sufficient lists no unsatisfied conditions; needs_more lists the remaining IDs. After the first QC round, remaining IDs must be a subset of the previous round; never introduce, reopen, rename, or restate conditions. evidence_progress is material only when this checkpoint materially improves the need.",
		ParametersJSONSchema: schema,
	}
	handler := func(ctx context.Context, call runtime.ToolInvocation) (runtime.ToolOutput, error) {
		_ = ctx
		if collectionContext == nil {
			return encodeTerminalResponse(corespec.ToolResponse[collectionQCVerdictOutput]{Issues: []corespec.Issue{{Code: "context_validation", Message: "collection context is required"}}}), nil
		}
		var args collectionQCVerdictArgs
		if err := decodeToolArguments(call.ArgumentsJSON, &args); err != nil {
			return encodeTerminalResponse(corespec.ToolResponse[collectionQCVerdictOutput]{Issues: []corespec.Issue{{Code: "invalid_arguments", Message: err.Error()}}}), nil
		}
		checkpoint, ok := p.lastCheckpointOutput()
		if !ok {
			return encodeTerminalResponse(corespec.ToolResponse[collectionQCVerdictOutput]{Issues: []corespec.Issue{{
				Code: "collection_checkpoint_required", Message: "r42_collection_checkpoint must be accepted before r42_collection_qc_verdict",
			}}}), nil
		}
		hasNewArtifacts := collectionContext.LastRoundHadArtifacts()
		if issues := collectionContext.ValidateQCAssessments(args.Assessments, hasNewArtifacts); len(issues) > 0 {
			return encodeTerminalResponse(corespec.ToolResponse[collectionQCVerdictOutput]{Issues: issues}), nil
		}
		result := collectionContext.ApplyQCAssessments(
			checkpoint.NeedDispositions,
			args.Assessments,
			collectionContext.State.CollectionLimitExhausted(),
			hasNewArtifacts,
		)
		if !result.Accepted {
			return encodeTerminalResponse(corespec.ToolResponse[collectionQCVerdictOutput]{Issues: result.Issues}), nil
		}
		if encoded, err := json.Marshal(result.Outcomes); err == nil {
			collectionContext.State.SetInformationNeedOutcomes(encoded)
		}
		for _, id := range checkpoint.ArtifactIDs {
			_ = collectionContext.MarkEvidenceReviewed(id)
		}
		verdict := "needs_more"
		if result.AllTerminal {
			verdict = "sufficient"
		}
		output := collectionQCVerdictOutput{
			Verdict:                  verdict,
			AllTerminal:              result.AllTerminal,
			Outcomes:                 result.Outcomes,
			CollectionLimitExhausted: collectionContext.State.CollectionLimitExhausted(),
		}
		if verdict == "needs_more" {
			for _, state := range collectionContext.ActiveInformationNeedStates() {
				gap := fmt.Sprintf("%s: %s", state.InformationNeed.ID, state.InformationNeed.Question)
				if len(state.UnsatisfiedConditionIDs) > 0 {
					gap += " (unsatisfied: " + strings.Join(state.UnsatisfiedConditionIDs, ", ") + ")"
				}
				output.UnresolvedCollectionGaps = append(output.UnresolvedCollectionGaps, gap)
			}
			collectionContext.BeginNextCollectionRound()
		}
		return encodeTerminalResponse(corespec.ToolResponse[collectionQCVerdictOutput]{Accepted: true, Output: &output}), nil
	}
	return spec, handler
}

// WrapCollectionAcquisitionTools gates Collection acquisition host tools behind
// the frozen plan, round gate, and batch acquisition gate, and retains each
// successful result so r42_register_artifact can register it later.
func WrapCollectionAcquisitionTools(handlers map[string]runtime.ToolHandler, collectionContext *collection.Context) map[string]runtime.ToolHandler {
	if handlers == nil {
		return nil
	}
	wrapped := make(map[string]runtime.ToolHandler, len(handlers))
	for name, handler := range handlers {
		if handler == nil {
			wrapped[name] = nil
			continue
		}
		inner := handler
		wrapped[name] = func(ctx context.Context, call runtime.ToolInvocation) (runtime.ToolOutput, error) {
			if collectionContext == nil {
				return collectionDenial("context_validation", errors.New("collection context is required")), nil
			}
			if err := collectionContext.BeginWorkflow(); err != nil {
				return collectionDenial("context_validation", err), nil
			}
			if err := collectionContext.CollectionRoundGate(); err != nil {
				return collectionDenial("collection_round_complete", err), nil
			}
			if err := collectionContext.CollectionToolGate(); err != nil {
				return collectionDenial("collection_tool_gate", err), nil
			}
			release, err := collectionContext.BeginCollectionToolCall()
			if err != nil {
				return collectionDenial("collection_tool_gate", err), nil
			}
			defer release()
			if err := collectionContext.Gate().Acquire(); err != nil {
				return collectionDenial("checkpoint_pending", err), nil
			}
			output, err := inner(ctx, call)
			if err != nil {
				return output, err
			}
			if call.ToolCallID != "" && output.ResultType == runtime.HostToolResultSuccess && output.TextResultForLLM != "" {
				if retainErr := collectionContext.Artifacts.RetainToolResult(call.ToolCallID, output.TextResultForLLM); retainErr != nil {
					return toolOutputFailure(retainErr.Error()), retainErr
				}
			}
			return output, nil
		}
	}
	return wrapped
}

func collectionDenial(code string, cause error) runtime.ToolOutput {
	encoded, _ := json.Marshal(corespec.ToolResponse[struct{}]{
		Issues: []corespec.Issue{{Code: code, Message: cause.Error()}},
	})
	return runtime.ToolOutput{
		ResultType:       runtime.HostToolResultFailure,
		TextResultForLLM: string(encoded),
		HandlerError:     cause.Error(),
	}
}

// PreToolUseHook gates non-host Collection acquisition calls (for example MCP
// or web tools) before they execute. It enforces the frozen information-needs
// plan, the round gate, and the pending-checkpoint acquisition gate.
func PreToolUseHook(collectionContext *collection.Context) runtime.PreToolUseHook {
	return func(ctx context.Context, input runtime.PreToolUseInput) (runtime.PreToolUseOutput, error) {
		_ = ctx
		if collectionContext == nil {
			return runtime.PreToolUseOutput{DenyReason: "collection context is required"}, nil
		}
		if err := collectionContext.BeginWorkflow(); err != nil {
			return runtime.PreToolUseOutput{DenyReason: err.Error()}, nil
		}
		if err := collectionContext.CollectionRoundGate(); err != nil {
			return runtime.PreToolUseOutput{DenyReason: err.Error()}, nil
		}
		if input.Category == runtime.ToolCategoryRead || input.Category == runtime.ToolCategoryMeta {
			return runtime.PreToolUseOutput{Allow: true}, nil
		}
		if err := collectionContext.CollectionToolGate(); err != nil {
			return runtime.PreToolUseOutput{DenyReason: err.Error()}, nil
		}
		release, err := collectionContext.BeginCollectionToolCall()
		if err != nil {
			return runtime.PreToolUseOutput{DenyReason: err.Error()}, nil
		}
		defer release()
		if err := collectionContext.Gate().Acquire(); err != nil {
			return runtime.PreToolUseOutput{DenyReason: err.Error()}, nil
		}
		return runtime.PreToolUseOutput{Allow: true}, nil
	}
}

func wrapCollectionRoundGate(collectionContext *collection.Context, handler runtime.ToolHandler) runtime.ToolHandler {
	if handler == nil {
		return nil
	}
	return func(ctx context.Context, call runtime.ToolInvocation) (runtime.ToolOutput, error) {
		if collectionContext == nil {
			return collectionDenial("context_validation", errors.New("collection context is required")), nil
		}
		if err := collectionContext.CollectionRoundGate(); err != nil {
			return collectionDenial("collection_round_complete", err), nil
		}
		return handler(ctx, call)
	}
}
