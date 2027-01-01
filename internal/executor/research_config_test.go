package executor_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/lonegunmanb/r42/internal/config"
	"github.com/lonegunmanb/r42/internal/executor"
	"github.com/lonegunmanb/r42/internal/harness"
	modulespec "github.com/lonegunmanb/r42/internal/module/spec"
	internalplan "github.com/lonegunmanb/r42/internal/plan"
	researchspec "github.com/lonegunmanb/r42/internal/research/spec"
	"github.com/lonegunmanb/r42/internal/sandbox"
	corespec "github.com/lonegunmanb/r42/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeModuleFile(t *testing.T, directory, source string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(directory, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(directory, "main.r42.hcl"), []byte(source), 0o600))
}

func planModule(t *testing.T, directory string) modulespec.Plan {
	t.Helper()
	researchConfig, err := executor.NewResearchConfig(directory, executor.ResearchConfigOptions{Context: t.Context()})
	require.NoError(t, err)
	planned, err := executor.RunResearchPlan(researchConfig)
	require.NoError(t, err)
	return planned.Plan
}

func findNode(t *testing.T, plan *internalplan.Plan, address string) internalplan.NodeSpec {
	t.Helper()
	require.NotNil(t, plan)
	for _, node := range plan.Nodes() {
		if node.Address == address {
			return node
		}
	}
	require.FailNowf(t, "node not found", "address %s", address)
	return internalplan.NodeSpec{}
}

func nestedModulePlan(t *testing.T, plan *internalplan.Plan, moduleAddress string) *internalplan.Plan {
	t.Helper()
	node := findNode(t, plan, moduleAddress)
	require.NotNil(t, node.Module)
	require.NotNil(t, node.Module.Plan)
	return node.Module.Plan
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestPostRootPlanV1ZeroDeclarationBindsImplicitDefaults(t *testing.T) {
	directory := t.TempDir()
	writeModuleFile(t, directory, `
external_tool "finish" {
  description = "Finish the research task"
  program     = ["finish", "--json"]
  input_type  = object({})
  output_type = string
}

research "static" "source" {
  model             = "test-model"
  system_prompt     = "Collect evidence."
  terminate_tool_id = external_tool.finish.id
}

research "static" "deferred" {
  model         = "test-model"
  system_prompt = "Summarize evidence."
  prompt        = research.static.source.result
}

research "dynamic" "tasks" {
  tasks = [
    {
      model         = "test-model"
      system_prompt = "Dynamic task."
    },
  ]
}
`)

	planned := planModule(t, directory)

	staticNode := findNode(t, planned.Saved, "research.static.source")
	staticPlan, err := modulespec.DecodeResearchPlan(staticNode.Config)
	require.NoError(t, err)
	require.NotNil(t, staticPlan.Sandbox)
	assert.Equal(t, config.ImplicitHostSandboxAddress, staticPlan.Sandbox.Address)
	assert.Equal(t, "host", staticPlan.Sandbox.Runtime)
	require.NotNil(t, staticPlan.Harness)
	assert.Equal(t, config.ImplicitCopilotAddress, staticPlan.Harness.Address)
	assert.True(t, staticPlan.Harness.LocalDiscovery)
	require.NotNil(t, staticPlan.CollectionPhase)
	require.NotNil(t, staticPlan.CollectionQCPhase)

	deferredNode := findNode(t, planned.Saved, "research.static.deferred")
	deferredPlan, err := modulespec.DecodeResearchPlan(deferredNode.Config)
	require.NoError(t, err)
	assert.NotEmpty(t, deferredPlan.Expression)
	assert.Contains(t, deferredPlan.Sandboxes, config.ImplicitHostSandboxAddress)
	assert.Contains(t, deferredPlan.Harnesses, config.ImplicitCopilotAddress)
	resolvedDeferred, err := deferredPlan.Resolve(researchspec.Config{
		Model: "test-model", SystemPrompt: "Summarize evidence.",
	})
	require.NoError(t, err)
	require.NotNil(t, resolvedDeferred.Sandbox)
	assert.Equal(t, sandbox.ImplicitHostSandboxSpec().Address, resolvedDeferred.Sandbox.Address)
	require.NotNil(t, resolvedDeferred.Harness)
	assert.Equal(t, harness.ImplicitCopilotHarnessSpec().Address, resolvedDeferred.Harness.Address)

	dynamicNode := findNode(t, planned.Saved, "research.dynamic.tasks")
	dynamicPlan, err := modulespec.DecodeDynamicResearchPlan(dynamicNode.Config)
	require.NoError(t, err)
	assert.Contains(t, dynamicPlan.Sandboxes, config.ImplicitHostSandboxAddress)
	assert.Contains(t, dynamicPlan.Harnesses, config.ImplicitCopilotAddress)
	tasks, _, err := researchspec.DecodeDynamicTasks(dynamicPlan.Tasks)
	require.NoError(t, err)
	require.Len(t, tasks, 1)
	resolvedTask, err := dynamicPlan.Resolve(tasks[0])
	require.NoError(t, err)
	require.NotNil(t, resolvedTask.Sandbox)
	assert.Equal(t, config.ImplicitHostSandboxAddress, resolvedTask.Sandbox.Address)
	require.NotNil(t, resolvedTask.Harness)
	assert.Equal(t, config.ImplicitCopilotAddress, resolvedTask.Harness.Address)
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestPostRootPlanDeclarationOrderIndependenceBindsSingleDefaults(t *testing.T) {
	root := t.TempDir()
	child := filepath.Join(root, "child")
	writeModuleFile(t, child, `
research "static" "inner" {
  model         = "test-model"
  system_prompt = "Child research."
}
`)
	writeModuleFile(t, root, `
research "static" "first" {
  model         = "test-model"
  system_prompt = "Root research."
}

module "child" {
  source = "./child"
}

sandbox "docker" {
  runtime = "docker"
  image   = "alpine:3"
}

harness "copilot" {}

model_provider "primary" {
  type     = "openai"
  endpoint = "https://primary.example.test"
}
`)

	planned := planModule(t, root)
	assertDefaults := func(t *testing.T, plan modulespec.ResearchPlan) {
		t.Helper()
		require.NotNil(t, plan.Sandbox)
		assert.Equal(t, "sandbox.docker", plan.Sandbox.Address)
		require.NotNil(t, plan.Harness)
		assert.Equal(t, "harness.copilot", plan.Harness.Address)
		require.NotNil(t, plan.Provider)
		assert.Equal(t, "https://primary.example.test", plan.Provider.Endpoint)
		assert.Equal(t, []string{"harness.copilot"}, plan.RootDefaultsCatalog.HarnessAddrs)
		assert.Equal(t, []string{"sandbox.docker"}, plan.RootDefaultsCatalog.SandboxAddrs)
		assert.Equal(t, []string{"model_provider.primary"}, plan.RootDefaultsCatalog.ProviderAddrs)
	}

	rootPlan, err := modulespec.DecodeResearchPlan(findNode(t, planned.Saved, "research.static.first").Config)
	require.NoError(t, err)
	assertDefaults(t, rootPlan)

	childSaved := planned.Modules["child"].Saved
	require.NotNil(t, childSaved)
	childPlan, err := modulespec.DecodeResearchPlan(findNode(t, childSaved, "research.static.inner").Config)
	require.NoError(t, err)
	assertDefaults(t, childPlan)

	nested := nestedModulePlan(t, planned.Saved, "module.child")
	nestedPlan, err := modulespec.DecodeResearchPlan(findNode(t, nested, "research.static.inner").Config)
	require.NoError(t, err)
	assertDefaults(t, nestedPlan)
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestPostRootPlanNestedModulesInheritRootExecution(t *testing.T) {
	root := t.TempDir()
	modA := filepath.Join(root, "modA")
	modB := filepath.Join(modA, "modB")
	writeModuleFile(t, modB, `
research "static" "deep" {
  model         = "test-model"
  system_prompt = "Deep research."
}
`)
	writeModuleFile(t, modA, `
module "modB" {
  source = "./modB"
}
`)
	writeModuleFile(t, root, `
sandbox "docker" {
  runtime = "docker"
  image   = "alpine:3"
}

harness "copilot" {}

model_provider "primary" {
  type     = "openai"
  endpoint = "https://primary.example.test"
  api_key  = "secret"
}

module "modA" {
  source = "./modA"
}
`)

	planned := planModule(t, root)
	modAPlan := nestedModulePlan(t, planned.Saved, "module.modA")
	modBPlan := nestedModulePlan(t, modAPlan, "module.modB")
	node := findNode(t, modBPlan, "research.static.deep")
	deepPlan, err := modulespec.DecodeResearchPlan(node.Config)
	require.NoError(t, err)
	require.NotNil(t, deepPlan.Sandbox)
	assert.Equal(t, "sandbox.docker", deepPlan.Sandbox.Address)
	require.NotNil(t, deepPlan.Harness)
	assert.Equal(t, "harness.copilot", deepPlan.Harness.Address)
	require.NotNil(t, deepPlan.Provider)
	assert.Equal(t, "https://primary.example.test", deepPlan.Provider.Endpoint)
	assert.True(t, corespec.IsSensitive(node.Config))

	moduleHierarchy := planned.Modules["modA"]
	require.NotNil(t, moduleHierarchy.Saved)
	hierarchyModB, ok := moduleHierarchy.Modules["modB"]
	require.True(t, ok)
	require.NotNil(t, hierarchyModB.Saved)
	hierarchyNode := findNode(t, hierarchyModB.Saved, "research.static.deep")
	assert.Equal(t, node.Config, hierarchyNode.Config)
	hierarchyPlan, err := modulespec.DecodeResearchPlan(hierarchyNode.Config)
	require.NoError(t, err)
	assert.Equal(t, deepPlan.Sandbox, hierarchyPlan.Sandbox)
	assert.Equal(t, deepPlan.Harness, hierarchyPlan.Harness)
	assert.Equal(t, deepPlan.Provider, hierarchyPlan.Provider)
	assert.True(t, corespec.IsSensitive(hierarchyNode.Config))
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestPostRootPlanCrossModuleExplicitReferencesAndSensitivity(t *testing.T) {
	root := t.TempDir()
	modA := filepath.Join(root, "modA")
	modB := filepath.Join(modA, "modB")
	writeModuleFile(t, modB, `
variable "sandbox_ref" {
  type = any
}

variable "provider_ref" {
  type = any
}

research "static" "deep" {
  model          = "test-model"
  system_prompt  = "Deep research."
  sandbox        = var.sandbox_ref
  model_provider = var.provider_ref
}
`)
	writeModuleFile(t, modA, `
variable "sandbox_ref" {
  type = any
}

variable "provider_ref" {
  type = any
}

module "modB" {
  source       = "./modB"
  sandbox_ref  = var.sandbox_ref
  provider_ref = var.provider_ref
}
`)
	writeModuleFile(t, root, `
sandbox "a" {
  runtime = "docker"
  image   = "alpine:3"
}

sandbox "b" {
  runtime = "docker"
  image   = "alpine:3"
}

harness "copilot" {}

model_provider "a" {
  type     = "openai"
  endpoint = "https://a.example.test"
  api_key  = "secret"
}

model_provider "b" {
  type     = "openai"
  endpoint = "https://b.example.test"
}

module "modA" {
  source       = "./modA"
  sandbox_ref  = sandbox.a
  provider_ref = model_provider.a
}
`)

	planned := planModule(t, root)
	modAPlan := nestedModulePlan(t, planned.Saved, "module.modA")
	modBPlan := nestedModulePlan(t, modAPlan, "module.modB")
	node := findNode(t, modBPlan, "research.static.deep")
	deepPlan, err := modulespec.DecodeResearchPlan(node.Config)
	require.NoError(t, err)
	require.NotNil(t, deepPlan.Sandbox)
	assert.Equal(t, "sandbox.a", deepPlan.Sandbox.Address)
	require.NotNil(t, deepPlan.Harness)
	assert.Equal(t, "harness.copilot", deepPlan.Harness.Address)
	require.NotNil(t, deepPlan.Provider)
	assert.Equal(t, "https://a.example.test", deepPlan.Provider.Endpoint)
	require.NotNil(t, deepPlan.Provider.APIKey)
	assert.Equal(t, "secret", *deepPlan.Provider.APIKey)
	assert.True(t, corespec.IsSensitive(node.Config))
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestPostRootPlanRejectsMultipleUnsetCandidates(t *testing.T) {
	root := t.TempDir()
	child := filepath.Join(root, "child")
	writeModuleFile(t, child, `
research "static" "inner" {
  model         = "test-model"
  system_prompt = "Child research."
}
`)
	writeModuleFile(t, root, `
sandbox "a" {
  runtime = "docker"
  image   = "alpine:3"
}

sandbox "b" {
  runtime = "docker"
  image   = "alpine:3"
}

module "child" {
  source = "./child"
}
`)

	researchConfig, err := executor.NewResearchConfig(root, executor.ResearchConfigOptions{Context: t.Context()})
	require.NoError(t, err)
	_, err = executor.RunResearchPlan(researchConfig)
	require.ErrorContains(t, err, "sandbox must be explicitly specified when multiple sandbox blocks are declared")
	require.ErrorContains(t, err, "sandbox.a, sandbox.b")
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestPostRootPlanCollectionBlockKeepsFlatProviderOverride(t *testing.T) {
	directory := t.TempDir()
	writeModuleFile(t, directory, `
sandbox "host" {
  runtime = "host"
}

harness "copilot" {}

model_provider "research" {
  type     = "openai"
  endpoint = "https://research.example.test"
}

model_provider "collection" {
  type     = "openai"
  endpoint = "https://collection.example.test"
}

research "static" "source" {
  model                     = "research-model"
  system_prompt             = "Collect evidence."
  model_provider            = model_provider.research
  collection_model_provider = model_provider.collection
  collection {
    model = "collector-v2"
  }
}

research "static" "cleared" {
  model                     = "research-model"
  system_prompt             = "Collect evidence."
  model_provider            = model_provider.research
  collection_model_provider = null
  collection {
    model = "collector-v3"
  }
}
`)

	planned := planModule(t, directory)
	node := findNode(t, planned.Saved, "research.static.source")
	decoded, err := modulespec.DecodeResearchPlan(node.Config)
	require.NoError(t, err)
	require.NotNil(t, decoded.Provider)
	assert.Equal(t, "https://research.example.test", decoded.Provider.Endpoint)
	require.NotNil(t, decoded.CollectionProvider)
	assert.Equal(t, "https://collection.example.test", decoded.CollectionProvider.Endpoint)
	require.NotNil(t, decoded.CollectionPhase)
	assert.Equal(t, "model_provider.collection", decoded.CollectionPhase.ModelProviderAddr)
	assert.Equal(t, "collector-v2", decoded.CollectionPhase.Model)

	clearedNode := findNode(t, planned.Saved, "research.static.cleared")
	cleared, err := modulespec.DecodeResearchPlan(clearedNode.Config)
	require.NoError(t, err)
	assert.Nil(t, cleared.CollectionProvider)
	require.NotNil(t, cleared.CollectionPhase)
	assert.Empty(t, cleared.CollectionPhase.ModelProviderAddr)
	assert.Equal(t, "collector-v3", cleared.CollectionPhase.Model)
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestPostRootPlanSingleValueBlocksExposeAttributesInEvalContext(t *testing.T) {
	directory := t.TempDir()
	writeModuleFile(t, directory, `
sandbox "docker" {
  runtime = "docker"
  image   = "alpine:3"
}

harness "copilot" {
  signature = "attestation"
}

output "sandbox_runtime" {
  value = sandbox.docker.runtime
}

output "harness_signature" {
  value = harness.copilot.signature
}
`)

	planned := planModule(t, directory)
	assert.Equal(t, "docker", planned.Outputs["sandbox_runtime"].Value.AsString())
	assert.Equal(t, "attestation", planned.Outputs["harness_signature"].Value.AsString())
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestPostRootPlanScopesRootDefaultsSeparatelyFromLocalDeclarations(t *testing.T) {
	root := t.TempDir()
	child := filepath.Join(root, "child")
	writeModuleFile(t, child, `
sandbox "shared" {
  runtime = "host"
}

harness "shared" {
  signature = "none"
}

model_provider "primary" {
  type     = "openai"
  endpoint = "https://child.example.test"
}

research "static" "unset" {
  model         = "unset-model"
  system_prompt = "Inherit Root defaults."
  collection {
    model = "collector-unset"
  }
  qc {
    criteria = { accuracy = "be accurate" }
  }
}

research "static" "local" {
  model          = "local-model"
  system_prompt  = "Use local explicit specs."
  sandbox        = sandbox.shared
  harness        = harness.shared
  model_provider = model_provider.primary
  collection {
    harness        = harness.shared
    model_provider = model_provider.primary
    model          = "collector-local"
  }
  collection_qc {
    harness        = harness.shared
    model_provider = model_provider.primary
  }
  qc {
    criteria       = { accuracy = "be accurate" }
    harness        = harness.shared
    model_provider = model_provider.primary
  }
}

research "dynamic" "tasks" {
  tasks = [
    {
      model         = "dynamic-unset"
      system_prompt = "Inherit Root defaults."
      collection = {
        model = "dynamic-collector-unset"
      }
    },
    {
      model          = "dynamic-local"
      system_prompt  = "Use local explicit specs."
      sandbox        = sandbox.shared
      harness        = harness.shared
      model_provider = model_provider.primary
      collection = {
        harness        = harness.shared
        model_provider = model_provider.primary
        model          = "dynamic-collector-local"
      }
    },
  ]
}
`)
	writeModuleFile(t, root, `
sandbox "shared" {
  runtime = "docker"
  image   = "root:latest"
}

harness "shared" {
  signature = "attestation"
}

model_provider "primary" {
  type     = "openai"
  endpoint = "https://root.example.test"
}

module "child" {
  source = "./child"
}
`)

	planned := planModule(t, root)
	childSaved := planned.Modules["child"].Saved
	require.NotNil(t, childSaved)

	assertPlan := func(t *testing.T, plan modulespec.ResearchPlan, endpoint, runtime, signature string) {
		t.Helper()
		require.NotNil(t, plan.Sandbox)
		assert.Equal(t, runtime, plan.Sandbox.Runtime)
		require.NotNil(t, plan.Harness)
		assert.Equal(t, signature, plan.Harness.Signature)
		require.NotNil(t, plan.Provider)
		assert.Equal(t, endpoint, plan.Provider.Endpoint)
		require.NotNil(t, plan.CollectionProvider)
		assert.Equal(t, endpoint, plan.CollectionProvider.Endpoint)
		require.NotNil(t, plan.CollectionQCProvider)
		assert.Equal(t, endpoint, plan.CollectionQCProvider.Endpoint)
		require.NotNil(t, plan.CollectionPhase)
		assert.Equal(t, "model_provider.primary", plan.CollectionPhase.ModelProviderAddr)
		assert.Equal(t, "harness.shared", plan.CollectionPhase.HarnessAddr)
		require.NotNil(t, plan.CollectionQCPhase)
		assert.Equal(t, "model_provider.primary", plan.CollectionQCPhase.ModelProviderAddr)
		assert.Equal(t, "harness.shared", plan.CollectionQCPhase.HarnessAddr)
		if plan.QCPhase != nil {
			assert.Equal(t, "model_provider.primary", plan.QCPhase.ModelProviderAddr)
			assert.Equal(t, "harness.shared", plan.QCPhase.HarnessAddr)
		}
	}

	unsetPlan, err := modulespec.DecodeResearchPlan(findNode(t, childSaved, "research.static.unset").Config)
	require.NoError(t, err)
	assertPlan(t, unsetPlan, "https://root.example.test", "docker", "attestation")
	assert.Equal(t, "collector-unset", unsetPlan.CollectionPhase.Model)

	localPlan, err := modulespec.DecodeResearchPlan(findNode(t, childSaved, "research.static.local").Config)
	require.NoError(t, err)
	assertPlan(t, localPlan, "https://child.example.test", "host", "none")
	assert.Equal(t, "collector-local", localPlan.CollectionPhase.Model)
	require.NotNil(t, localPlan.QCProvider)
	assert.Equal(t, "https://child.example.test", localPlan.QCProvider.Endpoint)
	require.NotNil(t, localPlan.CollectionQCProvider)
	assert.Equal(t, "https://child.example.test", localPlan.CollectionQCProvider.Endpoint)

	dynamicPlan, err := modulespec.DecodeDynamicResearchPlan(findNode(t, childSaved, "research.dynamic.tasks").Config)
	require.NoError(t, err)
	tasks, _, err := researchspec.DecodeDynamicTasks(dynamicPlan.Tasks)
	require.NoError(t, err)
	require.Len(t, tasks, 2)

	resolvedUnset, err := dynamicPlan.Resolve(tasks[0])
	require.NoError(t, err)
	assertPlan(t, resolvedUnset, "https://root.example.test", "docker", "attestation")
	assert.Equal(t, "dynamic-collector-unset", resolvedUnset.CollectionPhase.Model)

	resolvedLocal, err := dynamicPlan.Resolve(tasks[1])
	require.NoError(t, err)
	assertPlan(t, resolvedLocal, "https://child.example.test", "host", "none")
	assert.Equal(t, "dynamic-collector-local", resolvedLocal.CollectionPhase.Model)
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestPostRootPlanRejectsMissingPhaseHarnesses(t *testing.T) {
	phaseBodies := []struct {
		name string
		body string
	}{
		{name: "collection", body: "collection {\n    harness = var.phase_harness\n  }"},
		{name: "collection qc", body: "collection_qc {\n    harness = var.phase_harness\n  }"},
		{name: "qc", body: "qc {\n    criteria = { accuracy = \"be accurate\" }\n    harness = var.phase_harness\n  }"},
	}

	for _, phase := range phaseBodies {
		t.Run(phase.name, func(t *testing.T) {
			root := t.TempDir()
			child := filepath.Join(root, "child")
			writeModuleFile(t, child, `
variable "phase_harness" {
  type = any
}

research "static" "source" {
  model         = "test-model"
  system_prompt = "Research."
  `+phase.body+`
}
`)
			writeModuleFile(t, root, `
harness "declared" {
  signature = "attestation"
}

module "child" {
  source         = "./child"
  phase_harness  = { kind = "harness", address = "harness.missing" }
}
`)

			researchConfig, err := executor.NewResearchConfig(root, executor.ResearchConfigOptions{Context: t.Context()})
			require.NoError(t, err)
			_, err = executor.RunResearchPlan(researchConfig)
			require.ErrorContains(t, err, phase.name+` harness "harness.missing" was not planned`)
		})
	}

	t.Run("declared root harness succeeds", func(t *testing.T) {
		root := t.TempDir()
		child := filepath.Join(root, "child")
		writeModuleFile(t, child, `
variable "phase_harness" {
  type = any
}

research "static" "source" {
  model         = "test-model"
  system_prompt = "Research."
  collection {
    harness = var.phase_harness
  }
  collection_qc {
    harness = var.phase_harness
  }
  qc {
    criteria = { accuracy = "be accurate" }
    harness  = var.phase_harness
  }
}
`)
		writeModuleFile(t, root, `
harness "declared" {
  signature = "attestation"
}

module "child" {
  source        = "./child"
  phase_harness = { kind = "harness", address = "harness.declared" }
}
`)

		planned := planModule(t, root)
		childSaved := planned.Modules["child"].Saved
		require.NotNil(t, childSaved)
		decoded, err := modulespec.DecodeResearchPlan(findNode(t, childSaved, "research.static.source").Config)
		require.NoError(t, err)
		assert.Equal(t, "harness.declared", decoded.CollectionPhase.HarnessAddr)
		assert.Equal(t, "harness.declared", decoded.CollectionQCPhase.HarnessAddr)
		require.NotNil(t, decoded.QCPhase)
		assert.Equal(t, "harness.declared", decoded.QCPhase.HarnessAddr)
	})
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestPostRootPlanHarnessOptionSensitivitySurvivesSavedPlanRoundTrip(t *testing.T) {
	t.Run("root harness", func(t *testing.T) {
		root := t.TempDir()
		child := filepath.Join(root, "child")
		writeModuleFile(t, child, `
research "static" "source" {
  model         = "test-model"
  system_prompt = "Research."
}
`)
		writeModuleFile(t, root, `
variable "secret_token" {
  type      = string
  default   = "root-secret"
  sensitive = true
}

harness "sensitive" {
  options = {
    token = var.secret_token
  }
}

module "child" {
  source = "./child"
}
`)

		planned := planModule(t, root)
		loaded := roundTripPlan(t, planned.Saved)
		childSaved := nestedModulePlan(t, loaded, "module.child")
		node := findNode(t, childSaved, "research.static.source")
		assert.True(t, corespec.IsSensitive(node.Config))
		assert.True(t, corespec.IsSensitive(node.Config.GetAttr("payload")))
	})

	t.Run("local harness", func(t *testing.T) {
		root := t.TempDir()
		child := filepath.Join(root, "child")
		writeModuleFile(t, child, `
variable "secret_token" {
  type      = string
  default   = "local-secret"
  sensitive = true
}

harness "sensitive" {
  options = {
    token = var.secret_token
  }
}

research "static" "source" {
  model         = "test-model"
  system_prompt = "Research."
  harness       = harness.sensitive
}
`)
		writeModuleFile(t, root, `
module "child" {
  source = "./child"
}
`)

		planned := planModule(t, root)
		loaded := roundTripPlan(t, planned.Saved)
		childSaved := nestedModulePlan(t, loaded, "module.child")
		node := findNode(t, childSaved, "research.static.source")
		assert.True(t, corespec.IsSensitive(node.Config))
		assert.True(t, corespec.IsSensitive(node.Config.GetAttr("payload")))
	})

	t.Run("unmarked control", func(t *testing.T) {
		root := t.TempDir()
		child := filepath.Join(root, "child")
		writeModuleFile(t, child, `
research "static" "source" {
  model         = "test-model"
  system_prompt = "Research."
}
`)
		writeModuleFile(t, root, `
harness "public" {
  options = {
    token = "public"
  }
}

module "child" {
  source = "./child"
}
`)

		planned := planModule(t, root)
		loaded := roundTripPlan(t, planned.Saved)
		childSaved := nestedModulePlan(t, loaded, "module.child")
		node := findNode(t, childSaved, "research.static.source")
		assert.False(t, corespec.IsSensitive(node.Config))
	})
}

func roundTripPlan(t *testing.T, planned *internalplan.Plan) *internalplan.Plan {
	t.Helper()
	encoded, err := internalplan.Marshal(planned)
	require.NoError(t, err)
	loaded, err := internalplan.Unmarshal(encoded)
	require.NoError(t, err)
	return loaded
}
