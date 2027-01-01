// Package config hosts the generated ConfigActor and the thin pure adapter that
// delegates every transition to internal/actor/config/domain.
//
// Diagnostic restriction: builds tagged with `with_tla` serialize the entire
// persisted ConfigDomain into nib/actorrt transition traces (SOFA_TLA_TRACE_FILE
// or stderr), including stored ciphertext and raw sensitive variable values. Do
// not enable with_tla tracing for a deployed ConfigActor host unless the trace
// sink is protected and treated as secret material; ordinary builds use the
// no-op tracer.
package config

import (
	"fmt"

	"github.com/lonegunmanb/r42/internal/actor/config/domain"
)

// ConfigDomain is the persisted domain state of the configuration actor.
type ConfigDomain = domain.State

// SecretMetadata is the ciphertext-free list projection.
type SecretMetadata = domain.SecretMetadata

// ResolvedVar is one merged variable projection.
type ResolvedVar = domain.VarEntry

type ConfigureModeRequest struct {
	Mode string
}

type ConfigureModeAck struct {
	Applied bool
	Mode    string
}

type SetSecretRequest struct {
	SecretKey     string
	CiphertextB64 string
	KeyVersion    string
	UpdatedAtUnix int64
}

type SetSecretAck struct {
	Applied  bool
	Revision int
}

type DeleteSecretRequest struct {
	SecretKey string
}

type DeleteSecretAck struct {
	Applied bool
}

type ListSecretsRequest struct{}

type ListSecretsResp struct {
	Secrets []SecretMetadata
}

type ResolveSecretRequest struct {
	SecretKey          string
	EnvFallbackPresent bool
}

type ResolveSecretResp struct {
	Decision      string
	CiphertextB64 string
	KeyVersion    string
	Revision      int
	UpdatedAtUnix int64
}

type SetVarsRequest struct {
	Scope     string
	RunID     string
	Key       string
	ValueJSON string
	Sensitive bool
}

type SetVarsAck struct {
	Applied  bool
	Revision int
}

type ResolveVarsRequest struct {
	RunID string
}

type ResolveVarsResp struct {
	Vars []ResolvedVar
}

type DeleteRunScopeRequest struct {
	RunID string
}

type DeleteRunScopeAck struct {
	Applied bool
}

// ConfigLogic implements the generated logic boundary by delegating to the pure
// domain reducer.
type ConfigLogic struct{}

// NewConfigLogic returns the pure production logic adapter.
func NewConfigLogic() *ConfigLogic {
	return &ConfigLogic{}
}

// IsActorDomainLogic marks the type as generated-actor domain logic.
func (l *ConfigLogic) IsActorDomainLogic() {}

// ConfigureMode delegates the one-shot mode freeze to the domain.
func (l *ConfigLogic) ConfigureMode(_ ConfigCtrl, dom ConfigDomain, req ConfigureModeRequest) (ConfigDomain, ConfigureModeOutcome, *ConfigureModeAck, error) {
	work := dom.Clone()
	if err := domain.ConfigureMode(&work, domain.Mode(req.Mode)); err != nil {
		return dom, "", &ConfigureModeAck{}, err
	}
	return work, ConfigureModeApplied, &ConfigureModeAck{Applied: true, Mode: string(work.Mode)}, nil
}

// SetSecret delegates encrypted secret ledger insertion to the domain.
func (l *ConfigLogic) SetSecret(_ ConfigCtrl, dom ConfigDomain, req SetSecretRequest) (ConfigDomain, SetSecretOutcome, *SetSecretAck, error) {
	work := dom.Clone()
	record, err := domain.SetSecret(&work, domain.SecretRecord{
		Key:           req.SecretKey,
		CiphertextB64: req.CiphertextB64,
		KeyVersion:    req.KeyVersion,
		UpdatedAtUnix: req.UpdatedAtUnix,
	})
	if err != nil {
		return dom, "", &SetSecretAck{}, err
	}
	return work, SetSecretApplied, &SetSecretAck{Applied: true, Revision: record.Revision}, nil
}

// DeleteSecret delegates idempotent secret deletion to the domain.
func (l *ConfigLogic) DeleteSecret(_ ConfigCtrl, dom ConfigDomain, req DeleteSecretRequest) (ConfigDomain, DeleteSecretOutcome, *DeleteSecretAck, error) {
	work := dom.Clone()
	if err := domain.DeleteSecret(&work, req.SecretKey); err != nil {
		return dom, "", &DeleteSecretAck{}, err
	}
	return work, DeleteSecretApplied, &DeleteSecretAck{Applied: true}, nil
}

// QueryListSecrets returns the ciphertext-free metadata projection.
func (l *ConfigLogic) QueryListSecrets(_ ConfigCtrl, dom ConfigDomain, _ ListSecretsRequest) (*ListSecretsResp, error) {
	return &ListSecretsResp{Secrets: domain.ListSecrets(dom)}, nil
}

// ResolveSecret delegates the dual-mode resolution verdict to the domain.
func (l *ConfigLogic) ResolveSecret(_ ConfigCtrl, dom ConfigDomain, req ResolveSecretRequest) (ConfigDomain, ResolveSecretOutcome, *ResolveSecretResp, error) {
	decision, record, err := domain.ResolveSecret(dom, req.SecretKey, req.EnvFallbackPresent)
	if err != nil {
		return dom, "", &ResolveSecretResp{}, err
	}
	resp := &ResolveSecretResp{Decision: string(decision)}
	var outcome ResolveSecretOutcome
	switch decision {
	case domain.ResolveUseStored:
		outcome = ResolveSecretStored
		resp.CiphertextB64 = record.CiphertextB64
		resp.KeyVersion = record.KeyVersion
		resp.Revision = record.Revision
		resp.UpdatedAtUnix = record.UpdatedAtUnix
	case domain.ResolveUseDevEnvFallback:
		outcome = ResolveSecretDevFallback
	case domain.ResolveErrNotFound:
		outcome = ResolveSecretDenied
	default:
		return dom, "", &ResolveSecretResp{}, fmt.Errorf("config: unexpected resolve decision %q", decision)
	}
	return dom, outcome, resp, nil
}

// SetVars delegates the three-level variable write to the domain.
func (l *ConfigLogic) SetVars(_ ConfigCtrl, dom ConfigDomain, req SetVarsRequest) (ConfigDomain, SetVarsOutcome, *SetVarsAck, error) {
	work := dom.Clone()
	err := domain.SetVars(&work, domain.VarScope(req.Scope), req.RunID, []domain.VarEntry{{
		Key:       req.Key,
		ValueJSON: req.ValueJSON,
		Sensitive: req.Sensitive,
	}})
	if err != nil {
		return dom, "", &SetVarsAck{}, err
	}
	return work, SetVarsApplied, &SetVarsAck{Applied: true, Revision: work.Revision}, nil
}

// QueryResolveVars returns the trusted merged variable read for one run: the
// winning typed JSON value with sensitivity ORed across all defining scopes.
func (l *ConfigLogic) QueryResolveVars(_ ConfigCtrl, dom ConfigDomain, req ResolveVarsRequest) (*ResolveVarsResp, error) {
	return &ResolveVarsResp{Vars: domain.ResolveVars(dom, req.RunID)}, nil
}

// DeleteRunScope delegates the run tombstone transition to the domain.
func (l *ConfigLogic) DeleteRunScope(_ ConfigCtrl, dom ConfigDomain, req DeleteRunScopeRequest) (ConfigDomain, DeleteRunScopeOutcome, *DeleteRunScopeAck, error) {
	work := dom.Clone()
	if err := domain.DeleteRunScope(&work, req.RunID); err != nil {
		return dom, "", &DeleteRunScopeAck{}, err
	}
	return work, DeleteRunScopeApplied, &DeleteRunScopeAck{Applied: true}, nil
}
