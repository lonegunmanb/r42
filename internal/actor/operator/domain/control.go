package domain

// TriggerGlobalPause moves NONE -> PAUSED and advances the global epoch.
func TriggerGlobalPause(state *State) error {
	if state == nil {
		return ErrInvalidState
	}
	if EffectiveGlobalMode(state.GlobalMode) != GlobalModeNone {
		return ErrInvalidGlobalTransition
	}
	state.GlobalMode = GlobalModePaused
	state.GlobalEpoch++
	return nil
}

// TriggerGlobalEStop moves NONE|PAUSED -> ESTOP and advances the global epoch.
func TriggerGlobalEStop(state *State) error {
	if state == nil {
		return ErrInvalidState
	}
	mode := EffectiveGlobalMode(state.GlobalMode)
	if mode == GlobalModeEStop {
		return ErrInvalidGlobalTransition
	}
	if mode != GlobalModeNone && mode != GlobalModePaused {
		return ErrInvalidGlobalTransition
	}
	state.GlobalMode = GlobalModeEStop
	state.GlobalEpoch++
	return nil
}

// TriggerGlobalResume moves PAUSED|ESTOP -> NONE and advances the global epoch.
func TriggerGlobalResume(state *State) error {
	if state == nil {
		return ErrInvalidState
	}
	mode := EffectiveGlobalMode(state.GlobalMode)
	if mode != GlobalModePaused && mode != GlobalModeEStop {
		return ErrInvalidGlobalTransition
	}
	state.GlobalMode = GlobalModeNone
	state.GlobalEpoch++
	return nil
}

// ReconcileRunIntent records the current global control intent for one active
// run, fenced by the global epoch. Terminal runs are never targeted.
func ReconcileRunIntent(state *State, runID string) error {
	if state == nil {
		return ErrInvalidState
	}
	if state.IndexRev[runID] < 1 {
		return ErrRunNotFound
	}
	if IsTerminalRunState(state.RunIndex[runID]) {
		return ErrTerminalRunImmutable
	}
	if state.IntentEpoch[runID] >= state.GlobalEpoch {
		return ErrIntentEpochStale
	}

	mode := EffectiveGlobalMode(state.GlobalMode)
	var intent string
	switch mode {
	case GlobalModePaused:
		intent = IntentPause
	case GlobalModeEStop:
		intent = IntentEStop
	case GlobalModeNone:
		intent = IntentResume
	default:
		return ErrInvalidGlobalTransition
	}

	ensureMaps(state)
	state.IntentEpoch[runID] = state.GlobalEpoch
	state.PendingIntent[runID] = intent
	return nil
}

// AckRunIntent clears one pending control intent only when its epoch matches.
func AckRunIntent(state *State, runID string, epoch int) error {
	if state == nil {
		return ErrInvalidState
	}
	if PendingIntentFor(*state, runID) == IntentNone {
		return ErrNoPendingIntent
	}
	if epoch != state.IntentEpoch[runID] {
		return ErrIntentEpochStale
	}
	ensureMaps(state)
	state.PendingIntent[runID] = IntentNone
	return nil
}
