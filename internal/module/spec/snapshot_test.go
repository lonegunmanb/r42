package spec

import (
	"encoding/json"
	"maps"
	"testing"
	"time"

	"github.com/lonegunmanb/r42/internal/config"
	"github.com/lonegunmanb/r42/internal/harness"
	"github.com/lonegunmanb/r42/internal/provider"
	researchspec "github.com/lonegunmanb/r42/internal/research/spec"
	"github.com/lonegunmanb/r42/internal/sandbox"
	corespec "github.com/lonegunmanb/r42/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zclconf/go-cty/cty"
	ctyjson "github.com/zclconf/go-cty/cty/json"
)

func testRootExecution() RootExecutionSnapshot {
	apiKey := "secret"
	return RootExecutionSnapshot{
		Catalog: config.RootDefaultsCatalog{
			HarnessAddrs:  []string{"harness.copilot"},
			SandboxAddrs:  []string{"sandbox.docker"},
			ProviderAddrs: []string{"model_provider.primary"},
		},
		Providers: map[string]*provider.Config{
			"model_provider.primary": {
				Type:     provider.TypeOpenAI,
				Endpoint: "https://primary.example.test",
				APIKey:   &apiKey,
			},
		},
		Sandboxes: map[string]sandbox.Spec{
			"sandbox.docker":                  {Address: "sandbox.docker", Name: "docker", Runtime: "docker", Image: "alpine", Network: "bridge"},
			config.ImplicitHostSandboxAddress: sandbox.ImplicitHostSandboxSpec(),
		},
		Harnesses: map[string]harness.Spec{
			"harness.copilot":             {Address: "harness.copilot", Name: "copilot", LocalDiscovery: true},
			config.ImplicitCopilotAddress: harness.ImplicitCopilotHarnessSpec(),
		},
	}
}

func copilotPhaseSpec(harnessScope, providerAddr, model string) *PhaseExecutionSpec {
	return &PhaseExecutionSpec{
		HarnessAddr:       "harness.copilot",
		HarnessScope:      harnessScope,
		Harness:           &harness.Spec{Address: "harness.copilot", Name: "copilot", LocalDiscovery: true},
		ModelProviderAddr: providerAddr,
		Model:             model,
	}
}

func refValue(t *testing.T, kind, address string) cty.Value {
	t.Helper()
	return cty.ObjectVal(map[string]cty.Value{
		"address": cty.StringVal(address),
		"kind":    cty.StringVal(kind),
	})
}

func TestFinalizeResearchSnapshotResolvesAndRoundTripsExecutionFields(t *testing.T) {
	t.Parallel()

	initial := researchSnapshot{
		Model:                  "test-model",
		Profile:                "test-model",
		SystemPrompt:           "Research.",
		MaxProtocolAttempts:    researchspec.DefaultMaxProtocolAttempts,
		CollectionBatchSize:    researchspec.DefaultCollectionBatchSize,
		CollectionBatchSizeSet: false,
		SandboxRef:             config.OptionalRef{State: config.RefAddress, Address: "sandbox.docker"},
		HarnessRef:             config.OptionalRef{State: config.RefAddress, Address: "harness.copilot"},
		ModelProviderRef:       config.OptionalRef{State: config.RefAddress, Address: "model_provider.primary"},
		Collection:             &collectionSnapshot{Model: ptrString("collection-model")},
		CollectionQC:           &collectionQCSnapshot{Model: ptrString("collection-qc-model")},
		QC:                     &qcSnapshot{Criteria: map[string]string{"coverage": "Cover."}, MaxRounds: 2},
		Providers:              map[string]*providerSnapshot{},
		Artifacts:              nil,
		Starlark:               researchspec.DefaultStarlarkConfig(),
	}

	encoded, err := json.Marshal(initial)
	require.NoError(t, err)
	value := cty.ObjectVal(map[string]cty.Value{
		"model":   cty.StringVal("test-model"),
		"payload": cty.StringVal(string(encoded)),
	})

	finalized, err := FinalizeResearchSnapshot(value, testRootExecution())
	require.NoError(t, err)
	assert.True(t, corespec.IsSensitive(finalized), "newly bound root provider secret must mark the snapshot sensitive")

	decoded, err := DecodeResearchPlan(finalized)
	require.NoError(t, err)
	require.NotNil(t, decoded.Sandbox)
	assert.Equal(t, "sandbox.docker", decoded.Sandbox.Address)
	assert.Equal(t, "docker", decoded.Sandbox.Runtime)
	require.NotNil(t, decoded.Harness)
	assert.Equal(t, "harness.copilot", decoded.Harness.Address)
	require.NotNil(t, decoded.Provider)
	assert.Equal(t, "https://primary.example.test", decoded.Provider.Endpoint)
	assert.Equal(t, "secret", *decoded.Provider.APIKey)
	require.NotNil(t, decoded.CollectionProvider)
	assert.Equal(t, "https://primary.example.test", decoded.CollectionProvider.Endpoint)
	require.NotNil(t, decoded.CollectionQCProvider)
	assert.Equal(t, "https://primary.example.test", decoded.CollectionQCProvider.Endpoint)
	require.NotNil(t, decoded.QCProvider)
	assert.Equal(t, "https://primary.example.test", decoded.QCProvider.Endpoint)
	assert.Equal(t, config.RefAddress, decoded.Config.SandboxRef.State)
	assert.Equal(t, "sandbox.docker", decoded.Config.SandboxRef.Address)
	require.NotNil(t, decoded.Config.Collection)
	assert.Equal(t, "collection-model", *decoded.Config.Collection.Model)
	assert.Equal(t, copilotPhaseSpec("", "model_provider.primary", "collection-model"), decoded.CollectionPhase)
	assert.Equal(t, copilotPhaseSpec("", "model_provider.primary", "collection-qc-model"), decoded.CollectionQCPhase)
	assert.Equal(t, copilotPhaseSpec("", "model_provider.primary", "test-model"), decoded.QCPhase)

	roundTrippedSnapshot, err := decodeResearchSnapshotPayload(decodedSnapshotValue(t, finalized))
	require.NoError(t, err)
	reencoded, err := encodeResearchSnapshot(roundTrippedSnapshot, cty.StringVal("test-model"), corespec.IsSensitive(finalized))
	require.NoError(t, err)
	redecoded, err := DecodeResearchPlan(reencoded)
	require.NoError(t, err)
	assert.Equal(t, decoded.Sandbox.Address, redecoded.Sandbox.Address)
	assert.Equal(t, decoded.Harness.Address, redecoded.Harness.Address)
	assert.Equal(t, decoded.CollectionPhase, redecoded.CollectionPhase)
	assert.Equal(t, decoded.QCPhase, redecoded.QCPhase)
	assert.Equal(t, decoded.Provider.APIKey, redecoded.Provider.APIKey)
}

func decodedSnapshotValue(t *testing.T, value cty.Value) cty.Value {
	t.Helper()
	return value
}

func ptrString(value string) *string {
	return &value
}

func TestDecodeLegacyV1SnapshotsWithoutV2Keys(t *testing.T) {
	t.Parallel()

	planned, err := DecodeResearchPlan(cty.ObjectVal(map[string]cty.Value{
		"model": cty.StringVal("legacy-model"),
		"payload": cty.StringVal(
			`{"model":"legacy-model","system_prompt":"Research.","max_protocol_attempts":1,"artifacts":[],"starlark":{}}`,
		),
	}))
	require.NoError(t, err)
	assert.Nil(t, planned.Sandbox)
	assert.Nil(t, planned.Harness)
	assert.Nil(t, planned.CollectionPhase)
	assert.Nil(t, planned.QCPhase)
	assert.Equal(t, config.RefUnset, planned.Config.SandboxRef.State)
	assert.Equal(t, config.RefUnset, planned.Config.HarnessRef.State)
	assert.Equal(t, config.RefUnset, planned.Config.ModelProviderRef.State)
	assert.Empty(t, planned.Sandboxes)
	assert.Empty(t, planned.Harnesses)

	dynamic, err := DecodeDynamicResearchPlan(cty.ObjectVal(map[string]cty.Value{
		"model":   cty.StringVal("<dynamic>"),
		"payload": cty.StringVal(`{"expression":"[1]"}`),
	}))
	require.NoError(t, err)
	assert.Equal(t, "[1]", dynamic.Expression)
	assert.Empty(t, dynamic.RootDefaultsCatalog.ProviderAddrs)
	assert.Empty(t, dynamic.Sandboxes)
	assert.Empty(t, dynamic.Harnesses)
}

func TestResearchPlanResolveDeferredStaticInheritsRootExecution(t *testing.T) {
	t.Parallel()

	root := testRootExecution()
	planned := ResearchPlan{
		Expression:          "local.deferred",
		Providers:           root.Providers,
		RootDefaultsCatalog: root.Catalog,
		Sandboxes:           root.Sandboxes,
		Harnesses:           root.Harnesses,
	}

	resolved, err := planned.Resolve(researchspec.Config{
		Model:        "test-model",
		SystemPrompt: "Research.",
		QC:           &researchspec.QCConfig{},
	})
	require.NoError(t, err)
	require.NotNil(t, resolved.Sandbox)
	assert.Equal(t, "sandbox.docker", resolved.Sandbox.Address)
	require.NotNil(t, resolved.Harness)
	assert.Equal(t, "harness.copilot", resolved.Harness.Address)
	require.NotNil(t, resolved.Provider)
	assert.Equal(t, "https://primary.example.test", resolved.Provider.Endpoint)
	assert.Equal(t, copilotPhaseSpec("root", "model_provider.primary", "test-model"), resolved.CollectionPhase)
	assert.Equal(t, copilotPhaseSpec("root", "model_provider.primary", "test-model"), resolved.CollectionQCPhase)
	assert.Equal(t, copilotPhaseSpec("root", "model_provider.primary", "test-model"), resolved.QCPhase)

	explicitNull, err := planned.Resolve(researchspec.Config{
		Model:        "test-model",
		SystemPrompt: "Research.",
		Collection:   &researchspec.CollectionConfig{ModelProviderRef: config.OptionalRef{State: config.RefExplicitNull}},
		QC:           &researchspec.QCConfig{ModelProviderRef: config.OptionalRef{State: config.RefExplicitNull}},
	})
	require.NoError(t, err)
	require.NotNil(t, explicitNull.Provider)
	assert.Nil(t, explicitNull.CollectionProvider)
	assert.Empty(t, explicitNull.CollectionPhase.ModelProviderAddr)
	require.NotNil(t, explicitNull.CollectionQCPhase)
	assert.Equal(t, "model_provider.primary", explicitNull.CollectionQCPhase.ModelProviderAddr)
	assert.Nil(t, explicitNull.QCProvider)
	assert.Empty(t, explicitNull.QCPhase.ModelProviderAddr)

	unset, err := planned.Resolve(researchspec.Config{
		Model:        "test-model",
		SystemPrompt: "Research.",
		Collection:   &researchspec.CollectionConfig{},
		QC:           &researchspec.QCConfig{},
	})
	require.NoError(t, err)
	require.NotNil(t, unset.CollectionProvider)
	assert.Equal(t, "model_provider.primary", unset.CollectionPhase.ModelProviderAddr)
	assert.Equal(t, "model_provider.primary", unset.QCPhase.ModelProviderAddr)

	explicitNullSandbox := researchspec.Config{
		Model:        "test-model",
		SystemPrompt: "Research.",
		SandboxRef:   config.OptionalRef{State: config.RefExplicitNull},
	}
	_, err = planned.Resolve(explicitNullSandbox)
	require.ErrorContains(t, err, "sandbox must be bound and cannot be explicitly null")
}

func TestResearchPlanResolveRejectsMultipleUnsetCandidates(t *testing.T) {
	t.Parallel()

	root := testRootExecution()
	root.Catalog.ProviderAddrs = []string{"model_provider.b", "model_provider.a"}
	planned := ResearchPlan{
		Expression:          "local.deferred",
		Providers:           root.Providers,
		RootDefaultsCatalog: root.Catalog,
		Sandboxes:           root.Sandboxes,
		Harnesses:           root.Harnesses,
	}

	_, err := planned.Resolve(researchspec.Config{Model: "test-model", SystemPrompt: "Research."})
	require.ErrorContains(t, err, "model_provider must be explicitly specified")
	require.ErrorContains(t, err, "model_provider.a, model_provider.b")
}

func TestDynamicResearchPlanResolveInheritsRootExecution(t *testing.T) {
	t.Parallel()

	root := testRootExecution()
	planned := DynamicResearchPlan{
		Expression:          "[1]",
		Providers:           root.Providers,
		RootDefaultsCatalog: root.Catalog,
		Sandboxes:           root.Sandboxes,
		Harnesses:           root.Harnesses,
	}

	resolved, err := planned.Resolve(researchspec.Config{Model: "test-model", SystemPrompt: "Research."})
	require.NoError(t, err)
	require.NotNil(t, resolved.Sandbox)
	assert.Equal(t, "sandbox.docker", resolved.Sandbox.Address)
	require.NotNil(t, resolved.Harness)
	assert.Equal(t, "harness.copilot", resolved.Harness.Address)
	require.NotNil(t, resolved.Provider)
	assert.Equal(t, "https://primary.example.test", resolved.Provider.Endpoint)
	assert.Equal(t, "model_provider.primary", resolved.CollectionPhase.ModelProviderAddr)
	assert.Equal(t, "model_provider.primary", resolved.CollectionQCPhase.ModelProviderAddr)
	assert.Nil(t, resolved.QCPhase)
	assert.Equal(t, root.Catalog, resolved.RootDefaultsCatalog)
	assert.Contains(t, resolved.Sandboxes, "sandbox.docker")
	assert.Contains(t, resolved.Harnesses, "harness.copilot")
}

func TestDynamicResearchPlanResolvePreservesFlatCollectionProviderOverride(t *testing.T) {
	t.Parallel()

	root := testRootExecution()
	collectionAPIKey := "collection-secret"
	root.Providers["model_provider.collection"] = &provider.Config{
		Type:     provider.TypeOpenAI,
		Endpoint: "https://collection.example.test",
		APIKey:   &collectionAPIKey,
	}
	planned := DynamicResearchPlan{
		Expression:          "[1]",
		Providers:           root.Providers,
		RootDefaultsCatalog: config.RootDefaultsCatalog{ProviderAddrs: []string{"model_provider.primary"}},
		Sandboxes:           root.Sandboxes,
		Harnesses:           root.Harnesses,
	}

	resolved, err := planned.Resolve(researchspec.Config{
		Model:                      "test-model",
		SystemPrompt:               "Research.",
		ModelProviderRef:           config.OptionalRef{State: config.RefAddress, Address: "model_provider.primary"},
		CollectionModelProviderRef: config.OptionalRef{State: config.RefAddress, Address: "model_provider.collection"},
		Collection:                 &researchspec.CollectionConfig{Model: ptrString("collector-v2")},
	})
	require.NoError(t, err)
	require.NotNil(t, resolved.CollectionProvider)
	assert.Equal(t, "https://collection.example.test", resolved.CollectionProvider.Endpoint)
	require.NotNil(t, resolved.CollectionPhase)
	assert.Equal(t, "model_provider.collection", resolved.CollectionPhase.ModelProviderAddr)
	assert.Equal(t, "collector-v2", resolved.CollectionPhase.Model)

	cleared, err := planned.Resolve(researchspec.Config{
		Model:                      "test-model",
		SystemPrompt:               "Research.",
		ModelProviderRef:           config.OptionalRef{State: config.RefAddress, Address: "model_provider.primary"},
		CollectionModelProviderRef: config.OptionalRef{State: config.RefExplicitNull},
		Collection:                 &researchspec.CollectionConfig{Model: ptrString("collector-v2")},
	})
	require.NoError(t, err)
	assert.Nil(t, cleared.CollectionProvider)
	require.NotNil(t, cleared.CollectionPhase)
	assert.Empty(t, cleared.CollectionPhase.ModelProviderAddr)
}

func TestFinalizeDynamicResearchSnapshotInjectsRootTablesAndValidatesTasks(t *testing.T) {
	t.Parallel()

	root := testRootExecution()
	makeSnapshot := func(task cty.Value) cty.Value {
		t.Helper()
		tasks := cty.TupleVal([]cty.Value{task})
		typeJSON, err := ctyjson.MarshalType(tasks.Type())
		require.NoError(t, err)
		valueJSON, err := ctyjson.Marshal(tasks, tasks.Type())
		require.NoError(t, err)
		encoded, err := json.Marshal(dynamicResearchSnapshot{
			Expression: "[1]",
			Tasks:      &dynamicTasksSnapshot{Type: typeJSON, Value: valueJSON},
		})
		require.NoError(t, err)
		return cty.ObjectVal(map[string]cty.Value{
			"model":   cty.StringVal("<dynamic>"),
			"payload": cty.StringVal(string(encoded)),
		})
	}

	task := cty.ObjectVal(map[string]cty.Value{
		"model":          cty.StringVal("test-model"),
		"system_prompt":  cty.StringVal("Research."),
		"model_provider": refValue(t, "provider", "model_provider.primary"),
		"sandbox":        refValue(t, "sandbox", "sandbox.docker"),
		"harness":        refValue(t, "harness", "harness.copilot"),
	})
	finalized, err := FinalizeDynamicResearchSnapshot(makeSnapshot(task), root)
	require.NoError(t, err)
	assert.True(t, corespec.IsSensitive(finalized))

	decoded, err := DecodeDynamicResearchPlan(finalized)
	require.NoError(t, err)
	assert.Equal(t, root.Catalog, decoded.RootDefaultsCatalog)
	assert.Contains(t, decoded.Providers, "model_provider.primary")
	assert.Contains(t, decoded.Sandboxes, "sandbox.docker")
	assert.Contains(t, decoded.Sandboxes, config.ImplicitHostSandboxAddress)
	assert.Contains(t, decoded.Harnesses, "harness.copilot")
	assert.Contains(t, decoded.Harnesses, config.ImplicitCopilotAddress)

	unsetTask := cty.ObjectVal(map[string]cty.Value{
		"model":         cty.StringVal("test-model"),
		"system_prompt": cty.StringVal("Research."),
	})
	multiple := root
	multiple.Catalog.SandboxAddrs = []string{"sandbox.docker", "sandbox.host"}
	_, err = FinalizeDynamicResearchSnapshot(makeSnapshot(unsetTask), multiple)
	require.ErrorContains(t, err, "sandbox must be explicitly specified")
	require.ErrorContains(t, err, "sandbox.docker, sandbox.host")
}

func dynamicResearchSnapshotValue(t *testing.T, task cty.Value) cty.Value {
	t.Helper()
	tasks := cty.TupleVal([]cty.Value{task})
	typeJSON, err := ctyjson.MarshalType(tasks.Type())
	require.NoError(t, err)
	valueJSON, err := ctyjson.Marshal(tasks, tasks.Type())
	require.NoError(t, err)
	encoded, err := json.Marshal(dynamicResearchSnapshot{
		Expression: "[1]",
		Tasks:      &dynamicTasksSnapshot{Type: typeJSON, Value: valueJSON},
	})
	require.NoError(t, err)
	return cty.ObjectVal(map[string]cty.Value{
		"model":   cty.StringVal("<dynamic>"),
		"payload": cty.StringVal(string(encoded)),
	})
}

func TestFinalizeDynamicResearchSnapshotRejectsMissingPhaseHarness(t *testing.T) {
	t.Parallel()

	base := map[string]cty.Value{
		"model":         cty.StringVal("test-model"),
		"system_prompt": cty.StringVal("Research."),
	}
	tests := []struct {
		name  string
		phase string
		extra map[string]cty.Value
	}{
		{
			name:  "collection",
			phase: "collection",
			extra: map[string]cty.Value{
				"collection": cty.ObjectVal(map[string]cty.Value{"harness": refValue(t, "harness", "harness.missing")}),
			},
		},
		{
			name:  "collection qc",
			phase: "collection qc",
			extra: map[string]cty.Value{
				"collection_qc": cty.ObjectVal(map[string]cty.Value{"harness": refValue(t, "harness", "harness.missing")}),
			},
		},
		{
			name:  "qc",
			phase: "qc",
			extra: map[string]cty.Value{
				"qc": cty.ObjectVal(map[string]cty.Value{
					"criteria": cty.MapVal(map[string]cty.Value{"accuracy": cty.StringVal("be accurate")}),
					"harness":  refValue(t, "harness", "harness.missing"),
				}),
			},
		},
	}
	root := testRootExecution()
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			values := maps.Clone(base)
			maps.Copy(values, test.extra)
			_, err := FinalizeDynamicResearchSnapshot(dynamicResearchSnapshotValue(t, cty.ObjectVal(values)), root)
			require.ErrorContains(t, err, test.phase+` harness "harness.missing" was not planned`)
		})
	}
}

func TestResearchSnapshotRoundTripsReviseTriageGovernorAndTolerations(t *testing.T) {
	t.Parallel()

	initial := researchSnapshot{
		Model:                 "test-model",
		Profile:               "test-model",
		SystemPrompt:          "Research.",
		MaxProtocolAttempts:   researchspec.DefaultMaxProtocolAttempts,
		CollectionBatchSize:   researchspec.DefaultCollectionBatchSize,
		ModelProviderRef:      config.OptionalRef{State: config.RefAddress, Address: "model_provider.primary"},
		ContextWindow:         128000,
		AutoCompactTokenLimit: 102400,
		ReadOnlyCallCap:       9,
		Tolerations: []researchspec.TolerationConfig{
			{Key: "dedicated", Operator: "Equal", Value: "research", Effect: "NoSchedule"},
			{Key: "preemptible", Operator: "Exists", Effect: "NoExecute"},
		},
		QC: &qcSnapshot{
			Criteria:  map[string]string{"coverage": "Cover."},
			MaxRounds: 2,
			ReviseTriage: &reviseTriageSnapshot{
				Model:              ptrString("triage-model"),
				ReasoningEffort:    ptrString("low"),
				TimeoutNanoseconds: int64(5500 * time.Millisecond),
				MaxOutputTokens:    1024,
				ModelProviderRef:   config.OptionalRef{State: config.RefAddress, Address: "model_provider.primary"},
			},
		},
		Providers: map[string]*providerSnapshot{},
		Artifacts: nil,
		Starlark:  researchspec.DefaultStarlarkConfig(),
	}

	encoded, err := json.Marshal(initial)
	require.NoError(t, err)
	value := cty.ObjectVal(map[string]cty.Value{
		"model":   cty.StringVal("test-model"),
		"payload": cty.StringVal(string(encoded)),
	})

	decoded, err := DecodeResearchPlan(value)
	require.NoError(t, err)
	assert.Equal(t, 128000, decoded.Config.ContextGovernor.ContextWindow)
	assert.Equal(t, 102400, decoded.Config.ContextGovernor.AutoCompactTokenLimit)
	assert.Equal(t, 9, decoded.Config.ContextGovernor.ReadOnlyCallCap)
	require.Len(t, decoded.Config.Tolerations, 2)
	assert.Equal(t, "dedicated", decoded.Config.Tolerations[0].Key)
	assert.Equal(t, "preemptible", decoded.Config.Tolerations[1].Key)
	require.NotNil(t, decoded.Config.QC)
	require.NotNil(t, decoded.Config.QC.ReviseTriage)
	triage := decoded.Config.QC.ReviseTriage
	require.NotNil(t, triage.Model)
	assert.Equal(t, "triage-model", *triage.Model)
	require.NotNil(t, triage.ReasoningEffort)
	assert.Equal(t, "low", *triage.ReasoningEffort)
	assert.Equal(t, 5500*time.Millisecond, triage.Timeout)
	assert.Equal(t, 1024, triage.MaxOutputTokens)
	assert.Equal(t, config.RefAddress, triage.ModelProviderRef.State)

	finalized, err := FinalizeResearchSnapshot(value, testRootExecution())
	require.NoError(t, err)
	finalizedPlan, err := DecodeResearchPlan(finalized)
	require.NoError(t, err)
	require.NotNil(t, finalizedPlan.ReviseTriageProvider)
	assert.Equal(t, "https://primary.example.test", finalizedPlan.ReviseTriageProvider.Endpoint)
	require.NotNil(t, finalizedPlan.Config.QC)
	require.NotNil(t, finalizedPlan.Config.QC.ReviseTriage)
	assert.Equal(t, 5500*time.Millisecond, finalizedPlan.Config.QC.ReviseTriage.Timeout)
	assert.Equal(t, 128000, finalizedPlan.Config.ContextGovernor.ContextWindow)
	require.Len(t, finalizedPlan.Config.Tolerations, 2)
}

func TestFinalizeResearchSnapshotReviseTriageInheritsRootDefaultProvider(t *testing.T) {
	t.Parallel()

	initial := researchSnapshot{
		Model:               "test-model",
		Profile:             "test-model",
		SystemPrompt:        "Research.",
		MaxProtocolAttempts: researchspec.DefaultMaxProtocolAttempts,
		CollectionBatchSize: researchspec.DefaultCollectionBatchSize,
		QC: &qcSnapshot{
			Criteria:  map[string]string{"coverage": "Cover."},
			MaxRounds: 2,
			ReviseTriage: &reviseTriageSnapshot{
				TimeoutNanoseconds: int64(60 * time.Second),
				MaxOutputTokens:    2048,
			},
		},
		Providers: map[string]*providerSnapshot{},
		Starlark:  researchspec.DefaultStarlarkConfig(),
	}
	encoded, err := json.Marshal(initial)
	require.NoError(t, err)
	value := cty.ObjectVal(map[string]cty.Value{
		"model":   cty.StringVal("test-model"),
		"payload": cty.StringVal(string(encoded)),
	})

	finalized, err := FinalizeResearchSnapshot(value, testRootExecution())
	require.NoError(t, err)
	plan, err := DecodeResearchPlan(finalized)
	require.NoError(t, err)
	require.NotNil(t, plan.ReviseTriageProvider)
	assert.Equal(t, "https://primary.example.test", plan.ReviseTriageProvider.Endpoint)

	emptyRoot := testRootExecution()
	emptyRoot.Catalog.ProviderAddrs = nil
	emptyRoot.Providers = nil
	_, err = FinalizeResearchSnapshot(value, emptyRoot)
	require.ErrorContains(t, err, "revise_triage model_provider")
}

func TestDynamicResearchPlanResolveFillsReviseTriageProvider(t *testing.T) {
	t.Parallel()

	root := testRootExecution()
	planned := DynamicResearchPlan{
		Expression:          "[1]",
		Providers:           root.Providers,
		RootDefaultsCatalog: root.Catalog,
		Sandboxes:           root.Sandboxes,
		Harnesses:           root.Harnesses,
	}
	criteria := cty.MapVal(map[string]cty.Value{"coverage": cty.StringVal("Cover.")})
	resolved, err := planned.Resolve(researchspec.Config{
		Model:        "test-model",
		SystemPrompt: "Research.",
		ContextGovernor: researchspec.ContextGovernorConfig{
			ContextWindow:         64000,
			AutoCompactTokenLimit: 32000,
			ReadOnlyCallCap:       3,
		},
		Tolerations: []researchspec.TolerationConfig{
			{Key: "dedicated", Operator: "Exists", Effect: "NoSchedule"},
		},
		QC: &researchspec.QCConfig{
			Criteria: criteria,
			ReviseTriage: &researchspec.ReviseTriageConfig{
				Timeout:         5500 * time.Millisecond,
				MaxOutputTokens: 1024,
			},
		},
	})
	require.NoError(t, err)
	require.NotNil(t, resolved.ReviseTriageProvider)
	assert.Equal(t, "https://primary.example.test", resolved.ReviseTriageProvider.Endpoint)
	assert.Equal(t, 64000, resolved.Config.ContextGovernor.ContextWindow)
	require.Len(t, resolved.Config.Tolerations, 1)
	require.NotNil(t, resolved.Config.QC.ReviseTriage)
	assert.Equal(t, 5500*time.Millisecond, resolved.Config.QC.ReviseTriage.Timeout)

	emptyRoot := DynamicResearchPlan{
		Expression: "[1]",
		Providers:  map[string]*provider.Config{},
		Sandboxes:  root.Sandboxes,
		Harnesses:  root.Harnesses,
	}
	_, err = emptyRoot.Resolve(researchspec.Config{
		Model:        "test-model",
		SystemPrompt: "Research.",
		QC: &researchspec.QCConfig{
			Criteria: criteria,
			ReviseTriage: &researchspec.ReviseTriageConfig{
				Timeout:         60 * time.Second,
				MaxOutputTokens: 2048,
			},
		},
	})
	require.ErrorContains(t, err, "revise_triage model_provider")
}

func TestResearchPlanResolveDeferredStaticCarriesReviseTriageProvider(t *testing.T) {
	t.Parallel()

	root := testRootExecution()
	planned := ResearchPlan{
		Expression:          "local.deferred",
		Providers:           root.Providers,
		RootDefaultsCatalog: root.Catalog,
		Sandboxes:           root.Sandboxes,
		Harnesses:           root.Harnesses,
	}
	criteria := cty.MapVal(map[string]cty.Value{"coverage": cty.StringVal("Cover.")})
	resolved, err := planned.Resolve(researchspec.Config{
		Model:        "test-model",
		SystemPrompt: "Research.",
		QC: &researchspec.QCConfig{
			Criteria: criteria,
			ReviseTriage: &researchspec.ReviseTriageConfig{
				Timeout:         60 * time.Second,
				MaxOutputTokens: 2048,
			},
		},
	})
	require.NoError(t, err)
	require.NotNil(t, resolved.ReviseTriageProvider)
	assert.Equal(t, "https://primary.example.test", resolved.ReviseTriageProvider.Endpoint)
}

func TestDecodeLegacyV1SnapshotWithoutReviseTriageOrGovernorFields(t *testing.T) {
	t.Parallel()

	legacy := `{"model":"legacy-model","profile":"legacy-model","system_prompt":"Research.","max_protocol_attempts":10,"collection_batch_size":10,"retry":{"lifecycle_retries":0,"model_call_retries":0,"interval_seconds":0,"max_interval_seconds":0,"error_message_regex":null},"policy":{"permission":"approve_all"},"artifacts":null,"starlark":{"enable_fetch_artifact":false,"enable_export_artifact":false,"enable_tool_call":false,"enable_finish_research":false}}`
	value := cty.ObjectVal(map[string]cty.Value{
		"model":   cty.StringVal("legacy-model"),
		"payload": cty.StringVal(legacy),
	})
	plan, err := DecodeResearchPlan(value)
	require.NoError(t, err)
	assert.Nil(t, plan.ReviseTriageProvider)
	assert.Equal(t, researchspec.ContextGovernorConfig{}, plan.Config.ContextGovernor)
	assert.Nil(t, plan.Config.Tolerations)
	assert.Nil(t, plan.Config.QC)
}
