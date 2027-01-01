package config

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	daprstate "github.com/dapr/go-sdk/actor/state"
	daprclient "github.com/dapr/go-sdk/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lonegunmanb/r42/internal/actor/config/domain"
	"github.com/lonegunmanb/sofa/nib/actorrt"
)

var errObservableDaprSave = errors.New("observable dapr backing: injected transaction failure")

type observableDaprClient struct {
	daprclient.Client

	mu             sync.Mutex
	store          map[string][]byte
	failNextSave   bool
	failedSaves    int
	committedSaves int
}

func newObservableDaprClient() *observableDaprClient {
	return &observableDaprClient{store: map[string][]byte{}}
}

func (c *observableDaprClient) GetActorState(_ context.Context, req *daprclient.GetActorStateRequest) (*daprclient.GetActorStateResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if req == nil {
		return &daprclient.GetActorStateResponse{}, nil
	}
	data, ok := c.store[req.KeyName]
	if !ok {
		return &daprclient.GetActorStateResponse{}, nil
	}
	return &daprclient.GetActorStateResponse{Data: bytes.Clone(data)}, nil
}

func (c *observableDaprClient) SaveStateTransactionally(_ context.Context, _, _ string, ops []*daprclient.ActorStateOperation) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.failNextSave {
		c.failNextSave = false
		c.failedSaves++
		return errObservableDaprSave
	}
	for _, op := range ops {
		switch op.OperationType {
		case "upsert":
			c.store[op.Key] = bytes.Clone(op.Value)
		case "delete":
			delete(c.store, op.Key)
		}
	}
	c.committedSaves++
	return nil
}

func (c *observableDaprClient) armSaveFailure() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.failNextSave = true
}

func (c *observableDaprClient) saveCounts() (failed, committed int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.failedSaves, c.committedSaves
}

func (c *observableDaprClient) storedEnvelope() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return bytes.Clone(c.store[actorrt.KeyActorEnvelope])
}

func TestConfigActor_NonNilInvariantHookAllowsRevisionsAboveModelBound(t *testing.T) {
	t.Parallel()

	harness := actorrt.NewMemHarness()
	var hookCalls atomic.Int64
	actor := NewConfigActor("global", actorrt.Config[ConfigCtrl, ConfigDomain]{
		InvariantHook: func(ConfigCtrl, ConfigDomain) error {
			hookCalls.Add(1)
			return nil
		},
	}, NewConfigLogic())
	actor.SetStateManager(harness.StateManager())
	ctx := t.Context()

	_, err := actor.ConfigureMode(ctx, ConfigureModeRequest{Mode: "DEV"})
	require.NoError(t, err)
	_, err = actor.SetSecret(ctx, SetSecretRequest{SecretKey: "api_token", CiphertextB64: "Y2lwaGVyLTE=", KeyVersion: "v1", UpdatedAtUnix: 100})
	require.NoError(t, err)
	_, err = actor.SetVars(ctx, SetVarsRequest{Scope: "GLOBAL", Key: "global_key", ValueJSON: `"g"`})
	require.NoError(t, err)
	_, err = actor.SetVars(ctx, SetVarsRequest{Scope: "PROJECT", Key: "project_key", ValueJSON: `"p"`})
	require.NoError(t, err)

	rotated, err := actor.SetSecret(ctx, SetSecretRequest{SecretKey: "api_token", CiphertextB64: "Y2lwaGVyLTI=", KeyVersion: "v2", UpdatedAtUnix: 200})
	require.NoError(t, err)
	assert.Equal(t, 4, rotated.Revision)
	runAck, err := actor.SetVars(ctx, SetVarsRequest{Scope: "RUN", RunID: "r1", Key: "run_key", ValueJSON: `"run"`})
	require.NoError(t, err)
	assert.Equal(t, 5, runAck.Revision)
	assert.Positive(t, hookCalls.Load())

	cold := harness.StateManager().SimulateDeactivate()
	reloaded := NewConfigActor("global", actorrt.Config[ConfigCtrl, ConfigDomain]{
		InvariantHook: func(ConfigCtrl, ConfigDomain) error { return nil },
	}, NewConfigLogic())
	reloaded.SetStateManager(cold)
	resolved, err := reloaded.ResolveSecret(ctx, ResolveSecretRequest{SecretKey: "api_token"})
	require.NoError(t, err)
	assert.Equal(t, "Y2lwaGVyLTI=", resolved.CiphertextB64)
	assert.Equal(t, "v2", resolved.KeyVersion)
	vars, err := reloaded.ResolveVars(ctx, ResolveVarsRequest{RunID: "r1"})
	require.NoError(t, err)
	byKey := resolvedVarsByKey(vars.Vars)
	require.Contains(t, byKey, "run_key")
	assert.Equal(t, `"run"`, byKey["run_key"].ValueJSON)
}

func TestConfigActor_GeneratedRevisionInvariantBoundary(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		revision int
		wantErr  bool
	}{
		{name: "negative revision", revision: -1, wantErr: true},
		{name: "zero revision", revision: 0},
		{name: "model upper bound", revision: 3},
		{name: "above model upper bound", revision: 4, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctrl := defaultConfigCtrl()
			ctrl.Revision = tc.revision
			err := CheckInvariants(ctrl)
			if tc.wantErr {
				require.ErrorContains(t, err, "Inv_RevisionBounded")
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestConfigActor_SecretLedgerRejectsMalformedCiphertext(t *testing.T) {
	t.Parallel()

	harness := actorrt.NewMemHarness()
	actor := NewConfigActor("global", actorrt.Config[ConfigCtrl, ConfigDomain]{}, NewConfigLogic())
	actor.SetStateManager(harness.StateManager())
	ctx := t.Context()
	_, err := actor.ConfigureMode(ctx, ConfigureModeRequest{Mode: "DEV"})
	require.NoError(t, err)

	const fixture = "b3BhcXVlLWNpcGhlcnRleHQ="
	created, err := actor.SetSecret(ctx, SetSecretRequest{SecretKey: "api_token", CiphertextB64: fixture, KeyVersion: "v1", UpdatedAtUnix: 10})
	require.NoError(t, err)
	assert.Equal(t, 1, created.Revision)

	for _, bad := range []string{"", "fake-token:cleartext"} {
		_, err = actor.SetSecret(ctx, SetSecretRequest{SecretKey: "api_token", CiphertextB64: bad, KeyVersion: "v2", UpdatedAtUnix: 20})
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "fake-token:cleartext")
		assert.NotContains(t, err.Error(), "api_token")
		assert.NotContains(t, err.Error(), fixture)
	}

	resolved, err := actor.ResolveSecret(ctx, ResolveSecretRequest{SecretKey: "api_token", EnvFallbackPresent: true})
	require.NoError(t, err)
	assert.Equal(t, string(domain.ResolveUseStored), resolved.Decision)
	assert.Equal(t, fixture, resolved.CiphertextB64)
	assert.Equal(t, "v1", resolved.KeyVersion)
	assert.Equal(t, 1, resolved.Revision)

	cold := harness.StateManager().SimulateDeactivate()
	var env actorrt.PersistedEnvelope[ConfigCtrl, ConfigDomain]
	require.NoError(t, cold.Get(ctx, actorrt.KeyActorEnvelope, &env))
	assert.Equal(t, 1, env.Control.Revision)
	assert.Equal(t, 1, env.Domain.Revision)

	reloaded := NewConfigActor("global", actorrt.Config[ConfigCtrl, ConfigDomain]{}, NewConfigLogic())
	reloaded.SetStateManager(cold)
	reloadedResolved, err := reloaded.ResolveSecret(ctx, ResolveSecretRequest{SecretKey: "api_token", EnvFallbackPresent: true})
	require.NoError(t, err)
	assert.Equal(t, string(domain.ResolveUseStored), reloadedResolved.Decision)
	assert.Equal(t, fixture, reloadedResolved.CiphertextB64)
	assert.Equal(t, 1, reloadedResolved.Revision)
}

func TestConfigActor_ResolveVarsTrustedMergedReadAndProjectedPreview(t *testing.T) {
	t.Parallel()

	harness := actorrt.NewMemHarness()
	actor := NewConfigActor("global", actorrt.Config[ConfigCtrl, ConfigDomain]{}, NewConfigLogic())
	actor.SetStateManager(harness.StateManager())
	ctx := t.Context()
	_, err := actor.ConfigureMode(ctx, ConfigureModeRequest{Mode: "DEV"})
	require.NoError(t, err)
	_, err = actor.SetVars(ctx, SetVarsRequest{Scope: "GLOBAL", Key: "limit", ValueJSON: "10", Sensitive: true})
	require.NoError(t, err)
	_, err = actor.SetVars(ctx, SetVarsRequest{Scope: "PROJECT", Key: "limit", ValueJSON: "20"})
	require.NoError(t, err)
	_, err = actor.SetVars(ctx, SetVarsRequest{Scope: "RUN", RunID: "r1", Key: "limit", ValueJSON: "42"})
	require.NoError(t, err)

	vars, err := actor.ResolveVars(ctx, ResolveVarsRequest{RunID: "r1"})
	require.NoError(t, err)
	byKey := resolvedVarsByKey(vars.Vars)
	require.Contains(t, byKey, "limit")
	assert.Equal(t, "42", byKey["limit"].ValueJSON)
	assert.True(t, byKey["limit"].Sensitive)
	var decoded any
	require.NoError(t, json.Unmarshal([]byte(byKey["limit"].ValueJSON), &decoded))
	assert.InDelta(t, float64(42), decoded, 0)

	cold := harness.StateManager().SimulateDeactivate()
	var env actorrt.PersistedEnvelope[ConfigCtrl, ConfigDomain]
	require.NoError(t, cold.Get(ctx, actorrt.KeyActorEnvelope, &env))
	previewByKey := make(map[string]domain.VarEntry)
	for _, entry := range domain.ProjectVars(env.Domain, "r1") {
		previewByKey[entry.Key] = entry
	}
	require.Contains(t, previewByKey, "limit")
	assert.Equal(t, domain.MaskedValue, previewByKey["limit"].ValueJSON)
	assert.NotContains(t, previewByKey["limit"].ValueJSON, "42")
	assert.NotContains(t, previewByKey["limit"].ValueJSON, "10")

	_, err = actor.DeleteRunScope(ctx, DeleteRunScopeRequest{RunID: "r1"})
	require.NoError(t, err)
	vars, err = actor.ResolveVars(ctx, ResolveVarsRequest{RunID: "r1"})
	require.NoError(t, err)
	byKey = resolvedVarsByKey(vars.Vars)
	require.Contains(t, byKey, "limit")
	assert.Equal(t, "20", byKey["limit"].ValueJSON)
	assert.True(t, byKey["limit"].Sensitive)

	cold = harness.StateManager().SimulateDeactivate()
	reloaded := NewConfigActor("global", actorrt.Config[ConfigCtrl, ConfigDomain]{}, NewConfigLogic())
	reloaded.SetStateManager(cold)
	vars, err = reloaded.ResolveVars(ctx, ResolveVarsRequest{RunID: "r1"})
	require.NoError(t, err)
	byKey = resolvedVarsByKey(vars.Vars)
	require.Contains(t, byKey, "limit")
	assert.Equal(t, "20", byKey["limit"].ValueJSON)
	assert.True(t, byKey["limit"].Sensitive)
}

func TestConfigActor_OversizedValidJSONRoundTripsPersistence(t *testing.T) {
	t.Parallel()

	harness := actorrt.NewMemHarness()
	actor := NewConfigActor("global", actorrt.Config[ConfigCtrl, ConfigDomain]{}, NewConfigLogic())
	actor.SetStateManager(harness.StateManager())
	ctx := t.Context()
	_, err := actor.ConfigureMode(ctx, ConfigureModeRequest{Mode: "DEV"})
	require.NoError(t, err)

	large := `{"payload":"` + strings.Repeat("x", 256*1024) + `","label":"utf8-配置"}`
	require.True(t, json.Valid([]byte(large)))
	_, err = actor.SetVars(ctx, SetVarsRequest{Scope: "GLOBAL", Key: "large_payload", ValueJSON: large, Sensitive: false})
	require.NoError(t, err)

	cold := harness.StateManager().SimulateDeactivate()
	reloaded := NewConfigActor("global", actorrt.Config[ConfigCtrl, ConfigDomain]{}, NewConfigLogic())
	reloaded.SetStateManager(cold)
	vars, err := reloaded.ResolveVars(ctx, ResolveVarsRequest{})
	require.NoError(t, err)
	byKey := resolvedVarsByKey(vars.Vars)
	require.Contains(t, byKey, "large_payload")
	assert.Equal(t, large, byKey["large_payload"].ValueJSON)
}

func TestConfigActor_HostedDaprBindingExposesOnlyCommittedStateAfterFailedSave(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	backing := newObservableDaprClient()
	actor := NewHostedConfigActor("global", actorrt.Config[ConfigCtrl, ConfigDomain]{}, backing)
	sdkManager := daprstate.NewActorStateManagerContext("ConfigActor", "global", daprstate.NewDaprStateAsyncProvider(backing))
	actor.SetStateManager(sdkManager)

	_, err := actor.ConfigureMode(ctx, ConfigureModeRequest{Mode: "DEV"})
	require.NoError(t, err)
	_, err = actor.SetSecret(ctx, SetSecretRequest{SecretKey: "existing", CiphertextB64: "ZXhpc3RpbmctY2lwaGVy", KeyVersion: "v1", UpdatedAtUnix: 10})
	require.NoError(t, err)
	_, err = actor.SetVars(ctx, SetVarsRequest{Scope: "GLOBAL", Key: "stable", ValueJSON: `"ok"`})
	require.NoError(t, err)

	backing.armSaveFailure()
	_, err = actor.SetSecret(ctx, SetSecretRequest{SecretKey: "failed_secret", CiphertextB64: "ZmFpbGVkLWNpcGhlcg==", KeyVersion: "v1", UpdatedAtUnix: 20})
	require.ErrorIs(t, err, errObservableDaprSave)
	resolved, err := actor.ResolveSecret(ctx, ResolveSecretRequest{SecretKey: "failed_secret"})
	require.NoError(t, err)
	assert.Equal(t, string(domain.ResolveErrNotFound), resolved.Decision, "a failed secret save must not be visible to the next RPC")
	listed, err := actor.ListSecrets(ctx, ListSecretsRequest{})
	require.NoError(t, err)
	require.Len(t, listed.Secrets, 1)
	assert.Equal(t, "existing", listed.Secrets[0].Key)

	backing.armSaveFailure()
	_, err = actor.SetVars(ctx, SetVarsRequest{Scope: "PROJECT", Key: "failed_var", ValueJSON: `"never-committed"`})
	require.ErrorIs(t, err, errObservableDaprSave)
	vars, err := actor.ResolveVars(ctx, ResolveVarsRequest{})
	require.NoError(t, err)
	byKey := resolvedVarsByKey(vars.Vars)
	assert.Contains(t, byKey, "stable")
	assert.NotContains(t, byKey, "failed_var", "a failed var save must not be visible to the next RPC")

	_, err = actor.SetVars(ctx, SetVarsRequest{Scope: "GLOBAL", Key: "sibling", ValueJSON: `"committed"`})
	require.NoError(t, err)

	failed, committed := backing.saveCounts()
	assert.Equal(t, 2, failed)
	assert.GreaterOrEqual(t, committed, 4)

	resolved, err = actor.ResolveSecret(ctx, ResolveSecretRequest{SecretKey: "failed_secret"})
	require.NoError(t, err)
	assert.Equal(t, string(domain.ResolveErrNotFound), resolved.Decision)
	resolved, err = actor.ResolveSecret(ctx, ResolveSecretRequest{SecretKey: "existing"})
	require.NoError(t, err)
	assert.Equal(t, string(domain.ResolveUseStored), resolved.Decision)
	assert.Equal(t, "ZXhpc3RpbmctY2lwaGVy", resolved.CiphertextB64)

	vars, err = actor.ResolveVars(ctx, ResolveVarsRequest{})
	require.NoError(t, err)
	byKey = resolvedVarsByKey(vars.Vars)
	assert.NotContains(t, byKey, "failed_var")
	assert.Equal(t, `"ok"`, byKey["stable"].ValueJSON)
	assert.Equal(t, `"committed"`, byKey["sibling"].ValueJSON)

	var persisted actorrt.PersistedEnvelope[ConfigCtrl, ConfigDomain]
	require.NoError(t, json.Unmarshal(backing.storedEnvelope(), &persisted))
	assert.NotContains(t, persisted.Domain.Secrets, "failed_secret")
	assert.NotContains(t, persisted.Domain.ProjectVars, "failed_var")
	require.Contains(t, persisted.Domain.Secrets, "existing")
	assert.Equal(t, `"committed"`, persisted.Domain.GlobalVars["sibling"].ValueJSON)

	fresh := NewHostedConfigActor("global", actorrt.Config[ConfigCtrl, ConfigDomain]{}, backing)
	fresh.SetStateManager(daprstate.NewActorStateManagerContext("ConfigActor", "global", daprstate.NewDaprStateAsyncProvider(backing)))
	resolved, err = fresh.ResolveSecret(ctx, ResolveSecretRequest{SecretKey: "failed_secret"})
	require.NoError(t, err)
	assert.Equal(t, string(domain.ResolveErrNotFound), resolved.Decision)
	resolved, err = fresh.ResolveSecret(ctx, ResolveSecretRequest{SecretKey: "existing"})
	require.NoError(t, err)
	assert.Equal(t, string(domain.ResolveUseStored), resolved.Decision)
	assert.Equal(t, "ZXhpc3RpbmctY2lwaGVy", resolved.CiphertextB64)
	vars, err = fresh.ResolveVars(ctx, ResolveVarsRequest{})
	require.NoError(t, err)
	byKey = resolvedVarsByKey(vars.Vars)
	assert.NotContains(t, byKey, "failed_var")
	assert.Equal(t, `"ok"`, byKey["stable"].ValueJSON)
	assert.Equal(t, `"committed"`, byKey["sibling"].ValueJSON)
}
