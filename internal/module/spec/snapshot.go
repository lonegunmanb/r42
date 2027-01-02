package spec

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/ext/typeexpr"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/lonegunmanb/golden"
	"github.com/lonegunmanb/r42/internal/config"
	"github.com/lonegunmanb/r42/internal/harness"
	"github.com/lonegunmanb/r42/internal/mcp"
	mcpspec "github.com/lonegunmanb/r42/internal/mcp/spec"
	internalplan "github.com/lonegunmanb/r42/internal/plan"
	"github.com/lonegunmanb/r42/internal/provider"
	researchspec "github.com/lonegunmanb/r42/internal/research/spec"
	"github.com/lonegunmanb/r42/internal/sandbox"
	corespec "github.com/lonegunmanb/r42/internal/spec"
	"github.com/lonegunmanb/r42/internal/tool/gotool"
	toolspec "github.com/lonegunmanb/r42/internal/tool/spec"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
	ctyjson "github.com/zclconf/go-cty/cty/json"
)

type ResearchPlan struct {
	Config               researchspec.Config
	SensitiveAttrs       []string
	Provider             *provider.Config
	CollectionProvider   *provider.Config
	QCProvider           *provider.Config
	ReviseTriageProvider *provider.Config
	CollectionQCProvider *provider.Config
	Expression           string
	ModuleScope          string
	Providers            map[string]*provider.Config
	RootProviders        map[string]*provider.Config
	Sandbox              *sandbox.Spec
	Harness              *harness.Spec
	CollectionPhase      *PhaseExecutionSpec
	CollectionQCPhase    *PhaseExecutionSpec
	QCPhase              *PhaseExecutionSpec
	RootDefaultsCatalog  config.RootDefaultsCatalog
	Sandboxes            map[string]sandbox.Spec
	RootSandboxes        map[string]sandbox.Spec
	Harnesses            map[string]harness.Spec
	RootHarnesses        map[string]harness.Spec
	MCPServers           []mcp.Config
	MCPTools             mcp.ToolRegistry
	MCPResources         mcp.ResourceRegistry
	source               *researchSnapshot
}

// PhaseExecutionSpec captures the resolved execution target for one research
// phase after Post-Root-Plan default resolution.
type PhaseExecutionSpec struct {
	HarnessAddr       string        `json:"harness_addr,omitempty"`
	HarnessScope      string        `json:"harness_scope,omitempty"`
	Harness           *harness.Spec `json:"harness,omitempty"`
	ModelProviderAddr string        `json:"model_provider_addr,omitempty"`
	Model             string        `json:"model,omitempty"`
}

// RootExecutionSnapshot carries root-level execution facts injected into
// research plan snapshots during Post-Root-Plan finalization.
type RootExecutionSnapshot struct {
	Catalog            config.RootDefaultsCatalog
	Providers          map[string]*provider.Config
	Sandboxes          map[string]sandbox.Spec
	Harnesses          map[string]harness.Spec
	SensitiveHarnesses map[string]bool
}

type researchSnapshot struct {
	Expression                      string                                       `json:"expression,omitempty"`
	ModuleScope                     string                                       `json:"module_scope,omitempty"`
	SensitiveAttrs                  []string                                     `json:"sensitive_attrs,omitempty"`
	Providers                       map[string]*providerSnapshot                 `json:"providers,omitempty"`
	RootProviders                   map[string]*providerSnapshot                 `json:"root_providers,omitempty"`
	Sandbox                         *sandbox.Spec                                `json:"sandbox,omitempty"`
	Harness                         *harness.Spec                                `json:"harness,omitempty"`
	CollectionPhase                 *PhaseExecutionSpec                          `json:"collection_phase,omitempty"`
	CollectionQCPhase               *PhaseExecutionSpec                          `json:"collection_qc_phase,omitempty"`
	QCPhase                         *PhaseExecutionSpec                          `json:"qc_phase,omitempty"`
	SandboxRef                      config.OptionalRef                           `json:"sandbox_ref,omitzero"`
	HarnessRef                      config.OptionalRef                           `json:"harness_ref,omitzero"`
	ModelProviderRef                config.OptionalRef                           `json:"model_provider_ref,omitzero"`
	CollectionModelProviderRef      config.OptionalRef                           `json:"collection_model_provider_ref,omitzero"`
	Collection                      *collectionSnapshot                          `json:"collection,omitempty"`
	RootDefaultsCatalog             *config.RootDefaultsCatalog                  `json:"root_defaults_catalog,omitempty"`
	Sandboxes                       map[string]sandbox.Spec                      `json:"sandboxes,omitempty"`
	RootSandboxes                   map[string]sandbox.Spec                      `json:"root_sandboxes,omitempty"`
	Harnesses                       map[string]harness.Spec                      `json:"harnesses,omitempty"`
	RootHarnesses                   map[string]harness.Spec                      `json:"root_harnesses,omitempty"`
	PhaseMode                       researchspec.PhaseMode                       `json:"phase_mode,omitempty"`
	Model                           string                                       `json:"model"`
	Profile                         string                                       `json:"profile,omitempty"`
	ReasoningEffort                 *string                                      `json:"reasoning_effort,omitempty"`
	SystemPrompt                    string                                       `json:"system_prompt"`
	FinalQCStrictness               string                                       `json:"final_qc_strictness,omitempty"`
	Prompt                          *string                                      `json:"prompt,omitempty"`
	MaxProtocolAttempts             int                                          `json:"max_protocol_attempts"`
	TimeoutNanoseconds              *int64                                       `json:"timeout_nanoseconds,omitempty"`
	Retry                           provider.RetryOverride                       `json:"retry"`
	Policy                          policySnapshot                               `json:"policy"`
	Artifacts                       []researchspec.Artifact                      `json:"artifacts"`
	Imports                         []importArtifactSnapshot                     `json:"imports,omitempty"`
	ToolUses                        []toolUseSnapshot                            `json:"tool_uses,omitempty"`
	QC                              *qcSnapshot                                  `json:"qc,omitempty"`
	Provider                        *providerSnapshot                            `json:"provider,omitempty"`
	CollectionProvider              *providerSnapshot                            `json:"collection_provider,omitempty"`
	TerminateToolID                 *string                                      `json:"terminate_tool_id,omitempty"`
	TerminateToolIDSet              bool                                         `json:"terminate_tool_id_set,omitempty"`
	QCProvider                      *providerSnapshot                            `json:"qc_provider,omitempty"`
	ReviseTriageProvider            *providerSnapshot                            `json:"revise_triage_provider,omitempty"`
	ReviseTriageProjection          *researchspec.ReviseTriageProviderProjection `json:"revise_triage_projection,omitempty"`
	CollectionToolIDs               []string                                     `json:"collection_tool_ids,omitempty"`
	CollectionMCPToolIDs            []string                                     `json:"collection_mcp_tool_ids,omitempty"`
	CollectionMCPResourceIDs        []string                                     `json:"collection_mcp_resource_ids,omitempty"`
	MCPServers                      []mcp.Config                                 `json:"mcp_servers,omitempty"`
	MCPTools                        mcp.ToolRegistry                             `json:"mcp_tools,omitempty"`
	MCPResources                    mcp.ResourceRegistry                         `json:"mcp_resources,omitempty"`
	CollectionAllowedBuiltinTools   []string                                     `json:"collection_allowed_builtin_tools,omitempty"`
	CollectionQCAllowedBuiltinTools []string                                     `json:"collection_qc_allowed_builtin_tools,omitempty"`
	ResearchAllowedBuiltinTools     []string                                     `json:"research_allowed_builtin_tools,omitempty"`
	FinalQCAllowedBuiltinTools      []string                                     `json:"final_qc_allowed_builtin_tools,omitempty"`
	CollectionSkillDirectories      []string                                     `json:"collection_skill_directories,omitempty"`
	CollectionSkills                []string                                     `json:"collection_skills,omitempty"`
	CollectionDisabledSkills        []string                                     `json:"collection_disabled_skills,omitempty"`
	CollectionBatchSize             int                                          `json:"collection_batch_size,omitempty"`
	CollectionBatchSizeSet          bool                                         `json:"collection_batch_size_set,omitempty"`
	MaxCollectionRounds             *int                                         `json:"max_collection_rounds,omitempty"`
	MaxCollectionRoundsSet          bool                                         `json:"max_collection_rounds_set,omitempty"`
	ContextWindow                   int                                          `json:"context_window,omitempty"`
	AutoCompactTokenLimit           int                                          `json:"auto_compact_token_limit,omitempty"`
	ReadOnlyCallCap                 int                                          `json:"read_only_call_cap,omitempty"`
	Tolerations                     []researchspec.TolerationConfig              `json:"tolerations,omitempty"`
	CollectionQC                    *collectionQCSnapshot                        `json:"collection_qc,omitempty"`
	CollectionQCProvider            *providerSnapshot                            `json:"collection_qc_provider,omitempty"`
	Starlark                        researchspec.StarlarkConfig                  `json:"starlark"`
}

type toolUseSnapshot struct {
	Name           string               `json:"name"`
	ToolID         string               `json:"tool_id"`
	Terminate      bool                 `json:"terminate,omitempty"`
	Input          encodedCTYValue      `json:"input"`
	InputFromAgent encodedCTYValue      `json:"input_from_agent"`
	Validations    []corespec.Condition `json:"validations,omitempty"`
}

type importArtifactSnapshot struct {
	Name    string          `json:"name"`
	Desc    string          `json:"desc"`
	Sources encodedCTYValue `json:"sources"`
}

type encodedCTYValue struct {
	Type  string          `json:"type"`
	Value json.RawMessage `json:"value"`
}

type collectionQCSnapshot struct {
	Criteria         map[string]string        `json:"criteria,omitempty"`
	Model            *string                  `json:"model,omitempty"`
	ReasoningEffort  *string                  `json:"reasoning_effort,omitempty"`
	Retry            provider.RetryOverride   `json:"retry"`
	Permission       *researchspec.Permission `json:"permission,omitempty"`
	HarnessRef       config.OptionalRef       `json:"harness_ref,omitzero"`
	ModelProviderRef config.OptionalRef       `json:"model_provider_ref,omitzero"`
}

type collectionSnapshot struct {
	HarnessRef       config.OptionalRef `json:"harness_ref,omitzero"`
	ModelProviderRef config.OptionalRef `json:"model_provider_ref,omitzero"`
	Model            *string            `json:"model,omitempty"`
}

type policySnapshot struct {
	ToolIDs          []string                `json:"tool_ids,omitempty"`
	ToolCallQuota    map[string]int          `json:"tool_call_quota,omitempty"`
	AllowedTools     []string                `json:"allowed_tools,omitempty"`
	AllowedToolsSet  bool                    `json:"allowed_tools_set,omitempty"`
	DisallowedTools  []string                `json:"disallowed_tools,omitempty"`
	SkillDirectories []string                `json:"skill_directories,omitempty"`
	Skills           []string                `json:"skills,omitempty"`
	DisabledSkills   []string                `json:"disabled_skills,omitempty"`
	Permission       researchspec.Permission `json:"permission"`
}

type qcSnapshot struct {
	Criteria           map[string]string        `json:"criteria"`
	Model              *string                  `json:"model,omitempty"`
	ReasoningEffort    *string                  `json:"reasoning_effort,omitempty"`
	Retry              provider.RetryOverride   `json:"retry"`
	ToolIDs            []string                 `json:"tool_ids,omitempty"`
	ToolCallQuota      map[string]int           `json:"tool_call_quota,omitempty"`
	AllowedTools       []string                 `json:"allowed_tools,omitempty"`
	AllowedToolsSet    bool                     `json:"allowed_tools_set,omitempty"`
	DisallowedTools    []string                 `json:"disallowed_tools,omitempty"`
	DisallowedToolsSet bool                     `json:"disallowed_tools_set,omitempty"`
	SkillDirectories   []string                 `json:"skill_directories,omitempty"`
	Skills             []string                 `json:"skills,omitempty"`
	DisabledSkills     []string                 `json:"disabled_skills,omitempty"`
	Permission         *researchspec.Permission `json:"permission,omitempty"`
	MaxRounds          int                      `json:"max_rounds"`
	HarnessRef         config.OptionalRef       `json:"harness_ref,omitzero"`
	ModelProviderRef   config.OptionalRef       `json:"model_provider_ref,omitzero"`
	ReviseTriage       *reviseTriageSnapshot    `json:"revise_triage,omitempty"`
}

type reviseTriageSnapshot struct {
	Model              *string            `json:"model,omitempty"`
	ReasoningEffort    *string            `json:"reasoning_effort,omitempty"`
	TimeoutNanoseconds int64              `json:"timeout_nanoseconds,omitempty"`
	MaxOutputTokens    int                `json:"max_output_tokens,omitempty"`
	ModelProviderRef   config.OptionalRef `json:"model_provider_ref,omitzero"`
}

type providerSnapshot struct {
	Address        string                 `json:"address,omitempty"`
	Scope          string                 `json:"scope,omitempty"`
	Type           provider.Type          `json:"type"`
	Endpoint       string                 `json:"endpoint"`
	WireAPI        *provider.WireAPI      `json:"wire_api,omitempty"`
	Transport      *provider.Transport    `json:"transport,omitempty"`
	Headers        map[string]string      `json:"headers,omitempty"`
	HasHeaders     bool                   `json:"has_headers,omitempty"`
	APIKey         *string                `json:"api_key,omitempty"`
	APIKeyRef      *string                `json:"api_key_ref,omitempty"`
	BearerToken    *string                `json:"bearer_token,omitempty"`
	BearerTokenRef *string                `json:"bearer_token_ref,omitempty"`
	Retry          provider.RetryOverride `json:"retry"`
}

type moduleScopeCarrier interface {
	ModuleScope() string
}

func planningModuleScope(planning golden.Config) string {
	if carrier, ok := planning.(moduleScopeCarrier); ok {
		return carrier.ModuleScope()
	}
	return ""
}

func EncodeResearchPlan(
	block *researchspec.ResearchBlock,
	planning golden.Config,
	registry map[string]internalplan.ToolSpec,
) (cty.Value, error) {
	if block == nil {
		return cty.NilVal, fmt.Errorf("research block is required")
	}
	moduleScope := planningModuleScope(planning)
	if expression := block.DeferredTaskExpression(); expression != "" {
		providers, sensitive, err := snapshotAllProviders(planning)
		if err != nil {
			return cty.NilVal, err
		}
		mcpTools := BuildMCPToolRegistry(planning)
		mcpResources := BuildMCPResourceRegistry(planning)
		harnesses := snapshotHarnesses(planning)
		sensitive = sensitive || mcpToolRegistrySensitive(mcpTools) || mcpResourceRegistrySensitive(mcpResources) ||
			harnessTableSensitive(HarnessSensitivity(planning)) || block.SensitiveFields()
		projection, projectionErr := researchspec.ExtractReviseTriageProviderProjection(block.PlannedTaskValue())
		if projectionErr != nil {
			return cty.NilVal, projectionErr
		}
		encoded, err := json.Marshal(researchSnapshot{
			Expression: expression, ModuleScope: moduleScope, Providers: providers,
			Sandboxes: snapshotSandboxes(planning), Harnesses: harnesses,
			MCPTools: mcpTools, MCPResources: mcpResources, ReviseTriageProjection: projection,
		})
		if err != nil {
			return cty.NilVal, fmt.Errorf("encode deferred research plan: %w", err)
		}
		payload := cty.StringVal(string(encoded))
		if sensitive {
			payload = corespec.MarkSensitive(payload)
		}
		return cty.ObjectVal(map[string]cty.Value{
			"model": cty.StringVal("<dynamic>"), "payload": payload,
		}), nil
	}
	config := block.ResearchConfig()
	if err := ValidateResearchToolIDs(config, registry); err != nil {
		return cty.NilVal, err
	}
	mcpTools := BuildMCPToolRegistry(planning)
	if err := validateMCPToolFilters(config.Policy.AllowedTools, mcpTools, "research allowed_tools"); err != nil {
		return cty.NilVal, err
	}
	if err := validateMCPToolFilters(config.Policy.DisallowedTools, mcpTools, "research disallowed_tools"); err != nil {
		return cty.NilVal, err
	}
	mcpResources := BuildMCPResourceRegistry(planning)
	mcpServers, err := resolveMCPServers(config.CollectionMCPToolIDs, config.CollectionMCPResourceIDs, mcpTools, mcpResources)
	if err != nil {
		return cty.NilVal, err
	}
	providers, providerSensitivity, providerSensitive, err := snapshotProviderTable(planning)
	if err != nil {
		return cty.NilVal, err
	}
	sensitive := providerSensitive || mcpServersSensitive(mcpServers) || harnessTableSensitive(HarnessSensitivity(planning)) || block.SensitiveFields()
	providerConfig, _, err := providerSnapshotForReference(config.ModelProvider, providers, providerSensitivity, moduleScope)
	if err != nil {
		return cty.NilVal, err
	}
	sandboxes := snapshotSandboxes(planning)
	harnesses := snapshotHarnesses(planning)
	sandboxSpec, _ := lookupSandboxSpec(sandboxes, localReferenceAddress(config.SandboxRef, moduleScope))
	harnessSpec, _ := lookupHarnessSpec(harnesses, localReferenceAddress(config.HarnessRef, moduleScope))
	snapshot := researchSnapshot{
		ModuleScope:                     moduleScope,
		SensitiveAttrs:                  sensitiveResearchAttrs(block),
		Providers:                       providers,
		Sandbox:                         sandboxSpecPointer(sandboxSpec),
		Harness:                         harnessSpecPointer(harnessSpec),
		SandboxRef:                      config.SandboxRef,
		HarnessRef:                      config.HarnessRef,
		ModelProviderRef:                config.ModelProviderRef,
		CollectionModelProviderRef:      config.CollectionModelProviderRef,
		Sandboxes:                       sandboxes,
		Harnesses:                       harnesses,
		PhaseMode:                       config.EffectivePhaseMode(),
		Model:                           config.Model,
		Profile:                         config.ProfileName(),
		ReasoningEffort:                 clonePointer(config.ReasoningEffort),
		SystemPrompt:                    config.SystemPrompt,
		FinalQCStrictness:               config.FinalQCStrictness,
		Prompt:                          clonePointer(config.Prompt),
		MaxProtocolAttempts:             config.MaxProtocolAttempts,
		TimeoutNanoseconds:              durationNanoseconds(config.Timeout),
		Retry:                           config.Retry,
		Policy:                          snapshotPolicy(config.Policy),
		Artifacts:                       slices.Clone(config.Artifacts),
		Provider:                        providerConfig,
		TerminateToolID:                 clonePointer(config.TerminateToolID),
		TerminateToolIDSet:              config.TerminateToolIDSet,
		CollectionToolIDs:               slices.Clone(config.CollectionToolIDs),
		CollectionMCPToolIDs:            slices.Clone(config.CollectionMCPToolIDs),
		CollectionMCPResourceIDs:        slices.Clone(config.CollectionMCPResourceIDs),
		MCPServers:                      cloneMCPServers(mcpServers),
		MCPTools:                        mcpTools.Clone(),
		MCPResources:                    mcpResources.Clone(),
		CollectionAllowedBuiltinTools:   slices.Clone(config.CollectionAllowedBuiltinTools),
		CollectionQCAllowedBuiltinTools: slices.Clone(config.CollectionQCAllowedBuiltinTools),
		ResearchAllowedBuiltinTools:     slices.Clone(config.ResearchAllowedBuiltinTools),
		FinalQCAllowedBuiltinTools:      slices.Clone(config.FinalQCAllowedBuiltinTools),
		CollectionSkillDirectories:      slices.Clone(config.CollectionSkillDirectories),
		CollectionSkills:                slices.Clone(config.CollectionSkills),
		CollectionDisabledSkills:        slices.Clone(config.CollectionDisabledSkills),
		CollectionBatchSize:             config.CollectionBatchSize,
		CollectionBatchSizeSet:          config.CollectionBatchSizeSet,
		MaxCollectionRounds:             clonePointer(config.MaxCollectionRounds),
		MaxCollectionRoundsSet:          config.MaxCollectionRoundsSet,
		ContextWindow:                   config.ContextGovernor.ContextWindow,
		AutoCompactTokenLimit:           config.ContextGovernor.AutoCompactTokenLimit,
		ReadOnlyCallCap:                 config.ContextGovernor.ReadOnlyCallCap,
		Tolerations:                     slices.Clone(config.Tolerations),
		Starlark:                        config.Starlark,
	}
	if config.Collection != nil {
		snapshot.Collection = &collectionSnapshot{
			HarnessRef:       config.Collection.HarnessRef,
			ModelProviderRef: config.Collection.ModelProviderRef,
			Model:            clonePointer(config.Collection.Model),
		}
	}
	var importSensitive bool
	snapshot.Imports, importSensitive, err = snapshotImports(config.Imports)
	if err != nil {
		return cty.NilVal, err
	}
	sensitive = sensitive || importSensitive
	var toolUseSensitive bool
	snapshot.ToolUses, toolUseSensitive, err = snapshotToolUses(config.ToolUses)
	if err != nil {
		return cty.NilVal, err
	}
	sensitive = sensitive || toolUseSensitive
	var collectionSensitive bool
	snapshot.CollectionProvider, collectionSensitive, err = providerSnapshotForReference(config.CollectionModelProvider, providers, providerSensitivity, moduleScope)
	if err != nil {
		return cty.NilVal, err
	}
	sensitive = sensitive || collectionSensitive
	if config.QC != nil {
		criteria, criteriaErr := stringMap(config.QC.Criteria)
		if criteriaErr != nil {
			return cty.NilVal, criteriaErr
		}
		snapshot.QC = &qcSnapshot{
			Criteria: criteria, Model: clonePointer(config.QC.Model),
			ReasoningEffort: clonePointer(config.QC.ReasoningEffort), Retry: config.QC.Retry,
			ToolIDs:       slices.Clone(config.QC.ToolIDs),
			ToolCallQuota: maps.Clone(config.QC.ToolCallQuota),
			AllowedTools:  slices.Clone(config.QC.AllowedTools), AllowedToolsSet: config.QC.AllowedTools != nil,
			DisallowedTools:    slices.Clone(config.QC.DisallowedTools),
			DisallowedToolsSet: config.QC.DisallowedToolsSet,
			SkillDirectories:   slices.Clone(config.QC.SkillDirectories), Skills: slices.Clone(config.QC.Skills),
			DisabledSkills: slices.Clone(config.QC.DisabledSkills), Permission: clonePointer(config.QC.Permission),
			MaxRounds:        config.QC.MaxRounds,
			HarnessRef:       config.QC.HarnessRef,
			ModelProviderRef: config.QC.ModelProviderRef,
		}
		if config.QC.ReviseTriage != nil {
			snapshot.QC.ReviseTriage = &reviseTriageSnapshot{
				Model:              clonePointer(config.QC.ReviseTriage.Model),
				ReasoningEffort:    clonePointer(config.QC.ReviseTriage.ReasoningEffort),
				TimeoutNanoseconds: int64(config.QC.ReviseTriage.Timeout),
				MaxOutputTokens:    config.QC.ReviseTriage.MaxOutputTokens,
				ModelProviderRef:   config.QC.ReviseTriage.ModelProviderRef,
			}
			var reviseTriageSensitive bool
			snapshot.ReviseTriageProvider, reviseTriageSensitive, err = providerSnapshotForReference(
				config.QC.ReviseTriage.ModelProvider, providers, providerSensitivity, moduleScope,
			)
			if err != nil {
				return cty.NilVal, err
			}
			sensitive = sensitive || reviseTriageSensitive
		}
		var qcSensitive bool
		snapshot.QCProvider, qcSensitive, err = providerSnapshotForReference(config.QC.ModelProvider, providers, providerSensitivity, moduleScope)
		if err != nil {
			return cty.NilVal, err
		}
		sensitive = sensitive || qcSensitive
	}
	if config.CollectionQC != nil {
		snapshot.CollectionQC = &collectionQCSnapshot{
			Model:            clonePointer(config.CollectionQC.Model),
			ReasoningEffort:  clonePointer(config.CollectionQC.ReasoningEffort),
			Retry:            config.CollectionQC.Retry,
			Permission:       clonePointer(config.CollectionQC.Permission),
			HarnessRef:       config.CollectionQC.HarnessRef,
			ModelProviderRef: config.CollectionQC.ModelProviderRef,
		}
		if !config.CollectionQC.Criteria.Type().Equals(cty.NilType) && !config.CollectionQC.Criteria.IsNull() {
			criteria, criteriaErr := stringMap(config.CollectionQC.Criteria)
			if criteriaErr != nil {
				return cty.NilVal, criteriaErr
			}
			snapshot.CollectionQC.Criteria = criteria
		}
		var collectionQCSensitive bool
		snapshot.CollectionQCProvider, collectionQCSensitive, err = providerSnapshotForReference(config.CollectionQC.ModelProvider, providers, providerSensitivity, moduleScope)
		if err != nil {
			return cty.NilVal, err
		}
		sensitive = sensitive || collectionQCSensitive
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		return cty.NilVal, fmt.Errorf("encode research plan: %w", err)
	}
	value := cty.StringVal(string(encoded))
	if sensitive {
		value = corespec.MarkSensitive(value)
	}
	return cty.ObjectVal(map[string]cty.Value{
		"model":   cty.StringVal(config.Model),
		"payload": value,
	}), nil
}

func DecodeResearchPlan(value cty.Value) (ResearchPlan, error) {
	snapshot, _, err := decodeResearchSnapshot(value)
	if err != nil {
		return ResearchPlan{}, err
	}
	providerCache := make(map[string]*provider.Config)
	restorePhaseProvider := func(snapshot *providerSnapshot) *provider.Config {
		if snapshot == nil {
			return nil
		}
		if snapshot.Address != "" {
			key := snapshot.Scope + "\x00" + snapshot.Address
			if existing, ok := providerCache[key]; ok {
				return existing
			}
			restored := restoreProvider(snapshot)
			providerCache[key] = restored
			return restored
		}
		return restoreProvider(snapshot)
	}
	if snapshot.Expression != "" {
		source := snapshot
		return ResearchPlan{
			Expression:           snapshot.Expression,
			ModuleScope:          snapshot.ModuleScope,
			SensitiveAttrs:       slices.Clone(snapshot.SensitiveAttrs),
			Providers:            restoreProviders(snapshot.Providers),
			RootProviders:        restoreProviders(snapshot.RootProviders),
			RootDefaultsCatalog:  rootCatalogValue(snapshot.RootDefaultsCatalog),
			Sandboxes:            cloneSandboxSpecs(snapshot.Sandboxes),
			RootSandboxes:        cloneSandboxSpecs(snapshot.RootSandboxes),
			Harnesses:            cloneHarnessSpecs(snapshot.Harnesses),
			RootHarnesses:        cloneHarnessSpecs(snapshot.RootHarnesses),
			MCPTools:             snapshot.MCPTools.Clone(),
			MCPResources:         snapshot.MCPResources.Clone(),
			ReviseTriageProvider: restorePhaseProvider(snapshot.ReviseTriageProvider),
			source:               &source,
		}, nil
	}
	configValue, err := decodeResearchConfig(snapshot)
	if err != nil {
		return ResearchPlan{}, err
	}
	source := snapshot
	return ResearchPlan{
		Config:               configValue,
		SensitiveAttrs:       slices.Clone(snapshot.SensitiveAttrs),
		ModuleScope:          snapshot.ModuleScope,
		Provider:             restorePhaseProvider(snapshot.Provider),
		CollectionProvider:   restorePhaseProvider(snapshot.CollectionProvider),
		QCProvider:           restorePhaseProvider(snapshot.QCProvider),
		ReviseTriageProvider: restorePhaseProvider(snapshot.ReviseTriageProvider),
		CollectionQCProvider: restorePhaseProvider(snapshot.CollectionQCProvider),
		Sandbox:              restoreSandboxSpec(snapshot.Sandbox),
		Harness:              restoreHarnessSpec(snapshot.Harness),
		CollectionPhase:      clonePhaseExecutionSpec(snapshot.CollectionPhase),
		CollectionQCPhase:    clonePhaseExecutionSpec(snapshot.CollectionQCPhase),
		QCPhase:              clonePhaseExecutionSpec(snapshot.QCPhase),
		RootDefaultsCatalog:  rootCatalogValue(snapshot.RootDefaultsCatalog),
		Sandboxes:            cloneSandboxSpecs(snapshot.Sandboxes),
		RootSandboxes:        cloneSandboxSpecs(snapshot.RootSandboxes),
		Harnesses:            cloneHarnessSpecs(snapshot.Harnesses),
		RootHarnesses:        cloneHarnessSpecs(snapshot.RootHarnesses),
		Providers:            restoreProviders(snapshot.Providers),
		RootProviders:        restoreProviders(snapshot.RootProviders),
		MCPServers:           cloneMCPServers(snapshot.MCPServers),
		MCPTools:             snapshot.MCPTools.Clone(),
		MCPResources:         snapshot.MCPResources.Clone(),
		source:               &source,
	}, nil
}

// EncodeResearchPlanValue re-encodes a planned static research node from the
// single researchSnapshot representation while preserving per-attribute
// sensitivity metadata and provider/catalog details.
func EncodeResearchPlanValue(researchPlan ResearchPlan, sensitive bool) (cty.Value, error) {
	snapshot, err := researchSnapshotForPlan(researchPlan)
	if err != nil {
		return cty.NilVal, err
	}
	model := cty.StringVal(researchPlan.Config.Model)
	if researchPlan.Expression != "" {
		model = cty.StringVal("<dynamic>")
	}
	return encodeResearchSnapshot(snapshot, model, sensitive || len(snapshot.SensitiveAttrs) > 0)
}

func researchSnapshotForPlan(researchPlan ResearchPlan) (researchSnapshot, error) {
	var snapshot researchSnapshot
	if researchPlan.source != nil {
		encoded, err := json.Marshal(researchPlan.source)
		if err != nil {
			return researchSnapshot{}, fmt.Errorf("clone research snapshot: %w", err)
		}
		if err := json.Unmarshal(encoded, &snapshot); err != nil {
			return researchSnapshot{}, fmt.Errorf("clone research snapshot: %w", err)
		}
	}
	configValue := researchPlan.Config
	snapshot.Expression = researchPlan.Expression
	snapshot.ModuleScope = researchPlan.ModuleScope
	snapshot.SensitiveAttrs = slices.Clone(researchPlan.SensitiveAttrs)
	providers, err := researchPlanProviderSnapshots(researchPlan.Providers, snapshot.Providers)
	if err != nil {
		return researchSnapshot{}, fmt.Errorf("research providers: %w", err)
	}
	snapshot.Providers = providers
	rootProviders, err := researchPlanProviderSnapshots(researchPlan.RootProviders, snapshot.RootProviders)
	if err != nil {
		return researchSnapshot{}, fmt.Errorf("research root providers: %w", err)
	}
	snapshot.RootProviders = rootProviders
	snapshot.Sandbox = nil
	if researchPlan.Sandbox != nil {
		cloned := researchPlan.Sandbox.Clone()
		snapshot.Sandbox = &cloned
	}
	snapshot.Harness = nil
	if researchPlan.Harness != nil {
		cloned := researchPlan.Harness.Clone()
		snapshot.Harness = &cloned
	}
	snapshot.CollectionPhase = clonePhaseExecutionSpec(researchPlan.CollectionPhase)
	snapshot.CollectionQCPhase = clonePhaseExecutionSpec(researchPlan.CollectionQCPhase)
	snapshot.QCPhase = clonePhaseExecutionSpec(researchPlan.QCPhase)
	snapshot.SandboxRef = configValue.SandboxRef
	snapshot.HarnessRef = configValue.HarnessRef
	snapshot.ModelProviderRef = configValue.ModelProviderRef
	snapshot.CollectionModelProviderRef = configValue.CollectionModelProviderRef
	catalog := cloneRootCatalog(researchPlan.RootDefaultsCatalog)
	snapshot.RootDefaultsCatalog = &catalog
	snapshot.Sandboxes = cloneSandboxSpecs(researchPlan.Sandboxes)
	snapshot.RootSandboxes = cloneSandboxSpecs(researchPlan.RootSandboxes)
	snapshot.Harnesses = cloneHarnessSpecs(researchPlan.Harnesses)
	snapshot.RootHarnesses = cloneHarnessSpecs(researchPlan.RootHarnesses)
	snapshot.PhaseMode = configValue.EffectivePhaseMode()
	snapshot.Model = configValue.Model
	snapshot.Profile = configValue.ProfileName()
	snapshot.ReasoningEffort = clonePointer(configValue.ReasoningEffort)
	snapshot.SystemPrompt = configValue.SystemPrompt
	snapshot.FinalQCStrictness = configValue.FinalQCStrictness
	snapshot.Prompt = clonePointer(configValue.Prompt)
	snapshot.MaxProtocolAttempts = configValue.MaxProtocolAttempts
	snapshot.TimeoutNanoseconds = durationNanoseconds(configValue.Timeout)
	snapshot.Retry = configValue.Retry
	snapshot.Policy = snapshotPolicy(configValue.Policy)
	snapshot.Artifacts = slices.Clone(configValue.Artifacts)
	imports, _, err := snapshotImports(configValue.Imports)
	if err != nil {
		return researchSnapshot{}, err
	}
	snapshot.Imports = imports
	toolUses, _, err := snapshotToolUses(configValue.ToolUses)
	if err != nil {
		return researchSnapshot{}, err
	}
	snapshot.ToolUses = toolUses
	snapshot.TerminateToolID = clonePointer(configValue.TerminateToolID)
	snapshot.TerminateToolIDSet = configValue.TerminateToolIDSet
	snapshot.CollectionToolIDs = slices.Clone(configValue.CollectionToolIDs)
	snapshot.CollectionMCPToolIDs = slices.Clone(configValue.CollectionMCPToolIDs)
	snapshot.CollectionMCPResourceIDs = slices.Clone(configValue.CollectionMCPResourceIDs)
	snapshot.MCPServers = cloneMCPServers(researchPlan.MCPServers)
	snapshot.MCPTools = researchPlan.MCPTools.Clone()
	snapshot.MCPResources = researchPlan.MCPResources.Clone()
	snapshot.CollectionAllowedBuiltinTools = slices.Clone(configValue.CollectionAllowedBuiltinTools)
	snapshot.CollectionQCAllowedBuiltinTools = slices.Clone(configValue.CollectionQCAllowedBuiltinTools)
	snapshot.ResearchAllowedBuiltinTools = slices.Clone(configValue.ResearchAllowedBuiltinTools)
	snapshot.FinalQCAllowedBuiltinTools = slices.Clone(configValue.FinalQCAllowedBuiltinTools)
	snapshot.CollectionSkillDirectories = slices.Clone(configValue.CollectionSkillDirectories)
	snapshot.CollectionSkills = slices.Clone(configValue.CollectionSkills)
	snapshot.CollectionDisabledSkills = slices.Clone(configValue.CollectionDisabledSkills)
	snapshot.CollectionBatchSize = configValue.CollectionBatchSize
	snapshot.CollectionBatchSizeSet = configValue.CollectionBatchSizeSet
	snapshot.MaxCollectionRounds = clonePointer(configValue.MaxCollectionRounds)
	snapshot.MaxCollectionRoundsSet = configValue.MaxCollectionRoundsSet
	snapshot.ContextWindow = configValue.ContextGovernor.ContextWindow
	snapshot.AutoCompactTokenLimit = configValue.ContextGovernor.AutoCompactTokenLimit
	snapshot.ReadOnlyCallCap = configValue.ContextGovernor.ReadOnlyCallCap
	snapshot.Tolerations = slices.Clone(configValue.Tolerations)
	snapshot.Starlark = configValue.Starlark
	snapshot.Collection = nil
	if configValue.Collection != nil {
		snapshot.Collection = &collectionSnapshot{
			HarnessRef:       configValue.Collection.HarnessRef,
			ModelProviderRef: configValue.Collection.ModelProviderRef,
			Model:            clonePointer(configValue.Collection.Model),
		}
	}
	phaseProviders := []struct {
		name     string
		config   *provider.Config
		existing *providerSnapshot
		target   **providerSnapshot
	}{
		{"collection", researchPlan.CollectionProvider, snapshot.CollectionProvider, &snapshot.CollectionProvider},
		{"research", researchPlan.Provider, snapshot.Provider, &snapshot.Provider},
		{"qc", researchPlan.QCProvider, snapshot.QCProvider, &snapshot.QCProvider},
		{"revise_triage", researchPlan.ReviseTriageProvider, snapshot.ReviseTriageProvider, &snapshot.ReviseTriageProvider},
		{"collection_qc", researchPlan.CollectionQCProvider, snapshot.CollectionQCProvider, &snapshot.CollectionQCProvider},
	}
	for _, phaseProvider := range phaseProviders {
		phaseSnapshot, snapshotErr := researchPlanPhaseProviderSnapshot(phaseProvider.config, phaseProvider.existing)
		if snapshotErr != nil {
			return researchSnapshot{}, fmt.Errorf("research %s provider: %w", phaseProvider.name, snapshotErr)
		}
		*phaseProvider.target = phaseSnapshot
	}
	snapshot.QC = nil
	if configValue.QC != nil {
		criteria, criteriaErr := stringMap(configValue.QC.Criteria)
		if criteriaErr != nil {
			return researchSnapshot{}, criteriaErr
		}
		snapshot.QC = &qcSnapshot{
			Criteria: criteria, Model: clonePointer(configValue.QC.Model),
			ReasoningEffort: clonePointer(configValue.QC.ReasoningEffort), Retry: configValue.QC.Retry,
			ToolIDs: slices.Clone(configValue.QC.ToolIDs), ToolCallQuota: maps.Clone(configValue.QC.ToolCallQuota),
			AllowedTools: slices.Clone(configValue.QC.AllowedTools), AllowedToolsSet: configValue.QC.AllowedTools != nil,
			DisallowedTools: slices.Clone(configValue.QC.DisallowedTools), DisallowedToolsSet: configValue.QC.DisallowedToolsSet,
			SkillDirectories: slices.Clone(configValue.QC.SkillDirectories), Skills: slices.Clone(configValue.QC.Skills),
			DisabledSkills: slices.Clone(configValue.QC.DisabledSkills), Permission: clonePointer(configValue.QC.Permission),
			MaxRounds: configValue.QC.MaxRounds, HarnessRef: configValue.QC.HarnessRef, ModelProviderRef: configValue.QC.ModelProviderRef,
		}
		if configValue.QC.ReviseTriage != nil {
			snapshot.QC.ReviseTriage = &reviseTriageSnapshot{
				Model:              clonePointer(configValue.QC.ReviseTriage.Model),
				ReasoningEffort:    clonePointer(configValue.QC.ReviseTriage.ReasoningEffort),
				TimeoutNanoseconds: int64(configValue.QC.ReviseTriage.Timeout),
				MaxOutputTokens:    configValue.QC.ReviseTriage.MaxOutputTokens,
				ModelProviderRef:   configValue.QC.ReviseTriage.ModelProviderRef,
			}
		}
	}
	snapshot.CollectionQC = nil
	if configValue.CollectionQC != nil {
		snapshot.CollectionQC = &collectionQCSnapshot{
			Model:           clonePointer(configValue.CollectionQC.Model),
			ReasoningEffort: clonePointer(configValue.CollectionQC.ReasoningEffort),
			Retry:           configValue.CollectionQC.Retry, Permission: clonePointer(configValue.CollectionQC.Permission),
			HarnessRef: configValue.CollectionQC.HarnessRef, ModelProviderRef: configValue.CollectionQC.ModelProviderRef,
		}
		if !configValue.CollectionQC.Criteria.Type().Equals(cty.NilType) && !configValue.CollectionQC.Criteria.IsNull() {
			criteria, criteriaErr := stringMap(configValue.CollectionQC.Criteria)
			if criteriaErr != nil {
				return researchSnapshot{}, criteriaErr
			}
			snapshot.CollectionQC.Criteria = criteria
		}
	}
	return snapshot, nil
}

func researchPlanProviderSnapshots(
	providers map[string]*provider.Config,
	existing map[string]*providerSnapshot,
) (map[string]*providerSnapshot, error) {
	if len(providers) == 0 {
		return nil, nil
	}
	result := make(map[string]*providerSnapshot, len(providers))
	for address, configValue := range providers {
		if configValue == nil {
			continue
		}
		snapshot, _, err := snapshotProviderConfig(*configValue)
		if err != nil {
			return nil, fmt.Errorf("provider %q: %w", address, err)
		}
		if previous, ok := existing[address]; ok && previous != nil {
			snapshot.Address = previous.Address
			snapshot.Scope = previous.Scope
		}
		if snapshot.Address == "" {
			snapshot.Address = address
		}
		result[address] = snapshot
	}
	return result, nil
}

func researchPlanPhaseProviderSnapshot(
	configValue *provider.Config,
	existing *providerSnapshot,
) (*providerSnapshot, error) {
	if configValue == nil {
		return nil, nil
	}
	snapshot, _, err := snapshotProviderConfig(*configValue)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		snapshot.Address = existing.Address
		snapshot.Scope = existing.Scope
	}
	return snapshot, nil
}

func sensitiveResearchAttrs(block *researchspec.ResearchBlock) []string {
	if block == nil {
		return nil
	}
	names := make(map[string]struct{})
	blockValue := reflect.ValueOf(block)
	if blockValue.IsValid() && blockValue.Kind() == reflect.Pointer && !blockValue.IsNil() {
		blockValue = blockValue.Elem()
		blockType := blockValue.Type()
		for index := 0; index < blockValue.NumField(); index++ {
			field := blockType.Field(index)
			tag, ok := field.Tag.Lookup("hcl")
			if !ok {
				continue
			}
			name, _, _ := strings.Cut(tag, ",")
			if name == "" {
				continue
			}
			if goValueHasSensitiveMark(blockValue.Field(index)) {
				names[name] = struct{}{}
			}
		}
	}
	if hclBlock := block.HclBlock(); hclBlock != nil && hclBlock.Body != nil {
		if context := block.EvalContext(); context != nil {
			for name, attribute := range hclBlock.Attributes() {
				if golden.MetaAttributeNames.Contains(name) {
					continue
				}
				value, diagnostics := attribute.Expr.Value(context)
				if !diagnostics.HasErrors() && corespec.IsSensitive(value) {
					names[name] = struct{}{}
				}
			}
		}
	}
	namesList := make([]string, 0, len(names))
	for name := range names {
		namesList = append(namesList, name)
	}
	slices.Sort(namesList)
	return namesList
}

func goValueHasSensitiveMark(value reflect.Value) bool {
	if !value.IsValid() {
		return false
	}
	if value.Type() == reflect.TypeFor[cty.Value]() {
		ctyValue, ok := reflect.TypeAssert[cty.Value](value)
		return ok && corespec.IsSensitive(ctyValue)
	}
	switch value.Kind() {
	case reflect.Interface, reflect.Pointer:
		if value.IsNil() {
			return false
		}
		return goValueHasSensitiveMark(value.Elem())
	case reflect.Struct:
		for index := 0; index < value.NumField(); index++ {
			field := value.Type().Field(index)
			if !field.IsExported() {
				continue
			}
			if goValueHasSensitiveMark(value.Field(index)) {
				return true
			}
		}
	case reflect.Slice, reflect.Array:
		for index := 0; index < value.Len(); index++ {
			if goValueHasSensitiveMark(value.Index(index)) {
				return true
			}
		}
	case reflect.Map:
		iterator := value.MapRange()
		for iterator.Next() {
			if goValueHasSensitiveMark(iterator.Value()) {
				return true
			}
		}
	}
	return false
}

func decodeResearchConfig(snapshot researchSnapshot) (researchspec.Config, error) {
	configValue := researchspec.Config{
		PhaseMode: snapshot.PhaseMode,
		Model:     snapshot.Model, Profile: snapshot.Profile, ReasoningEffort: clonePointer(snapshot.ReasoningEffort),
		SystemPrompt: snapshot.SystemPrompt, FinalQCStrictness: snapshot.FinalQCStrictness, Prompt: clonePointer(snapshot.Prompt),
		MaxProtocolAttempts: snapshot.MaxProtocolAttempts, Timeout: nanosecondsDuration(snapshot.TimeoutNanoseconds),
		Retry: snapshot.Retry, Policy: restorePolicy(snapshot.Policy),
		Artifacts:              slices.Clone(snapshot.Artifacts),
		TerminateToolID:        clonePointer(snapshot.TerminateToolID),
		TerminateToolIDSet:     snapshot.TerminateToolIDSet,
		CollectionBatchSize:    researchspec.DefaultCollectionBatchSize,
		CollectionBatchSizeSet: snapshot.CollectionBatchSizeSet,
		MaxCollectionRounds:    restoreMaxCollectionRounds(snapshot.MaxCollectionRounds),
		MaxCollectionRoundsSet: snapshot.MaxCollectionRoundsSet,
		ContextGovernor: researchspec.ContextGovernorConfig{
			ContextWindow:         snapshot.ContextWindow,
			AutoCompactTokenLimit: snapshot.AutoCompactTokenLimit,
			ReadOnlyCallCap:       snapshot.ReadOnlyCallCap,
		},
		Tolerations:                     slices.Clone(snapshot.Tolerations),
		CollectionToolIDs:               slices.Clone(snapshot.CollectionToolIDs),
		CollectionMCPToolIDs:            slices.Clone(snapshot.CollectionMCPToolIDs),
		CollectionMCPResourceIDs:        slices.Clone(snapshot.CollectionMCPResourceIDs),
		CollectionAllowedBuiltinTools:   slices.Clone(snapshot.CollectionAllowedBuiltinTools),
		CollectionQCAllowedBuiltinTools: slices.Clone(snapshot.CollectionQCAllowedBuiltinTools),
		ResearchAllowedBuiltinTools:     slices.Clone(snapshot.ResearchAllowedBuiltinTools),
		FinalQCAllowedBuiltinTools:      slices.Clone(snapshot.FinalQCAllowedBuiltinTools),
		CollectionSkillDirectories:      slices.Clone(snapshot.CollectionSkillDirectories),
		CollectionSkills:                slices.Clone(snapshot.CollectionSkills),
		CollectionDisabledSkills:        slices.Clone(snapshot.CollectionDisabledSkills),
		Starlark:                        snapshot.Starlark,
		SandboxRef:                      snapshot.SandboxRef,
		HarnessRef:                      snapshot.HarnessRef,
		ModelProviderRef:                snapshot.ModelProviderRef,
		CollectionModelProviderRef:      snapshot.CollectionModelProviderRef,
	}
	if snapshot.Collection != nil {
		configValue.Collection = &researchspec.CollectionConfig{
			HarnessRef:       snapshot.Collection.HarnessRef,
			ModelProviderRef: snapshot.Collection.ModelProviderRef,
			Model:            clonePointer(snapshot.Collection.Model),
		}
	}
	toolUses, err := restoreToolUses(snapshot.ToolUses)
	if err != nil {
		return researchspec.Config{}, err
	}
	configValue.ToolUses = toolUses
	imports, err := restoreImports(snapshot.Imports)
	if err != nil {
		return researchspec.Config{}, err
	}
	configValue.Imports = imports
	if snapshot.CollectionBatchSize > 0 {
		configValue.CollectionBatchSize = snapshot.CollectionBatchSize
	}
	if configValue.Profile == "" {
		configValue.Profile = configValue.Model
	}
	if snapshot.QC != nil {
		configValue.QC = &researchspec.QCConfig{
			Criteria: cty.MapVal(stringValues(snapshot.QC.Criteria)), Model: clonePointer(snapshot.QC.Model),
			ReasoningEffort: clonePointer(snapshot.QC.ReasoningEffort), Retry: snapshot.QC.Retry,
			ToolIDs:         slices.Clone(snapshot.QC.ToolIDs),
			AllowedTools:    restoreOptionalStringSlice(snapshot.QC.AllowedTools, snapshot.QC.AllowedToolsSet),
			ToolCallQuota:   maps.Clone(snapshot.QC.ToolCallQuota),
			DisallowedTools: slices.Clone(snapshot.QC.DisallowedTools), SkillDirectories: slices.Clone(snapshot.QC.SkillDirectories),
			DisallowedToolsSet: snapshot.QC.DisallowedToolsSet,
			Skills:             slices.Clone(snapshot.QC.Skills), DisabledSkills: slices.Clone(snapshot.QC.DisabledSkills),
			Permission: clonePointer(snapshot.QC.Permission), MaxRounds: snapshot.QC.MaxRounds,
			HarnessRef: snapshot.QC.HarnessRef, ModelProviderRef: snapshot.QC.ModelProviderRef,
		}
		if snapshot.QC.ReviseTriage != nil {
			configValue.QC.ReviseTriage = &researchspec.ReviseTriageConfig{
				Model:            clonePointer(snapshot.QC.ReviseTriage.Model),
				ReasoningEffort:  clonePointer(snapshot.QC.ReviseTriage.ReasoningEffort),
				Timeout:          time.Duration(snapshot.QC.ReviseTriage.TimeoutNanoseconds),
				MaxOutputTokens:  snapshot.QC.ReviseTriage.MaxOutputTokens,
				ModelProviderRef: snapshot.QC.ReviseTriage.ModelProviderRef,
			}
		}
	}
	if snapshot.CollectionQC != nil {
		criteria := cty.NilVal
		if len(snapshot.CollectionQC.Criteria) > 0 {
			criteria = cty.MapVal(stringValues(snapshot.CollectionQC.Criteria))
		}
		configValue.CollectionQC = &researchspec.CollectionQCConfig{
			Criteria: criteria, Model: clonePointer(snapshot.CollectionQC.Model),
			ReasoningEffort: clonePointer(snapshot.CollectionQC.ReasoningEffort),
			Retry:           snapshot.CollectionQC.Retry, Permission: clonePointer(snapshot.CollectionQC.Permission),
			HarnessRef: snapshot.CollectionQC.HarnessRef, ModelProviderRef: snapshot.CollectionQC.ModelProviderRef,
		}
	}
	return configValue, nil
}

func BuildMCPToolRegistry(planning golden.Config) mcp.ToolRegistry {
	registry := mcp.ToolRegistry{}
	for _, block := range golden.Blocks[*mcpspec.ServerBlock](planning) {
		server := block.ServerConfig()
		for _, toolName := range server.Tools {
			id := block.ToolID(toolName)
			registry[id] = mcp.Tool{ID: id, Name: toolName, Server: server.Clone()}
		}
	}
	return registry
}

func BuildMCPResourceRegistry(planning golden.Config) mcp.ResourceRegistry {
	registry := mcp.ResourceRegistry{}
	for _, block := range golden.Blocks[*mcpspec.ServerBlock](planning) {
		server := block.ServerConfig()
		for _, uri := range server.Resources {
			id := block.ResourceID(uri)
			registry[id] = mcp.Resource{ID: id, URI: uri, Server: server.Clone()}
		}
	}
	return registry
}

func resolveMCPServers(toolIDs, resourceIDs []string, registry mcp.ToolRegistry, resources mcp.ResourceRegistry) ([]mcp.Config, error) {
	servers := []mcp.Config{}
	serverIndexes := map[string]int{}
	sdkNames := map[string]string{}
	for _, id := range toolIDs {
		if !internalplan.IsMCPToolID(id) {
			return nil, fmt.Errorf("research collection_mcp_tool_ids value %q is not an mcp tool id", id)
		}
		tool, exists := registry[id]
		if !exists {
			return nil, fmt.Errorf("research collection_mcp_tool_ids references unknown mcp tool id %q", id)
		}
		sdkName := tool.SDKName()
		if existingID, exists := sdkNames[sdkName]; exists && existingID != id {
			return nil, fmt.Errorf("research collection_mcp_tool_ids MCP tools map to duplicate SDK name %q", sdkName)
		}
		sdkNames[sdkName] = id
		serverKey := tool.Server.RuntimeServerName()
		index, exists := serverIndexes[serverKey]
		if !exists {
			server := tool.Server.Clone()
			server.Tools = []string{}
			server.Resources = []string{}
			servers = append(servers, server)
			index = len(servers) - 1
			serverIndexes[serverKey] = index
		}
		if slices.Contains(servers[index].Tools, tool.Name) {
			return nil, fmt.Errorf("research collection_mcp_tool_ids contains duplicate mcp tool id %q", id)
		}
		servers[index].Tools = append(servers[index].Tools, tool.Name)
	}
	selectedResources := make(map[string]struct{}, len(resourceIDs))
	for _, id := range resourceIDs {
		if !internalplan.IsMCPResourceID(id) {
			return nil, fmt.Errorf("research collection_mcp_resource_ids value %q is not an mcp resource id", id)
		}
		resource, exists := resources[id]
		if !exists {
			return nil, fmt.Errorf("research collection_mcp_resource_ids references unknown mcp resource id %q", id)
		}
		if _, exists := selectedResources[id]; exists {
			return nil, fmt.Errorf("research collection_mcp_resource_ids contains duplicate mcp resource id %q", id)
		}
		selectedResources[id] = struct{}{}
		serverKey := resource.Server.RuntimeServerName()
		index, exists := serverIndexes[serverKey]
		if !exists {
			server := resource.Server.Clone()
			server.Tools = []string{}
			server.Resources = []string{resource.URI}
			servers = append(servers, server)
			index = len(servers) - 1
			serverIndexes[serverKey] = index
		} else if !slices.Contains(servers[index].Resources, resource.URI) {
			servers[index].Resources = append(servers[index].Resources, resource.URI)
		}
	}
	return servers, nil
}

func validateMCPToolFilters(filters []string, registry mcp.ToolRegistry, attribute string) error {
	for _, filter := range filters {
		if internalplan.IsMCPResourceID(filter) {
			return fmt.Errorf("%s does not accept mcp resource ids; use collection_mcp_resource_ids", attribute)
		}
		if strings.HasPrefix(filter, "mcp:") {
			return fmt.Errorf("%s must use generated mcp tool ids instead of SDK mcp filter names", attribute)
		}
		if !internalplan.IsMCPToolID(filter) {
			continue
		}
		if _, exists := registry[filter]; !exists {
			return fmt.Errorf("%s references mcp tool id %q that was not planned", attribute, filter)
		}
	}
	return nil
}

func cloneMCPServers(servers []mcp.Config) []mcp.Config {
	result := make([]mcp.Config, len(servers))
	for index, server := range servers {
		result[index] = server.Clone()
	}
	return result
}

func mcpServersSensitive(servers []mcp.Config) bool {
	for _, server := range servers {
		if server.HTTP != nil && server.HTTP.BearerToken != nil {
			return true
		}
	}
	return false
}

func mcpToolRegistrySensitive(registry mcp.ToolRegistry) bool {
	for _, tool := range registry {
		if mcpServersSensitive([]mcp.Config{tool.Server}) {
			return true
		}
	}
	return false
}

func mcpResourceRegistrySensitive(registry mcp.ResourceRegistry) bool {
	for _, resource := range registry {
		if mcpServersSensitive([]mcp.Config{resource.Server}) {
			return true
		}
	}
	return false
}

func snapshotToolUses(toolUses []researchspec.ToolUse) ([]toolUseSnapshot, bool, error) {
	result := make([]toolUseSnapshot, len(toolUses))
	sensitive := false
	for index, toolUse := range toolUses {
		input, inputSensitive, err := encodeCTYValue(toolUse.Input)
		if err != nil {
			return nil, false, fmt.Errorf("encode tool_use %q input: %w", toolUse.Name, err)
		}
		agent, agentSensitive, err := encodeCTYValue(toolUse.InputFromAgent)
		if err != nil {
			return nil, false, fmt.Errorf("encode tool_use %q input_from_agent: %w", toolUse.Name, err)
		}
		result[index] = toolUseSnapshot{
			Name: toolUse.Name, ToolID: toolUse.ToolID, Terminate: toolUse.Terminate,
			Input: input, InputFromAgent: agent,
			Validations: slices.Clone(toolUse.Validations),
		}
		sensitive = sensitive || inputSensitive || agentSensitive
	}
	return result, sensitive, nil
}

func restoreToolUses(snapshots []toolUseSnapshot) ([]researchspec.ToolUse, error) {
	result := make([]researchspec.ToolUse, len(snapshots))
	for index, item := range snapshots {
		input, err := decodeCTYValue(item.Input)
		if err != nil {
			return nil, fmt.Errorf("decode tool_use %q input: %w", item.Name, err)
		}
		agent, err := decodeCTYValue(item.InputFromAgent)
		if err != nil {
			return nil, fmt.Errorf("decode tool_use %q input_from_agent: %w", item.Name, err)
		}
		result[index] = researchspec.ToolUse{
			Name: item.Name, ToolID: item.ToolID, Terminate: item.Terminate,
			Input: input, InputFromAgent: agent,
			Validations: slices.Clone(item.Validations),
		}
	}
	return result, nil
}

func snapshotImports(imports []researchspec.ImportArtifact) ([]importArtifactSnapshot, bool, error) {
	result := make([]importArtifactSnapshot, len(imports))
	sensitive := false
	for index, imported := range imports {
		sources, sourceSensitive, err := encodeCTYValue(imported.Sources)
		if err != nil {
			return nil, false, fmt.Errorf("encode import_artifact %q sources: %w", imported.Name, err)
		}
		result[index] = importArtifactSnapshot{Name: imported.Name, Desc: imported.Desc, Sources: sources}
		sensitive = sensitive || sourceSensitive
	}
	return result, sensitive, nil
}

func restoreImports(snapshots []importArtifactSnapshot) ([]researchspec.ImportArtifact, error) {
	result := make([]researchspec.ImportArtifact, len(snapshots))
	for index, item := range snapshots {
		sources, err := decodeCTYValue(item.Sources)
		if err != nil {
			return nil, fmt.Errorf("decode import_artifact %q sources: %w", item.Name, err)
		}
		result[index] = researchspec.ImportArtifact{Name: item.Name, Desc: item.Desc, Sources: sources}
	}
	return result, nil
}

func encodeCTYValue(value cty.Value) (encodedCTYValue, bool, error) {
	if value == cty.NilVal || value.Type().Equals(cty.NilType) || value.IsNull() {
		value = cty.EmptyObjectVal
	}
	sensitive := corespec.IsSensitive(value)
	unmarked, _ := value.UnmarkDeep()
	if !unmarked.IsWhollyKnown() {
		return encodedCTYValue{}, false, fmt.Errorf("value must be wholly known")
	}
	encoded, err := ctyjson.Marshal(unmarked, unmarked.Type())
	if err != nil {
		return encodedCTYValue{}, false, err
	}
	return encodedCTYValue{Type: typeexpr.TypeString(unmarked.Type()), Value: encoded}, sensitive, nil
}

func decodeCTYValue(encoded encodedCTYValue) (cty.Value, error) {
	if encoded.Type == "" {
		return cty.EmptyObjectVal, nil
	}
	expression, diagnostics := hclsyntax.ParseExpression(
		[]byte(encoded.Type), "saved-tool-use-type", hcl.InitialPos,
	)
	if diagnostics.HasErrors() {
		return cty.NilVal, diagnostics
	}
	typeValue, diagnostics := typeexpr.Type(expression)
	if diagnostics.HasErrors() {
		return cty.NilVal, diagnostics
	}
	value, err := ctyjson.Unmarshal(encoded.Value, typeValue)
	if err != nil {
		return cty.NilVal, err
	}
	return value, nil
}

func (p ResearchPlan) Resolve(config researchspec.Config) (ResearchPlan, error) {
	if p.Expression == "" {
		return p, nil
	}
	resolved, err := (DynamicResearchPlan{
		ModuleScope:         p.ModuleScope,
		Providers:           p.Providers,
		RootProviders:       p.RootProviders,
		RootDefaultsCatalog: p.RootDefaultsCatalog,
		Sandboxes:           p.Sandboxes,
		RootSandboxes:       p.RootSandboxes,
		Harnesses:           p.Harnesses,
		RootHarnesses:       p.RootHarnesses,
		MCPTools:            p.MCPTools,
		MCPResources:        p.MCPResources,
	}).Resolve(config)
	if err != nil {
		return ResearchPlan{}, err
	}
	result := p
	result.Config = resolved.Config
	result.ModuleScope = resolved.ModuleScope
	result.Provider = resolved.Provider
	result.CollectionProvider = resolved.CollectionProvider
	result.QCProvider = resolved.QCProvider
	result.ReviseTriageProvider = resolved.ReviseTriageProvider
	result.CollectionQCProvider = resolved.CollectionQCProvider
	result.Sandbox = resolved.Sandbox
	result.Harness = resolved.Harness
	result.CollectionPhase = resolved.CollectionPhase
	result.CollectionQCPhase = resolved.CollectionQCPhase
	result.QCPhase = resolved.QCPhase
	result.RootDefaultsCatalog = resolved.RootDefaultsCatalog
	result.Sandboxes = resolved.Sandboxes
	result.RootSandboxes = resolved.RootSandboxes
	result.Harnesses = resolved.Harnesses
	result.RootHarnesses = resolved.RootHarnesses
	result.RootProviders = resolved.RootProviders
	result.MCPServers = cloneMCPServers(resolved.MCPServers)
	result.MCPTools = resolved.MCPTools.Clone()
	result.MCPResources = resolved.MCPResources.Clone()
	return result, nil
}

func snapshotProviderTable(planning golden.Config) (map[string]*providerSnapshot, map[string]bool, bool, error) {
	providers := make(map[string]*providerSnapshot)
	sensitive := make(map[string]bool)
	anySensitive := false
	for _, block := range golden.Blocks[*provider.ModelProviderBlock](planning) {
		snapshot, blockSensitive, err := snapshotProviderConfig(block.ProviderConfig())
		if err != nil {
			return nil, nil, false, err
		}
		address := block.Address()
		providers[address] = snapshot
		sensitive[address] = blockSensitive
		anySensitive = anySensitive || blockSensitive
	}
	return providers, sensitive, anySensitive, nil
}

func providerSnapshotForReference(
	value cty.Value,
	providers map[string]*providerSnapshot,
	sensitive map[string]bool,
	moduleScope string,
) (*providerSnapshot, bool, error) {
	address, ok, err := referenceAddress(value)
	if err != nil || !ok {
		return nil, false, err
	}
	if scope := referenceScope(value); scope != "" && scope != moduleScope {
		return nil, false, nil
	}
	snapshot, exists := providers[address]
	if !exists {
		return nil, false, nil
	}
	return snapshot, sensitive[address], nil
}

func snapshotSandboxes(planning golden.Config) map[string]sandbox.Spec {
	result := make(map[string]sandbox.Spec)
	for _, block := range golden.Blocks[*sandbox.SandboxBlock](planning) {
		spec := block.SandboxSpec()
		result[spec.Address] = spec
	}
	return result
}

func snapshotHarnesses(planning golden.Config) map[string]harness.Spec {
	result := make(map[string]harness.Spec)
	for _, block := range golden.Blocks[*harness.HarnessBlock](planning) {
		spec := block.HarnessSpec()
		result[spec.Address] = spec
	}
	return result
}

// HarnessSensitivity reports which harness blocks carry marked options or
// environment references before their cty values are converted to plain JSON.
func HarnessSensitivity(planning golden.Config) map[string]bool {
	result := make(map[string]bool)
	for _, block := range golden.Blocks[*harness.HarnessBlock](planning) {
		if ctyValueSensitive(block.Options) || ctyValueSensitive(block.EnvRefs) {
			result[block.Address()] = true
		}
	}
	return result
}

func harnessTableSensitive(values map[string]bool) bool {
	for _, sensitive := range values {
		if sensitive {
			return true
		}
	}
	return false
}

func ctyValueSensitive(value cty.Value) bool {
	if value == cty.NilVal || value.Type().Equals(cty.NilType) {
		return false
	}
	return corespec.IsSensitive(value)
}

func mergeProviderSnapshots(
	local map[string]*providerSnapshot,
	root map[string]*provider.Config,
) (map[string]*providerSnapshot, bool, error) {
	rootSnapshots, sensitive, err := snapshotProviderConfigs(root, bindingScopeRoot)
	if err != nil {
		return nil, false, err
	}
	result := make(map[string]*providerSnapshot, len(rootSnapshots)+len(local))
	maps.Copy(result, rootSnapshots)
	for address, snapshot := range local {
		result[address] = snapshot
		sensitive = sensitive || providerSnapshotSensitive(snapshot)
	}
	return result, sensitive, nil
}

func snapshotProviderConfigs(
	configs map[string]*provider.Config,
	scope string,
) (map[string]*providerSnapshot, bool, error) {
	result := make(map[string]*providerSnapshot, len(configs))
	sensitive := false
	for address, configValue := range configs {
		if configValue == nil {
			continue
		}
		snapshot, blockSensitive, err := snapshotProviderConfig(*configValue)
		if err != nil {
			return nil, false, err
		}
		snapshot.Address = address
		snapshot.Scope = scope
		result[address] = snapshot
		sensitive = sensitive || blockSensitive
	}
	return result, sensitive, nil
}

func rootExecutionTables(root RootExecutionSnapshot) (map[string]*provider.Config, map[string]sandbox.Spec, map[string]harness.Spec) {
	providers := make(map[string]*provider.Config, len(root.Providers))
	for address, configValue := range root.Providers {
		if configValue != nil {
			providers[address] = configValue
		}
	}
	sandboxes := cloneSandboxSpecs(root.Sandboxes)
	if _, ok := sandboxes[config.ImplicitHostSandboxAddress]; !ok {
		sandboxes[config.ImplicitHostSandboxAddress] = sandbox.ImplicitHostSandboxSpec()
	}
	harnesses := cloneHarnessSpecs(root.Harnesses)
	if _, ok := harnesses[config.ImplicitCopilotAddress]; !ok {
		harnesses[config.ImplicitCopilotAddress] = harness.ImplicitCopilotHarnessSpec()
	}
	return providers, sandboxes, harnesses
}

func providerSnapshotForResolved(
	configValue *provider.Config,
	local, root map[string]*provider.Config,
) (*providerSnapshot, bool, error) {
	if configValue == nil {
		return nil, false, nil
	}
	snapshot, blockSensitive, err := snapshotProviderConfig(*configValue)
	if err != nil {
		return nil, false, err
	}
	snapshot.Address, snapshot.Scope = providerBindingIdentity(configValue, local, root)
	return snapshot, blockSensitive, nil
}

func providerBindingIdentity(
	configValue *provider.Config,
	local, root map[string]*provider.Config,
) (string, string) {
	for address, candidate := range local {
		if candidate == configValue {
			return address, bindingScopeLocal
		}
	}
	for address, candidate := range root {
		if candidate == configValue {
			return address, bindingScopeRoot
		}
	}
	return "", ""
}

func providerSnapshotSensitive(snapshot *providerSnapshot) bool {
	return snapshot != nil && (snapshot.APIKey != nil || snapshot.BearerToken != nil)
}

func mergeSandboxSpecs(root, local map[string]sandbox.Spec) map[string]sandbox.Spec {
	result := cloneSandboxSpecs(root)
	for address, spec := range local {
		result[address] = spec.Clone()
	}
	return result
}

func mergeHarnessSpecs(root, local map[string]harness.Spec) map[string]harness.Spec {
	result := cloneHarnessSpecs(root)
	for address, spec := range local {
		result[address] = spec.Clone()
	}
	return result
}

func lookupSandboxSpec(specs map[string]sandbox.Spec, address string) (sandbox.Spec, bool) {
	if address == "" {
		return sandbox.Spec{}, false
	}
	if spec, ok := specs[address]; ok {
		return spec.Clone(), true
	}
	if address == config.ImplicitHostSandboxAddress {
		return sandbox.ImplicitHostSandboxSpec(), true
	}
	return sandbox.Spec{}, false
}

func lookupHarnessSpec(specs map[string]harness.Spec, address string) (harness.Spec, bool) {
	if address == "" {
		return harness.Spec{}, false
	}
	if spec, ok := specs[address]; ok {
		return spec.Clone(), true
	}
	if address == config.ImplicitCopilotAddress {
		return harness.ImplicitCopilotHarnessSpec(), true
	}
	return harness.Spec{}, false
}

func cloneSandboxSpecs(specs map[string]sandbox.Spec) map[string]sandbox.Spec {
	result := make(map[string]sandbox.Spec, len(specs))
	for address, spec := range specs {
		result[address] = spec.Clone()
	}
	return result
}

func cloneHarnessSpecs(specs map[string]harness.Spec) map[string]harness.Spec {
	result := make(map[string]harness.Spec, len(specs))
	for address, spec := range specs {
		result[address] = spec.Clone()
	}
	return result
}

func sandboxSpecPointer(spec sandbox.Spec) *sandbox.Spec {
	if spec.Address == "" {
		return nil
	}
	cloned := spec.Clone()
	return &cloned
}

func harnessSpecPointer(spec harness.Spec) *harness.Spec {
	if spec.Address == "" {
		return nil
	}
	cloned := spec.Clone()
	return &cloned
}

func restoreSandboxSpec(spec *sandbox.Spec) *sandbox.Spec {
	if spec == nil {
		return nil
	}
	cloned := spec.Clone()
	return &cloned
}

func restoreHarnessSpec(spec *harness.Spec) *harness.Spec {
	if spec == nil {
		return nil
	}
	cloned := spec.Clone()
	return &cloned
}

func clonePhaseExecutionSpec(spec *PhaseExecutionSpec) *PhaseExecutionSpec {
	if spec == nil {
		return nil
	}
	cloned := *spec
	cloned.Harness = restoreHarnessSpec(spec.Harness)
	return &cloned
}

func cloneRootCatalog(catalog config.RootDefaultsCatalog) config.RootDefaultsCatalog {
	return config.RootDefaultsCatalog{
		HarnessAddrs:  slices.Clone(catalog.HarnessAddrs),
		SandboxAddrs:  slices.Clone(catalog.SandboxAddrs),
		ProviderAddrs: slices.Clone(catalog.ProviderAddrs),
	}
}

func rootCatalogValue(catalog *config.RootDefaultsCatalog) config.RootDefaultsCatalog {
	if catalog == nil {
		return config.RootDefaultsCatalog{}
	}
	return cloneRootCatalog(*catalog)
}

func effectiveExecutionRef(value cty.Value, ref config.OptionalRef) config.OptionalRef {
	if ref.State != config.RefUnset {
		return ref
	}
	if value == cty.NilVal || value.Type().Equals(cty.NilType) {
		return config.OptionalRef{State: config.RefUnset}
	}
	unmarked, _ := value.UnmarkDeep()
	if unmarked.IsNull() {
		return config.OptionalRef{State: config.RefExplicitNull}
	}
	if address, ok, err := referenceAddress(value); err == nil && ok {
		return config.OptionalRef{State: config.RefAddress, Address: address, Scope: referenceScope(value)}
	}
	return config.OptionalRef{State: config.RefUnset}
}

func referenceScope(value cty.Value) string {
	if value == cty.NilVal || value.Type().Equals(cty.NilType) {
		return ""
	}
	unmarked, _ := value.UnmarkDeep()
	if !unmarked.IsKnown() || unmarked.IsNull() || !unmarked.Type().IsObjectType() || !unmarked.Type().HasAttribute("scope") {
		return ""
	}
	field := unmarked.GetAttr("scope")
	if !field.IsKnown() || field.IsNull() || !field.Type().Equals(cty.String) {
		return ""
	}
	return field.AsString()
}

func localReferenceAddress(ref config.OptionalRef, moduleScope string) string {
	if ref.State != config.RefAddress {
		return ""
	}
	if ref.Scope != "" && ref.Scope != moduleScope {
		return ""
	}
	return ref.Address
}

const (
	bindingScopeRoot  = config.RootModuleScope
	bindingScopeLocal = "local"
)

type providerBinding struct {
	config  *provider.Config
	address string
	scope   string
}

type harnessBinding struct {
	spec    harness.Spec
	address string
	scope   string
}

func lookupProviderByScope(
	providers, rootProviders map[string]*provider.Config,
	address, scope, moduleScope string,
) (providerBinding, bool) {
	if address == "" {
		return providerBinding{}, true
	}
	switch scope {
	case config.RootModuleScope:
		if configValue, ok := rootProviders[address]; ok && configValue != nil {
			return providerBinding{config: configValue, address: address, scope: scope}, true
		}
		if len(rootProviders) == 0 {
			if configValue, ok := providers[address]; ok && configValue != nil {
				return providerBinding{config: configValue, address: address, scope: scope}, true
			}
		}
		return providerBinding{}, false
	case "", moduleScope:
		if configValue, ok := providers[address]; ok && configValue != nil {
			return providerBinding{config: configValue, address: address, scope: scope}, true
		}
		return providerBinding{}, false
	default:
		return providerBinding{}, false
	}
}

func lookupSandboxByScope(
	sandboxes, rootSandboxes map[string]sandbox.Spec,
	address, scope, moduleScope string,
) (sandbox.Spec, bool) {
	if address == "" {
		return sandbox.Spec{}, false
	}
	switch scope {
	case config.RootModuleScope:
		if spec, ok := lookupSandboxSpec(rootSandboxes, address); ok {
			return spec, true
		}
		if len(rootSandboxes) == 0 {
			return lookupSandboxSpec(sandboxes, address)
		}
		return sandbox.Spec{}, false
	case "", moduleScope:
		return lookupSandboxSpec(sandboxes, address)
	default:
		return sandbox.Spec{}, false
	}
}

func lookupHarnessByScope(
	harnesses, rootHarnesses map[string]harness.Spec,
	address, scope, moduleScope string,
) (harness.Spec, bool) {
	if address == "" {
		return harness.Spec{}, false
	}
	switch scope {
	case config.RootModuleScope:
		if spec, ok := lookupHarnessSpec(rootHarnesses, address); ok {
			return spec, true
		}
		if len(rootHarnesses) == 0 {
			return lookupHarnessSpec(harnesses, address)
		}
		return harness.Spec{}, false
	case "", moduleScope:
		return lookupHarnessSpec(harnesses, address)
	default:
		return harness.Spec{}, false
	}
}

func resolveParentScope(ref config.OptionalRef) string {
	if ref.State == config.RefUnset {
		return config.RootModuleScope
	}
	return ref.Scope
}

func resolvePhaseHarness(
	phase string,
	override config.OptionalRef,
	parent harnessBinding,
	harnesses, rootHarnesses map[string]harness.Spec,
	moduleScope string,
) (harnessBinding, error) {
	switch override.State {
	case config.RefUnset:
		return parent, nil
	case config.RefExplicitNull:
		return harnessBinding{}, nil
	case config.RefAddress:
		spec, ok := lookupHarnessByScope(harnesses, rootHarnesses, override.Address, override.Scope, moduleScope)
		if !ok {
			return harnessBinding{}, fmt.Errorf("%s harness %q was not planned", phase, override.Address)
		}
		return harnessBinding{spec: spec, address: override.Address, scope: override.Scope}, nil
	default:
		return harnessBinding{}, fmt.Errorf("%s harness reference has unsupported state %q", phase, override.State)
	}
}

func resolvePhaseProviderBinding(
	phase string,
	override config.OptionalRef,
	address string,
	parent providerBinding,
	providers, rootProviders map[string]*provider.Config,
	moduleScope string,
) (providerBinding, error) {
	switch override.State {
	case config.RefExplicitNull:
		return providerBinding{}, nil
	case config.RefUnset:
		return parent, nil
	case config.RefAddress:
		binding, ok := lookupProviderByScope(providers, rootProviders, address, override.Scope, moduleScope)
		if address != "" && !ok {
			return providerBinding{}, fmt.Errorf("%s model_provider: provider %q was not planned", phase, address)
		}
		return binding, nil
	default:
		return providerBinding{}, fmt.Errorf("%s model_provider reference has unsupported state %q", phase, override.State)
	}
}

func resolveReviseTriageProjection(
	projection *researchspec.ReviseTriageProviderProjection,
	catalog config.RootDefaultsCatalog,
	providers, rootProviders map[string]*provider.Config,
	moduleScope string,
) (*provider.Config, error) {
	if projection == nil || !projection.Enabled {
		return nil, nil
	}
	ref, known, err := projection.EffectiveKnownRef()
	if err != nil {
		return nil, fmt.Errorf("revise_triage model_provider: %w", err)
	}
	if !known {
		return nil, nil
	}
	switch ref.State {
	case config.RefExplicitNull:
		return nil, fmt.Errorf("revise_triage model_provider cannot be explicitly null")
	case config.RefAddress:
		if strings.TrimSpace(ref.Address) == "" {
			return nil, fmt.Errorf("revise_triage model_provider reference address must not be empty")
		}
		binding, ok := lookupProviderByScope(providers, rootProviders, ref.Address, ref.Scope, moduleScope)
		if !ok || binding.config == nil {
			return nil, fmt.Errorf("revise_triage model_provider: provider %q was not planned", ref.Address)
		}
		return binding.config, nil
	case config.RefUnset:
		candidates := uniqueProviderCandidates(catalog.ProviderAddrs)
		switch len(candidates) {
		case 0:
			return nil, fmt.Errorf("revise_triage model_provider: no default model_provider available")
		case 1:
			binding, ok := lookupProviderByScope(providers, rootProviders, candidates[0], config.RootModuleScope, moduleScope)
			if !ok || binding.config == nil {
				return nil, fmt.Errorf("revise_triage model_provider: provider %q was not planned", candidates[0])
			}
			return binding.config, nil
		default:
			return nil, fmt.Errorf(
				"revise_triage model_provider must be explicitly specified when multiple model_provider blocks are declared: %s",
				strings.Join(candidates, ", "),
			)
		}
	default:
		return nil, fmt.Errorf("revise_triage model_provider reference has unsupported state %q", ref.State)
	}
}

func uniqueProviderCandidates(candidates []string) []string {
	seen := make(map[string]struct{}, len(candidates))
	result := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		if strings.TrimSpace(candidate) == "" {
			continue
		}
		if _, exists := seen[candidate]; exists {
			continue
		}
		seen[candidate] = struct{}{}
		result = append(result, candidate)
	}
	slices.Sort(result)
	return result
}

func phaseHarnessSpec(binding harnessBinding) *harness.Spec {
	if binding.address == "" || binding.spec.Address == "" {
		return nil
	}
	return harnessSpecPointer(binding.spec)
}

func phaseExecutionSpec(
	binding harnessBinding,
	resolved config.ResolvedPhaseRefs,
) *PhaseExecutionSpec {
	return &PhaseExecutionSpec{
		HarnessAddr:       binding.address,
		HarnessScope:      binding.scope,
		Harness:           phaseHarnessSpec(binding),
		ModelProviderAddr: resolved.ModelProviderAddr,
		Model:             resolved.Model,
	}
}

func resolveResearchExecution(
	catalog config.RootDefaultsCatalog,
	moduleScope string,
	providers, rootProviders map[string]*provider.Config,
	sandboxes, rootSandboxes map[string]sandbox.Spec,
	harnesses, rootHarnesses map[string]harness.Spec,
	configValue researchspec.Config,
) (ResearchPlan, error) {
	parentRefs := config.ExecutionTargetRefs{
		Harness:       effectiveExecutionRef(configValue.Harness, configValue.HarnessRef),
		Sandbox:       effectiveExecutionRef(configValue.Sandbox, configValue.SandboxRef),
		ModelProvider: effectiveExecutionRef(configValue.ModelProvider, configValue.ModelProviderRef),
	}
	resolved, err := config.ResolveExecutionDefaults(catalog, parentRefs)
	if err != nil {
		return ResearchPlan{}, err
	}
	parentSandboxScope := resolveParentScope(parentRefs.Sandbox)
	sandboxSpec, ok := lookupSandboxByScope(sandboxes, rootSandboxes, resolved.SandboxAddr, parentSandboxScope, moduleScope)
	if !ok {
		return ResearchPlan{}, fmt.Errorf("sandbox %q was not planned", resolved.SandboxAddr)
	}
	parentHarnessScope := resolveParentScope(parentRefs.Harness)
	harnessSpec, ok := lookupHarnessByScope(harnesses, rootHarnesses, resolved.HarnessAddr, parentHarnessScope, moduleScope)
	if !ok {
		return ResearchPlan{}, fmt.Errorf("harness %q was not planned", resolved.HarnessAddr)
	}
	parentHarness := harnessBinding{spec: harnessSpec, address: resolved.HarnessAddr, scope: parentHarnessScope}
	parentProvider, ok := lookupProviderByScope(
		providers, rootProviders, resolved.ModelProviderAddr, resolveParentScope(parentRefs.ModelProvider), moduleScope,
	)
	if resolved.ModelProviderAddr != "" && !ok {
		return ResearchPlan{}, fmt.Errorf("research model_provider: provider %q was not planned", resolved.ModelProviderAddr)
	}
	parentPhase := config.ResolvedPhaseRefs{
		HarnessAddr:       resolved.HarnessAddr,
		ModelProviderAddr: resolved.ModelProviderAddr,
		Model:             configValue.Model,
	}

	collectionOverride := config.PhaseOverrideRefs{}
	if configValue.Collection != nil {
		collectionOverride.Harness = effectiveExecutionRef(configValue.Collection.Harness, configValue.Collection.HarnessRef)
		collectionOverride.ModelProvider = effectiveExecutionRef(configValue.Collection.ModelProvider, configValue.Collection.ModelProviderRef)
		if configValue.Collection.Model != nil {
			collectionOverride.Model = *configValue.Collection.Model
		}
	}
	if collectionOverride.ModelProvider.State == config.RefUnset {
		flat := effectiveExecutionRef(configValue.CollectionModelProvider, configValue.CollectionModelProviderRef)
		collectionOverride.ModelProvider = flat
	}
	collectionResolved := config.ResolvePhaseOverride(parentPhase, collectionOverride)
	collectionHarness, err := resolvePhaseHarness(
		"collection", collectionOverride.Harness, parentHarness, harnesses, rootHarnesses, moduleScope,
	)
	if err != nil {
		return ResearchPlan{}, err
	}
	collectionProvider, err := resolvePhaseProviderBinding(
		"collection", collectionOverride.ModelProvider, collectionResolved.ModelProviderAddr,
		parentProvider, providers, rootProviders, moduleScope,
	)
	if err != nil {
		return ResearchPlan{}, err
	}

	collectionQCOverride := config.PhaseOverrideRefs{}
	if configValue.CollectionQC != nil {
		collectionQCOverride.Harness = effectiveExecutionRef(configValue.CollectionQC.Harness, configValue.CollectionQC.HarnessRef)
		collectionQCOverride.ModelProvider = effectiveExecutionRef(configValue.CollectionQC.ModelProvider, configValue.CollectionQC.ModelProviderRef)
		if configValue.CollectionQC.Model != nil {
			collectionQCOverride.Model = *configValue.CollectionQC.Model
		}
	}
	collectionQCResolved := config.ResolvePhaseOverride(parentPhase, collectionQCOverride)
	collectionQCHarness, err := resolvePhaseHarness(
		"collection qc", collectionQCOverride.Harness, parentHarness, harnesses, rootHarnesses, moduleScope,
	)
	if err != nil {
		return ResearchPlan{}, err
	}
	collectionQCProvider, err := resolvePhaseProviderBinding(
		"collection qc", collectionQCOverride.ModelProvider, collectionQCResolved.ModelProviderAddr,
		parentProvider, providers, rootProviders, moduleScope,
	)
	if err != nil {
		return ResearchPlan{}, err
	}

	var qcProvider providerBinding
	var qcPhase *PhaseExecutionSpec
	var qcResolved config.ResolvedPhaseRefs
	if configValue.QC != nil {
		qcOverride := config.PhaseOverrideRefs{
			Harness:       effectiveExecutionRef(configValue.QC.Harness, configValue.QC.HarnessRef),
			ModelProvider: effectiveExecutionRef(configValue.QC.ModelProvider, configValue.QC.ModelProviderRef),
		}
		if configValue.QC.Model != nil {
			qcOverride.Model = *configValue.QC.Model
		}
		qcResolved = config.ResolvePhaseOverride(parentPhase, qcOverride)
		qcHarness, harnessErr := resolvePhaseHarness(
			"qc", qcOverride.Harness, parentHarness, harnesses, rootHarnesses, moduleScope,
		)
		if harnessErr != nil {
			return ResearchPlan{}, harnessErr
		}
		qcProvider, err = resolvePhaseProviderBinding(
			"qc", qcOverride.ModelProvider, qcResolved.ModelProviderAddr,
			parentProvider, providers, rootProviders, moduleScope,
		)
		if err != nil {
			return ResearchPlan{}, err
		}
		qcPhase = phaseExecutionSpec(qcHarness, qcResolved)
	}

	var reviseTriageProvider providerBinding
	if configValue.QC != nil && configValue.QC.ReviseTriage != nil {
		reviseTriage := configValue.QC.ReviseTriage
		reviseTriageOverride := config.PhaseOverrideRefs{
			ModelProvider: effectiveExecutionRef(reviseTriage.ModelProvider, reviseTriage.ModelProviderRef),
		}
		if reviseTriage.Model != nil {
			reviseTriageOverride.Model = *reviseTriage.Model
		}
		reviseTriageResolved := config.ResolvePhaseOverride(qcResolved, reviseTriageOverride)
		reviseTriageProvider, err = resolvePhaseProviderBinding(
			"revise_triage", reviseTriageOverride.ModelProvider, reviseTriageResolved.ModelProviderAddr,
			qcProvider, providers, rootProviders, moduleScope,
		)
		if err != nil {
			return ResearchPlan{}, err
		}
		if reviseTriageProvider.config == nil {
			return ResearchPlan{}, fmt.Errorf("revise_triage model_provider: no default model_provider available")
		}
	}

	sandboxResult := sandboxSpec.Clone()
	harnessResult := harnessSpec.Clone()
	return ResearchPlan{
		Config:               configValue,
		ModuleScope:          moduleScope,
		Provider:             parentProvider.config,
		CollectionProvider:   collectionProvider.config,
		QCProvider:           qcProvider.config,
		ReviseTriageProvider: reviseTriageProvider.config,
		CollectionQCProvider: collectionQCProvider.config,
		Sandbox:              &sandboxResult,
		Harness:              &harnessResult,
		CollectionPhase:      phaseExecutionSpec(collectionHarness, collectionResolved),
		CollectionQCPhase:    phaseExecutionSpec(collectionQCHarness, collectionQCResolved),
		QCPhase:              qcPhase,
		RootDefaultsCatalog:  cloneRootCatalog(catalog),
		Sandboxes:            cloneSandboxSpecs(sandboxes),
		Harnesses:            cloneHarnessSpecs(harnesses),
	}, nil
}

func encodeResearchSnapshot(snapshot researchSnapshot, model cty.Value, sensitive bool) (cty.Value, error) {
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		return cty.NilVal, fmt.Errorf("encode research plan: %w", err)
	}
	payload := cty.StringVal(string(encoded))
	if sensitive {
		payload = corespec.MarkSensitive(payload)
	}
	return cty.ObjectVal(map[string]cty.Value{
		"model":   model,
		"payload": payload,
	}), nil
}

func decodeResearchSnapshot(value cty.Value) (researchSnapshot, bool, error) {
	snapshot, err := decodeResearchSnapshotPayload(value)
	if err != nil {
		return researchSnapshot{}, false, err
	}
	return snapshot, corespec.IsSensitive(value), nil
}

func decodeResearchSnapshotPayload(value cty.Value) (researchSnapshot, error) {
	unmarked, _ := value.UnmarkDeep()
	if !unmarked.IsKnown() || unmarked.IsNull() || !unmarked.Type().IsObjectType() ||
		!unmarked.Type().HasAttribute("payload") {
		return researchSnapshot{}, fmt.Errorf("research plan snapshot is invalid")
	}
	payload := unmarked.GetAttr("payload")
	if payload.IsNull() || !payload.IsKnown() || !payload.Type().Equals(cty.String) {
		return researchSnapshot{}, fmt.Errorf("research plan payload is invalid")
	}
	var snapshot researchSnapshot
	if err := json.Unmarshal([]byte(payload.AsString()), &snapshot); err != nil {
		return researchSnapshot{}, fmt.Errorf("decode research plan: %w", err)
	}
	return snapshot, nil
}

func snapshotModelValue(value cty.Value, snapshot researchSnapshot) cty.Value {
	unmarked, _ := value.UnmarkDeep()
	if unmarked.Type().IsObjectType() && unmarked.Type().HasAttribute("model") {
		model := unmarked.GetAttr("model")
		if model.Type().Equals(cty.String) && model.IsKnown() && !model.IsNull() {
			return model
		}
	}
	if snapshot.Expression != "" {
		return cty.StringVal("<dynamic>")
	}
	return cty.StringVal(snapshot.Model)
}

func FinalizeResearchSnapshot(value cty.Value, root RootExecutionSnapshot) (cty.Value, error) {
	snapshot, sensitive, err := decodeResearchSnapshot(value)
	if err != nil {
		return cty.NilVal, err
	}
	model := snapshotModelValue(value, snapshot)
	rootProviders, rootSandboxes, rootHarnesses := rootExecutionTables(root)
	rootProviderSnapshots, rootProviderSensitive, err := snapshotProviderConfigs(rootProviders, bindingScopeRoot)
	if err != nil {
		return cty.NilVal, err
	}
	localProviders := snapshot.Providers
	localProviderConfigs := restoreProviders(localProviders)
	providers, providerSensitive, err := mergeProviderSnapshots(localProviders, rootProviders)
	if err != nil {
		return cty.NilVal, err
	}
	snapshot.RootProviders = rootProviderSnapshots
	snapshot.Providers = providers
	catalog := cloneRootCatalog(root.Catalog)
	snapshot.RootDefaultsCatalog = &catalog
	snapshot.RootSandboxes = cloneSandboxSpecs(rootSandboxes)
	snapshot.RootHarnesses = cloneHarnessSpecs(rootHarnesses)
	snapshot.Sandboxes = mergeSandboxSpecs(rootSandboxes, snapshot.Sandboxes)
	snapshot.Harnesses = mergeHarnessSpecs(rootHarnesses, snapshot.Harnesses)
	sensitive = sensitive || providerSensitive || rootProviderSensitive ||
		harnessTableSensitive(root.SensitiveHarnesses)
	providerConfigs := make(map[string]*provider.Config, len(rootProviders)+len(localProviderConfigs))
	maps.Copy(providerConfigs, rootProviders)
	maps.Copy(providerConfigs, localProviderConfigs)
	if snapshot.Expression != "" {
		if snapshot.ReviseTriageProjection != nil && snapshot.ReviseTriageProjection.Enabled {
			resolvedProvider, resolveErr := resolveReviseTriageProjection(
				snapshot.ReviseTriageProjection, catalog, providerConfigs, rootProviders, snapshot.ModuleScope,
			)
			if resolveErr != nil {
				return cty.NilVal, resolveErr
			}
			if resolvedProvider != nil {
				reviseSnapshot, blockSensitive, snapshotErr := providerSnapshotForResolved(
					resolvedProvider, localProviderConfigs, rootProviders,
				)
				if snapshotErr != nil {
					return cty.NilVal, snapshotErr
				}
				snapshot.ReviseTriageProvider = reviseSnapshot
				sensitive = sensitive || blockSensitive
			}
		}
		return encodeResearchSnapshot(snapshot, model, sensitive)
	}
	configValue, err := decodeResearchConfig(snapshot)
	if err != nil {
		return cty.NilVal, err
	}
	plan, err := resolveResearchExecution(
		catalog,
		snapshot.ModuleScope,
		providerConfigs, rootProviders,
		snapshot.Sandboxes, rootSandboxes,
		snapshot.Harnesses, rootHarnesses,
		configValue,
	)
	if err != nil {
		return cty.NilVal, err
	}
	snapshot.Sandbox = plan.Sandbox
	snapshot.Harness = plan.Harness
	for _, target := range []struct {
		config *provider.Config
		slot   **providerSnapshot
	}{
		{plan.Provider, &snapshot.Provider},
		{plan.CollectionProvider, &snapshot.CollectionProvider},
		{plan.QCProvider, &snapshot.QCProvider},
		{plan.ReviseTriageProvider, &snapshot.ReviseTriageProvider},
		{plan.CollectionQCProvider, &snapshot.CollectionQCProvider},
	} {
		providerSnapshot, blockSensitive, snapshotErr := providerSnapshotForResolved(
			target.config, localProviderConfigs, rootProviders,
		)
		if snapshotErr != nil {
			return cty.NilVal, snapshotErr
		}
		*target.slot = providerSnapshot
		sensitive = sensitive || blockSensitive
	}
	snapshot.CollectionPhase = plan.CollectionPhase
	snapshot.CollectionQCPhase = plan.CollectionQCPhase
	snapshot.QCPhase = plan.QCPhase
	return encodeResearchSnapshot(snapshot, model, sensitive)
}

func snapshotProviderConfig(configValue provider.Config) (*providerSnapshot, bool, error) {
	headers, err := provider.MaterializeHeaders(configValue.Headers)
	if err != nil {
		return nil, false, err
	}
	return &providerSnapshot{
		Type: configValue.Type, Endpoint: configValue.Endpoint, WireAPI: clonePointer(configValue.WireAPI),
		Transport: clonePointer(configValue.Transport), Headers: headers,
		HasHeaders: !configValue.Headers.Type().Equals(cty.NilType), APIKey: clonePointer(configValue.APIKey),
		APIKeyRef: clonePointer(configValue.APIKeyRef), BearerToken: clonePointer(configValue.BearerToken),
		BearerTokenRef: clonePointer(configValue.BearerTokenRef), Retry: configValue.Retry,
	}, configValue.APIKey != nil || configValue.BearerToken != nil || provider.HeadersSensitive(configValue.Headers), nil
}

func BuildToolRegistry(
	planning golden.Config,
	modules map[string]ModulePlan,
) map[string]internalplan.ToolSpec {
	registry := make(map[string]internalplan.ToolSpec)
	for _, block := range golden.Blocks[*toolspec.GoToolBlock](planning) {
		definition := internalplan.ToolSpec{
			ID: block.Id(), Address: block.CanonicalAddress(), Kind: string(config.AddressKindGo),
			Description: block.Description, Source: block.Source, Dependencies: slices.Clone(block.Dependencies),
			Postconditions: slices.Clone(block.Postconditions), Origin: BlockOrigin(block.HclBlock()),
		}
		registry[definition.ID] = definition
	}
	for _, block := range golden.Blocks[*toolspec.ExternalToolBlock](planning) {
		definition := internalplan.ToolSpec{
			ID: block.Id(), Address: block.CanonicalAddress(), Kind: string(config.AddressKindExternal),
			Description: block.Description, Program: slices.Clone(block.Program), WorkingDir: block.WorkingDir,
			InputTypeExpression:  block.HclBlock().Attributes()["input_type"].ExprString(),
			OutputTypeExpression: block.HclBlock().Attributes()["output_type"].ExprString(),
			Postconditions:       slices.Clone(block.Postconditions), Origin: BlockOrigin(block.HclBlock()),
		}
		registry[definition.ID] = definition
	}
	for _, module := range modules {
		childRegistry := module.Saved.Tools()
		for _, output := range module.Outputs {
			value, _ := output.Value.UnmarkDeep()
			if !value.IsKnown() || value.IsNull() || !value.Type().Equals(cty.String) {
				continue
			}
			definition, ok := childRegistry[value.AsString()]
			if ok {
				registry[definition.ID] = definition
			}
		}
	}
	return registry
}

func planOrigin(block *hclsyntax.Block) internalplan.Origin {
	if block == nil {
		return internalplan.Origin{}
	}
	rangeValue := block.Range()
	filename := filepath.ToSlash(rangeValue.Filename)
	source := ""
	if raw, err := os.ReadFile(rangeValue.Filename); err == nil {
		start := max(0, rangeValue.Start.Byte-1)
		end := min(len(raw), rangeValue.End.Byte)
		if start < end {
			source = strings.TrimSpace(string(raw[start:end]))
		}
	}
	return internalplan.Origin{
		Filename: filename, StartLine: rangeValue.Start.Line, StartColumn: rangeValue.Start.Column,
		EndLine: rangeValue.End.Line, EndColumn: rangeValue.End.Column, Source: source,
	}
}

// BlockOrigin captures the HCL source location for saved-plan diagnostics.
func BlockOrigin(block *golden.HclBlock) internalplan.Origin {
	if block == nil {
		return internalplan.Origin{}
	}
	return planOrigin(block.Block)
}

func ValidateResearchToolIDs(config researchspec.Config, registry map[string]internalplan.ToolSpec) error {
	if err := validateConfiguredToolIDs(config.Policy.ToolIDs, registry, "research tool_ids"); err != nil {
		return err
	}
	if config.TerminateToolID != nil {
		if err := validateConfiguredToolIDs([]string{*config.TerminateToolID}, registry, "research terminate_tool_id"); err != nil {
			return err
		}
		definition := registry[*config.TerminateToolID]
		outputType, err := plannedToolOutputType(definition)
		if err != nil {
			return fmt.Errorf("research terminate_tool_id output type: %w", err)
		}
		if err := researchspec.ValidateTerminateOutputType(definition.Address, outputType); err != nil {
			return err
		}
	}
	if err := validateToolUseOwnership(config.ToolUses, registry); err != nil {
		return err
	}
	if err := validateConfiguredToolIDs(config.CollectionToolIDs, registry, "research collection_tool_ids"); err != nil {
		return err
	}
	if err := validatePlannedToolCallQuota(config.Policy.ToolCallQuota, registry, "research"); err != nil {
		return err
	}
	if err := validateToolFilters(config.Policy.AllowedTools, registry, "research allowed_tools"); err != nil {
		return err
	}
	if err := validateToolFilters(config.Policy.DisallowedTools, registry, "research disallowed_tools"); err != nil {
		return err
	}
	if config.QC == nil {
		return nil
	}
	if err := validateConfiguredToolIDs(config.QC.ToolIDs, registry, "qc tool_ids"); err != nil {
		return err
	}
	if err := validatePlannedToolCallQuota(config.QC.ToolCallQuota, registry, "qc"); err != nil {
		return err
	}
	if err := validateNoMCPToolFilters(config.QC.AllowedTools, "qc allowed_tools"); err != nil {
		return err
	}
	if err := validateToolFilters(config.QC.AllowedTools, registry, "qc allowed_tools"); err != nil {
		return err
	}
	if err := validateNoMCPToolFilters(config.QC.DisallowedTools, "qc disallowed_tools"); err != nil {
		return err
	}
	return validateToolFilters(config.QC.DisallowedTools, registry, "qc disallowed_tools")
}

func validateNoMCPToolFilters(filters []string, attribute string) error {
	for _, filter := range filters {
		if strings.HasPrefix(filter, "mcp:") || internalplan.IsMCPToolID(filter) || internalplan.IsMCPResourceID(filter) {
			return fmt.Errorf("%s must not contain MCP tools because MCP tools are collection-only", attribute)
		}
	}
	return nil
}

func validateToolUseOwnership(
	toolUses []researchspec.ToolUse,
	registry map[string]internalplan.ToolSpec,
) error {
	for _, toolUse := range toolUses {
		definition, ok := registry[toolUse.ToolID]
		if toolUse.ToolID == researchspec.StarlarkToolName {
			definition = internalplan.ToolSpec{
				ID: toolUse.ToolID, Address: "builtin.starlark", Kind: string(config.AddressKindBuiltin),
			}
			ok = true
		}
		if !ok {
			continue
		}
		inputType, err := plannedToolInputType(definition)
		if err != nil {
			return fmt.Errorf("tool_use %q input type: %w", toolUse.Name, err)
		}
		if !inputType.IsObjectType() {
			return fmt.Errorf("tool_use %q typed tool input must be an object", toolUse.Name)
		}
		hclOwned := toolUseValueMap(toolUse.Input)
		agentOwned := toolUseValueMap(toolUse.InputFromAgent)
		for field, value := range hclOwned {
			if !inputType.HasAttribute(field) {
				return fmt.Errorf("tool_use %q input field %q is not declared by the typed tool", toolUse.Name, field)
			}
			unmarked, _ := value.UnmarkDeep()
			if definition.ID == researchspec.StarlarkToolName && !unmarked.Type().Equals(cty.String) {
				return fmt.Errorf("tool_use %q input field %q does not match typed tool input", toolUse.Name, field)
			}
			if _, err = convert.Convert(unmarked, inputType.AttributeType(field)); err != nil {
				return fmt.Errorf("tool_use %q input field %q does not match typed tool input: %w", toolUse.Name, field, err)
			}
		}
		for field := range agentOwned {
			if !inputType.HasAttribute(field) {
				return fmt.Errorf("tool_use %q input_from_agent field %q is not declared by the typed tool", toolUse.Name, field)
			}
		}
	}
	return nil
}

func plannedToolInputType(definition internalplan.ToolSpec) (cty.Type, error) {
	if definition.ID == researchspec.StarlarkToolName {
		return cty.Object(map[string]cty.Type{"code": cty.String, "data_json": cty.String}), nil
	}
	switch definition.Kind {
	case string(config.AddressKindGo):
		analysis, err := gotool.Analyze(definition.Source)
		if err != nil {
			return cty.NilType, err
		}
		return analysis.InputType, nil
	case string(config.AddressKindExternal):
		expression, diagnostics := hclsyntax.ParseExpression(
			[]byte(definition.InputTypeExpression), "saved-tool-input-type", hcl.InitialPos,
		)
		if diagnostics.HasErrors() {
			return cty.NilType, diagnostics
		}
		inputType, _, diagnostics := typeexpr.TypeConstraintWithDefaults(expression)
		if diagnostics.HasErrors() {
			return cty.NilType, diagnostics
		}
		return inputType, nil
	default:
		return cty.NilType, fmt.Errorf("typed tool kind %q is not supported", definition.Kind)
	}
}

func plannedToolOutputType(definition internalplan.ToolSpec) (cty.Type, error) {
	switch definition.Kind {
	case string(config.AddressKindGo):
		analysis, err := gotool.Analyze(definition.Source)
		if err != nil {
			return cty.NilType, err
		}
		return analysis.OutputType, nil
	case string(config.AddressKindExternal):
		expression, diagnostics := hclsyntax.ParseExpression(
			[]byte(definition.OutputTypeExpression), "saved-tool-output-type", hcl.InitialPos,
		)
		if diagnostics.HasErrors() {
			return cty.NilType, diagnostics
		}
		outputType, _, diagnostics := typeexpr.TypeConstraintWithDefaults(expression)
		if diagnostics.HasErrors() {
			return cty.NilType, diagnostics
		}
		return outputType, nil
	default:
		return cty.NilType, fmt.Errorf("typed tool kind %q is not supported", definition.Kind)
	}
}

func toolUseValueMap(value cty.Value) map[string]cty.Value {
	if value == cty.NilVal || value.Type().Equals(cty.NilType) || value.IsNull() {
		return nil
	}
	unmarked, _ := value.UnmarkDeep()
	return unmarked.AsValueMap()
}

func validatePlannedToolCallQuota(
	quota map[string]int,
	registry map[string]internalplan.ToolSpec,
	scope string,
) error {
	for toolID := range quota {
		if internalplan.IsMCPToolID(toolID) {
			return fmt.Errorf("%s tool_call_quota does not support mcp tool id %q", scope, toolID)
		}
		if !internalplan.IsToolID(toolID) {
			continue
		}
		if _, ok := registry[toolID]; !ok {
			return fmt.Errorf("%s tool_call_quota references tool id %q that was not planned", scope, toolID)
		}
	}
	return nil
}

func validateConfiguredToolIDs(
	ids []string,
	registry map[string]internalplan.ToolSpec,
	attribute string,
) error {
	for _, id := range ids {
		if _, ok := registry[id]; !ok {
			return fmt.Errorf("%s references tool id %q that was not planned", attribute, id)
		}
	}
	return nil
}

func validateToolFilters(
	filters []string,
	registry map[string]internalplan.ToolSpec,
	attribute string,
) error {
	for _, filter := range filters {
		if _, ok := registry[filter]; ok {
			continue
		}
		if internalplan.IsToolID(filter) {
			return fmt.Errorf("%s references tool id %q that was not planned", attribute, filter)
		}
	}
	return nil
}

func referenceAddress(value cty.Value) (string, bool, error) {
	if value.Type().Equals(cty.NilType) || value.IsNull() {
		return "", false, nil
	}
	unmarked, _ := value.UnmarkDeep()
	if !unmarked.IsKnown() || !unmarked.Type().IsObjectType() || !unmarked.Type().HasAttribute("address") {
		return "", false, fmt.Errorf("planned reference does not contain an address")
	}
	return unmarked.GetAttr("address").AsString(), true, nil
}

func snapshotPolicy(policy researchspec.SessionPolicy) policySnapshot {
	return policySnapshot{
		ToolIDs:       slices.Clone(policy.ToolIDs),
		ToolCallQuota: maps.Clone(policy.ToolCallQuota),
		AllowedTools:  slices.Clone(policy.AllowedTools), AllowedToolsSet: policy.AllowedTools != nil,
		DisallowedTools:  slices.Clone(policy.DisallowedTools),
		SkillDirectories: slices.Clone(policy.SkillDirectories), Skills: slices.Clone(policy.Skills),
		DisabledSkills: slices.Clone(policy.DisabledSkills), Permission: policy.Permission,
	}
}

func restorePolicy(policy policySnapshot) researchspec.SessionPolicy {
	return researchspec.SessionPolicy{
		ToolIDs:         slices.Clone(policy.ToolIDs),
		AllowedTools:    restoreOptionalStringSlice(policy.AllowedTools, policy.AllowedToolsSet),
		ToolCallQuota:   maps.Clone(policy.ToolCallQuota),
		DisallowedTools: slices.Clone(policy.DisallowedTools), SkillDirectories: slices.Clone(policy.SkillDirectories),
		Skills: slices.Clone(policy.Skills), DisabledSkills: slices.Clone(policy.DisabledSkills), Permission: policy.Permission,
	}
}

func restoreOptionalStringSlice(values []string, explicitlySet bool) []string {
	if !explicitlySet && values == nil {
		return nil
	}
	if len(values) == 0 {
		return []string{}
	}
	return slices.Clone(values)
}

func restoreProvider(snapshot *providerSnapshot) *provider.Config {
	if snapshot == nil {
		return nil
	}
	headers := cty.NilVal
	if snapshot.HasHeaders {
		values := stringValues(snapshot.Headers)
		if len(values) == 0 {
			headers = cty.MapValEmpty(cty.String)
		} else {
			headers = cty.MapVal(values)
		}
	}
	return &provider.Config{
		Type: snapshot.Type, Endpoint: snapshot.Endpoint, WireAPI: clonePointer(snapshot.WireAPI),
		Transport: clonePointer(snapshot.Transport), Headers: headers, APIKey: clonePointer(snapshot.APIKey),
		APIKeyRef: clonePointer(snapshot.APIKeyRef), BearerToken: clonePointer(snapshot.BearerToken),
		BearerTokenRef: clonePointer(snapshot.BearerTokenRef), Retry: snapshot.Retry,
	}
}

func stringMap(value cty.Value) (map[string]string, error) {
	unmarked, _ := value.UnmarkDeep()
	if !unmarked.IsKnown() || unmarked.IsNull() || !unmarked.Type().Equals(cty.Map(cty.String)) {
		return nil, fmt.Errorf("planned string map is invalid")
	}
	result := make(map[string]string, unmarked.LengthInt())
	for name, element := range unmarked.AsValueMap() {
		result[name] = element.AsString()
	}
	return result, nil
}

func stringValues(values map[string]string) map[string]cty.Value {
	result := make(map[string]cty.Value, len(values))
	for name, value := range values {
		result[name] = cty.StringVal(value)
	}
	return result
}

func durationNanoseconds(value *time.Duration) *int64 {
	if value == nil {
		return nil
	}
	nanoseconds := int64(*value)
	return &nanoseconds
}

func nanosecondsDuration(value *int64) *time.Duration {
	if value == nil {
		return nil
	}
	duration := time.Duration(*value)
	return &duration
}

func clonePointer[T any](value *T) *T {
	if value == nil {
		return nil
	}
	result := *value
	return &result
}

// restoreMaxCollectionRounds restores the configured hard cap, falling back to
// the research default for legacy snapshots that predate the default.
func restoreMaxCollectionRounds(configured *int) *int {
	if configured != nil {
		return clonePointer(configured)
	}
	maximum := researchspec.DefaultMaxCollectionRounds
	return &maximum
}
