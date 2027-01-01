package spec

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	r42config "github.com/lonegunmanb/r42/internal/config"
	internalplan "github.com/lonegunmanb/r42/internal/plan"
	"github.com/lonegunmanb/r42/internal/provider"
	corespec "github.com/lonegunmanb/r42/internal/spec"
	"github.com/zclconf/go-cty/cty"
)

const (
	DefaultMaxProtocolAttempts   = 10
	DefaultMaxQCRounds           = 5
	DefaultCollectionBatchSize   = 10
	DefaultMaxCollectionRounds   = 10
	DefaultCollectionQCCriterion = "The registered evidence artifacts must provide sufficient evidence to answer the research task."

	DefaultReviseTriageTimeout         = 60 * time.Second
	DefaultReviseTriageMaxOutputTokens = 2048
	MinReviseTriageTimeout             = 5 * time.Second
	MaxReviseTriageTimeout             = 5 * time.Minute
	MinReviseTriageMaxOutputTokens     = 256
	MaxReviseTriageMaxOutputTokens     = 16384
)

var collectionBlockedBuiltIns = []string{
	"web_search", "web_fetch", "bash", "powershell", "read_powershell", "list_powershell", "shell",
	"edit", "create", "glob", "task", "ask_user", "curl",
}

var closedWorldBuiltIns = []string{
	"web_search", "web_fetch", "bash", "powershell", "read_powershell", "list_powershell",
	"shell", "edit", "create", "glob", "task", "ask_user",
}

// CollectionBlockedBuiltinTools returns the built-ins denied by default in a
// Collection session.
func CollectionBlockedBuiltinTools() []string {
	return slices.Clone(collectionBlockedBuiltIns)
}

// ClosedWorldBuiltinTools returns the built-ins denied by default in a closed
// Research or QC session.
func ClosedWorldBuiltinTools() []string {
	return slices.Clone(closedWorldBuiltIns)
}

type Permission string

const PermissionApproveAll Permission = "approve_all"

// PhaseMode selects the sessions that a research workflow creates.
type PhaseMode string

const (
	PhaseModeFull           PhaseMode = "full"
	PhaseModeCollectionOnly PhaseMode = "collection_only"
	PhaseModeResearchOnly   PhaseMode = "research_only"
)

type SessionPolicy struct {
	ToolIDs          []string
	ToolCallQuota    map[string]int
	AllowedTools     []string
	DisallowedTools  []string
	SkillDirectories []string
	Skills           []string
	DisabledSkills   []string
	Permission       Permission
}

type Config struct {
	PhaseMode                       PhaseMode
	Sandbox                         cty.Value
	Harness                         cty.Value
	ModelProvider                   cty.Value
	SandboxRef                      r42config.OptionalRef
	HarnessRef                      r42config.OptionalRef
	ModelProviderRef                r42config.OptionalRef
	Model                           string
	Profile                         string
	ReasoningEffort                 *string
	SystemPrompt                    string
	FinalQCStrictness               string
	Prompt                          *string
	TerminateToolID                 *string
	TerminateToolIDSet              bool
	MaxProtocolAttempts             int
	Timeout                         *time.Duration
	Retry                           provider.RetryOverride
	Policy                          SessionPolicy
	Artifacts                       []Artifact
	Imports                         []ImportArtifact
	ToolUses                        []ToolUse
	QC                              *QCConfig
	CollectionModelProvider         cty.Value
	CollectionModelProviderRef      r42config.OptionalRef
	Collection                      *CollectionConfig
	CollectionToolIDs               []string
	CollectionMCPToolIDs            []string
	CollectionMCPResourceIDs        []string
	CollectionAllowedBuiltinTools   []string
	CollectionQCAllowedBuiltinTools []string
	ResearchAllowedBuiltinTools     []string
	FinalQCAllowedBuiltinTools      []string
	CollectionSkillDirectories      []string
	CollectionSkills                []string
	CollectionDisabledSkills        []string
	CollectionBatchSize             int
	CollectionBatchSizeSet          bool
	MaxCollectionRounds             *int
	MaxCollectionRoundsSet          bool
	CollectionQC                    *CollectionQCConfig
	ContextGovernor                 ContextGovernorConfig
	Tolerations                     []TolerationConfig
	Starlark                        StarlarkConfig
}

const (
	FinalQCStrictnessStrict   = "strict"
	FinalQCStrictnessBalanced = "balanced"
	FinalQCStrictnessBrief    = "brief"
	DefaultFinalQCStrictness  = FinalQCStrictnessBalanced
)

func defaultFinalQCStrictness(value string) string {
	if value == "" {
		return DefaultFinalQCStrictness
	}
	return value
}

func finalQCStrictnessValue(value *string) string {
	if value == nil {
		return DefaultFinalQCStrictness
	}
	return *value
}

func validateFinalQCStrictness(value string) error {
	if value == "" {
		return errors.New("final_qc_strictness must not be empty")
	}
	switch value {
	case FinalQCStrictnessStrict, FinalQCStrictnessBalanced, FinalQCStrictnessBrief:
		return nil
	default:
		return fmt.Errorf("final_qc_strictness must be strict, balanced, or brief")
	}
}

// ImportArtifact grants a block read access to artifacts declared by another block.
type ImportArtifact struct {
	Name    string
	Desc    string
	Sources cty.Value
}

// ToolUse assigns typed-tool input fields to HCL or to the research agent.
type ToolUse struct {
	Name           string
	ToolID         string
	Terminate      bool
	Input          cty.Value
	InputFromAgent cty.Value
	Validations    []corespec.Condition
}

func (c Config) ProfileName() string {
	if c.Profile == "" {
		return c.Model
	}
	return c.Profile
}

// EffectivePhaseMode returns the explicit mode or the legacy-compatible full workflow.
func (c Config) EffectivePhaseMode() PhaseMode {
	if c.PhaseMode == "" {
		return PhaseModeFull
	}
	return c.PhaseMode
}

func (c Config) Validate() error {
	if strings.TrimSpace(c.Model) == "" {
		return errors.New("research model is required")
	}
	if c.Profile != "" && strings.TrimSpace(c.Profile) == "" {
		return errors.New("research profile must not be empty")
	}
	if strings.TrimSpace(c.SystemPrompt) == "" {
		return errors.New("research system prompt is required")
	}
	starlark := c.Starlark
	if starlark == (StarlarkConfig{}) {
		starlark = DefaultStarlarkConfig()
	}
	if err := starlark.validate(); err != nil {
		return err
	}
	if err := c.ContextGovernor.Validate(); err != nil {
		return fmt.Errorf("research: %w", err)
	}
	if err := validateTolerations(c.Tolerations); err != nil {
		return err
	}
	if err := validateFinalQCStrictness(defaultFinalQCStrictness(c.FinalQCStrictness)); err != nil {
		return fmt.Errorf("research: %w", err)
	}
	if err := validateOptionalProviderReference(c.ModelProvider, "research model_provider"); err != nil {
		return err
	}
	if err := validateOptionalKindReference(c.Sandbox, "sandbox", "sandbox.", "research sandbox"); err != nil {
		return err
	}
	if err := validateOptionalKindReference(c.Harness, "harness", "harness.", "research harness"); err != nil {
		return err
	}
	if err := validateOptionalRefKind(c.SandboxRef, "sandbox", "sandbox.", "research sandbox"); err != nil {
		return err
	}
	if err := validateOptionalRefKind(c.HarnessRef, "harness", "harness.", "research harness"); err != nil {
		return err
	}
	if err := validateOptionalRefKind(c.ModelProviderRef, "provider", "model_provider.", "research model_provider"); err != nil {
		return err
	}
	if err := validateOptionalRefKind(c.CollectionModelProviderRef, "provider", "model_provider.", "research collection_model_provider"); err != nil {
		return err
	}
	if err := validateToolIDs(c.Policy.ToolIDs, "research tool_ids"); err != nil {
		return err
	}
	if err := validateToolIDs(c.CollectionToolIDs, "research collection_tool_ids"); err != nil {
		return err
	}
	if err := validateToolIDs(c.CollectionMCPToolIDs, "research collection_mcp_tool_ids"); err != nil {
		return err
	}
	if err := validateToolIDs(c.CollectionMCPResourceIDs, "research collection_mcp_resource_ids"); err != nil {
		return err
	}
	if err := validateAllowedBuiltinTools(c.CollectionAllowedBuiltinTools, "research collection_allowed_builtin_tools", CollectionBlockedBuiltinTools()); err != nil {
		return err
	}
	if err := validateAllowedBuiltinTools(c.CollectionQCAllowedBuiltinTools, "research collection_qc_allowed_builtin_tools", ClosedWorldBuiltinTools()); err != nil {
		return err
	}
	if err := validateAllowedBuiltinTools(c.ResearchAllowedBuiltinTools, "research research_allowed_builtin_tools", ClosedWorldBuiltinTools()); err != nil {
		return err
	}
	if err := validateAllowedBuiltinTools(c.FinalQCAllowedBuiltinTools, "research final_qc_allowed_builtin_tools", ClosedWorldBuiltinTools()); err != nil {
		return err
	}
	if err := validateOptionalProviderReference(c.CollectionModelProvider, "research collection_model_provider"); err != nil {
		return err
	}
	if err := c.validateCollectionConflict(); err != nil {
		return err
	}
	if c.Collection != nil {
		if err := c.Collection.Validate(); err != nil {
			return err
		}
	}
	researchToolIDs := slices.Clone(c.Policy.ToolIDs)
	if c.TerminateToolID != nil {
		researchToolIDs = append(researchToolIDs, *c.TerminateToolID)
	}
	researchToolIDs = append(researchToolIDs, c.CollectionToolIDs...)
	if err := validateToolCallQuota(c.Policy.ToolCallQuota, researchToolIDs, "research"); err != nil {
		return err
	}
	if err := validateOptionalToolID(c.TerminateToolID, "research terminate_tool_id"); err != nil {
		return err
	}
	if err := validateToolUses(c.ToolUses); err != nil {
		return err
	}
	if c.ReasoningEffort != nil && strings.TrimSpace(*c.ReasoningEffort) == "" {
		return errors.New("research reasoning effort must not be empty")
	}
	if c.MaxProtocolAttempts < 0 {
		return errors.New("research max protocol attempts must be positive")
	}
	if c.Timeout != nil && *c.Timeout <= 0 {
		return errors.New("research timeout must be positive")
	}
	if c.CollectionBatchSize <= 0 {
		return errors.New("research collection batch size must be positive")
	}
	if c.MaxCollectionRounds != nil && *c.MaxCollectionRounds <= 0 {
		return errors.New("research max collection rounds must be positive")
	}
	if err := validatePermission(defaultPermission(c.Policy.Permission)); err != nil {
		return fmt.Errorf("research: %w", err)
	}
	if err := c.Retry.Validate(); err != nil {
		return fmt.Errorf("research retry: %w", err)
	}
	artifactNames := make(map[string]struct{}, len(c.Artifacts))
	for _, artifact := range c.Artifacts {
		if err := artifact.Validate(); err != nil {
			return err
		}
		if _, exists := artifactNames[artifact.Name]; exists {
			return fmt.Errorf("artifact %s is declared more than once", artifact.Name)
		}
		artifactNames[artifact.Name] = struct{}{}
	}
	importNames := make(map[string]struct{}, len(c.Imports))
	for _, imported := range c.Imports {
		if strings.TrimSpace(imported.Name) == "" {
			return errors.New("import_artifact name is required")
		}
		if _, exists := importNames[imported.Name]; exists {
			return fmt.Errorf("import_artifact %q is declared more than once", imported.Name)
		}
		if strings.TrimSpace(imported.Desc) == "" {
			return fmt.Errorf("import_artifact %q desc is required", imported.Name)
		}
		if err := validateArtifactSources(imported.Sources, "import_artifact "+imported.Name+" sources"); err != nil {
			return err
		}
		importNames[imported.Name] = struct{}{}
	}
	if c.QC != nil {
		if err := c.QC.Validate(); err != nil {
			return err
		}
		if err := c.validateReviseTriageProvider(); err != nil {
			return err
		}
	}
	if c.CollectionQC != nil {
		if err := c.CollectionQC.Validate(); err != nil {
			return err
		}
	}
	return c.validatePhaseMode()
}

func (c Config) validatePhaseMode() error {
	switch c.EffectivePhaseMode() {
	case PhaseModeFull:
		return nil
	case PhaseModeCollectionOnly:
		return c.validateCollectionOnly()
	case PhaseModeResearchOnly:
		return c.validateResearchOnly()
	default:
		return errors.New("research phase_mode must be full, collection_only, or research_only")
	}
}

func (c Config) validateCollectionOnly() error {
	if len(terminatingToolUses(c.ToolUses)) != 1 {
		return errors.New("collection_only requires exactly one terminating tool_use")
	}
	if hasResearchToolIDs(c.Policy.ToolIDs, c.ToolUses) {
		return errors.New("collection_only forbids tool_ids")
	}
	if c.TerminateToolIDSet {
		return errors.New("collection_only forbids terminate_tool_id")
	}
	if len(c.Policy.SkillDirectories) > 0 || len(c.Policy.Skills) > 0 || len(c.Policy.DisabledSkills) > 0 {
		return errors.New("collection_only forbids research skills")
	}
	if c.CollectionBatchSizeSet {
		return errors.New("collection_only forbids collection_batch_size")
	}
	if c.MaxCollectionRoundsSet {
		return errors.New("collection_only forbids max_collection_rounds")
	}
	if c.CollectionQC != nil {
		return errors.New("collection_only forbids collection_qc")
	}
	if c.QC != nil {
		return errors.New("collection_only forbids qc")
	}
	if len(c.CollectionQCAllowedBuiltinTools) > 0 {
		return errors.New("collection_only forbids collection_qc_allowed_builtin_tools")
	}
	if len(c.ResearchAllowedBuiltinTools) > 0 {
		return errors.New("collection_only forbids research_allowed_builtin_tools")
	}
	if len(c.FinalQCAllowedBuiltinTools) > 0 {
		return errors.New("collection_only forbids final_qc_allowed_builtin_tools")
	}
	return nil
}

func (c Config) validateResearchOnly() error {
	if c.CollectionModelProviderRef.State != r42config.RefUnset || hasValue(c.CollectionModelProvider) {
		return errors.New("research_only forbids collection_model_provider")
	}
	if c.Collection != nil {
		return errors.New("research_only forbids collection")
	}
	if len(c.CollectionToolIDs) > 0 {
		return errors.New("research_only forbids collection_tool_ids")
	}
	if len(c.CollectionMCPToolIDs) > 0 {
		return errors.New("research_only forbids collection_mcp_tool_ids")
	}
	if len(c.CollectionMCPResourceIDs) > 0 {
		return errors.New("research_only forbids collection_mcp_resource_ids")
	}
	if len(c.CollectionAllowedBuiltinTools) > 0 {
		return errors.New("research_only forbids collection_allowed_builtin_tools")
	}
	if len(c.CollectionQCAllowedBuiltinTools) > 0 {
		return errors.New("research_only forbids collection_qc_allowed_builtin_tools")
	}
	if len(c.CollectionSkillDirectories) > 0 || len(c.CollectionSkills) > 0 || len(c.CollectionDisabledSkills) > 0 {
		return errors.New("research_only forbids collection skills")
	}
	if c.CollectionBatchSizeSet {
		return errors.New("research_only forbids collection_batch_size")
	}
	if c.MaxCollectionRoundsSet {
		return errors.New("research_only forbids max_collection_rounds")
	}
	if c.CollectionQC != nil {
		return errors.New("research_only forbids collection_qc")
	}
	return nil
}

func (c Config) validateCollectionConflict() error {
	if c.Collection == nil {
		return nil
	}
	collectionProvider := effectiveOptionalRef(c.Collection.ModelProvider, c.Collection.ModelProviderRef)
	flatProvider := effectiveOptionalRef(c.CollectionModelProvider, c.CollectionModelProviderRef)
	if collectionProvider.State != r42config.RefUnset && flatProvider.State != r42config.RefUnset {
		return errors.New("collection model_provider cannot be combined with collection_model_provider")
	}
	return nil
}

func terminatingToolUses(toolUses []ToolUse) []ToolUse {
	result := make([]ToolUse, 0, 1)
	for _, toolUse := range toolUses {
		if toolUse.Terminate {
			result = append(result, toolUse)
		}
	}
	return result
}

func hasResearchToolIDs(toolIDs []string, toolUses []ToolUse) bool {
	configuredToolUses := make(map[string]struct{}, len(toolUses))
	for _, toolUse := range toolUses {
		configuredToolUses[toolUse.ToolID] = struct{}{}
	}
	for _, toolID := range toolIDs {
		if _, exists := configuredToolUses[toolID]; !exists {
			return true
		}
	}
	return false
}

func validateAllowedBuiltinTools(values []string, field string, blocked []string) error {
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("%s must not contain empty values", field)
		}
		if !slices.Contains(blocked, value) {
			return fmt.Errorf("%s may only allow fixed blocked built-in tools", field)
		}
		if _, exists := seen[value]; exists {
			return fmt.Errorf("%s must not contain duplicate value %q", field, value)
		}
		seen[value] = struct{}{}
	}
	return nil
}

func validateToolUses(toolUses []ToolUse) error {
	names := make(map[string]struct{}, len(toolUses))
	tools := make(map[string]struct{}, len(toolUses))
	terminateCount := 0
	for _, toolUse := range toolUses {
		if strings.TrimSpace(toolUse.Name) == "" {
			return errors.New("tool_use name is required")
		}
		if _, exists := names[toolUse.Name]; exists {
			return fmt.Errorf("tool_use %q is declared more than once", toolUse.Name)
		}
		names[toolUse.Name] = struct{}{}
		if strings.TrimSpace(toolUse.ToolID) == "" {
			return fmt.Errorf("tool_use %q tool_id is required", toolUse.Name)
		}
		if _, exists := tools[toolUse.ToolID]; exists {
			return fmt.Errorf("typed tool %q is used more than once", toolUse.ToolID)
		}
		tools[toolUse.ToolID] = struct{}{}
		input, err := toolUseObject(toolUse.Input, "input")
		if err != nil {
			return fmt.Errorf("tool_use %q: %w", toolUse.Name, err)
		}
		agent, err := toolUseObject(toolUse.InputFromAgent, "input_from_agent")
		if err != nil {
			return fmt.Errorf("tool_use %q: %w", toolUse.Name, err)
		}
		if err := validateAgentInputFields(agent); err != nil {
			return fmt.Errorf("tool_use %q %w", toolUse.Name, err)
		}
		for field := range input.AsValueMap() {
			if agent.Type().HasAttribute(field) {
				return fmt.Errorf("tool_use %q input field %q has multiple owners", toolUse.Name, field)
			}
		}
		if toolUse.Terminate {
			terminateCount++
		}
	}
	if terminateCount > 1 {
		return errors.New("research must have at most one terminating tool_use")
	}
	return nil
}

func validateAgentInputFields(fields cty.Value) error {
	for name, field := range fields.AsValueMap() {
		unmarked, _ := field.UnmarkDeep()
		if !unmarked.Type().IsObjectType() || !unmarked.Type().HasAttribute("desc") || !unmarked.Type().HasAttribute("sources") {
			return fmt.Errorf("input_from_agent field %q must be an object with desc and sources", name)
		}
		description := unmarked.GetAttr("desc")
		if !description.Type().Equals(cty.String) || !description.IsKnown() || description.IsNull() || strings.TrimSpace(description.AsString()) == "" {
			return fmt.Errorf("input_from_agent field %q desc must be a non-empty string", name)
		}
		sources := unmarked.GetAttr("sources")
		if !sources.Type().IsListType() && !sources.Type().IsTupleType() {
			return fmt.Errorf("input_from_agent field %q sources must be a list of artifact objects", name)
		}
		if !sources.IsKnown() {
			continue
		}
		for _, source := range sources.AsValueSlice() {
			if !source.Type().IsObjectType() {
				return fmt.Errorf("input_from_agent field %q sources must contain artifact objects", name)
			}
			for _, attribute := range []string{"id", "name", "kind", "type", "path", "description"} {
				if !source.Type().HasAttribute(attribute) {
					return fmt.Errorf("input_from_agent field %q source is missing %q", name, attribute)
				}
				if !source.GetAttr(attribute).Type().Equals(cty.String) {
					return fmt.Errorf("input_from_agent field %q source field %q must be a string", name, attribute)
				}
			}
			for _, attribute := range []string{"required", "non_empty"} {
				if !source.Type().HasAttribute(attribute) {
					return fmt.Errorf("input_from_agent field %q source is missing %q", name, attribute)
				}
				if !source.GetAttr(attribute).Type().Equals(cty.Bool) {
					return fmt.Errorf("input_from_agent field %q source field %q must be a bool", name, attribute)
				}
			}
			kind := source.GetAttr("kind")
			if kind.IsKnown() && !kind.IsNull() && kind.AsString() != "artifact" {
				return fmt.Errorf("input_from_agent field %q source kind must be artifact", name)
			}
			artifactType := source.GetAttr("type")
			if artifactType.IsKnown() && !artifactType.IsNull() && artifactType.AsString() != "file" && artifactType.AsString() != "directory" {
				return fmt.Errorf("input_from_agent field %q source type must be file or directory", name)
			}
		}
	}
	return nil
}

func validateArtifactSources(sources cty.Value, name string) error {
	if sources == cty.NilVal || sources.IsNull() {
		return fmt.Errorf("%s must be a list of artifact objects", name)
	}
	unmarked, _ := sources.UnmarkDeep()
	if !unmarked.Type().IsListType() && !unmarked.Type().IsTupleType() {
		return fmt.Errorf("%s must be a list of artifact objects", name)
	}
	if !unmarked.IsKnown() {
		return nil
	}
	for _, source := range unmarked.AsValueSlice() {
		if !source.Type().IsObjectType() || !source.Type().HasAttribute("kind") {
			return fmt.Errorf("%s must contain artifact objects", name)
		}
		kind := source.GetAttr("kind")
		if kind.IsKnown() && !kind.IsNull() && (!kind.Type().Equals(cty.String) || kind.AsString() != "artifact") {
			return fmt.Errorf("%s must contain artifact objects", name)
		}
	}
	return nil
}

func toolUseObject(value cty.Value, name string) (cty.Value, error) {
	if value == cty.NilVal || value.Type().Equals(cty.NilType) || value.IsNull() {
		return cty.EmptyObjectVal, nil
	}
	unmarked, _ := value.UnmarkDeep()
	if !unmarked.Type().IsObjectType() && !unmarked.Type().IsMapType() {
		return cty.NilVal, fmt.Errorf("%s must be an object", name)
	}
	if unmarked.Type().IsMapType() {
		return cty.ObjectVal(unmarked.AsValueMap()), nil
	}
	return unmarked, nil
}

type QCConfig struct {
	Criteria           cty.Value
	Harness            cty.Value
	HarnessRef         r42config.OptionalRef
	ModelProvider      cty.Value
	ModelProviderRef   r42config.OptionalRef
	Model              *string
	ReasoningEffort    *string
	Retry              provider.RetryOverride
	ToolIDs            []string
	ToolCallQuota      map[string]int
	AllowedTools       []string
	DisallowedTools    []string
	DisallowedToolsSet bool
	SkillDirectories   []string
	Skills             []string
	DisabledSkills     []string
	Permission         *Permission
	MaxRounds          int
	ReviseTriage       *ReviseTriageConfig
}

// ReviseTriageConfig configures the optional Final QC revise_triage block.
type ReviseTriageConfig struct {
	ModelProvider    cty.Value
	ModelProviderRef r42config.OptionalRef
	Model            *string
	ReasoningEffort  *string
	Timeout          time.Duration
	MaxOutputTokens  int
}

func (c ReviseTriageConfig) Validate() error {
	if err := validateOptionalProviderReference(c.ModelProvider, "revise_triage model_provider"); err != nil {
		return err
	}
	if err := validateOptionalRefKind(c.ModelProviderRef, "provider", "model_provider.", "revise_triage model_provider"); err != nil {
		return err
	}
	if c.Model != nil && strings.TrimSpace(*c.Model) == "" {
		return errors.New("revise_triage model must not be empty")
	}
	if c.ReasoningEffort != nil {
		switch *c.ReasoningEffort {
		case "low", "medium", "high":
		default:
			return errors.New("revise_triage reasoning_effort must be low, medium, or high")
		}
	}
	if c.Timeout < MinReviseTriageTimeout || c.Timeout > MaxReviseTriageTimeout {
		return errors.New("revise_triage timeout must be between 5s and 5m")
	}
	if c.MaxOutputTokens < MinReviseTriageMaxOutputTokens || c.MaxOutputTokens > MaxReviseTriageMaxOutputTokens {
		return errors.New("revise_triage max_output_tokens must be between 256 and 16384")
	}
	return nil
}

// ContextGovernorConfig tunes the session context window and read-only quota.
type ContextGovernorConfig struct {
	ContextWindow         int `json:"context_window,omitempty"`
	AutoCompactTokenLimit int `json:"auto_compact_token_limit,omitempty"`
	ReadOnlyCallCap       int `json:"read_only_call_cap,omitempty"`
}

func (c ContextGovernorConfig) Validate() error {
	if c.ContextWindow < 0 {
		return errors.New("context_window must be positive")
	}
	if c.AutoCompactTokenLimit < 0 {
		return errors.New("auto_compact_token_limit must be positive")
	}
	if c.ReadOnlyCallCap < 0 {
		return errors.New("read_only_call_cap must be positive")
	}
	if c.ContextWindow > 0 && c.AutoCompactTokenLimit > 0 && c.AutoCompactTokenLimit >= c.ContextWindow {
		return errors.New("auto_compact_token_limit must be less than context_window")
	}
	return nil
}

// TolerationConfig mirrors a single scheduling toleration entry.
type TolerationConfig struct {
	Key      string `json:"key"`
	Operator string `json:"operator"`
	Value    string `json:"value,omitempty"`
	Effect   string `json:"effect"`
}

func validateTolerations(tolerations []TolerationConfig) error {
	for index, toleration := range tolerations {
		if strings.TrimSpace(toleration.Key) == "" {
			return fmt.Errorf("tolerations[%d] key must not be empty", index)
		}
		switch toleration.Operator {
		case "Equal":
			if toleration.Value == "" {
				return fmt.Errorf("tolerations[%d] value is required for Equal operator", index)
			}
		case "Exists":
			if toleration.Value != "" {
				return fmt.Errorf("tolerations[%d] value must be empty for Exists operator", index)
			}
		default:
			return fmt.Errorf("tolerations[%d] operator must be Equal or Exists", index)
		}
		switch toleration.Effect {
		case "NoSchedule", "PreferNoSchedule", "NoExecute":
		default:
			return fmt.Errorf("tolerations[%d] effect must be NoSchedule, PreferNoSchedule, or NoExecute", index)
		}
	}
	return nil
}

func (c Config) validateReviseTriageProvider() error {
	if c.QC == nil || c.QC.ReviseTriage == nil {
		return nil
	}
	ref := effectiveOptionalRef(c.QC.ReviseTriage.ModelProvider, c.QC.ReviseTriage.ModelProviderRef)
	if ref.State == r42config.RefUnset {
		ref = effectiveOptionalRef(c.QC.ModelProvider, c.QC.ModelProviderRef)
	}
	if ref.State == r42config.RefUnset {
		ref = effectiveOptionalRef(c.ModelProvider, c.ModelProviderRef)
	}
	if ref.State == r42config.RefExplicitNull {
		return errors.New("revise_triage model_provider cannot be explicitly null")
	}
	return nil
}

func (c QCConfig) Validate() error {
	if err := validateCriteria(c.Criteria, "qc"); err != nil {
		return err
	}
	if err := validateOptionalKindReference(c.Harness, "harness", "harness.", "qc harness"); err != nil {
		return err
	}
	if err := validateOptionalRefKind(c.HarnessRef, "harness", "harness.", "qc harness"); err != nil {
		return err
	}
	if err := validateToolIDs(c.ToolIDs, "qc tool_ids"); err != nil {
		return err
	}
	if err := validateOptionalProviderReference(c.ModelProvider, "qc model_provider"); err != nil {
		return err
	}
	if err := validateOptionalRefKind(c.ModelProviderRef, "provider", "model_provider.", "qc model_provider"); err != nil {
		return err
	}
	if err := validateToolCallQuota(c.ToolCallQuota, c.ToolIDs, "qc"); err != nil {
		return err
	}
	if c.Model != nil && strings.TrimSpace(*c.Model) == "" {
		return errors.New("qc model must not be empty")
	}
	if c.ReasoningEffort != nil && strings.TrimSpace(*c.ReasoningEffort) == "" {
		return errors.New("qc reasoning effort must not be empty")
	}
	if c.Permission != nil {
		if err := validatePermission(*c.Permission); err != nil {
			return fmt.Errorf("qc: %w", err)
		}
	}
	if c.MaxRounds < 0 {
		return errors.New("qc max rounds must be positive")
	}
	if err := c.Retry.Validate(); err != nil {
		return fmt.Errorf("qc retry: %w", err)
	}
	if c.ReviseTriage != nil {
		if err := c.ReviseTriage.Validate(); err != nil {
			return err
		}
	}
	return nil
}

func validateCriteria(criteria cty.Value, scope string) error {
	if criteria.Type().Equals(cty.NilType) {
		return fmt.Errorf("%s criteria must be a non-empty map of string", scope)
	}
	unmarked, _ := criteria.UnmarkDeep()
	if !unmarked.IsWhollyKnown() {
		return fmt.Errorf("%s criteria must be wholly known during plan", scope)
	}
	if !unmarked.Type().Equals(cty.Map(cty.String)) {
		return fmt.Errorf("%s criteria must be map of string", scope)
	}
	if unmarked.IsNull() || unmarked.LengthInt() == 0 {
		return fmt.Errorf("%s criteria must be a non-empty map of string", scope)
	}
	for _, value := range unmarked.AsValueMap() {
		if value.IsNull() {
			return fmt.Errorf("%s criteria values must not be null", scope)
		}
	}
	return nil
}

// CollectionQCConfig configures the mandatory Collection QC phase. A nil
// CollectionQC on Config represents the default mandatory Collection QC
// behavior: the research model and default semantic sufficiency criteria.
type CollectionQCConfig struct {
	Criteria         cty.Value
	Harness          cty.Value
	HarnessRef       r42config.OptionalRef
	ModelProvider    cty.Value
	ModelProviderRef r42config.OptionalRef
	Model            *string
	ReasoningEffort  *string
	Retry            provider.RetryOverride
	Permission       *Permission
}

func (c CollectionQCConfig) Validate() error {
	if hasValue(c.Criteria) {
		if err := validateCriteria(c.Criteria, "collection qc"); err != nil {
			return err
		}
	}
	if err := validateOptionalKindReference(c.Harness, "harness", "harness.", "collection qc harness"); err != nil {
		return err
	}
	if err := validateOptionalRefKind(c.HarnessRef, "harness", "harness.", "collection qc harness"); err != nil {
		return err
	}
	if err := validateOptionalProviderReference(c.ModelProvider, "collection qc model_provider"); err != nil {
		return err
	}
	if err := validateOptionalRefKind(c.ModelProviderRef, "provider", "model_provider.", "collection qc model_provider"); err != nil {
		return err
	}
	if c.Model != nil && strings.TrimSpace(*c.Model) == "" {
		return errors.New("collection qc model must not be empty")
	}
	if c.ReasoningEffort != nil && strings.TrimSpace(*c.ReasoningEffort) == "" {
		return errors.New("collection qc reasoning effort must not be empty")
	}
	if c.Permission != nil {
		if err := validatePermission(*c.Permission); err != nil {
			return fmt.Errorf("collection qc: %w", err)
		}
	}
	if err := c.Retry.Validate(); err != nil {
		return fmt.Errorf("collection qc retry: %w", err)
	}
	return nil
}

// CollectionConfig configures the Collection phase overrides declared by the
// v2 collection {} block.
type CollectionConfig struct {
	Harness          cty.Value
	HarnessRef       r42config.OptionalRef
	ModelProvider    cty.Value
	ModelProviderRef r42config.OptionalRef
	Model            *string
}

func (c CollectionConfig) Validate() error {
	if err := validateOptionalKindReference(c.Harness, "harness", "harness.", "collection harness"); err != nil {
		return err
	}
	if err := validateOptionalRefKind(c.HarnessRef, "harness", "harness.", "collection harness"); err != nil {
		return err
	}
	if err := validateOptionalProviderReference(c.ModelProvider, "collection model_provider"); err != nil {
		return err
	}
	if err := validateOptionalRefKind(c.ModelProviderRef, "provider", "model_provider.", "collection model_provider"); err != nil {
		return err
	}
	if c.Model != nil && strings.TrimSpace(*c.Model) == "" {
		return errors.New("collection model must not be empty")
	}
	return nil
}

// EffectiveCollectionQC resolves the Collection QC phase configuration from
// the research defaults and the optional collection_qc overrides.
type EffectiveCollectionQC struct {
	Criteria          cty.Value
	HarnessAddr       string
	ModelProviderAddr string
	ModelProvider     cty.Value
	Model             string
	Profile           string
	ReasoningEffort   *string
	Retry             provider.RetryPolicy
	Permission        Permission
}

type EffectiveCollection struct {
	HarnessAddr       string
	ModelProviderAddr string
	ModelProvider     cty.Value
	Model             string
	Profile           string
	ReasoningEffort   *string
	Retry             provider.RetryPolicy
	Permission        Permission
}

func DefaultCollectionQCCriteria() cty.Value {
	return cty.MapVal(map[string]cty.Value{
		"sufficiency": cty.StringVal(DefaultCollectionQCCriterion),
	})
}

func (c Config) EffectiveCollectionQC(providerRetry provider.RetryPolicy) (EffectiveCollectionQC, error) {
	if err := c.Validate(); err != nil {
		return EffectiveCollectionQC{}, err
	}
	researchRetry, err := provider.MergeRetry(providerRetry, c.Retry)
	if err != nil {
		return EffectiveCollectionQC{}, fmt.Errorf("research retry: %w", err)
	}
	parent := c.researchPhaseRefs()
	parentProviderRef := effectiveOptionalRef(c.ModelProvider, c.ModelProviderRef)
	overrideProviderRef := r42config.OptionalRef{State: r42config.RefUnset}
	overrideProviderValue := cty.NilVal
	override := r42config.PhaseOverrideRefs{}
	if c.CollectionQC != nil {
		overrideProviderRef = effectiveOptionalRef(c.CollectionQC.ModelProvider, c.CollectionQC.ModelProviderRef)
		overrideProviderValue = c.CollectionQC.ModelProvider
		override = r42config.PhaseOverrideRefs{
			Harness:       effectiveOptionalRef(c.CollectionQC.Harness, c.CollectionQC.HarnessRef),
			ModelProvider: overrideProviderRef,
		}
		if c.CollectionQC.Model != nil {
			override.Model = *c.CollectionQC.Model
		}
	}
	resolved := r42config.ResolvePhaseOverride(parent, override)
	profile := c.ProfileName()
	if c.CollectionQC != nil && c.CollectionQC.Model != nil {
		profile = *c.CollectionQC.Model
	}
	effective := EffectiveCollectionQC{
		HarnessAddr:       resolved.HarnessAddr,
		ModelProviderAddr: resolved.ModelProviderAddr,
		ModelProvider:     resolvePhaseModelProvider(parentProviderRef, c.ModelProvider, overrideProviderRef, overrideProviderValue, resolved.ModelProviderAddr),
		Model:             resolved.Model,
		Profile:           profile,
		ReasoningEffort:   cloneStringPointer(c.ReasoningEffort),
		Retry:             researchRetry,
		Permission:        defaultPermission(c.Policy.Permission),
		Criteria:          DefaultCollectionQCCriteria(),
	}
	if c.CollectionQC == nil {
		return effective, nil
	}
	effective.Retry, err = provider.MergeRetry(researchRetry, c.CollectionQC.Retry)
	if err != nil {
		return EffectiveCollectionQC{}, fmt.Errorf("collection qc retry: %w", err)
	}
	if c.CollectionQC.ReasoningEffort != nil {
		effective.ReasoningEffort = cloneStringPointer(c.CollectionQC.ReasoningEffort)
	}
	if c.CollectionQC.Permission != nil {
		effective.Permission = *c.CollectionQC.Permission
	}
	if hasValue(c.CollectionQC.Criteria) {
		effective.Criteria = c.CollectionQC.Criteria
	}
	return effective, nil
}

// EffectiveCollection resolves the Collection phase configuration from the
// research defaults and the optional collection {} block or v1 flat
// collection_model_provider override.
func (c Config) EffectiveCollection(providerRetry provider.RetryPolicy) (EffectiveCollection, error) {
	if err := c.Validate(); err != nil {
		return EffectiveCollection{}, err
	}
	researchRetry, err := provider.MergeRetry(providerRetry, c.Retry)
	if err != nil {
		return EffectiveCollection{}, fmt.Errorf("research retry: %w", err)
	}
	parent := c.researchPhaseRefs()
	parentProviderRef := effectiveOptionalRef(c.ModelProvider, c.ModelProviderRef)
	overrideProviderRef := r42config.OptionalRef{State: r42config.RefUnset}
	overrideProviderValue := cty.NilVal
	override := r42config.PhaseOverrideRefs{}
	if c.Collection != nil {
		overrideProviderRef = effectiveOptionalRef(c.Collection.ModelProvider, c.Collection.ModelProviderRef)
		overrideProviderValue = c.Collection.ModelProvider
		override.Harness = effectiveOptionalRef(c.Collection.Harness, c.Collection.HarnessRef)
		if c.Collection.Model != nil {
			override.Model = *c.Collection.Model
		}
	}
	if overrideProviderRef.State == r42config.RefUnset {
		flatRef := effectiveOptionalRef(c.CollectionModelProvider, c.CollectionModelProviderRef)
		if flatRef.State != r42config.RefUnset {
			overrideProviderRef = flatRef
			overrideProviderValue = c.CollectionModelProvider
		}
	}
	override.ModelProvider = overrideProviderRef
	resolved := r42config.ResolvePhaseOverride(parent, override)
	profile := c.ProfileName()
	if c.Collection != nil && c.Collection.Model != nil {
		profile = *c.Collection.Model
	}
	return EffectiveCollection{
		HarnessAddr:       resolved.HarnessAddr,
		ModelProviderAddr: resolved.ModelProviderAddr,
		ModelProvider:     resolvePhaseModelProvider(parentProviderRef, c.ModelProvider, overrideProviderRef, overrideProviderValue, resolved.ModelProviderAddr),
		Model:             resolved.Model,
		Profile:           profile,
		ReasoningEffort:   cloneStringPointer(c.ReasoningEffort),
		Retry:             researchRetry,
		Permission:        defaultPermission(c.Policy.Permission),
	}, nil
}

type EffectiveQC struct {
	Criteria          cty.Value
	HarnessAddr       string
	ModelProviderAddr string
	ModelProvider     cty.Value
	Model             string
	Profile           string
	ReasoningEffort   *string
	Retry             provider.RetryPolicy
	ToolIDs           []string
	ToolCallQuota     map[string]int
	AllowedTools      []string
	DisallowedTools   []string
	SkillDirectories  []string
	Skills            []string
	DisabledSkills    []string
	Permission        Permission
	MaxRounds         int
}

func (c Config) EffectiveQC(providerRetry provider.RetryPolicy) (EffectiveQC, error) {
	if c.QC == nil {
		return EffectiveQC{}, errors.New("research qc is not configured")
	}
	if err := c.Validate(); err != nil {
		return EffectiveQC{}, err
	}
	researchRetry, err := provider.MergeRetry(providerRetry, c.Retry)
	if err != nil {
		return EffectiveQC{}, fmt.Errorf("research retry: %w", err)
	}
	qcRetry, err := provider.MergeRetry(researchRetry, c.QC.Retry)
	if err != nil {
		return EffectiveQC{}, fmt.Errorf("qc retry: %w", err)
	}
	parent := c.researchPhaseRefs()
	parentProviderRef := effectiveOptionalRef(c.ModelProvider, c.ModelProviderRef)
	overrideProviderRef := effectiveOptionalRef(c.QC.ModelProvider, c.QC.ModelProviderRef)
	override := r42config.PhaseOverrideRefs{
		Harness:       effectiveOptionalRef(c.QC.Harness, c.QC.HarnessRef),
		ModelProvider: overrideProviderRef,
	}
	if c.QC.Model != nil {
		override.Model = *c.QC.Model
	}
	resolved := r42config.ResolvePhaseOverride(parent, override)
	reasoningEffort := cloneStringPointer(c.ReasoningEffort)
	if c.QC.ReasoningEffort != nil {
		reasoningEffort = cloneStringPointer(c.QC.ReasoningEffort)
	}
	permission := defaultPermission(c.Policy.Permission)
	if c.QC.Permission != nil {
		permission = *c.QC.Permission
	}
	maxRounds := c.QC.MaxRounds
	disallowedTools := slices.Clone(c.QC.DisallowedTools)
	if disallowedTools == nil {
		disallowedTools = DefaultQCDisallowedTools()
	}
	profile := c.ProfileName()
	if c.QC.Model != nil {
		profile = *c.QC.Model
	}
	return EffectiveQC{
		Criteria:          c.QC.Criteria,
		HarnessAddr:       resolved.HarnessAddr,
		ModelProviderAddr: resolved.ModelProviderAddr,
		ModelProvider:     resolvePhaseModelProvider(parentProviderRef, c.ModelProvider, overrideProviderRef, c.QC.ModelProvider, resolved.ModelProviderAddr),
		Model:             resolved.Model,
		Profile:           profile,
		ReasoningEffort:   reasoningEffort,
		Retry:             qcRetry,
		ToolIDs:           slices.Clone(c.QC.ToolIDs),
		ToolCallQuota:     maps.Clone(c.QC.ToolCallQuota),
		AllowedTools:      slices.Clone(c.QC.AllowedTools),
		DisallowedTools:   disallowedTools,
		SkillDirectories:  slices.Clone(c.QC.SkillDirectories),
		Skills:            slices.Clone(c.QC.Skills),
		DisabledSkills:    slices.Clone(c.QC.DisabledSkills),
		Permission:        permission,
		MaxRounds:         maxRounds,
	}, nil
}

func DefaultQCDisallowedTools() []string {
	return []string{"bash", "powershell", "edit", "task", "ask_user"}
}

func validatePermission(permission Permission) error {
	if permission != PermissionApproveAll {
		return fmt.Errorf("permission must be %s", PermissionApproveAll)
	}
	return nil
}

func defaultPermission(permission Permission) Permission {
	if permission == "" {
		return PermissionApproveAll
	}
	return permission
}

func hasValue(value cty.Value) bool {
	return !value.Type().Equals(cty.NilType) && !value.IsNull()
}

func optionalRefAddress(ref r42config.OptionalRef) string {
	if ref.State == r42config.RefAddress {
		return ref.Address
	}
	return ""
}

func effectiveOptionalRef(value cty.Value, ref r42config.OptionalRef) r42config.OptionalRef {
	if ref.State != r42config.RefUnset {
		return ref
	}
	if value == cty.NilVal || value.Type().Equals(cty.NilType) {
		return r42config.OptionalRef{State: r42config.RefUnset}
	}
	unmarked, _ := value.UnmarkDeep()
	if unmarked.IsNull() {
		return r42config.OptionalRef{State: r42config.RefExplicitNull}
	}
	if address, _, ok := referenceIdentity(value); ok {
		return r42config.OptionalRef{State: r42config.RefAddress, Address: address}
	}
	return r42config.OptionalRef{State: r42config.RefUnset}
}

func (c Config) researchPhaseRefs() r42config.ResolvedPhaseRefs {
	return r42config.ResolvedPhaseRefs{
		HarnessAddr:       optionalRefAddress(effectiveOptionalRef(c.Harness, c.HarnessRef)),
		ModelProviderAddr: optionalRefAddress(effectiveOptionalRef(c.ModelProvider, c.ModelProviderRef)),
		Model:             c.Model,
	}
}

func resolvePhaseModelProvider(
	parentRef r42config.OptionalRef,
	parentValue cty.Value,
	overrideRef r42config.OptionalRef,
	overrideValue cty.Value,
	resolvedAddr string,
) cty.Value {
	if resolvedAddr == "" {
		if overrideRef.State == r42config.RefExplicitNull || parentRef.State == r42config.RefExplicitNull {
			return cty.NullVal(cty.EmptyObject)
		}
		return cty.NilVal
	}
	if overrideRef.State == r42config.RefAddress && overrideRef.Address == resolvedAddr && hasValue(overrideValue) {
		return overrideValue
	}
	if parentRef.State == r42config.RefAddress && parentRef.Address == resolvedAddr && hasValue(parentValue) {
		return parentValue
	}
	return cty.ObjectVal(map[string]cty.Value{
		"address": cty.StringVal(resolvedAddr),
		"kind":    cty.StringVal("provider"),
	})
}

func validateOptionalKindReference(value cty.Value, kind, prefix, name string) error {
	if !hasValue(value) {
		return nil
	}
	address, actualKind, ok := referenceIdentity(value)
	if !ok || actualKind != kind || !hasNamedPrefix(address, prefix) {
		return fmt.Errorf("%s must be a %s reference", name, kind)
	}
	return nil
}

func validateOptionalRefKind(ref r42config.OptionalRef, kind, prefix, name string) error {
	switch ref.State {
	case r42config.RefUnset, r42config.RefExplicitNull:
		return nil
	case r42config.RefAddress:
		if !hasNamedPrefix(ref.Address, prefix) {
			return fmt.Errorf("%s must be a %s reference", name, kind)
		}
		return nil
	default:
		return fmt.Errorf("%s reference has unsupported state %q", name, ref.State)
	}
}

func validateOptionalProviderReference(value cty.Value, name string) error {
	if !hasValue(value) {
		return nil
	}
	address, kind, ok := referenceIdentity(value)
	if !ok || kind != "provider" || !hasNamedPrefix(address, "model_provider.") {
		return fmt.Errorf("%s must be a provider reference", name)
	}
	return nil
}

func validateOptionalToolID(value *string, name string) error {
	if value == nil {
		return nil
	}
	if strings.TrimSpace(*value) == "" {
		return fmt.Errorf("%s must not be empty", name)
	}
	return nil
}

func validateToolIDs(values []string, name string) error {
	for _, value := range values {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("%s must not contain empty values", name)
		}
	}
	return nil
}

func validateToolCallQuota(quota map[string]int, sessionToolIDs []string, scope string) error {
	for toolName, limit := range quota {
		if strings.TrimSpace(toolName) == "" {
			return fmt.Errorf("%s tool_call_quota must not contain an empty tool name", scope)
		}
		if limit < 0 {
			return fmt.Errorf("%s tool_call_quota for %q must be non-negative", scope, toolName)
		}
		if internalplan.IsMCPToolID(toolName) {
			return fmt.Errorf("%s tool_call_quota does not support mcp tool id %q", scope, toolName)
		}
		if internalplan.IsToolID(toolName) && !slices.Contains(sessionToolIDs, toolName) {
			return fmt.Errorf("%s tool_call_quota references tool id %q that is not configured for this session", scope, toolName)
		}
	}
	return nil
}

func referenceIdentity(value cty.Value) (string, string, bool) {
	unmarked, _ := value.UnmarkDeep()
	if !unmarked.IsKnown() || unmarked.IsNull() || !unmarked.Type().IsObjectType() {
		return "", "", false
	}
	fields := make(map[string]string, 2)
	for _, attribute := range []string{"address", "kind"} {
		if !unmarked.Type().HasAttribute(attribute) {
			return "", "", false
		}
		field := unmarked.GetAttr(attribute)
		if !field.IsKnown() || field.IsNull() || !field.Type().Equals(cty.String) {
			return "", "", false
		}
		fields[attribute] = field.AsString()
	}
	return fields["address"], fields["kind"], true
}

func referenceScope(value cty.Value) string {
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

func hasNamedPrefix(value, prefix string) bool {
	return strings.HasPrefix(value, prefix) && len(value) > len(prefix)
}

func cloneStringPointer(value *string) *string {
	if value == nil {
		return nil
	}
	result := *value
	return &result
}
