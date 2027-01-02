package spec_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/lonegunmanb/golden"
	"github.com/lonegunmanb/r42/internal/executor"
	"github.com/lonegunmanb/r42/internal/mcp"
	mcpspec "github.com/lonegunmanb/r42/internal/mcp/spec"
	modulespec "github.com/lonegunmanb/r42/internal/module/spec"
	internalplan "github.com/lonegunmanb/r42/internal/plan"
	"github.com/lonegunmanb/r42/internal/provider"
	researchspec "github.com/lonegunmanb/r42/internal/research/spec"
	runpkg "github.com/lonegunmanb/r42/internal/run"
	corespec "github.com/lonegunmanb/r42/internal/spec"
	toolspec "github.com/lonegunmanb/r42/internal/tool/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zclconf/go-cty/cty"
)

var registerModuleBlocks sync.Once

type planningFixtureBlock struct {
	*golden.BaseBlock
	ValueText string `hcl:"value"`
}

func (*planningFixtureBlock) Type() string            { return "" }
func (*planningFixtureBlock) BlockType() string       { return "planning_fixture" }
func (*planningFixtureBlock) AddressLength() int      { return 2 }
func (*planningFixtureBlock) CanExecutePrePlan() bool { return false }
func (b *planningFixtureBlock) ExecuteDuringPlan() error {
	if b.ValueText == "fail" {
		return fmt.Errorf("fixture plan failed")
	}
	return nil
}

func (b *planningFixtureBlock) Value() cty.Value {
	if b.ValueText == "unknown" {
		return cty.UnknownVal(cty.String)
	}
	return cty.StringVal(b.ValueText)
}

func registerSchemas() {
	registerModuleBlocks.Do(func() {
		golden.RegisterBlock(new(modulespec.ModuleBlock))
		golden.RegisterBlock(new(modulespec.OutputBlock))
		golden.RegisterBlock(new(planningFixtureBlock))
	})
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchConfigPlansModuleInputsAndOutputs(t *testing.T) {
	registerSchemas()
	root := t.TempDir()
	child := filepath.Join(root, "modules", "sector")
	require.NoError(t, os.MkdirAll(child, 0o755))
	writeR42(t, child, "main.r42.hcl", `
variable "topic" {
  type = string
}

planning_fixture "child" {
  value = "planned"
}

output "report" {
  description = "Child report"
  value       = "report for ${var.topic}"
  sensitive   = true
}
`)
	writeR42(t, root, "main.r42.hcl", `
module "sector" {
  source      = "./modules/sector"
  parallelism = 4
  timeout     = " 1h "
  topic       = "energy"
}

output "sector_report" {
  value = module.sector.report
}
`)

	plan, err := planSource(root, executor.ResearchConfigOptions{})
	require.NoError(t, err)

	modulePlan, ok := plan.Modules["sector"]
	require.True(t, ok)
	assert.Equal(t, child, modulePlan.Directory)
	assert.Equal(t, 4, modulePlan.Parallelism)
	assert.Equal(t, "1h0m0s", modulePlan.Timeout.String())
	require.Contains(t, modulePlan.Outputs, "report")
	assert.True(t, modulePlan.Outputs["report"].Type.Equals(cty.String))
	assert.Equal(t, "Child report", modulePlan.Outputs["report"].Description)
	assert.True(t, modulePlan.Outputs["report"].Sensitive)
	childOutputValue, _ := modulePlan.Outputs["report"].Value.Unmark()
	assert.Equal(t, "report for energy", childOutputValue.AsString())

	rootOutput := plan.Outputs["sector_report"]
	assert.True(t, rootOutput.Sensitive)
	assert.True(t, rootOutput.Value.IsMarked())
	rootOutputValue, _ := rootOutput.Value.Unmark()
	assert.Equal(t, "report for energy", rootOutputValue.AsString())
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchConfigPlansModulesFromInitializedCanonicalDirectory(t *testing.T) {
	registerSchemas()
	root := t.TempDir()
	modules := filepath.Join(t.TempDir(), "modules")
	installed := filepath.Join(modules, "sector")
	original := filepath.Join(root, "original")
	require.NoError(t, os.MkdirAll(installed, 0o700))
	require.NoError(t, os.MkdirAll(original, 0o700))
	writeR42(t, installed, "main.r42.hcl", `output "origin" { value = "initialized" }`)
	writeR42(t, original, "main.r42.hcl", `output "origin" { value = "source" }`)
	writeR42(t, root, "main.r42.hcl", `
module "sector" { source = "./original" }
output "origin" { value = module.sector.origin }
`)

	planned, err := planSource(root, executor.ResearchConfigOptions{ModuleDirectory: modules})

	require.NoError(t, err)
	assert.Equal(t, installed, planned.Modules["sector"].Directory)
	assert.Equal(t, "initialized", planned.Outputs["origin"].Value.AsString())
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchConfigUsesNestedInitializedDirectoryAsPathModule(t *testing.T) {
	registerSchemas()
	root := t.TempDir()
	modules := filepath.Join(t.TempDir(), "modules")
	child := filepath.Join(modules, "a")
	grandchild := filepath.Join(child, "b")
	require.NoError(t, os.MkdirAll(grandchild, 0o700))
	writeR42(t, grandchild, "main.r42.hcl", `output "module_path" { value = path.module }`)
	writeR42(t, child, "main.r42.hcl", `
module "b" { source = "unused" }
output "nested_path" { value = module.b.module_path }
`)
	writeR42(t, root, "main.r42.hcl", `
module "a" { source = "unused" }
output "nested_path" { value = module.a.nested_path }
`)

	planned, err := planSource(root, executor.ResearchConfigOptions{ModuleDirectory: modules})

	require.NoError(t, err)
	assert.Equal(t, filepath.ToSlash(grandchild), planned.Outputs["nested_path"].Value.AsString())
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchConfigRequiresInitializedModuleWhenModuleDirectoryIsConfigured(t *testing.T) {
	registerSchemas()
	root := t.TempDir()
	original := filepath.Join(root, "original")
	require.NoError(t, os.Mkdir(original, 0o700))
	writeR42(t, original, "main.r42.hcl", `output "answer" { value = "42" }`)
	writeR42(t, root, "main.r42.hcl", `module "child" { source = "./original" }`)

	_, err := planSource(root, executor.ResearchConfigOptions{
		ModuleDirectory: filepath.Join(t.TempDir(), "modules"),
	})

	require.Error(t, err)
	assert.ErrorContains(t, err, "module module.child is not initialized; run r42 init")
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchConfigUsesVariableDefault(t *testing.T) {
	registerSchemas()
	root := t.TempDir()
	child := filepath.Join(root, "child")
	require.NoError(t, os.Mkdir(child, 0o755))
	writeR42(t, child, "main.r42.hcl", `
variable "topic" {
  type    = string
  default = "energy"
}
output "topic" { value = var.topic }
`)
	writeR42(t, root, "main.r42.hcl", `
module "child" { source = "./child" }
output "topic" { value = module.child.topic }
`)

	plan, err := planSource(root, executor.ResearchConfigOptions{})
	require.NoError(t, err)
	assert.Equal(t, "energy", plan.Outputs["topic"].Value.AsString())
}

func TestResearchConfigDelegatesRootVariablesToGolden(t *testing.T) {
	registerSchemas()
	t.Setenv("R42_VAR_topic", "from-env")
	root := t.TempDir()
	writeR42(t, root, "main.r42.hcl", `
variable "topic" {
  type = string
}
output "topic" { value = var.topic }
`)

	plan, err := planSource(root, executor.ResearchConfigOptions{})
	require.NoError(t, err)
	assert.Equal(t, "from-env", plan.Outputs["topic"].Value.AsString())
}

func TestChildVariableDefaultIsIsolatedFromGoldenRootSources(t *testing.T) {
	registerSchemas()
	t.Setenv("R42_VAR_topic", "from-env")
	root := t.TempDir()
	child := filepath.Join(root, "child")
	require.NoError(t, os.Mkdir(child, 0o755))
	writeR42(t, child, "main.r42.hcl", `
variable "topic" {
  type    = string
  default = "child-default"
}
output "topic" { value = var.topic }
`)
	writeR42(t, root, "main.r42.hcl", `
module "child" { source = "./child" }
output "topic" { value = module.child.topic }
`)

	plan, err := planSource(root, executor.ResearchConfigOptions{})
	require.NoError(t, err)
	assert.Equal(t, "child-default", plan.Outputs["topic"].Value.AsString())
}

//nolint:paralleltest // Golden's block registry and variable files are process-global.
func TestChildVariablesIgnoreChildVarFilesWhileRootVarFilesRemainActive(t *testing.T) {
	registerSchemas()
	root := t.TempDir()
	child := filepath.Join(root, "child")
	require.NoError(t, os.Mkdir(child, 0o755))
	writeR42(t, root, "r42.r42vars", `topic = "from-root-var-file"`)
	writeR42(t, root, "main.r42.hcl", `
variable "topic" { type = string }
module "child" {
  source = "./child"
  topic  = var.topic
}
output "topic" { value = module.child.topic }
`)
	writeR42(t, child, "r42.r42vars", `topic =`)
	writeR42(t, child, "main.r42.hcl", `
variable "topic" { type = string }
output "topic" { value = var.topic }
`)

	plan, err := planSource(root, executor.ResearchConfigOptions{})
	require.NoError(t, err)
	assert.Equal(t, "from-root-var-file", plan.Outputs["topic"].Value.AsString())
}

//nolint:paralleltest // Golden's block registry and environment are process-global.
func TestVariableSensitivePropagatesAcrossModuleBoundary(t *testing.T) {
	registerSchemas()
	tests := []struct {
		name       string
		variable   string
		moduleBody string
	}{
		{
			name: "caller value",
			variable: `variable "secret" {
  type      = string
  sensitive = true
}`,
			moduleBody: `module "child" {
  source = "./child"
  secret = "caller-secret"
}`,
		},
		{
			name: "default value",
			variable: `variable "secret" {
  type      = string
  default   = "default-secret"
  sensitive = true
}`,
			moduleBody: `module "child" {
  source = "./child"
}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			child := filepath.Join(root, "child")
			require.NoError(t, os.Mkdir(child, 0o755))
			writeR42(t, child, "main.r42.hcl", tt.variable+`
output "secret" { value = var.secret }
`)
			writeR42(t, root, "main.r42.hcl", tt.moduleBody+`
output "secret" { value = module.child.secret }
`)

			plan, err := planSource(root, executor.ResearchConfigOptions{})
			require.NoError(t, err)
			assert.True(t, corespec.IsSensitive(plan.Outputs["secret"].Value))
			assert.True(t, plan.Outputs["secret"].Sensitive)
		})
	}
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestSensitiveCallerIsUnmarkedForChildConversionAndValidation(t *testing.T) {
	registerSchemas()
	root := t.TempDir()
	child := filepath.Join(root, "child")
	require.NoError(t, os.Mkdir(child, 0o755))
	writeR42(t, child, "main.r42.hcl", `
variable "secret" {
  type = string
  validation {
    condition     = var.secret == "42"
    error_message = "secret must be converted"
  }
}
output "secret" { value = var.secret }
`)
	writeR42(t, root, "main.r42.hcl", `
variable "secret" {
  type      = number
  default   = 42
  sensitive = true
}
module "child" {
  source = "./child"
  secret = var.secret
}
output "secret" { value = module.child.secret }
`)

	plan, err := planSource(root, executor.ResearchConfigOptions{})
	require.NoError(t, err)
	output := plan.Outputs["secret"]
	assert.True(t, corespec.IsSensitive(output.Value))
	value, _ := output.Value.Unmark()
	assert.Equal(t, "42", value.AsString())
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchConfigAcceptsAbsoluteModuleSource(t *testing.T) {
	registerSchemas()
	root := t.TempDir()
	child := t.TempDir()
	writeR42(t, child, "main.r42.hcl", `output "value" { value = "absolute" }`)
	writeR42(t, root, "main.r42.hcl", fmt.Sprintf(`
module "child" { source = %q }
output "value" { value = module.child.value }
`, filepath.ToSlash(child)))

	plan, err := planSource(root, executor.ResearchConfigOptions{})
	require.NoError(t, err)
	assert.Equal(t, "absolute", plan.Outputs["value"].Value.AsString())
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchConfigRejectsInvalidModuleBoundaries(t *testing.T) {
	registerSchemas()
	tests := []struct {
		name          string
		child         string
		root          string
		expectedError string
	}{
		{
			name:          "source directory does not exist",
			root:          `module "child" { source = "./missing" }`,
			expectedError: "reading module directory",
		},
		{
			name: "variable type is required",
			child: `variable "topic" {
  default = "energy"
}`,
			root:          `module "child" { source = "./child" }`,
			expectedError: `variable "topic" must declare type`,
		},
		{
			name:          "required variable is missing",
			child:         `variable "topic" { type = string }`,
			root:          `module "child" { source = "./child" }`,
			expectedError: `module input "topic" is required`,
		},
		{
			name:  "unknown scalar input is rejected",
			child: `variable "topic" { type = string }`,
			root: `planning_fixture "unknown" { value = "unknown" }
module "child" {
  source = "./child"
  topic = planning_fixture.unknown
}`,
			expectedError: `module input "topic" must be wholly known during plan`,
		},
		{
			name:  "unknown object without artifact kind is rejected",
			child: `variable "topic" { type = any }`,
			root: `planning_fixture "unknown" { value = "unknown" }
module "child" {
  source = "./child"
  topic = { id = planning_fixture.unknown }
}`,
			expectedError: `module input "topic" must be wholly known during plan`,
		},
		{
			name:  "unknown object with non-artifact kind is rejected",
			child: `variable "topic" { type = any }`,
			root: `planning_fixture "unknown" { value = "unknown" }
module "child" {
  source = "./child"
  topic = { kind = "result", id = planning_fixture.unknown }
}`,
			expectedError: `module input "topic" must be wholly known during plan`,
		},
		{
			name: "variable sensitive is a bool",
			child: `variable "topic" {
  type      = string
  default   = "energy"
  sensitive = "true"
}`,
			root:          `module "child" { source = "./child" }`,
			expectedError: `variable "topic" sensitive must be a known bool`,
		},
		{
			name:  "undeclared input is rejected",
			child: `output "constant" { value = "ok" }`,
			root: `module "child" {
  source = "./child"
  topic  = "energy"
}`,
			expectedError: `module input "topic" is not declared`,
		},
		{
			name:          "child plan must complete",
			child:         `planning_fixture "child" { value = "fail" }`,
			root:          `module "child" { source = "./child" }`,
			expectedError: "fixture plan failed",
		},
		{
			name:          "output value is required",
			child:         `output "result" {}`,
			root:          `module "child" { source = "./child" }`,
			expectedError: "Missing required argument",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			if tt.child != "" {
				child := filepath.Join(root, "child")
				require.NoError(t, os.Mkdir(child, 0o755))
				writeR42(t, child, "main.r42.hcl", tt.child)
			}
			writeR42(t, root, "main.r42.hcl", tt.root)

			_, err := planSource(root, executor.ResearchConfigOptions{})
			require.Error(t, err)
			assert.ErrorContains(t, err, tt.expectedError)
		})
	}
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchConfigAllowsKnownAfterApplyOutput(t *testing.T) {
	registerSchemas()
	directory := t.TempDir()
	writeR42(t, directory, "main.r42.hcl", `
planning_fixture "unknown" { value = "unknown" }
output "result" { value = planning_fixture.unknown }
`)

	planned, err := planSource(directory, executor.ResearchConfigOptions{})

	require.NoError(t, err)
	output := planned.Outputs["result"]
	assert.True(t, output.Type.Equals(cty.String))
	assert.False(t, output.Value.IsKnown())
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchConfigBuildsSavedResearchDAG(t *testing.T) {
	registerSchemas()
	golden.RegisterBlock(new(provider.ModelProviderBlock))
	golden.RegisterBlock(new(toolspec.GoToolBlock))
	golden.RegisterBlock(new(toolspec.ExternalToolBlock))
	golden.RegisterBlock(new(researchspec.ResearchBlock))
	directory := t.TempDir()
	writeR42(t, directory, "main.r42.hcl", `
research "static" "source" {
  model         = "test-model"
  system_prompt = "Collect evidence."

  artifact "report" {
    type = "file"
    path = "${cwd()}/report.md"
	description = "Saved report fixture"
  }
}

research "static" "summary" {
  model         = "test-model"
  system_prompt = "Summarize evidence."
  prompt        = research.static.source.artifact.report.path
}

output "report_path" {
  value = research.static.source.artifact.report.path
}
`)

	planned, err := planSource(directory, executor.ResearchConfigOptions{
		Context: context.Background(),
	})

	require.NoError(t, err)
	require.NotNil(t, planned.Saved)
	nodes := planned.Saved.Nodes()
	require.Len(t, nodes, 2)
	assert.Equal(t, "research.static.source", nodes[0].Address)
	assert.Equal(t, "research", nodes[0].Kind)
	assert.Empty(t, nodes[0].Dependencies)
	assert.Equal(t, "test-model", nodes[0].Config.GetAttr("model").AsString())
	assert.Equal(t, "research.static.summary", nodes[1].Address)
	assert.Equal(t, []string{"research.static.source"}, nodes[1].Dependencies)
	assert.Equal(t,
		"research.static.source.artifact.report.path",
		planned.Saved.Outputs()["report_path"].Expression,
	)
	assert.Contains(t, planned.Saved.Context(), "research")
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchConfigEmbedsSavedChildPlan(t *testing.T) {
	registerSchemas()
	golden.RegisterBlock(new(researchspec.ResearchBlock))
	root := t.TempDir()
	child := filepath.Join(root, "child")
	require.NoError(t, os.Mkdir(child, 0o755))
	writeR42(t, child, "main.r42.hcl", `
go_tool "inside" {
  description = "Work inside the module"
  source      = "type Input struct{}"
}

research "static" "inside" {
  model         = "test-model"
  system_prompt = "Work inside the module."
  tool_ids      = [go_tool.inside.id]
}
`)
	writeR42(t, root, "main.r42.hcl", `
module "child" {
  source      = "./child"
  parallelism = 2
}
`)

	planned, err := planSource(root, executor.ResearchConfigOptions{})

	require.NoError(t, err)
	require.NotNil(t, planned.Saved)
	nodes := planned.Saved.Nodes()
	require.Len(t, nodes, 1)
	assert.Equal(t, "module.child", nodes[0].Address)
	require.NotNil(t, nodes[0].Module)
	assert.Equal(t, 2, nodes[0].Module.Parallelism)
	assert.Equal(t, "research.static.inside", nodes[0].Module.Plan.Nodes()[0].Address)
	childRegistry := nodes[0].Module.Plan.Tools()
	require.Len(t, childRegistry, 1)
	for _, definition := range childRegistry {
		assert.Equal(t, "module.child.go_tool.inside", definition.Address)
	}
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchConfigImportsOnlyChildToolsExportedAsOutputs(t *testing.T) {
	registerSchemas()
	golden.RegisterBlock(new(researchspec.ResearchBlock))
	root := t.TempDir()
	child := filepath.Join(root, "child")
	require.NoError(t, os.Mkdir(child, 0o755))
	writeR42(t, child, "main.r42.hcl", `
external_tool "exported" {
  description = "Exported child tool"
  program     = ["exported-helper"]
  input_type  = object({ query = string })
  output_type = string
}

external_tool "private" {
  description = "Private child tool"
  program     = ["private-helper"]
  input_type  = object({ query = string })
  output_type = string
}

research "static" "pending" {
  model             = "test-model"
  system_prompt     = "Produce an apply-time result."
  terminate_tool_id = external_tool.private.id
}

output "exported_tool_id" {
  value = external_tool.exported.id
}

output "plain_string" {
  value = "not a tool id"
}

output "metadata" {
  value = { private_id = external_tool.private.id }
}

output "nothing" {
  value = tostring(null)
}

output "pending_result" {
  value = research.static.pending.result
}
`)
	writeR42(t, root, "main.r42.hcl", `
module "tools" {
  source = "./child"
}

research "static" "consumer" {
  model         = "test-model"
  system_prompt = "Use the exported tool."
  tool_ids      = [module.tools.exported_tool_id]
}
`)

	planned, err := planSource(root, executor.ResearchConfigOptions{})

	require.NoError(t, err)
	require.NotNil(t, planned.Saved)
	nodes := planned.Saved.Nodes()
	require.Len(t, nodes, 2)
	var consumer internalplan.NodeSpec
	for _, node := range nodes {
		if node.Address == "research.static.consumer" {
			consumer = node
		}
	}
	require.Equal(t, "research.static.consumer", consumer.Address)
	decoded, err := modulespec.DecodeResearchPlan(consumer.Config)
	require.NoError(t, err)
	require.Len(t, decoded.Config.Policy.ToolIDs, 1)
	exportedID := decoded.Config.Policy.ToolIDs[0]
	registry := planned.Saved.Tools()
	require.Len(t, registry, 1)
	require.Contains(t, registry, exportedID)
	assert.Equal(t, "module.tools.external_tool.exported", registry[exportedID].Address)
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestSavedResearchConfigPreservesStarlarkSettings(t *testing.T) {
	registerSchemas()
	directory := t.TempDir()
	writeR42(t, directory, "main.r42.hcl", `
research "static" "calculator" {
  model         = "test-model"
  system_prompt = "Calculate values."

  starlark {
    description      = "Calculate audited values."
    max_steps        = 42
    timeout          = "6s"
    max_source_bytes = 99
    max_data_bytes   = 100
    max_result_bytes = 101
    max_stdout_bytes = 102
    memory_limit     = 103
  }
}
`)

	planned, err := planSource(directory, executor.ResearchConfigOptions{})
	require.NoError(t, err)
	encoded, err := internalplan.Marshal(planned.Saved)
	require.NoError(t, err)
	roundTripped, err := internalplan.Unmarshal(encoded)
	require.NoError(t, err)

	nodes := roundTripped.Nodes()
	require.Len(t, nodes, 1)
	restored, err := modulespec.DecodeResearchPlan(nodes[0].Config)
	require.NoError(t, err)
	assert.Equal(t, "Calculate audited values.", restored.Config.Starlark.Description)
	assert.Equal(t, 42, restored.Config.Starlark.MaxSteps)
	assert.Equal(t, 6*time.Second, restored.Config.Starlark.Timeout)
	assert.Equal(t, 99, restored.Config.Starlark.MaxSourceBytes)
	assert.Equal(t, 100, restored.Config.Starlark.MaxDataBytes)
	assert.Equal(t, 101, restored.Config.Starlark.MaxResultBytes)
	assert.Equal(t, 102, restored.Config.Starlark.MaxStdoutBytes)
	assert.Equal(t, 103, restored.Config.Starlark.MemoryLimit)
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestRootStarlarkToolBlockIsRejected(t *testing.T) {
	registerSchemas()
	directory := t.TempDir()
	writeR42(t, directory, "main.r42.hcl", `
starlark_tool "calculator" {
  description = "legacy"
}
`)

	_, err := planSource(directory, executor.ResearchConfigOptions{})

	require.Error(t, err)
	assert.ErrorContains(t, err, "unregistered starlark_tool: calculator")
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchConfigRejectsUnknownTypedToolIDsDuringPlan(t *testing.T) {
	registerSchemas()
	golden.RegisterBlock(new(researchspec.ResearchBlock))
	const unknownID = "tool_go_tool_missing_12345678-1234-8234-9234-123456789abc"
	tests := []struct {
		name     string
		fragment string
	}{
		{name: "tool ids", fragment: `tool_ids = ["` + unknownID + `"]`},
		{name: "collection tool ids", fragment: `collection_tool_ids = ["` + unknownID + `"]`},
		{name: "terminate tool id", fragment: `terminate_tool_id = "` + unknownID + `"`},
		{name: "allowed tools", fragment: `allowed_tools = ["` + unknownID + `"]`},
		{name: "disallowed tools", fragment: `disallowed_tools = ["` + unknownID + `"]`},
		{name: "tool call quota", fragment: `tool_ids = ["` + unknownID + `"]
  tool_call_quota = { "` + unknownID + `" = 1 }`},
		{
			name: "qc tool ids",
			fragment: `qc {
    criteria = { accuracy = "Check accuracy." }
    tool_ids = ["` + unknownID + `"]
  }`,
		},
		{
			name: "qc allowed tools",
			fragment: `qc {
    criteria = { accuracy = "Check accuracy." }
    allowed_tools = ["` + unknownID + `"]
  }`,
		},
		{
			name: "qc typed tool call quota",
			fragment: `qc {
    criteria = { accuracy = "Check accuracy." }
    tool_ids = ["` + unknownID + `"]
    tool_call_quota = { "` + unknownID + `" = 1 }
  }`,
		},
		{
			name: "qc disallowed tools",
			fragment: `qc {
    criteria = { accuracy = "Check accuracy." }
    disallowed_tools = ["ask_user", "` + unknownID + `"]
  }`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			directory := t.TempDir()
			writeR42(t, directory, "main.r42.hcl", `
research "static" "source" {
  model         = "test-model"
  system_prompt = "Collect evidence."
			  `+tt.fragment+`
}
`)

			_, err := planSource(directory, executor.ResearchConfigOptions{})

			assert.ErrorContains(t, err, `references tool id "`+unknownID+`" that was not planned`)
		})
	}
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchConfigRejectsNonStringTerminateOutputDuringPlan(t *testing.T) {
	registerSchemas()
	golden.RegisterBlock(new(toolspec.GoToolBlock))
	golden.RegisterBlock(new(researchspec.ResearchBlock))
	directory := t.TempDir()
	writeR42(t, directory, "main.r42.hcl", `
go_tool "finish" {
  description = "Finish research"
  source = <<-GO
    import "context"
    type Input struct{}
    type Output struct { Saved string `+"`json:\"saved\"`"+` }
    func Invoke(context.Context, Input) (ToolResponse[Output], error) {
      return ToolResponse[Output]{Accepted: true}, nil
    }
  GO
}
research "static" "source" {
  model             = "test-model"
  system_prompt     = "Synthesize evidence."
  terminate_tool_id = go_tool.finish.id
}
`)

	_, err := planSource(directory, executor.ResearchConfigOptions{})

	require.ErrorContains(t, err, "terminate tool go_tool.finish output type must be string-compatible")
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchConfigRejectsQuotaForToolOutsideSession(t *testing.T) {
	registerSchemas()
	golden.RegisterBlock(new(toolspec.GoToolBlock))
	golden.RegisterBlock(new(researchspec.ResearchBlock))
	tests := []struct {
		name     string
		fragment string
		scope    string
	}{
		{
			name:     "research",
			fragment: `tool_call_quota = { (go_tool.lookup.id) = 1 }`,
			scope:    "research",
		},
		{
			name: "qc",
			fragment: `qc {
    criteria = { accuracy = "Check accuracy." }
    tool_call_quota = { (go_tool.lookup.id) = 1 }
  }`,
			scope: "qc",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			directory := t.TempDir()
			writeR42(t, directory, "main.r42.hcl", `
go_tool "lookup" {
  description = "Look up evidence"
  source = <<-GO
    import "context"
    type Input struct{}
    type Output string
    func Invoke(context.Context, Input) (ToolResponse[Output], error) {
      return ToolResponse[Output]{Accepted: true}, nil
    }
  GO
}
research "static" "source" {
  model         = "test-model"
  system_prompt = "Collect evidence."
  `+tt.fragment+`
}
`)

			_, err := planSource(directory, executor.ResearchConfigOptions{})

			require.ErrorContains(t, err, tt.scope+" tool_call_quota references tool id")
			assert.ErrorContains(t, err, "that is not configured for this session")
		})
	}
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestSavedResearchConfigCanBeReconstructed(t *testing.T) {
	registerSchemas()
	golden.RegisterBlock(new(provider.ModelProviderBlock))
	golden.RegisterBlock(new(toolspec.GoToolBlock))
	golden.RegisterBlock(new(toolspec.ExternalToolBlock))
	golden.RegisterBlock(new(researchspec.ResearchBlock))
	directory := t.TempDir()
	writeR42(t, directory, "main.r42.hcl", `
model_provider "primary" {
  type        = "openai"
  endpoint    = "https://example.test"
  api_key     = "secret"
  wire_api    = "responses"
  transport   = "http"
  headers     = { "x-project" = "r42" }
}

external_tool "lookup" {
  description = "Look up evidence"
  program     = ["lookup", "--json"]
  working_dir = "data"
  input_type  = object({ query = string, limit = optional(number, 5) })
  output_type = object({ answer = string })
}

go_tool "finish" {
  description = "Finish research"
  source = <<-GO
    import "context"
    type Input struct { Summary string `+"`json:\"summary\"`"+` }
    type Output string
    func Invoke(context.Context, Input) (ToolResponse[Output], error) {
      return ToolResponse[Output]{Accepted: true}, nil
    }
  GO
}

research "static" "market" {
  model_provider       = model_provider.primary
  model                = "test-model"
  profile              = "gpt-5.4"
  reasoning_effort     = "high"
  system_prompt        = "Research carefully."
  prompt               = "Start now."
  tool_ids             = [external_tool.lookup.id]
  terminate_tool_id    = go_tool.finish.id
  tool_call_quota = {
    (external_tool.lookup.id) = 4
    (go_tool.finish.id)       = 1
    web_fetch                 = 6
  }
  allowed_tools        = [tool_name(external_tool.lookup)]
  disallowed_tools     = ["ask_user"]
  skill_directories    = ["."]
  skills               = ["evidence"]
  disabled_skills      = ["unsafe"]
  max_protocol_attempts = 7
  timeout              = "1m"

  artifact "report" {
    type      = "file"
    path      = "report.md"
	description = "Saved report fixture"
    required  = true
    non_empty = true
  }

  qc {
    criteria     = { accuracy = "Must be accurate" }
    model        = "qc-model"
    max_qc_rounds = 3
    tool_ids = [external_tool.lookup.id]
    tool_call_quota = {
      (external_tool.lookup.id) = 2
      web_search                = 3
    }
  }
}
`)

	planned, err := planSource(directory, executor.ResearchConfigOptions{})
	require.NoError(t, err)
	node := planned.Saved.Nodes()[0]
	assert.True(t, corespec.IsSensitive(node.Config))

	reconstructed, err := modulespec.DecodeResearchPlan(node.Config)
	require.NoError(t, err)
	assert.Equal(t, "test-model", reconstructed.Config.Model)
	assert.Equal(t, "gpt-5.4", reconstructed.Config.Profile)
	assert.Equal(t, "high", *reconstructed.Config.ReasoningEffort)
	assert.Equal(t, "Start now.", *reconstructed.Config.Prompt)
	assert.Equal(t, 7, reconstructed.Config.MaxProtocolAttempts)
	assert.Equal(t, time.Minute, *reconstructed.Config.Timeout)
	require.NotNil(t, reconstructed.Provider)
	assert.Equal(t, "https://example.test", reconstructed.Provider.Endpoint)
	assert.Equal(t, "secret", *reconstructed.Provider.APIKey)
	registry := planned.Saved.Tools()
	require.Len(t, registry, 2)
	require.Contains(t, registry, reconstructed.Config.Policy.ToolIDs[0])
	assert.Equal(t, "external_tool.lookup", registry[reconstructed.Config.Policy.ToolIDs[0]].Address)
	assert.Equal(t, map[string]int{
		reconstructed.Config.Policy.ToolIDs[0]: 4,
		*reconstructed.Config.TerminateToolID:  1,
		"web_fetch":                            6,
	}, reconstructed.Config.Policy.ToolCallQuota)
	assert.Contains(t, registry[reconstructed.Config.Policy.ToolIDs[0]].InputTypeExpression, "optional(number, 5)")
	require.NotNil(t, reconstructed.Config.TerminateToolID)
	require.Contains(t, registry, *reconstructed.Config.TerminateToolID)
	assert.Equal(t, "go_tool.finish", registry[*reconstructed.Config.TerminateToolID].Address)
	require.NotNil(t, reconstructed.Config.QC)
	assert.Equal(t, "qc-model", *reconstructed.Config.QC.Model)
	assert.Equal(t, 3, reconstructed.Config.QC.MaxRounds)
	assert.Equal(t, map[string]int{
		reconstructed.Config.QC.ToolIDs[0]: 2,
		"web_search":                       3,
	}, reconstructed.Config.QC.ToolCallQuota)
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchToolUseAllowsAgentToConstructUnownedRequiredInput(t *testing.T) {
	directory := t.TempDir()
	writeR42(t, directory, "main.r42.hcl", `
go_tool "finish" {
  description = "Finish"
  source = <<-GO
    import "context"
    type Input struct {
      Workspace string
      Claims    []string
      Note      *string
    }
    type Output string
    func Invoke(context.Context, Input) (ToolResponse[Output], error) {
      output := Output("done")
      return ToolResponse[Output]{Accepted: true, Output: &output}, nil
    }
  GO
}

research "static" "source" {
  model         = "test-model"
  system_prompt = "Research."
  tool_use "finish" {
    tool_id   = go_tool.finish.id
    terminate = true
    input = { Workspace = block_wd() }
  }
}
`)

	_, err := planSource(directory, executor.ResearchConfigOptions{})

	require.NoError(t, err)
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestStarlarkToolUseRequiresFixedStringInputs(t *testing.T) {
	tests := []struct {
		name          string
		input         string
		expectedError string
	}{
		{
			name:  "valid fixed inputs",
			input: `input = { code = "result = 1", data_json = "null" }`,
		},
		{
			name:          "unknown input",
			input:         `input = { code = "result = 1", data_json = "null", extra = "no" }`,
			expectedError: `input field "extra" is not declared`,
		},
		{
			name:          "wrong input type",
			input:         `input = { code = 1, data_json = "null" }`,
			expectedError: `input field "code" does not match typed tool input`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			directory := t.TempDir()
			writeR42(t, directory, "main.r42.hcl", `
research "static" "source" {
  model         = "test-model"
  system_prompt = "Calculate."
  tool_use "calculate" {
    tool_id = "r42_starlark"
    `+tt.input+`
  }
}
`)

			_, err := planSource(directory, executor.ResearchConfigOptions{})
			if tt.expectedError == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tt.expectedError)
		})
	}
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestSavedResearchConfigPreservesToolUseOwnership(t *testing.T) {
	directory := t.TempDir()
	writeR42(t, directory, "main.r42.hcl", `
go_tool "finish" {
  description = "Finish"
  source = <<-GO
    import "context"
    type Input struct {
      Workspace string
      Claims    []string
    }
    type Output string
    func Invoke(context.Context, Input) (ToolResponse[Output], error) {
      output := Output("done")
      return ToolResponse[Output]{Accepted: true, Output: &output}, nil
    }
  GO
}
research "static" "source" {
  model         = "test-model"
  system_prompt = "Research."
  tool_use "finish" {
    tool_id   = go_tool.finish.id
    terminate = true
    input = { Workspace = block_wd() }
    input_from_agent = {
      Claims = {
        desc = "Validated claims"
        sources = [{
          id          = "artifact-upstream"
          name        = "claims"
          kind        = "artifact"
          type        = "file"
          path        = "claims.json"
          description = "Validated claims"
          required    = true
          non_empty   = true
        }]
      }
    }
  }
}
`)

	planned, err := planSource(directory, executor.ResearchConfigOptions{})
	require.NoError(t, err)
	reconstructed, err := modulespec.DecodeResearchPlan(planned.Saved.Nodes()[0].Config)
	require.NoError(t, err)

	require.Len(t, reconstructed.Config.ToolUses, 1)
	toolUse := reconstructed.Config.ToolUses[0]
	assert.Equal(t, "finish", toolUse.Name)
	assert.True(t, toolUse.Terminate)
	assert.Equal(t, "research.static.source", planned.Saved.Nodes()[0].Address)
	assert.True(t, toolUse.Input.Type().HasAttribute("Workspace"))
	assert.Equal(t, "Validated claims",
		toolUse.InputFromAgent.GetAttr("Claims").GetAttr("sources").Index(cty.NumberIntVal(0)).GetAttr("description").AsString())
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestSavedResearchConfigRestoresCollectionFields(t *testing.T) {
	registerSchemas()
	golden.RegisterBlock(new(provider.ModelProviderBlock))
	golden.RegisterBlock(new(researchspec.ResearchBlock))
	directory := t.TempDir()
	writeR42(t, directory, "main.r42.hcl", `
model_provider "collection" {
  type     = "openai"
  endpoint = "https://collection.example.test"
}

external_tool "collect" {
  description = "Collect sources"
  program     = ["collect", "--json"]
  input_type  = object({ query = string })
  output_type = string
}

research "static" "market" {
  model         = "test-model"
  system_prompt = "Collect and synthesize."

  collection_model_provider = model_provider.collection
  collection_tool_ids = [external_tool.collect.id]
  collection_allowed_builtin_tools    = ["powershell"]
  collection_qc_allowed_builtin_tools = ["web_fetch"]
  research_allowed_builtin_tools      = ["shell"]
  final_qc_allowed_builtin_tools      = ["edit"]
  collection_skill_directories = ["skills/collection"]
  collection_skills            = ["source-evaluation"]
  collection_disabled_skills   = ["dangerous"]
  collection_batch_size        = 5
  max_collection_rounds        = 3

  collection_qc {
    criteria         = { coverage = "Cover the task." }
    model            = "qc-model"
    reasoning_effort = "high"
    permission       = "approve_all"
  }
}
`)

	planned, err := planSource(directory, executor.ResearchConfigOptions{})
	require.NoError(t, err)
	node := planned.Saved.Nodes()[0]

	reconstructed, err := modulespec.DecodeResearchPlan(node.Config)
	require.NoError(t, err)
	require.NotNil(t, reconstructed.CollectionProvider)
	assert.Equal(t, "https://collection.example.test", reconstructed.CollectionProvider.Endpoint)
	assert.Equal(t, []string(nil), reconstructed.Config.Policy.ToolIDs)
	require.Len(t, reconstructed.Config.CollectionToolIDs, 1)
	registry := planned.Saved.Tools()
	require.Contains(t, registry, reconstructed.Config.CollectionToolIDs[0])
	assert.Equal(t, "external_tool.collect", registry[reconstructed.Config.CollectionToolIDs[0]].Address)
	assert.Equal(t, []string{"powershell"}, reconstructed.Config.CollectionAllowedBuiltinTools)
	assert.Equal(t, []string{"web_fetch"}, reconstructed.Config.CollectionQCAllowedBuiltinTools)
	assert.Equal(t, []string{"shell"}, reconstructed.Config.ResearchAllowedBuiltinTools)
	assert.Equal(t, []string{"edit"}, reconstructed.Config.FinalQCAllowedBuiltinTools)
	assert.Equal(t, []string{"skills/collection"}, reconstructed.Config.CollectionSkillDirectories)
	assert.Equal(t, []string{"source-evaluation"}, reconstructed.Config.CollectionSkills)
	assert.Equal(t, []string{"dangerous"}, reconstructed.Config.CollectionDisabledSkills)
	assert.Equal(t, 5, reconstructed.Config.CollectionBatchSize)
	assert.True(t, reconstructed.Config.CollectionBatchSizeSet)
	require.NotNil(t, reconstructed.Config.MaxCollectionRounds)
	assert.Equal(t, 3, *reconstructed.Config.MaxCollectionRounds)
	assert.True(t, reconstructed.Config.MaxCollectionRoundsSet)
	require.NotNil(t, reconstructed.Config.CollectionQC)
	assert.Equal(t, "qc-model", *reconstructed.Config.CollectionQC.Model)
	assert.Equal(t, "high", *reconstructed.Config.CollectionQC.ReasoningEffort)
	require.Equal(t, researchspec.PermissionApproveAll, *reconstructed.Config.CollectionQC.Permission)
	assert.Equal(t, "Cover the task.", reconstructed.Config.CollectionQC.Criteria.Index(cty.StringVal("coverage")).AsString())
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestSavedResearchConfigResolvesCollectionMCPTools(t *testing.T) {
	registerSchemas()
	golden.RegisterBlock(new(mcpspec.ServerBlock))
	golden.RegisterBlock(new(researchspec.ResearchBlock))
	golden.RegisterBlock(new(researchspec.DynamicResearchBlock))
	directory := t.TempDir()
	writeR42(t, directory, "main.r42.hcl", `
mcp_server "jin10" {
  tools = ["get_quote", "get_kline"]
  resources = ["quote://codes"]
  http {
    url              = "https://mcp.jin10.com/mcp"
    bearer_token_ref = "J10_API_KEY"
  }
}

research "static" "quote" {
  model         = "test-model"
  system_prompt = "Collect one quote."
  collection_mcp_tool_ids = [mcp_server.jin10.tool_ids["get_quote"]]
  collection_mcp_resource_ids = [mcp_server.jin10.resource_ids["quote://codes"]]
}

research "dynamic" "history" {
  tasks = [{
    model         = "test-model"
    system_prompt = "Collect price history."
    collection_mcp_tool_ids = [mcp_server.jin10.tool_ids["get_kline"]]
    collection_mcp_resource_ids = [mcp_server.jin10.resource_ids["quote://codes"]]
  }]
}
`)

	planned, err := planSource(directory, executor.ResearchConfigOptions{})
	require.NoError(t, err)
	nodes := map[string]internalplan.NodeSpec{}
	for _, node := range planned.Saved.Nodes() {
		nodes[node.Address] = node
	}

	staticPlan, err := modulespec.DecodeResearchPlan(nodes["research.static.quote"].Config)
	require.NoError(t, err)
	require.Len(t, staticPlan.MCPServers, 1)
	assertMCPServerTools(t, staticPlan.MCPServers[0], []string{"get_quote"})
	require.Len(t, staticPlan.Config.CollectionMCPResourceIDs, 1)
	assert.True(t, internalplan.IsMCPResourceID(staticPlan.Config.CollectionMCPResourceIDs[0]))

	dynamicPlan, err := modulespec.DecodeDynamicResearchPlan(nodes["research.dynamic.history"].Config)
	require.NoError(t, err)
	tasks, _, err := researchspec.DecodeDynamicTasks(dynamicPlan.Tasks)
	require.NoError(t, err)
	require.Len(t, tasks, 1)
	resolved, err := dynamicPlan.Resolve(tasks[0])
	require.NoError(t, err)
	require.Len(t, resolved.MCPServers, 1)
	assertMCPServerTools(t, resolved.MCPServers[0], []string{"get_kline"})
	require.Len(t, resolved.Config.CollectionMCPResourceIDs, 1)
	assert.True(t, internalplan.IsMCPResourceID(resolved.Config.CollectionMCPResourceIDs[0]))
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestSavedResearchConfigPreservesExplicitEmptyAllowlists(t *testing.T) {
	registerSchemas()
	golden.RegisterBlock(new(researchspec.ResearchBlock))
	directory := t.TempDir()
	writeR42(t, directory, "main.r42.hcl", `
research "static" "strict" {
  model         = "test-model"
  system_prompt = "Research."
  allowed_tools = []

  qc {
    criteria      = { accuracy = "accurate" }
    allowed_tools = []
  }
}
`)

	planned, err := planSource(directory, executor.ResearchConfigOptions{})
	require.NoError(t, err)
	reconstructed, err := modulespec.DecodeResearchPlan(planned.Saved.Nodes()[0].Config)

	require.NoError(t, err)
	assert.NotNil(t, reconstructed.Config.Policy.AllowedTools)
	assert.Empty(t, reconstructed.Config.Policy.AllowedTools)
	require.NotNil(t, reconstructed.Config.QC)
	assert.NotNil(t, reconstructed.Config.QC.AllowedTools)
	assert.Empty(t, reconstructed.Config.QC.AllowedTools)
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchConfigRejectsTypedToolAsMCPTool(t *testing.T) {
	registerSchemas()
	golden.RegisterBlock(new(researchspec.ResearchBlock))
	directory := t.TempDir()
	writeR42(t, directory, "main.r42.hcl", `
external_tool "collect" {
  description = "Collect"
  program     = ["collect"]
  input_type  = object({})
  output_type = string
}

research "static" "invalid" {
  model         = "test-model"
  system_prompt = "Collect."
  collection_mcp_tool_ids = [external_tool.collect.id]
}
`)

	_, err := planSource(directory, executor.ResearchConfigOptions{})
	require.Error(t, err)
	require.ErrorContains(t, err, "research collection_mcp_tool_ids")
	require.ErrorContains(t, err, "is not an mcp tool id")
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchConfigRejectsToolAsMCPResource(t *testing.T) {
	registerSchemas()
	golden.RegisterBlock(new(mcpspec.ServerBlock))
	golden.RegisterBlock(new(researchspec.ResearchBlock))
	directory := t.TempDir()
	writeR42(t, directory, "main.r42.hcl", `
mcp_server "jin10" {
  tools = ["get_quote"]
  resources = ["quote://codes"]
  http { url = "https://mcp.jin10.com/mcp" }
}

research "static" "invalid" {
  model         = "test-model"
  system_prompt = "Collect."
  collection_mcp_resource_ids = [mcp_server.jin10.tool_ids["get_quote"]]
}
`)

	_, err := planSource(directory, executor.ResearchConfigOptions{})

	require.ErrorContains(t, err, "research collection_mcp_resource_ids")
	require.ErrorContains(t, err, "is not an mcp resource id")
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestSavedResearchConfigSupportsResourceOnlyMCPSelection(t *testing.T) {
	registerSchemas()
	golden.RegisterBlock(new(mcpspec.ServerBlock))
	golden.RegisterBlock(new(researchspec.ResearchBlock))
	directory := t.TempDir()
	writeR42(t, directory, "main.r42.hcl", `
mcp_server "jin10" {
  tools = ["get_quote"]
  resources = ["quote://codes"]
  http { url = "https://mcp.jin10.com/mcp" }
}

research "static" "codes" {
  model         = "test-model"
  system_prompt = "Read codes."
  collection_mcp_resource_ids = [mcp_server.jin10.resource_ids["quote://codes"]]
}
`)

	planned, err := planSource(directory, executor.ResearchConfigOptions{})
	require.NoError(t, err)
	reconstructed, err := modulespec.DecodeResearchPlan(planned.Saved.Nodes()[0].Config)
	require.NoError(t, err)

	require.Len(t, reconstructed.MCPServers, 1)
	assert.NotNil(t, reconstructed.MCPServers[0].Tools)
	assert.Empty(t, reconstructed.MCPServers[0].Tools)
	assert.Equal(t, []string{"quote://codes"}, reconstructed.MCPServers[0].Resources)
	require.Len(t, reconstructed.Config.CollectionMCPResourceIDs, 1)
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchConfigRejectsUnknownMCPToolInFilters(t *testing.T) {
	registerSchemas()
	golden.RegisterBlock(new(researchspec.ResearchBlock))
	tests := []struct {
		name          string
		allowedTool   string
		expectedError string
	}{
		{
			name:          "unknown generated id",
			allowedTool:   "mcp_tool_missing__query_12345678-1234-8234-9234-123456789abc",
			expectedError: "was not planned",
		},
		{
			name:          "sdk filter name",
			allowedTool:   "mcp:missing-query",
			expectedError: "must use generated mcp tool ids",
		},
		{
			name:          "resource id",
			allowedTool:   "mcp_resource_jin10__quote_codes_12345678-1234-8234-9234-123456789abc",
			expectedError: "does not accept mcp resource ids",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			directory := t.TempDir()
			writeR42(t, directory, "main.r42.hcl", fmt.Sprintf(`
research "static" "invalid" {
  model         = "test-model"
  system_prompt = "Collect."
  allowed_tools = [%q]
}
`, tt.allowedTool))

			_, err := planSource(directory, executor.ResearchConfigOptions{})

			require.Error(t, err)
			require.ErrorContains(t, err, "research allowed_tools")
			require.ErrorContains(t, err, tt.expectedError)
		})
	}
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchConfigRejectsMCPToolsInQCFilters(t *testing.T) {
	registerSchemas()
	golden.RegisterBlock(new(mcpspec.ServerBlock))
	golden.RegisterBlock(new(researchspec.ResearchBlock))
	tests := []struct {
		name      string
		attribute string
		filter    string
	}{
		{name: "generated id in allowed tools", attribute: "allowed_tools", filter: `mcp_server.market.tool_ids["quote"]`},
		{name: "generated id in disallowed tools", attribute: "disallowed_tools", filter: `mcp_server.market.tool_ids["quote"]`},
		{name: "sdk name in allowed tools", attribute: "allowed_tools", filter: `"mcp:market-quote"`},
		{name: "sdk name in disallowed tools", attribute: "disallowed_tools", filter: `"mcp:market-quote"`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			directory := t.TempDir()
			writeR42(t, directory, "main.r42.hcl", fmt.Sprintf(`
mcp_server "market" {
  tools = ["quote"]
  http { url = "https://mcp.example.test/mcp" }
}

research "static" "invalid" {
  model         = "test-model"
  system_prompt = "Collect."
  qc {
    criteria = { accuracy = "accurate" }
    %s = [%s]
  }
}
`, tt.attribute, tt.filter))

			_, err := planSource(directory, executor.ResearchConfigOptions{})

			require.Error(t, err)
			require.ErrorContains(t, err, "qc "+tt.attribute)
			require.ErrorContains(t, err, "MCP tools are collection-only")
		})
	}
}

func TestSavedResearchValidationRejectsMCPToolQuota(t *testing.T) {
	t.Parallel()

	id := "mcp_tool_market__quote_12345678-1234-8234-9234-123456789abc"
	err := modulespec.ValidateResearchToolIDs(researchspec.Config{
		Policy: researchspec.SessionPolicy{ToolCallQuota: map[string]int{id: 1}},
	}, nil)

	require.EqualError(t, err, "research tool_call_quota does not support mcp tool id \""+id+"\"")
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchConfigRejectsCollidingMCPRuntimeNames(t *testing.T) {
	registerSchemas()
	golden.RegisterBlock(new(mcpspec.ServerBlock))
	golden.RegisterBlock(new(researchspec.ResearchBlock))
	directory := t.TempDir()
	writeR42(t, directory, "main.r42.hcl", `
mcp_server "market" {
  tools = ["data-quote"]
  http { url = "https://market.example.test/mcp" }
}

mcp_server "market-data" {
  tools = ["quote"]
  http { url = "https://market-data.example.test/mcp" }
}

research "static" "invalid" {
  model         = "test-model"
  system_prompt = "Collect."
  collection_mcp_tool_ids = [
    mcp_server.market.tool_ids["data-quote"],
    mcp_server.market-data.tool_ids["quote"],
  ]
}
`)

	_, err := planSource(directory, executor.ResearchConfigOptions{})

	require.Error(t, err)
	require.ErrorContains(t, err, `MCP tools map to duplicate SDK name "mcp:mcp_server.market-data-quote"`)
}

func assertMCPServerTools(t *testing.T, server mcp.Config, expected []string) {
	t.Helper()
	assert.Equal(t, "jin10", server.Name)
	assert.Equal(t, expected, server.Tools)
	require.NotNil(t, server.HTTP)
	assert.Equal(t, "https://mcp.jin10.com/mcp", server.HTTP.URL)
}

func TestDeferredStaticResearchPlanResolvePropagatesMCPServers(t *testing.T) {
	t.Parallel()

	id := "mcp_tool_jin10__get_quote_12345678-1234-8234-9234-123456789abc"
	server := mcp.Config{
		Name: "jin10", Transport: mcp.TransportHTTP, Tools: []string{"get_quote"}, Timeout: 30 * time.Second,
		HTTP: &mcp.HTTPConfig{URL: "https://mcp.jin10.com/mcp"},
	}
	planned := modulespec.ResearchPlan{
		Expression: "local.deferred",
		MCPTools: mcp.ToolRegistry{
			id: {ID: id, Name: "get_quote", Server: server},
		},
	}

	resolved, err := planned.Resolve(researchspec.Config{
		Model: "test-model", SystemPrompt: "Collect a quote.", CollectionMCPToolIDs: []string{id},
	})

	require.NoError(t, err)
	require.Len(t, resolved.MCPServers, 1)
	assertMCPServerTools(t, resolved.MCPServers[0], []string{"get_quote"})
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestSavedResearchConfigRestoresCollectionDefaultsForLegacySnapshots(t *testing.T) {
	registerSchemas()
	golden.RegisterBlock(new(researchspec.ResearchBlock))
	directory := t.TempDir()
	writeR42(t, directory, "main.r42.hcl", `
research "static" "market" {
  model         = "test-model"
  system_prompt = "Collect and synthesize."
}

`)

	planned, err := planSource(directory, executor.ResearchConfigOptions{})
	require.NoError(t, err)
	reconstructed, err := modulespec.DecodeResearchPlan(planned.Saved.Nodes()[0].Config)

	require.NoError(t, err)
	assert.Equal(t, researchspec.PhaseModeFull, reconstructed.Config.EffectivePhaseMode())
	assert.Equal(t, researchspec.DefaultCollectionBatchSize, reconstructed.Config.CollectionBatchSize)
	require.NotNil(t, reconstructed.Config.MaxCollectionRounds)
	assert.Equal(t, researchspec.DefaultMaxCollectionRounds, *reconstructed.Config.MaxCollectionRounds)
	assert.Nil(t, reconstructed.Config.CollectionQC)
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestSavedResearchPlansPreservePhaseMode(t *testing.T) {
	registerSchemas()
	golden.RegisterBlock(new(researchspec.ResearchBlock))
	golden.RegisterBlock(new(researchspec.DynamicResearchBlock))
	directory := t.TempDir()
	writeR42(t, directory, "main.r42.hcl", `
external_tool "submit" {
  description = "Submit the calculation"
  program     = ["submit", "--json"]
  input_type  = object({})
  output_type = string
}

research "static" "builder" {
  phase_mode    = "collection_only"
  model         = "test-model"
  system_prompt = "Collect and calculate."

  tool_use "submit" {
    tool_id   = external_tool.submit.id
    terminate = true
  }
}

research "dynamic" "jurors" {
  tasks = [{
    phase_mode    = "research_only"
    model         = "test-model"
    system_prompt = "Review frozen data."
  }]
}
`)

	planned, err := planSource(directory, executor.ResearchConfigOptions{})
	require.NoError(t, err)
	nodes := planned.Saved.Nodes()
	require.Len(t, nodes, 2)
	nodesByAddress := map[string]internalplan.NodeSpec{}
	for _, node := range nodes {
		nodesByAddress[node.Address] = node
	}

	staticPlan, err := modulespec.DecodeResearchPlan(nodesByAddress["research.static.builder"].Config)
	require.NoError(t, err)
	assert.Equal(t, researchspec.PhaseModeCollectionOnly, staticPlan.Config.EffectivePhaseMode())
	assert.False(t, staticPlan.Config.CollectionBatchSizeSet)
	assert.False(t, staticPlan.Config.MaxCollectionRoundsSet)

	dynamicPlan, err := modulespec.DecodeDynamicResearchPlan(nodesByAddress["research.dynamic.jurors"].Config)
	require.NoError(t, err)
	configs, _, err := researchspec.DecodeDynamicTasks(dynamicPlan.Tasks)
	require.NoError(t, err)
	require.Len(t, configs, 1)
	assert.Equal(t, researchspec.PhaseModeResearchOnly, configs[0].EffectivePhaseMode())
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestSavedDynamicResearchPlanRoundTripsExpressionAndSerial(t *testing.T) {
	registerSchemas()
	golden.RegisterBlock(new(researchspec.ResearchBlock))
	golden.RegisterBlock(new(researchspec.DynamicResearchBlock))
	directory := t.TempDir()
	writeR42(t, directory, "main.r42.hcl", `
external_tool "collect" {
  description = "Collect sources"
  program     = ["collect", "--json"]
  input_type  = object({ query = string })
  output_type = string
}

research "dynamic" "portfolio" {
  tasks = [
    {
      model         = "test-model"
      system_prompt = "Collect and synthesize."
      collection_tool_ids = [external_tool.collect.id]
      collection_batch_size = 5
      max_collection_rounds = 3
      collection_qc = {
        criteria = { coverage = "Cover the task." }
      }
    },
  ]
}
`)

	planned, err := planSource(directory, executor.ResearchConfigOptions{})
	require.NoError(t, err)
	node := planned.Saved.Nodes()[0]

	dynamic, err := modulespec.DecodeDynamicResearchPlan(node.Config)
	require.NoError(t, err)
	assert.NotEmpty(t, dynamic.Expression)
	assert.False(t, dynamic.Serial)
}

func TestDynamicResearchPlanResolvePropagatesCollectionQCProvider(t *testing.T) {
	t.Parallel()

	planned, err := modulespec.DecodeDynamicResearchPlan(cty.ObjectVal(map[string]cty.Value{
		"payload": cty.StringVal(`{"expression":"[1]","providers":{"model_provider.qc":{"type":"openai","endpoint":"https://example.test"}}}`),
	}))
	require.NoError(t, err)

	resolved, err := planned.Resolve(researchspec.Config{
		Model: "model", SystemPrompt: "prompt",
		CollectionQC: &researchspec.CollectionQCConfig{
			ModelProvider: cty.ObjectVal(map[string]cty.Value{
				"address": cty.StringVal("model_provider.qc"),
				"kind":    cty.StringVal("provider"),
			}),
		},
	})
	require.NoError(t, err)
	require.NotNil(t, resolved.CollectionQCProvider)
	assert.Equal(t, "https://example.test", resolved.CollectionQCProvider.Endpoint)
}

func TestDynamicResearchPlanResolvePropagatesCollectionProvider(t *testing.T) {
	t.Parallel()

	planned, err := modulespec.DecodeDynamicResearchPlan(cty.ObjectVal(map[string]cty.Value{
		"payload": cty.StringVal(`{"expression":"[1]","providers":{"model_provider.collection":{"type":"openai","endpoint":"https://collection.example.test"}}}`),
	}))
	require.NoError(t, err)

	resolved, err := planned.Resolve(researchspec.Config{
		Model: "model", SystemPrompt: "prompt",
		CollectionModelProvider: cty.ObjectVal(map[string]cty.Value{
			"address": cty.StringVal("model_provider.collection"),
			"kind":    cty.StringVal("provider"),
		}),
	})
	require.NoError(t, err)
	require.NotNil(t, resolved.CollectionProvider)
	assert.Equal(t, "https://collection.example.test", resolved.CollectionProvider.Endpoint)
}

func TestDynamicResearchPlanResolveRejectsUnplannedCollectionProvider(t *testing.T) {
	t.Parallel()

	planned, err := modulespec.DecodeDynamicResearchPlan(cty.ObjectVal(map[string]cty.Value{
		"payload": cty.StringVal(`{"expression":"[1]"}`),
	}))
	require.NoError(t, err)

	_, err = planned.Resolve(researchspec.Config{
		Model: "model", SystemPrompt: "prompt",
		CollectionModelProvider: cty.ObjectVal(map[string]cty.Value{
			"address": cty.StringVal("model_provider.missing"),
			"kind":    cty.StringVal("provider"),
		}),
	})
	require.ErrorContains(t, err, "collection model_provider")
	require.ErrorContains(t, err, "was not planned")
}

func TestDynamicResearchPlanResolveRejectsUnplannedCollectionQCProvider(t *testing.T) {
	t.Parallel()

	planned, err := modulespec.DecodeDynamicResearchPlan(cty.ObjectVal(map[string]cty.Value{
		"payload": cty.StringVal(`{"expression":"[1]"}`),
	}))
	require.NoError(t, err)

	_, err = planned.Resolve(researchspec.Config{
		Model: "model", SystemPrompt: "prompt",
		CollectionQC: &researchspec.CollectionQCConfig{
			ModelProvider: cty.ObjectVal(map[string]cty.Value{
				"address": cty.StringVal("model_provider.missing"),
				"kind":    cty.StringVal("provider"),
			}),
		},
	})
	require.ErrorContains(t, err, "collection qc model_provider")
	require.ErrorContains(t, err, "was not planned")
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestSavedResearchConfigRestoresExplicitEmptyHeaders(t *testing.T) {
	registerSchemas()
	golden.RegisterBlock(new(provider.ModelProviderBlock))
	golden.RegisterBlock(new(researchspec.ResearchBlock))
	directory := t.TempDir()
	writeR42(t, directory, "main.r42.hcl", `
model_provider "primary" {
  type     = "openai"
  endpoint = "https://example.test"
  headers  = {}
}

research "static" "market" {
  model_provider = model_provider.primary
  model          = "test-model"
  system_prompt  = "Research carefully."
}
`)

	planned, err := planSource(directory, executor.ResearchConfigOptions{})
	require.NoError(t, err)
	reconstructed, err := modulespec.DecodeResearchPlan(planned.Saved.Nodes()[0].Config)

	require.NoError(t, err)
	require.NotNil(t, reconstructed.Provider)
	assert.True(t, reconstructed.Provider.Headers.RawEquals(cty.MapValEmpty(cty.String)))
}

func TestDecodeResearchPlanDefaultsLegacyProfileToModel(t *testing.T) {
	t.Parallel()

	planned, err := modulespec.DecodeResearchPlan(cty.ObjectVal(map[string]cty.Value{
		"payload": cty.StringVal(`{"model":"legacy-model","system_prompt":"Research."}`),
	}))

	require.NoError(t, err)
	assert.Equal(t, "legacy-model", planned.Config.Profile)
	assert.Equal(t, researchspec.DefaultCollectionBatchSize, planned.Config.CollectionBatchSize)
	require.NotNil(t, planned.Config.MaxCollectionRounds)
	assert.Equal(t, researchspec.DefaultMaxCollectionRounds, *planned.Config.MaxCollectionRounds)
	assert.Nil(t, planned.Config.CollectionQC)
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchConfigRejectsInvalidModuleSchema(t *testing.T) {
	registerSchemas()
	tests := []struct {
		name          string
		moduleBody    string
		expectedError string
	}{
		{
			name:          "source is required",
			moduleBody:    "",
			expectedError: "module source is required",
		},
		{
			name:          "source is a string",
			moduleBody:    "source = 42",
			expectedError: "module source must be a known string",
		},
		{
			name:          "parallelism is positive",
			moduleBody:    "source = \"./child\"\nparallelism = 0",
			expectedError: "module parallelism must be a positive integer",
		},
		{
			name:          "parallelism is integral",
			moduleBody:    "source = \"./child\"\nparallelism = 1.5",
			expectedError: "module parallelism must be a positive integer",
		},
		{
			name:          "timeout is a duration",
			moduleBody:    "source = \"./child\"\ntimeout = \"forever\"",
			expectedError: "module timeout must be a positive duration",
		},
		{
			name:          "nested blocks are closed",
			moduleBody:    "source = \"./child\"\nretry {}",
			expectedError: `Blocks of type "retry" are not expected here`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			child := filepath.Join(root, "child")
			require.NoError(t, os.Mkdir(child, 0o755))
			writeR42(t, child, "main.r42.hcl", `output "value" { value = "ok" }`)
			writeR42(t, root, "main.r42.hcl", "module \"child\" {\n"+tt.moduleBody+"\n}")

			_, err := planSource(root, executor.ResearchConfigOptions{})
			require.Error(t, err)
			assert.ErrorContains(t, err, tt.expectedError)
		})
	}
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchConfigRejectsInvalidOutputPrimitiveTypes(t *testing.T) {
	registerSchemas()
	tests := []struct {
		name          string
		attribute     string
		expectedError string
	}{
		{name: "description", attribute: "description = 42", expectedError: "output description must be a known string"},
		{name: "sensitive", attribute: `sensitive = "true"`, expectedError: "output sensitive must be a known bool"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			writeR42(t, root, "main.r42.hcl", "output \"value\" {\nvalue = \"ok\"\n"+tt.attribute+"\n}")

			_, err := planSource(root, executor.ResearchConfigOptions{})
			require.Error(t, err)
			assert.ErrorContains(t, err, tt.expectedError)
		})
	}
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchConfigDetectsOnlyActiveDirectoryCycles(t *testing.T) {
	registerSchemas()
	root := t.TempDir()
	shared := filepath.Join(root, "shared")
	require.NoError(t, os.Mkdir(shared, 0o755))
	writeR42(t, shared, "main.r42.hcl", `output "value" { value = "shared" }`)
	writeR42(t, root, "main.r42.hcl", `
module "first" { source = "./shared" }
module "second" { source = "./shared" }
output "first" { value = module.first.value }
output "second" { value = module.second.value }
`)

	plan, err := planSource(root, executor.ResearchConfigOptions{})
	require.NoError(t, err)
	assert.Equal(t, "shared", plan.Outputs["first"].Value.AsString())
	assert.Equal(t, "shared", plan.Outputs["second"].Value.AsString())

	cycleRoot := t.TempDir()
	child := filepath.Join(cycleRoot, "child")
	require.NoError(t, os.Mkdir(child, 0o755))
	writeR42(t, cycleRoot, "main.r42.hcl", `module "child" { source = "./child" }`)
	writeR42(t, child, "main.r42.hcl", `module "root" { source = ".." }`)

	_, err = planSource(cycleRoot, executor.ResearchConfigOptions{})
	require.Error(t, err)
	require.ErrorContains(t, err, "module directory cycle")
	assert.ErrorContains(t, err, filepath.Clean(cycleRoot))
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestModuleValueExposesOutputsButNotChildBlocks(t *testing.T) {
	registerSchemas()
	root := t.TempDir()
	child := filepath.Join(root, "child")
	require.NoError(t, os.Mkdir(child, 0o755))
	writeR42(t, child, "main.r42.hcl", `
planning_fixture "internal" { value = "hidden" }
output "visible" { value = "shown" }
`)
	writeR42(t, root, "main.r42.hcl", `
module "child" { source = "./child" }
output "leak" { value = module.child.planning_fixture.internal.value }
`)

	_, err := planSource(root, executor.ResearchConfigOptions{})
	require.Error(t, err)
	assert.ErrorContains(t, err, "Unsupported attribute")
}

func writeR42(t *testing.T, directory, name, source string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(directory, name), []byte(source+"\n"), 0o600))
}

func planSource(directory string, options executor.ResearchConfigOptions) (modulespec.Plan, error) {
	config, err := executor.NewResearchConfig(directory, options)
	if err != nil {
		return modulespec.Plan{}, err
	}
	planned, err := executor.RunResearchPlan(config)
	if err != nil {
		return modulespec.Plan{}, err
	}
	return planned.Plan, nil
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestNestedResearchBlockWorkingDirectoryUsesFullModuleAddress(t *testing.T) {
	runRoot := t.TempDir()
	root := t.TempDir()
	child := filepath.Join(root, "child")
	require.NoError(t, os.Mkdir(child, 0o700))
	writeR42(t, child, "main.r42.hcl", `
research "static" "detail" {
  model         = "test-model"
  system_prompt = block_wd()
}
`)
	writeR42(t, root, "main.r42.hcl", `module "child" { source = "./child" }`)

	planned, err := planSource(root, executor.ResearchConfigOptions{RunDirectory: runRoot})
	require.NoError(t, err)
	rootNodes := planned.Saved.Nodes()
	require.Len(t, rootNodes, 1)
	require.NotNil(t, rootNodes[0].Module)
	childNodes := rootNodes[0].Module.Plan.Nodes()
	require.Len(t, childNodes, 1)
	decoded, err := modulespec.DecodeResearchPlan(childNodes[0].Config)
	require.NoError(t, err)
	reserved, err := runpkg.Open(planned.Saved.RunDirectory())
	require.NoError(t, err)
	want, err := reserved.WorkspacePath("module.child.research.static.detail")
	require.NoError(t, err)

	assert.Equal(t, want, decoded.Config.SystemPrompt)
	assert.NoDirExists(t, filepath.Join(runRoot, ".r42"))
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestEncodeResearchPlanPreservesReviseTriageGovernorAndTolerations(t *testing.T) {
	registerSchemas()
	golden.RegisterBlock(new(provider.ModelProviderBlock))
	golden.RegisterBlock(new(researchspec.ResearchBlock))
	directory := t.TempDir()
	writeR42(t, directory, "main.r42.hcl", `
model_provider "fast" {
  type     = "openai"
  endpoint = "https://fast.example.test"
}

research "static" "market" {
  model                    = "test-model"
  system_prompt            = "Research carefully."
  context_window           = 64000
  auto_compact_token_limit = 32000
  read_only_call_cap       = 4
  tolerations = [
    { key = "dedicated", operator = "Equal", value = "research", effect = "NoSchedule" },
    { key = "preemptible", operator = "Exists", effect = "NoExecute" },
  ]
  qc {
    criteria = { accuracy = "be accurate" }
    revise_triage {
      model_provider    = model_provider.fast
      model             = "triage-model"
      reasoning_effort  = "low"
      timeout           = "5500ms"
      max_output_tokens = 1024
    }
  }
}
`)

	planned, err := planSource(directory, executor.ResearchConfigOptions{})
	require.NoError(t, err)
	nodes := planned.Saved.Nodes()
	require.Len(t, nodes, 1)

	plan, err := modulespec.DecodeResearchPlan(nodes[0].Config)
	require.NoError(t, err)
	assert.Equal(t, 64000, plan.Config.ContextGovernor.ContextWindow)
	assert.Equal(t, 32000, plan.Config.ContextGovernor.AutoCompactTokenLimit)
	assert.Equal(t, 4, plan.Config.ContextGovernor.ReadOnlyCallCap)
	require.Len(t, plan.Config.Tolerations, 2)
	assert.Equal(t, "dedicated", plan.Config.Tolerations[0].Key)
	assert.Equal(t, "preemptible", plan.Config.Tolerations[1].Key)
	require.NotNil(t, plan.Config.QC)
	require.NotNil(t, plan.Config.QC.ReviseTriage)
	triage := plan.Config.QC.ReviseTriage
	require.NotNil(t, triage.Model)
	assert.Equal(t, "triage-model", *triage.Model)
	assert.Equal(t, 5500*time.Millisecond, triage.Timeout)
	assert.Equal(t, 1024, triage.MaxOutputTokens)
	require.NotNil(t, plan.ReviseTriageProvider)
	assert.Equal(t, "https://fast.example.test", plan.ReviseTriageProvider.Endpoint)
}

func findModuleSavedNode(t *testing.T, saved *internalplan.Plan, address string) internalplan.NodeSpec {
	t.Helper()
	for _, node := range saved.Nodes() {
		if node.Address == address {
			return node
		}
	}
	require.FailNowf(t, "missing saved node", "node %q was not found", address)
	return internalplan.NodeSpec{}
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestModulePlanValidatesPartialReviseTriageProviderChain(t *testing.T) {
	registerSchemas()
	providerSource := `
model_provider "fast" {
  type     = "openai"
  endpoint = "https://fast.example.test"
}
`
	seedSource := `
external_tool "finish" {
  description = "Return a result at apply time"
  program     = ["finish"]
  input_type  = object({})
  output_type = string
}
research "static" "seed" {
  model             = "seed-model"
  system_prompt     = "Produce the subject."
  terminate_tool_id = external_tool.finish.id
}
`
	cases := []struct {
		name             string
		researchProvider string
		qcProvider       string
		reviseProvider   string
		wantExplicitNull bool
	}{
		{name: "revise triage null", reviseProvider: "model_provider = null", wantExplicitNull: true},
		{name: "qc null", qcProvider: "model_provider = null", wantExplicitNull: true},
		{name: "research null", researchProvider: "model_provider = null", wantExplicitNull: true},
		{name: "all omitted"},
		{
			name:           "child address masks ancestor null",
			qcProvider:     "model_provider = null",
			reviseProvider: "model_provider = model_provider.fast",
		},
	}
	for _, tc := range cases {
		t.Run("static/"+tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeR42(t, root, "main.r42.hcl", providerSource+seedSource+fmt.Sprintf(`
research "static" "summary" {
  model         = "model"
  system_prompt = "Summarize."
  prompt        = research.static.seed.result
  %s
  qc {
    criteria = { coverage = "Check coverage." }
    %s
    revise_triage {
      %s
    }
  }
}
`, tc.researchProvider, tc.qcProvider, tc.reviseProvider))
			_, err := planSource(root, executor.ResearchConfigOptions{})
			if tc.wantExplicitNull {
				require.ErrorContains(t, err, "revise_triage model_provider cannot be explicitly null")
				return
			}
			require.NoError(t, err)
		})
		t.Run("dynamic/"+tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeR42(t, root, "main.r42.hcl", providerSource+seedSource+fmt.Sprintf(`
research "dynamic" "summary" {
  tasks = [{
    model         = "model"
    system_prompt = "Summarize."
    prompt        = research.static.seed.result
    %s
    qc = {
      criteria = { coverage = "Check coverage." }
      %s
      revise_triage = {
        %s
      }
    }
  }]
}
`, tc.researchProvider, tc.qcProvider, tc.reviseProvider))
			_, err := planSource(root, executor.ResearchConfigOptions{})
			if tc.wantExplicitNull {
				require.ErrorContains(t, err, "revise_triage model_provider cannot be explicitly null")
				return
			}
			require.NoError(t, err)
		})
	}
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestModulePlanResolvesDeferredReviseTriageProviderAfterRootPlan(t *testing.T) {
	registerSchemas()
	providerSource := `
model_provider "primary" {
  type     = "openai"
  endpoint = "https://primary.example.test"
}
`
	seedSource := `
external_tool "finish" {
  description = "Return a result at apply time"
  program     = ["finish"]
  input_type  = object({})
  output_type = string
}
research "static" "seed" {
  model             = "seed-model"
  system_prompt     = "Produce the subject."
  terminate_tool_id = external_tool.finish.id
}
`
	staticSummary := `
research "static" "summary" {
  model         = "model"
  system_prompt = "Summarize."
  prompt        = research.static.seed.result
  qc {
    criteria      = { coverage = "Check coverage." }
    revise_triage {}
  }
}
`
	dynamicSummary := `
research "dynamic" "summary" {
  tasks = [{
    model         = "model"
    system_prompt = "Summarize."
    prompt        = research.static.seed.result
    qc = {
      criteria      = { coverage = "Check coverage." }
      revise_triage = {}
    }
  }]
}
`
	for _, mode := range []string{"static", "dynamic"} {
		summary := staticSummary
		address := "research.static.summary"
		if mode == "dynamic" {
			summary = dynamicSummary
			address = "research.dynamic.summary"
		}
		t.Run(mode+"/zero root providers fails in plan", func(t *testing.T) {
			root := t.TempDir()
			writeR42(t, root, "main.r42.hcl", seedSource+summary)
			_, err := planSource(root, executor.ResearchConfigOptions{})
			require.ErrorContains(t, err, "revise_triage model_provider")
		})
		t.Run(mode+"/root provider resolves plan-known binding", func(t *testing.T) {
			root := t.TempDir()
			writeR42(t, root, "main.r42.hcl", providerSource+seedSource+summary)
			planned, err := planSource(root, executor.ResearchConfigOptions{})
			require.NoError(t, err)
			node := findModuleSavedNode(t, planned.Saved, address)
			if mode == "static" {
				decoded, err := modulespec.DecodeResearchPlan(node.Config)
				require.NoError(t, err)
				require.NotNil(t, decoded.ReviseTriageProvider)
				assert.Equal(t, "https://primary.example.test", decoded.ReviseTriageProvider.Endpoint)
				resolved, err := decoded.Resolve(researchspec.Config{
					Model:        "model",
					SystemPrompt: "Summarize.",
					QC: &researchspec.QCConfig{
						Criteria: cty.MapVal(map[string]cty.Value{"coverage": cty.StringVal("Check coverage.")}),
						ReviseTriage: &researchspec.ReviseTriageConfig{
							Timeout:         60 * time.Second,
							MaxOutputTokens: 2048,
						},
					},
				})
				require.NoError(t, err)
				require.NotNil(t, resolved.ReviseTriageProvider)
				assert.Equal(t, "https://primary.example.test", resolved.ReviseTriageProvider.Endpoint)
				return
			}
			decoded, err := modulespec.DecodeDynamicResearchPlan(node.Config)
			require.NoError(t, err)
			resolved, err := decoded.Resolve(researchspec.Config{
				Model:        "model",
				SystemPrompt: "Summarize.",
				QC: &researchspec.QCConfig{
					Criteria: cty.MapVal(map[string]cty.Value{"coverage": cty.StringVal("Check coverage.")}),
					ReviseTriage: &researchspec.ReviseTriageConfig{
						Timeout:         60 * time.Second,
						MaxOutputTokens: 2048,
					},
				},
			})
			require.NoError(t, err)
			require.NotNil(t, resolved.ReviseTriageProvider)
			assert.Equal(t, "https://primary.example.test", resolved.ReviseTriageProvider.Endpoint)
		})
	}
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestModulePlanProjectsDeferredTriageAndTolerationShapes(t *testing.T) {
	registerSchemas()
	root := t.TempDir()
	writeR42(t, root, "main.r42.hcl", `
model_provider "fast" {
  type     = "openai"
  endpoint = "https://fast.example.test"
}
external_tool "finish" {
  description = "Return a result at apply time"
  program     = ["finish"]
  input_type  = object({})
  output_type = string
}
research "static" "seed" {
  model             = "seed-model"
  system_prompt     = "Produce the subject."
  terminate_tool_id = external_tool.finish.id
}
research "static" "literal" {
  model         = "model"
  system_prompt = "Summarize."
  tolerations = [{ key = "pool", value = "research", effect = "NoSchedule" }]
  qc {
    criteria      = { coverage = "Check coverage." }
    revise_triage { model = "fast-model" }
  }
}
research "static" "deferred" {
  model         = "model"
  system_prompt = "Summarize."
  prompt        = research.static.seed.result
  tolerations = [{ key = "pool", value = "research", effect = "NoSchedule" }]
  qc {
    criteria      = { coverage = "Check coverage." }
    revise_triage { model = "fast-model" }
  }
}
research "static" "omitted" {
  model         = "model"
  system_prompt = "Summarize."
  prompt        = research.static.seed.result
  qc {
    criteria = { coverage = "Check coverage." }
  }
}
output "literal_triage_model" {
  value = one(one(research.static.literal.qc).revise_triage).model
}
output "deferred_triage_model" {
  value = one(one(research.static.deferred.qc).revise_triage).model
}
output "omitted_triage" {
  value = one(one(research.static.omitted.qc).revise_triage)
}
output "literal_toleration" {
  value = research.static.literal.tolerations[0]
}
output "deferred_toleration" {
  value = research.static.deferred.tolerations[0]
}
`)

	planned, err := planSource(root, executor.ResearchConfigOptions{})
	require.NoError(t, err)
	assert.Equal(t, "fast-model", planned.Outputs["literal_triage_model"].Value.AsString())
	assert.Equal(t, "fast-model", planned.Outputs["deferred_triage_model"].Value.AsString())
	assert.True(t, planned.Outputs["omitted_triage"].Value.IsNull())

	literal, _ := planned.Outputs["literal_toleration"].Value.UnmarkDeep()
	deferred, _ := planned.Outputs["deferred_toleration"].Value.UnmarkDeep()
	for _, value := range []cty.Value{literal, deferred} {
		require.True(t, value.Type().IsObjectType())
		assert.Equal(t, "Equal", value.GetAttr("operator").AsString())
		assert.Equal(t, "pool", value.GetAttr("key").AsString())
		assert.Equal(t, "research", value.GetAttr("value").AsString())
		assert.Equal(t, "NoSchedule", value.GetAttr("effect").AsString())
	}
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestModulePlanRejectsTypedNullToleration(t *testing.T) {
	registerSchemas()
	root := t.TempDir()
	writeR42(t, root, "main.r42.hcl", `
variable "rules" {
  type    = list(object({ key = string, effect = string, value = string }))
  default = [null]
}
research "static" "summary" {
  model         = "model"
  system_prompt = "Summarize."
  tolerations   = var.rules
}
`)

	_, err := planSource(root, executor.ResearchConfigOptions{})
	require.ErrorContains(t, err, "tolerations[0]")
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestModulePlanRedactsSensitiveTolerationsAcrossCodec(t *testing.T) {
	registerSchemas()
	const sentinel = "qc-fake-private-pool-name"
	root := t.TempDir()
	writeR42(t, root, "main.r42.hcl", `
variable "pool" {
  type      = string
  sensitive = true
  default   = "`+sentinel+`"
}
research "static" "summary" {
  model         = "model"
  system_prompt = "Summarize."
  tolerations = [{ key = "pool", value = var.pool, effect = "NoSchedule" }]
}
research "dynamic" "summary" {
  tasks = [{
    model         = "model"
    system_prompt = "Summarize."
    tolerations = [{ key = "pool", value = var.pool, effect = "NoSchedule" }]
  }]
}
output "static_pool" {
  value = research.static.summary.tolerations[0].value
}
output "dynamic_pool" {
  value = research.dynamic.summary.tasks[0].tolerations[0].value
}
`)

	planned, err := planSource(root, executor.ResearchConfigOptions{})
	require.NoError(t, err)
	for _, name := range []string{"static_pool", "dynamic_pool"} {
		output := planned.Outputs[name]
		assert.True(t, corespec.IsSensitive(output.Value), name)
		unmarked, _ := output.Value.Unmark()
		assert.Equal(t, sentinel, unmarked.AsString(), name)
	}
	display, err := internalplan.Display(planned.Saved)
	require.NoError(t, err)
	assert.Contains(t, display, "<sensitive>")
	assert.NotContains(t, display, sentinel)

	path := filepath.Join(t.TempDir(), "tolerations.r42plan")
	_, err = internalplan.Save(path, planned.Saved)
	require.NoError(t, err)
	reloaded, err := internalplan.Load(path)
	require.NoError(t, err)
	for _, node := range reloaded.Nodes() {
		require.True(t, node.Config.Type().HasAttribute("payload"), node.Address)
		assert.True(t, corespec.IsSensitive(node.Config.GetAttr("payload")), node.Address)
	}
	reloadedDisplay, err := internalplan.Display(reloaded)
	require.NoError(t, err)
	assert.NotContains(t, reloadedDisplay, sentinel)
	for _, name := range []string{"static_pool", "dynamic_pool"} {
		assert.True(t, corespec.IsSensitive(reloaded.Outputs()[name].Value), name)
	}

	staticNode := findModuleSavedNode(t, reloaded, "research.static.summary")
	staticPlan, err := modulespec.DecodeResearchPlan(staticNode.Config)
	require.NoError(t, err)
	require.Len(t, staticPlan.Config.Tolerations, 1)
	assert.Equal(t, sentinel, staticPlan.Config.Tolerations[0].Value)

	dynamicNode := findModuleSavedNode(t, reloaded, "research.dynamic.summary")
	dynamicPlan, err := modulespec.DecodeDynamicResearchPlan(dynamicNode.Config)
	require.NoError(t, err)
	tasks, _, err := researchspec.DecodeDynamicTasks(dynamicPlan.Tasks)
	require.NoError(t, err)
	require.Len(t, tasks, 1)
	require.Len(t, tasks[0].Tolerations, 1)
	assert.Equal(t, sentinel, tasks[0].Tolerations[0].Value)
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestModulePlanRedactsSensitiveReviseTriageScalars(t *testing.T) {
	registerSchemas()
	const sentinel = "private-triage-model"
	root := t.TempDir()
	writeR42(t, root, "main.r42.hcl", `
variable "triage_model" {
  type      = string
  sensitive = true
  default   = "`+sentinel+`"
}
variable "max_output_tokens" {
  type      = number
  sensitive = true
  default   = 1024
}
variable "context_window" {
  type      = number
  sensitive = true
  default   = 64000
}
model_provider "fast" {
  type     = "openai"
  endpoint = "https://fast.example.test"
}
research "static" "summary" {
  model                    = "model"
  system_prompt            = "Summarize."
  context_window           = var.context_window
  qc {
    criteria = { coverage = "Check coverage." }
    revise_triage {
      model             = var.triage_model
      max_output_tokens = var.max_output_tokens
    }
  }
}
`)

	planned, err := planSource(root, executor.ResearchConfigOptions{})
	require.NoError(t, err)
	node := findModuleSavedNode(t, planned.Saved, "research.static.summary")
	assert.True(t, corespec.IsSensitive(node.Config.GetAttr("payload")))
	decoded, err := modulespec.DecodeResearchPlan(node.Config)
	require.NoError(t, err)
	assert.Equal(t, 64000, decoded.Config.ContextGovernor.ContextWindow)
	require.NotNil(t, decoded.Config.QC)
	require.NotNil(t, decoded.Config.QC.ReviseTriage)
	require.NotNil(t, decoded.Config.QC.ReviseTriage.Model)
	assert.Equal(t, sentinel, *decoded.Config.QC.ReviseTriage.Model)
	assert.Equal(t, 1024, decoded.Config.QC.ReviseTriage.MaxOutputTokens)

	display, err := internalplan.Display(planned.Saved)
	require.NoError(t, err)
	assert.Contains(t, display, "<sensitive>")
	assert.NotContains(t, display, sentinel)
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestModulePlanEnforcesDynamicReviseTriageScope(t *testing.T) {
	registerSchemas()
	t.Run("top-level revise_triage is rejected", func(t *testing.T) {
		root := t.TempDir()
		writeR42(t, root, "main.r42.hcl", `
research "dynamic" "summary" {
  tasks = [{
    model         = "model"
    system_prompt = "Summarize."
    revise_triage = {}
  }]
}
`)
		_, err := planSource(root, executor.ResearchConfigOptions{})
		require.ErrorContains(t, err, "revise_triage")
		require.ErrorContains(t, err, "qc")
	})
	t.Run("revise_triage under qc remains enabled after resolve", func(t *testing.T) {
		root := t.TempDir()
		writeR42(t, root, "main.r42.hcl", `
model_provider "primary" {
  type     = "openai"
  endpoint = "https://primary.example.test"
}
research "dynamic" "summary" {
  tasks = [{
    model         = "model"
    system_prompt = "Summarize."
    qc = {
      criteria      = { coverage = "Check coverage." }
      revise_triage = {}
    }
  }]
}
`)
		planned, err := planSource(root, executor.ResearchConfigOptions{})
		require.NoError(t, err)
		node := findModuleSavedNode(t, planned.Saved, "research.dynamic.summary")
		decoded, err := modulespec.DecodeDynamicResearchPlan(node.Config)
		require.NoError(t, err)
		tasks, _, err := researchspec.DecodeDynamicTasks(decoded.Tasks)
		require.NoError(t, err)
		require.Len(t, tasks, 1)
		require.NotNil(t, tasks[0].QC)
		require.NotNil(t, tasks[0].QC.ReviseTriage)
		resolved, err := decoded.Resolve(tasks[0])
		require.NoError(t, err)
		require.NotNil(t, resolved.ReviseTriageProvider)
		assert.Equal(t, "https://primary.example.test", resolved.ReviseTriageProvider.Endpoint)
	})
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestModulePlanChildReviseTriageInheritsRootDefaultProvider(t *testing.T) {
	registerSchemas()
	root := t.TempDir()
	child := filepath.Join(root, "child")
	require.NoError(t, os.Mkdir(child, 0o755))
	writeR42(t, child, "main.r42.hcl", `
model_provider "primary" {
  type     = "openai"
  endpoint = "https://child.example.test"
}
research "static" "summary" {
  model         = "test-model"
  system_prompt = "Child research."
  qc {
    criteria      = { coverage = "Check coverage." }
    revise_triage {}
  }
}
`)
	writeR42(t, root, "main.r42.hcl", `
model_provider "primary" {
  type     = "openai"
  endpoint = "https://root.example.test"
}
module "child" {
  source = "./child"
}
`)

	planned, err := planSource(root, executor.ResearchConfigOptions{})
	require.NoError(t, err)
	moduleNode := findModuleSavedNode(t, planned.Saved, "module.child")
	require.NotNil(t, moduleNode.Module)
	require.NotNil(t, moduleNode.Module.Plan)

	path := filepath.Join(t.TempDir(), "child.r42plan")
	_, err = internalplan.Save(path, moduleNode.Module.Plan)
	require.NoError(t, err)
	reloaded, err := internalplan.Load(path)
	require.NoError(t, err)
	summaryNode := findModuleSavedNode(t, reloaded, "research.static.summary")
	decoded, err := modulespec.DecodeResearchPlan(summaryNode.Config)
	require.NoError(t, err)
	require.NotNil(t, decoded.ReviseTriageProvider)
	assert.Equal(t, "https://root.example.test", decoded.ReviseTriageProvider.Endpoint)
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestModulePlanRedactsSensitiveDeferredIteratorTriageModel(t *testing.T) {
	registerSchemas()
	const sentinel = "private-iterator-triage-model"
	root := t.TempDir()
	writeR42(t, root, "main.r42.hcl", `
variable "triage_model" {
  type      = string
  sensitive = true
  default   = "`+sentinel+`"
}
model_provider "fast" {
  type     = "openai"
  endpoint = "https://fast.example.test"
}
external_tool "finish" {
  description = "Return a result at apply time"
  program     = ["finish"]
  input_type  = object({})
  output_type = string
}
research "static" "seed" {
  model             = "seed-model"
  system_prompt     = "Produce the subject."
  terminate_tool_id = external_tool.finish.id
}
research "static" "summary" {
  model         = "model"
  system_prompt = "Summarize."
  prompt        = research.static.seed.result
  qc {
    criteria = { coverage = "Check coverage." }
    dynamic "revise_triage" {
      for_each = [var.triage_model]
      content {
        model = revise_triage.value
      }
    }
  }
}
output "chosen_model" {
  value = one(one(research.static.summary.qc).revise_triage).model
}
`)

	planned, err := planSource(root, executor.ResearchConfigOptions{})
	require.NoError(t, err)
	output := planned.Outputs["chosen_model"]
	assert.True(t, corespec.IsSensitive(output.Value))
	unmarked, _ := output.Value.Unmark()
	assert.Equal(t, sentinel, unmarked.AsString())

	display, err := internalplan.Display(planned.Saved)
	require.NoError(t, err)
	assert.Contains(t, display, "<sensitive>")
	assert.NotContains(t, display, sentinel)

	path := filepath.Join(t.TempDir(), "iterator-triage.r42plan")
	_, err = internalplan.Save(path, planned.Saved)
	require.NoError(t, err)
	reloaded, err := internalplan.Load(path)
	require.NoError(t, err)
	node := findModuleSavedNode(t, reloaded, "research.static.summary")
	assert.True(t, corespec.IsSensitive(node.Config.GetAttr("payload")))
	assert.True(t, corespec.IsSensitive(reloaded.Outputs()["chosen_model"].Value))
	reloadedDisplay, err := internalplan.Display(reloaded)
	require.NoError(t, err)
	assert.Contains(t, reloadedDisplay, "<sensitive>")
	assert.NotContains(t, reloadedDisplay, sentinel)

	decoded, err := modulespec.DecodeResearchPlan(node.Config)
	require.NoError(t, err)
	require.NotEmpty(t, decoded.Expression)
	expression, diagnostics := hclsyntax.ParseExpression([]byte(decoded.Expression), "saved-r42-expression", hcl.InitialPos)
	require.False(t, diagnostics.HasErrors(), diagnostics.Error())
	variables := reloaded.Context()
	variables["var"] = cty.ObjectVal(map[string]cty.Value{
		"triage_model": corespec.MarkSensitive(cty.StringVal(sentinel)),
	})
	variables["research"] = cty.ObjectVal(map[string]cty.Value{
		"static": cty.ObjectVal(map[string]cty.Value{
			"seed": cty.ObjectVal(map[string]cty.Value{
				"result": cty.StringVal("seed result"),
			}),
		}),
	})
	task, diagnostics := expression.Value(&hcl.EvalContext{Variables: variables})
	require.False(t, diagnostics.HasErrors(), diagnostics.Error())
	config, err := researchspec.DecodeDynamicTask(task)
	require.NoError(t, err)
	require.NotNil(t, config.QC)
	require.NotNil(t, config.QC.ReviseTriage)
	require.NotNil(t, config.QC.ReviseTriage.Model)
	assert.Equal(t, sentinel, *config.QC.ReviseTriage.Model)
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestModulePlanRedactsNestedSensitiveDeferredIteratorTriageModel(t *testing.T) {
	registerSchemas()
	const sentinel = "private-nested-iterator-triage-model"
	root := t.TempDir()
	writeR42(t, root, "main.r42.hcl", `
variable "triage_model" {
  type      = string
  sensitive = true
  default   = "`+sentinel+`"
}
model_provider "fast" {
  type     = "openai"
  endpoint = "https://fast.example.test"
}
external_tool "finish" {
  description = "Return a result at apply time"
  program     = ["finish"]
  input_type  = object({})
  output_type = string
}
research "static" "seed" {
  model             = "seed-model"
  system_prompt     = "Produce the subject."
  terminate_tool_id = external_tool.finish.id
}
research "static" "summary" {
  model         = "model"
  system_prompt = "Summarize."
  prompt        = research.static.seed.result
  qc {
    criteria = { coverage = "Check coverage." }
    dynamic "revise_triage" {
      for_each = [{ model = var.triage_model }]
      content {
        model = revise_triage.value.model
      }
    }
  }
}
output "chosen_model" {
  value = one(one(research.static.summary.qc).revise_triage).model
}
`)

	planned, err := planSource(root, executor.ResearchConfigOptions{})
	require.NoError(t, err)
	output := planned.Outputs["chosen_model"]
	assert.True(t, corespec.IsSensitive(output.Value))
	unmarked, _ := output.Value.Unmark()
	assert.Equal(t, sentinel, unmarked.AsString())

	display, err := internalplan.Display(planned.Saved)
	require.NoError(t, err)
	assert.NotContains(t, display, sentinel)

	path := filepath.Join(t.TempDir(), "nested-iterator-triage.r42plan")
	_, err = internalplan.Save(path, planned.Saved)
	require.NoError(t, err)
	reloaded, err := internalplan.Load(path)
	require.NoError(t, err)
	node := findModuleSavedNode(t, reloaded, "research.static.summary")
	assert.True(t, corespec.IsSensitive(node.Config.GetAttr("payload")))
	assert.True(t, corespec.IsSensitive(reloaded.Outputs()["chosen_model"].Value))
	reloadedDisplay, err := internalplan.Display(reloaded)
	require.NoError(t, err)
	assert.NotContains(t, reloadedDisplay, sentinel)

	decoded, err := modulespec.DecodeResearchPlan(node.Config)
	require.NoError(t, err)
	assert.NotContains(t, decoded.Expression, sentinel)
	expression, diagnostics := hclsyntax.ParseExpression([]byte(decoded.Expression), "saved-r42-expression", hcl.InitialPos)
	require.False(t, diagnostics.HasErrors(), diagnostics.Error())
	variables := reloaded.Context()
	variables["var"] = cty.ObjectVal(map[string]cty.Value{
		"triage_model": corespec.MarkSensitive(cty.StringVal(sentinel)),
	})
	variables["research"] = cty.ObjectVal(map[string]cty.Value{
		"static": cty.ObjectVal(map[string]cty.Value{
			"seed": cty.ObjectVal(map[string]cty.Value{
				"result": cty.StringVal("seed result"),
			}),
		}),
	})
	task, diagnostics := expression.Value(&hcl.EvalContext{Variables: variables})
	require.False(t, diagnostics.HasErrors(), diagnostics.Error())
	config, err := researchspec.DecodeDynamicTask(task)
	require.NoError(t, err)
	require.NotNil(t, config.QC)
	require.NotNil(t, config.QC.ReviseTriage)
	require.NotNil(t, config.QC.ReviseTriage.Model)
	assert.Equal(t, sentinel, *config.QC.ReviseTriage.Model)
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestModulePlanRejectsInvalidDeferredQCQuotaWithoutPanic(t *testing.T) {
	registerSchemas()
	t.Run("invalid known quota entry reports diagnostic", func(t *testing.T) {
		root := t.TempDir()
		writeR42(t, root, "main.r42.hcl", `
external_tool "finish" {
  description = "Return a result at apply time"
  program     = ["finish"]
  input_type  = object({})
  output_type = string
}
research "static" "seed" {
  model             = "seed-model"
  system_prompt     = "Produce the subject."
  terminate_tool_id = external_tool.finish.id
}
research "static" "summary" {
  model         = "model"
  system_prompt = "Summarize."
  prompt        = research.static.seed.result
  qc {
    criteria = { coverage = "Check coverage." }
    tool_call_quota = {
      first  = 1
      second = "not-a-number"
    }
  }
}
`)
		_, err := planSource(root, executor.ResearchConfigOptions{})
		require.ErrorContains(t, err, "tool_call_quota")
		require.ErrorContains(t, err, "second")
	})

	t.Run("valid deferred integer quotas retain both values", func(t *testing.T) {
		root := t.TempDir()
		writeR42(t, root, "main.r42.hcl", `
external_tool "finish" {
  description = "Return a result at apply time"
  program     = ["finish"]
  input_type  = object({})
  output_type = string
}
external_tool "lookup" {
  description = "Look up evidence"
  program     = ["lookup"]
  input_type  = object({})
  output_type = string
}
external_tool "search" {
  description = "Search evidence"
  program     = ["search"]
  input_type  = object({})
  output_type = string
}
research "static" "seed" {
  model             = "seed-model"
  system_prompt     = "Produce the subject."
  terminate_tool_id = external_tool.finish.id
}
research "static" "summary" {
  model         = "model"
  system_prompt = "Summarize."
  prompt        = research.static.seed.result
  qc {
    criteria = { coverage = "Check coverage." }
    tool_ids = [external_tool.lookup.id, external_tool.search.id]
    tool_call_quota = {
      (external_tool.lookup.id) = 2
      (external_tool.search.id) = 3
    }
  }
}
output "quotas" {
  value = one(research.static.summary.qc).tool_call_quota
}
`)
		planned, err := planSource(root, executor.ResearchConfigOptions{})
		require.NoError(t, err)
		quotas := planned.Outputs["quotas"].Value
		require.True(t, quotas.Type().IsObjectType() || quotas.Type().IsMapType())
		var lookupID, searchID string
		for id, tool := range planned.Saved.Tools() {
			switch tool.Address {
			case "external_tool.lookup":
				lookupID = id
			case "external_tool.search":
				searchID = id
			}
		}
		require.NotEmpty(t, lookupID)
		require.NotEmpty(t, searchID)
		assert.Equal(t, cty.NumberIntVal(2), quotas.Index(cty.StringVal(lookupID)))
		assert.Equal(t, cty.NumberIntVal(3), quotas.Index(cty.StringVal(searchID)))
	})
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestModulePlanExistsTolerationExportsEmptyValue(t *testing.T) {
	registerSchemas()
	root := t.TempDir()
	writeR42(t, root, "main.r42.hcl", `
external_tool "finish" {
  description = "Return a result at apply time"
  program     = ["finish"]
  input_type  = object({})
  output_type = string
}
research "static" "seed" {
  model             = "seed-model"
  system_prompt     = "Produce the subject."
  terminate_tool_id = external_tool.finish.id
}
research "static" "literal" {
  model         = "model"
  system_prompt = "Summarize."
  tolerations = [{ key = "pool", operator = "Exists", effect = "NoSchedule" }]
}
research "static" "deferred" {
  model         = "model"
  system_prompt = "Summarize."
  prompt        = research.static.seed.result
  tolerations = [{ key = "pool", operator = "Exists", effect = "NoSchedule" }]
}
output "literal_value_length" {
  value = length(research.static.literal.tolerations[0].value)
}
output "deferred_value_length" {
  value = length(research.static.deferred.tolerations[0].value)
}
`)

	planned, err := planSource(root, executor.ResearchConfigOptions{})
	require.NoError(t, err)
	assert.Equal(t, cty.NumberIntVal(0), planned.Outputs["literal_value_length"].Value)
	assert.Equal(t, cty.NumberIntVal(0), planned.Outputs["deferred_value_length"].Value)
}
