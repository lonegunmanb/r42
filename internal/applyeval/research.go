package applyeval

import (
	"errors"
	"fmt"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	modulespec "github.com/lonegunmanb/r42/internal/module/spec"
	"github.com/lonegunmanb/r42/internal/plan"
	researchspec "github.com/lonegunmanb/r42/internal/research/spec"
	"github.com/zclconf/go-cty/cty"
)

var ErrUnresolvedUpstream = errors.New("unresolved upstream")

type MaterializedDynamicResearch struct {
	Serial bool
	Tasks  []MaterializedResearchTask
}

type MaterializedResearchTask struct {
	Index     int
	Address   string
	TaskValue cty.Value
	Plan      modulespec.ResearchPlan
}

// EvalReadyResearch resolves a static research node. Nodes whose configuration
// was deferred at plan time are evaluated through the five-step pipeline.
func EvalReadyResearch(
	evalCtx *hcl.EvalContext,
	node plan.NodeSpec,
	tools map[string]plan.ToolSpec,
) (modulespec.ResearchPlan, error) {
	planned, err := modulespec.DecodeResearchPlan(node.Config)
	if err != nil {
		return modulespec.ResearchPlan{}, err
	}
	if planned.Expression == "" {
		return planned, nil
	}
	nodeCtx, err := contextWithBlockWorkingDirectory(evalCtx, node.Address)
	if err != nil {
		return modulespec.ResearchPlan{}, err
	}
	value, err := evaluateDeferredExpression(nodeCtx, planned.Expression, "research "+node.Address)
	if err != nil {
		return modulespec.ResearchPlan{}, err
	}
	if !isWhollyKnown(value) {
		return modulespec.ResearchPlan{}, ErrUnresolvedUpstream
	}
	if err := validateSingleResearchConfigValue(value, "research "+node.Address); err != nil {
		return modulespec.ResearchPlan{}, err
	}
	config, err := researchspec.DecodeDynamicTask(value)
	if err != nil {
		return modulespec.ResearchPlan{}, fmt.Errorf("research %s config: %w", node.Address, err)
	}
	config, err = researchspec.ResolveArtifactReferences(config)
	if err != nil {
		return modulespec.ResearchPlan{}, fmt.Errorf("research %s artifacts: %w", node.Address, err)
	}
	resolved, err := planned.Resolve(config)
	if err != nil {
		return modulespec.ResearchPlan{}, err
	}
	if err := modulespec.ValidateResearchToolIDs(config, tools); err != nil {
		return modulespec.ResearchPlan{}, err
	}
	return resolved, nil
}

// EvalDynamicResearch evaluates the deferred dynamic tasks expression and
// materializes every task in index order.
func EvalDynamicResearch(
	evalCtx *hcl.EvalContext,
	node plan.NodeSpec,
	tools map[string]plan.ToolSpec,
) (MaterializedDynamicResearch, error) {
	planned, err := modulespec.DecodeDynamicResearchPlan(node.Config)
	if err != nil {
		return MaterializedDynamicResearch{}, err
	}
	nodeCtx, err := contextWithBlockWorkingDirectory(evalCtx, node.Address)
	if err != nil {
		return MaterializedDynamicResearch{}, err
	}
	value, err := evaluateDeferredExpression(nodeCtx, planned.Expression, "dynamic research "+node.Address)
	if err != nil {
		return MaterializedDynamicResearch{}, err
	}
	if !isWhollyKnown(value) {
		return MaterializedDynamicResearch{}, ErrUnresolvedUpstream
	}
	configs, taskValues, err := decodeDynamicTasksSafe(value)
	if err != nil {
		return MaterializedDynamicResearch{}, fmt.Errorf("dynamic research %s tasks: %w", node.Address, err)
	}
	tasks := make([]MaterializedResearchTask, len(configs))
	for index, config := range configs {
		resolvedConfig, resolveErr := researchspec.ResolveArtifactReferences(config)
		if resolveErr != nil {
			return MaterializedDynamicResearch{}, fmt.Errorf("dynamic research task %d: %w", index, resolveErr)
		}
		resolved, resolveErr := planned.Resolve(resolvedConfig)
		if resolveErr != nil {
			return MaterializedDynamicResearch{}, fmt.Errorf("dynamic research task %d: %w", index, resolveErr)
		}
		if validateErr := modulespec.ValidateResearchToolIDs(resolvedConfig, tools); validateErr != nil {
			return MaterializedDynamicResearch{}, fmt.Errorf("dynamic research task %d: %w", index, validateErr)
		}
		tasks[index] = MaterializedResearchTask{
			Index:     index,
			Address:   fmt.Sprintf("%s.tasks[%d]", node.Address, index),
			TaskValue: taskValues[index],
			Plan:      resolved,
		}
	}
	return MaterializedDynamicResearch{Serial: planned.Serial, Tasks: tasks}, nil
}

func evaluateDeferredExpression(evalCtx *hcl.EvalContext, source, description string) (cty.Value, error) {
	if evalCtx == nil {
		return cty.NilVal, fmt.Errorf("evaluate %s: evaluation context is required", description)
	}
	expression, diagnostics := hclsyntax.ParseExpression(
		[]byte(source), "saved-plan-"+description, hcl.InitialPos,
	)
	if diagnostics.HasErrors() {
		return cty.NilVal, fmt.Errorf("parse %s expression: %w", description, diagnostics)
	}
	value, diagnostics := expression.Value(evalCtx)
	if diagnostics.HasErrors() {
		return cty.NilVal, fmt.Errorf("evaluate %s: %w", description, diagnostics)
	}
	return value, nil
}

func isWhollyKnown(value cty.Value) bool {
	if value == cty.NilVal || value.Type().Equals(cty.NilType) {
		return false
	}
	unmarked, _ := value.UnmarkDeep()
	return unmarked.IsWhollyKnown()
}

func decodeDynamicTasksSafe(value cty.Value) ([]researchspec.Config, []cty.Value, error) {
	if !isWhollyKnown(value) {
		return nil, nil, ErrUnresolvedUpstream
	}
	if err := validateDynamicTaskCollection(value); err != nil {
		return nil, nil, err
	}
	return researchspec.DecodeDynamicTasks(value)
}

func validateDynamicTaskCollection(value cty.Value) error {
	if value == cty.NilVal || value.Type().Equals(cty.NilType) {
		return fmt.Errorf("dynamic research tasks must be a list")
	}
	unmarked, _ := value.UnmarkDeep()
	if !unmarked.IsKnown() {
		return ErrUnresolvedUpstream
	}
	if unmarked.IsNull() {
		return fmt.Errorf("dynamic research tasks must not be null")
	}
	if !unmarked.Type().IsListType() && !unmarked.Type().IsTupleType() {
		return fmt.Errorf("dynamic research tasks must be a list")
	}
	for index, element := range unmarked.AsValueSlice() {
		elementUnmarked, _ := element.UnmarkDeep()
		if !elementUnmarked.IsKnown() {
			return ErrUnresolvedUpstream
		}
		if elementUnmarked.IsNull() {
			return fmt.Errorf("dynamic research task %d must not be null", index)
		}
		if !elementUnmarked.Type().IsObjectType() && !elementUnmarked.Type().IsMapType() {
			return fmt.Errorf("dynamic research task %d must be an object", index)
		}
	}
	return nil
}

func validateSingleResearchConfigValue(value cty.Value, description string) error {
	if value == cty.NilVal || value.Type().Equals(cty.NilType) {
		return fmt.Errorf("%s config must be an object", description)
	}
	unmarked, _ := value.UnmarkDeep()
	if !unmarked.IsKnown() {
		return ErrUnresolvedUpstream
	}
	if unmarked.IsNull() {
		return fmt.Errorf("%s config must not be null", description)
	}
	if !unmarked.Type().IsObjectType() && !unmarked.Type().IsMapType() {
		return fmt.Errorf("%s config must be an object", description)
	}
	return nil
}
