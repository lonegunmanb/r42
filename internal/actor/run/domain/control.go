package domain

// PauseRun applies a cooperative or immediate pause request.
func PauseRun(state *RunState, mode string) error {
	if state == nil {
		return ErrInvalidState
	}
	status := EffectiveRunStatus(state.Status)
	if status == RunStatusUnset {
		return ErrRunNotInitialized
	}
	if IsRunTerminalStatus(status) {
		return ErrRunTerminal
	}
	if status != RunStatusRunning {
		return ErrInvalidPauseTransition
	}
	switch mode {
	case PauseModeImmediate:
		state.Status = RunStatusPaused
		state.QueuedResume = false
	case PauseModeCooperative:
		if hasDispatchedNodes(*state) {
			state.Status = RunStatusPausing
		} else {
			state.Status = RunStatusPaused
		}
	default:
		return ErrInvalidPauseMode
	}
	return nil
}

// Pause is a convenience alias for PauseRun.
func Pause(state *RunState, mode string) error {
	return PauseRun(state, mode)
}

// SettlePause drains a cooperative pause into PAUSED or a queued RUNNING.
func SettlePause(state *RunState) error {
	if state == nil {
		return ErrInvalidState
	}
	status := EffectiveRunStatus(state.Status)
	if IsRunTerminalStatus(status) {
		return ErrRunTerminal
	}
	if status != RunStatusPausing {
		return ErrInvalidPauseTransition
	}
	if hasDispatchedNodes(*state) {
		return ErrInFlight
	}
	if state.QueuedResume {
		state.Status = RunStatusRunning
		state.QueuedResume = false
		return nil
	}
	state.Status = RunStatusPaused
	return nil
}

// ResumeRun resumes a paused run or queues a resume while a pause drains.
func ResumeRun(state *RunState) error {
	if state == nil {
		return ErrInvalidState
	}
	status := EffectiveRunStatus(state.Status)
	if status == RunStatusUnset {
		return ErrRunNotInitialized
	}
	if IsRunTerminalStatus(status) {
		return ErrRunTerminal
	}
	if status == RunStatusPaused {
		state.Status = RunStatusRunning
		state.QueuedResume = false
		return nil
	}
	if status == RunStatusPausing {
		state.QueuedResume = true
		return nil
	}
	return ErrInvalidPauseTransition
}

// Resume is a convenience alias for ResumeRun.
func Resume(state *RunState) error {
	return ResumeRun(state)
}

// RerunNode invalidates a terminal node and its transitive downstream by
// incrementing generation and resetting attempts and artifact pins.
func RerunNode(state *RunState, addr string) error {
	if state == nil {
		return ErrInvalidState
	}
	status := EffectiveRunStatus(state.Status)
	if status == RunStatusUnset {
		return ErrRunNotInitialized
	}
	if IsRunTerminalStatus(status) {
		return ErrRunTerminal
	}
	if status != RunStatusRunning && status != RunStatusPaused {
		return ErrRerunNotAllowed
	}
	if state.FailFastTriggered {
		return ErrFailFastTriggered
	}
	rec, exists := state.Nodes[addr]
	if !exists {
		return ErrInvalidNode
	}
	if rec.AckPending {
		return ErrAckPending
	}
	if rec.Status != NodeStatusSucceeded && rec.Status != NodeStatusFailed {
		return ErrRerunNotAllowed
	}
	targets := descendants(*state, []string{addr})
	for _, target := range targets {
		if state.Nodes[target].AckPending {
			return ErrAckPending
		}
	}
	for _, target := range targets {
		record := state.Nodes[target]
		record.Gen++
		record.Attempt = 0
		record.Status = NodeStatusPending
		record.AckPending = false
		record.ArtifactPinned = false
		record.ResultUnknown = false
		state.Nodes[target] = record
	}
	return nil
}

func hasDispatchedNodes(state RunState) bool {
	for _, rec := range state.Nodes {
		if rec.Status == NodeStatusDispatched {
			return true
		}
	}
	return false
}
