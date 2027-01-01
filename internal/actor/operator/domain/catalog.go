package domain

import (
	"maps"
	"sort"
)

// NormalizeRunStatus folds PAUSING into PAUSED and rejects every value outside
// the declared OperatorActor status protocol.
func NormalizeRunStatus(runState string) (string, error) {
	switch runState {
	case RunStatusRunning, RunStatusPaused, RunStatusSucceeded, RunStatusFailed:
		return runState, nil
	case RunStatusPausing:
		return RunStatusPaused, nil
	default:
		return "", ErrInvalidRunStatus
	}
}

// AdmitRun admits a new run only while the global mode is NONE and the run id
// has not already been registered.
func AdmitRun(state *State, runID string, createdAtUnix int64) error {
	if state == nil {
		return ErrInvalidState
	}
	if EffectiveGlobalMode(state.GlobalMode) != GlobalModeNone {
		return ErrGlobalAdmissionLocked
	}
	if state.IndexRev[runID] >= 1 {
		return ErrRunAlreadyAdmitted
	}

	ensureMaps(state)
	state.RunIndex[runID] = RunStatusQueued
	state.IndexRev[runID] = 1
	state.CreatedAtUnix[runID] = createdAtUnix
	state.UpdatedAtUnix[runID] = createdAtUnix
	state.PendingIntent[runID] = IntentNone
	state.IntentEpoch[runID] = 0
	return nil
}

// ReportRunStatus applies a strictly newer revision to one active run. Terminal
// runs reject every subsequent status update.
func ReportRunStatus(state *State, runID, runState string, rev int, updatedAtUnix int64) error {
	if state == nil {
		return ErrInvalidState
	}
	if state.IndexRev[runID] < 1 {
		return ErrRunNotFound
	}
	if IsTerminalRunState(state.RunIndex[runID]) {
		return ErrTerminalRunImmutable
	}
	if rev <= state.IndexRev[runID] {
		return ErrRunRevisionNotMonotonic
	}
	normalized, err := NormalizeRunStatus(runState)
	if err != nil {
		return err
	}

	ensureMaps(state)
	state.RunIndex[runID] = normalized
	state.IndexRev[runID] = rev
	state.UpdatedAtUnix[runID] = updatedAtUnix
	if IsTerminalRunState(normalized) {
		state.PendingIntent[runID] = IntentNone
		state.TerminalOutcome[runID] = normalized
	}
	return nil
}

// ListRuns returns the catalog projection ordered by run id.
func ListRuns(state State) []RunCatalogEntry {
	out := make([]RunCatalogEntry, 0, len(state.RunIndex))
	for runID, status := range state.RunIndex {
		if state.IndexRev[runID] < 1 || status == "" || status == GlobalModeNone {
			continue
		}
		out = append(out, RunCatalogEntry{
			RunID:         runID,
			Status:        status,
			IndexRev:      state.IndexRev[runID],
			CreatedAtUnix: state.CreatedAtUnix[runID],
			UpdatedAtUnix: state.UpdatedAtUnix[runID],
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RunID < out[j].RunID })
	return out
}

// GetGlobalState returns the read-only global control projection with copied
// map containers so callers cannot mutate persisted state.
func GetGlobalState(state State) GlobalState {
	runIndex := maps.Clone(state.RunIndex)
	if runIndex == nil {
		runIndex = map[string]string{}
	}
	indexRev := maps.Clone(state.IndexRev)
	if indexRev == nil {
		indexRev = map[string]int{}
	}
	pendingIntent := make(map[string]string, len(state.PendingIntent)+len(state.RunIndex))
	for runID := range state.RunIndex {
		pendingIntent[runID] = PendingIntentFor(state, runID)
	}
	for runID, intent := range state.PendingIntent {
		if _, ok := pendingIntent[runID]; ok {
			continue
		}
		if intent == "" {
			intent = IntentNone
		}
		pendingIntent[runID] = intent
	}
	intentEpoch := maps.Clone(state.IntentEpoch)
	if intentEpoch == nil {
		intentEpoch = map[string]int{}
	}
	return GlobalState{
		GlobalMode:    EffectiveGlobalMode(state.GlobalMode),
		GlobalEpoch:   state.GlobalEpoch,
		RunIndex:      runIndex,
		IndexRev:      indexRev,
		PendingIntent: pendingIntent,
		IntentEpoch:   intentEpoch,
		Runs:          ListRuns(state),
	}
}
