package plan_test

import (
	"testing"

	"github.com/lonegunmanb/r42/internal/plan"
	corespec "github.com/lonegunmanb/r42/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zclconf/go-cty/cty"
)

func TestValidateZeroPlaintextSecretsRejectsNilPlan(t *testing.T) {
	t.Parallel()

	err := plan.ValidateZeroPlaintextSecrets(nil)

	require.Error(t, err)
}

func TestValidateZeroPlaintextSecretsAllowsReferencesEmptyAndUnknownValues(t *testing.T) {
	t.Parallel()

	child := secretGuardTestPlan(t, []plan.NodeSpec{{
		Address: "s3_folder.out",
		Kind:    "s3_folder",
		Config: cty.ObjectVal(map[string]cty.Value{
			"payload": cty.StringVal(`{"provider":{"region":"us-east-1","access_key_ref":"AWS_ACCESS_KEY_ID"},"folder":{"bucket":"reports"}}`),
		}),
	}})
	planned := secretGuardTestPlan(t, []plan.NodeSpec{
		{
			Address: "model_provider.primary",
			Kind:    "model_provider",
			Config: cty.ObjectVal(map[string]cty.Value{
				"api_key":           cty.StringVal(""),
				"api_key_ref":       cty.StringVal("OPENAI_API_KEY"),
				"bearer_token":      cty.NullVal(cty.String),
				"bearer_token_ref":  cty.StringVal("BEARER_TOKEN"),
				"access_key":        cty.StringVal("   "),
				"secret_key":        cty.UnknownVal(cty.String),
				"secret_access_key": cty.StringVal(""),
				"session_token":     cty.NullVal(cty.String),
				"session_token_ref": cty.StringVal("AWS_SESSION_TOKEN"),
				"headers": cty.MapVal(map[string]cty.Value{
					"X-Project": cty.StringVal("r42"),
				}),
				"prompt": corespec.MarkSensitive(cty.StringVal("public")),
				"nested": cty.ObjectVal(map[string]cty.Value{
					"access_key_id_ref": cty.StringVal("AWS_ACCESS_KEY_ID"),
				}),
			}),
		},
		{Address: "research.empty", Kind: "research", Config: cty.NilVal},
		{
			Address: "module.child",
			Kind:    "module",
			Config:  cty.EmptyObjectVal,
			Module:  &plan.ModuleSpec{Plan: child},
		},
	})

	var err error
	require.NotPanics(t, func() {
		err = plan.ValidateZeroPlaintextSecrets(planned)
	})
	require.NoError(t, err)
}

func TestValidateZeroPlaintextSecretsRejectsPlaintextCredentialsWithoutLeakingValues(t *testing.T) {
	t.Parallel()

	nestedModulePlan := func(t *testing.T) *plan.Plan {
		t.Helper()
		child := secretGuardTestPlan(t, []plan.NodeSpec{{
			Address: "s3_folder.out",
			Kind:    "s3_folder",
			Config: cty.ObjectVal(map[string]cty.Value{
				"payload": cty.StringVal(`{"provider":{"secret_access_key":"sk-secret-123"}}`),
			}),
		}})
		return secretGuardTestPlan(t, []plan.NodeSpec{{
			Address: "module.child",
			Kind:    "module",
			Config:  cty.EmptyObjectVal,
			Module:  &plan.ModuleSpec{Plan: child},
		}})
	}

	tests := []struct {
		name      string
		build     func(t *testing.T) *plan.Plan
		wantNode  string
		wantField string
	}{
		{
			name: "api_key",
			build: func(t *testing.T) *plan.Plan {
				t.Helper()
				return secretGuardConfigPlan(t, cty.ObjectVal(map[string]cty.Value{
					"api_key": cty.StringVal("sk-secret-123"),
				}))
			},
			wantNode:  "research.secret",
			wantField: "api_key",
		},
		{
			name: "bearer_token",
			build: func(t *testing.T) *plan.Plan {
				t.Helper()
				return secretGuardConfigPlan(t, cty.ObjectVal(map[string]cty.Value{
					"bearer_token": cty.StringVal("sk-secret-123"),
				}))
			},
			wantNode:  "research.secret",
			wantField: "bearer_token",
		},
		{
			name: "access_key",
			build: func(t *testing.T) *plan.Plan {
				t.Helper()
				return secretGuardConfigPlan(t, cty.ObjectVal(map[string]cty.Value{
					"access_key": cty.StringVal("sk-secret-123"),
				}))
			},
			wantNode:  "research.secret",
			wantField: "access_key",
		},
		{
			name: "access_key_id",
			build: func(t *testing.T) *plan.Plan {
				t.Helper()
				return secretGuardConfigPlan(t, cty.ObjectVal(map[string]cty.Value{
					"access_key_id": cty.StringVal("sk-secret-123"),
				}))
			},
			wantNode:  "research.secret",
			wantField: "access_key_id",
		},
		{
			name: "secret_key",
			build: func(t *testing.T) *plan.Plan {
				t.Helper()
				return secretGuardConfigPlan(t, cty.ObjectVal(map[string]cty.Value{
					"secret_key": cty.StringVal("sk-secret-123"),
				}))
			},
			wantNode:  "research.secret",
			wantField: "secret_key",
		},
		{
			name: "secret_access_key",
			build: func(t *testing.T) *plan.Plan {
				t.Helper()
				return secretGuardConfigPlan(t, cty.ObjectVal(map[string]cty.Value{
					"secret_access_key": cty.StringVal("sk-secret-123"),
				}))
			},
			wantNode:  "research.secret",
			wantField: "secret_access_key",
		},
		{
			name: "session_token",
			build: func(t *testing.T) *plan.Plan {
				t.Helper()
				return secretGuardConfigPlan(t, cty.ObjectVal(map[string]cty.Value{
					"session_token": cty.StringVal("sk-secret-123"),
				}))
			},
			wantNode:  "research.secret",
			wantField: "session_token",
		},
		{
			name: "payload raw json Pascal case session token",
			build: func(t *testing.T) *plan.Plan {
				t.Helper()
				return secretGuardConfigPlan(t, cty.ObjectVal(map[string]cty.Value{
					"payload": cty.StringVal(`{"provider":{"SessionToken":"sk-secret-123"}}`),
				}))
			},
			wantNode:  "research.secret",
			wantField: "SessionToken",
		},
		{
			name: "payload raw json authorization header",
			build: func(t *testing.T) *plan.Plan {
				t.Helper()
				return secretGuardConfigPlan(t, cty.ObjectVal(map[string]cty.Value{
					"payload": cty.StringVal(`{"provider":{"headers":{"Authorization":"Bearer sk-secret-123","X-Project":"r42"}}}`),
				}))
			},
			wantNode:  "research.secret",
			wantField: "Authorization",
		},
		{
			name: "config object authorization header",
			build: func(t *testing.T) *plan.Plan {
				t.Helper()
				return secretGuardConfigPlan(t, cty.ObjectVal(map[string]cty.Value{
					"headers": cty.MapVal(map[string]cty.Value{
						"authorization": cty.StringVal("Bearer sk-secret-123"),
					}),
				}))
			},
			wantNode:  "research.secret",
			wantField: "authorization",
		},
		{
			name: "payload raw json large number before credential",
			build: func(t *testing.T) *plan.Plan {
				t.Helper()
				return secretGuardConfigPlan(t, cty.ObjectVal(map[string]cty.Value{
					"payload": cty.StringVal(`{"large":1e400,"api_key":"sk-secret-123"}`),
				}))
			},
			wantNode:  "research.secret",
			wantField: "api_key",
		},
		{
			name: "nested object credential",
			build: func(t *testing.T) *plan.Plan {
				t.Helper()
				return secretGuardConfigPlan(t, cty.ObjectVal(map[string]cty.Value{
					"provider": cty.ObjectVal(map[string]cty.Value{
						"api_key": cty.StringVal("sk-secret-123"),
					}),
				}))
			},
			wantNode:  "research.secret",
			wantField: "provider.api_key",
		},
		{
			name: "number credential value",
			build: func(t *testing.T) *plan.Plan {
				t.Helper()
				return secretGuardConfigPlan(t, cty.ObjectVal(map[string]cty.Value{
					"api_key": cty.NumberIntVal(42),
				}))
			},
			wantNode:  "research.secret",
			wantField: "api_key",
		},
		{
			name: "object credential value",
			build: func(t *testing.T) *plan.Plan {
				t.Helper()
				return secretGuardConfigPlan(t, cty.ObjectVal(map[string]cty.Value{
					"api_key": cty.ObjectVal(map[string]cty.Value{
						"value": cty.StringVal("sk-secret-123"),
					}),
				}))
			},
			wantNode:  "research.secret",
			wantField: "api_key",
		},
		{
			name: "payload raw json snake case",
			build: func(t *testing.T) *plan.Plan {
				t.Helper()
				return secretGuardConfigPlan(t, cty.ObjectVal(map[string]cty.Value{
					"payload": cty.StringVal(`{"provider":{"secret_access_key":"sk-secret-123"}}`),
				}))
			},
			wantNode:  "research.secret",
			wantField: "secret_access_key",
		},
		{
			name: "payload raw json pascal case",
			build: func(t *testing.T) *plan.Plan {
				t.Helper()
				return secretGuardConfigPlan(t, cty.ObjectVal(map[string]cty.Value{
					"payload": cty.StringVal(`{"provider":{"SecretAccessKey":"sk-secret-123"}}`),
				}))
			},
			wantNode:  "research.secret",
			wantField: "SecretAccessKey",
		},
		{
			name: "payload raw json nested array",
			build: func(t *testing.T) *plan.Plan {
				t.Helper()
				return secretGuardConfigPlan(t, cty.ObjectVal(map[string]cty.Value{
					"payload": cty.StringVal(`{"credentials":[{"api_key":"sk-secret-123"}]}`),
				}))
			},
			wantNode:  "research.secret",
			wantField: "api_key",
		},
		{
			name: "sensitive marked leaf",
			build: func(t *testing.T) *plan.Plan {
				t.Helper()
				return secretGuardConfigPlan(t, cty.ObjectVal(map[string]cty.Value{
					"api_key": corespec.MarkSensitive(cty.StringVal("sk-secret-123")),
				}))
			},
			wantNode:  "research.secret",
			wantField: "api_key",
		},
		{
			name: "sensitive marked payload",
			build: func(t *testing.T) *plan.Plan {
				t.Helper()
				return secretGuardConfigPlan(t, cty.ObjectVal(map[string]cty.Value{
					"payload": corespec.MarkSensitive(cty.StringVal(`{"provider":{"secret_access_key":"sk-secret-123"}}`)),
				}))
			},
			wantNode:  "research.secret",
			wantField: "secret_access_key",
		},
		{
			name: "sensitive marked whole config",
			build: func(t *testing.T) *plan.Plan {
				t.Helper()
				return secretGuardConfigPlan(t, corespec.MarkSensitive(cty.ObjectVal(map[string]cty.Value{
					"api_key": cty.StringVal("sk-secret-123"),
				})))
			},
			wantNode:  "research.secret",
			wantField: "api_key",
		},
		{
			name:      "nested module",
			build:     nestedModulePlan,
			wantNode:  "module.child.s3_folder.out",
			wantField: "secret_access_key",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			planned := tt.build(t)
			var err error
			require.NotPanics(t, func() {
				err = plan.ValidateZeroPlaintextSecrets(planned)
			})
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantNode)
			assert.Contains(t, err.Error(), tt.wantField)
			assert.NotContains(t, err.Error(), "sk-secret-123")
		})
	}
}

func secretGuardTestPlan(t *testing.T, nodes []plan.NodeSpec) *plan.Plan {
	t.Helper()
	planned, err := plan.NewWithContextAndLocals("root", nodes, nil, nil, nil)
	require.NoError(t, err)
	return planned
}

func secretGuardConfigPlan(t *testing.T, config cty.Value) *plan.Plan {
	t.Helper()
	return secretGuardTestPlan(t, []plan.NodeSpec{{
		Address: "research.secret",
		Kind:    "research",
		Config:  config,
	}})
}
