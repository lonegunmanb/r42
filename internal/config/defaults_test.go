package config_test

import (
	"strings"
	"testing"

	"github.com/lonegunmanb/r42/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestImplicitAddressConstants(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "sandbox.__implicit_host__", config.ImplicitHostSandboxAddress)
	assert.Equal(t, "harness.__implicit_copilot__", config.ImplicitCopilotAddress)
}

func TestResolveExecutionDefaults(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		root    config.RootDefaultsCatalog
		target  config.ExecutionTargetRefs
		want    config.ResolvedExecutionRefs
		wantErr string
	}{
		{
			name: "all unset with zero catalog uses implicit defaults",
			want: config.ResolvedExecutionRefs{
				HarnessAddr:       config.ImplicitCopilotAddress,
				SandboxAddr:       config.ImplicitHostSandboxAddress,
				ModelProviderAddr: "",
			},
		},
		{
			name: "all unset with single candidates auto binds",
			root: config.RootDefaultsCatalog{
				HarnessAddrs:  []string{"harness.default"},
				SandboxAddrs:  []string{"sandbox.default"},
				ProviderAddrs: []string{"model_provider.default"},
			},
			want: config.ResolvedExecutionRefs{
				HarnessAddr:       "harness.default",
				SandboxAddr:       "sandbox.default",
				ModelProviderAddr: "model_provider.default",
			},
		},
		{
			name: "explicit addresses override multi candidate catalog",
			root: config.RootDefaultsCatalog{
				HarnessAddrs:  []string{"harness.a", "harness.b"},
				SandboxAddrs:  []string{"sandbox.a", "sandbox.b"},
				ProviderAddrs: []string{"model_provider.a", "model_provider.b"},
			},
			target: config.ExecutionTargetRefs{
				Harness:       config.OptionalRef{State: config.RefAddress, Address: "harness.b"},
				Sandbox:       config.OptionalRef{State: config.RefAddress, Address: "sandbox.b"},
				ModelProvider: config.OptionalRef{State: config.RefAddress, Address: "model_provider.b"},
			},
			want: config.ResolvedExecutionRefs{
				HarnessAddr:       "harness.b",
				SandboxAddr:       "sandbox.b",
				ModelProviderAddr: "model_provider.b",
			},
		},
		{
			name: "model provider explicit null with single candidate is exempt",
			root: config.RootDefaultsCatalog{ProviderAddrs: []string{"model_provider.only"}},
			target: config.ExecutionTargetRefs{
				ModelProvider: config.OptionalRef{State: config.RefExplicitNull},
			},
			want: config.ResolvedExecutionRefs{
				HarnessAddr:       config.ImplicitCopilotAddress,
				SandboxAddr:       config.ImplicitHostSandboxAddress,
				ModelProviderAddr: "",
			},
		},
		{
			name: "model provider explicit null with multiple candidates is exempt",
			root: config.RootDefaultsCatalog{ProviderAddrs: []string{"model_provider.b", "model_provider.a"}},
			target: config.ExecutionTargetRefs{
				ModelProvider: config.OptionalRef{State: config.RefExplicitNull},
			},
			want: config.ResolvedExecutionRefs{
				HarnessAddr:       config.ImplicitCopilotAddress,
				SandboxAddr:       config.ImplicitHostSandboxAddress,
				ModelProviderAddr: "",
			},
		},
		{
			name: "duplicate candidates dedupe to single",
			root: config.RootDefaultsCatalog{
				HarnessAddrs:  []string{"harness.only", "harness.only"},
				SandboxAddrs:  []string{"sandbox.only", "sandbox.only"},
				ProviderAddrs: []string{"model_provider.only", "model_provider.only"},
			},
			want: config.ResolvedExecutionRefs{
				HarnessAddr:       "harness.only",
				SandboxAddr:       "sandbox.only",
				ModelProviderAddr: "model_provider.only",
			},
		},
		{
			name: "empty candidate addresses are ignored",
			root: config.RootDefaultsCatalog{
				HarnessAddrs:  []string{"", "harness.only"},
				SandboxAddrs:  []string{"sandbox.only", ""},
				ProviderAddrs: []string{""},
			},
			want: config.ResolvedExecutionRefs{
				HarnessAddr:       "harness.only",
				SandboxAddr:       "sandbox.only",
				ModelProviderAddr: "",
			},
		},
		{
			name:    "multiple harness candidates without explicit reference fail",
			root:    config.RootDefaultsCatalog{HarnessAddrs: []string{"harness.b", "harness.a"}},
			wantErr: "harness must be explicitly specified when multiple harness blocks are declared: harness.a, harness.b",
		},
		{
			name:    "multiple sandbox candidates without explicit reference fail",
			root:    config.RootDefaultsCatalog{SandboxAddrs: []string{"sandbox.b", "sandbox.a"}},
			wantErr: "sandbox must be explicitly specified when multiple sandbox blocks are declared: sandbox.a, sandbox.b",
		},
		{
			name:    "multiple provider candidates without explicit reference fail",
			root:    config.RootDefaultsCatalog{ProviderAddrs: []string{"model_provider.b", "model_provider.a"}},
			wantErr: "model_provider must be explicitly specified or set to null when multiple model_provider blocks are declared: model_provider.a, model_provider.b",
		},
		{
			name: "harness explicit null fails",
			target: config.ExecutionTargetRefs{
				Harness: config.OptionalRef{State: config.RefExplicitNull},
			},
			wantErr: "harness must be bound and cannot be explicitly null",
		},
		{
			name: "sandbox explicit null fails",
			target: config.ExecutionTargetRefs{
				Sandbox: config.OptionalRef{State: config.RefExplicitNull},
			},
			wantErr: "sandbox must be bound and cannot be explicitly null",
		},
		{
			name: "empty harness address fails",
			target: config.ExecutionTargetRefs{
				Harness: config.OptionalRef{State: config.RefAddress},
			},
			wantErr: "harness reference address must not be empty",
		},
		{
			name: "whitespace sandbox address fails",
			target: config.ExecutionTargetRefs{
				Sandbox: config.OptionalRef{State: config.RefAddress, Address: "   "},
			},
			wantErr: "sandbox reference address must not be empty",
		},
		{
			name: "empty model provider address fails",
			target: config.ExecutionTargetRefs{
				ModelProvider: config.OptionalRef{State: config.RefAddress},
			},
			wantErr: "model_provider reference address must not be empty",
		},
		{
			name: "unknown harness reference state fails",
			target: config.ExecutionTargetRefs{
				Harness: config.OptionalRef{State: config.RefState("bogus")},
			},
			wantErr: `harness reference has unsupported state "bogus"`,
		},
		{
			name: "unknown model provider reference state fails",
			target: config.ExecutionTargetRefs{
				ModelProvider: config.OptionalRef{State: config.RefState("bogus")},
			},
			wantErr: `model_provider reference has unsupported state "bogus"`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := config.ResolveExecutionDefaults(tc.root, tc.target)
			if tc.wantErr != "" {
				require.Error(t, err)
				assert.EqualError(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestResolvePhaseOverride(t *testing.T) {
	t.Parallel()

	parent := config.ResolvedPhaseRefs{
		HarnessAddr:       "harness.research",
		ModelProviderAddr: "model_provider.research",
		Model:             "model-research",
	}

	tests := []struct {
		name     string
		override config.PhaseOverrideRefs
		want     config.ResolvedPhaseRefs
	}{
		{
			name: "unset override inherits parent",
			want: parent,
		},
		{
			name: "ref address overrides model provider",
			override: config.PhaseOverrideRefs{
				ModelProvider: config.OptionalRef{State: config.RefAddress, Address: "model_provider.override"},
			},
			want: config.ResolvedPhaseRefs{
				HarnessAddr:       "harness.research",
				ModelProviderAddr: "model_provider.override",
				Model:             "model-research",
			},
		},
		{
			name: "explicit null clears model provider",
			override: config.PhaseOverrideRefs{
				ModelProvider: config.OptionalRef{State: config.RefExplicitNull},
			},
			want: config.ResolvedPhaseRefs{
				HarnessAddr:       "harness.research",
				ModelProviderAddr: "",
				Model:             "model-research",
			},
		},
		{
			name: "harness and model override parent",
			override: config.PhaseOverrideRefs{
				Harness: config.OptionalRef{State: config.RefAddress, Address: "harness.override"},
				Model:   "model-override",
			},
			want: config.ResolvedPhaseRefs{
				HarnessAddr:       "harness.override",
				ModelProviderAddr: "model_provider.research",
				Model:             "model-override",
			},
		},
		{
			name: "unset harness and model keep parent values",
			override: config.PhaseOverrideRefs{
				Harness: config.OptionalRef{State: config.RefUnset},
				Model:   "",
			},
			want: parent,
		},
		{
			name: "explicit null clears harness",
			override: config.PhaseOverrideRefs{
				Harness: config.OptionalRef{State: config.RefExplicitNull},
			},
			want: config.ResolvedPhaseRefs{
				HarnessAddr:       "",
				ModelProviderAddr: "model_provider.research",
				Model:             "model-research",
			},
		},
		{
			name: "unset harness ignores stray address",
			override: config.PhaseOverrideRefs{
				Harness: config.OptionalRef{State: config.RefUnset, Address: "harness.stray"},
			},
			want: parent,
		},
		{
			name: "unset state ignores stray address",
			override: config.PhaseOverrideRefs{
				ModelProvider: config.OptionalRef{State: config.RefUnset, Address: "model_provider.stray"},
			},
			want: parent,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := config.ResolvePhaseOverride(parent, tc.override)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestExecutionDefaults_Adversarial(t *testing.T) {
	t.Parallel()

	// Probe 1: zero catalog/targets fall back to implicit copilot, implicit host sandbox, and empty provider.
	// Probe 2: one provider auto-inherits for unset targets while explicit null targets stay exempt without cross-talk.
	// Probe 3: explicit null/empty harness and sandbox refs fail; multiple candidates report ordered deduplicated names.
	// Probe 4: research -> collection -> collection_qc -> qc overrides preserve every untouched dimension.
	// Probe 5: explicit null model_provider in a child phase never falls back to parent research.model_provider.

	t.Run("probe 1 implicit defaults", func(t *testing.T) {
		t.Parallel()

		resolved, err := config.ResolveExecutionDefaults(config.RootDefaultsCatalog{}, config.ExecutionTargetRefs{})
		require.NoError(t, err)
		assert.Equal(t, config.ResolvedExecutionRefs{
			HarnessAddr:       config.ImplicitCopilotAddress,
			SandboxAddr:       config.ImplicitHostSandboxAddress,
			ModelProviderAddr: "",
		}, resolved)
	})

	t.Run("probe 2 same batch unset and explicit null stay isolated", func(t *testing.T) {
		t.Parallel()

		root := config.RootDefaultsCatalog{ProviderAddrs: []string{"model_provider.only"}}
		unsetTarget := config.ExecutionTargetRefs{}
		exemptTarget := config.ExecutionTargetRefs{
			ModelProvider: config.OptionalRef{State: config.RefExplicitNull},
		}
		for range 5 {
			unsetResolved, err := config.ResolveExecutionDefaults(root, unsetTarget)
			require.NoError(t, err)
			assert.Equal(t, "model_provider.only", unsetResolved.ModelProviderAddr)
			assert.Equal(t, config.ImplicitCopilotAddress, unsetResolved.HarnessAddr)
			assert.Equal(t, config.ImplicitHostSandboxAddress, unsetResolved.SandboxAddr)

			exemptResolved, err := config.ResolveExecutionDefaults(root, exemptTarget)
			require.NoError(t, err)
			assert.Empty(t, exemptResolved.ModelProviderAddr)
			assert.Equal(t, config.ImplicitCopilotAddress, exemptResolved.HarnessAddr)
			assert.Equal(t, config.ImplicitHostSandboxAddress, exemptResolved.SandboxAddr)

			assert.Empty(t, exemptTarget.ModelProvider.Address)
			assert.Equal(t, config.RefUnset, unsetTarget.ModelProvider.State)
		}
	})

	t.Run("probe 3 invalid refs and multi candidate errors", func(t *testing.T) {
		t.Parallel()

		invalidRefs := []struct {
			name   string
			target config.ExecutionTargetRefs
		}{
			{name: "harness null", target: config.ExecutionTargetRefs{Harness: config.OptionalRef{State: config.RefExplicitNull}}},
			{name: "sandbox null", target: config.ExecutionTargetRefs{Sandbox: config.OptionalRef{State: config.RefExplicitNull}}},
			{name: "harness empty address", target: config.ExecutionTargetRefs{Harness: config.OptionalRef{State: config.RefAddress}}},
			{name: "sandbox empty address", target: config.ExecutionTargetRefs{Sandbox: config.OptionalRef{State: config.RefAddress}}},
			{name: "provider empty address", target: config.ExecutionTargetRefs{ModelProvider: config.OptionalRef{State: config.RefAddress}}},
		}
		for _, tc := range invalidRefs {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				_, err := config.ResolveExecutionDefaults(config.RootDefaultsCatalog{}, tc.target)
				require.Error(t, err)
			})
		}

		multiCases := []struct {
			name       string
			root       config.RootDefaultsCatalog
			duplicated string
			wantList   string
		}{
			{
				name:       "harness",
				root:       config.RootDefaultsCatalog{HarnessAddrs: []string{"harness.b", "harness.a", "harness.b"}},
				duplicated: "harness.b",
				wantList:   "harness.a, harness.b",
			},
			{
				name:       "sandbox",
				root:       config.RootDefaultsCatalog{SandboxAddrs: []string{"sandbox.z", "sandbox.a", "sandbox.z"}},
				duplicated: "sandbox.z",
				wantList:   "sandbox.a, sandbox.z",
			},
			{
				name:       "model_provider",
				root:       config.RootDefaultsCatalog{ProviderAddrs: []string{"model_provider.c", "model_provider.a", "model_provider.c"}},
				duplicated: "model_provider.c",
				wantList:   "model_provider.a, model_provider.c",
			},
		}
		for _, tc := range multiCases {
			t.Run("multiple "+tc.name, func(t *testing.T) {
				t.Parallel()

				_, err := config.ResolveExecutionDefaults(tc.root, config.ExecutionTargetRefs{})
				require.Error(t, err)
				require.ErrorContains(t, err, tc.wantList)
				assert.Equal(t, 1, strings.Count(err.Error(), tc.duplicated))
			})
		}

		explicit, err := config.ResolveExecutionDefaults(config.RootDefaultsCatalog{
			HarnessAddrs:  []string{"harness.a", "harness.b"},
			SandboxAddrs:  []string{"sandbox.a", "sandbox.b"},
			ProviderAddrs: []string{"model_provider.a", "model_provider.b"},
		}, config.ExecutionTargetRefs{
			Harness:       config.OptionalRef{State: config.RefAddress, Address: "harness.a"},
			Sandbox:       config.OptionalRef{State: config.RefAddress, Address: "sandbox.a"},
			ModelProvider: config.OptionalRef{State: config.RefAddress, Address: "model_provider.a"},
		})
		require.NoError(t, err)
		assert.Equal(t, "harness.a", explicit.HarnessAddr)
		assert.Equal(t, "sandbox.a", explicit.SandboxAddr)
		assert.Equal(t, "model_provider.a", explicit.ModelProviderAddr)
	})

	t.Run("probe 4 phase override chain inherits untouched dimensions", func(t *testing.T) {
		t.Parallel()

		research := config.ResolvedPhaseRefs{
			HarnessAddr:       "harness.research",
			ModelProviderAddr: "model_provider.research",
			Model:             "model-research",
		}
		collection := config.ResolvePhaseOverride(research, config.PhaseOverrideRefs{Model: "model-collection"})
		assert.Equal(t, config.ResolvedPhaseRefs{
			HarnessAddr:       "harness.research",
			ModelProviderAddr: "model_provider.research",
			Model:             "model-collection",
		}, collection)

		collectionQC := config.ResolvePhaseOverride(collection, config.PhaseOverrideRefs{
			Harness: config.OptionalRef{State: config.RefAddress, Address: "harness.collection-qc"},
		})
		assert.Equal(t, config.ResolvedPhaseRefs{
			HarnessAddr:       "harness.collection-qc",
			ModelProviderAddr: "model_provider.research",
			Model:             "model-collection",
		}, collectionQC)

		qc := config.ResolvePhaseOverride(collectionQC, config.PhaseOverrideRefs{
			ModelProvider: config.OptionalRef{State: config.RefAddress, Address: "model_provider.qc"},
		})
		assert.Equal(t, config.ResolvedPhaseRefs{
			HarnessAddr:       "harness.collection-qc",
			ModelProviderAddr: "model_provider.qc",
			Model:             "model-collection",
		}, qc)

		assert.Equal(t, config.ResolvedPhaseRefs{
			HarnessAddr:       "harness.research",
			ModelProviderAddr: "model_provider.research",
			Model:             "model-research",
		}, research)
	})

	t.Run("probe 5 explicit null never resurrects parent provider", func(t *testing.T) {
		t.Parallel()

		research := config.ResolvedPhaseRefs{
			HarnessAddr:       "harness.research",
			ModelProviderAddr: "model_provider.research",
			Model:             "model-research",
		}
		cleared := config.ResolvePhaseOverride(research, config.PhaseOverrideRefs{
			ModelProvider: config.OptionalRef{State: config.RefExplicitNull},
		})
		assert.Empty(t, cleared.ModelProviderAddr)
		assert.Equal(t, "harness.research", cleared.HarnessAddr)
		assert.Equal(t, "model-research", cleared.Model)

		child := config.ResolvePhaseOverride(cleared, config.PhaseOverrideRefs{Model: "model-child"})
		assert.Empty(t, child.ModelProviderAddr)
		assert.Equal(t, "model-child", child.Model)

		sibling := config.ResolvePhaseOverride(research, config.PhaseOverrideRefs{})
		assert.Equal(t, "model_provider.research", sibling.ModelProviderAddr)
	})
}
