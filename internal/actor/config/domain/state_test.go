package domain_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lonegunmanb/r42/internal/actor/config/domain"
	config "github.com/lonegunmanb/r42/internal/actor/gen/config"
	"github.com/lonegunmanb/sofa/nib/actorrt"
)

func configuredState(t *testing.T, mode domain.Mode) domain.State {
	t.Helper()
	state := domain.NewState()
	require.NoError(t, domain.ConfigureMode(&state, mode))
	return state
}

func TestConfigureMode_OneShotFreeze(t *testing.T) {
	t.Parallel()

	state := domain.NewState()
	assert.Equal(t, domain.ModeUnset, state.Mode)

	require.NoError(t, domain.ConfigureMode(&state, domain.ModeDev))
	assert.Equal(t, domain.ModeDev, state.Mode)

	err := domain.ConfigureMode(&state, domain.ModeCluster)
	require.ErrorIs(t, err, domain.ErrModeAlreadyConfigured)
	assert.Equal(t, domain.ModeDev, state.Mode, "rejected reconfigure must not mutate mode")

	invalid := domain.NewState()
	require.ErrorIs(t, domain.ConfigureMode(&invalid, domain.Mode("BOGUS")), domain.ErrInvalidMode)
	assert.Equal(t, domain.ModeUnset, invalid.Mode)
}

func TestValidateSecretKey(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		key     string
		wantErr bool
	}{
		{name: "underscore", key: "_"},
		{name: "simple", key: "api_token"},
		{name: "mixed", key: "A1_b2"},
		{name: "empty", key: "", wantErr: true},
		{name: "digit start", key: "1abc", wantErr: true},
		{name: "newline", key: "token\nnext", wantErr: true},
		{name: "equals", key: "api=token", wantErr: true},
		{name: "space", key: "api token", wantErr: true},
		{name: "hyphen", key: "api-token", wantErr: true},
		{name: "dot", key: "api.token", wantErr: true},
		{name: "non ascii", key: "café", wantErr: true},
		{name: "emoji", key: "token_🔑", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := domain.ValidateSecretKey(tc.key)
			if tc.wantErr {
				require.ErrorIs(t, err, domain.ErrInvalidSecretKey)
				if tc.key != "" {
					assert.NotContains(t, err.Error(), tc.key, "invalid key must not be echoed into errors")
				}
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestValidateCiphertextB64(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		ciphertext string
		wantErr    bool
	}{
		{name: "opaque fixture", ciphertext: "b3BhcXVlLWNpcGhlcnRleHQ="},
		{name: "unpadded full group", ciphertext: "Y2lwaGVy"},
		{name: "empty", ciphertext: "", wantErr: true},
		{name: "raw credential", ciphertext: "fake-token:cleartext", wantErr: true},
		{name: "whitespace", ciphertext: "Y2lwaGVy\n", wantErr: true},
		{name: "url alphabet", ciphertext: "YWJjLWQ_", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := domain.ValidateCiphertextB64(tc.ciphertext)
			if tc.wantErr {
				require.ErrorIs(t, err, domain.ErrInvalidCiphertext)
				if tc.ciphertext != "" {
					assert.NotContains(t, err.Error(), tc.ciphertext)
				}
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestSetSecret_InvalidCiphertextPreservesPriorRecord(t *testing.T) {
	t.Parallel()

	state := configuredState(t, domain.ModeDev)
	const fixture = "b3BhcXVlLWNpcGhlcnRleHQ="
	_, err := domain.SetSecret(&state, domain.SecretRecord{Key: "api_token", CiphertextB64: fixture, KeyVersion: "v1", UpdatedAtUnix: 10})
	require.NoError(t, err)

	for _, bad := range []string{"", "fake-token:cleartext", "Y2lwaGVy\n"} {
		_, err = domain.SetSecret(&state, domain.SecretRecord{Key: "api_token", CiphertextB64: bad, KeyVersion: "v2", UpdatedAtUnix: 20})
		require.ErrorIs(t, err, domain.ErrInvalidCiphertext)
	}

	assert.Equal(t, 1, state.Revision)
	stored := state.Secrets["api_token"]
	assert.Equal(t, fixture, stored.CiphertextB64)
	assert.Equal(t, "v1", stored.KeyVersion)
	assert.Equal(t, int64(10), stored.UpdatedAtUnix)
}

func TestSecretLedger_CRUDAndDualModeResolution(t *testing.T) {
	t.Parallel()

	state := domain.NewState()
	_, err := domain.SetSecret(&state, domain.SecretRecord{Key: "api_token", CiphertextB64: "Y2lwaGVy", KeyVersion: "v1", UpdatedAtUnix: 10})
	require.ErrorIs(t, err, domain.ErrModeUnset)
	require.ErrorIs(t, domain.DeleteSecret(&state, "api_token"), domain.ErrModeUnset)
	_, _, err = domain.ResolveSecret(state, "api_token", true)
	require.ErrorIs(t, err, domain.ErrModeUnset)
	assert.Empty(t, domain.ListSecrets(state))

	state = configuredState(t, domain.ModeCluster)

	first, err := domain.SetSecret(&state, domain.SecretRecord{
		Key:           "api_token",
		CiphertextB64: "Y2lwaGVyLW9uZQ==",
		KeyVersion:    "v1",
		UpdatedAtUnix: 1234567890,
	})
	require.NoError(t, err)
	assert.Equal(t, 1, first.Revision)
	assert.Equal(t, int64(1234567890), first.UpdatedAtUnix)
	assert.Equal(t, 1, state.Revision)

	second, err := domain.SetSecret(&state, domain.SecretRecord{
		Key:           "api_token",
		CiphertextB64: "Y2lwaGVyLXR3bw==",
		KeyVersion:    "v2",
		UpdatedAtUnix: 2234567890,
	})
	require.NoError(t, err)
	assert.Equal(t, 2, second.Revision)
	assert.Equal(t, int64(2234567890), second.UpdatedAtUnix)
	assert.Equal(t, 2, state.Revision)

	_, err = domain.SetSecret(&state, domain.SecretRecord{Key: "beta_key", CiphertextB64: "YmV0YS1jaXBoZXI=", KeyVersion: "v1", UpdatedAtUnix: 3234567890})
	require.NoError(t, err)

	listed := domain.ListSecrets(state)
	require.Len(t, listed, 2)
	assert.Equal(t, "api_token", listed[0].Key)
	assert.Equal(t, "beta_key", listed[1].Key)
	assert.Equal(t, "v2", listed[0].KeyVersion)
	assert.Equal(t, 2, listed[0].Revision)
	assert.Equal(t, int64(2234567890), listed[0].UpdatedAtUnix)
	// ListSecrets is metadata-only: ciphertext never crosses this projection.
	assert.NotContains(t, strings.ToLower(listed[0].Key), "cipher")

	decision, record, err := domain.ResolveSecret(state, "api_token", false)
	require.NoError(t, err)
	assert.Equal(t, domain.ResolveUseStored, decision)
	assert.Equal(t, "Y2lwaGVyLXR3bw==", record.CiphertextB64)

	decision, _, err = domain.ResolveSecret(state, "missing", true)
	require.NoError(t, err)
	assert.Equal(t, domain.ResolveErrNotFound, decision, "cluster mode must fail closed even when env fallback exists")

	require.NoError(t, domain.DeleteSecret(&state, "missing"))
	assert.Equal(t, 3, state.Revision, "idempotent delete must not bump revision")

	require.NoError(t, domain.DeleteSecret(&state, "api_token"))
	require.NoError(t, domain.DeleteSecret(&state, "api_token"))
	require.Len(t, domain.ListSecrets(state), 1)
	require.ErrorIs(t, domain.DeleteSecret(&state, "bad-key"), domain.ErrInvalidSecretKey)
}

func TestResolveSecretDecision_Table(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		mode         domain.Mode
		stored       bool
		envFallback  bool
		wantDecision domain.ResolveDecision
		wantErr      error
	}{
		{name: "unset", mode: domain.ModeUnset, wantErr: domain.ErrModeUnset},
		{name: "empty mode", mode: domain.Mode(""), wantErr: domain.ErrModeUnset},
		{name: "invalid mode", mode: domain.Mode("BAD"), wantErr: domain.ErrInvalidMode},
		{name: "cluster stored", mode: domain.ModeCluster, stored: true, wantDecision: domain.ResolveUseStored},
		{name: "cluster unset no fallback", mode: domain.ModeCluster, wantDecision: domain.ResolveErrNotFound},
		{name: "cluster unset env ignored", mode: domain.ModeCluster, envFallback: true, wantDecision: domain.ResolveErrNotFound},
		{name: "dev stored wins over env", mode: domain.ModeDev, stored: true, envFallback: true, wantDecision: domain.ResolveUseStored},
		{name: "dev fallback", mode: domain.ModeDev, envFallback: true, wantDecision: domain.ResolveUseDevEnvFallback},
		{name: "dev not found", mode: domain.ModeDev, wantDecision: domain.ResolveErrNotFound},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			decision, err := domain.ResolveSecretDecision(tc.mode, tc.stored, tc.envFallback)
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantDecision, decision)
		})
	}
}

func TestVars_MergeOrderMonotonicSensitivityAndTombstone(t *testing.T) {
	t.Parallel()

	unset := domain.NewState()
	require.ErrorIs(t, domain.SetVars(&unset, domain.ScopeGlobal, "", []domain.VarEntry{{Key: "k", ValueJSON: `"v"`}}), domain.ErrModeUnset)

	state := configuredState(t, domain.ModeDev)
	require.ErrorIs(t, domain.SetVars(&state, domain.VarScope("NOPE"), "", []domain.VarEntry{{Key: "k", ValueJSON: `"v"`}}), domain.ErrInvalidScope)

	require.NoError(t, domain.SetVars(&state, domain.ScopeGlobal, "", []domain.VarEntry{
		{Key: "shared", ValueJSON: `"global"`, Sensitive: true},
		{Key: "global_only", ValueJSON: `"g"`},
	}))
	require.NoError(t, domain.SetVars(&state, domain.ScopeProject, "", []domain.VarEntry{
		{Key: "shared", ValueJSON: `"project"`, Sensitive: false},
	}))
	require.NoError(t, domain.SetVars(&state, domain.ScopeRun, "r1", []domain.VarEntry{
		{Key: "shared", ValueJSON: `"run-1"`, Sensitive: false},
	}))
	require.NoError(t, domain.SetVars(&state, domain.ScopeRun, "r2", []domain.VarEntry{
		{Key: "shared", ValueJSON: `"run-2"`, Sensitive: true},
	}))
	require.NoError(t, domain.SetVars(&state, domain.ScopeRun, "r2", []domain.VarEntry{
		{Key: "only_r2", ValueJSON: `{"nested":[1,2,3]}`},
	}))

	merged := domain.MergeVars(state, "r1")
	byKey := map[string]domain.VarEntry{}
	for _, entry := range merged {
		byKey[entry.Key] = entry
	}
	require.Contains(t, byKey, "shared")
	assert.Equal(t, `"run-1"`, byKey["shared"].ValueJSON)
	assert.True(t, byKey["shared"].Sensitive, "lower-layer sensitive must not be downgraded by an upper non-sensitive override")
	assert.Equal(t, `"g"`, byKey["global_only"].ValueJSON)
	assert.NotContains(t, byKey, "only_r2")

	mergedR2 := domain.MergeVars(state, "r2")
	byKeyR2 := map[string]domain.VarEntry{}
	for _, entry := range mergedR2 {
		byKeyR2[entry.Key] = entry
	}
	assert.Equal(t, `"run-2"`, byKeyR2["shared"].ValueJSON)
	assert.True(t, byKeyR2["shared"].Sensitive)
	assert.JSONEq(t, `{"nested":[1,2,3]}`, byKeyR2["only_r2"].ValueJSON)

	projected := domain.ProjectVars(state, "r1")
	projectedByKey := map[string]domain.VarEntry{}
	for _, entry := range projected {
		projectedByKey[entry.Key] = entry
	}
	assert.Equal(t, "***", projectedByKey["shared"].ValueJSON, "sensitive merged values must be masked in the projection")
	assert.Equal(t, `"g"`, projectedByKey["global_only"].ValueJSON)

	require.NoError(t, domain.DeleteRunScope(&state, "r1"))
	assert.NotContains(t, state.RunVars, "r1")
	assert.True(t, state.RunScopeDeleted["r1"])
	require.Contains(t, state.RunVars, "r2", "deleting r1 must not touch sibling run r2")
	assert.Contains(t, state.GlobalVars, "shared", "deleting r1 must not touch global scope")
	assert.Contains(t, state.ProjectVars, "shared", "deleting r1 must not touch project scope")

	require.NoError(t, domain.DeleteRunScope(&state, "r1"), "repeated delete must be idempotent")

	err := domain.SetVars(&state, domain.ScopeRun, "r1", []domain.VarEntry{{Key: "shared", ValueJSON: `"again"`}})
	require.ErrorIs(t, err, domain.ErrRunScopeDeleted)
	assert.NotContains(t, state.RunVars, "r1")
}

// TestConfigDomain_Adversarial exercises five adversarial probes:
// Probe 1: cross-layer read/write/delete isolation and monotone sensitivity.
// Probe 2: sibling run isolation, idempotent delete, and tombstone rejection.
// Probe 3: deactivation reload through actorrt.MemHarness.
// Probe 4: FailNextSave rollback exposes no dirty secret or var in memory.
// Probe 5: boundary inputs, UTF-8/oversized JSON, injected timestamps, redaction.
func TestConfigDomain_Adversarial(t *testing.T) {
	t.Parallel()

	t.Run("probe1_cross_layer_isolation_and_monotone_sensitivity", func(t *testing.T) {
		t.Parallel()

		state := configuredState(t, domain.ModeDev)
		require.NoError(t, domain.SetVars(&state, domain.ScopeGlobal, "", []domain.VarEntry{
			{Key: "shared", ValueJSON: `"global-value"`, Sensitive: true},
			{Key: "plain_global", ValueJSON: `"global-plain"`, Sensitive: false},
			{Key: "global_only", ValueJSON: `"g"`},
		}))
		require.NoError(t, domain.SetVars(&state, domain.ScopeProject, "", []domain.VarEntry{
			{Key: "shared", ValueJSON: `"project-value"`, Sensitive: false},
			{Key: "project_only", ValueJSON: `"p"`},
		}))
		require.NoError(t, domain.SetVars(&state, domain.ScopeRun, "r1", []domain.VarEntry{
			{Key: "shared", ValueJSON: `"run-value"`, Sensitive: false},
			{Key: "plain_global", ValueJSON: `"run-plain"`, Sensitive: true},
		}))

		merged := varsByKey(domain.MergeVars(state, "r1"))
		require.Contains(t, merged, "shared")
		assert.Equal(t, `"run-value"`, merged["shared"].ValueJSON)
		assert.True(t, merged["shared"].Sensitive, "global sensitive=true must not be downgraded by upper non-sensitive layers")
		assert.True(t, merged["plain_global"].Sensitive, "upper sensitive=true must propagate even when the lower layer was false")
		assert.Contains(t, merged, "project_only")
		assert.Contains(t, merged, "global_only")

		assert.Equal(t, `"global-value"`, state.GlobalVars["shared"].ValueJSON, "project/run writes must not mutate the global layer")
		assert.True(t, state.GlobalVars["shared"].Sensitive)
		assert.Equal(t, `"project-value"`, state.ProjectVars["shared"].ValueJSON, "run writes must not mutate the project layer")
		assert.False(t, state.ProjectVars["shared"].Sensitive)
		assert.Equal(t, `"run-value"`, state.RunVars["r1"]["shared"].ValueJSON)
		assert.NotContains(t, state.ProjectVars, "global_only")
		assert.NotContains(t, state.RunVars["r1"], "project_only")

		projected := varsByKey(domain.ProjectVars(state, "r1"))
		assert.Equal(t, domain.MaskedValue, projected["shared"].ValueJSON)
		assert.Equal(t, domain.MaskedValue, projected["plain_global"].ValueJSON)

		require.NoError(t, domain.DeleteRunScope(&state, "r1"))
		assert.Contains(t, state.GlobalVars, "shared", "deleting a run must not touch the global layer")
		assert.Contains(t, state.ProjectVars, "shared", "deleting a run must not touch the project layer")
	})

	t.Run("probe2_run_tombstones_are_isolated_per_run", func(t *testing.T) {
		t.Parallel()

		state := configuredState(t, domain.ModeCluster)
		require.NoError(t, domain.SetVars(&state, domain.ScopeGlobal, "", []domain.VarEntry{
			{Key: "shared", ValueJSON: `"global"`},
		}))
		require.NoError(t, domain.SetVars(&state, domain.ScopeRun, "r1", []domain.VarEntry{
			{Key: "shared", ValueJSON: `"run-1"`},
		}))
		require.NoError(t, domain.SetVars(&state, domain.ScopeRun, "r2", []domain.VarEntry{
			{Key: "shared", ValueJSON: `"run-2"`},
		}))

		require.NoError(t, domain.DeleteRunScope(&state, "r1"))
		assert.Equal(t, `"run-2"`, varsByKey(domain.MergeVars(state, "r2"))["shared"].ValueJSON, "deleting r1 must not affect sibling run r2")
		assert.Equal(t, `"global"`, varsByKey(domain.MergeVars(state, "r1"))["shared"].ValueJSON, "deleted r1 must fall back to the global layer")
		assert.True(t, state.RunScopeDeleted["r1"])
		assert.False(t, state.RunScopeDeleted["r2"])

		require.NoError(t, domain.DeleteRunScope(&state, "r1"), "repeated deletion must be idempotent")
		require.ErrorIs(t, domain.SetVars(&state, domain.ScopeRun, "r1", []domain.VarEntry{
			{Key: "shared", ValueJSON: `"resurrect"`},
		}), domain.ErrRunScopeDeleted)
		assert.NotContains(t, state.RunVars, "r1")
		assert.Equal(t, `"run-2"`, varsByKey(domain.MergeVars(state, "r2"))["shared"].ValueJSON)
	})

	t.Run("probe3_deactivate_reload_preserves_mode_secrets_vars_and_tombstones", func(t *testing.T) {
		t.Parallel()

		actor, harness := newConfigHarnessActor(t)
		ctx := t.Context()

		ack, err := actor.ConfigureMode(ctx, config.ConfigureModeRequest{Mode: "DEV"})
		require.NoError(t, err)
		require.True(t, ack.Applied)

		secretAck, err := actor.SetSecret(ctx, config.SetSecretRequest{
			SecretKey:     "api_token",
			CiphertextB64: "ZmFrZS1jaXBoZXJ0ZXh0",
			KeyVersion:    "v1",
			UpdatedAtUnix: 1700000001,
		})
		require.NoError(t, err)
		require.True(t, secretAck.Applied)

		_, err = actor.SetVars(ctx, config.SetVarsRequest{Scope: "GLOBAL", Key: "shared", ValueJSON: `"global-secret"`, Sensitive: true})
		require.NoError(t, err)
		_, err = actor.SetVars(ctx, config.SetVarsRequest{Scope: "PROJECT", Key: "project_only", ValueJSON: `"project-value"`})
		require.NoError(t, err)
		_, err = actor.SetVars(ctx, config.SetVarsRequest{Scope: "RUN", RunID: "r1", Key: "shared", ValueJSON: `"run-secret"`})
		require.NoError(t, err)
		_, err = actor.SetVars(ctx, config.SetVarsRequest{Scope: "RUN", RunID: "r2", Key: "sibling", ValueJSON: `"run-two"`, Sensitive: true})
		require.NoError(t, err)
		_, err = actor.DeleteRunScope(ctx, config.DeleteRunScopeRequest{RunID: "r1"})
		require.NoError(t, err)

		cold := harness.StateManager().SimulateDeactivate()
		var env actorrt.PersistedEnvelope[config.ConfigCtrl, config.ConfigDomain]
		require.NoError(t, cold.Get(ctx, actorrt.KeyActorEnvelope, &env))

		assert.Equal(t, "DEV", env.Control.Mode)
		assert.True(t, env.Control.SecretPresent["api_token"])
		assert.Equal(t, domain.ModeDev, env.Domain.Mode)
		require.Contains(t, env.Domain.Secrets, "api_token")
		stored := env.Domain.Secrets["api_token"]
		assert.Equal(t, "ZmFrZS1jaXBoZXJ0ZXh0", stored.CiphertextB64)
		assert.Equal(t, "v1", stored.KeyVersion)
		assert.Equal(t, int64(1700000001), stored.UpdatedAtUnix)
		assert.Equal(t, `"global-secret"`, env.Domain.GlobalVars["shared"].ValueJSON)
		assert.True(t, env.Domain.GlobalVars["shared"].Sensitive)
		assert.Equal(t, `"project-value"`, env.Domain.ProjectVars["project_only"].ValueJSON)
		assert.False(t, env.Control.RunScopePresent["r1"])
		assert.True(t, env.Control.RunScopePresent["r2"])
		assert.False(t, env.Control.RunScopeDeleted["r2"])
		assert.True(t, env.Domain.RunScopeDeleted["r1"])
		assert.NotContains(t, env.Domain.RunVars, "r1")
		require.Contains(t, env.Domain.RunVars, "r2")
		assert.Equal(t, `"run-two"`, env.Domain.RunVars["r2"]["sibling"].ValueJSON)
		assert.True(t, env.Domain.RunVars["r2"]["sibling"].Sensitive)

		reloaded := config.NewConfigActor("global", actorrt.Config[config.ConfigCtrl, config.ConfigDomain]{}, config.NewConfigLogic())
		reloaded.SetStateManager(cold)

		_, err = reloaded.ConfigureMode(ctx, config.ConfigureModeRequest{Mode: "CLUSTER"})
		require.ErrorIs(t, err, actorrt.ErrGuardRejected, "persisted mode must block a second ConfigureMode after reload")

		resolved, err := reloaded.ResolveSecret(ctx, config.ResolveSecretRequest{SecretKey: "api_token", EnvFallbackPresent: true})
		require.NoError(t, err)
		assert.Equal(t, string(domain.ResolveUseStored), resolved.Decision)
		assert.Equal(t, "ZmFrZS1jaXBoZXJ0ZXh0", resolved.CiphertextB64)
		assert.Equal(t, "v1", resolved.KeyVersion)

		vars, err := reloaded.ResolveVars(ctx, config.ResolveVarsRequest{RunID: "r1"})
		require.NoError(t, err)
		reloadedVars := varsByKey(vars.Vars)
		assert.Equal(t, `"global-secret"`, reloadedVars["shared"].ValueJSON)
		assert.True(t, reloadedVars["shared"].Sensitive)
		assert.Equal(t, `"project-value"`, reloadedVars["project_only"].ValueJSON)
		preview := varsByKey(domain.ProjectVars(env.Domain, "r1"))
		assert.Equal(t, domain.MaskedValue, preview["shared"].ValueJSON)

		activeVars, err := reloaded.ResolveVars(ctx, config.ResolveVarsRequest{RunID: "r2"})
		require.NoError(t, err)
		active := varsByKey(activeVars.Vars)
		assert.Equal(t, `"run-two"`, active["sibling"].ValueJSON)
		assert.True(t, active["sibling"].Sensitive)

		_, err = reloaded.SetVars(ctx, config.SetVarsRequest{Scope: "RUN", RunID: "r1", Key: "shared", ValueJSON: `"again"`})
		require.ErrorIs(t, err, domain.ErrRunScopeDeleted, "persisted tombstone must reject run rewrites after reload")
	})

	t.Run("probe4_failed_save_rolls_back_dirty_secret_and_vars", func(t *testing.T) {
		t.Parallel()

		actor, harness := newConfigHarnessActor(t)
		ctx := t.Context()

		_, err := actor.ConfigureMode(ctx, config.ConfigureModeRequest{Mode: "DEV"})
		require.NoError(t, err)
		_, err = actor.SetSecret(ctx, config.SetSecretRequest{SecretKey: "existing", CiphertextB64: "b2xk", KeyVersion: "v1", UpdatedAtUnix: 10})
		require.NoError(t, err)
		_, err = actor.SetVars(ctx, config.SetVarsRequest{Scope: "GLOBAL", Key: "stable", ValueJSON: `"ok"`})
		require.NoError(t, err)

		harness.StateManager().FailNextSave = true
		_, err = actor.SetSecret(ctx, config.SetSecretRequest{SecretKey: "uncommitted", CiphertextB64: "bmV3", KeyVersion: "v1", UpdatedAtUnix: 11})
		require.Error(t, err)

		harness.StateManager().FailNextSave = true
		_, err = actor.SetVars(ctx, config.SetVarsRequest{Scope: "PROJECT", Key: "leak", ValueJSON: `"leak"`})
		require.Error(t, err)

		listed, err := actor.ListSecrets(ctx, config.ListSecretsRequest{})
		require.NoError(t, err)
		require.Len(t, listed.Secrets, 1)
		assert.Equal(t, "existing", listed.Secrets[0].Key)

		decision, err := actor.ResolveSecret(ctx, config.ResolveSecretRequest{SecretKey: "uncommitted"})
		require.NoError(t, err)
		assert.Equal(t, string(domain.ResolveErrNotFound), decision.Decision)

		vars, err := actor.ResolveVars(ctx, config.ResolveVarsRequest{})
		require.NoError(t, err)
		visibleVars := varsByKey(vars.Vars)
		assert.Contains(t, visibleVars, "stable")
		assert.NotContains(t, visibleVars, "leak", "a failed save must not expose uncommitted variables")

		cold := harness.StateManager().SimulateDeactivate()
		var env actorrt.PersistedEnvelope[config.ConfigCtrl, config.ConfigDomain]
		require.NoError(t, cold.Get(ctx, actorrt.KeyActorEnvelope, &env))
		assert.NotContains(t, env.Domain.Secrets, "uncommitted")
		assert.NotContains(t, env.Domain.ProjectVars, "leak")
		require.Contains(t, env.Domain.Secrets, "existing")
		assert.Equal(t, "b2xk", env.Domain.Secrets["existing"].CiphertextB64)
	})

	t.Run("probe5_boundary_inputs_utf8_oversized_json_and_redaction", func(t *testing.T) {
		t.Parallel()

		for _, key := range []string{"", "token\nnext", "api=token", "1starts_with_digit", "café", "with-dash", "has space"} {
			err := domain.ValidateSecretKey(key)
			require.ErrorIs(t, err, domain.ErrInvalidSecretKey)
			if key != "" {
				assert.NotContains(t, err.Error(), key, "validation errors must not echo the invalid key")
			}
		}
		require.NoError(t, domain.ValidateSecretKey("K"+strings.Repeat("_a1", 512)))

		state := configuredState(t, domain.ModeDev)
		record, err := domain.SetSecret(&state, domain.SecretRecord{
			Key:           "api_token",
			CiphertextB64: "Y2lwaGVydGV4dA==",
			KeyVersion:    "key-v7",
			UpdatedAtUnix: 424242,
		})
		require.NoError(t, err)
		assert.Equal(t, int64(424242), record.UpdatedAtUnix, "UpdatedAtUnix must be caller-injected verbatim")
		assert.Equal(t, int64(424242), domain.ListSecrets(state)[0].UpdatedAtUnix)

		utf8Payload := `{"city":"北京","note":"café","emoji":"🔑"}`
		require.NoError(t, domain.SetVars(&state, domain.ScopeRun, "r1", []domain.VarEntry{
			{Key: "utf8_value", ValueJSON: utf8Payload, Sensitive: true},
		}))
		largePayload := `{"blob":"` + strings.Repeat("数据", 32*1024) + `"}`
		require.NoError(t, domain.SetVars(&state, domain.ScopeGlobal, "", []domain.VarEntry{
			{Key: "large_json", ValueJSON: largePayload, Sensitive: false},
		}))
		projected := varsByKey(domain.ProjectVars(state, "r1"))
		assert.Equal(t, domain.MaskedValue, projected["utf8_value"].ValueJSON, "sensitive UTF-8 values must be masked")
		assert.NotContains(t, projected["utf8_value"].ValueJSON, "北京")
		assert.Equal(t, largePayload, projected["large_json"].ValueJSON)

		actor, harness := newConfigHarnessActor(t)
		ctx := t.Context()
		_, err = actor.ConfigureMode(ctx, config.ConfigureModeRequest{Mode: "CLUSTER"})
		require.NoError(t, err)
		_, err = actor.SetSecret(ctx, config.SetSecretRequest{SecretKey: "bad=key", CiphertextB64: "TOPSECRETCIPHER", KeyVersion: "v1", UpdatedAtUnix: 1})
		require.ErrorIs(t, err, domain.ErrInvalidSecretKey)
		assert.NotContains(t, err.Error(), "TOPSECRETCIPHER")
		assert.NotContains(t, err.Error(), "bad=key")

		secretAck, err := actor.SetSecret(ctx, config.SetSecretRequest{
			SecretKey:     "cluster_token",
			CiphertextB64: "Y2x1c3Rlcg==",
			KeyVersion:    "v2",
			UpdatedAtUnix: 99,
		})
		require.NoError(t, err)
		assert.Equal(t, 1, secretAck.Revision)
		_, err = actor.SetVars(ctx, config.SetVarsRequest{Scope: "RUN", RunID: "r1", Key: "utf8_value", ValueJSON: utf8Payload, Sensitive: true})
		require.NoError(t, err)
		_, err = actor.SetVars(ctx, config.SetVarsRequest{Scope: "GLOBAL", Key: "large_json", ValueJSON: largePayload, Sensitive: false})
		require.NoError(t, err)

		cold := harness.StateManager().SimulateDeactivate()
		var env actorrt.PersistedEnvelope[config.ConfigCtrl, config.ConfigDomain]
		require.NoError(t, cold.Get(ctx, actorrt.KeyActorEnvelope, &env))
		preview := varsByKey(domain.ProjectVars(env.Domain, "r1"))
		assert.Equal(t, domain.MaskedValue, preview["utf8_value"].ValueJSON)
		assert.Equal(t, largePayload, preview["large_json"].ValueJSON)

		reloaded := config.NewConfigActor("global", actorrt.Config[config.ConfigCtrl, config.ConfigDomain]{}, config.NewConfigLogic())
		reloaded.SetStateManager(cold)
		reloadedVars, err := reloaded.ResolveVars(ctx, config.ResolveVarsRequest{RunID: "r1"})
		require.NoError(t, err)
		trusted := varsByKey(reloadedVars.Vars)
		assert.Equal(t, utf8Payload, trusted["utf8_value"].ValueJSON)
		assert.True(t, trusted["utf8_value"].Sensitive)
		assert.Equal(t, largePayload, trusted["large_json"].ValueJSON)
		assert.False(t, trusted["large_json"].Sensitive)
	})
}

func newConfigHarnessActor(t *testing.T) (*config.ConfigActor, *actorrt.MemHarness) {
	t.Helper()
	harness := actorrt.NewMemHarness()
	actor := config.NewConfigActor("global", actorrt.Config[config.ConfigCtrl, config.ConfigDomain]{}, config.NewConfigLogic())
	actor.SetStateManager(harness.StateManager())
	return actor, harness
}

func varsByKey(entries []domain.VarEntry) map[string]domain.VarEntry {
	out := make(map[string]domain.VarEntry, len(entries))
	for _, entry := range entries {
		out[entry.Key] = entry
	}
	return out
}
