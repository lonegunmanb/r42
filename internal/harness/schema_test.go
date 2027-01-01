package harness_test

import (
	"encoding/json"
	"sync"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/hashicorp/hcl/v2/hclwrite"
	"github.com/lonegunmanb/golden"
	"github.com/lonegunmanb/r42/internal/config"
	"github.com/lonegunmanb/r42/internal/harness"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zclconf/go-cty/cty"
)

type harnessTestConfig struct {
	*golden.BaseConfig
}

var registerHarnessBlock sync.Once

func TestHarnessBlockContract(t *testing.T) {
	t.Parallel()

	block := new(harness.HarnessBlock)
	assert.Empty(t, block.Type())
	assert.Equal(t, "harness", block.BlockType())
	assert.Equal(t, 2, block.AddressLength())
	assert.False(t, block.CanExecutePrePlan())
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestHarnessBlockPlansLocalDiscoveryAndRemoteVariants(t *testing.T) {
	registerHarnessBlock.Do(func() { golden.RegisterBlock(new(harness.HarnessBlock)) })

	tests := []struct {
		name           string
		body           string
		wantSource     string
		wantVersion    string
		wantSignature  string
		wantSigningKey string
		wantLocal      bool
		wantEnvRefs    map[string]string
		wantOptions    map[string]any
	}{
		{
			name:          "local discovery when source and version omitted",
			body:          ``,
			wantSignature: "auto",
			wantLocal:     true,
			wantEnvRefs:   map[string]string{},
			wantOptions:   map[string]any{},
		},
		{
			name:          "local discovery treats explicit null maps as empty",
			body:          "env_refs = null\noptions = null",
			wantSignature: "auto",
			wantLocal:     true,
			wantEnvRefs:   map[string]string{},
			wantOptions:   map[string]any{},
		},
		{
			name:          "remote defaults signature to auto",
			body:          "source = \"github.com/example/harness\"\nversion = \"1.2.3\"",
			wantSource:    "github.com/example/harness",
			wantVersion:   "1.2.3",
			wantSignature: "auto",
			wantEnvRefs:   map[string]string{},
			wantOptions:   map[string]any{},
		},
		{
			name:           "auto accepts optional pgp fallback key",
			body:           "source = \"github.com/example/harness\"\nversion = \"1.2.3\"\nsignature = \"auto\"\nsigning_key = \"PGP KEY\"",
			wantSource:     "github.com/example/harness",
			wantVersion:    "1.2.3",
			wantSignature:  "auto",
			wantSigningKey: "PGP KEY",
			wantEnvRefs:    map[string]string{},
			wantOptions:    map[string]any{},
		},
		{
			name:           "pgp requires and stores signing key",
			body:           "source = \"github.com/example/harness\"\nversion = \"1.2.3\"\nsignature = \"pgp\"\nsigning_key = \"PGP KEY\"",
			wantSource:     "github.com/example/harness",
			wantVersion:    "1.2.3",
			wantSignature:  "pgp",
			wantSigningKey: "PGP KEY",
			wantEnvRefs:    map[string]string{},
			wantOptions:    map[string]any{},
		},
		{
			name:          "attestation signature",
			body:          "source = \"github.com/example/harness\"\nversion = \"1.2.3\"\nsignature = \"attestation\"",
			wantSource:    "github.com/example/harness",
			wantVersion:   "1.2.3",
			wantSignature: "attestation",
			wantEnvRefs:   map[string]string{},
			wantOptions:   map[string]any{},
		},
		{
			name:          "none signature",
			body:          "source = \"github.com/example/harness\"\nversion = \"1.2.3\"\nsignature = \"none\"",
			wantSource:    "github.com/example/harness",
			wantVersion:   "1.2.3",
			wantSignature: "none",
			wantEnvRefs:   map[string]string{},
			wantOptions:   map[string]any{},
		},
		{
			name: "env refs and json normalized options",
			body: `
source  = "github.com/example/harness"
version = "1.2.3"
env_refs = {
  GITHUB_TOKEN = "HARNESS_GITHUB_TOKEN"
  API_KEY      = "HARNESS_API_KEY"
}
options = {
  concurrency = 3
  verbose     = true
  labels      = ["a", "b"]
  nested = {
    threshold = 0.5
    missing   = null
  }
}
`,
			wantSource:    "github.com/example/harness",
			wantVersion:   "1.2.3",
			wantSignature: "auto",
			wantLocal:     false,
			wantEnvRefs: map[string]string{
				"GITHUB_TOKEN": "HARNESS_GITHUB_TOKEN",
				"API_KEY":      "HARNESS_API_KEY",
			},
			wantOptions: map[string]any{
				"concurrency": float64(3),
				"verbose":     true,
				"labels":      []any{"a", "b"},
				"nested": map[string]any{
					"threshold": 0.5,
					"missing":   nil,
				},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := parseHarnessConfig(t, "harness \"primary\" {\n"+tc.body+"\n}\n")
			require.NoError(t, cfg.RunPlan())

			blocks := golden.Blocks[*harness.HarnessBlock](cfg)
			require.Len(t, blocks, 1)
			block := blocks[0]

			spec := block.HarnessSpec()
			assert.Equal(t, "harness.primary", spec.Address)
			assert.Equal(t, "primary", spec.Name)
			assert.Equal(t, tc.wantSource, spec.Source)
			assert.Equal(t, tc.wantVersion, spec.Version)
			assert.Equal(t, tc.wantSignature, spec.Signature)
			assert.Equal(t, tc.wantSigningKey, spec.SigningKey)
			assert.Equal(t, tc.wantLocal, spec.LocalDiscovery)
			assert.False(t, spec.Implicit)
			assert.Equal(t, tc.wantEnvRefs, spec.EnvRefs)
			assert.Equal(t, tc.wantOptions, spec.Options)

			value := block.Value()
			assert.Equal(t, "harness.primary", value.GetAttr("address").AsString())
			assert.Equal(t, "harness", value.GetAttr("kind").AsString())
			assert.Equal(t, "primary", value.GetAttr("name").AsString())
			assert.Equal(t, tc.wantSource, value.GetAttr("source").AsString())
			assert.Equal(t, tc.wantVersion, value.GetAttr("version").AsString())
			assert.Equal(t, tc.wantSignature, value.GetAttr("signature").AsString())
			assert.Equal(t, tc.wantLocal, value.GetAttr("local_discovery").True())

			exported := cfg.EvalContext().Variables["harness"].GetAttr("primary")
			assert.Equal(t, tc.wantSignature, exported.GetAttr("signature").AsString())
		})
	}
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestHarnessBlockRejectsInvalidSchemaValues(t *testing.T) {
	registerHarnessBlock.Do(func() { golden.RegisterBlock(new(harness.HarnessBlock)) })

	tests := []struct {
		name    string
		body    string
		wantErr string
	}{
		{
			name:    "source without version",
			body:    `source = "github.com/example/harness"`,
			wantErr: "harness source and version must be provided together",
		},
		{
			name:    "version without source",
			body:    `version = "1.2.3"`,
			wantErr: "harness source and version must be provided together",
		},
		{
			name:    "blank source rejected",
			body:    "source = \"  \"\nversion = \"1.2.3\"",
			wantErr: "harness source must not be empty",
		},
		{
			name:    "blank version rejected",
			body:    "source = \"github.com/example/harness\"\nversion = \"\"",
			wantErr: "harness version must not be empty",
		},
		{
			name:    "invalid signature",
			body:    "source = \"github.com/example/harness\"\nversion = \"1.2.3\"\nsignature = \"cosign\"",
			wantErr: "harness signature must be one of auto, attestation, pgp, or none",
		},
		{
			name:    "explicit empty signature rejected",
			body:    "signature = \"\"",
			wantErr: "harness signature must be one of auto, attestation, pgp, or none",
		},
		{
			name:    "pgp requires signing key",
			body:    "source = \"github.com/example/harness\"\nversion = \"1.2.3\"\nsignature = \"pgp\"",
			wantErr: "harness signing_key is required when signature is pgp",
		},
		{
			name:    "pgp rejects blank signing key",
			body:    "source = \"github.com/example/harness\"\nversion = \"1.2.3\"\nsignature = \"pgp\"\nsigning_key = \" \"",
			wantErr: "harness signing_key must not be empty",
		},
		{
			name:    "none rejects signing key",
			body:    "source = \"github.com/example/harness\"\nversion = \"1.2.3\"\nsignature = \"none\"\nsigning_key = \"PGP KEY\"",
			wantErr: `harness signing_key is not allowed with signature "none"`,
		},
		{
			name:    "attestation rejects signing key",
			body:    "source = \"github.com/example/harness\"\nversion = \"1.2.3\"\nsignature = \"attestation\"\nsigning_key = \"PGP KEY\"",
			wantErr: `harness signing_key is not allowed with signature "attestation"`,
		},
		{
			name:    "auto rejects blank signing key",
			body:    "signing_key = \"\"",
			wantErr: "harness signing_key must not be empty",
		},
		{
			name:    "env refs must be a map",
			body:    `env_refs = ["A"]`,
			wantErr: "harness env_refs must be a map of strings",
		},
		{
			name:    "env refs empty key",
			body:    "env_refs = { \"\" = \"SECRET\" }",
			wantErr: "harness env_refs keys must not be empty",
		},
		{
			name:    "env refs blank key",
			body:    "env_refs = { \"  \" = \"SECRET\" }",
			wantErr: "harness env_refs keys must not be empty",
		},
		{
			name:    "env refs empty value",
			body:    "env_refs = { A = \"\" }",
			wantErr: `harness env_refs["A"] must not be empty or null`,
		},
		{
			name:    "env refs null value",
			body:    "env_refs = { A = null }",
			wantErr: `harness env_refs["A"] must not be empty or null`,
		},
		{
			name:    "env refs non string value",
			body:    "env_refs = { A = 42 }",
			wantErr: `harness env_refs["A"] must be a string`,
		},
		{
			name:    "options list rejected",
			body:    `options = ["a"]`,
			wantErr: "harness options must be an object or map",
		},
		{
			name:    "options string rejected",
			body:    `options = "value"`,
			wantErr: "harness options must be an object or map",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := parseHarnessConfig(t, "harness \"invalid\" {\n"+tc.body+"\n}\n")
			err := cfg.RunPlan()
			require.Error(t, err)
			assert.ErrorContains(t, err, tc.wantErr)
		})
	}
}

func TestHarnessBlockRejectsUnknownOptionsAndEnvRefs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		block   harness.HarnessBlock
		wantErr string
	}{
		{
			name: "unknown option value",
			block: harness.HarnessBlock{
				Options: cty.ObjectVal(map[string]cty.Value{
					"branch": cty.UnknownVal(cty.String),
				}),
			},
			wantErr: "harness options must not contain unknown values",
		},
		{
			name: "unknown env refs",
			block: harness.HarnessBlock{
				EnvRefs: cty.UnknownVal(cty.Map(cty.String)),
			},
			wantErr: "harness env_refs must be known during plan",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := tc.block.ExecuteDuringPlan()
			require.Error(t, err)
			assert.ErrorContains(t, err, tc.wantErr)
		})
	}
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestHarnessBlockOptionsNumbersStayFiniteAndJSONSerializable(t *testing.T) {
	registerHarnessBlock.Do(func() { golden.RegisterBlock(new(harness.HarnessBlock)) })

	finiteCfg := parseHarnessConfig(t, `
harness "finite" {
  options = {
    limit = 1e300
  }
}
`)
	require.NoError(t, finiteCfg.RunPlan())
	blocks := golden.Blocks[*harness.HarnessBlock](finiteCfg)
	require.Len(t, blocks, 1)
	options := blocks[0].HarnessSpec().Options
	assert.Equal(t, map[string]any{"limit": float64(1e300)}, options)
	encoded, err := json.Marshal(options)
	require.NoError(t, err)
	assert.JSONEq(t, `{"limit": 1e300}`, string(encoded))

	overflowCfg := parseHarnessConfig(t, `
harness "overflow" {
  options = {
    limit = 1e10000
  }
}
`)
	err = overflowCfg.RunPlan()
	require.Error(t, err)
	assert.ErrorContains(t, err, `harness options["limit"]: number is outside the finite float64 range`)
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestHarnessSpecAndImplicitAreDefensivelyCloned(t *testing.T) {
	registerHarnessBlock.Do(func() { golden.RegisterBlock(new(harness.HarnessBlock)) })

	cfg := parseHarnessConfig(t, `
harness "cloned" {
  source  = "github.com/example/harness"
  version = "1.2.3"
  env_refs = {
    GITHUB_TOKEN = "HARNESS_GITHUB_TOKEN"
  }
  options = {
    concurrency = 3
    labels      = ["a", "b"]
    nested = {
      threshold = 0.5
    }
  }
}
`)
	require.NoError(t, cfg.RunPlan())
	blocks := golden.Blocks[*harness.HarnessBlock](cfg)
	require.Len(t, blocks, 1)
	block := blocks[0]

	original := block.HarnessSpec()
	cloned := block.HarnessSpec()
	cloned.EnvRefs["GITHUB_TOKEN"] = "mutated"
	cloned.Options["concurrency"] = "mutated"
	labels, ok := cloned.Options["labels"].([]any)
	require.True(t, ok)
	labels[0] = "mutated"
	nested, ok := cloned.Options["nested"].(map[string]any)
	require.True(t, ok)
	nested["threshold"] = 99.0

	fresh := block.HarnessSpec()
	assert.Equal(t, original, fresh)
	assert.Equal(t, "HARNESS_GITHUB_TOKEN", fresh.EnvRefs["GITHUB_TOKEN"])
	assert.InDelta(t, float64(3), fresh.Options["concurrency"], 0)
	assert.Equal(t, []any{"a", "b"}, fresh.Options["labels"])
	assert.Equal(t, map[string]any{"threshold": 0.5}, fresh.Options["nested"])

	implicit := harness.ImplicitCopilotHarnessSpec()
	assert.Equal(t, config.ImplicitCopilotAddress, implicit.Address)
	assert.Equal(t, "copilot", implicit.Name)
	assert.True(t, implicit.LocalDiscovery)
	assert.True(t, implicit.Implicit)
	assert.Empty(t, implicit.Source)
	assert.Empty(t, implicit.Version)

	source := harness.Spec{
		Address:  "harness.source",
		EnvRefs:  map[string]string{"TOKEN": "SECRET"},
		Options:  map[string]any{"nested": map[string]any{"value": "original"}, "list": []any{"original"}, "scalar": "original"},
		Implicit: false,
	}
	independent := source.Clone()
	independent.Address = "mutated"
	independent.EnvRefs["TOKEN"] = "mutated"
	independentNested, ok := independent.Options["nested"].(map[string]any)
	require.True(t, ok)
	independentNested["value"] = "mutated"
	independentList, ok := independent.Options["list"].([]any)
	require.True(t, ok)
	independentList[0] = "mutated"
	independent.Options["scalar"] = "mutated"

	assert.Equal(t, "harness.source", source.Address)
	assert.Equal(t, "SECRET", source.EnvRefs["TOKEN"])
	sourceNested, ok := source.Options["nested"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "original", sourceNested["value"])
	sourceList, ok := source.Options["list"].([]any)
	require.True(t, ok)
	assert.Equal(t, "original", sourceList[0])
	assert.Equal(t, "original", source.Options["scalar"])

	implicitClone := implicit.Clone()
	implicitClone.Address = "mutated"
	assert.Equal(t, config.ImplicitCopilotAddress, implicit.Address)

	empty := harness.Spec{}
	assert.Equal(t, empty, empty.Clone())
}

func parseHarnessConfig(t *testing.T, source string) *harnessTestConfig {
	t.Helper()

	syntaxFile, diagnostics := hclsyntax.ParseConfig([]byte(source), "harness.r42", hcl.InitialPos)
	require.False(t, diagnostics.HasErrors(), diagnostics.Error())
	writeFile, diagnostics := hclwrite.ParseConfig([]byte(source), "harness.r42", hcl.InitialPos)
	require.False(t, diagnostics.HasErrors(), diagnostics.Error())
	body, ok := syntaxFile.Body.(*hclsyntax.Body)
	require.True(t, ok)

	cfg := &harnessTestConfig{BaseConfig: golden.NewBasicConfig("", "r42", "r42", nil, nil, nil)}
	err := golden.InitConfig(cfg, golden.AsHclBlocks(body.Blocks, writeFile.Body().Blocks()))
	require.NoError(t, err)
	return cfg
}
