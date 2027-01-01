package config

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"

	"github.com/lonegunmanb/r42/internal/actor/config/domain"
	"github.com/lonegunmanb/sofa/nib/actorrt"
)

var packageTestCleanup = func() {}

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m, goleak.Cleanup(func(exitCode int) {
		packageTestCleanup()
		os.Exit(exitCode)
	}))
}

func newConfigTestActor(t *testing.T) (*ConfigActor, *actorrt.MemHarness) {
	t.Helper()
	harness := actorrt.NewMemHarness()
	actor := NewConfigActor("global", actorrt.Config[ConfigCtrl, ConfigDomain]{}, NewConfigLogic())
	actor.SetStateManager(harness.StateManager())
	return actor, harness
}

func resolvedVarsByKey(entries []ResolvedVar) map[string]ResolvedVar {
	out := make(map[string]ResolvedVar, len(entries))
	for _, entry := range entries {
		out[entry.Key] = entry
	}
	return out
}

func TestConfigActor_GuardRequiresConfiguredMode(t *testing.T) {
	t.Parallel()

	actor, harness := newConfigTestActor(t)
	ctx := t.Context()

	_, err := actor.SetSecret(ctx, SetSecretRequest{SecretKey: "api_token"})
	require.ErrorIs(t, err, actorrt.ErrGuardRejected)
	_, err = actor.DeleteSecret(ctx, DeleteSecretRequest{SecretKey: "api_token"})
	require.ErrorIs(t, err, actorrt.ErrGuardRejected)
	_, err = actor.ResolveSecret(ctx, ResolveSecretRequest{SecretKey: "api_token"})
	require.ErrorIs(t, err, actorrt.ErrGuardRejected)
	_, err = actor.SetVars(ctx, SetVarsRequest{Scope: "GLOBAL", Key: "k", ValueJSON: `"v"`})
	require.ErrorIs(t, err, actorrt.ErrGuardRejected)
	_, err = actor.DeleteRunScope(ctx, DeleteRunScopeRequest{RunID: "r1"})
	require.ErrorIs(t, err, actorrt.ErrGuardRejected)

	// A rejected configure attempt must leave the actor unconfigured and persisted-empty.
	_, err = actor.ConfigureMode(ctx, ConfigureModeRequest{Mode: "BOGUS"})
	require.ErrorIs(t, err, domain.ErrInvalidMode)
	assert.Empty(t, harness.StateManager().Keys())

	ack, err := actor.ConfigureMode(ctx, ConfigureModeRequest{Mode: "DEV"})
	require.NoError(t, err)
	assert.True(t, ack.Applied)
	assert.Equal(t, "DEV", ack.Mode)

	_, err = actor.ConfigureMode(ctx, ConfigureModeRequest{Mode: "CLUSTER"})
	require.ErrorIs(t, err, actorrt.ErrGuardRejected, "mode is frozen after the first ConfigureMode")
}

func TestConfigActor_SecretLifecycleAndDualModeResolution(t *testing.T) {
	t.Parallel()

	devActor, _ := newConfigTestActor(t)
	ctx := t.Context()
	_, err := devActor.ConfigureMode(ctx, ConfigureModeRequest{Mode: "DEV"})
	require.NoError(t, err)

	first, err := devActor.SetSecret(ctx, SetSecretRequest{
		SecretKey:     "api_token",
		CiphertextB64: "Y2lwaGVyLTE=",
		KeyVersion:    "v1",
		UpdatedAtUnix: 100,
	})
	require.NoError(t, err)
	assert.True(t, first.Applied)
	assert.Equal(t, 1, first.Revision)

	listed, err := devActor.ListSecrets(ctx, ListSecretsRequest{})
	require.NoError(t, err)
	require.Len(t, listed.Secrets, 1)
	assert.Equal(t, "api_token", listed.Secrets[0].Key)
	assert.Equal(t, "v1", listed.Secrets[0].KeyVersion)
	assert.Equal(t, 1, listed.Secrets[0].Revision)
	assert.Equal(t, int64(100), listed.Secrets[0].UpdatedAtUnix)

	resolved, err := devActor.ResolveSecret(ctx, ResolveSecretRequest{SecretKey: "api_token", EnvFallbackPresent: true})
	require.NoError(t, err)
	assert.Equal(t, string(domain.ResolveUseStored), resolved.Decision)
	assert.Equal(t, "Y2lwaGVyLTE=", resolved.CiphertextB64)
	assert.Equal(t, "v1", resolved.KeyVersion)
	assert.Equal(t, 1, resolved.Revision)
	assert.Equal(t, int64(100), resolved.UpdatedAtUnix)

	second, err := devActor.SetSecret(ctx, SetSecretRequest{
		SecretKey:     "api_token",
		CiphertextB64: "Y2lwaGVyLTI=",
		KeyVersion:    "v2",
		UpdatedAtUnix: 200,
	})
	require.NoError(t, err)
	assert.Equal(t, 2, second.Revision)

	resolved, err = devActor.ResolveSecret(ctx, ResolveSecretRequest{SecretKey: "api_token"})
	require.NoError(t, err)
	assert.Equal(t, string(domain.ResolveUseStored), resolved.Decision)
	assert.Equal(t, "Y2lwaGVyLTI=", resolved.CiphertextB64)
	assert.Equal(t, "v2", resolved.KeyVersion)

	deleteAck, err := devActor.DeleteSecret(ctx, DeleteSecretRequest{SecretKey: "api_token"})
	require.NoError(t, err)
	assert.True(t, deleteAck.Applied)
	_, err = devActor.DeleteSecret(ctx, DeleteSecretRequest{SecretKey: "api_token"})
	require.NoError(t, err, "deleting a missing secret must be idempotent")

	resolved, err = devActor.ResolveSecret(ctx, ResolveSecretRequest{SecretKey: "api_token", EnvFallbackPresent: true})
	require.NoError(t, err)
	assert.Equal(t, string(domain.ResolveUseDevEnvFallback), resolved.Decision)
	assert.Empty(t, resolved.CiphertextB64, "dev fallback must not echo any stored ciphertext")

	resolved, err = devActor.ResolveSecret(ctx, ResolveSecretRequest{SecretKey: "api_token"})
	require.NoError(t, err)
	assert.Equal(t, string(domain.ResolveErrNotFound), resolved.Decision)

	beta, err := devActor.SetSecret(ctx, SetSecretRequest{SecretKey: "beta_key", CiphertextB64: "YmV0YQ==", KeyVersion: "v1", UpdatedAtUnix: 300})
	require.NoError(t, err)
	assert.Equal(t, 3, beta.Revision, "idempotent deletes must not advance the revision")

	_, err = devActor.SetSecret(ctx, SetSecretRequest{SecretKey: "bad=key", CiphertextB64: "TOPSECRETCIPHER", KeyVersion: "v1", UpdatedAtUnix: 400})
	require.ErrorIs(t, err, domain.ErrInvalidSecretKey)
	assert.NotContains(t, err.Error(), "TOPSECRETCIPHER")
	assert.NotContains(t, err.Error(), "bad=key")

	clusterActor, _ := newConfigTestActor(t)
	_, err = clusterActor.ConfigureMode(ctx, ConfigureModeRequest{Mode: "CLUSTER"})
	require.NoError(t, err)
	resolved, err = clusterActor.ResolveSecret(ctx, ResolveSecretRequest{SecretKey: "missing_key", EnvFallbackPresent: true})
	require.NoError(t, err)
	assert.Equal(t, string(domain.ResolveErrNotFound), resolved.Decision, "cluster mode must fail closed even when env fallback exists")

	_, err = clusterActor.SetSecret(ctx, SetSecretRequest{SecretKey: "cluster_key", CiphertextB64: "Y2x1c3Rlcg==", KeyVersion: "v1", UpdatedAtUnix: 500})
	require.NoError(t, err)
	resolved, err = clusterActor.ResolveSecret(ctx, ResolveSecretRequest{SecretKey: "cluster_key"})
	require.NoError(t, err)
	assert.Equal(t, string(domain.ResolveUseStored), resolved.Decision)
}

func TestConfigActor_VarsMergeTombstoneAndMasking(t *testing.T) {
	t.Parallel()

	actor, harness := newConfigTestActor(t)
	ctx := t.Context()
	_, err := actor.ConfigureMode(ctx, ConfigureModeRequest{Mode: "DEV"})
	require.NoError(t, err)

	globalAck, err := actor.SetVars(ctx, SetVarsRequest{Scope: "GLOBAL", Key: "shared", ValueJSON: `"global"`, Sensitive: true})
	require.NoError(t, err)
	assert.Equal(t, 1, globalAck.Revision)
	_, err = actor.SetVars(ctx, SetVarsRequest{Scope: "PROJECT", Key: "shared", ValueJSON: `"project"`, Sensitive: false})
	require.NoError(t, err)
	_, err = actor.SetVars(ctx, SetVarsRequest{Scope: "RUN", RunID: "r1", Key: "shared", ValueJSON: `"run-1"`, Sensitive: false})
	require.NoError(t, err)
	_, err = actor.SetVars(ctx, SetVarsRequest{Scope: "RUN", RunID: "r1", Key: "run_only", ValueJSON: `"r1-only"`})
	require.NoError(t, err)
	_, err = actor.SetVars(ctx, SetVarsRequest{Scope: "RUN", RunID: "r2", Key: "shared", ValueJSON: `"run-2"`, Sensitive: true})
	require.NoError(t, err)

	r1Vars, err := actor.ResolveVars(ctx, ResolveVarsRequest{RunID: "r1"})
	require.NoError(t, err)
	r1ByKey := resolvedVarsByKey(r1Vars.Vars)
	assert.Equal(t, `"run-1"`, r1ByKey["shared"].ValueJSON, "the winning run value must be preserved")
	assert.True(t, r1ByKey["shared"].Sensitive)
	assert.Equal(t, `"r1-only"`, r1ByKey["run_only"].ValueJSON)

	r2Vars, err := actor.ResolveVars(ctx, ResolveVarsRequest{RunID: "r2"})
	require.NoError(t, err)
	assert.Equal(t, `"run-2"`, resolvedVarsByKey(r2Vars.Vars)["shared"].ValueJSON)

	_, err = actor.DeleteRunScope(ctx, DeleteRunScopeRequest{RunID: "r1"})
	require.NoError(t, err)
	_, err = actor.DeleteRunScope(ctx, DeleteRunScopeRequest{RunID: "r1"})
	require.NoError(t, err, "repeated DeleteRunScope must be idempotent")

	_, err = actor.SetVars(ctx, SetVarsRequest{Scope: "RUN", RunID: "r1", Key: "shared", ValueJSON: `"resurrect"`})
	require.ErrorIs(t, err, domain.ErrRunScopeDeleted)

	r1Vars, err = actor.ResolveVars(ctx, ResolveVarsRequest{RunID: "r1"})
	require.NoError(t, err)
	r1ByKey = resolvedVarsByKey(r1Vars.Vars)
	assert.NotContains(t, r1ByKey, "run_only", "deleted run variables must not leak into the merged projection")
	assert.Equal(t, `"project"`, r1ByKey["shared"].ValueJSON)
	assert.True(t, r1ByKey["shared"].Sensitive, "global sensitivity must remain ORed after run deletion")

	r2Vars, err = actor.ResolveVars(ctx, ResolveVarsRequest{RunID: "r2"})
	require.NoError(t, err)
	assert.Contains(t, resolvedVarsByKey(r2Vars.Vars), "shared", "deleting r1 must not affect sibling run r2")

	cold := harness.StateManager().SimulateDeactivate()
	var env actorrt.PersistedEnvelope[ConfigCtrl, ConfigDomain]
	require.NoError(t, cold.Get(ctx, actorrt.KeyActorEnvelope, &env))
	preview := resolvedVarsByKey(domain.ProjectVars(env.Domain, "r2"))
	assert.Equal(t, domain.MaskedValue, preview["shared"].ValueJSON)

	_, err = actor.SetVars(ctx, SetVarsRequest{Scope: "NOPE", Key: "k", ValueJSON: `"v"`})
	require.ErrorIs(t, err, domain.ErrInvalidScope)
}

func TestConfigActor_DeactivateReloadKeepsAllState(t *testing.T) {
	t.Parallel()

	actor, harness := newConfigTestActor(t)
	ctx := t.Context()
	_, err := actor.ConfigureMode(ctx, ConfigureModeRequest{Mode: "CLUSTER"})
	require.NoError(t, err)
	_, err = actor.SetSecret(ctx, SetSecretRequest{
		SecretKey:     "reload_token",
		CiphertextB64: "cmVsb2FkLWNpcGhlcg==",
		KeyVersion:    "v9",
		UpdatedAtUnix: 999,
	})
	require.NoError(t, err)
	_, err = actor.SetVars(ctx, SetVarsRequest{Scope: "GLOBAL", Key: "global_secret", ValueJSON: `"hidden-global"`, Sensitive: true})
	require.NoError(t, err)
	_, err = actor.SetVars(ctx, SetVarsRequest{Scope: "PROJECT", Key: "project_plain", ValueJSON: `"visible-project"`})
	require.NoError(t, err)
	_, err = actor.SetVars(ctx, SetVarsRequest{Scope: "RUN", RunID: "r1", Key: "run_active", ValueJSON: `"run-1"`})
	require.NoError(t, err)
	_, err = actor.SetVars(ctx, SetVarsRequest{Scope: "RUN", RunID: "r2", Key: "run_key", ValueJSON: `"run-2"`})
	require.NoError(t, err)
	_, err = actor.DeleteRunScope(ctx, DeleteRunScopeRequest{RunID: "r2"})
	require.NoError(t, err)

	cold := harness.StateManager().SimulateDeactivate()
	var env actorrt.PersistedEnvelope[ConfigCtrl, ConfigDomain]
	require.NoError(t, cold.Get(ctx, actorrt.KeyActorEnvelope, &env))
	assert.Equal(t, "CLUSTER", env.Control.Mode)
	assert.True(t, env.Control.SecretPresent["reload_token"])
	assert.Equal(t, "cmVsb2FkLWNpcGhlcg==", env.Domain.Secrets["reload_token"].CiphertextB64)
	assert.True(t, env.Domain.GlobalVars["global_secret"].Sensitive)
	assert.Equal(t, `"visible-project"`, env.Domain.ProjectVars["project_plain"].ValueJSON)
	assert.True(t, env.Control.RunScopePresent["r1"])
	assert.False(t, env.Control.RunScopePresent["r2"])
	assert.Equal(t, `"run-1"`, env.Domain.RunVars["r1"]["run_active"].ValueJSON)
	assert.True(t, env.Domain.RunScopeDeleted["r2"])
	assert.NotContains(t, env.Domain.RunVars, "r2")

	reloaded := NewConfigActor("global", actorrt.Config[ConfigCtrl, ConfigDomain]{}, NewConfigLogic())
	reloaded.SetStateManager(cold)

	_, err = reloaded.ConfigureMode(ctx, ConfigureModeRequest{Mode: "DEV"})
	require.ErrorIs(t, err, actorrt.ErrGuardRejected, "persisted mode must block reconfiguration after reload")

	resolved, err := reloaded.ResolveSecret(ctx, ResolveSecretRequest{SecretKey: "reload_token"})
	require.NoError(t, err)
	assert.Equal(t, string(domain.ResolveUseStored), resolved.Decision)
	assert.Equal(t, "cmVsb2FkLWNpcGhlcg==", resolved.CiphertextB64)
	assert.Equal(t, "v9", resolved.KeyVersion)
	assert.Equal(t, int64(999), resolved.UpdatedAtUnix)

	vars, err := reloaded.ResolveVars(ctx, ResolveVarsRequest{RunID: "r2"})
	require.NoError(t, err)
	byKey := resolvedVarsByKey(vars.Vars)
	assert.Equal(t, `"hidden-global"`, byKey["global_secret"].ValueJSON)
	assert.True(t, byKey["global_secret"].Sensitive)
	assert.Equal(t, `"visible-project"`, byKey["project_plain"].ValueJSON)
	assert.NotContains(t, byKey, "run_key")
	preview := resolvedVarsByKey(domain.ProjectVars(env.Domain, "r2"))
	assert.Equal(t, domain.MaskedValue, preview["global_secret"].ValueJSON)

	activeVars, err := reloaded.ResolveVars(ctx, ResolveVarsRequest{RunID: "r1"})
	require.NoError(t, err)
	assert.Equal(t, `"run-1"`, resolvedVarsByKey(activeVars.Vars)["run_active"].ValueJSON)

	_, err = reloaded.SetVars(ctx, SetVarsRequest{Scope: "RUN", RunID: "r2", Key: "run_key", ValueJSON: `"rewrite"`})
	require.ErrorIs(t, err, domain.ErrRunScopeDeleted, "persisted tombstone must reject rewrites after reload")
}

func TestConfigActor_FailedSaveLeavesNoDirtyState(t *testing.T) {
	t.Parallel()

	actor, harness := newConfigTestActor(t)
	ctx := t.Context()
	_, err := actor.ConfigureMode(ctx, ConfigureModeRequest{Mode: "DEV"})
	require.NoError(t, err)
	_, err = actor.SetSecret(ctx, SetSecretRequest{SecretKey: "existing", CiphertextB64: "b2xk", KeyVersion: "v1", UpdatedAtUnix: 10})
	require.NoError(t, err)
	_, err = actor.SetVars(ctx, SetVarsRequest{Scope: "GLOBAL", Key: "stable", ValueJSON: `"ok"`})
	require.NoError(t, err)

	harness.StateManager().FailNextSave = true
	_, err = actor.SetSecret(ctx, SetSecretRequest{SecretKey: "uncommitted", CiphertextB64: "bmV3", KeyVersion: "v1", UpdatedAtUnix: 11})
	require.Error(t, err)

	listed, err := actor.ListSecrets(ctx, ListSecretsRequest{})
	require.NoError(t, err)
	require.Len(t, listed.Secrets, 1)
	assert.Equal(t, "existing", listed.Secrets[0].Key)

	resolved, err := actor.ResolveSecret(ctx, ResolveSecretRequest{SecretKey: "uncommitted"})
	require.NoError(t, err)
	assert.Equal(t, string(domain.ResolveErrNotFound), resolved.Decision)

	harness.StateManager().FailNextSave = true
	_, err = actor.SetVars(ctx, SetVarsRequest{Scope: "PROJECT", Key: "leak", ValueJSON: `"leak"`})
	require.Error(t, err)

	vars, err := actor.ResolveVars(ctx, ResolveVarsRequest{})
	require.NoError(t, err)
	byKey := resolvedVarsByKey(vars.Vars)
	assert.Contains(t, byKey, "stable")
	assert.NotContains(t, byKey, "leak")

	cold := harness.StateManager().SimulateDeactivate()
	var env actorrt.PersistedEnvelope[ConfigCtrl, ConfigDomain]
	require.NoError(t, cold.Get(ctx, actorrt.KeyActorEnvelope, &env))
	assert.NotContains(t, env.Domain.Secrets, "uncommitted")
	assert.NotContains(t, env.Domain.ProjectVars, "leak")
	require.Contains(t, env.Domain.Secrets, "existing")
	assert.Equal(t, "b2xk", env.Domain.Secrets["existing"].CiphertextB64)
}

func TestConfigActor_CheckInvariants(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		mutate  func(*ConfigCtrl)
		wantErr string
	}{
		{
			name: "valid configured state",
			mutate: func(ctrl *ConfigCtrl) {
				ctrl.Mode = "CLUSTER"
				ctrl.Revision = 3
				ctrl.GlobalVarSetOnce = true
				ctrl.GlobalVarPresent = true
				ctrl.ProjectVarSetOnce = true
				ctrl.ProjectVarPresent = true
				ctrl.RunScopeDeleted["r1"] = true
				ctrl.RunScopePresent["r1"] = false
				ctrl.LastResolveMode = "DENIED"
			},
		},
		{
			name:    "negative revision",
			mutate:  func(ctrl *ConfigCtrl) { ctrl.Revision = -1 },
			wantErr: "Inv_RevisionBounded",
		},
		{
			name:    "revision above model bound rejected by generated invariant",
			mutate:  func(ctrl *ConfigCtrl) { ctrl.Revision = 4 },
			wantErr: "Inv_RevisionBounded",
		},
		{
			name: "cluster dev fallback",
			mutate: func(ctrl *ConfigCtrl) {
				ctrl.Mode = "CLUSTER"
				ctrl.LastResolveMode = "DEV_FALLBACK"
			},
			wantErr: "Inv_ClusterNeverUsesDevFallback",
		},
		{
			name: "deleted run still present",
			mutate: func(ctrl *ConfigCtrl) {
				ctrl.RunScopeDeleted["r1"] = true
				ctrl.RunScopePresent["r1"] = true
			},
			wantErr: "Inv_DeletedRunHasNoActiveVars",
		},
		{
			name: "global set once but absent",
			mutate: func(ctrl *ConfigCtrl) {
				ctrl.GlobalVarSetOnce = true
				ctrl.GlobalVarPresent = false
			},
			wantErr: "Inv_RunDeletePreservesSharedScopes",
		},
		{
			name: "project set once but absent",
			mutate: func(ctrl *ConfigCtrl) {
				ctrl.ProjectVarSetOnce = true
				ctrl.ProjectVarPresent = false
			},
			wantErr: "Inv_RunDeletePreservesSharedScopes",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctrl := defaultConfigCtrl()
			tc.mutate(&ctrl)
			err := CheckInvariants(ctrl)
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
		})
	}
}
