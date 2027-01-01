// Package actors holds the model-driven actor specifications consumed by
// tools/specgen. This file is the single source of truth for
// internal/actor/gen/config and verification/tla/generated/Config.
package actors

import "github.com/lonegunmanb/sofa/nib/actorspec"

//sofa:actor name=Config type=ConfigActor package=config domain_type=ConfigDomain constructor=manual
//tla:model_set SecretKeys = {k1, k2}
//tla:model_set Runs = {r1, r2}
//tla:model_set Modes = {DEV, CLUSTER}
//tla:model_set Scopes = {GLOBAL, PROJECT, RUN}
//tla:bound MaxRevision = 3

// ConfigCtrl is the finite control projection of the global configuration actor.
type ConfigCtrl struct {
	Mode              string          `tla:"kind=Scalar, values={UNSET,DEV,CLUSTER}, desc=One-shot runtime mode" json:"mode,omitempty"`
	Revision          int             `tla:"kind=Scalar, desc=Monotonic configuration revision" json:"revision,omitempty"`
	SecretPresent     map[string]bool `tla:"kind=Map, elem=SecretKeys, desc=Registered secret keys" json:"secret_present,omitempty"`
	GlobalVarPresent  bool            `tla:"kind=Scalar, desc=Global variable layer is populated" json:"global_var_present,omitempty"`
	GlobalVarSetOnce  bool            `tla:"kind=Scalar, desc=Global variable layer was written at least once" json:"global_var_set_once,omitempty"`
	ProjectVarPresent bool            `tla:"kind=Scalar, desc=Project variable layer is populated" json:"project_var_present,omitempty"`
	ProjectVarSetOnce bool            `tla:"kind=Scalar, desc=Project variable layer was written at least once" json:"project_var_set_once,omitempty"`
	RunScopePresent   map[string]bool `tla:"kind=Map, elem=Runs, desc=Active run variable scopes" json:"run_scope_present,omitempty"`
	RunScopeDeleted   map[string]bool `tla:"kind=Map, elem=Runs, desc=Monotonic run scope tombstones" json:"run_scope_deleted,omitempty"`
	LastResolveMode   string          `tla:"kind=Scalar, values={NONE,STORED,DEV_FALLBACK,DENIED}, desc=Last secret resolution verdict" json:"last_resolve_mode,omitempty"`
}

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

type SecretMetadata struct {
	Key           string
	KeyVersion    string
	Revision      int
	UpdatedAtUnix int64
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

type ResolvedVar struct {
	Key       string
	ValueJSON string
	Sensitive bool
	Revision  int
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

type ConfigureModeOutcome string

const (
	ConfigureModeApplied ConfigureModeOutcome = "applied"
)

type SetSecretOutcome string

const (
	SetSecretApplied SetSecretOutcome = "applied"
)

type DeleteSecretOutcome string

const (
	DeleteSecretApplied DeleteSecretOutcome = "applied"
)

type ResolveSecretOutcome string

const (
	ResolveSecretStored      ResolveSecretOutcome = "stored"
	ResolveSecretDevFallback ResolveSecretOutcome = "dev_fallback"
	ResolveSecretDenied      ResolveSecretOutcome = "denied"
)

type SetVarsOutcome string

const (
	SetVarsApplied SetVarsOutcome = "applied"
)

type DeleteRunScopeOutcome string

const (
	DeleteRunScopeApplied DeleteRunScopeOutcome = "applied"
)

// ConfigDomain is the pure decision surface of the global configuration actor.
type ConfigDomain interface {
	actorspec.Domain
	ConfigureMode(req ConfigureModeRequest) ConfigureModeOutcome
	SetSecret(req SetSecretRequest) SetSecretOutcome
	DeleteSecret(req DeleteSecretRequest) DeleteSecretOutcome
	ListSecrets(req ListSecretsRequest) []SecretMetadata
	ResolveSecret(req ResolveSecretRequest) ResolveSecretOutcome
	SetVars(req SetVarsRequest) SetVarsOutcome
	ResolveVars(req ResolveVarsRequest) []ResolvedVar
	DeleteRunScope(req DeleteRunScopeRequest) DeleteRunScopeOutcome
}

//sofa:rpc method=ConfigureMode req=ConfigureModeRequest resp=*ConfigureModeAck
func OnConfigureMode(s *actorspec.Ctx, ctrl *ConfigCtrl, dom ConfigDomain, req ConfigureModeRequest) *ConfigureModeAck {
	s.Require(ctrl.Mode == "UNSET")
	outcome := actorspec.Eval[ConfigureModeOutcome](dom.ConfigureMode(req))
	switch outcome { //nolint:gocritic // actorspec requires an exhaustive outcome switch.
	case ConfigureModeApplied:
		s.BranchRequire(ctrl.Mode == "UNSET" && (req.Mode == "DEV" || req.Mode == "CLUSTER"))
		ctrl.Mode = req.Mode
	}
	return actorspec.DomainResp[*ConfigureModeAck]()
}

//sofa:rpc method=SetSecret req=SetSecretRequest resp=*SetSecretAck
func OnSetSecret(s *actorspec.Ctx, ctrl *ConfigCtrl, dom ConfigDomain, req SetSecretRequest) *SetSecretAck {
	s.Require(ctrl.Mode != "UNSET")
	outcome := actorspec.Eval[SetSecretOutcome](dom.SetSecret(req))
	switch outcome { //nolint:gocritic // actorspec requires an exhaustive outcome switch.
	case SetSecretApplied:
		s.BranchRequire(ctrl.Mode != "UNSET")
		actorspec.MapSet(&ctrl.SecretPresent, req.SecretKey, true)
		ctrl.Revision = ctrl.Revision + 1 //nolint:gocritic // specgen requires explicit additive assignment.
	}
	return actorspec.DomainResp[*SetSecretAck]()
}

//sofa:rpc method=DeleteSecret req=DeleteSecretRequest resp=*DeleteSecretAck
func OnDeleteSecret(s *actorspec.Ctx, ctrl *ConfigCtrl, dom ConfigDomain, req DeleteSecretRequest) *DeleteSecretAck {
	s.Require(ctrl.Mode != "UNSET")
	outcome := actorspec.Eval[DeleteSecretOutcome](dom.DeleteSecret(req))
	switch outcome { //nolint:gocritic // actorspec requires an exhaustive outcome switch.
	case DeleteSecretApplied:
		s.BranchRequire(ctrl.Mode != "UNSET")
		actorspec.MapSet(&ctrl.SecretPresent, req.SecretKey, false)
	}
	return actorspec.DomainResp[*DeleteSecretAck]()
}

//sofa:rpc method=ListSecrets readonly=true req=ListSecretsRequest resp=*ListSecretsResp
func OnListSecrets(s *actorspec.Ctx, ctrl *ConfigCtrl, dom ConfigDomain, req ListSecretsRequest) *ListSecretsResp {
	dom.ListSecrets(req)
	return actorspec.DomainResp[*ListSecretsResp]()
}

//sofa:rpc method=ResolveSecret req=ResolveSecretRequest resp=*ResolveSecretResp
func OnResolveSecret(s *actorspec.Ctx, ctrl *ConfigCtrl, dom ConfigDomain, req ResolveSecretRequest) *ResolveSecretResp {
	s.Require(ctrl.Mode != "UNSET")
	outcome := actorspec.Eval[ResolveSecretOutcome](dom.ResolveSecret(req))
	switch outcome {
	case ResolveSecretStored:
		s.BranchRequire(ctrl.Mode != "UNSET" && actorspec.MapGet(ctrl.SecretPresent, req.SecretKey))
		ctrl.LastResolveMode = "STORED"
	case ResolveSecretDevFallback:
		s.BranchRequire(ctrl.Mode == "DEV" && !actorspec.MapGet(ctrl.SecretPresent, req.SecretKey) && req.EnvFallbackPresent)
		ctrl.LastResolveMode = "DEV_FALLBACK"
	case ResolveSecretDenied:
		s.BranchRequire(ctrl.Mode != "UNSET" && !actorspec.MapGet(ctrl.SecretPresent, req.SecretKey) &&
			(ctrl.Mode == "CLUSTER" || !req.EnvFallbackPresent))
		ctrl.LastResolveMode = "DENIED"
	}
	return actorspec.DomainResp[*ResolveSecretResp]()
}

//sofa:rpc method=SetVars req=SetVarsRequest resp=*SetVarsAck
func OnSetVars(s *actorspec.Ctx, ctrl *ConfigCtrl, dom ConfigDomain, req SetVarsRequest) *SetVarsAck {
	s.Require(ctrl.Mode != "UNSET")
	outcome := actorspec.Eval[SetVarsOutcome](dom.SetVars(req))
	switch outcome { //nolint:gocritic // actorspec requires an exhaustive outcome switch.
	case SetVarsApplied:
		s.BranchRequire(req.Scope != "RUN" || !actorspec.MapGet(ctrl.RunScopeDeleted, req.RunID))
		if req.Scope == "GLOBAL" { //nolint:gocritic,staticcheck // specgen lowers the scope chain as ordered branches.
			ctrl.GlobalVarPresent = true
			ctrl.GlobalVarSetOnce = true
		} else if req.Scope == "PROJECT" {
			ctrl.ProjectVarPresent = true
			ctrl.ProjectVarSetOnce = true
		} else if req.Scope == "RUN" {
			actorspec.MapSet(&ctrl.RunScopePresent, req.RunID, true)
		}
		ctrl.Revision = ctrl.Revision + 1 //nolint:gocritic // specgen requires explicit additive assignment.
	}
	return actorspec.DomainResp[*SetVarsAck]()
}

//sofa:rpc method=ResolveVars readonly=true req=ResolveVarsRequest resp=*ResolveVarsResp
func OnResolveVars(s *actorspec.Ctx, ctrl *ConfigCtrl, dom ConfigDomain, req ResolveVarsRequest) *ResolveVarsResp {
	dom.ResolveVars(req)
	return actorspec.DomainResp[*ResolveVarsResp]()
}

//sofa:rpc method=DeleteRunScope req=DeleteRunScopeRequest resp=*DeleteRunScopeAck
func OnDeleteRunScope(s *actorspec.Ctx, ctrl *ConfigCtrl, dom ConfigDomain, req DeleteRunScopeRequest) *DeleteRunScopeAck {
	s.Require(ctrl.Mode != "UNSET")
	outcome := actorspec.Eval[DeleteRunScopeOutcome](dom.DeleteRunScope(req))
	switch outcome { //nolint:gocritic // actorspec requires an exhaustive outcome switch.
	case DeleteRunScopeApplied:
		s.BranchRequire(ctrl.Mode != "UNSET")
		actorspec.MapSet(&ctrl.RunScopePresent, req.RunID, false)
		actorspec.MapSet(&ctrl.RunScopeDeleted, req.RunID, true)
	}
	return actorspec.DomainResp[*DeleteRunScopeAck]()
}

// Inv_RevisionBounded asserts the revision stays within the finite proof bound.
// The manual runtime constructor projects monotonically growing production
// revisions onto that bound only for generated invariant validation.
func Inv_RevisionBounded(ctrl *ConfigCtrl) bool {
	return ctrl.Revision >= 0 && ctrl.Revision <= 3
}

// Inv_ClusterNeverUsesDevFallback asserts cluster mode is strictly fail-closed
// and can never record a development environment fallback resolution.
func Inv_ClusterNeverUsesDevFallback(ctrl *ConfigCtrl) bool {
	return actorspec.Implies(ctrl.Mode == "CLUSTER", ctrl.LastResolveMode != "DEV_FALLBACK")
}

// Inv_DeletedRunHasNoActiveVars asserts a tombstoned run never has active vars.
func Inv_DeletedRunHasNoActiveVars(ctrl *ConfigCtrl) bool {
	return actorspec.MapForAll(ctrl.RunScopeDeleted, func(r string, deleted bool) bool {
		return actorspec.Implies(deleted, !actorspec.MapGet(ctrl.RunScopePresent, r))
	})
}

// Inv_RunDeletePreservesSharedScopes asserts deleting a run scope never clears
// an already-populated global or project variable layer.
func Inv_RunDeletePreservesSharedScopes(ctrl *ConfigCtrl) bool {
	return actorspec.Implies(ctrl.GlobalVarSetOnce, ctrl.GlobalVarPresent) &&
		actorspec.Implies(ctrl.ProjectVarSetOnce, ctrl.ProjectVarPresent)
}
