// Package domain implements the deterministic OperatorActor state core without
// persistence, transport, or runtime dependencies.
package domain

import (
	"errors"
	"maps"
)

const (
	// GlobalModeNone allows new run admission and normal operation.
	GlobalModeNone = "NONE"
	// GlobalModePaused blocks admission and requests cooperative pauses.
	GlobalModePaused = "PAUSED"
	// GlobalModeEStop blocks admission and requests immediate emergency stop.
	GlobalModeEStop = "ESTOP"

	// IntentNone clears a run's pending control intent.
	IntentNone = "NONE"
	// IntentPause asks a run to pause cooperatively.
	IntentPause = "PAUSE"
	// IntentEStop asks a run to stop immediately.
	IntentEStop = "ESTOP"
	// IntentResume asks a run to resume after a global lock.
	IntentResume = "RESUME"

	// RunStatusQueued is the initial catalog state written by AdmitRun.
	RunStatusQueued = "QUEUED"
	// RunStatusRunning reports an actively executing run.
	RunStatusRunning = "RUNNING"
	// RunStatusPausing is a RunActor transition state folded to PAUSED by the
	// Operator catalog.
	RunStatusPausing = "PAUSING"
	// RunStatusPaused reports a cooperatively paused run.
	RunStatusPaused = "PAUSED"
	// RunStatusSucceeded is a terminal run outcome.
	RunStatusSucceeded = "SUCCEEDED"
	// RunStatusFailed is a terminal run outcome.
	RunStatusFailed = "FAILED"
)

var (
	// ErrInvalidState reports a nil domain state pointer.
	ErrInvalidState = errors.New("operator: invalid state")
	// ErrGlobalAdmissionLocked rejects admission while the global mode is locked.
	ErrGlobalAdmissionLocked = errors.New("operator: global admission locked")
	// ErrRunAlreadyAdmitted rejects duplicate admission of the same run id.
	ErrRunAlreadyAdmitted = errors.New("operator: run already admitted")
	// ErrRunNotFound rejects catalog operations for an unknown run id.
	ErrRunNotFound = errors.New("operator: run not found")
	// ErrRunRevisionNotMonotonic rejects stale or duplicate status revisions.
	ErrRunRevisionNotMonotonic = errors.New("operator: run revision is not strictly monotonic")
	// ErrInvalidRunStatus rejects a status outside the declared Operator protocol.
	ErrInvalidRunStatus = errors.New("operator: unsupported run status")
	// ErrTerminalRunImmutable rejects every update to a terminal run.
	ErrTerminalRunImmutable = errors.New("operator: terminal run is immutable")
	// ErrIntentEpochStale rejects control intents from an old global epoch.
	ErrIntentEpochStale = errors.New("operator: intent epoch is stale")
	// ErrNoPendingIntent rejects an acknowledgement when no intent is pending.
	ErrNoPendingIntent = errors.New("operator: no pending intent")
	// ErrInvalidGlobalTransition rejects illegal global mode transitions.
	ErrInvalidGlobalTransition = errors.New("operator: invalid global transition")
)

// RunCatalogEntry is the read-only catalog projection of one admitted run.
type RunCatalogEntry struct {
	RunID         string
	Status        string
	IndexRev      int
	CreatedAtUnix int64
	UpdatedAtUnix int64
}

// GlobalState is the read-only projection of global control and catalog state.
type GlobalState struct {
	GlobalMode    string
	GlobalEpoch   int
	RunIndex      map[string]string
	IndexRev      map[string]int
	PendingIntent map[string]string
	IntentEpoch   map[string]int
	Runs          []RunCatalogEntry
}

// State is the complete persisted operator domain state.
type State struct {
	GlobalMode         string
	GlobalEpoch        int
	RunIndex           map[string]string
	IndexRev           map[string]int
	PendingIntent      map[string]string
	IntentEpoch        map[string]int
	TerminalOutcome    map[string]string
	AdmissionUnderLock bool
	CreatedAtUnix      map[string]int64
	UpdatedAtUnix      map[string]int64
}

// NewState returns an initialized unlocked operator state.
func NewState() State {
	return State{
		GlobalMode:      GlobalModeNone,
		RunIndex:        map[string]string{},
		IndexRev:        map[string]int{},
		PendingIntent:   map[string]string{},
		IntentEpoch:     map[string]int{},
		TerminalOutcome: map[string]string{},
		CreatedAtUnix:   map[string]int64{},
		UpdatedAtUnix:   map[string]int64{},
	}
}

// Clone returns a deep copy so one turn can never alias a previous snapshot.
func (in State) Clone() State {
	return CloneState(in)
}

// CloneState returns a deep copy so one turn can never alias a previous snapshot.
func CloneState(in State) State {
	out := in
	out.RunIndex = maps.Clone(in.RunIndex)
	out.IndexRev = maps.Clone(in.IndexRev)
	out.PendingIntent = maps.Clone(in.PendingIntent)
	out.IntentEpoch = maps.Clone(in.IntentEpoch)
	out.TerminalOutcome = maps.Clone(in.TerminalOutcome)
	out.CreatedAtUnix = maps.Clone(in.CreatedAtUnix)
	out.UpdatedAtUnix = maps.Clone(in.UpdatedAtUnix)
	return out
}

// EffectiveGlobalMode folds the Go zero value into NONE.
func EffectiveGlobalMode(mode string) string {
	if mode == "" {
		return GlobalModeNone
	}
	return mode
}

// IsTerminalRunState reports whether a status can never be overwritten.
func IsTerminalRunState(runState string) bool {
	return runState == RunStatusSucceeded || runState == RunStatusFailed
}

// PendingIntentFor returns a run's pending intent, folding missing values to NONE.
func PendingIntentFor(state State, runID string) string {
	intent := state.PendingIntent[runID]
	if intent == "" {
		return IntentNone
	}
	return intent
}

func ensureMaps(state *State) {
	if state.RunIndex == nil {
		state.RunIndex = map[string]string{}
	}
	if state.IndexRev == nil {
		state.IndexRev = map[string]int{}
	}
	if state.PendingIntent == nil {
		state.PendingIntent = map[string]string{}
	}
	if state.IntentEpoch == nil {
		state.IntentEpoch = map[string]int{}
	}
	if state.TerminalOutcome == nil {
		state.TerminalOutcome = map[string]string{}
	}
	if state.CreatedAtUnix == nil {
		state.CreatedAtUnix = map[string]int64{}
	}
	if state.UpdatedAtUnix == nil {
		state.UpdatedAtUnix = map[string]int64{}
	}
}
