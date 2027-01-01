// Package domain implements the deterministic ConfigActor state core without
// persistence, transport, or runtime dependencies.
package domain

import (
	"errors"
	"maps"
)

// Mode is the one-shot runtime mode of the configuration plane.
type Mode string

const (
	ModeUnset   Mode = "UNSET"
	ModeDev     Mode = "DEV"
	ModeCluster Mode = "CLUSTER"
)

// VarScope identifies one of the three variable precedence layers.
type VarScope string

const (
	ScopeGlobal  VarScope = "GLOBAL"
	ScopeProject VarScope = "PROJECT"
	ScopeRun     VarScope = "RUN"
)

// ResolveDecision is the deterministic Secret resolution verdict.
type ResolveDecision string

const (
	ResolveUseStored         ResolveDecision = "USE_STORED"
	ResolveUseDevEnvFallback ResolveDecision = "USE_DEV_ENV_FALLBACK"
	ResolveErrNotFound       ResolveDecision = "ERR_NOT_FOUND"
)

// MaskedValue replaces a sensitive variable value in the masking projection.
const MaskedValue = "***"

var (
	ErrModeUnset             = errors.New("config: mode is unset")
	ErrModeAlreadyConfigured = errors.New("config: mode is already configured")
	ErrInvalidMode           = errors.New("config: invalid mode")
	ErrInvalidSecretKey      = errors.New("config: invalid secret key")
	ErrInvalidCiphertext     = errors.New("config: invalid encrypted ciphertext")
	ErrInvalidScope          = errors.New("config: invalid variable scope")
	ErrRunScopeDeleted       = errors.New("config: run scope deleted")
)

// State is the complete persisted configuration domain state.
type State struct {
	Mode            Mode
	Revision        int
	Secrets         map[string]SecretRecord
	GlobalVars      map[string]VarEntry
	ProjectVars     map[string]VarEntry
	RunVars         map[string]map[string]VarEntry
	RunScopeDeleted map[string]bool
}

// NewState returns an initialized empty configuration state.
func NewState() State {
	return State{
		Mode:            ModeUnset,
		Secrets:         map[string]SecretRecord{},
		GlobalVars:      map[string]VarEntry{},
		ProjectVars:     map[string]VarEntry{},
		RunVars:         map[string]map[string]VarEntry{},
		RunScopeDeleted: map[string]bool{},
	}
}

// Clone returns a deep copy so one turn can never alias a previous snapshot.
func (in State) Clone() State {
	return CloneState(in)
}

// CloneState returns a deep copy so one turn can never alias a previous snapshot.
func CloneState(in State) State {
	out := in
	out.Secrets = make(map[string]SecretRecord, len(in.Secrets))
	maps.Copy(out.Secrets, in.Secrets)
	out.GlobalVars = cloneVarMap(in.GlobalVars)
	out.ProjectVars = cloneVarMap(in.ProjectVars)
	out.RunVars = make(map[string]map[string]VarEntry, len(in.RunVars))
	for runID, vars := range in.RunVars {
		out.RunVars[runID] = cloneVarMap(vars)
	}
	out.RunScopeDeleted = make(map[string]bool, len(in.RunScopeDeleted))
	maps.Copy(out.RunScopeDeleted, in.RunScopeDeleted)
	return out
}

func cloneVarMap(in map[string]VarEntry) map[string]VarEntry {
	out := make(map[string]VarEntry, len(in))
	maps.Copy(out, in)
	return out
}

// effectiveMode folds the zero value into UNSET.
func effectiveMode(mode Mode) Mode {
	if mode == "" {
		return ModeUnset
	}
	return mode
}

// requireConfiguredMode rejects an unset mode.
func requireConfiguredMode(state *State) error {
	if state == nil || effectiveMode(state.Mode) == ModeUnset {
		return ErrModeUnset
	}
	return nil
}
