package diverge_test

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/lonegunmanb/r42/internal/diverge"
	"github.com/lonegunmanb/r42/internal/harness"
	modulespec "github.com/lonegunmanb/r42/internal/module/spec"
	"github.com/lonegunmanb/r42/internal/plan"
	"github.com/lonegunmanb/r42/internal/provider"
	researchspec "github.com/lonegunmanb/r42/internal/research/spec"
	"github.com/lonegunmanb/r42/internal/sandbox"
	corespec "github.com/lonegunmanb/r42/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zclconf/go-cty/cty"
)

func stringPointer(value string) *string { return &value }

func baseResearchPlan() modulespec.ResearchPlan {
	prompt := "top-secret prompt"
	return modulespec.ResearchPlan{
		Config: researchspec.Config{
			Model:               "base-model",
			SystemPrompt:        "top-secret system prompt",
			Prompt:              &prompt,
			MaxProtocolAttempts: 10,
			QC: &researchspec.QCConfig{
				Criteria: cty.MapVal(map[string]cty.Value{
					"quality": cty.StringVal("Evidence must support the answer."),
				}),
				Model:     stringPointer("base-qc-model"),
				MaxRounds: 3,
				ReviseTriage: &researchspec.ReviseTriageConfig{
					Model:           stringPointer("base-triage-model"),
					Timeout:         60 * time.Second,
					MaxOutputTokens: 2048,
				},
			},
			Artifacts: []researchspec.Artifact{
				{Name: "first", Type: researchspec.ArtifactTypeFile, Path: "first.md", Description: "first artifact"},
				{Name: "second", Type: researchspec.ArtifactTypeFile, Path: "second.md", Description: "second artifact"},
			},
			Tolerations: []researchspec.TolerationConfig{
				{Key: "gpu", Operator: "Exists", Effect: "NoSchedule"},
			},
		},
		SensitiveAttrs: []string{"prompt", "system_prompt"},
		Sandboxes:      map[string]sandbox.Spec{"docker": {}},
		Harnesses:      map[string]harness.Spec{"copilot": {}},
		Providers:      map[string]*provider.Config{"main": {}},
	}
}

func encodeResearchPlan(t *testing.T, researchPlan modulespec.ResearchPlan, sensitive bool) cty.Value {
	t.Helper()
	value, err := modulespec.EncodeResearchPlanValue(researchPlan, sensitive)
	require.NoError(t, err)
	return value
}

func makeResearchPlan(t *testing.T) *plan.Plan {
	t.Helper()
	config := encodeResearchPlan(t, baseResearchPlan(), false)
	nodes := []plan.NodeSpec{
		{Address: "research.static.a", Kind: "research", Config: config},
		{Address: "research.static.b", Kind: "research", Dependencies: []string{"research.static.a"}, Config: config},
		{Address: "research.static.c", Kind: "research", Dependencies: []string{"research.static.b"}, Config: config},
		{Address: "research.static.d", Kind: "research", Config: config},
	}
	planned, err := plan.NewForRunWithTools("workspace", filepath.Join(t.TempDir(), "run"), nodes, nil, nil, nil, nil)
	require.NoError(t, err)
	return planned
}

func makeSingleResearchPlan(t *testing.T, researchPlan modulespec.ResearchPlan) *plan.Plan {
	t.Helper()
	config := encodeResearchPlan(t, researchPlan, true)
	planned, err := plan.NewForRunWithTools("workspace", "", []plan.NodeSpec{{
		Address: "research.static.secret", Kind: "research", Config: config,
	}}, nil, nil, nil, nil)
	require.NoError(t, err)
	return planned
}

func nodeConfig(t *testing.T, planned *plan.Plan, address string) modulespec.ResearchPlan {
	t.Helper()
	for _, node := range planned.Nodes() {
		if node.Address == address {
			decoded, err := modulespec.DecodeResearchPlan(node.Config)
			require.NoError(t, err)
			return decoded
		}
	}
	require.FailNow(t, "missing node", address)
	return modulespec.ResearchPlan{}
}

func TestParseOverrideMode(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		input   string
		want    diverge.OverrideMode
		wantErr bool
	}{
		{name: "empty defaults to merge", input: "", want: diverge.OverrideModeMerge},
		{name: "merge", input: "merge", want: diverge.OverrideModeMerge},
		{name: "replace", input: "replace", want: diverge.OverrideModeReplace},
		{name: "invalid", input: "append", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := diverge.ParseOverrideMode(tt.input)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestExportNodeHCL_MasksSensitiveAttrsAndSymbols(t *testing.T) {
	t.Parallel()
	planned := makeResearchPlan(t)
	exported, err := diverge.ExportNodeHCL(planned, "research.static.b")
	require.NoError(t, err)

	_, diags := hclsyntax.ParseConfig([]byte(exported.HCL), "export.r42.hcl", hcl.Pos{Line: 1, Column: 1})
	require.False(t, diags.HasErrors(), "%v", diags)
	assert.Equal(t, "research.static.b", exported.NodeAddr)
	assert.Contains(t, exported.HCL, `research "static" "b"`)
	assert.Regexp(t, `(?m)^\s*system_prompt\s*=\s*self\.system_prompt\s*$`, exported.HCL)
	assert.Regexp(t, `(?m)^\s*prompt\s*=\s*self\.prompt\s*$`, exported.HCL)
	assert.NotContains(t, exported.HCL, "top-secret system prompt")
	assert.NotContains(t, exported.HCL, "top-secret prompt")
	assert.ElementsMatch(t, []string{"prompt", "system_prompt"}, exported.MaskedAttrs)
	assert.Equal(t, []string{"docker"}, exported.AvailableSymbols.Sandboxes)
	assert.Equal(t, []string{"copilot"}, exported.AvailableSymbols.Harnesses)
	assert.Equal(t, []string{"main"}, exported.AvailableSymbols.ModelProviders)

	again, err := diverge.ExportNodeHCL(planned, "research.static.b")
	require.NoError(t, err)
	assert.Equal(t, exported, again)
}

func TestExportNodeHCL_LegacyCoarseSensitivityFallbackMasksPotentialSecrets(t *testing.T) {
	t.Parallel()
	legacy := baseResearchPlan()
	legacy.SensitiveAttrs = nil
	config := encodeResearchPlan(t, legacy, true)
	planned, err := plan.NewForRunWithTools("workspace", "", []plan.NodeSpec{{
		Address: "research.static.legacy", Kind: "research", Config: config,
	}}, nil, nil, nil, nil)
	require.NoError(t, err)

	exported, err := diverge.ExportNodeHCL(planned, "research.static.legacy")
	require.NoError(t, err)
	assert.Regexp(t, `(?m)^\s*system_prompt\s*=\s*self\.system_prompt\s*$`, exported.HCL)
	assert.Regexp(t, `(?m)^\s*prompt\s*=\s*self\.prompt\s*$`, exported.HCL)
	assert.NotContains(t, exported.HCL, "top-secret system prompt")
	assert.NotContains(t, exported.HCL, "top-secret prompt")
	assert.ElementsMatch(t, []string{"prompt", "system_prompt"}, exported.MaskedAttrs)
}

func TestExportNodeHCL_MasksNestedSensitiveFields(t *testing.T) {
	t.Parallel()
	const (
		qcSecret           = "qc-criteria-secret-value"
		collectionQCSecret = "collection-qc-criteria-secret-value"
	)
	tests := []struct {
		name          string
		mutate        func(*modulespec.ResearchPlan)
		secret        string
		wantSelf      string
		wantMasked    string
		wantSensitive string
		checkCriteria func(*testing.T, modulespec.ResearchPlan, string)
	}{
		{
			name: "qc criteria",
			mutate: func(researchPlan *modulespec.ResearchPlan) {
				researchPlan.SensitiveAttrs = []string{"prompt", "system_prompt", "qc"}
				researchPlan.Config.QC.Criteria = cty.MapVal(map[string]cty.Value{
					"quality": cty.StringVal(qcSecret),
				})
			},
			secret:        qcSecret,
			wantSelf:      "self.qc.criteria",
			wantMasked:    "qc.criteria",
			wantSensitive: "qc",
			checkCriteria: func(t *testing.T, updated modulespec.ResearchPlan, secret string) {
				t.Helper()
				require.NotNil(t, updated.Config.QC)
				assert.Equal(t, secret, updated.Config.QC.Criteria.Index(cty.StringVal("quality")).AsString())
			},
		},
		{
			name: "collection_qc criteria",
			mutate: func(researchPlan *modulespec.ResearchPlan) {
				researchPlan.SensitiveAttrs = []string{"prompt", "system_prompt", "collection_qc"}
				researchPlan.Config.CollectionQC = &researchspec.CollectionQCConfig{
					Criteria: cty.MapVal(map[string]cty.Value{
						"sufficiency": cty.StringVal(collectionQCSecret),
					}),
					Model: stringPointer("collection-qc-model"),
				}
			},
			secret:        collectionQCSecret,
			wantSelf:      "self.collection_qc.criteria",
			wantMasked:    "collection_qc.criteria",
			wantSensitive: "collection_qc",
			checkCriteria: func(t *testing.T, updated modulespec.ResearchPlan, secret string) {
				t.Helper()
				require.NotNil(t, updated.Config.CollectionQC)
				assert.Equal(t, secret, updated.Config.CollectionQC.Criteria.Index(cty.StringVal("sufficiency")).AsString())
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			researchPlan := baseResearchPlan()
			tt.mutate(&researchPlan)
			planned := makeSingleResearchPlan(t, researchPlan)

			exported, err := diverge.ExportNodeHCL(planned, "research.static.secret")
			require.NoError(t, err)
			_, diags := hclsyntax.ParseConfig([]byte(exported.HCL), "export.r42.hcl", hcl.Pos{Line: 1, Column: 1})
			require.False(t, diags.HasErrors(), "%v", diags)
			assert.NotContains(t, exported.HCL, tt.secret)
			assert.Contains(t, exported.HCL, tt.wantSelf)
			assert.Contains(t, exported.MaskedAttrs, tt.wantMasked)

			result, err := diverge.EvaluateOverride(planned, "research.static.secret", `
research "static" "secret" {
  model = "changed-model"
}
`, diverge.OverrideModeMerge)
			require.NoError(t, err)
			updated := nodeConfig(t, result.UpdatedPlan, "research.static.secret")
			assert.Contains(t, updated.SensitiveAttrs, tt.wantSensitive)
			tt.checkCriteria(t, updated, tt.secret)

			reExported, err := diverge.ExportNodeHCL(result.UpdatedPlan, "research.static.secret")
			require.NoError(t, err)
			assert.NotContains(t, reExported.HCL, tt.secret)
			assert.Contains(t, reExported.HCL, tt.wantSelf)
			assert.Contains(t, reExported.MaskedAttrs, tt.wantMasked)
		})
	}
}

func TestExportNodeHCL_MasksSensitiveImportArtifact(t *testing.T) {
	t.Parallel()
	const secret = "import-artifact-secret-source"
	sources := cty.TupleVal([]cty.Value{cty.ObjectVal(map[string]cty.Value{
		"kind": cty.StringVal("artifact"),
		"id":   cty.StringVal(secret),
	})})
	researchPlan := baseResearchPlan()
	researchPlan.SensitiveAttrs = []string{"prompt", "system_prompt", "import_artifact"}
	researchPlan.Config.Imports = []researchspec.ImportArtifact{{
		Name:    "source",
		Desc:    "imports upstream artifact",
		Sources: sources,
	}}
	planned := makeSingleResearchPlan(t, researchPlan)

	exported, err := diverge.ExportNodeHCL(planned, "research.static.secret")
	require.NoError(t, err)
	_, diags := hclsyntax.ParseConfig([]byte(exported.HCL), "export.r42.hcl", hcl.Pos{Line: 1, Column: 1})
	require.False(t, diags.HasErrors(), "%v", diags)
	assert.NotContains(t, exported.HCL, secret)
	assert.Contains(t, exported.HCL, `import_artifact "source"`)
	assert.Contains(t, exported.HCL, `self.import_artifact["source"].sources`)
	assert.Contains(t, exported.MaskedAttrs, "import_artifact.source.sources")

	result, err := diverge.EvaluateOverride(planned, "research.static.secret", `
research "static" "secret" {
  model = "changed-model"
}
`, diverge.OverrideModeMerge)
	require.NoError(t, err)
	updated := nodeConfig(t, result.UpdatedPlan, "research.static.secret")
	require.Len(t, updated.Config.Imports, 1)
	assert.Equal(t, "source", updated.Config.Imports[0].Name)
	assert.Equal(t, "imports upstream artifact", updated.Config.Imports[0].Desc)
	assert.True(t, updated.Config.Imports[0].Sources.RawEquals(sources))

	reExported, err := diverge.ExportNodeHCL(result.UpdatedPlan, "research.static.secret")
	require.NoError(t, err)
	assert.NotContains(t, reExported.HCL, secret)
	assert.Contains(t, reExported.MaskedAttrs, "import_artifact.source.sources")
}

func TestEvaluateOverride_MergePreservesUnmentionedFields(t *testing.T) {
	t.Parallel()
	planned := makeResearchPlan(t)
	result, err := diverge.EvaluateOverride(planned, "research.static.b", `
research "static" "b" {
  qc {
    max_rounds = 6
  }
  artifact "first" {
    type = "file"
    path = "new-first.md"
    description = "replaced first artifact"
  }
}
`, diverge.OverrideModeMerge)
	require.NoError(t, err)
	require.Empty(t, result.Diagnostics)
	assert.Equal(t, []string{"research.static.b", "research.static.c"}, result.RerunAddrs)
	assert.Equal(t, []string{"research.static.a", "research.static.d"}, result.ClonedAddrs)

	updated := nodeConfig(t, result.UpdatedPlan, "research.static.b")
	require.NotNil(t, updated.Config.QC)
	assert.Equal(t, 6, updated.Config.QC.MaxRounds)
	require.NotNil(t, updated.Config.QC.Model)
	assert.Equal(t, "base-qc-model", *updated.Config.QC.Model)
	require.NotNil(t, updated.Config.QC.ReviseTriage)
	require.NotNil(t, updated.Config.QC.ReviseTriage.Model)
	assert.Equal(t, "base-triage-model", *updated.Config.QC.ReviseTriage.Model)
	assert.Equal(t, 60*time.Second, updated.Config.QC.ReviseTriage.Timeout)
	require.NotNil(t, updated.Config.Prompt)
	assert.Equal(t, "top-secret prompt", *updated.Config.Prompt)
	assert.Equal(t, "top-secret system prompt", updated.Config.SystemPrompt)
	require.Len(t, updated.Config.Artifacts, 2)
	assert.Equal(t, "new-first.md", updated.Config.Artifacts[0].Path)
	assert.Equal(t, "second", updated.Config.Artifacts[1].Name)
	assert.Contains(t, updated.SensitiveAttrs, "prompt")
	assert.Contains(t, updated.SensitiveAttrs, "system_prompt")
}

func TestEvaluateOverride_MergeReviseTriageUsesSelfContext(t *testing.T) {
	t.Parallel()
	planned := makeResearchPlan(t)
	result, err := diverge.EvaluateOverride(planned, "research.static.b", `
research "static" "b" {
  qc {
    revise_triage {
      model   = "fast-v2"
      timeout = self.qc.revise_triage.timeout
    }
  }
}
`, diverge.OverrideModeMerge)
	require.NoError(t, err)
	updated := nodeConfig(t, result.UpdatedPlan, "research.static.b")
	require.NotNil(t, updated.Config.QC)
	require.NotNil(t, updated.Config.QC.ReviseTriage)
	assert.Equal(t, "fast-v2", *updated.Config.QC.ReviseTriage.Model)
	assert.Equal(t, 60*time.Second, updated.Config.QC.ReviseTriage.Timeout)
	assert.Equal(t, 3, updated.Config.QC.MaxRounds)
}

func TestEvaluateOverride_ReplaceReusesMaskedFieldsAndDisablesReviseTriage(t *testing.T) {
	t.Parallel()
	planned := makeResearchPlan(t)
	result, err := diverge.EvaluateOverride(planned, "research.static.b", `
research "static" "b" {
  model         = "base-model"
  system_prompt = self.system_prompt
  prompt        = self.prompt
}
`, diverge.OverrideModeReplace)
	require.NoError(t, err)
	updated := nodeConfig(t, result.UpdatedPlan, "research.static.b")
	assert.Nil(t, updated.Config.QC)
	require.NotNil(t, updated.Config.Prompt)
	assert.Equal(t, "top-secret prompt", *updated.Config.Prompt)
	assert.Equal(t, "top-secret system prompt", updated.Config.SystemPrompt)
	assert.Empty(t, updated.Config.Artifacts)
}

func TestComputeDivergeSubgraph_KahnOrderAndValidation(t *testing.T) {
	t.Parallel()
	planned := makeResearchPlan(t)
	rerun, cloned, err := diverge.ComputeDivergeSubgraph(planned, []string{"research.static.b", "research.static.b"})
	require.NoError(t, err)
	assert.Equal(t, []string{"research.static.b", "research.static.c"}, rerun)
	assert.Equal(t, []string{"research.static.a", "research.static.d"}, cloned)

	firstRerun, firstCloned, err := diverge.ComputeDivergeSubgraph(planned, []string{"research.static.b"})
	require.NoError(t, err)
	assert.Equal(t, rerun, firstRerun)
	assert.Equal(t, cloned, firstCloned)

	_, _, err = diverge.ComputeDivergeSubgraph(planned, nil)
	require.Error(t, err)
	_, _, err = diverge.ComputeDivergeSubgraph(planned, []string{"research.static.unknown"})
	require.Error(t, err)
}

func TestDiverge_Adversarial(t *testing.T) {
	t.Parallel()
	planned := makeResearchPlan(t)

	t.Run("probe 1 block label count and DAG meta guards", func(t *testing.T) {
		t.Parallel()
		overrides := []string{
			`research "static" "wrong" { model = "m" system_prompt = "s" }`,
			`research "static" "b" { model = "m" system_prompt = "s" } research "static" "c" { model = "m" system_prompt = "s" }`,
			`research "static" "b" { model = "m" system_prompt = "s" depends_on = [] }`,
			`research "static" "b" { model = "m" system_prompt = "s" for_each = {} }`,
			`research "static" "b" { model = "m" system_prompt = "s" count = 1 }`,
		}
		for _, override := range overrides {
			result, err := diverge.EvaluateOverride(planned, "research.static.b", override, diverge.OverrideModeMerge)
			require.Error(t, err, override)
			assert.NotEmpty(t, result.Diagnostics, override)
		}
	})

	t.Run("probe 2 impure functions rejected", func(t *testing.T) {
		t.Parallel()
		overrides := []string{
			`research "static" "b" { model = file("/etc/passwd") system_prompt = "s" }`,
			`research "static" "b" { model = cwd() system_prompt = "s" }`,
		}
		for _, override := range overrides {
			result, err := diverge.EvaluateOverride(planned, "research.static.b", override, diverge.OverrideModeMerge)
			require.Error(t, err, override)
			assert.NotEmpty(t, result.Diagnostics, override)
		}
	})

	t.Run("probe 3 explicit null provider breaks revise triage inheritance", func(t *testing.T) {
		t.Parallel()
		result, err := diverge.EvaluateOverride(planned, "research.static.b", `
research "static" "b" {
  qc {
    model_provider = null
  }
}
`, diverge.OverrideModeMerge)
		require.Error(t, err)
		assert.NotEmpty(t, result.Diagnostics)
	})

	t.Run("probe 4 input plan immutable and sensitive marks retained", func(t *testing.T) {
		t.Parallel()
		before, err := plan.Marshal(planned)
		require.NoError(t, err)
		result, err := diverge.EvaluateOverride(planned, "research.static.b", `
research "static" "b" {
  qc { max_rounds = 7 }
}
`, diverge.OverrideModeMerge)
		require.NoError(t, err)
		after, err := plan.Marshal(planned)
		require.NoError(t, err)
		assert.Equal(t, before, after)

		updated := nodeConfig(t, result.UpdatedPlan, "research.static.b")
		assert.Contains(t, updated.SensitiveAttrs, "prompt")
		assert.Contains(t, updated.SensitiveAttrs, "system_prompt")
		for _, node := range result.UpdatedPlan.Nodes() {
			if node.Address == "research.static.b" {
				assert.True(t, corespec.IsSensitive(node.Config.GetAttr("payload")))
			}
		}
	})

	t.Run("probe 5 scope and deterministic outputs", func(t *testing.T) {
		t.Parallel()
		scopeAddresses := []string{"module.sub.research.static.a", "s3_folder.out", "research.dynamic.tasks"}
		for _, address := range scopeAddresses {
			_, err := diverge.ExportNodeHCL(planned, address)
			require.Error(t, err)
			_, err = diverge.EvaluateOverride(planned, address, `research "static" "a" { model = "m" system_prompt = "s" }`, diverge.OverrideModeMerge)
			require.Error(t, err)
			_, _, err = diverge.ComputeDivergeSubgraph(planned, []string{address})
			require.Error(t, err)
		}
		firstExport, err := diverge.ExportNodeHCL(planned, "research.static.b")
		require.NoError(t, err)
		firstRerun, firstCloned, err := diverge.ComputeDivergeSubgraph(planned, []string{"research.static.b"})
		require.NoError(t, err)
		for range 5 {
			exported, err := diverge.ExportNodeHCL(planned, "research.static.b")
			require.NoError(t, err)
			rerun, cloned, err := diverge.ComputeDivergeSubgraph(planned, []string{"research.static.b"})
			require.NoError(t, err)
			assert.Equal(t, firstExport, exported)
			assert.NotContains(t, exported.HCL, "top-secret")
			assert.Equal(t, firstRerun, rerun)
			assert.Equal(t, firstCloned, cloned)
		}
	})
}
