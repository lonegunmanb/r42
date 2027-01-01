package spec

import (
	"encoding/json"
	"fmt"

	"github.com/lonegunmanb/golden"
	"github.com/lonegunmanb/r42/internal/config"
	"github.com/lonegunmanb/r42/internal/harness"
	"github.com/lonegunmanb/r42/internal/mcp"
	internalplan "github.com/lonegunmanb/r42/internal/plan"
	"github.com/lonegunmanb/r42/internal/provider"
	researchspec "github.com/lonegunmanb/r42/internal/research/spec"
	"github.com/lonegunmanb/r42/internal/sandbox"
	corespec "github.com/lonegunmanb/r42/internal/spec"
	"github.com/zclconf/go-cty/cty"
	ctyjson "github.com/zclconf/go-cty/cty/json"
)

type DynamicResearchPlan struct {
	Expression          string
	ModuleScope         string
	Providers           map[string]*provider.Config
	RootProviders       map[string]*provider.Config
	RootDefaultsCatalog config.RootDefaultsCatalog
	Sandboxes           map[string]sandbox.Spec
	RootSandboxes       map[string]sandbox.Spec
	Harnesses           map[string]harness.Spec
	RootHarnesses       map[string]harness.Spec
	Serial              bool
	Tasks               cty.Value
	MCPTools            mcp.ToolRegistry
	MCPResources        mcp.ResourceRegistry
}

type dynamicResearchSnapshot struct {
	Expression              string                                         `json:"expression"`
	ModuleScope             string                                         `json:"module_scope,omitempty"`
	Providers               map[string]*providerSnapshot                   `json:"providers,omitempty"`
	RootProviders           map[string]*providerSnapshot                   `json:"root_providers,omitempty"`
	RootDefaultsCatalog     *config.RootDefaultsCatalog                    `json:"root_defaults_catalog,omitempty"`
	Sandboxes               map[string]sandbox.Spec                        `json:"sandboxes,omitempty"`
	RootSandboxes           map[string]sandbox.Spec                        `json:"root_sandboxes,omitempty"`
	Harnesses               map[string]harness.Spec                        `json:"harnesses,omitempty"`
	RootHarnesses           map[string]harness.Spec                        `json:"root_harnesses,omitempty"`
	Serial                  bool                                           `json:"serial,omitempty"`
	Tasks                   *dynamicTasksSnapshot                          `json:"tasks,omitempty"`
	ReviseTriageProjections []*researchspec.ReviseTriageProviderProjection `json:"revise_triage_projections,omitempty"`
	MCPTools                mcp.ToolRegistry                               `json:"mcp_tools,omitempty"`
	MCPResources            mcp.ResourceRegistry                           `json:"mcp_resources,omitempty"`
}

type dynamicTasksSnapshot struct {
	Type  json.RawMessage `json:"type"`
	Value json.RawMessage `json:"value"`
}

func EncodeDynamicResearchPlan(
	block *researchspec.DynamicResearchBlock,
	planning golden.Config,
	registry map[string]internalplan.ToolSpec,
) (cty.Value, error) {
	if block == nil {
		return cty.NilVal, fmt.Errorf("dynamic research block is required")
	}
	expression := block.TasksExpression()
	if expression == "" {
		return cty.NilVal, fmt.Errorf("dynamic research tasks expression is required")
	}
	moduleScope := planningModuleScope(planning)
	providers, sensitive, err := snapshotAllProviders(planning)
	if err != nil {
		return cty.NilVal, err
	}
	sensitive = sensitive || harnessTableSensitive(HarnessSensitivity(planning))
	sensitive = sensitive || corespec.IsSensitive(block.Tasks)
	mcpTools := BuildMCPToolRegistry(planning)
	if block.Tasks.IsWhollyKnown() {
		configs, _, decodeErr := researchspec.DecodeDynamicTasks(block.Tasks)
		if decodeErr != nil {
			return cty.NilVal, decodeErr
		}
		for index, config := range configs {
			if validateErr := ValidateResearchToolIDs(config, registry); validateErr != nil {
				return cty.NilVal, fmt.Errorf("dynamic research task %d: %w", index, validateErr)
			}
		}
	}
	var taskSnapshot *dynamicTasksSnapshot
	if block.Tasks.IsWhollyKnown() {
		unmarked, _ := block.Tasks.UnmarkDeep()
		typeJSON, typeErr := ctyjson.MarshalType(unmarked.Type())
		valueJSON, valueErr := ctyjson.Marshal(unmarked, unmarked.Type())
		if typeErr == nil && valueErr == nil {
			taskSnapshot = &dynamicTasksSnapshot{Type: typeJSON, Value: valueJSON}
		}
	}
	var projections []*researchspec.ReviseTriageProviderProjection
	if !block.Tasks.IsWhollyKnown() {
		projections, err = researchspec.ExtractDynamicReviseTriageProjections(block.Tasks)
		if err != nil {
			return cty.NilVal, err
		}
	}
	encoded, err := json.Marshal(dynamicResearchSnapshot{
		Expression: expression, ModuleScope: moduleScope, Providers: providers,
		Sandboxes: snapshotSandboxes(planning), Harnesses: snapshotHarnesses(planning),
		Serial: block.Serial, Tasks: taskSnapshot, MCPTools: mcpTools, MCPResources: BuildMCPResourceRegistry(planning),
		ReviseTriageProjections: projections,
	})
	if err != nil {
		return cty.NilVal, fmt.Errorf("encode dynamic research plan: %w", err)
	}
	payload := cty.StringVal(string(encoded))
	if sensitive {
		payload = corespec.MarkSensitive(payload)
	}
	return cty.ObjectVal(map[string]cty.Value{
		"model":   cty.StringVal("<dynamic>"),
		"payload": payload,
	}), nil
}

func DecodeDynamicResearchPlan(value cty.Value) (DynamicResearchPlan, error) {
	snapshot, sensitive, err := decodeDynamicResearchSnapshot(value)
	if err != nil {
		return DynamicResearchPlan{}, err
	}
	return dynamicResearchPlanFromSnapshot(snapshot, sensitive)
}

func dynamicResearchPlanFromSnapshot(snapshot dynamicResearchSnapshot, sensitive bool) (DynamicResearchPlan, error) {
	result := DynamicResearchPlan{
		Expression:          snapshot.Expression,
		ModuleScope:         snapshot.ModuleScope,
		Providers:           restoreProviders(snapshot.Providers),
		RootProviders:       restoreProviders(snapshot.RootProviders),
		RootDefaultsCatalog: rootCatalogValue(snapshot.RootDefaultsCatalog),
		Sandboxes:           cloneSandboxSpecs(snapshot.Sandboxes),
		RootSandboxes:       cloneSandboxSpecs(snapshot.RootSandboxes),
		Harnesses:           cloneHarnessSpecs(snapshot.Harnesses),
		RootHarnesses:       cloneHarnessSpecs(snapshot.RootHarnesses),
		Serial:              snapshot.Serial,
		MCPTools:            snapshot.MCPTools.Clone(),
		MCPResources:        snapshot.MCPResources.Clone(),
	}
	if snapshot.Tasks != nil {
		taskType, err := ctyjson.UnmarshalType(snapshot.Tasks.Type)
		if err != nil {
			return DynamicResearchPlan{}, fmt.Errorf("decode dynamic research task type: %w", err)
		}
		tasks, err := ctyjson.Unmarshal(snapshot.Tasks.Value, taskType)
		if err != nil {
			return DynamicResearchPlan{}, fmt.Errorf("decode dynamic research tasks: %w", err)
		}
		if sensitive {
			tasks = corespec.MarkSensitive(tasks)
		}
		result.Tasks = tasks
	}
	return result, nil
}

func decodeDynamicResearchSnapshot(value cty.Value) (dynamicResearchSnapshot, bool, error) {
	unmarked, _ := value.UnmarkDeep()
	if !unmarked.IsKnown() || unmarked.IsNull() || !unmarked.Type().IsObjectType() ||
		!unmarked.Type().HasAttribute("payload") {
		return dynamicResearchSnapshot{}, false, fmt.Errorf("dynamic research plan snapshot is invalid")
	}
	payload := unmarked.GetAttr("payload")
	if payload.IsNull() || !payload.IsKnown() || !payload.Type().Equals(cty.String) {
		return dynamicResearchSnapshot{}, false, fmt.Errorf("dynamic research plan payload is invalid")
	}
	var snapshot dynamicResearchSnapshot
	if err := json.Unmarshal([]byte(payload.AsString()), &snapshot); err != nil {
		return dynamicResearchSnapshot{}, false, fmt.Errorf("decode dynamic research plan: %w", err)
	}
	if snapshot.Expression == "" {
		return dynamicResearchSnapshot{}, false, fmt.Errorf("dynamic research plan expression is required")
	}
	return snapshot, corespec.IsSensitive(value), nil
}

func FinalizeDynamicResearchSnapshot(value cty.Value, root RootExecutionSnapshot) (cty.Value, error) {
	snapshot, sensitive, err := decodeDynamicResearchSnapshot(value)
	if err != nil {
		return cty.NilVal, err
	}
	rootProviders, rootSandboxes, rootHarnesses := rootExecutionTables(root)
	rootProviderSnapshots, rootProviderSensitive, err := snapshotProviderConfigs(rootProviders, bindingScopeRoot)
	if err != nil {
		return cty.NilVal, err
	}
	providers, providerSensitive, err := mergeProviderSnapshots(snapshot.Providers, rootProviders)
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
	plan, err := dynamicResearchPlanFromSnapshot(snapshot, sensitive)
	if err != nil {
		return cty.NilVal, err
	}
	if plan.Tasks != cty.NilVal && !plan.Tasks.Type().Equals(cty.NilType) && plan.Tasks.IsWhollyKnown() {
		configs, _, decodeErr := researchspec.DecodeDynamicTasks(plan.Tasks)
		if decodeErr != nil {
			return cty.NilVal, decodeErr
		}
		for index, configValue := range configs {
			if _, resolveErr := plan.Resolve(configValue); resolveErr != nil {
				return cty.NilVal, fmt.Errorf("dynamic research task %d: %w", index, resolveErr)
			}
		}
	}
	for index, projection := range snapshot.ReviseTriageProjections {
		if projection == nil {
			continue
		}
		if _, resolveErr := resolveReviseTriageProjection(
			projection, catalog, plan.Providers, plan.RootProviders, plan.ModuleScope,
		); resolveErr != nil {
			return cty.NilVal, fmt.Errorf("dynamic research task %d: %w", index, resolveErr)
		}
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		return cty.NilVal, fmt.Errorf("encode dynamic research plan: %w", err)
	}
	payload := cty.StringVal(string(encoded))
	if sensitive {
		payload = corespec.MarkSensitive(payload)
	}
	return cty.ObjectVal(map[string]cty.Value{
		"model":   cty.StringVal("<dynamic>"),
		"payload": payload,
	}), nil
}

func (p DynamicResearchPlan) Resolve(configValue researchspec.Config) (ResearchPlan, error) {
	if err := validateMCPToolFilters(configValue.Policy.AllowedTools, p.MCPTools, "research allowed_tools"); err != nil {
		return ResearchPlan{}, err
	}
	if err := validateMCPToolFilters(configValue.Policy.DisallowedTools, p.MCPTools, "research disallowed_tools"); err != nil {
		return ResearchPlan{}, err
	}
	if configValue.QC != nil {
		if err := validateNoMCPToolFilters(configValue.QC.AllowedTools, "qc allowed_tools"); err != nil {
			return ResearchPlan{}, err
		}
		if err := validateNoMCPToolFilters(configValue.QC.DisallowedTools, "qc disallowed_tools"); err != nil {
			return ResearchPlan{}, err
		}
	}
	mcpServers, err := resolveMCPServers(configValue.CollectionMCPToolIDs, configValue.CollectionMCPResourceIDs, p.MCPTools, p.MCPResources)
	if err != nil {
		return ResearchPlan{}, err
	}
	resolved, err := resolveResearchExecution(
		p.RootDefaultsCatalog, p.ModuleScope, p.Providers, p.RootProviders,
		p.Sandboxes, p.RootSandboxes, p.Harnesses, p.RootHarnesses, configValue,
	)
	if err != nil {
		return ResearchPlan{}, err
	}
	resolved.Providers = p.Providers
	resolved.RootProviders = p.RootProviders
	resolved.RootSandboxes = p.RootSandboxes
	resolved.RootHarnesses = p.RootHarnesses
	resolved.MCPServers = mcpServers
	resolved.MCPTools = p.MCPTools.Clone()
	resolved.MCPResources = p.MCPResources.Clone()
	return resolved, nil
}

func snapshotAllProviders(planning golden.Config) (map[string]*providerSnapshot, bool, error) {
	providers, _, sensitive, err := snapshotProviderTable(planning)
	return providers, sensitive, err
}

func restoreProviders(snapshots map[string]*providerSnapshot) map[string]*provider.Config {
	result := make(map[string]*provider.Config, len(snapshots))
	for address, snapshot := range snapshots {
		result[address] = restoreProvider(snapshot)
	}
	return result
}
