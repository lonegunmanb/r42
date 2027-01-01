package spec_test

import (
	"fmt"
	"math"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/hashicorp/hcl/v2/hclwrite"
	"github.com/lonegunmanb/golden"
	configpkg "github.com/lonegunmanb/r42/internal/config"
	harnesspkg "github.com/lonegunmanb/r42/internal/harness"
	"github.com/lonegunmanb/r42/internal/provider"
	researchspec "github.com/lonegunmanb/r42/internal/research/spec"
	sandboxpkg "github.com/lonegunmanb/r42/internal/sandbox"
	corespec "github.com/lonegunmanb/r42/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zclconf/go-cty/cty"
)

type researchTestConfig struct {
	*golden.BaseConfig
}

func (*researchTestConfig) BlockWorkingDirectory(address string) (string, error) {
	return "workspace/" + address, nil
}

var registerResearchBlock sync.Once

type fixtureToolBlock struct {
	*golden.BaseBlock
}

func (*fixtureToolBlock) Type() string             { return "" }
func (*fixtureToolBlock) BlockType() string        { return "fixture_tool" }
func (*fixtureToolBlock) AddressLength() int       { return 2 }
func (*fixtureToolBlock) CanExecutePrePlan() bool  { return false }
func (*fixtureToolBlock) ExecuteDuringPlan() error { return nil }
func (b *fixtureToolBlock) Value() cty.Value {
	return cty.ObjectVal(map[string]cty.Value{
		"id":      cty.StringVal("tool_fixture_" + b.Name()),
		"address": cty.StringVal(b.Address()),
		"kind":    cty.StringVal("builtin"),
	})
}

func referenceValue(address, kind string) cty.Value {
	return cty.ObjectVal(map[string]cty.Value{
		"address": cty.StringVal(address),
		"kind":    cty.StringVal(kind),
	})
}

func assertReference(t *testing.T, value cty.Value, address, kind string) {
	t.Helper()
	require.True(t, value.Type().IsObjectType())
	assert.Equal(t, address, value.GetAttr("address").AsString())
	assert.Equal(t, kind, value.GetAttr("kind").AsString())
}

func registerResearchSchemaBlocks() {
	registerResearchBlock.Do(func() {
		golden.RegisterBlock(new(researchspec.ResearchBlock))
		golden.RegisterBlock(new(researchspec.DynamicResearchBlock))
		golden.RegisterBlock(new(provider.ModelProviderBlock))
		golden.RegisterBlock(new(fixtureToolBlock))
	})
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestStaticResearchBlockPlansForEachReferenceMap(t *testing.T) {
	registerResearchSchemaBlocks()
	config := parseResearchConfig(t, `
research "static" "fact" {
  for_each     = toset(["001", "002"])
  model         = "model"
  system_prompt = each.value

  artifact "answer" {
    type = "file"
    path = "${block_wd()}/answer.md"
	description = "Answer fixture"
  }
}

`)

	require.NoError(t, config.RunPlan())
	blocks := golden.Blocks[*researchspec.ResearchBlock](config)
	require.Len(t, blocks, 2)
	_, isSingleValue := any(blocks[0]).(golden.SingleValueBlock)
	assert.False(t, isSingleValue)
	_, isValuable := any(blocks[0]).(golden.Valuable)
	assert.True(t, isValuable)

	research := config.EvalContext().Variables["research"]
	instances := research.GetAttr("static").GetAttr("fact").AsValueMap()
	require.Len(t, instances, 2)
	for _, key := range []string{"001", "002"} {
		instance, ok := instances[key]
		require.True(t, ok)
		assert.Equal(t, key, instance.GetAttr("system_prompt").AsString())
		artifacts := instance.GetAttr("artifact")
		require.Equal(t, 1, artifacts.LengthInt())
		answer := artifacts.Index(cty.StringVal("answer"))
		assert.Equal(t, "answer", answer.GetAttr("name").AsString())
		assert.False(t, answer.GetAttr("path").IsKnown())
		assert.False(t, answer.GetAttr("required").True())
		assert.False(t, answer.GetAttr("non_empty").True())
	}

	plannedPaths := make(map[string]string, len(blocks))
	for _, block := range blocks {
		require.Len(t, block.ResearchConfig().Artifacts, 1)
		plannedPaths[block.Address()] = block.ResearchConfig().Artifacts[0].Path
	}
	assert.Equal(t, map[string]string{
		"research.static.fact[001]": "workspace/research.static.fact[001]/answer.md",
		"research.static.fact[002]": "workspace/research.static.fact[002]/answer.md",
	}, plannedPaths)
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchBlockArtifactFunctionExposesDeclaredSaveTarget(t *testing.T) {
	registerResearchSchemaBlocks()
	config := parseResearchConfig(t, `
research "static" "collect" {
  model = "model"
  system_prompt = "Save source material under ${artifact("sources").path}; type=${artifact("sources").type}; required=${artifact("sources").required}; non_empty=${artifact("sources").non_empty}."
  prompt = artifact("sources").path

  artifact "sources" {
    type = "directory"
    path = "${block_wd()}/snapshots"
    description = "Collected source material"
    required = true
    non_empty = true
  }
}
`)

	require.NoError(t, config.RunPlan())
	block := golden.Blocks[*researchspec.ResearchBlock](config)[0]
	assert.Equal(t, "Save source material under workspace/research.static.collect/snapshots; type=directory; required=true; non_empty=true.", block.ResearchConfig().SystemPrompt)
	require.NotNil(t, block.ResearchConfig().Prompt)
	assert.Equal(t, "workspace/research.static.collect/snapshots", *block.ResearchConfig().Prompt)
	require.Len(t, block.ResearchConfig().Artifacts, 1)
	assert.Equal(t, researchspec.ArtifactTypeDirectory, block.ResearchConfig().Artifacts[0].Type)
	assert.Equal(t, "workspace/research.static.collect/snapshots", block.ResearchConfig().Artifacts[0].Path)
	assert.True(t, block.ResearchConfig().Artifacts[0].Required)
	assert.True(t, block.ResearchConfig().Artifacts[0].NonEmpty)
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchBlockPlansArtifactImport(t *testing.T) {
	registerResearchSchemaBlocks()
	config := parseResearchConfig(t, `
research "static" "source" {
  model = "model"
  system_prompt = "source"

  artifact "claims" {
    type = "file"
    path = "${block_wd()}/claims.json"
    description = "Validated claim cards"
  }
}

research "static" "consumer" {
  model = "model"
  system_prompt = "consumer"

  import_artifact "upstream_claims" {
    desc = "Claims needed to produce the consumer result."
    sources = values(research.static.source.artifact)
  }
}
`)

	require.NoError(t, config.RunPlan())
	blocks := golden.Blocks[*researchspec.ResearchBlock](config)
	require.Len(t, blocks, 2)
	for _, block := range blocks {
		if block.Name() == "consumer" {
			assert.Len(t, block.ResearchConfig().Imports, 1)
			return
		}
	}
	require.Fail(t, "consumer block is missing")
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchBlockPlansTypedToolIDsAsStrings(t *testing.T) {
	registerResearchSchemaBlocks()
	config := parseResearchConfig(t, `
fixture_tool "lookup" {}
fixture_tool "finish" {}
fixture_tool "read_only" {}

research "static" "market" {
  model             = "model"
  system_prompt     = "prompt"
  tool_ids          = [fixture_tool.lookup.id]
  terminate_tool_id = fixture_tool.finish.id
  tool_call_quota = {
    (fixture_tool.lookup.id) = 2
    (fixture_tool.finish.id) = 1
  }

  qc {
    criteria = { accuracy = "Check the report." }
    tool_ids = [fixture_tool.read_only.id]
    tool_call_quota = {
      (fixture_tool.read_only.id) = 3
    }
  }
}

`)

	require.NoError(t, config.RunPlan())
	planned := golden.Blocks[*researchspec.ResearchBlock](config)[0].ResearchConfig()
	assert.Equal(t, []string{"tool_fixture_lookup"}, planned.Policy.ToolIDs)
	assert.Equal(t, map[string]int{"tool_fixture_lookup": 2, "tool_fixture_finish": 1}, planned.Policy.ToolCallQuota)
	require.NotNil(t, planned.TerminateToolID)
	assert.Equal(t, "tool_fixture_finish", *planned.TerminateToolID)
	require.NotNil(t, planned.QC)
	assert.Equal(t, []string{"tool_fixture_read_only"}, planned.QC.ToolIDs)
	assert.Equal(t, map[string]int{"tool_fixture_read_only": 3}, planned.QC.ToolCallQuota)
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchBlockDefaultsAndValidatesFinalQCStrictness(t *testing.T) {
	registerResearchSchemaBlocks()
	config := parseResearchConfig(t, `
research "static" "default" {
  model = "model"
  system_prompt = "prompt"
}
research "static" "balanced" {
  model = "model"
  system_prompt = "prompt"
  final_qc_strictness = "balanced"
}
research "static" "strict" {
  model = "model"
  system_prompt = "prompt"
  final_qc_strictness = "strict"
}
`)
	require.NoError(t, config.RunPlan())
	blocks := golden.Blocks[*researchspec.ResearchBlock](config)
	for _, block := range blocks {
		switch block.Name() {
		case "default":
			assert.Equal(t, researchspec.FinalQCStrictnessBalanced, block.ResearchConfig().FinalQCStrictness)
		case "balanced":
			assert.Equal(t, researchspec.FinalQCStrictnessBalanced, block.ResearchConfig().FinalQCStrictness)
		case "strict":
			assert.Equal(t, researchspec.FinalQCStrictnessStrict, block.ResearchConfig().FinalQCStrictness)
		}
	}
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchBlockStarlarkDefaultsAndOverrides(t *testing.T) {
	registerResearchSchemaBlocks()
	config := parseResearchConfig(t, `
research "static" "defaults" {
  model         = "model"
  system_prompt = "prompt"
}

research "static" "custom" {
  model         = "model"
  system_prompt = "prompt"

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

	require.NoError(t, config.RunPlan())
	blocks := golden.Blocks[*researchspec.ResearchBlock](config)
	require.Len(t, blocks, 2)

	configs := make(map[string]researchspec.StarlarkConfig, len(blocks))
	for _, block := range blocks {
		configs[block.Name()] = block.ResearchConfig().Starlark
	}
	require.Contains(t, configs, "defaults")
	require.Contains(t, configs, "custom")

	defaults := configs["defaults"]
	assert.Equal(t, "Execute isolated, resource-bounded numerical Starlark programs.", defaults.Description)
	assert.Equal(t, 1_000_000, defaults.MaxSteps)
	assert.Equal(t, 5*time.Second, defaults.Timeout)
	assert.Equal(t, 65_536, defaults.MaxSourceBytes)
	assert.Equal(t, 1_048_576, defaults.MaxDataBytes)
	assert.Equal(t, 1_048_576, defaults.MaxResultBytes)
	assert.Equal(t, 16_384, defaults.MaxStdoutBytes)
	assert.Equal(t, 134_217_728, defaults.MemoryLimit)

	custom := configs["custom"]
	assert.Equal(t, "Calculate audited values.", custom.Description)
	assert.Equal(t, 42, custom.MaxSteps)
	assert.Equal(t, 6*time.Second, custom.Timeout)
	assert.Equal(t, 99, custom.MaxSourceBytes)
	assert.Equal(t, 100, custom.MaxDataBytes)
	assert.Equal(t, 101, custom.MaxResultBytes)
	assert.Equal(t, 102, custom.MaxStdoutBytes)
	assert.Equal(t, 103, custom.MemoryLimit)
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchBlockRejectsInvalidStarlarkBlocks(t *testing.T) {
	registerResearchSchemaBlocks()
	tests := []struct {
		name          string
		blocks        string
		expectedError string
	}{
		{
			name:          "multiple blocks",
			blocks:        "starlark {}\nstarlark {}",
			expectedError: "research must have at most one starlark block",
		},
		{
			name:          "steps over hard limit",
			blocks:        "starlark { max_steps = 10000001 }",
			expectedError: "research starlark max_steps must not exceed 10000000",
		},
		{
			name:          "blank description",
			blocks:        `starlark { description = " " }`,
			expectedError: "research starlark description must not be empty",
		},
		{
			name:          "non-positive steps",
			blocks:        "starlark { max_steps = 0 }",
			expectedError: "research starlark max_steps must be a positive integer",
		},
		{
			name:          "invalid timeout",
			blocks:        `starlark { timeout = "invalid" }`,
			expectedError: "research starlark timeout must be a positive duration",
		},
		{
			name:          "non-positive timeout",
			blocks:        `starlark { timeout = "0s" }`,
			expectedError: "research starlark timeout must be positive",
		},
		{
			name:          "timeout over hard limit",
			blocks:        `starlark { timeout = "31s" }`,
			expectedError: "research starlark timeout must not exceed 30s",
		},
		{
			name:          "source bytes over hard limit",
			blocks:        "starlark { max_source_bytes = 262145 }",
			expectedError: "research starlark max_source_bytes must not exceed 262144",
		},
		{
			name:          "data bytes over hard limit",
			blocks:        "starlark { max_data_bytes = 8388609 }",
			expectedError: "research starlark max_data_bytes must not exceed 8388608",
		},
		{
			name:          "result bytes over hard limit",
			blocks:        "starlark { max_result_bytes = 8388609 }",
			expectedError: "research starlark max_result_bytes must not exceed 8388608",
		},
		{
			name:          "stdout bytes over hard limit",
			blocks:        "starlark { max_stdout_bytes = 65537 }",
			expectedError: "research starlark max_stdout_bytes must not exceed 65536",
		},
		{
			name:          "memory over hard limit",
			blocks:        "starlark { memory_limit = 268435457 }",
			expectedError: "research starlark memory_limit must not exceed 268435456",
		},
		{
			name: "starlark cannot terminate",
			blocks: `tool_use "finish" {
  tool_id   = "r42_starlark"
  terminate = true
}`,
			expectedError: "the builtin starlark tool cannot terminate research",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := parseResearchConfig(t, `
research "static" "subject" {
  model         = "model"
  system_prompt = "prompt"
`+tt.blocks+`
}
`)
			assert.ErrorContains(t, config.RunPlan(), tt.expectedError)
		})
	}
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchBlockPlansUnifiedToolCallQuota(t *testing.T) {
	registerResearchSchemaBlocks()
	config := parseResearchConfig(t, `
fixture_tool "lookup" {}

research "static" "market" {
  model         = "model"
  system_prompt = "prompt"
  tool_ids      = [fixture_tool.lookup.id]
  tool_call_quota = {
    (fixture_tool.lookup.id) = 2
    web_fetch                = 10
  }

  qc {
    criteria = { accuracy = "Check the report." }
    tool_call_quota = {
      web_search = 3
    }
  }
}
`)

	require.NoError(t, config.RunPlan())
	planned := golden.Blocks[*researchspec.ResearchBlock](config)[0].ResearchConfig()
	assert.Equal(t, map[string]int{"tool_fixture_lookup": 2, "web_fetch": 10}, planned.Policy.ToolCallQuota)
	require.NotNil(t, planned.QC)
	assert.Equal(t, map[string]int{"web_search": 3}, planned.QC.ToolCallQuota)
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestStaticResearchBlockPlansUnknownPromptWithMultipleArtifacts(t *testing.T) {
	registerResearchSchemaBlocks()
	config := parseResearchConfig(t, `
fixture_tool "finish" {}

research "static" "source" {
  model             = "model"
  system_prompt     = "source"
  terminate_tool_id = fixture_tool.finish.id
}

research "static" "summary" {
  model             = "model"
  profile           = null
  system_prompt     = "summary"
  prompt            = research.static.source.result
  terminate_tool_id = fixture_tool.finish.id

  starlark {
    description = "Calculate summary values."
    max_steps   = 42
  }

  artifact "report" {
    type = "file"
    path = "${block_wd()}/report.md"
	description = "Report fixture"
  }

  artifact "evidence" {
    type      = "file"
    path      = "${block_wd()}/evidence.json"
	description = "Evidence fixture"
    required  = true
    non_empty = true
  }
}
`)

	require.NoError(t, config.RunPlan())
	blocks := golden.Blocks[*researchspec.ResearchBlock](config)
	require.Len(t, blocks, 2)
	var summary *researchspec.ResearchBlock
	for _, block := range blocks {
		if block.Name() == "summary" {
			summary = block
		}
	}
	require.NotNil(t, summary)
	assert.NotEmpty(t, summary.DeferredTaskExpression())
	value := config.EvalContext().Variables["research"].GetAttr("static").GetAttr("summary")
	assert.Equal(t, "model", value.GetAttr("profile").AsString())
	assert.False(t, value.GetAttr("prompt").IsKnown())
	assert.False(t, value.GetAttr("result").IsKnown())
	starlark := value.GetAttr("starlark")
	require.True(t, starlark.Type().IsTupleType())
	require.Equal(t, 1, starlark.LengthInt())
	assert.Equal(t, "Calculate summary values.", starlark.Index(cty.NumberIntVal(0)).GetAttr("description").AsString())
	assert.True(t, starlark.Index(cty.NumberIntVal(0)).GetAttr("max_steps").RawEquals(cty.NumberIntVal(42)))
	artifacts := value.GetAttr("artifact")
	require.Equal(t, 2, artifacts.LengthInt())
	assert.Equal(t, "report", artifacts.Index(cty.StringVal("report")).GetAttr("name").AsString())
	assert.Equal(t, "evidence", artifacts.Index(cty.StringVal("evidence")).GetAttr("name").AsString())
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestDeferredStaticResearchExposesResultForTerminatingToolUse(t *testing.T) {
	registerResearchSchemaBlocks()
	config := parseResearchConfig(t, `
fixture_tool "finish" {}

research "static" "baseline" {
  model             = "model"
  system_prompt     = "baseline"
  terminate_tool_id = fixture_tool.finish.id
}

research "static" "scope" {
  model         = "model"
  system_prompt = "scope"
  prompt        = research.static.baseline.result

  artifact "sources" {
    type        = "directory"
    path        = "snapshots/sources"
    description = "Scope source material"
  }

  tool_use "finish" {
    tool_id   = fixture_tool.finish.id
    terminate = true
  }
}

research "static" "consumer" {
  model         = "model"
  system_prompt = "consumer"
  prompt        = jsonencode(research.static.scope.artifact)
}
`)

	require.NoError(t, config.RunPlan())
	value := config.EvalContext().Variables["research"].GetAttr("static").GetAttr("scope")
	require.True(t, value.Type().HasAttribute("result"))
	assert.False(t, value.GetAttr("result").IsKnown())
	require.True(t, value.Type().HasAttribute("artifact"))
	assert.True(t, value.GetAttr("artifact").IsKnown())
	toolUses := value.GetAttr("tool_use")
	assert.True(t, toolUses.Type().IsTupleType())
	assert.Equal(t, "finish", toolUses.Index(cty.NumberIntVal(0)).GetAttr("name").AsString())
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestStaticResearchBlockRejectsMultipleQCRetryBlocksWithUnknownPrompt(t *testing.T) {
	registerResearchSchemaBlocks()
	config := parseResearchConfig(t, `
fixture_tool "finish" {}

research "static" "source" {
  model             = "model"
  system_prompt     = "source"
  terminate_tool_id = fixture_tool.finish.id
}

research "static" "summary" {
  model         = "model"
  system_prompt = "summary"
  prompt        = research.static.source.result

  qc {
    criteria = { accuracy = "accurate" }
    retry {}
    retry {}
  }
}
`)

	err := config.RunPlan()

	require.ErrorContains(t, err, "qc supports at most one retry block")
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchBlockRejectsFractionalToolCallQuota(t *testing.T) {
	registerResearchSchemaBlocks()
	config := parseResearchConfig(t, `
fixture_tool "lookup" {}
research "static" "market" {
  model         = "model"
  system_prompt = "prompt"
  tool_ids      = [fixture_tool.lookup.id]
  tool_call_quota = {
    (fixture_tool.lookup.id) = 1.5
  }
}
`)

	err := config.RunPlan()

	require.Error(t, err)
	assert.ErrorContains(t, err, "whole number")
}

func TestResearchBlockReturnsIndependentToolCallQuota(t *testing.T) {
	t.Parallel()

	block := researchspec.ResearchBlock{
		Model:         "model",
		SystemPrompt:  "prompt",
		ToolIDs:       []string{"research_tool"},
		ToolCallQuota: map[string]int{"research_tool": 2},
		QCBlocks: []researchspec.QCBlock{{
			Criteria:      validCriteria(),
			ToolIDs:       []string{"qc_tool"},
			ToolCallQuota: map[string]int{"qc_tool": 3},
		}},
	}
	require.NoError(t, block.ExecuteDuringPlan())

	first := block.ResearchConfig()
	first.Policy.ToolCallQuota["research_tool"] = 20
	require.NotNil(t, first.QC)
	first.QC.ToolCallQuota["qc_tool"] = 30

	second := block.ResearchConfig()
	assert.Equal(t, 2, second.Policy.ToolCallQuota["research_tool"])
	require.NotNil(t, second.QC)
	assert.Equal(t, 3, second.QC.ToolCallQuota["qc_tool"])
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchBlockAcceptsProductionModelProviderReference(t *testing.T) {
	registerResearchSchemaBlocks()
	config := parseResearchConfig(t, `
model_provider "primary" {
  type     = "openai"
  endpoint = "https://models.example.test"
}

research "static" "with_provider" {
  model_provider = model_provider.primary
  model           = "model"
  system_prompt   = "prompt"
}
`)

	require.NoError(t, config.RunPlan())
	planned := golden.Blocks[*researchspec.ResearchBlock](config)[0].ResearchConfig()
	assertReference(t, planned.ModelProvider, "model_provider.primary", "provider")
	ancestors, err := config.GetAncestors("research.static.with_provider")
	require.NoError(t, err)
	assert.Contains(t, ancestors, "model_provider.primary")
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchBlockPlansForEachInstances(t *testing.T) {
	registerResearchSchemaBlocks()
	config := parseResearchConfig(t, `
research "static" "fact" {
  for_each     = {
    arithmetic = "What is 17 plus 25?"
    geography  = "What is the capital of Japan?"
    science    = "At what temperature in Celsius does water freeze?"
  }
  model         = "model"
  system_prompt = "${block_wd()}: ${each.value}"

  artifact "answer" {
    type = "file"
    path = "${block_wd()}/answer.md"
	description = "Answer fixture"
  }
}
`)

	require.NoError(t, config.RunPlan())
	blocks := golden.Blocks[*researchspec.ResearchBlock](config)
	require.Len(t, blocks, 3)

	type plannedResearch struct {
		systemPrompt string
		artifactPath string
	}
	planned := make(map[string]plannedResearch, len(blocks))
	for _, block := range blocks {
		config := block.ResearchConfig()
		require.Len(t, config.Artifacts, 1)
		planned[block.Address()] = plannedResearch{
			systemPrompt: config.SystemPrompt,
			artifactPath: config.Artifacts[0].Path,
		}
	}
	assert.Equal(t, map[string]plannedResearch{
		"research.static.fact[arithmetic]": {
			systemPrompt: "workspace/research.static.fact[arithmetic]: What is 17 plus 25?",
			artifactPath: "workspace/research.static.fact[arithmetic]/answer.md",
		},
		"research.static.fact[geography]": {
			systemPrompt: "workspace/research.static.fact[geography]: What is the capital of Japan?",
			artifactPath: "workspace/research.static.fact[geography]/answer.md",
		},
		"research.static.fact[science]": {
			systemPrompt: "workspace/research.static.fact[science]: At what temperature in Celsius does water freeze?",
			artifactPath: "workspace/research.static.fact[science]/answer.md",
		},
	}, planned)
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchBlockPlansPublicShape(t *testing.T) {
	registerResearchSchemaBlocks()
	config := parseResearchConfig(t, `
model_provider "primary" {
  type     = "openai"
  endpoint = "https://models.example.test"
}
model_provider "quality" {
  type     = "openai"
  endpoint = "https://quality.example.test"
}
fixture_tool "lookup" {}
fixture_tool "finish" {}
fixture_tool "read_only" {}

research "static" "market" {
	model_provider       = model_provider.primary
  model                = "gpt-5.6-sol"
  profile              = "gpt-5.4"
  reasoning_effort     = "max"
  system_prompt        = "Act as a rigorous researcher."
  prompt               = "Research the market."
  timeout              = "2h"
	tool_ids             = [fixture_tool.lookup.id]
	terminate_tool_id    = fixture_tool.finish.id
  allowed_tools        = ["web_search", fixture_tool.finish.id]
  disallowed_tools     = ["ask_user"]
  skill_directories    = ["./skills"]
  skills               = ["source-evaluation"]
  disabled_skills      = ["unsafe-skill"]
  permission           = "approve_all"
  max_protocol_attempts = 7

  retry {
    lifecycle_retries   = 4
    error_message_regex = ["research transient"]
  }

  artifact "report" {
    type      = "file"
    path      = "report.md"
	description = "Report fixture"
    required  = true
    non_empty = true
  }

  qc {
    criteria = {
      accuracy = "Cite every claim."
    }
	model_provider      = model_provider.quality
    model              = "qc-model"
    reasoning_effort   = "high"
	tool_ids            = [fixture_tool.read_only.id]
    allowed_tools      = ["web_search", "r42_qc_verdict"]
    disallowed_tools   = ["bash", "edit", "task", "ask_user"]
    skill_directories  = ["./qc-skills"]
    skills             = ["qc-skill"]
    disabled_skills    = ["qc-disabled"]
    permission         = "approve_all"
    max_qc_rounds      = 3

    retry {
      model_call_retries = 2
    }
  }
}
`)

	require.NoError(t, config.RunPlan())
	blocks := golden.Blocks[*researchspec.ResearchBlock](config)
	require.Len(t, blocks, 1)
	block := blocks[0]
	assert.Equal(t, "market", block.Name())
	assert.Equal(t, "research.static.market", block.Address())
	assert.False(t, block.CanExecutePrePlan())

	planned := block.ResearchConfig()
	assertReference(t, planned.ModelProvider, "model_provider.primary", "provider")
	assert.Equal(t, "gpt-5.6-sol", planned.Model)
	assert.Equal(t, "gpt-5.4", planned.Profile)
	require.NotNil(t, planned.ReasoningEffort)
	assert.Equal(t, "max", *planned.ReasoningEffort)
	assert.Equal(t, "Act as a rigorous researcher.", planned.SystemPrompt)
	require.NotNil(t, planned.Prompt)
	assert.Equal(t, "Research the market.", *planned.Prompt)
	require.NotNil(t, planned.Timeout)
	assert.Equal(t, 2*time.Hour, *planned.Timeout)
	assert.Equal(t, researchspec.PermissionApproveAll, planned.Policy.Permission)
	assert.Equal(t, 7, planned.MaxProtocolAttempts)
	assert.Equal(t, []string{"web_search", "tool_fixture_finish"}, planned.Policy.AllowedTools)
	assert.Equal(t, []string{"ask_user"}, planned.Policy.DisallowedTools)
	assert.Equal(t, []string{"./skills"}, planned.Policy.SkillDirectories)
	assert.Equal(t, []string{"source-evaluation"}, planned.Policy.Skills)
	assert.Equal(t, []string{"unsafe-skill"}, planned.Policy.DisabledSkills)
	assert.Equal(t, []string{"tool_fixture_lookup"}, planned.Policy.ToolIDs)
	require.NotNil(t, planned.TerminateToolID)
	assert.Equal(t, "tool_fixture_finish", *planned.TerminateToolID)
	require.Len(t, planned.Artifacts, 1)
	assert.Equal(t, researchspec.Artifact{
		Name: "report", Type: researchspec.ArtifactTypeFile, Path: "report.md",
		Description: "Report fixture", Required: true, NonEmpty: true,
	}, planned.Artifacts[0])
	require.NotNil(t, planned.QC)
	assertReference(t, planned.QC.ModelProvider, "model_provider.quality", "provider")
	assert.Equal(t, []string{"tool_fixture_read_only"}, planned.QC.ToolIDs)
	assert.Equal(t, 3, planned.QC.MaxRounds)
	assert.Equal(t, []string{"./qc-skills"}, planned.QC.SkillDirectories)
	assert.Equal(t, []string{"qc-skill"}, planned.QC.Skills)
	assert.Equal(t, []string{"qc-disabled"}, planned.QC.DisabledSkills)

	effective, err := planned.EffectiveQC(provider.DefaultRetryPolicy())
	require.NoError(t, err)
	assert.Equal(t, "qc-model", effective.Model)
	assert.Equal(t, 4, effective.Retry.LifecycleRetries)
	assert.Equal(t, 2, effective.Retry.ModelCallRetries)
	assertReference(t, effective.ModelProvider, "model_provider.quality", "provider")
	assert.Equal(t, []string{"tool_fixture_read_only"}, effective.ToolIDs)

	ancestors, err := config.GetAncestors("research.static.market")
	require.NoError(t, err)
	for _, address := range []string{
		"model_provider.primary",
		"model_provider.quality",
		"fixture_tool.lookup",
		"fixture_tool.finish",
		"fixture_tool.read_only",
	} {
		assert.Contains(t, ancestors, address)
	}

	value := cty.ObjectVal(block.Values())
	for _, attribute := range []string{
		"model_provider",
		"model",
		"profile",
		"reasoning_effort",
		"system_prompt",
		"prompt",
		"tool_ids",
		"terminate_tool_id",
		"allowed_tools",
		"disallowed_tools",
		"skill_directories",
		"skills",
		"disabled_skills",
		"permission",
		"max_protocol_attempts",
		"timeout",
		"retry",
		"artifact",
		"qc",
		"result",
	} {
		assert.True(t, value.Type().HasAttribute(attribute), attribute)
	}
	assert.True(t, value.Type().HasAttribute("result"))
	artifacts := value.GetAttr("artifact")
	assert.True(t, artifacts.Type().IsMapType())
	require.Equal(t, 1, artifacts.LengthInt())
	assert.False(t, artifacts.Index(cty.StringVal("report")).GetAttr("path").IsKnown())
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchBlockDefaultsProfileToModel(t *testing.T) {
	registerResearchSchemaBlocks()
	config := parseResearchConfig(t, `
research "static" "market" {
  model         = "wire-model"
  system_prompt = "Research carefully."
}
`)

	require.NoError(t, config.RunPlan())
	block := golden.Blocks[*researchspec.ResearchBlock](config)[0]

	assert.Equal(t, "wire-model", block.ResearchConfig().Profile)
	assert.Equal(t, "wire-model", block.Values()["profile"].AsString())
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchBlockRejectsEmptyProfile(t *testing.T) {
	registerResearchSchemaBlocks()
	config := parseResearchConfig(t, `
research "static" "market" {
  model         = "wire-model"
  profile       = " "
  system_prompt = "Research carefully."
}
`)

	err := config.RunPlan()

	require.ErrorContains(t, err, "research profile must not be empty")
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchBlockExposesEveryNestedBlockAsListOfObjects(t *testing.T) {
	registerResearchSchemaBlocks()
	config := parseResearchConfig(t, `
research "static" "market" {
  model         = "gpt-5.6-sol"
  system_prompt = "Research carefully."

  retry {
    lifecycle_retries = 4
  }

  artifact "report" {
    type = "file"
    path = "report.md"
	description = "Report fixture"
  }

  artifact "evidence" {
    type = "directory"
    path = "evidence"
	description = "Evidence fixture"
  }

  qc {
    criteria = { accuracy = "Cite every claim." }

    retry {
      model_call_retries = 2
    }
  }
}
`)

	require.NoError(t, config.RunPlan())
	value := cty.ObjectVal(golden.Blocks[*researchspec.ResearchBlock](config)[0].Values())
	assert.False(t, value.Type().HasAttribute("artifacts"))

	for _, name := range []string{"retry", "qc"} {
		require.True(t, value.Type().HasAttribute(name), name)
		assert.True(t, value.GetAttr(name).Type().IsListType(), name)
	}

	artifacts := value.GetAttr("artifact")
	assert.True(t, artifacts.Type().IsMapType())
	require.Equal(t, 2, artifacts.LengthInt())
	assert.Equal(t, "report", artifacts.Index(cty.StringVal("report")).GetAttr("name").AsString())
	assert.Equal(t, "evidence", artifacts.Index(cty.StringVal("evidence")).GetAttr("name").AsString())

	qc := value.GetAttr("qc").Index(cty.NumberIntVal(0))
	assert.True(t, qc.Type().IsObjectType())
	require.True(t, qc.Type().HasAttribute("retry"))
	qcRetries := qc.GetAttr("retry")
	assert.True(t, qcRetries.Type().IsListType())
	require.Equal(t, 1, qcRetries.LengthInt())
	assert.True(t, qcRetries.Index(cty.NumberIntVal(0)).Type().IsObjectType())
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchBlockAppliesDefaultsAndOmitsResultWithoutTerminateTool(t *testing.T) {
	registerResearchSchemaBlocks()
	config := parseResearchConfig(t, `
research "static" "minimal" {
  model         = "gpt-5.6-sol"
  system_prompt = "Research carefully."
  disallowed_tools = []

  qc {
    criteria = {
      accuracy = "Be accurate."
    }
  }
}

`)

	require.NoError(t, config.RunPlan())
	block := golden.Blocks[*researchspec.ResearchBlock](config)[0]
	planned := block.ResearchConfig()
	require.NoError(t, corespec.ValidateType(cty.ObjectVal(block.Values()).Type()))
	assert.Nil(t, block.Prompt)
	assert.Nil(t, block.MaxProtocolAttempts)
	assert.Equal(t, researchspec.PermissionApproveAll, planned.Policy.Permission)
	assert.Equal(t, researchspec.DefaultMaxProtocolAttempts, planned.MaxProtocolAttempts)
	assert.NotNil(t, planned.Policy.DisallowedTools)
	assert.Empty(t, planned.Policy.DisallowedTools)
	require.NotNil(t, planned.QC)
	assert.Equal(t, researchspec.DefaultMaxQCRounds, planned.QC.MaxRounds)
	assert.Equal(t, researchspec.DefaultQCDisallowedTools(), planned.QC.DisallowedTools)
	assert.False(t, cty.ObjectVal(block.Values()).Type().HasAttribute("result"))
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchBlockPlannedValuesExposeAbsoluteWorkspacePath(t *testing.T) {
	registerResearchSchemaBlocks()
	config := parseResearchConfig(t, `
research "static" "path" {
  model = "model"
  system_prompt = "prompt"
}
`)

	require.NoError(t, config.RunPlan())
	block := golden.Blocks[*researchspec.ResearchBlock](config)[0]
	path := block.Values()["path"]
	require.True(t, path.IsKnown())
	assert.True(t, filepath.IsAbs(path.AsString()))
	assert.Equal(t, filepath.ToSlash(filepath.Clean(path.AsString())), path.AsString())
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchBlockRejectsStringReferencePlaceholders(t *testing.T) {
	registerResearchSchemaBlocks()
	tests := []struct {
		name          string
		attribute     string
		expectedError string
	}{
		{name: "model provider", attribute: `model_provider = "fixture_provider.primary"`, expectedError: "research model_provider must be a provider reference"},
		{name: "collection model provider", attribute: `collection_model_provider = "fixture_provider.collection"`, expectedError: "research collection_model_provider must be a provider reference"},
		{name: "tool ids", attribute: `tool_ids = [""]`, expectedError: "research tool_ids must not contain empty values"},
		{name: "terminate tool id", attribute: `terminate_tool_id = ""`, expectedError: "research terminate_tool_id must not be empty"},
		{name: "final qc strictness", attribute: `final_qc_strictness = "loose"`, expectedError: "final_qc_strictness must be strict, balanced, or brief"},
		{name: "empty final qc strictness", attribute: `final_qc_strictness = ""`, expectedError: "final_qc_strictness must not be empty"},
		{name: "qc model provider", attribute: "qc {\ncriteria = { accuracy = \"accurate\" }\nmodel_provider = \"fixture_provider.quality\"\n}", expectedError: "qc model_provider must be a provider reference"},
		{name: "qc tool ids", attribute: "qc {\ncriteria = { accuracy = \"accurate\" }\ntool_ids = [\"\"]\n}", expectedError: "qc tool_ids must not contain empty values"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := parseResearchConfig(t, "research \"static\" \"invalid\" {\nmodel = \"model\"\nsystem_prompt = \"prompt\"\n"+tt.attribute+"\n}")
			err := config.RunPlan()
			require.Error(t, err)
			assert.ErrorContains(t, err, tt.expectedError)
		})
	}
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchBlockRejectsCrossCategoryReferences(t *testing.T) {
	registerResearchSchemaBlocks()
	tests := []struct {
		name          string
		attribute     string
		expectedError string
	}{
		{name: "research provider is tool", attribute: "model_provider = fixture_tool.lookup", expectedError: "research model_provider must be a provider reference"},
		{name: "collection provider is tool", attribute: "collection_model_provider = fixture_tool.lookup", expectedError: "research collection_model_provider must be a provider reference"},
		{name: "research tool ids contain provider", attribute: "tool_ids = [model_provider.primary]", expectedError: "string required, but have object"},
		{name: "terminate tool id is provider", attribute: "terminate_tool_id = model_provider.primary", expectedError: "string required, but have object"},
		{name: "qc provider is tool", attribute: "qc {\ncriteria = { accuracy = \"accurate\" }\nmodel_provider = fixture_tool.lookup\n}", expectedError: "qc model_provider must be a provider reference"},
		{name: "qc tool ids contain provider", attribute: "qc {\ncriteria = { accuracy = \"accurate\" }\ntool_ids = [model_provider.primary]\n}", expectedError: "string required, but have object"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := parseResearchConfig(t, `
model_provider "primary" {
  type     = "openai"
  endpoint = "https://models.example.test"
}
fixture_tool "lookup" {}
research "static" "invalid" {
  model         = "model"
  system_prompt = "prompt"
`+tt.attribute+`
}`)
			err := config.RunPlan()
			require.Error(t, err)
			assert.ErrorContains(t, err, tt.expectedError)
		})
	}
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchBlockRejectsCoercedStringFields(t *testing.T) {
	registerResearchSchemaBlocks()
	tests := []struct {
		name          string
		body          string
		expectedError string
	}{
		{
			name:          "required model",
			body:          "model = 42\nsystem_prompt = \"prompt\"",
			expectedError: "research model must be a string",
		},
		{
			name:          "optional prompt",
			body:          "model = \"model\"\nsystem_prompt = \"prompt\"\nprompt = true",
			expectedError: "research prompt must be a string",
		},
		{
			name:          "tool filter list",
			body:          "model = \"model\"\nsystem_prompt = \"prompt\"\nallowed_tools = [1]",
			expectedError: "research allowed_tools must be a collection of strings",
		},
		{
			name:          "protocol attempts number",
			body:          "model = \"model\"\nsystem_prompt = \"prompt\"\nmax_protocol_attempts = \"7\"",
			expectedError: "research max_protocol_attempts must be a number",
		},
		{
			name: "artifact path",
			body: `model = "model"
system_prompt = "prompt"
artifact "report" {
  type = "file"
  path = 42
	description = "Report fixture"
}`,
			expectedError: "artifact path must be a string",
		},
		{
			name: "retry regex list",
			body: `model = "model"
system_prompt = "prompt"
retry { error_message_regex = [1] }`,
			expectedError: "research retry error_message_regex must be a collection of strings",
		},
		{
			name: "retry number",
			body: `model = "model"
system_prompt = "prompt"
retry { lifecycle_retries = "7" }`,
			expectedError: "research retry lifecycle_retries must be a number",
		},
		{
			name: "artifact bool",
			body: `model = "model"
system_prompt = "prompt"
artifact "report" {
  type = "file"
  path = "report.md"
  description = "Report fixture"
  required = "true"
}`,
			expectedError: "artifact required must be a bool",
		},
		{
			name: "qc model",
			body: `model = "model"
system_prompt = "prompt"
qc {
  criteria = { accuracy = "accurate" }
  model = 42
}`,
			expectedError: "qc model must be a string",
		},
		{
			name: "qc rounds number",
			body: `model = "model"
system_prompt = "prompt"
qc {
  criteria = { accuracy = "accurate" }
  max_qc_rounds = "7"
}`,
			expectedError: "qc max_qc_rounds must be a number",
		},
		{
			name: "qc retry number",
			body: `model = "model"
system_prompt = "prompt"
qc {
  criteria = { accuracy = "accurate" }
  retry { interval_seconds = "7" }
}`,
			expectedError: "qc retry interval_seconds must be a number",
		},
		{
			name: "numeric qc criteria",
			body: `model = "model"
system_prompt = "prompt"
qc { criteria = { accuracy = 42 } }`,
			expectedError: "qc criteria must be map of string",
		},
		{
			name: "boolean qc criteria",
			body: `model = "model"
system_prompt = "prompt"
qc { criteria = { accuracy = true } }`,
			expectedError: "qc criteria must be map of string",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := parseResearchConfig(t, "research \"static\" \"invalid\" {\n"+tt.body+"\n}")
			err := config.RunPlan()
			require.Error(t, err)
			assert.ErrorContains(t, err, tt.expectedError)
		})
	}
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchBlockRejectsCoercedFieldsInDynamicBlocks(t *testing.T) {
	registerResearchSchemaBlocks()
	tests := []struct {
		name          string
		dynamicBlock  string
		expectedError string
	}{
		{
			name: "retry",
			dynamicBlock: `dynamic "retry" {
  for_each = [1]
  content { lifecycle_retries = "7" }
}`,
			expectedError: "research retry lifecycle_retries must be a number",
		},
		{
			name: "artifact",
			dynamicBlock: `dynamic "artifact" {
  for_each = [1]
  content {
    labels   = ["report"]
    type     = "file"
    path     = "report.md"
    required = "true"
  }
}`,
			expectedError: "Missing name for artifact",
		},
		{
			name: "qc",
			dynamicBlock: `dynamic "qc" {
  for_each = [1]
  content {
    criteria      = { accuracy = "accurate" }
    max_qc_rounds = "7"
  }
}`,
			expectedError: "qc max_qc_rounds must be a number",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := parseResearchConfig(t, `research "static" "dynamic" {
  model         = "model"
  system_prompt = "prompt"
`+tt.dynamicBlock+`
}`)
			err := config.RunPlan()
			require.Error(t, err)
			assert.ErrorContains(t, err, tt.expectedError)
		})
	}
}

func TestResearchBlockPreservesCriteriaMarks(t *testing.T) {
	t.Parallel()

	block := researchspec.ResearchBlock{
		Model:        "model",
		SystemPrompt: "prompt",
		QCBlocks: []researchspec.QCBlock{{
			Criteria: cty.ObjectVal(map[string]cty.Value{
				"accuracy": cty.StringVal("accurate").Mark("sensitive"),
			}),
		}},
	}
	require.NoError(t, block.ExecuteDuringPlan())
	planned := block.ResearchConfig()
	require.NotNil(t, planned.QC)
	assert.True(t, planned.QC.Criteria.Index(cty.StringVal("accuracy")).HasMark("sensitive"))
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchBlockNormalizesExplicitNullTools(t *testing.T) {
	registerResearchSchemaBlocks()
	config := parseResearchConfig(t, `
research "static" "null_tools" {
  model         = "model"
  system_prompt = "prompt"
  tool_ids      = null

  qc {
    criteria = { accuracy = "accurate" }
    tool_ids = null
  }
}
`)

	require.NoError(t, config.RunPlan())
	planned := golden.Blocks[*researchspec.ResearchBlock](config)[0].ResearchConfig()
	assert.Empty(t, planned.Policy.ToolIDs)
	require.NotNil(t, planned.QC)
	assert.Empty(t, planned.QC.ToolIDs)
}

func TestResearchBlockReturnsIndependentRetryConfig(t *testing.T) {
	t.Parallel()

	block := researchspec.ResearchBlock{
		Model:        "model",
		SystemPrompt: "prompt",
		RetryBlocks: []researchspec.RetryBlock{{
			LifecycleRetries:   intPointer(1),
			ModelCallRetries:   intPointer(2),
			IntervalSeconds:    intPointer(3),
			MaxIntervalSeconds: intPointer(4),
		}},
		QCBlocks: []researchspec.QCBlock{{
			Criteria: validCriteria(),
			RetryBlocks: []researchspec.RetryBlock{{
				LifecycleRetries:   intPointer(5),
				ModelCallRetries:   intPointer(6),
				IntervalSeconds:    intPointer(7),
				MaxIntervalSeconds: intPointer(8),
			}},
		}},
	}
	require.NoError(t, block.ExecuteDuringPlan())

	first := block.ResearchConfig()
	*first.Retry.LifecycleRetries = 11
	*first.Retry.ModelCallRetries = 12
	*first.Retry.Interval = 13 * time.Second
	*first.Retry.MaxInterval = 14 * time.Second
	require.NotNil(t, first.QC)
	*first.QC.Retry.LifecycleRetries = 15
	*first.QC.Retry.ModelCallRetries = 16
	*first.QC.Retry.Interval = 17 * time.Second
	*first.QC.Retry.MaxInterval = 18 * time.Second

	second := block.ResearchConfig()
	assert.Equal(t, 1, *second.Retry.LifecycleRetries)
	assert.Equal(t, 2, *second.Retry.ModelCallRetries)
	assert.Equal(t, 3*time.Second, *second.Retry.Interval)
	assert.Equal(t, 4*time.Second, *second.Retry.MaxInterval)
	require.NotNil(t, second.QC)
	assert.Equal(t, 5, *second.QC.Retry.LifecycleRetries)
	assert.Equal(t, 6, *second.QC.Retry.ModelCallRetries)
	assert.Equal(t, 7*time.Second, *second.QC.Retry.Interval)
	assert.Equal(t, 8*time.Second, *second.QC.Retry.MaxInterval)
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchBlockNativeFieldsPreserveExplicitZeroAndFalse(t *testing.T) {
	registerResearchSchemaBlocks()
	config := parseResearchConfig(t, `
research "static" "explicit_zero" {
  model                 = "gpt-5.6-sol"
  system_prompt         = "Research carefully."
  max_protocol_attempts = 0

  retry {
    lifecycle_retries = 0
  }

  artifact "report" {
    type      = "file"
    path        = "report.md"
    description = "Final research report"
    required  = false
    non_empty = false
  }

  qc {
    criteria = { accuracy = "Be accurate." }
    max_qc_rounds = 0
  }
}
`)

	require.NoError(t, config.RunPlan())
	block := golden.Blocks[*researchspec.ResearchBlock](config)[0]
	planned := block.ResearchConfig()
	require.NotNil(t, block.MaxProtocolAttempts)
	assert.Equal(t, 0, *block.MaxProtocolAttempts)
	require.Len(t, block.ArtifactBlocks, 1)
	assert.False(t, block.ArtifactBlocks[0].Required)
	assert.False(t, block.ArtifactBlocks[0].NonEmpty)
	assert.Equal(t, 0, planned.MaxProtocolAttempts)
	require.NotNil(t, planned.Retry.LifecycleRetries)
	assert.Equal(t, 0, *planned.Retry.LifecycleRetries)
	require.Len(t, planned.Artifacts, 1)
	assert.False(t, planned.Artifacts[0].Required)
	assert.False(t, planned.Artifacts[0].NonEmpty)
	require.NotNil(t, planned.QC)
	assert.Equal(t, 0, planned.QC.MaxRounds)
	effective, err := planned.EffectiveQC(provider.DefaultRetryPolicy())
	require.NoError(t, err)
	assert.Equal(t, 0, effective.MaxRounds)
}

func TestArtifactDescriptionIsRequiredAndPublished(t *testing.T) {
	t.Parallel()

	artifact := researchspec.Artifact{
		Name: "claims", Type: researchspec.ArtifactTypeFile, Path: "claims.json",
		Description: "Normalized claims with evidence references",
	}
	require.NoError(t, artifact.Validate())
	values := researchspec.ArtifactsValue([]researchspec.Artifact{artifact}, nil)
	require.True(t, values.Type().IsMapType())
	claim := values.Index(cty.StringVal("claims"))
	assert.False(t, claim.GetAttr("id").IsKnown())
	assert.Equal(t, artifact.Description, claim.GetAttr("description").AsString())
	withID := researchspec.ArtifactsValueWithIDs(
		[]researchspec.Artifact{artifact}, nil, map[string]string{"claims": "artifact-1"},
	)
	assert.Equal(t, "artifact-1", withID.Index(cty.StringVal("claims")).GetAttr("id").AsString())

	artifact.Description = " "
	require.ErrorContains(t, artifact.Validate(), "description is required")
}

func TestArtifactValuesExposeFileAndDirectoryTypes(t *testing.T) {
	t.Parallel()

	artifacts := researchspec.ArtifactsValue([]researchspec.Artifact{{
		Name: "claims", Type: researchspec.ArtifactTypeFile, Path: "claims.json", Description: "Validated claims",
	}}, nil)
	directories := researchspec.ArtifactsValue([]researchspec.Artifact{{
		Name: "sources", Type: researchspec.ArtifactTypeDirectory, Path: "sources", Description: "Primary source",
	}}, nil)

	assert.True(t, artifacts.Type().Equals(directories.Type()))
	directory := directories.Index(cty.StringVal("sources"))
	assert.Equal(t, "artifact", directory.GetAttr("kind").AsString())
	assert.Equal(t, "directory", directory.GetAttr("type").AsString())
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchBlockPlansToolUseFieldOwnership(t *testing.T) {
	registerResearchSchemaBlocks()
	config := parseResearchConfig(t, `
fixture_tool "finish" {}
research "static" "owned" {
  model         = "test-model"
  system_prompt = "Research."

  tool_use "submit" {
    tool_id   = fixture_tool.finish.id
    terminate = true
    input = {
      workspace = block_wd()
    }
    input_from_agent = {
      claims = {
        desc = "Upstream claims"
        sources = [{
          id          = "artifact-upstream"
          name        = "claims"
          kind        = "artifact"
          type        = "file"
          path        = "claims.json"
          description = "Upstream claims"
          required    = true
          non_empty   = true
        }]
      }
    }
  }
}

	`)

	require.NoError(t, config.RunPlan())
	block := golden.Blocks[*researchspec.ResearchBlock](config)[0]
	planned := block.ResearchConfig()
	require.Len(t, planned.ToolUses, 1)
	assert.Equal(t, "submit", planned.ToolUses[0].Name)
	assert.Equal(t, "tool_fixture_finish", planned.ToolUses[0].ToolID)
	assert.True(t, planned.ToolUses[0].Terminate)
	assert.Equal(t, []string{"tool_fixture_finish"}, planned.Policy.ToolIDs)
	require.NotNil(t, planned.TerminateToolID)
	assert.Equal(t, "tool_fixture_finish", *planned.TerminateToolID)
	assert.True(t, planned.ToolUses[0].Input.Type().HasAttribute("workspace"))
	assert.True(t, planned.ToolUses[0].InputFromAgent.Type().HasAttribute("claims"))
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchToolUseValidationPreservesExpressionAndChecksInput(t *testing.T) {
	registerResearchSchemaBlocks()
	config := parseResearchConfig(t, `
fixture_tool "finish" {}
research "static" "fixture" {
  model = "test"
  system_prompt = "system"
  tool_use "finish" {
    tool_id = fixture_tool.finish.id
    terminate = true
    input_from_agent = { claims = { desc = "Claims", sources = [] } }
    validation {
      condition = length(input.claims) > 0
      error_message = "at least one claim is required"
    }
  }
}
`)

	require.NoError(t, config.RunPlan())
	planned := golden.Blocks[*researchspec.ResearchBlock](config)
	require.Len(t, planned, 1)
	require.Len(t, planned[0].ResearchConfig().ToolUses, 1)
	validations := planned[0].ResearchConfig().ToolUses[0].Validations
	require.Len(t, validations, 1)
	assert.Equal(t, "length(input.claims) > 0", validations[0].Expression)
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchToolUseValidationRejectsUndeclaredRoot(t *testing.T) {
	registerResearchSchemaBlocks()
	config := parseResearchConfig(t, `
fixture_tool "finish" {}
research "static" "fixture" {
  model = "test"
  system_prompt = "system"
  tool_use "finish" {
    tool_id = fixture_tool.finish.id
    terminate = true
    input_from_agent = { claims = { desc = "Claims", sources = [] } }
    validation {
      condition = output.ok
      error_message = "must be valid"
    }
  }
}
`)

	assert.ErrorContains(t, config.RunPlan(), "condition may only reference input")
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchBlockRejectsMixedLegacyAndToolUseSyntax(t *testing.T) {
	registerResearchSchemaBlocks()
	config := parseResearchConfig(t, `
fixture_tool "finish" {}
research "static" "mixed" {
  model             = "test-model"
  system_prompt     = "Research."
  tool_ids          = [fixture_tool.finish.id]
  terminate_tool_id = fixture_tool.finish.id
  tool_use "submit" {
    tool_id   = fixture_tool.finish.id
    terminate = true
    input_from_agent = { value = { desc = "Value", sources = [] } }
  }
}
`)

	err := config.RunPlan()
	require.Error(t, err)
	assert.ErrorContains(t, err, "tool_use cannot be combined with tool_ids or terminate_tool_id")
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchBlockRejectsMultipleNestedBlocks(t *testing.T) {
	registerResearchSchemaBlocks()
	tests := []struct {
		name          string
		nested        string
		expectedError string
	}{
		{name: "two qc blocks", nested: "qc { criteria = { a = \"a\" } }\nqc { criteria = { b = \"b\" } }", expectedError: "research must have at most one qc block"},
		{name: "two retry blocks", nested: "retry {}\nretry {}", expectedError: "research must have at most one retry block"},
		{name: "two collection qc blocks", nested: "collection_qc {}\ncollection_qc {}", expectedError: "research must have at most one collection_qc block"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := parseResearchConfig(t, "research \"static\" \"invalid\" {\nmodel = \"model\"\nsystem_prompt = \"prompt\"\n"+tt.nested+"\n}")
			err := config.RunPlan()
			require.Error(t, err)
			assert.ErrorContains(t, err, tt.expectedError)
		})
	}
}

func TestResearchBlockRejectsInvalidAttributeValues(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		mutate        func(*researchspec.ResearchBlock)
		expectedError string
	}{
		{
			name: "permission must be supported",
			mutate: func(block *researchspec.ResearchBlock) {
				block.Permission = permissionPointer(researchspec.Permission("prompt"))
			},
			expectedError: "research: permission must be approve_all",
		},
		{
			name: "timeout must parse",
			mutate: func(block *researchspec.ResearchBlock) {
				block.Timeout = stringPointer("later")
			},
			expectedError: "timeout must be a go duration",
		},
		{
			name: "retry interval must fit duration",
			mutate: func(block *researchspec.ResearchBlock) {
				block.RetryBlocks = []researchspec.RetryBlock{{IntervalSeconds: intPointer(math.MaxInt64/int(time.Second) + 1)}}
			},
			expectedError: "interval_seconds is too large",
		},
		{
			name: "retry max interval must fit duration",
			mutate: func(block *researchspec.ResearchBlock) {
				block.RetryBlocks = []researchspec.RetryBlock{{MaxIntervalSeconds: intPointer(math.MaxInt64/int(time.Second) + 1)}}
			},
			expectedError: "max_interval_seconds is too large",
		},
		{
			name: "retry negative interval must fit duration",
			mutate: func(block *researchspec.ResearchBlock) {
				block.RetryBlocks = []researchspec.RetryBlock{{
					IntervalSeconds: intPointer(math.MinInt64/int(time.Second) - 1),
				}}
			},
			expectedError: "interval_seconds is too large",
		},
		{
			name: "qc criteria must convert",
			mutate: func(block *researchspec.ResearchBlock) {
				block.QCBlocks = []researchspec.QCBlock{{Criteria: cty.EmptyTupleVal}}
			},
			expectedError: "qc criteria must be map of string",
		},
		{
			name: "qc retry block is singular",
			mutate: func(block *researchspec.ResearchBlock) {
				block.QCBlocks = []researchspec.QCBlock{{Criteria: validCriteria(), RetryBlocks: []researchspec.RetryBlock{{}, {}}}}
			},
			expectedError: "qc must have at most one retry block",
		},
		{
			name: "qc retry must be valid",
			mutate: func(block *researchspec.ResearchBlock) {
				block.QCBlocks = []researchspec.QCBlock{{Criteria: validCriteria(), RetryBlocks: []researchspec.RetryBlock{{ModelCallRetries: intPointer(-1)}}}}
			},
			expectedError: "qc retry: model call retries must not be negative",
		},
		{
			name: "qc retry max interval must fit duration",
			mutate: func(block *researchspec.ResearchBlock) {
				block.QCBlocks = []researchspec.QCBlock{{
					Criteria: validCriteria(),
					RetryBlocks: []researchspec.RetryBlock{{
						MaxIntervalSeconds: intPointer(math.MaxInt64/int(time.Second) + 1),
					}},
				}}
			},
			expectedError: "max_interval_seconds is too large",
		},
		{
			name: "qc retry negative max interval must fit duration",
			mutate: func(block *researchspec.ResearchBlock) {
				block.QCBlocks = []researchspec.QCBlock{{
					Criteria: validCriteria(),
					RetryBlocks: []researchspec.RetryBlock{{
						MaxIntervalSeconds: intPointer(math.MinInt64/int(time.Second) - 1),
					}},
				}}
			},
			expectedError: "max_interval_seconds is too large",
		},
		{
			name: "collection qc criteria must convert",
			mutate: func(block *researchspec.ResearchBlock) {
				block.CollectionQCBlocks = []researchspec.CollectionQCBlock{{Criteria: cty.EmptyTupleVal}}
			},
			expectedError: "collection qc criteria must be map of string",
		},
		{
			name: "collection qc retry block is singular",
			mutate: func(block *researchspec.ResearchBlock) {
				block.CollectionQCBlocks = []researchspec.CollectionQCBlock{{RetryBlocks: []researchspec.RetryBlock{{}, {}}}}
			},
			expectedError: "collection qc must have at most one retry block",
		},
		{
			name: "collection qc retry must be valid",
			mutate: func(block *researchspec.ResearchBlock) {
				block.CollectionQCBlocks = []researchspec.CollectionQCBlock{{
					RetryBlocks: []researchspec.RetryBlock{{ModelCallRetries: intPointer(-1)}},
				}}
			},
			expectedError: "collection qc retry: model call retries must not be negative",
		},
		{
			name: "complete retry override",
			mutate: func(block *researchspec.ResearchBlock) {
				block.RetryBlocks = []researchspec.RetryBlock{{
					LifecycleRetries: intPointer(1), ModelCallRetries: intPointer(2),
					IntervalSeconds: intPointer(3), MaxIntervalSeconds: intPointer(4),
				}}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			block := &researchspec.ResearchBlock{Model: "model", SystemPrompt: "prompt"}
			tt.mutate(block)
			err := block.ExecuteDuringPlan()
			if tt.expectedError == "" {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.ErrorContains(t, err, tt.expectedError)
		})
	}
}

func intPointer(value int) *int { return &value }

func validCriteria() cty.Value {
	return cty.MapVal(map[string]cty.Value{"accuracy": cty.StringVal("be accurate")})
}

func parseResearchConfig(t *testing.T, source string) *researchTestConfig {
	t.Helper()

	syntaxFile, diagnostics := hclsyntax.ParseConfig([]byte(source), "research.r42", hcl.InitialPos)
	require.False(t, diagnostics.HasErrors(), diagnostics.Error())
	writeFile, diagnostics := hclwrite.ParseConfig([]byte(source), "research.r42", hcl.InitialPos)
	require.False(t, diagnostics.HasErrors(), diagnostics.Error())
	body, ok := syntaxFile.Body.(*hclsyntax.Body)
	require.True(t, ok)

	config := &researchTestConfig{BaseConfig: golden.NewBasicConfig("", "r42", "r42", nil, nil, nil)}
	err := golden.InitConfig(config, golden.AsHclBlocks(body.Blocks, writeFile.Body().Blocks()))
	require.NoError(t, err)
	return config
}

var registerResearchV2Blocks sync.Once

func registerResearchV2SchemaBlocks() {
	registerResearchSchemaBlocks()
	registerResearchV2Blocks.Do(func() {
		golden.RegisterBlock(new(sandboxpkg.SandboxBlock))
		golden.RegisterBlock(new(harnesspkg.HarnessBlock))
	})
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchBlockV2ReferenceKindValidation(t *testing.T) {
	registerResearchV2SchemaBlocks()
	tests := []struct {
		name          string
		source        string
		expectedError string
	}{
		{
			name: "sandbox accepts sandbox reference",
			source: `
sandbox "docker" {
  runtime = "docker"
  image   = "alpine:3"
}
research "static" "ok" {
  model         = "model"
  system_prompt = "Research carefully."
  sandbox       = sandbox.docker
}
`,
		},
		{
			name: "harness accepts harness reference",
			source: `
harness "copilot" {}
research "static" "ok" {
  model         = "model"
  system_prompt = "Research carefully."
  harness       = harness.copilot
}
`,
		},
		{
			name: "sandbox rejects provider reference",
			source: `
model_provider "primary" {
  type     = "openai"
  endpoint = "https://primary.example.test"
}
research "static" "bad" {
  model         = "model"
  system_prompt = "Research carefully."
  sandbox       = model_provider.primary
}
`,
			expectedError: "research sandbox must be a sandbox reference",
		},
		{
			name: "harness rejects provider reference",
			source: `
model_provider "primary" {
  type     = "openai"
  endpoint = "https://primary.example.test"
}
research "static" "bad" {
  model         = "model"
  system_prompt = "Research carefully."
  harness       = model_provider.primary
}
`,
			expectedError: "research harness must be a harness reference",
		},
		{
			name: "sandbox rejects non-reference string",
			source: `
research "static" "bad" {
  model         = "model"
  system_prompt = "Research carefully."
  sandbox       = "not-a-ref"
}
`,
			expectedError: "research sandbox must be a sandbox reference",
		},
		{
			name: "harness rejects non-reference string",
			source: `
research "static" "bad" {
  model         = "model"
  system_prompt = "Research carefully."
  harness       = "not-a-ref"
}
`,
			expectedError: "research harness must be a harness reference",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := parseResearchConfig(t, tt.source)
			err := config.RunPlan()
			if tt.expectedError != "" {
				require.Error(t, err)
				assert.ErrorContains(t, err, tt.expectedError)
				return
			}
			require.NoError(t, err)
			block := golden.Blocks[*researchspec.ResearchBlock](config)[0]
			planned := block.ResearchConfig()
			values := cty.ObjectVal(block.Values())
			if tt.name == "sandbox accepts sandbox reference" {
				assert.Equal(t, configpkg.RefAddress, planned.SandboxRef.State)
				assert.Equal(t, "sandbox.docker", planned.SandboxRef.Address)
				require.True(t, values.Type().HasAttribute("sandbox"))
				assertReference(t, values.GetAttr("sandbox"), "sandbox.docker", "sandbox")
				return
			}
			assert.Equal(t, configpkg.RefAddress, planned.HarnessRef.State)
			assert.Equal(t, "harness.copilot", planned.HarnessRef.Address)
			require.True(t, values.Type().HasAttribute("harness"))
			assertReference(t, values.GetAttr("harness"), "harness.copilot", "harness")
		})
	}
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchBlockCollectionBlockValidation(t *testing.T) {
	registerResearchV2SchemaBlocks()
	base := func(body string) string {
		return `
model_provider "collection" {
  type     = "openai"
  endpoint = "https://collection.example.test"
}
` + body
	}

	t.Run("collection block plans and exports values", func(t *testing.T) {
		config := parseResearchConfig(t, base(`
research "static" "market" {
  model         = "model"
  system_prompt = "Research carefully."
  collection {
    model_provider = model_provider.collection
    model          = "collection-model"
  }
}
`))
		require.NoError(t, config.RunPlan())
		block := golden.Blocks[*researchspec.ResearchBlock](config)[0]
		planned := block.ResearchConfig()
		require.NotNil(t, planned.Collection)
		assert.Equal(t, configpkg.RefAddress, planned.Collection.ModelProviderRef.State)
		assert.Equal(t, "model_provider.collection", planned.Collection.ModelProviderRef.Address)
		require.NotNil(t, planned.Collection.Model)
		assert.Equal(t, "collection-model", *planned.Collection.Model)

		effective, err := planned.EffectiveCollection(provider.DefaultRetryPolicy())
		require.NoError(t, err)
		assert.Equal(t, "model_provider.collection", effective.ModelProviderAddr)
		assert.Equal(t, "collection-model", effective.Model)
		assert.Equal(t, "collection-model", effective.Profile)

		collectionValue := cty.ObjectVal(block.Values()).GetAttr("collection")
		require.True(t, collectionValue.Type().IsListType())
		require.Equal(t, 1, collectionValue.LengthInt())
		entry := collectionValue.Index(cty.NumberIntVal(0))
		assertReference(t, entry.GetAttr("model_provider"), "model_provider.collection", "provider")
		assert.Equal(t, "collection-model", entry.GetAttr("model").AsString())
	})

	t.Run("collection model_provider conflicts with flat collection_model_provider", func(t *testing.T) {
		for _, flat := range []string{
			"collection_model_provider = model_provider.collection",
			"collection_model_provider = null",
		} {
			config := parseResearchConfig(t, base(`
research "static" "market" {
  model                      = "model"
  system_prompt              = "Research carefully."
  `+flat+`
  collection {
    model_provider = model_provider.collection
  }
}
`))
			err := config.RunPlan()
			require.Error(t, err)
			assert.ErrorContains(t, err, "collection model_provider cannot be combined with collection_model_provider")
		}
	})

	t.Run("research_only rejects collection block", func(t *testing.T) {
		config := parseResearchConfig(t, base(`
research "static" "juror" {
  phase_mode    = "research_only"
  model         = "model"
  system_prompt = "Review frozen data."
  collection {}
}
`))
		err := config.RunPlan()
		require.Error(t, err)
		assert.ErrorContains(t, err, "research_only forbids collection")
	})

	t.Run("collection_only accepts collection block", func(t *testing.T) {
		config := parseResearchConfig(t, base(`
fixture_tool "submit" {}
research "static" "builder" {
  phase_mode    = "collection_only"
  model         = "model"
  system_prompt = "Collect and calculate."
  collection {
    model = "collection-model"
  }
  tool_use "submit" {
    tool_id   = fixture_tool.submit.id
    terminate = true
  }
}
`))
		require.NoError(t, config.RunPlan())
		planned := golden.Blocks[*researchspec.ResearchBlock](config)[0].ResearchConfig()
		require.NotNil(t, planned.Collection)
		require.NotNil(t, planned.Collection.Model)
		assert.Equal(t, "collection-model", *planned.Collection.Model)
	})

	t.Run("collection model must be a string", func(t *testing.T) {
		config := parseResearchConfig(t, base(`
research "static" "market" {
  model         = "model"
  system_prompt = "Research carefully."
  collection {
    model = 123
  }
}
`))
		err := config.RunPlan()
		require.Error(t, err)
		assert.ErrorContains(t, err, "collection model must be a string")
	})

	t.Run("two collection blocks are rejected", func(t *testing.T) {
		config := parseResearchConfig(t, base(`
research "static" "market" {
  model         = "model"
  system_prompt = "Research carefully."
  collection {}
  collection {}
}
`))
		err := config.RunPlan()
		require.Error(t, err)
		assert.ErrorContains(t, err, "research must have at most one collection block")
	})

	t.Run("sub-blocks reject sandbox attribute", func(t *testing.T) {
		tests := []string{
			"collection {\n sandbox = model_provider.collection\n}",
			"collection_qc {\n sandbox = model_provider.collection\n}",
			"qc {\n criteria = { accuracy = \"be accurate\" }\n sandbox = model_provider.collection\n}",
		}
		for _, nested := range tests {
			config := parseResearchConfig(t, base(`
research "static" "market" {
  model         = "model"
  system_prompt = "Research carefully."
  `+nested+`
}
`))
			err := config.RunPlan()
			require.Error(t, err)
			assert.ErrorContains(t, err, "sandbox")
		}
	})
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchBlockTriStateModelProviderInheritance(t *testing.T) {
	registerResearchV2SchemaBlocks()

	t.Run("omitted qc model_provider inherits research provider", func(t *testing.T) {
		config := parseResearchConfig(t, `
model_provider "primary" {
  type     = "openai"
  endpoint = "https://primary.example.test"
}
research "static" "market" {
  model_provider = model_provider.primary
  model          = "model"
  system_prompt  = "Research carefully."
  qc {
    criteria = { accuracy = "be accurate" }
  }
}
`)
		require.NoError(t, config.RunPlan())
		planned := golden.Blocks[*researchspec.ResearchBlock](config)[0].ResearchConfig()
		assert.Equal(t, configpkg.RefAddress, planned.ModelProviderRef.State)
		assert.Equal(t, "model_provider.primary", planned.ModelProviderRef.Address)
		assert.Equal(t, configpkg.RefUnset, planned.QC.ModelProviderRef.State)

		effective, err := planned.EffectiveQC(provider.DefaultRetryPolicy())
		require.NoError(t, err)
		assert.Equal(t, "model_provider.primary", effective.ModelProviderAddr)
		assertReference(t, effective.ModelProvider, "model_provider.primary", "provider")
	})

	t.Run("explicit null qc model_provider clears inheritance", func(t *testing.T) {
		config := parseResearchConfig(t, `
model_provider "primary" {
  type     = "openai"
  endpoint = "https://primary.example.test"
}
research "static" "market" {
  model_provider = model_provider.primary
  model          = "model"
  system_prompt  = "Research carefully."
  qc {
    criteria       = { accuracy = "be accurate" }
    model_provider = null
  }
}
`)
		require.NoError(t, config.RunPlan())
		planned := golden.Blocks[*researchspec.ResearchBlock](config)[0].ResearchConfig()
		assert.Equal(t, configpkg.RefExplicitNull, planned.QC.ModelProviderRef.State)

		effective, err := planned.EffectiveQC(provider.DefaultRetryPolicy())
		require.NoError(t, err)
		assert.Empty(t, effective.ModelProviderAddr)
		assertNoProviderReference(t, effective.ModelProvider)
	})

	t.Run("explicit null collection and collection_qc model_provider clears inheritance", func(t *testing.T) {
		config := parseResearchConfig(t, `
model_provider "primary" {
  type     = "openai"
  endpoint = "https://primary.example.test"
}
research "static" "market" {
  model_provider = model_provider.primary
  model          = "model"
  system_prompt  = "Research carefully."
  collection {
    model_provider = null
  }
  collection_qc {
    model_provider = null
  }
}
`)
		require.NoError(t, config.RunPlan())
		planned := golden.Blocks[*researchspec.ResearchBlock](config)[0].ResearchConfig()
		require.NotNil(t, planned.Collection)
		assert.Equal(t, configpkg.RefExplicitNull, planned.Collection.ModelProviderRef.State)
		assert.Equal(t, configpkg.RefExplicitNull, planned.CollectionQC.ModelProviderRef.State)

		collection, err := planned.EffectiveCollection(provider.DefaultRetryPolicy())
		require.NoError(t, err)
		assert.Empty(t, collection.ModelProviderAddr)
		assertNoProviderReference(t, collection.ModelProvider)

		collectionQC, err := planned.EffectiveCollectionQC(provider.DefaultRetryPolicy())
		require.NoError(t, err)
		assert.Empty(t, collectionQC.ModelProviderAddr)
		assertNoProviderReference(t, collectionQC.ModelProvider)
	})

	t.Run("explicit null research model_provider does not inherit", func(t *testing.T) {
		config := parseResearchConfig(t, `
model_provider "primary" {
  type     = "openai"
  endpoint = "https://primary.example.test"
}
research "static" "market" {
  model_provider = null
  model          = "model"
  system_prompt  = "Research carefully."
  qc {
    criteria = { accuracy = "be accurate" }
  }
}
`)
		require.NoError(t, config.RunPlan())
		planned := golden.Blocks[*researchspec.ResearchBlock](config)[0].ResearchConfig()
		assert.Equal(t, configpkg.RefExplicitNull, planned.ModelProviderRef.State)

		effective, err := planned.EffectiveQC(provider.DefaultRetryPolicy())
		require.NoError(t, err)
		assert.Empty(t, effective.ModelProviderAddr)
		assertNoProviderReference(t, effective.ModelProvider)
	})
}

func assertNoProviderReference(t *testing.T, value cty.Value) {
	t.Helper()
	if value == cty.NilVal || value.Type().Equals(cty.NilType) {
		return
	}
	assert.True(t, value.IsNull(), "expected no model_provider reference, got %#v", value)
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchBlockV2ValuesExport(t *testing.T) {
	registerResearchV2SchemaBlocks()
	config := parseResearchConfig(t, `
sandbox "docker" {
  runtime = "docker"
  image   = "alpine:3"
}
harness "copilot" {}
model_provider "collection" {
  type     = "openai"
  endpoint = "https://collection.example.test"
}
research "static" "market" {
  model         = "model"
  system_prompt = "Research carefully."
  sandbox       = sandbox.docker
  harness       = harness.copilot
  collection {
    harness        = harness.copilot
    model_provider = model_provider.collection
    model          = "collection-model"
  }
  collection_qc {
    harness = harness.copilot
  }
  qc {
    criteria = { accuracy = "be accurate" }
    harness  = harness.copilot
  }
}
`)
	require.NoError(t, config.RunPlan())
	values := cty.ObjectVal(golden.Blocks[*researchspec.ResearchBlock](config)[0].Values())

	require.True(t, values.Type().HasAttribute("sandbox"))
	require.True(t, values.Type().HasAttribute("harness"))
	require.True(t, values.Type().HasAttribute("collection"))
	assertReference(t, values.GetAttr("sandbox"), "sandbox.docker", "sandbox")
	assertReference(t, values.GetAttr("harness"), "harness.copilot", "harness")

	collection := values.GetAttr("collection")
	require.True(t, collection.Type().IsListType())
	require.Equal(t, 1, collection.LengthInt())
	entry := collection.Index(cty.NumberIntVal(0))
	assertReference(t, entry.GetAttr("harness"), "harness.copilot", "harness")
	assertReference(t, entry.GetAttr("model_provider"), "model_provider.collection", "provider")
	assert.Equal(t, "collection-model", entry.GetAttr("model").AsString())

	qc := values.GetAttr("qc").Index(cty.NumberIntVal(0))
	assertReference(t, qc.GetAttr("harness"), "harness.copilot", "harness")
	collectionQC := values.GetAttr("collection_qc").Index(cty.NumberIntVal(0))
	assertReference(t, collectionQC.GetAttr("harness"), "harness.copilot", "harness")
}

func TestDynamicTaskV2AttributesAndTriState(t *testing.T) {
	t.Parallel()

	sandboxRef := referenceValue("sandbox.docker", "sandbox")
	harnessRef := referenceValue("harness.copilot", "harness")
	researchProvider := referenceValue("model_provider.research", "provider")
	collectionProvider := referenceValue("model_provider.collection", "provider")
	qcProvider := referenceValue("model_provider.qc", "provider")

	task := cty.ObjectVal(map[string]cty.Value{
		"model":          cty.StringVal("wire-model"),
		"system_prompt":  cty.StringVal("Research carefully."),
		"model_provider": researchProvider,
		"sandbox":        sandboxRef,
		"harness":        harnessRef,
		"collection": cty.ObjectVal(map[string]cty.Value{
			"harness":        harnessRef,
			"model_provider": collectionProvider,
			"model":          cty.StringVal("collection-model"),
		}),
		"collection_qc": cty.ObjectVal(map[string]cty.Value{
			"harness":        harnessRef,
			"model_provider": cty.NullVal(cty.DynamicPseudoType),
		}),
		"qc": cty.ObjectVal(map[string]cty.Value{
			"criteria":       cty.ObjectVal(map[string]cty.Value{"accuracy": cty.StringVal("be accurate")}),
			"harness":        harnessRef,
			"model_provider": cty.NullVal(cty.DynamicPseudoType),
		}),
		"artifact": cty.EmptyObjectVal,
		"retry":    cty.NullVal(cty.DynamicPseudoType),
	})

	config, err := researchspec.DecodeDynamicTask(task)
	require.NoError(t, err)
	assert.Equal(t, configpkg.RefAddress, config.SandboxRef.State)
	assert.Equal(t, "sandbox.docker", config.SandboxRef.Address)
	assert.Equal(t, configpkg.RefAddress, config.HarnessRef.State)
	assert.Equal(t, "harness.copilot", config.HarnessRef.Address)
	assert.Equal(t, configpkg.RefAddress, config.ModelProviderRef.State)
	assert.Equal(t, "model_provider.research", config.ModelProviderRef.Address)

	require.NotNil(t, config.Collection)
	assert.Equal(t, configpkg.RefAddress, config.Collection.HarnessRef.State)
	assert.Equal(t, "harness.copilot", config.Collection.HarnessRef.Address)
	assert.Equal(t, configpkg.RefAddress, config.Collection.ModelProviderRef.State)
	assert.Equal(t, "model_provider.collection", config.Collection.ModelProviderRef.Address)
	require.NotNil(t, config.Collection.Model)
	assert.Equal(t, "collection-model", *config.Collection.Model)

	require.NotNil(t, config.CollectionQC)
	assert.Equal(t, configpkg.RefAddress, config.CollectionQC.HarnessRef.State)
	assert.Equal(t, configpkg.RefExplicitNull, config.CollectionQC.ModelProviderRef.State)

	require.NotNil(t, config.QC)
	assert.Equal(t, configpkg.RefAddress, config.QC.HarnessRef.State)
	assert.Equal(t, configpkg.RefExplicitNull, config.QC.ModelProviderRef.State)
	assert.Equal(t, qcProvider.Type().AttributeTypes()["address"], cty.String)

	effectiveQC, err := config.EffectiveQC(provider.DefaultRetryPolicy())
	require.NoError(t, err)
	assert.Equal(t, "harness.copilot", effectiveQC.HarnessAddr)
	assert.Empty(t, effectiveQC.ModelProviderAddr)
	assertNoProviderReference(t, effectiveQC.ModelProvider)

	effectiveCollection, err := config.EffectiveCollection(provider.DefaultRetryPolicy())
	require.NoError(t, err)
	assert.Equal(t, "harness.copilot", effectiveCollection.HarnessAddr)
	assert.Equal(t, "model_provider.collection", effectiveCollection.ModelProviderAddr)
	assert.Equal(t, "collection-model", effectiveCollection.Model)

	planned, err := researchspec.PlanDynamicTasks(cty.TupleVal([]cty.Value{task}))
	require.NoError(t, err)
	plannedTask := planned.Index(cty.NumberIntVal(0))
	require.True(t, plannedTask.Type().HasAttribute("sandbox"))
	require.True(t, plannedTask.Type().HasAttribute("harness"))
	require.True(t, plannedTask.Type().HasAttribute("collection"))
	assertReference(t, plannedTask.GetAttr("sandbox"), "sandbox.docker", "sandbox")
	assertReference(t, plannedTask.GetAttr("harness"), "harness.copilot", "harness")
	assertReference(t, plannedTask.GetAttr("collection").GetAttr("model_provider"), "model_provider.collection", "provider")
}

func TestDynamicTaskTriStateUnsetInheritsResearchProvider(t *testing.T) {
	t.Parallel()

	researchProvider := referenceValue("model_provider.research", "provider")
	task := cty.ObjectVal(map[string]cty.Value{
		"model":          cty.StringVal("wire-model"),
		"system_prompt":  cty.StringVal("Research carefully."),
		"model_provider": researchProvider,
		"qc": cty.ObjectVal(map[string]cty.Value{
			"criteria": cty.ObjectVal(map[string]cty.Value{"accuracy": cty.StringVal("be accurate")}),
		}),
		"artifact": cty.EmptyObjectVal,
		"retry":    cty.NullVal(cty.DynamicPseudoType),
	})

	config, err := researchspec.DecodeDynamicTask(task)
	require.NoError(t, err)
	require.NotNil(t, config.QC)
	assert.Equal(t, configpkg.RefUnset, config.QC.ModelProviderRef.State)

	effective, err := config.EffectiveQC(provider.DefaultRetryPolicy())
	require.NoError(t, err)
	assert.Equal(t, "model_provider.research", effective.ModelProviderAddr)
	assertReference(t, effective.ModelProvider, "model_provider.research", "provider")
}

func TestDynamicTaskRejectsSubBlockUnknownAndSandboxAttributes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		task          cty.Value
		expectedError string
	}{
		{
			name: "qc rejects sandbox",
			task: cty.ObjectVal(map[string]cty.Value{
				"model":         cty.StringVal("wire-model"),
				"system_prompt": cty.StringVal("Research carefully."),
				"qc": cty.ObjectVal(map[string]cty.Value{
					"criteria": cty.ObjectVal(map[string]cty.Value{"accuracy": cty.StringVal("be accurate")}),
					"sandbox":  referenceValue("sandbox.docker", "sandbox"),
				}),
				"artifact": cty.EmptyObjectVal,
				"retry":    cty.NullVal(cty.DynamicPseudoType),
			}),
			expectedError: `qc contains unsupported attribute "sandbox"`,
		},
		{
			name: "collection_qc rejects sandbox",
			task: cty.ObjectVal(map[string]cty.Value{
				"model":         cty.StringVal("wire-model"),
				"system_prompt": cty.StringVal("Research carefully."),
				"collection_qc": cty.ObjectVal(map[string]cty.Value{
					"sandbox": referenceValue("sandbox.docker", "sandbox"),
				}),
				"artifact": cty.EmptyObjectVal,
				"retry":    cty.NullVal(cty.DynamicPseudoType),
			}),
			expectedError: `collection_qc contains unsupported attribute "sandbox"`,
		},
		{
			name: "collection rejects unknown attribute",
			task: cty.ObjectVal(map[string]cty.Value{
				"model":         cty.StringVal("wire-model"),
				"system_prompt": cty.StringVal("Research carefully."),
				"collection": cty.ObjectVal(map[string]cty.Value{
					"unknown": cty.NumberIntVal(1),
				}),
				"artifact": cty.EmptyObjectVal,
				"retry":    cty.NullVal(cty.DynamicPseudoType),
			}),
			expectedError: `collection contains unsupported attribute "unknown"`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := researchspec.DecodeDynamicTask(tt.task)
			require.Error(t, err)
			assert.ErrorContains(t, err, tt.expectedError)
		})
	}
}

func TestDynamicTaskCollectionConflictWithFlatCollectionModelProvider(t *testing.T) {
	t.Parallel()

	for _, flat := range []cty.Value{
		referenceValue("model_provider.collection", "provider"),
		cty.NullVal(cty.DynamicPseudoType),
	} {
		task := cty.ObjectVal(map[string]cty.Value{
			"model":                     cty.StringVal("wire-model"),
			"system_prompt":             cty.StringVal("Research carefully."),
			"collection_model_provider": flat,
			"collection": cty.ObjectVal(map[string]cty.Value{
				"model_provider": referenceValue("model_provider.other", "provider"),
			}),
			"artifact": cty.EmptyObjectVal,
			"retry":    cty.NullVal(cty.DynamicPseudoType),
		})
		_, err := researchspec.DecodeDynamicTask(task)
		require.Error(t, err)
		assert.ErrorContains(t, err, "collection model_provider cannot be combined with collection_model_provider")
	}
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestEffectivePhaseProfileTracksExplicitChildModel(t *testing.T) {
	registerResearchV2SchemaBlocks()
	config := parseResearchConfig(t, `
research "static" "market" {
  model         = "research-model"
  profile       = "research-profile"
  system_prompt = "Research carefully."
  qc {
    criteria = { accuracy = "be accurate" }
    model    = "research-model"
  }
  collection_qc {
    model = "research-model"
  }
  collection {
    model = "research-model"
  }
}
`)
	require.NoError(t, config.RunPlan())
	planned := golden.Blocks[*researchspec.ResearchBlock](config)[0].ResearchConfig()

	effectiveQC, err := planned.EffectiveQC(provider.DefaultRetryPolicy())
	require.NoError(t, err)
	assert.Equal(t, "research-model", effectiveQC.Profile)

	effectiveCollectionQC, err := planned.EffectiveCollectionQC(provider.DefaultRetryPolicy())
	require.NoError(t, err)
	assert.Equal(t, "research-model", effectiveCollectionQC.Profile)

	effectiveCollection, err := planned.EffectiveCollection(provider.DefaultRetryPolicy())
	require.NoError(t, err)
	assert.Equal(t, "research-model", effectiveCollection.Profile)
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchBlockSubBlockReferenceKindValidation(t *testing.T) {
	registerResearchV2SchemaBlocks()
	base := `
sandbox "docker" {
  runtime = "docker"
  image   = "alpine:3"
}
model_provider "primary" {
  type     = "openai"
  endpoint = "https://primary.example.test"
}
`
	tests := []struct {
		name          string
		body          string
		expectedError string
	}{
		{
			name: "qc harness rejects provider reference",
			body: `
research "static" "market" {
  model         = "model"
  system_prompt = "Research carefully."
  qc {
    criteria = { accuracy = "be accurate" }
    harness  = model_provider.primary
  }
}
`,
			expectedError: "qc harness must be a harness reference",
		},
		{
			name: "collection_qc harness rejects provider reference",
			body: `
research "static" "market" {
  model         = "model"
  system_prompt = "Research carefully."
  collection_qc {
    harness = model_provider.primary
  }
}
`,
			expectedError: "collection qc harness must be a harness reference",
		},
		{
			name: "collection harness rejects provider reference",
			body: `
research "static" "market" {
  model         = "model"
  system_prompt = "Research carefully."
  collection {
    harness = model_provider.primary
  }
}
`,
			expectedError: "collection harness must be a harness reference",
		},
		{
			name: "qc model_provider rejects sandbox reference",
			body: `
research "static" "market" {
  model         = "model"
  system_prompt = "Research carefully."
  qc {
    criteria       = { accuracy = "be accurate" }
    model_provider = sandbox.docker
  }
}
`,
			expectedError: "qc model_provider must be a provider reference",
		},
		{
			name: "collection_qc model_provider rejects sandbox reference",
			body: `
research "static" "market" {
  model         = "model"
  system_prompt = "Research carefully."
  collection_qc {
    model_provider = sandbox.docker
  }
}
`,
			expectedError: "collection qc model_provider must be a provider reference",
		},
		{
			name: "collection model_provider rejects sandbox reference",
			body: `
research "static" "market" {
  model         = "model"
  system_prompt = "Research carefully."
  collection {
    model_provider = sandbox.docker
  }
}
`,
			expectedError: "collection model_provider must be a provider reference",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := parseResearchConfig(t, base+tt.body)
			err := config.RunPlan()
			require.Error(t, err)
			assert.ErrorContains(t, err, tt.expectedError)
		})
	}
}

func TestValidateOptionalRefBranches(t *testing.T) {
	t.Parallel()

	criteria := cty.MapVal(map[string]cty.Value{"accuracy": cty.StringVal("be accurate")})
	validConfig := func() researchspec.Config {
		return researchspec.Config{
			Model:               "model",
			SystemPrompt:        "Research carefully.",
			CollectionBatchSize: researchspec.DefaultCollectionBatchSize,
		}
	}
	emptyModel := " "
	tests := []struct {
		name          string
		validate      func() error
		expectedError string
	}{
		{
			name: "valid config",
			validate: func() error {
				return validConfig().Validate()
			},
		},
		{
			name: "valid explicit null refs",
			validate: func() error {
				config := validConfig()
				explicitNull := configpkg.OptionalRef{State: configpkg.RefExplicitNull}
				config.SandboxRef = explicitNull
				config.HarnessRef = explicitNull
				config.ModelProviderRef = explicitNull
				config.CollectionModelProviderRef = explicitNull
				return config.Validate()
			},
		},
		{
			name: "research sandbox ref invalid state",
			validate: func() error {
				config := validConfig()
				config.SandboxRef = configpkg.OptionalRef{State: configpkg.RefState("bogus")}
				return config.Validate()
			},
			expectedError: `research sandbox reference has unsupported state "bogus"`,
		},
		{
			name: "research sandbox ref invalid prefix",
			validate: func() error {
				config := validConfig()
				config.SandboxRef = configpkg.OptionalRef{State: configpkg.RefAddress, Address: "model_provider.primary"}
				return config.Validate()
			},
			expectedError: "research sandbox must be a sandbox reference",
		},
		{
			name: "research harness value wrong kind",
			validate: func() error {
				config := validConfig()
				config.Harness = referenceValue("model_provider.primary", "provider")
				return config.Validate()
			},
			expectedError: "research harness must be a harness reference",
		},
		{
			name: "research harness ref invalid prefix",
			validate: func() error {
				config := validConfig()
				config.HarnessRef = configpkg.OptionalRef{State: configpkg.RefAddress, Address: "sandbox.docker"}
				return config.Validate()
			},
			expectedError: "research harness must be a harness reference",
		},
		{
			name: "research model_provider ref invalid prefix",
			validate: func() error {
				config := validConfig()
				config.ModelProviderRef = configpkg.OptionalRef{State: configpkg.RefAddress, Address: "harness.copilot"}
				return config.Validate()
			},
			expectedError: "research model_provider must be a provider reference",
		},
		{
			name: "research collection_model_provider ref invalid prefix",
			validate: func() error {
				config := validConfig()
				config.CollectionModelProviderRef = configpkg.OptionalRef{State: configpkg.RefAddress, Address: "sandbox.docker"}
				return config.Validate()
			},
			expectedError: "research collection_model_provider must be a provider reference",
		},
		{
			name: "valid collection config",
			validate: func() error {
				return (researchspec.CollectionConfig{}).Validate()
			},
		},
		{
			name: "collection harness value wrong kind",
			validate: func() error {
				return (researchspec.CollectionConfig{Harness: referenceValue("model_provider.primary", "provider")}).Validate()
			},
			expectedError: "collection harness must be a harness reference",
		},
		{
			name: "collection harness ref invalid state",
			validate: func() error {
				return (researchspec.CollectionConfig{HarnessRef: configpkg.OptionalRef{State: configpkg.RefState("bogus")}}).Validate()
			},
			expectedError: `collection harness reference has unsupported state "bogus"`,
		},
		{
			name: "collection model_provider ref invalid prefix",
			validate: func() error {
				return (researchspec.CollectionConfig{ModelProviderRef: configpkg.OptionalRef{State: configpkg.RefAddress, Address: "harness.copilot"}}).Validate()
			},
			expectedError: "collection model_provider must be a provider reference",
		},
		{
			name: "collection model_provider ref invalid state",
			validate: func() error {
				return (researchspec.CollectionConfig{ModelProviderRef: configpkg.OptionalRef{State: configpkg.RefState("bogus")}}).Validate()
			},
			expectedError: `collection model_provider reference has unsupported state "bogus"`,
		},
		{
			name: "collection model must not be empty",
			validate: func() error {
				return (researchspec.CollectionConfig{Model: &emptyModel}).Validate()
			},
			expectedError: "collection model must not be empty",
		},
		{
			name: "valid qc config",
			validate: func() error {
				return (researchspec.QCConfig{Criteria: criteria}).Validate()
			},
		},
		{
			name: "qc harness ref invalid state",
			validate: func() error {
				return (researchspec.QCConfig{Criteria: criteria, HarnessRef: configpkg.OptionalRef{State: configpkg.RefState("bogus")}}).Validate()
			},
			expectedError: `qc harness reference has unsupported state "bogus"`,
		},
		{
			name: "qc model_provider ref invalid prefix",
			validate: func() error {
				return (researchspec.QCConfig{Criteria: criteria, ModelProviderRef: configpkg.OptionalRef{State: configpkg.RefAddress, Address: "sandbox.docker"}}).Validate()
			},
			expectedError: "qc model_provider must be a provider reference",
		},
		{
			name: "valid collection qc config",
			validate: func() error {
				return (researchspec.CollectionQCConfig{}).Validate()
			},
		},
		{
			name: "collection qc harness value wrong kind",
			validate: func() error {
				return (researchspec.CollectionQCConfig{Harness: referenceValue("model_provider.primary", "provider")}).Validate()
			},
			expectedError: "collection qc harness must be a harness reference",
		},
		{
			name: "collection qc model_provider ref invalid state",
			validate: func() error {
				return (researchspec.CollectionQCConfig{ModelProviderRef: configpkg.OptionalRef{State: configpkg.RefState("bogus")}}).Validate()
			},
			expectedError: `collection qc model_provider reference has unsupported state "bogus"`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := tt.validate()
			if tt.expectedError == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.ErrorContains(t, err, tt.expectedError)
		})
	}
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestEffectivePhaseHarnessInheritanceAndOverride(t *testing.T) {
	registerResearchV2SchemaBlocks()
	config := parseResearchConfig(t, `
harness "research" {}
harness "collection" {}
harness "collection_qc" {}
harness "qc" {}

research "static" "inherit" {
  model         = "model"
  system_prompt = "Research carefully."
  harness       = harness.research
  qc {
    criteria = { accuracy = "be accurate" }
  }
  collection_qc {}
  collection {}
}

research "static" "override" {
  model         = "model"
  system_prompt = "Research carefully."
  harness       = harness.research
  qc {
    criteria = { accuracy = "be accurate" }
    harness  = harness.qc
  }
  collection_qc {
    harness = harness.collection_qc
  }
  collection {
    harness = harness.collection
  }
}
`)
	require.NoError(t, config.RunPlan())
	blocks := golden.Blocks[*researchspec.ResearchBlock](config)
	require.Len(t, blocks, 2)
	var inherit, override researchspec.Config
	for _, block := range blocks {
		switch block.Name() {
		case "inherit":
			inherit = block.ResearchConfig()
		case "override":
			override = block.ResearchConfig()
		}
	}

	effectiveQC, err := inherit.EffectiveQC(provider.DefaultRetryPolicy())
	require.NoError(t, err)
	assert.Equal(t, "harness.research", effectiveQC.HarnessAddr)
	effectiveCollectionQC, err := inherit.EffectiveCollectionQC(provider.DefaultRetryPolicy())
	require.NoError(t, err)
	assert.Equal(t, "harness.research", effectiveCollectionQC.HarnessAddr)
	effectiveCollection, err := inherit.EffectiveCollection(provider.DefaultRetryPolicy())
	require.NoError(t, err)
	assert.Equal(t, "harness.research", effectiveCollection.HarnessAddr)

	effectiveQC, err = override.EffectiveQC(provider.DefaultRetryPolicy())
	require.NoError(t, err)
	assert.Equal(t, "harness.qc", effectiveQC.HarnessAddr)
	effectiveCollectionQC, err = override.EffectiveCollectionQC(provider.DefaultRetryPolicy())
	require.NoError(t, err)
	assert.Equal(t, "harness.collection_qc", effectiveCollectionQC.HarnessAddr)
	effectiveCollection, err = override.EffectiveCollection(provider.DefaultRetryPolicy())
	require.NoError(t, err)
	assert.Equal(t, "harness.collection", effectiveCollection.HarnessAddr)
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestEffectivePhaseHarnessExplicitNullClearsInheritedAddress(t *testing.T) {
	registerResearchV2SchemaBlocks()
	config := parseResearchConfig(t, `
harness "copilot" {}

research "static" "inherit" {
  model         = "model"
  system_prompt = "Research carefully."
  harness       = harness.copilot
  qc {
    criteria = { accuracy = "be accurate" }
  }
  collection_qc {}
  collection {}
}

research "static" "clear" {
  model         = "model"
  system_prompt = "Research carefully."
  harness       = harness.copilot
  qc {
    criteria = { accuracy = "be accurate" }
    harness  = null
  }
  collection_qc {
    harness = null
  }
  collection {
    harness = null
  }
}
`)
	require.NoError(t, config.RunPlan())
	blocks := golden.Blocks[*researchspec.ResearchBlock](config)
	require.Len(t, blocks, 2)
	var inheritCfg, clearCfg researchspec.Config
	for _, block := range blocks {
		switch block.Name() {
		case "inherit":
			inheritCfg = block.ResearchConfig()
		case "clear":
			clearCfg = block.ResearchConfig()
		}
	}

	inheritedQC, err := inheritCfg.EffectiveQC(provider.DefaultRetryPolicy())
	require.NoError(t, err)
	assert.Equal(t, "harness.copilot", inheritedQC.HarnessAddr)
	inheritedCollectionQC, err := inheritCfg.EffectiveCollectionQC(provider.DefaultRetryPolicy())
	require.NoError(t, err)
	assert.Equal(t, "harness.copilot", inheritedCollectionQC.HarnessAddr)
	inheritedCollection, err := inheritCfg.EffectiveCollection(provider.DefaultRetryPolicy())
	require.NoError(t, err)
	assert.Equal(t, "harness.copilot", inheritedCollection.HarnessAddr)

	clearedQC, err := clearCfg.EffectiveQC(provider.DefaultRetryPolicy())
	require.NoError(t, err)
	assert.Empty(t, clearedQC.HarnessAddr)
	clearedCollectionQC, err := clearCfg.EffectiveCollectionQC(provider.DefaultRetryPolicy())
	require.NoError(t, err)
	assert.Empty(t, clearedCollectionQC.HarnessAddr)
	clearedCollection, err := clearCfg.EffectiveCollection(provider.DefaultRetryPolicy())
	require.NoError(t, err)
	assert.Empty(t, clearedCollection.HarnessAddr)
}

func TestDynamicTaskV2ValidationErrors(t *testing.T) {
	t.Parallel()

	criteria := cty.ObjectVal(map[string]cty.Value{"accuracy": cty.StringVal("be accurate")})
	baseTask := func() map[string]cty.Value {
		return map[string]cty.Value{
			"model":         cty.StringVal("wire-model"),
			"system_prompt": cty.StringVal("Research carefully."),
			"artifact":      cty.EmptyObjectVal,
			"retry":         cty.NullVal(cty.DynamicPseudoType),
		}
	}
	tests := []struct {
		name          string
		mutate        func(map[string]cty.Value)
		expectedError string
	}{
		{
			name: "collection must be an object",
			mutate: func(task map[string]cty.Value) {
				task["collection"] = cty.StringVal("not-an-object")
			},
			expectedError: "collection must be an object",
		},
		{
			name: "collection model must be a string",
			mutate: func(task map[string]cty.Value) {
				task["collection"] = cty.ObjectVal(map[string]cty.Value{"model": cty.NumberIntVal(1)})
			},
			expectedError: "collection model must be a string",
		},
		{
			name: "collection harness rejects provider reference",
			mutate: func(task map[string]cty.Value) {
				task["collection"] = cty.ObjectVal(map[string]cty.Value{
					"harness": referenceValue("model_provider.primary", "provider"),
				})
			},
			expectedError: "collection harness must be a harness reference",
		},
		{
			name: "collection model_provider rejects sandbox reference",
			mutate: func(task map[string]cty.Value) {
				task["collection"] = cty.ObjectVal(map[string]cty.Value{
					"model_provider": referenceValue("sandbox.docker", "sandbox"),
				})
			},
			expectedError: "collection model_provider must be a provider reference",
		},
		{
			name: "collection_qc must be an object",
			mutate: func(task map[string]cty.Value) {
				task["collection_qc"] = cty.StringVal("bad")
			},
			expectedError: "collection_qc must be an object",
		},
		{
			name: "collection_qc rejects unknown attribute",
			mutate: func(task map[string]cty.Value) {
				task["collection_qc"] = cty.ObjectVal(map[string]cty.Value{"unknown": cty.NumberIntVal(1)})
			},
			expectedError: `collection_qc contains unsupported attribute "unknown"`,
		},
		{
			name: "qc must be an object",
			mutate: func(task map[string]cty.Value) {
				task["qc"] = cty.StringVal("bad")
			},
			expectedError: "qc must be an object",
		},
		{
			name: "qc rejects unknown attribute",
			mutate: func(task map[string]cty.Value) {
				task["qc"] = cty.ObjectVal(map[string]cty.Value{
					"criteria": criteria,
					"unknown":  cty.NumberIntVal(1),
				})
			},
			expectedError: `qc contains unsupported attribute "unknown"`,
		},
		{
			name: "sandbox rejects provider reference",
			mutate: func(task map[string]cty.Value) {
				task["sandbox"] = referenceValue("model_provider.primary", "provider")
			},
			expectedError: "research sandbox must be a sandbox reference",
		},
		{
			name: "harness rejects provider reference",
			mutate: func(task map[string]cty.Value) {
				task["harness"] = referenceValue("model_provider.primary", "provider")
			},
			expectedError: "research harness must be a harness reference",
		},
		{
			name: "sandbox rejects non-reference string",
			mutate: func(task map[string]cty.Value) {
				task["sandbox"] = cty.StringVal("not-a-ref")
			},
			expectedError: "research sandbox must be a sandbox reference",
		},
		{
			name: "harness rejects non-reference string",
			mutate: func(task map[string]cty.Value) {
				task["harness"] = cty.StringVal("not-a-ref")
			},
			expectedError: "research harness must be a harness reference",
		},
		{
			name: "research_only rejects collection block",
			mutate: func(task map[string]cty.Value) {
				task["phase_mode"] = cty.StringVal("research_only")
				task["collection"] = cty.EmptyObjectVal
			},
			expectedError: "research_only forbids collection",
		},
		{
			name: "research_only rejects explicit null collection_model_provider",
			mutate: func(task map[string]cty.Value) {
				task["phase_mode"] = cty.StringVal("research_only")
				task["collection_model_provider"] = cty.NullVal(cty.DynamicPseudoType)
			},
			expectedError: "research_only forbids collection_model_provider",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			task := baseTask()
			tt.mutate(task)
			_, err := researchspec.DecodeDynamicTask(cty.ObjectVal(task))
			require.Error(t, err)
			assert.ErrorContains(t, err, tt.expectedError)
		})
	}
}

func TestDynamicTaskExplicitNullReferences(t *testing.T) {
	t.Parallel()

	criteria := cty.ObjectVal(map[string]cty.Value{"accuracy": cty.StringVal("be accurate")})
	task := cty.ObjectVal(map[string]cty.Value{
		"model":                     cty.StringVal("wire-model"),
		"system_prompt":             cty.StringVal("Research carefully."),
		"model_provider":            referenceValue("model_provider.research", "provider"),
		"sandbox":                   cty.NullVal(cty.DynamicPseudoType),
		"harness":                   cty.NullVal(cty.DynamicPseudoType),
		"collection_model_provider": cty.NullVal(cty.DynamicPseudoType),
		"collection":                cty.NullVal(cty.DynamicPseudoType),
		"collection_qc": cty.ObjectVal(map[string]cty.Value{
			"model_provider": cty.NullVal(cty.DynamicPseudoType),
		}),
		"qc": cty.ObjectVal(map[string]cty.Value{
			"criteria":       criteria,
			"model_provider": cty.NullVal(cty.DynamicPseudoType),
		}),
		"artifact": cty.EmptyObjectVal,
		"retry":    cty.NullVal(cty.DynamicPseudoType),
	})

	config, err := researchspec.DecodeDynamicTask(task)
	require.NoError(t, err)
	assert.Equal(t, configpkg.RefExplicitNull, config.SandboxRef.State)
	assert.Equal(t, configpkg.RefExplicitNull, config.HarnessRef.State)
	assert.Equal(t, configpkg.RefExplicitNull, config.CollectionModelProviderRef.State)
	assert.Equal(t, configpkg.RefAddress, config.ModelProviderRef.State)
	assert.Nil(t, config.Collection)
	require.NotNil(t, config.QC)
	assert.Equal(t, configpkg.RefExplicitNull, config.QC.ModelProviderRef.State)
	require.NotNil(t, config.CollectionQC)
	assert.Equal(t, configpkg.RefExplicitNull, config.CollectionQC.ModelProviderRef.State)

	effectiveQC, err := config.EffectiveQC(provider.DefaultRetryPolicy())
	require.NoError(t, err)
	assert.Empty(t, effectiveQC.ModelProviderAddr)
	assertNoProviderReference(t, effectiveQC.ModelProvider)

	effectiveCollectionQC, err := config.EffectiveCollectionQC(provider.DefaultRetryPolicy())
	require.NoError(t, err)
	assert.Empty(t, effectiveCollectionQC.ModelProviderAddr)
	assertNoProviderReference(t, effectiveCollectionQC.ModelProvider)

	effectiveCollection, err := config.EffectiveCollection(provider.DefaultRetryPolicy())
	require.NoError(t, err)
	assert.Empty(t, effectiveCollection.ModelProviderAddr)
	assertNoProviderReference(t, effectiveCollection.ModelProvider)

	planned, err := researchspec.PlanDynamicTasks(cty.TupleVal([]cty.Value{task}))
	require.NoError(t, err)
	plannedTask := planned.Index(cty.NumberIntVal(0))
	assert.True(t, plannedTask.GetAttr("sandbox").IsNull())
	assert.True(t, plannedTask.GetAttr("harness").IsNull())
	assert.True(t, plannedTask.GetAttr("collection").IsNull())
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchBlockSerializesV2FieldsInDeferredExpression(t *testing.T) {
	registerResearchV2SchemaBlocks()
	config := parseResearchConfig(t, `
sandbox "docker" {
  runtime = "docker"
  image   = "alpine:3"
}
harness "copilot" {}
model_provider "collection" {
  type     = "openai"
  endpoint = "https://collection.example.test"
}
fixture_tool "finish" {}

research "static" "source" {
  model             = "model"
  system_prompt     = "source"
  terminate_tool_id = fixture_tool.finish.id
}

research "static" "summary" {
  model         = "model"
  system_prompt = "summary"
  prompt        = research.static.source.result

  sandbox = sandbox.docker
  harness = harness.copilot
  collection {
    harness        = harness.copilot
    model_provider = model_provider.collection
    model          = "collection-model"
  }
}
`)
	require.NoError(t, config.RunPlan())
	value := config.EvalContext().Variables["research"].GetAttr("static").GetAttr("summary")
	assertReference(t, value.GetAttr("sandbox"), "sandbox.docker", "sandbox")
	assertReference(t, value.GetAttr("harness"), "harness.copilot", "harness")
	collection := value.GetAttr("collection")
	require.Equal(t, 1, collection.LengthInt())
	entry := collection.Index(cty.NumberIntVal(0))
	assertReference(t, entry.GetAttr("harness"), "harness.copilot", "harness")
	assertReference(t, entry.GetAttr("model_provider"), "model_provider.collection", "provider")
	assert.Equal(t, "collection-model", entry.GetAttr("model").AsString())
}

func TestEffectivePhaseProgrammaticRefFallback(t *testing.T) {
	t.Parallel()

	criteria := cty.MapVal(map[string]cty.Value{"accuracy": cty.StringVal("be accurate")})
	base := func() researchspec.Config {
		return researchspec.Config{
			Model:               "research-model",
			SystemPrompt:        "Research carefully.",
			CollectionBatchSize: researchspec.DefaultCollectionBatchSize,
			QC:                  &researchspec.QCConfig{Criteria: criteria},
		}
	}

	t.Run("infers refs from cty values when Ref fields are unset", func(t *testing.T) {
		t.Parallel()
		config := base()
		config.ModelProvider = referenceValue("model_provider.research", "provider")
		config.CollectionModelProvider = referenceValue("model_provider.collection", "provider")

		effectiveQC, err := config.EffectiveQC(provider.DefaultRetryPolicy())
		require.NoError(t, err)
		assert.Equal(t, "model_provider.research", effectiveQC.ModelProviderAddr)
		assertReference(t, effectiveQC.ModelProvider, "model_provider.research", "provider")

		effectiveCollection, err := config.EffectiveCollection(provider.DefaultRetryPolicy())
		require.NoError(t, err)
		assert.Equal(t, "model_provider.collection", effectiveCollection.ModelProviderAddr)
		assertReference(t, effectiveCollection.ModelProvider, "model_provider.collection", "provider")
	})

	t.Run("infers explicit null from cty null value when Ref field is unset", func(t *testing.T) {
		t.Parallel()
		config := base()
		config.ModelProvider = cty.NullVal(cty.EmptyObject)

		effectiveQC, err := config.EffectiveQC(provider.DefaultRetryPolicy())
		require.NoError(t, err)
		assert.Empty(t, effectiveQC.ModelProviderAddr)
		assertNoProviderReference(t, effectiveQC.ModelProvider)
	})

	t.Run("resolves ref-only harness and provider addresses", func(t *testing.T) {
		t.Parallel()
		config := base()
		config.HarnessRef = configpkg.OptionalRef{State: configpkg.RefAddress, Address: "harness.refonly"}
		config.ModelProviderRef = configpkg.OptionalRef{State: configpkg.RefAddress, Address: "model_provider.refonly"}

		effectiveQC, err := config.EffectiveQC(provider.DefaultRetryPolicy())
		require.NoError(t, err)
		assert.Equal(t, "harness.refonly", effectiveQC.HarnessAddr)
		assert.Equal(t, "model_provider.refonly", effectiveQC.ModelProviderAddr)
		assertReference(t, effectiveQC.ModelProvider, "model_provider.refonly", "provider")
	})
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchBlockReviseTriageStaticContract(t *testing.T) {
	registerResearchV2SchemaBlocks()

	t.Run("omitted block disables revise triage", func(t *testing.T) {
		config := parseResearchConfig(t, `
research "static" "market" {
  model         = "model"
  system_prompt = "Research carefully."
  qc {
    criteria = { accuracy = "be accurate" }
  }
}
`)
		require.NoError(t, config.RunPlan())
		planned := golden.Blocks[*researchspec.ResearchBlock](config)[0].ResearchConfig()
		require.NotNil(t, planned.QC)
		assert.Nil(t, planned.QC.ReviseTriage)
	})

	t.Run("present block applies defaults and explicit values", func(t *testing.T) {
		config := parseResearchConfig(t, `
model_provider "fast" {
  type     = "openai"
  endpoint = "https://fast.example.test"
}
research "static" "market" {
  model         = "model"
  system_prompt = "Research carefully."
  qc {
    criteria = { accuracy = "be accurate" }
    revise_triage {
      model_provider    = model_provider.fast
      model             = "deepseek-v4.1-flash"
      reasoning_effort  = "low"
      timeout           = "5500ms"
      max_output_tokens = 1024
    }
  }
}
`)
		require.NoError(t, config.RunPlan())
		planned := golden.Blocks[*researchspec.ResearchBlock](config)[0].ResearchConfig()
		require.NotNil(t, planned.QC)
		triage := planned.QC.ReviseTriage
		require.NotNil(t, triage)
		assert.Equal(t, configpkg.RefAddress, triage.ModelProviderRef.State)
		assert.Equal(t, "model_provider.fast", triage.ModelProviderRef.Address)
		require.NotNil(t, triage.Model)
		assert.Equal(t, "deepseek-v4.1-flash", *triage.Model)
		require.NotNil(t, triage.ReasoningEffort)
		assert.Equal(t, "low", *triage.ReasoningEffort)
		assert.Equal(t, 5500*time.Millisecond, triage.Timeout)
		assert.Equal(t, 1024, triage.MaxOutputTokens)
	})

	t.Run("empty block uses defaults", func(t *testing.T) {
		config := parseResearchConfig(t, `
research "static" "market" {
  model         = "model"
  system_prompt = "Research carefully."
  qc {
    criteria      = { accuracy = "be accurate" }
    reasoning_effort = "high"
    revise_triage {}
  }
}
`)
		require.NoError(t, config.RunPlan())
		planned := golden.Blocks[*researchspec.ResearchBlock](config)[0].ResearchConfig()
		require.NotNil(t, planned.QC)
		triage := planned.QC.ReviseTriage
		require.NotNil(t, triage)
		assert.Equal(t, configpkg.RefUnset, triage.ModelProviderRef.State)
		assert.Nil(t, triage.Model)
		assert.Nil(t, triage.ReasoningEffort, "revise_triage reasoning_effort must not inherit qc reasoning_effort")
		assert.Equal(t, 60*time.Second, triage.Timeout)
		assert.Equal(t, 2048, triage.MaxOutputTokens)
	})

	t.Run("enabled attribute is rejected before decode", func(t *testing.T) {
		config := parseResearchConfig(t, `
research "static" "market" {
  model         = "model"
  system_prompt = "Research carefully."
  qc {
    criteria = { accuracy = "be accurate" }
    revise_triage {
      enabled = true
    }
  }
}
`)
		require.ErrorContains(t, config.RunPlan(), "revise_triage does not support enabled; omit the block to disable")
	})

	t.Run("multiple revise_triage blocks are rejected", func(t *testing.T) {
		config := parseResearchConfig(t, `
research "static" "market" {
  model         = "model"
  system_prompt = "Research carefully."
  qc {
    criteria = { accuracy = "be accurate" }
    revise_triage {}
    revise_triage {}
  }
}
`)
		require.ErrorContains(t, config.RunPlan(), "revise_triage")
	})
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchBlockQCValidatesRetryAndReviseTriageSiblings(t *testing.T) {
	registerResearchV2SchemaBlocks()
	config := parseResearchConfig(t, `
research "static" "market" {
  model         = "model"
  system_prompt = "Research carefully."
  qc {
    criteria = { accuracy = "be accurate" }
    retry {}
    revise_triage {
      model = 123
    }
  }
}
`)
	require.ErrorContains(t, config.RunPlan(), "qc revise_triage model must be a string")
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchBlockDynamicReviseTriage(t *testing.T) {
	registerResearchV2SchemaBlocks()

	t.Run("dynamic block enable condition", func(t *testing.T) {
		disabled := parseResearchConfig(t, `
locals { enabled = [] }
research "static" "market" {
  model         = "model"
  system_prompt = "Research carefully."
  qc {
    criteria = { accuracy = "be accurate" }
    dynamic "revise_triage" {
      for_each = local.enabled
      content {}
    }
  }
}
`)
		require.NoError(t, disabled.RunPlan())
		planned := golden.Blocks[*researchspec.ResearchBlock](disabled)[0].ResearchConfig()
		require.NotNil(t, planned.QC)
		assert.Nil(t, planned.QC.ReviseTriage)

		enabled := parseResearchConfig(t, `
locals { enabled = ["on"] }
research "static" "market" {
  model         = "model"
  system_prompt = "Research carefully."
  qc {
    criteria = { accuracy = "be accurate" }
    dynamic "revise_triage" {
      for_each = local.enabled
      content {}
    }
  }
}
`)
		require.NoError(t, enabled.RunPlan())
		plannedEnabled := golden.Blocks[*researchspec.ResearchBlock](enabled)[0].ResearchConfig()
		require.NotNil(t, plannedEnabled.QC)
		require.NotNil(t, plannedEnabled.QC.ReviseTriage)
		assert.Equal(t, 60*time.Second, plannedEnabled.QC.ReviseTriage.Timeout)
	})

	t.Run("enabled inside dynamic block is rejected", func(t *testing.T) {
		config := parseResearchConfig(t, `
locals { enabled = ["on"] }
research "static" "market" {
  model         = "model"
  system_prompt = "Research carefully."
  qc {
    criteria = { accuracy = "be accurate" }
    dynamic "revise_triage" {
      for_each = local.enabled
      content {
        enabled = true
      }
    }
  }
}
`)
		require.ErrorContains(t, config.RunPlan(), "revise_triage does not support enabled; omit the block to disable")
	})
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchBlockCollectionQCRejectsReviseTriage(t *testing.T) {
	registerResearchV2SchemaBlocks()
	config := parseResearchConfig(t, `
research "static" "market" {
  model         = "model"
  system_prompt = "Research carefully."
  collection_qc {
    revise_triage {}
  }
}
`)
	require.ErrorContains(t, config.RunPlan(), "revise_triage")
}

func TestDynamicTaskReviseTriageAndCollectionQCRules(t *testing.T) {
	t.Parallel()

	criteria := cty.ObjectVal(map[string]cty.Value{"accuracy": cty.StringVal("be accurate")})
	baseTask := func(qc cty.Value) cty.Value {
		return cty.ObjectVal(map[string]cty.Value{
			"model":         cty.StringVal("wire-model"),
			"system_prompt": cty.StringVal("Research carefully."),
			"qc":            qc,
			"artifact":      cty.EmptyObjectVal,
			"retry":         cty.NullVal(cty.DynamicPseudoType),
		})
	}

	t.Run("revise_triage object decodes with defaults", func(t *testing.T) {
		t.Parallel()
		task := baseTask(cty.ObjectVal(map[string]cty.Value{
			"criteria": cty.ObjectVal(map[string]cty.Value{"accuracy": cty.StringVal("be accurate")}),
			"revise_triage": cty.ObjectVal(map[string]cty.Value{
				"model":             cty.StringVal("triage-model"),
				"max_output_tokens": cty.NumberIntVal(512),
				"timeout":           cty.StringVal("5500ms"),
			}),
		}))
		config, err := researchspec.DecodeDynamicTask(task)
		require.NoError(t, err)
		require.NotNil(t, config.QC)
		triage := config.QC.ReviseTriage
		require.NotNil(t, triage)
		require.NotNil(t, triage.Model)
		assert.Equal(t, "triage-model", *triage.Model)
		assert.Equal(t, 5500*time.Millisecond, triage.Timeout)
		assert.Equal(t, 512, triage.MaxOutputTokens)
	})

	t.Run("null revise_triage disables", func(t *testing.T) {
		t.Parallel()
		task := baseTask(cty.ObjectVal(map[string]cty.Value{
			"criteria":      criteria,
			"revise_triage": cty.NullVal(cty.DynamicPseudoType),
		}))
		config, err := researchspec.DecodeDynamicTask(task)
		require.NoError(t, err)
		require.NotNil(t, config.QC)
		assert.Nil(t, config.QC.ReviseTriage)
	})

	t.Run("enabled is rejected", func(t *testing.T) {
		t.Parallel()
		task := baseTask(cty.ObjectVal(map[string]cty.Value{
			"criteria": criteria,
			"revise_triage": cty.ObjectVal(map[string]cty.Value{
				"enabled": cty.BoolVal(true),
			}),
		}))
		_, err := researchspec.DecodeDynamicTask(task)
		require.ErrorContains(t, err, "revise_triage does not support enabled")
	})

	t.Run("collection_qc rejects revise_triage", func(t *testing.T) {
		t.Parallel()
		task := cty.ObjectVal(map[string]cty.Value{
			"model":         cty.StringVal("wire-model"),
			"system_prompt": cty.StringVal("Research carefully."),
			"collection_qc": cty.ObjectVal(map[string]cty.Value{
				"revise_triage": cty.ObjectVal(map[string]cty.Value{}),
			}),
			"artifact": cty.EmptyObjectVal,
			"retry":    cty.NullVal(cty.DynamicPseudoType),
		})
		_, err := researchspec.DecodeDynamicTask(task)
		require.ErrorContains(t, err, "revise_triage")
	})
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchBlockReviseTriagePhase1ProviderRules(t *testing.T) {
	registerResearchV2SchemaBlocks()
	providerSource := `
model_provider "fast" {
  type     = "openai"
  endpoint = "https://fast.example.test"
}
`
	tests := []struct {
		name        string
		source      string
		wantErrPart string
	}{
		{
			name: "revise_triage explicit null provider rejected",
			source: `
research "static" "market" {
  model         = "model"
  system_prompt = "Research carefully."
  qc {
    criteria = { accuracy = "be accurate" }
    revise_triage {
      model_provider = null
    }
  }
}
`,
			wantErrPart: "revise_triage model_provider",
		},
		{
			name: "qc explicit null provider rejected when revise_triage omits provider",
			source: `
research "static" "market" {
  model         = "model"
  system_prompt = "Research carefully."
  qc {
    criteria       = { accuracy = "be accurate" }
    model_provider = null
    revise_triage {}
  }
}
`,
			wantErrPart: "revise_triage model_provider",
		},
		{
			name: "research explicit null provider rejected when qc and revise_triage omit provider",
			source: `
research "static" "market" {
  model_provider = null
  model          = "model"
  system_prompt  = "Research carefully."
  qc {
    criteria      = { accuracy = "be accurate" }
    revise_triage {}
  }
}
`,
			wantErrPart: "revise_triage model_provider",
		},
		{
			name: "all three omitted is deferred to phase two",
			source: `
research "static" "market" {
  model         = "model"
  system_prompt = "Research carefully."
  qc {
    criteria      = { accuracy = "be accurate" }
    revise_triage {}
  }
}
`,
		},
		{
			name: "qc explicit null is overridden by revise_triage provider",
			source: `
research "static" "market" {
  model         = "model"
  system_prompt = "Research carefully."
  qc {
    criteria       = { accuracy = "be accurate" }
    model_provider = null
    revise_triage {
      model_provider = model_provider.fast
    }
  }
}
`,
		},
		{
			name: "research explicit null is overridden by revise_triage provider",
			source: `
research "static" "market" {
  model_provider = null
  model          = "model"
  system_prompt  = "Research carefully."
  qc {
    criteria = { accuracy = "be accurate" }
    revise_triage {
      model_provider = model_provider.fast
    }
  }
}
`,
		},
	}
	for _, tc := range tests {
		config := parseResearchConfig(t, providerSource+tc.source)
		err := config.RunPlan()
		if tc.wantErrPart == "" {
			require.NoError(t, err)
			continue
		}
		require.ErrorContains(t, err, tc.wantErrPart)
	}
}

func TestDynamicTaskReviseTriagePhase1ProviderRules(t *testing.T) {
	t.Parallel()

	criteria := cty.ObjectVal(map[string]cty.Value{"accuracy": cty.StringVal("be accurate")})
	base := func(modelProvider, qcProvider cty.Value) cty.Value {
		values := map[string]cty.Value{
			"model":         cty.StringVal("wire-model"),
			"system_prompt": cty.StringVal("Research carefully."),
			"qc": cty.ObjectVal(map[string]cty.Value{
				"criteria":       criteria,
				"model_provider": qcProvider,
				"revise_triage":  cty.ObjectVal(map[string]cty.Value{}),
			}),
			"artifact": cty.EmptyObjectVal,
			"retry":    cty.NullVal(cty.DynamicPseudoType),
		}
		if modelProvider != cty.NilVal {
			values["model_provider"] = modelProvider
		}
		return cty.ObjectVal(values)
	}

	_, err := researchspec.DecodeDynamicTask(base(cty.NilVal, cty.NullVal(cty.DynamicPseudoType)))
	require.ErrorContains(t, err, "revise_triage model_provider")

	_, err = researchspec.DecodeDynamicTask(base(cty.NullVal(cty.DynamicPseudoType), cty.NilVal))
	require.ErrorContains(t, err, "revise_triage model_provider")

	_, err = researchspec.DecodeDynamicTask(base(cty.NilVal, cty.NilVal))
	require.NoError(t, err)
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchBlockReviseTriageBoundaries(t *testing.T) {
	registerResearchV2SchemaBlocks()
	cases := []struct {
		name        string
		attributes  string
		wantErrPart string
	}{
		{name: "timeout minimum accepted", attributes: `timeout = "5s"`},
		{name: "timeout maximum accepted", attributes: `timeout = "5m"`},
		{name: "timeout below minimum", attributes: `timeout = "4s"`, wantErrPart: "timeout"},
		{name: "timeout above maximum", attributes: `timeout = "5m1s"`, wantErrPart: "timeout"},
		{name: "max_output_tokens minimum accepted", attributes: `max_output_tokens = 256`},
		{name: "max_output_tokens maximum accepted", attributes: `max_output_tokens = 16384`},
		{name: "max_output_tokens below minimum", attributes: `max_output_tokens = 255`, wantErrPart: "max_output_tokens"},
		{name: "max_output_tokens above maximum", attributes: `max_output_tokens = 16385`, wantErrPart: "max_output_tokens"},
		{name: "invalid reasoning effort", attributes: `reasoning_effort = "extreme"`, wantErrPart: "reasoning_effort"},
	}
	for _, tc := range cases {
		config := parseResearchConfig(t, `
research "static" "market" {
  model         = "model"
  system_prompt = "Research carefully."
  qc {
    criteria = { accuracy = "be accurate" }
    revise_triage {
      `+tc.attributes+`
    }
  }
}
`)
		err := config.RunPlan()
		if tc.wantErrPart == "" {
			require.NoError(t, err, tc.name)
			continue
		}
		require.ErrorContains(t, err, tc.wantErrPart, tc.name)
	}
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchBlockContextGovernorAttributes(t *testing.T) {
	registerResearchV2SchemaBlocks()

	t.Run("decodes optional positive values", func(t *testing.T) {
		config := parseResearchConfig(t, `
research "static" "market" {
  model                    = "model"
  system_prompt            = "Research carefully."
  context_window           = 128000
  auto_compact_token_limit = 102400
  read_only_call_cap       = 12
}
`)
		require.NoError(t, config.RunPlan())
		planned := golden.Blocks[*researchspec.ResearchBlock](config)[0].ResearchConfig()
		assert.Equal(t, 128000, planned.ContextGovernor.ContextWindow)
		assert.Equal(t, 102400, planned.ContextGovernor.AutoCompactTokenLimit)
		assert.Equal(t, 12, planned.ContextGovernor.ReadOnlyCallCap)
	})

	t.Run("omitted fields remain zero", func(t *testing.T) {
		config := parseResearchConfig(t, `
research "static" "market" {
  model         = "model"
  system_prompt = "Research carefully."
}
`)
		require.NoError(t, config.RunPlan())
		planned := golden.Blocks[*researchspec.ResearchBlock](config)[0].ResearchConfig()
		assert.Equal(t, researchspec.ContextGovernorConfig{}, planned.ContextGovernor)
	})

	t.Run("auto compact must be below context window", func(t *testing.T) {
		config := parseResearchConfig(t, `
research "static" "market" {
  model                    = "model"
  system_prompt            = "Research carefully."
  context_window           = 1000
  auto_compact_token_limit = 1000
}
`)
		require.ErrorContains(t, config.RunPlan(), "auto_compact_token_limit")
	})

	for _, attribute := range []string{"context_window", "auto_compact_token_limit", "read_only_call_cap"} {
		for _, value := range []string{"0", "-1"} {
			config := parseResearchConfig(t, `
research "static" "market" {
  model         = "model"
  system_prompt = "Research carefully."
  `+attribute+` = `+value+`
}
`)
			require.ErrorContains(t, config.RunPlan(), attribute, "%s=%s", attribute, value)
		}
	}
}

func TestConfigProgrammaticContextGovernorValidation(t *testing.T) {
	t.Parallel()

	base := researchspec.Config{
		Model:               "model",
		SystemPrompt:        "Research carefully.",
		CollectionBatchSize: researchspec.DefaultCollectionBatchSize,
	}
	negative := base
	negative.ContextGovernor = researchspec.ContextGovernorConfig{ContextWindow: -1}
	require.ErrorContains(t, negative.Validate(), "context_window")

	inverted := base
	inverted.ContextGovernor = researchspec.ContextGovernorConfig{
		ContextWindow:         1000,
		AutoCompactTokenLimit: 1000,
	}
	require.ErrorContains(t, inverted.Validate(), "auto_compact_token_limit")

	valid := base
	valid.ContextGovernor = researchspec.ContextGovernorConfig{
		ContextWindow:         1000,
		AutoCompactTokenLimit: 999,
		ReadOnlyCallCap:       3,
	}
	require.NoError(t, valid.Validate())

	omitted := base
	omitted.ContextGovernor = researchspec.ContextGovernorConfig{AutoCompactTokenLimit: 999}
	require.NoError(t, omitted.Validate())
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchBlockTolerationsDecoding(t *testing.T) {
	registerResearchV2SchemaBlocks()

	t.Run("heterogeneous tuple decodes Equal and Exists", func(t *testing.T) {
		config := parseResearchConfig(t, `
research "static" "market" {
  model         = "model"
  system_prompt = "Research carefully."
  tolerations = [
    { key = "dedicated", operator = "Equal", value = "research", effect = "NoSchedule" },
    { key = "preemptible", operator = "Exists", effect = "NoExecute" },
  ]
}
`)
		require.NoError(t, config.RunPlan())
		planned := golden.Blocks[*researchspec.ResearchBlock](config)[0].ResearchConfig()
		require.Len(t, planned.Tolerations, 2)
		assert.Equal(t, researchspec.TolerationConfig{
			Key: "dedicated", Operator: "Equal", Value: "research", Effect: "NoSchedule",
		}, planned.Tolerations[0])
		assert.Equal(t, researchspec.TolerationConfig{
			Key: "preemptible", Operator: "Exists", Effect: "NoExecute",
		}, planned.Tolerations[1])
	})

	t.Run("default operator is Equal", func(t *testing.T) {
		config := parseResearchConfig(t, `
research "static" "market" {
  model         = "model"
  system_prompt = "Research carefully."
  tolerations = [
    { key = "dedicated", value = "research", effect = "PreferNoSchedule" },
  ]
}
`)
		require.NoError(t, config.RunPlan())
		planned := golden.Blocks[*researchspec.ResearchBlock](config)[0].ResearchConfig()
		require.Len(t, planned.Tolerations, 1)
		assert.Equal(t, "Equal", planned.Tolerations[0].Operator)
	})

	errorCases := []struct {
		name        string
		tolerations string
		wantErrPart string
	}{
		{
			name:        "unknown key",
			tolerations: `[{ key = "a", operator = "Exists", effect = "NoSchedule", node = "x" }]`,
			wantErrPart: "unsupported attribute",
		},
		{
			name:        "invalid effect",
			tolerations: `[{ key = "a", operator = "Exists", effect = "Always" }]`,
			wantErrPart: "effect",
		},
		{
			name:        "missing effect",
			tolerations: `[{ key = "a", operator = "Exists" }]`,
			wantErrPart: "effect",
		},
		{
			name:        "empty key",
			tolerations: `[{ key = " ", operator = "Exists", effect = "NoSchedule" }]`,
			wantErrPart: "key",
		},
		{
			name:        "equal missing value",
			tolerations: `[{ key = "a", operator = "Equal", effect = "NoSchedule" }]`,
			wantErrPart: "value",
		},
		{
			name:        "exists with value",
			tolerations: `[{ key = "a", operator = "Exists", value = "v", effect = "NoSchedule" }]`,
			wantErrPart: "value",
		},
		{
			name:        "invalid operator",
			tolerations: `[{ key = "a", operator = "In", effect = "NoSchedule" }]`,
			wantErrPart: "operator",
		},
	}
	for _, tc := range errorCases {
		config := parseResearchConfig(t, `
research "static" "market" {
  model         = "model"
  system_prompt = "Research carefully."
  tolerations   = `+tc.tolerations+`
}
`)
		require.ErrorContains(t, config.RunPlan(), tc.wantErrPart, tc.name)
	}
}

func TestDynamicTaskContextGovernorAndTolerations(t *testing.T) {
	t.Parallel()

	task := cty.ObjectVal(map[string]cty.Value{
		"model":                    cty.StringVal("wire-model"),
		"system_prompt":            cty.StringVal("Research carefully."),
		"context_window":           cty.NumberIntVal(64000),
		"auto_compact_token_limit": cty.NumberIntVal(32000),
		"read_only_call_cap":       cty.NumberIntVal(5),
		"tolerations": cty.TupleVal([]cty.Value{
			cty.ObjectVal(map[string]cty.Value{
				"key": cty.StringVal("dedicated"), "operator": cty.StringVal("Equal"),
				"value": cty.StringVal("research"), "effect": cty.StringVal("NoSchedule"),
			}),
			cty.ObjectVal(map[string]cty.Value{
				"key": cty.StringVal("preemptible"), "operator": cty.StringVal("Exists"),
				"effect": cty.StringVal("NoExecute"),
			}),
		}),
		"artifact": cty.EmptyObjectVal,
		"retry":    cty.NullVal(cty.DynamicPseudoType),
	})
	config, err := researchspec.DecodeDynamicTask(task)
	require.NoError(t, err)
	assert.Equal(t, 64000, config.ContextGovernor.ContextWindow)
	assert.Equal(t, 32000, config.ContextGovernor.AutoCompactTokenLimit)
	assert.Equal(t, 5, config.ContextGovernor.ReadOnlyCallCap)
	require.Len(t, config.Tolerations, 2)
	assert.Equal(t, "dedicated", config.Tolerations[0].Key)
	assert.Equal(t, "preemptible", config.Tolerations[1].Key)

	invalid := cty.ObjectVal(map[string]cty.Value{
		"model":         cty.StringVal("wire-model"),
		"system_prompt": cty.StringVal("Research carefully."),
		"tolerations": cty.TupleVal([]cty.Value{
			cty.ObjectVal(map[string]cty.Value{
				"key": cty.StringVal("dedicated"), "operator": cty.StringVal("Exists"),
				"effect": cty.StringVal("BadEffect"),
			}),
		}),
		"artifact": cty.EmptyObjectVal,
		"retry":    cty.NullVal(cty.DynamicPseudoType),
	})
	_, err = researchspec.DecodeDynamicTask(invalid)
	require.ErrorContains(t, err, "effect")
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchBlockExportsReviseTriageGovernorAndTolerations(t *testing.T) {
	registerResearchV2SchemaBlocks()
	config := parseResearchConfig(t, `
model_provider "fast" {
  type     = "openai"
  endpoint = "https://fast.example.test"
}
research "static" "market" {
  model                    = "model"
  system_prompt            = "Research carefully."
  context_window           = 128000
  auto_compact_token_limit = 102400
  read_only_call_cap       = 8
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
	require.NoError(t, config.RunPlan())
	values := config.EvalContext().Variables["research"].GetAttr("static").GetAttr("market")
	assert.Equal(t, cty.NumberIntVal(128000), values.GetAttr("context_window"))
	assert.Equal(t, cty.NumberIntVal(102400), values.GetAttr("auto_compact_token_limit"))
	assert.Equal(t, cty.NumberIntVal(8), values.GetAttr("read_only_call_cap"))
	tolerations := values.GetAttr("tolerations")
	require.Equal(t, 2, tolerations.LengthInt())
	assert.Equal(t, "dedicated", tolerations.Index(cty.NumberIntVal(0)).GetAttr("key").AsString())

	qc := values.GetAttr("qc")
	require.Equal(t, 1, qc.LengthInt())
	revise := qc.Index(cty.NumberIntVal(0)).GetAttr("revise_triage")
	require.Equal(t, 1, revise.LengthInt())
	triage := revise.Index(cty.NumberIntVal(0))
	assertReference(t, triage.GetAttr("model_provider"), "model_provider.fast", "provider")
	assert.Equal(t, "triage-model", triage.GetAttr("model").AsString())
	assert.Equal(t, "low", triage.GetAttr("reasoning_effort").AsString())
	assert.Equal(t, "5500ms", triage.GetAttr("timeout").AsString())
	assert.Equal(t, cty.NumberIntVal(1024), triage.GetAttr("max_output_tokens"))
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestResearchBlockSerializesReviseTriageGovernorAndTolerationsInDeferredExpression(t *testing.T) {
	registerResearchV2SchemaBlocks()
	config := parseResearchConfig(t, `
fixture_tool "finish" {}

research "static" "source" {
  model             = "model"
  system_prompt     = "source"
  terminate_tool_id = fixture_tool.finish.id
}

research "static" "summary" {
  model                    = "model"
  system_prompt            = "summary"
  prompt                   = research.static.source.result
  context_window           = 32000
  auto_compact_token_limit = 16000
  read_only_call_cap       = 4
  tolerations = [
    { key = "dedicated", operator = "Equal", value = "research", effect = "NoSchedule" },
  ]
  qc {
    criteria = { accuracy = "be accurate" }
    revise_triage {
      model             = "triage-model"
      timeout           = "5500ms"
      max_output_tokens = 1024
    }
  }
}
`)
	require.NoError(t, config.RunPlan())
	value := config.EvalContext().Variables["research"].GetAttr("static").GetAttr("summary")
	assert.Equal(t, cty.NumberIntVal(32000), value.GetAttr("context_window"))
	assert.Equal(t, cty.NumberIntVal(16000), value.GetAttr("auto_compact_token_limit"))
	assert.Equal(t, cty.NumberIntVal(4), value.GetAttr("read_only_call_cap"))
	tolerations := value.GetAttr("tolerations")
	require.Equal(t, 1, tolerations.LengthInt())
	qc := value.GetAttr("qc")
	require.Equal(t, 1, qc.LengthInt())
	revise := qc.Index(cty.NumberIntVal(0)).GetAttr("revise_triage")
	require.Equal(t, 1, revise.LengthInt())
	triage := revise.Index(cty.NumberIntVal(0))
	assert.Equal(t, "triage-model", triage.GetAttr("model").AsString())
	assert.Equal(t, "5500ms", triage.GetAttr("timeout").AsString())
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestDeferredReviseTriagePreservesDynamicIteratorBinding(t *testing.T) {
	registerResearchV2SchemaBlocks()
	config := parseResearchConfig(t, `
fixture_tool "finish" {}

model_provider "fast" {
  type     = "openai"
  endpoint = "https://fast.example.test"
}

research "static" "seed" {
  model             = "seed-model"
  system_prompt     = "Produce the subject."
  terminate_tool_id = fixture_tool.finish.id
}

research "static" "summary" {
  model         = "model"
  system_prompt = "Summarize."
  prompt        = research.static.seed.result
  qc {
    criteria = { coverage = "Check coverage." }
    dynamic "revise_triage" {
      for_each = ["fast-model"]
      content {
        model = revise_triage.value
      }
    }
  }
}
`)
	require.NoError(t, config.RunPlan())
	blocks := golden.Blocks[*researchspec.ResearchBlock](config)
	require.Len(t, blocks, 2)
	var summary *researchspec.ResearchBlock
	for _, block := range blocks {
		if block.Name() == "summary" {
			summary = block
		}
	}
	require.NotNil(t, summary)
	expression := summary.DeferredTaskExpression()
	require.NotEmpty(t, expression)

	parsed, diagnostics := hclsyntax.ParseExpression([]byte(expression), "deferred.r42", hcl.InitialPos)
	require.False(t, diagnostics.HasErrors(), diagnostics.Error())
	evalContext := config.EvalContext().NewChild()
	evalContext.Variables = map[string]cty.Value{
		"research": cty.ObjectVal(map[string]cty.Value{
			"static": cty.ObjectVal(map[string]cty.Value{
				"seed": cty.ObjectVal(map[string]cty.Value{
					"result": cty.StringVal("seed result"),
				}),
			}),
		}),
	}
	task, diagnostics := parsed.Value(evalContext)
	require.False(t, diagnostics.HasErrors(), diagnostics.Error())
	decoded, err := researchspec.DecodeDynamicTask(task)
	require.NoError(t, err)
	require.NotNil(t, decoded.QC)
	require.NotNil(t, decoded.QC.ReviseTriage)
	require.NotNil(t, decoded.QC.ReviseTriage.Model)
	assert.Equal(t, "fast-model", *decoded.QC.ReviseTriage.Model)
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestDeferredReviseTriageRejectsInvalidShape(t *testing.T) {
	registerResearchV2SchemaBlocks()
	base := `
fixture_tool "finish" {}

model_provider "fast" {
  type     = "openai"
  endpoint = "https://fast.example.test"
}

research "static" "seed" {
  model             = "seed-model"
  system_prompt     = "Produce the subject."
  terminate_tool_id = fixture_tool.finish.id
}

research "static" "summary" {
  model         = "model"
  system_prompt = "Summarize."
  prompt        = research.static.seed.result
  qc {
    criteria = { coverage = "Check coverage." }
    %s
  }
}
`
	t.Run("retry subblock is rejected", func(t *testing.T) {
		config := parseResearchConfig(t, fmt.Sprintf(base, `
    revise_triage {
      retry {}
    }
`))
		require.ErrorContains(t, config.RunPlan(), "retry")
	})
	t.Run("label is rejected", func(t *testing.T) {
		config := parseResearchConfig(t, fmt.Sprintf(base, `revise_triage "named" {}`))
		require.ErrorContains(t, config.RunPlan(), "label")
	})
	t.Run("unknown attribute is rejected", func(t *testing.T) {
		config := parseResearchConfig(t, fmt.Sprintf(base, `revise_triage { unknown = "value" }`))
		require.ErrorContains(t, config.RunPlan(), "unknown")
	})
	t.Run("attribute form is rejected", func(t *testing.T) {
		config := parseResearchConfig(t, fmt.Sprintf(base, `revise_triage = {}`))
		require.ErrorContains(t, config.RunPlan(), "revise_triage")
	})
	t.Run("valid empty block still plans", func(t *testing.T) {
		config := parseResearchConfig(t, fmt.Sprintf(base, `revise_triage {}`))
		require.NoError(t, config.RunPlan())
	})
}

func TestDecodeDynamicTaskRejectsTypedNullToleration(t *testing.T) {
	t.Parallel()

	tolerationType := cty.Object(map[string]cty.Type{
		"key": cty.String, "operator": cty.String, "value": cty.String, "effect": cty.String,
	})
	task := cty.ObjectVal(map[string]cty.Value{
		"model":         cty.StringVal("model"),
		"system_prompt": cty.StringVal("Summarize."),
		"tolerations": cty.ListVal([]cty.Value{
			cty.NullVal(tolerationType),
		}),
		"artifact": cty.EmptyObjectVal,
		"retry":    cty.NullVal(cty.DynamicPseudoType),
	})

	_, err := researchspec.DecodeDynamicTask(task)
	require.ErrorContains(t, err, "tolerations[0]")
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestDeferredStaticResearchTolerationsOnlyTriggersDeferral(t *testing.T) {
	registerResearchV2SchemaBlocks()
	config := parseResearchConfig(t, `
fixture_tool "finish" {}

research "static" "seed" {
  model             = "seed-model"
  system_prompt     = "Produce the pool name."
  terminate_tool_id = fixture_tool.finish.id
}

research "static" "summary" {
  model         = "model"
  system_prompt = "Summarize."
  tolerations = [{
    key    = "pool"
    value  = research.static.seed.result
    effect = "NoSchedule"
  }]
}
`)
	require.NoError(t, config.RunPlan())
	blocks := golden.Blocks[*researchspec.ResearchBlock](config)
	require.Len(t, blocks, 2)
	var summary *researchspec.ResearchBlock
	for _, block := range blocks {
		if block.Name() == "summary" {
			summary = block
		}
	}
	require.NotNil(t, summary)
	expression := summary.DeferredTaskExpression()
	require.NotEmpty(t, expression)

	evaluate := func(t *testing.T, pool string) cty.Value {
		t.Helper()
		parsed, diagnostics := hclsyntax.ParseExpression([]byte(expression), "deferred.r42", hcl.InitialPos)
		require.False(t, diagnostics.HasErrors(), diagnostics.Error())
		evalContext := config.EvalContext().NewChild()
		evalContext.Variables = map[string]cty.Value{
			"research": cty.ObjectVal(map[string]cty.Value{
				"static": cty.ObjectVal(map[string]cty.Value{
					"seed": cty.ObjectVal(map[string]cty.Value{
						"result": cty.StringVal(pool),
					}),
				}),
			}),
		}
		value, diagnostics := parsed.Value(evalContext)
		require.False(t, diagnostics.HasErrors(), diagnostics.Error())
		return value
	}

	decoded, err := researchspec.DecodeDynamicTask(evaluate(t, "pool-a"))
	require.NoError(t, err)
	require.Len(t, decoded.Tolerations, 1)
	assert.Equal(t, researchspec.TolerationConfig{
		Key: "pool", Operator: "Equal", Value: "pool-a", Effect: "NoSchedule",
	}, decoded.Tolerations[0])

	_, err = researchspec.DecodeDynamicTask(evaluate(t, ""))
	require.ErrorContains(t, err, "tolerations[0]")
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestDeferredStaticResearchContextWindowOnlyTriggersDeferral(t *testing.T) {
	registerResearchV2SchemaBlocks()
	config := parseResearchConfig(t, `
fixture_tool "finish" {}

research "static" "seed" {
  model             = "seed-model"
  system_prompt     = "Produce the context-window size."
  terminate_tool_id = fixture_tool.finish.id
}

research "static" "summary" {
  model          = "model"
  system_prompt  = "Summarize."
  context_window = research.static.seed.result
}
`)
	require.NoError(t, config.RunPlan())
	blocks := golden.Blocks[*researchspec.ResearchBlock](config)
	require.Len(t, blocks, 2)
	var summary *researchspec.ResearchBlock
	for _, block := range blocks {
		if block.Name() == "summary" {
			summary = block
		}
	}
	require.NotNil(t, summary)
	expression := summary.DeferredTaskExpression()
	require.NotEmpty(t, expression)

	parsed, diagnostics := hclsyntax.ParseExpression([]byte(expression), "deferred.r42", hcl.InitialPos)
	require.False(t, diagnostics.HasErrors(), diagnostics.Error())
	evalContext := config.EvalContext().NewChild()
	evalContext.Variables = map[string]cty.Value{
		"research": cty.ObjectVal(map[string]cty.Value{
			"static": cty.ObjectVal(map[string]cty.Value{
				"seed": cty.ObjectVal(map[string]cty.Value{
					"result": cty.NumberIntVal(32000),
				}),
			}),
		}),
	}
	task, diagnostics := parsed.Value(evalContext)
	require.False(t, diagnostics.HasErrors(), diagnostics.Error())
	decoded, err := researchspec.DecodeDynamicTask(task)
	require.NoError(t, err)
	assert.Equal(t, 32000, decoded.ContextGovernor.ContextWindow)
}
