package tools

import (
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"

	artifactpkg "github.com/lonegunmanb/r42/internal/artifact"
	"github.com/lonegunmanb/r42/internal/collection"
	"github.com/lonegunmanb/r42/internal/config"
	"github.com/lonegunmanb/r42/internal/evidence"
	"github.com/lonegunmanb/r42/internal/mcp"
	modulespec "github.com/lonegunmanb/r42/internal/module/spec"
	"github.com/lonegunmanb/r42/internal/nibexec/research"
	internalplan "github.com/lonegunmanb/r42/internal/plan"
	researchspec "github.com/lonegunmanb/r42/internal/research/spec"
	"github.com/lonegunmanb/r42/internal/tool/document"
	"github.com/lonegunmanb/r42/internal/tool/gotool"
	"github.com/lonegunmanb/r42/internal/tool/starlarktool"
	"github.com/lonegunmanb/sofa/nib/harness/runtime"
	"github.com/lonegunmanb/sofa/nib/redact"
	nibsecrets "github.com/lonegunmanb/sofa/nib/worker/secrets"
)

// ProtocolToolProvider contributes phase-scoped host tools to a task registry.
// Later slices use this extension point to inject Collection, Research, and QC
// protocol tools without coupling this package to their implementations.
type ProtocolToolProvider interface {
	ToolsForPhase(ctx context.Context, phase string, plan modulespec.ResearchPlan, workDir string) ([]runtime.HostToolSpec, map[string]runtime.ToolHandler, error)
}

// ToolDefinitionProvider is an optional ProtocolToolProvider extension that
// supplies the task's declared go_tool and external_tool definitions.
type ToolDefinitionProvider interface {
	ToolDefinitions() map[string]internalplan.ToolSpec
}

// ToolDefinitionSet adapts a task's declared go_tool and external_tool
// definitions to the registry provider extension points.
type ToolDefinitionSet map[string]internalplan.ToolSpec

// ToolDefinitions returns the task-scoped tool definitions.
func (s ToolDefinitionSet) ToolDefinitions() map[string]internalplan.ToolSpec {
	return map[string]internalplan.ToolSpec(s)
}

// ToolsForPhase contributes no additional tools; definitions are attached when
// the registry is constructed.
func (ToolDefinitionSet) ToolsForPhase(context.Context, string, modulespec.ResearchPlan, string) ([]runtime.HostToolSpec, map[string]runtime.ToolHandler, error) {
	return nil, nil, nil
}

// TaskToolRegistry is the per-task host tool registry. It owns the task's
// redactor, quota counters, and inline Go compiler, so callers construct one per
// Execute and invoke the returned cleanup when the task exits.
type TaskToolRegistry struct {
	redactor       *redact.Redactor
	secrets        map[string]string
	compiler       *gotool.Compiler
	compilerErr    error
	providers      []ProtocolToolProvider
	protocol       *protocolProvider
	documentRunner documentRunner
	starlarkRunner starlarkRunner
	externalStderr io.Writer

	mu          sync.RWMutex
	definitions map[string]internalplan.ToolSpec
	quotas      map[string]*toolCallQuota
}

var (
	_ research.PhaseToolRegistry         = (*TaskToolRegistry)(nil)
	_ research.PhaseToolMetadataProvider = (*TaskToolRegistry)(nil)
	_ research.PhaseMCPServerProvider    = (*TaskToolRegistry)(nil)
)

// NewTaskToolRegistry builds a task-scoped host tool registry with its own
// strict redactor, per-phase quota counters, and inline Go compiler. Call the
// returned cleanup when the task exits to release the compiler's temporary
// directory. Task secrets are never stored on a long-lived process singleton.
func NewTaskToolRegistry(secrets map[string]string, providers ...ProtocolToolProvider) (research.PhaseToolRegistry, func() error) {
	return newTaskToolRegistry(secrets, secretMapValues(secrets), providers...)
}

// NewTaskToolRegistryFromResolved builds a task-scoped registry from the
// host-resolved secret capability keyed by authorized SecretRefs. Only
// harness_env credentials are exposed to MCP servers and external tools;
// every resolved value, including redact_only entries, is registered with the
// task redactor.
func NewTaskToolRegistryFromResolved(resolved *nibsecrets.ResolvedSecrets, providers ...ProtocolToolProvider) (research.PhaseToolRegistry, func() error) {
	if resolved == nil {
		resolved = nibsecrets.NewEmpty()
	}
	return newTaskToolRegistry(resolved.ValuesForScope(nibsecrets.ScopeHarnessEnv), resolved.RedactionValues(), providers...)
}

func secretMapValues(secrets map[string]string) []string {
	values := make([]string, 0, len(secrets))
	for _, value := range secrets {
		if value != "" {
			values = append(values, value)
		}
	}
	return values
}

func newTaskToolRegistry(secrets map[string]string, redactionValues []string, providers ...ProtocolToolProvider) (research.PhaseToolRegistry, func() error) {
	protocol := newProtocolProvider()
	registry := &TaskToolRegistry{
		redactor:       redact.NewStrict(redactionValues),
		secrets:        maps.Clone(secrets),
		providers:      append(slices.Clone(providers), protocol),
		protocol:       protocol,
		documentRunner: document.NewRunner(),
		starlarkRunner: starlarktool.NewRunner(),
		externalStderr: io.Discard,
		definitions:    make(map[string]internalplan.ToolSpec),
		quotas:         make(map[string]*toolCallQuota),
	}
	compiler, err := gotool.NewCompiler()
	if err != nil {
		registry.compilerErr = err
	} else {
		registry.compiler = compiler
	}
	for _, provider := range providers {
		if definitions, ok := provider.(ToolDefinitionProvider); ok {
			registry.RegisterToolDefinitions(definitions.ToolDefinitions())
		}
	}
	var once sync.Once
	var cleanupErr error
	cleanup := func() error {
		once.Do(func() {
			if registry.compiler != nil {
				cleanupErr = registry.compiler.Close()
			}
		})
		return cleanupErr
	}
	return registry, cleanup
}

// RegisterToolDefinitions attaches declared go_tool and external_tool
// definitions to this task-scoped registry.
func (r *TaskToolRegistry) RegisterToolDefinitions(definitions map[string]internalplan.ToolSpec) {
	if r == nil || len(definitions) == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.definitions == nil {
		r.definitions = make(map[string]internalplan.ToolSpec)
	}
	for id, definition := range definitions {
		if strings.TrimSpace(id) == "" {
			id = definition.ID
		}
		if strings.TrimSpace(id) == "" {
			continue
		}
		if definition.ID == "" {
			definition.ID = id
		}
		r.definitions[id] = definition
	}
}

// SetArtifactRegistry injects the run-scoped artifact registry used by the
// task's Collection and QC projection tools.
func (r *TaskToolRegistry) SetArtifactRegistry(registry *artifactpkg.Registry) {
	if r == nil || r.protocol == nil {
		return
	}
	r.protocol.setArtifactRegistry(registry)
}

// AuthorizeArtifact adds one opaque artifact ID to this task's whitelist.
func (r *TaskToolRegistry) AuthorizeArtifact(id string) {
	if r == nil || r.protocol == nil {
		return
	}
	r.protocol.authorize(id)
}

// CollectionContext returns the task-scoped Collection protocol context for
// workspace, creating it lazily with default settings.
func (r *TaskToolRegistry) CollectionContext(workspace string) *collection.Context {
	if r == nil || r.protocol == nil {
		return nil
	}
	return r.protocol.ensureCollectionContext(workspace, modulespec.ResearchPlan{})
}

// QuoteRegistry returns the task-scoped trusted quote registry.
func (r *TaskToolRegistry) QuoteRegistry() *evidence.QuoteRegistry {
	if r == nil || r.protocol == nil {
		return nil
	}
	return r.protocol.quotes
}

// SetQCLedgerSubmitter injects the final QC ledger submitter seam supplied by
// slice 020.
func (r *TaskToolRegistry) SetQCLedgerSubmitter(submitter QCLedgerSubmitter) {
	if r == nil || r.protocol == nil {
		return
	}
	r.protocol.setQCLedgerSubmitter(submitter)
}

// CollectionPreToolUseHook returns the Collection acquisition hook for
// non-host tools in the task workspace.
func (r *TaskToolRegistry) CollectionPreToolUseHook(workspace string) runtime.PreToolUseHook {
	if r == nil || r.protocol == nil {
		return PreToolUseHook(nil)
	}
	return PreToolUseHook(r.protocol.ensureCollectionContext(workspace, modulespec.ResearchPlan{}))
}

// ToolsForPhase returns the phase-specific host tools and handlers. Every
// handler is wrapped with the task's RedactingToolHandler.
func (r *TaskToolRegistry) ToolsForPhase(
	ctx context.Context,
	phase string,
	plan modulespec.ResearchPlan,
	workDir string,
) ([]runtime.HostToolSpec, map[string]runtime.ToolHandler, error) {
	if r == nil {
		return nil, nil, fmt.Errorf("tools: task tool registry is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	normalized := normalizePhase(phase)
	quota := r.quotaForPhase(plan, normalized)
	var collectionContext *collection.Context
	if normalized == research.PhaseCollection && r.protocol != nil {
		collectionContext = r.protocol.ensureCollectionContext(workDir, plan)
	}
	var specs []runtime.HostToolSpec
	handlers := make(map[string]runtime.ToolHandler)
	add := func(spec runtime.HostToolSpec, handler runtime.ToolHandler) error {
		name := strings.TrimSpace(spec.Name)
		if name == "" {
			return fmt.Errorf("tools: host tool spec name is required")
		}
		if _, exists := handlers[name]; exists {
			return fmt.Errorf("tools: duplicate host tool %q", name)
		}
		spec.Name = name
		specs = append(specs, spec)
		handlers[name] = RedactingToolHandler(handler, r.redactor)
		return nil
	}

	switch normalized {
	case research.PhaseCollection:
		spec, handler, err := newDocumentAdapter(r.documentRunner, workDir, quota)
		if err != nil {
			return nil, nil, err
		}
		if err := add(spec, handler); err != nil {
			return nil, nil, err
		}
	case research.PhaseResearch:
		spec, handler, err := newStarlarkAdapter(plan.Config.EffectiveStarlark(), r.starlarkRunner, quota)
		if err != nil {
			return nil, nil, err
		}
		if err := add(spec, handler); err != nil {
			return nil, nil, err
		}
		documentSpec, documentHandler, err := newDocumentAdapter(r.documentRunner, workDir, quota)
		if err != nil {
			return nil, nil, err
		}
		if err := add(documentSpec, documentHandler); err != nil {
			return nil, nil, err
		}
	case research.PhaseFinalQC:
		spec, handler, err := newStarlarkAdapter(plan.Config.EffectiveStarlark(), r.starlarkRunner, quota)
		if err != nil {
			return nil, nil, err
		}
		if err := add(spec, handler); err != nil {
			return nil, nil, err
		}
	}

	definitions, err := r.definitionsForPhase(normalized, plan)
	if err != nil {
		return nil, nil, err
	}
	for _, definition := range definitions {
		switch addressKind(definition) {
		case config.AddressKindGo:
			if r.compilerErr != nil {
				return nil, nil, r.compilerErr
			}
			spec, handler, err := newGoToolAdapter(r.compiler, definition, workDir, quota)
			if err != nil {
				return nil, nil, err
			}
			if collectionContext != nil {
				handler = WrapCollectionAcquisitionTools(map[string]runtime.ToolHandler{definition.ID: handler}, collectionContext)[definition.ID]
			}
			if err := add(spec, handler); err != nil {
				return nil, nil, err
			}
		case config.AddressKindExternal:
			if normalized != research.PhaseCollection {
				continue
			}
			spec, handler, err := newExternalToolAdapter(definition, r.secrets, workDir, r.externalStderr, r.redactor, quota)
			if err != nil {
				return nil, nil, err
			}
			if collectionContext != nil {
				handler = WrapCollectionAcquisitionTools(map[string]runtime.ToolHandler{definition.ID: handler}, collectionContext)[definition.ID]
			}
			if err := add(spec, handler); err != nil {
				return nil, nil, err
			}
		}
	}

	for _, provider := range r.providers {
		if provider == nil {
			continue
		}
		providerSpecs, providerHandlers, err := provider.ToolsForPhase(ctx, phase, plan, workDir)
		if err != nil {
			return nil, nil, fmt.Errorf("tools: provider for phase %q: %w", phase, err)
		}
		for _, spec := range providerSpecs {
			handler := providerHandlers[strings.TrimSpace(spec.Name)]
			if handler == nil {
				return nil, nil, fmt.Errorf("tools: provider spec %q has no handler", spec.Name)
			}
			if err := add(spec, handler); err != nil {
				return nil, nil, err
			}
		}
	}

	return specs, handlers, nil
}

// ToolMetadata classifies registry-supplied host tools for TurnGate admission.
func (r *TaskToolRegistry) ToolMetadata(phase, toolName string) research.PhaseToolMetadata {
	name := strings.TrimSpace(toolName)
	switch name {
	case documentToolName, toolListArtifacts, toolListArtifactFiles, toolReadArtifact,
		toolSearchArtifact, toolSearchArtifacts, toolReadArtifactJSONSchema, toolQueryArtifactJSON,
		toolQCExpandQuote, collection.ReadInformationNeedsToolName:
		return research.PhaseToolMetadata{Role: research.PhaseToolRoleReadOnly, QuotaKey: name}
	case toolCollectionQCVerdict, toolSubmitFinalQC:
		return research.PhaseToolMetadata{Role: research.PhaseToolRoleTerminal, Terminal: true, QuotaKey: name}
	}
	return research.PhaseToolMetadata{Role: research.PhaseToolRoleBusiness, QuotaKey: name}
}

func (r *TaskToolRegistry) quotaForPhase(plan modulespec.ResearchPlan, phase string) *toolCallQuota {
	r.mu.Lock()
	defer r.mu.Unlock()
	if existing, ok := r.quotas[phase]; ok {
		return existing
	}
	var limits map[string]int
	if phase == research.PhaseFinalQC {
		if plan.Config.QC != nil {
			limits = maps.Clone(plan.Config.QC.ToolCallQuota)
		}
	} else {
		limits = maps.Clone(plan.Config.Policy.ToolCallQuota)
	}
	quota := newToolCallQuota(limits)
	r.quotas[phase] = quota
	return quota
}

func (r *TaskToolRegistry) definitionsForPhase(phase string, plan modulespec.ResearchPlan) ([]internalplan.ToolSpec, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var ids []string
	switch phase {
	case research.PhaseCollection:
		ids = append(ids, plan.Config.CollectionToolIDs...)
	case research.PhaseResearch:
		ids = append(ids, plan.Config.Policy.ToolIDs...)
		if plan.Config.TerminateToolID != nil {
			ids = append(ids, *plan.Config.TerminateToolID)
		}
	default:
		return nil, nil
	}
	seen := make(map[string]struct{}, len(ids))
	result := make([]internalplan.ToolSpec, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || id == researchspec.StarlarkToolName {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		definition, ok := r.definitions[id]
		if !ok {
			if internalplan.IsToolID(id) {
				return nil, fmt.Errorf("tools: declared tool %q has no definition", id)
			}
			continue
		}
		if phase == research.PhaseResearch && addressKind(definition) != config.AddressKindGo {
			continue
		}
		switch addressKind(definition) {
		case config.AddressKindGo, config.AddressKindExternal:
			result = append(result, definition)
		}
	}
	return result, nil
}

// SessionMCPServers materializes the task's MCP servers for the given phase.
// It uses only the task-scoped credentials authorized by the host resolver;
// missing credentials fail closed and ambient environment variables are never
// consulted as an implicit credential source.
func (r *TaskToolRegistry) SessionMCPServers(phase string, plan modulespec.ResearchPlan) ([]runtime.MCPServerConfig, error) {
	return BuildSessionMCPServers(phase, plan, r.secrets)
}

// BuildSessionMCPServers materializes credential-bearing MCP server
// configurations for the given phase. Only the collection phase exposes MCP
// servers; the other three phases always receive an empty slice.
func BuildSessionMCPServers(
	phase string,
	plan modulespec.ResearchPlan,
	resolvedSecrets map[string]string,
) ([]runtime.MCPServerConfig, error) {
	if normalizePhase(phase) != research.PhaseCollection {
		return []runtime.MCPServerConfig{}, nil
	}
	lookup := func(name string) (string, bool) {
		value, ok := resolvedSecrets[name]
		return value, ok
	}
	servers := make([]runtime.MCPServerConfig, 0, len(plan.MCPServers))
	for _, server := range plan.MCPServers {
		if err := server.ValidateSelection(); err != nil {
			return nil, fmt.Errorf("tools: validate MCP server %q: %w", server.Name, err)
		}
		materialized, err := server.Materialize(lookup)
		if err != nil {
			return nil, fmt.Errorf("tools: materialize MCP server %q: %w", server.Name, err)
		}
		config := runtime.MCPServerConfig{
			Name:    materialized.RuntimeServerName(),
			Tools:   slices.Clone(materialized.Tools),
			Timeout: materialized.Timeout,
		}
		switch materialized.Transport {
		case mcp.TransportHTTP:
			if materialized.HTTP != nil {
				config.HTTP = &runtime.MCPHTTPConfig{
					URL:     materialized.HTTP.URL,
					Headers: maps.Clone(materialized.HTTP.Headers),
				}
			}
		case mcp.TransportStdio:
			if materialized.Stdio != nil {
				config.Stdio = &runtime.MCPStdioConfig{
					Command:          materialized.Stdio.Command,
					Args:             slices.Clone(materialized.Stdio.Args),
					Env:              maps.Clone(materialized.Stdio.Env),
					WorkingDirectory: materialized.Stdio.WorkingDirectory,
				}
			}
		}
		servers = append(servers, config)
	}
	return servers, nil
}

func normalizePhase(phase string) string {
	return strings.ToLower(strings.TrimSpace(phase))
}
