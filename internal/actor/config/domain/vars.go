package domain

import "sort"

// VarEntry is one variable in a single precedence layer.
type VarEntry struct {
	Key       string
	ValueJSON string
	Sensitive bool
	Revision  int
}

// SetVars writes a batch of entries into one variable layer. A tombstoned run
// scope rejects every subsequent write with ErrRunScopeDeleted.
func SetVars(state *State, scope VarScope, runID string, entries []VarEntry) error {
	if err := requireConfiguredMode(state); err != nil {
		return err
	}
	var target map[string]VarEntry
	switch scope {
	case ScopeGlobal:
		if state.GlobalVars == nil {
			state.GlobalVars = map[string]VarEntry{}
		}
		target = state.GlobalVars
	case ScopeProject:
		if state.ProjectVars == nil {
			state.ProjectVars = map[string]VarEntry{}
		}
		target = state.ProjectVars
	case ScopeRun:
		if state.RunScopeDeleted[runID] {
			return ErrRunScopeDeleted
		}
		if state.RunVars == nil {
			state.RunVars = map[string]map[string]VarEntry{}
		}
		if state.RunVars[runID] == nil {
			state.RunVars[runID] = map[string]VarEntry{}
		}
		target = state.RunVars[runID]
	default:
		return ErrInvalidScope
	}
	state.Revision++
	for _, entry := range entries {
		entry.Revision = state.Revision
		target[entry.Key] = entry
	}
	return nil
}

// DeleteRunScope removes one run's active variables and records a monotonic
// tombstone. Shared global and project scopes are never touched, and repeated
// deletion is idempotent.
func DeleteRunScope(state *State, runID string) error {
	if err := requireConfiguredMode(state); err != nil {
		return err
	}
	delete(state.RunVars, runID)
	if state.RunScopeDeleted == nil {
		state.RunScopeDeleted = map[string]bool{}
	}
	state.RunScopeDeleted[runID] = true
	return nil
}

// MergeVars returns the raw merged view ordered run > project > global, with
// sensitivity monotonically ORed across every layer that defines the key.
func MergeVars(state State, runID string) []VarEntry {
	merged := map[string]VarEntry{}
	apply := func(layer map[string]VarEntry) {
		for key, entry := range layer {
			existing, ok := merged[key]
			if !ok {
				merged[key] = entry
				continue
			}
			entry.Sensitive = existing.Sensitive || entry.Sensitive
			merged[key] = entry
		}
	}
	apply(state.GlobalVars)
	apply(state.ProjectVars)
	apply(state.RunVars[runID])
	out := make([]VarEntry, 0, len(merged))
	for _, entry := range merged {
		out = append(out, entry)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// ResolveVars returns the trusted merged read for one run: the winning typed
// JSON value ordered run > project > global with sensitivity monotonically ORed
// across every defining layer. Display previews must call ProjectVars instead.
func ResolveVars(state State, runID string) []VarEntry {
	return MergeVars(state, runID)
}

// ProjectVars returns the merged view with sensitive values masked for safe
// external projection.
func ProjectVars(state State, runID string) []VarEntry {
	merged := MergeVars(state, runID)
	for index := range merged {
		if merged[index].Sensitive {
			merged[index].ValueJSON = MaskedValue
		}
	}
	return merged
}
