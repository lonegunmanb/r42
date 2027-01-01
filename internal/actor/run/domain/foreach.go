package domain

// MaterializeForEach expands a for_each template exactly once and writes the
// instance nodes into the DAG.
func MaterializeForEach(state *RunState, templateAddr string, instances []NodeRecord) error {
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
	if state.FailFastTriggered {
		return ErrFailFastTriggered
	}
	if _, exists := state.Nodes[templateAddr]; !exists {
		return ErrInvalidNode
	}
	if state.MaterializedForEach[templateAddr] {
		return ErrForEachAlreadyMaterialized
	}
	if len(instances) == 0 {
		return ErrInvalidForEach
	}
	ensureMaps(state)
	seen := make(map[string]bool, len(instances))
	for _, instance := range instances {
		if instance.Addr == "" || seen[instance.Addr] {
			return ErrInvalidForEach
		}
		if _, exists := state.Nodes[instance.Addr]; exists {
			return ErrInvalidForEach
		}
		seen[instance.Addr] = true
		for _, upstream := range instance.UpstreamAddrs {
			if _, exists := state.Nodes[upstream]; !exists && upstream != templateAddr {
				return ErrInvalidNode
			}
		}
	}
	for _, instance := range instances {
		instance.UpstreamAddrs = append([]string(nil), instance.UpstreamAddrs...)
		if instance.Status == "" {
			instance.Status = NodeStatusPending
		}
		instance.AckPending = false
		instance.ResultUnknown = false
		state.Nodes[instance.Addr] = instance
	}
	state.MaterializedForEach[templateAddr] = true
	return nil
}

// MarkResultUnknown marks a dispatched node as RESULT_UNKNOWN after the 7-day
// boundary and isolates its local downstream so the run can finish.
func MarkResultUnknown(state *RunState, addr string, elapsedHours int64) error {
	if state == nil {
		return ErrInvalidState
	}
	rec, exists := state.Nodes[addr]
	if !exists {
		return ErrInvalidNode
	}
	if elapsedHours < ResultUnknownHours {
		return ErrResultUnknownTooEarly
	}
	if rec.Status == NodeStatusResultUnknown {
		return nil
	}
	if rec.Status != NodeStatusDispatched {
		return ErrInvalidNodeState
	}
	rec.Status = NodeStatusResultUnknown
	rec.ResultUnknown = true
	rec.AckPending = false
	state.Nodes[addr] = rec
	if !state.FailFast {
		propagateLocalIsolation(state, addr)
	}
	return nil
}
