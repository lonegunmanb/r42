package executor_test

import (
	"path/filepath"
	"testing"

	"github.com/lonegunmanb/r42/internal/executor"
	modulespec "github.com/lonegunmanb/r42/internal/module/spec"
	internalplan "github.com/lonegunmanb/r42/internal/plan"
	researchspec "github.com/lonegunmanb/r42/internal/research/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func planModuleAndReload(t *testing.T, root string) *internalplan.Plan {
	t.Helper()
	researchConfig, err := executor.NewResearchConfig(root, executor.ResearchConfigOptions{Context: t.Context()})
	require.NoError(t, err)
	result, err := executor.RunResearchPlan(researchConfig)
	require.NoError(t, err)
	encoded, err := internalplan.Marshal(result.Saved)
	require.NoError(t, err)
	saved, err := internalplan.Unmarshal(encoded)
	require.NoError(t, err)
	return saved
}

func childPlan(t *testing.T, saved *internalplan.Plan) *internalplan.Plan {
	t.Helper()
	moduleNode := findNode(t, saved, "module.child")
	require.NotNil(t, moduleNode.Module)
	require.NotNil(t, moduleNode.Module.Plan)
	return moduleNode.Module.Plan
}

func assertPhaseHarnessSelection(t *testing.T, plan modulespec.ResearchPlan) {
	t.Helper()
	require.NotNil(t, plan.Harness)
	assert.Equal(t, "attestation", plan.Harness.Signature)
	require.NotNil(t, plan.CollectionPhase)
	assert.Equal(t, "harness.shared", plan.CollectionPhase.HarnessAddr)
	require.NotNil(t, plan.CollectionPhase.Harness)
	assert.Equal(t, "attestation", plan.CollectionPhase.Harness.Signature)
	require.NotNil(t, plan.CollectionQCPhase)
	assert.Equal(t, "harness.shared", plan.CollectionQCPhase.HarnessAddr)
	require.NotNil(t, plan.CollectionQCPhase.Harness)
	assert.Equal(t, "attestation", plan.CollectionQCPhase.Harness.Signature)
	require.NotNil(t, plan.QCPhase)
	assert.Equal(t, "harness.shared", plan.QCPhase.HarnessAddr)
	require.NotNil(t, plan.QCPhase.Harness)
	assert.Equal(t, "none", plan.QCPhase.Harness.Signature)
}

func assertDistinctProviderEndpoints(t *testing.T, plan modulespec.ResearchPlan) {
	t.Helper()
	require.NotNil(t, plan.Provider)
	require.NotNil(t, plan.CollectionProvider)
	assert.Equal(t, "https://root.example.test", plan.Provider.Endpoint)
	assert.Equal(t, "https://child.example.test", plan.CollectionProvider.Endpoint)
}

func TestPlanPhaseHarnessScopeSurvivesSnapshotAndDynamicResolve(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	child := filepath.Join(root, "child")
	writeModuleFile(t, root, `
harness "shared" {
  signature = "attestation"
}
module "child" {
  source = "./child"
}
`)
	writeModuleFile(t, child, `
harness "shared" {
  signature = "none"
}
research "static" "report" {
  model         = "model"
  system_prompt = "Prepare a report."
  collection {
    model = "model"
  }
  qc {
    criteria = { accuracy = "be accurate" }
    harness  = harness.shared
  }
}
research "static" "cleared" {
  model         = "model"
  system_prompt = "Prepare a report."
  collection {
    model   = "model"
    harness = null
  }
  qc {
    criteria = { accuracy = "be accurate" }
    harness  = null
  }
}
research "dynamic" "report" {
  tasks = [
    {
      model         = "model"
      system_prompt = "Prepare a report."
      collection = {
        model = "model"
      }
      qc = {
        criteria = { accuracy = "be accurate" }
        harness  = harness.shared
      }
    },
    {
      model         = "model"
      system_prompt = "Prepare a report."
      collection = {
        model   = "model"
        harness = null
      }
      qc = {
        criteria = { accuracy = "be accurate" }
        harness  = null
      }
    },
  ]
}
`)

	saved := planModuleAndReload(t, root)
	childSaved := childPlan(t, saved)

	staticPlan, err := modulespec.DecodeResearchPlan(findNode(t, childSaved, "research.static.report").Config)
	require.NoError(t, err)
	assertPhaseHarnessSelection(t, staticPlan)
	clearedPlan, err := modulespec.DecodeResearchPlan(findNode(t, childSaved, "research.static.cleared").Config)
	require.NoError(t, err)
	require.NotNil(t, clearedPlan.CollectionPhase)
	assert.Empty(t, clearedPlan.CollectionPhase.HarnessAddr)
	assert.Nil(t, clearedPlan.CollectionPhase.Harness)
	require.NotNil(t, clearedPlan.CollectionQCPhase)
	assert.Equal(t, "harness.shared", clearedPlan.CollectionQCPhase.HarnessAddr)
	assert.Equal(t, "attestation", clearedPlan.CollectionQCPhase.Harness.Signature)
	require.NotNil(t, clearedPlan.QCPhase)
	assert.Empty(t, clearedPlan.QCPhase.HarnessAddr)
	assert.Nil(t, clearedPlan.QCPhase.Harness)

	dynamicPlan, err := modulespec.DecodeDynamicResearchPlan(findNode(t, childSaved, "research.dynamic.report").Config)
	require.NoError(t, err)
	tasks, _, err := researchspec.DecodeDynamicTasks(dynamicPlan.Tasks)
	require.NoError(t, err)
	require.Len(t, tasks, 2)

	resolved, err := dynamicPlan.Resolve(tasks[0])
	require.NoError(t, err)
	assertPhaseHarnessSelection(t, resolved)

	cleared, err := dynamicPlan.Resolve(tasks[1])
	require.NoError(t, err)
	require.NotNil(t, cleared.CollectionPhase)
	assert.Empty(t, cleared.CollectionPhase.HarnessAddr)
	assert.Nil(t, cleared.CollectionPhase.Harness)
	require.NotNil(t, cleared.CollectionQCPhase)
	assert.Equal(t, "attestation", cleared.CollectionQCPhase.Harness.Signature)
	require.NotNil(t, cleared.QCPhase)
	assert.Empty(t, cleared.QCPhase.HarnessAddr)
	assert.Nil(t, cleared.QCPhase.Harness)
}

func TestPlanExplicitRootProviderInputIsNotShadowed(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	child := filepath.Join(root, "child")
	writeModuleFile(t, root, `
model_provider "primary" {
  type     = "openai"
  endpoint = "https://root.example.test"
}
module "child" {
  source        = "./child"
  root_provider = model_provider.primary
}
`)
	writeModuleFile(t, child, `
variable "root_provider" {
  type = any
}
model_provider "primary" {
  type     = "openai"
  endpoint = "https://child.example.test"
}
research "static" "report" {
  model          = "test-model"
  system_prompt  = "Prepare a report."
  model_provider = var.root_provider
  collection {
    model_provider = model_provider.primary
  }
}
research "dynamic" "report" {
  tasks = [
    {
      model          = "test-model"
      system_prompt  = "Prepare a report."
      model_provider = var.root_provider
      collection = {
        model_provider = model_provider.primary
      }
    },
  ]
}
`)

	saved := planModuleAndReload(t, root)
	childSaved := childPlan(t, saved)

	staticPlan, err := modulespec.DecodeResearchPlan(findNode(t, childSaved, "research.static.report").Config)
	require.NoError(t, err)
	assertDistinctProviderEndpoints(t, staticPlan)

	dynamicPlan, err := modulespec.DecodeDynamicResearchPlan(findNode(t, childSaved, "research.dynamic.report").Config)
	require.NoError(t, err)
	tasks, _, err := researchspec.DecodeDynamicTasks(dynamicPlan.Tasks)
	require.NoError(t, err)
	require.Len(t, tasks, 1)

	resolved, err := dynamicPlan.Resolve(tasks[0])
	require.NoError(t, err)
	assertDistinctProviderEndpoints(t, resolved)
}
