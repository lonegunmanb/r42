package domain

import (
	"maps"
	"slices"
	"sort"
)

// InitRun freezes the run plan and creates one pending record per node.
func InitRun(state *RunState, req InitRunRequest) error {
	if state == nil {
		return ErrInvalidState
	}
	if status := EffectiveRunStatus(state.Status); status != RunStatusUnset || len(state.Nodes) > 0 {
		return ErrRunAlreadyInitialized
	}
	state.RunID = req.RunID
	state.Status = RunStatusRunning
	state.FailFast = req.FailFast
	state.FailFastTriggered = false
	state.QueuedResume = false
	state.TerminalOutcome = OutcomeNone
	state.CreatedAtUnix = req.CreatedAtUnix
	state.UpdatedAtUnix = req.CreatedAtUnix
	state.Nodes = make(map[string]NodeRecord, len(req.Nodes))
	state.MaterializedForEach = map[string]bool{}
	state.ForEachTemplates = map[string]bool{}

	for _, spec := range req.Nodes {
		if spec.Addr == "" {
			return ErrInvalidForEach
		}
		if _, exists := state.Nodes[spec.Addr]; exists {
			return ErrInvalidNode
		}
		state.Nodes[spec.Addr] = NodeRecord{
			Addr:           spec.Addr,
			Status:         NodeStatusPending,
			ArtifactPinned: spec.ArtifactPinned,
			UpstreamAddrs:  append([]string(nil), spec.UpstreamAddrs...),
		}
		if spec.ForEach {
			state.ForEachTemplates[spec.Addr] = true
		}
	}
	for addr, rec := range state.Nodes {
		for _, upstream := range rec.UpstreamAddrs {
			if upstream == addr {
				return ErrDAGCycle
			}
			if _, exists := state.Nodes[upstream]; !exists {
				return ErrInvalidNode
			}
		}
	}
	if hasCycle(state.Nodes) {
		return ErrDAGCycle
	}
	return nil
}

func hasCycle(nodes map[string]NodeRecord) bool {
	const (
		visiting = 1
		visited  = 2
	)
	marks := make(map[string]int, len(nodes))
	var visit func(string) bool
	visit = func(addr string) bool {
		switch marks[addr] {
		case visiting:
			return true
		case visited:
			return false
		}
		marks[addr] = visiting
		if slices.ContainsFunc(nodes[addr].UpstreamAddrs, visit) {
			return true
		}
		marks[addr] = visited
		return false
	}
	for addr := range nodes {
		if visit(addr) {
			return true
		}
	}
	return false
}

// ReadyNodes returns pending nodes whose upstreams have all succeeded.
func ReadyNodes(state RunState) []string {
	out := make([]string, 0, len(state.Nodes))
	for addr, rec := range state.Nodes {
		if rec.Status != "" && rec.Status != NodeStatusPending {
			continue
		}
		if state.ForEachTemplates[addr] && state.MaterializedForEach[addr] {
			continue
		}
		if allUpstreamsSucceeded(state, rec) {
			out = append(out, addr)
		}
	}
	sort.Strings(out)
	return out
}

func allUpstreamsSucceeded(state RunState, rec NodeRecord) bool {
	for _, upstream := range rec.UpstreamAddrs {
		if state.Nodes[upstream].Status != NodeStatusSucceeded {
			return false
		}
	}
	return true
}

func upstreamFailedOrBlocked(state RunState, rec NodeRecord) bool {
	for _, upstream := range rec.UpstreamAddrs {
		status := state.Nodes[upstream].Status
		if status == NodeStatusFailed || status == NodeStatusBlocked || status == NodeStatusResultUnknown {
			return true
		}
	}
	return false
}

// DispatchNode moves one ready pending node to DISPATCHED and increments its attempt.
func DispatchNode(state *RunState, addr string) error {
	if state == nil {
		return ErrInvalidState
	}
	if EffectiveRunStatus(state.Status) != RunStatusRunning {
		return ErrRunNotRunning
	}
	if state.FailFastTriggered {
		return ErrFailFastTriggered
	}
	rec, exists := state.Nodes[addr]
	if !exists {
		return ErrInvalidNode
	}
	if rec.Status == NodeStatusBlocked {
		return ErrNodeBlocked
	}
	if rec.Status != "" && rec.Status != NodeStatusPending {
		return ErrInvalidNodeState
	}
	if upstreamFailedOrBlocked(*state, rec) {
		return ErrNodeBlocked
	}
	if !allUpstreamsSucceeded(*state, rec) {
		return ErrNodeNotReady
	}
	rec.Status = NodeStatusDispatched
	rec.Attempt++
	rec.AckPending = false
	rec.ResultUnknown = false
	state.Nodes[addr] = rec
	return nil
}

// TaskTerminal applies one generation- and attempt-fenced terminal callback.
func TaskTerminal(state *RunState, addr string, gen, attempt int, outcome string) error {
	if state == nil {
		return ErrInvalidState
	}
	rec, exists := state.Nodes[addr]
	if !exists {
		return ErrInvalidNode
	}
	if outcome != OutcomeSucceeded && outcome != OutcomeFailed {
		return ErrInvalidOutcome
	}
	if rec.Gen != gen || rec.Attempt != attempt {
		return ErrStaleCallback
	}
	if rec.Status != NodeStatusDispatched {
		return ErrInvalidNodeState
	}
	rec.Status = outcome
	rec.AckPending = true
	rec.ResultUnknown = false
	state.Nodes[addr] = rec
	if outcome == OutcomeFailed {
		if state.FailFast {
			state.FailFastTriggered = true
		} else {
			propagateLocalIsolation(state, addr)
		}
	}
	return nil
}

// AckNodeTerminal clears a node's pending terminal acknowledgement.
func AckNodeTerminal(state *RunState, addr string) error {
	if state == nil {
		return ErrInvalidState
	}
	rec, exists := state.Nodes[addr]
	if !exists {
		return ErrInvalidNode
	}
	if !rec.AckPending {
		return ErrNoPendingAck
	}
	rec.AckPending = false
	state.Nodes[addr] = rec
	return nil
}

// FinishRun seals a run once all nodes are settled and acknowledged.
func FinishRun(state *RunState) error {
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
		return ErrRunNotRunning
	}

	for _, rec := range state.Nodes {
		if rec.AckPending {
			return ErrAckPending
		}
	}

	failed := state.FailFastTriggered
	for addr, rec := range state.Nodes {
		if rec.Status == NodeStatusDispatched {
			return ErrDAGIncomplete
		}
		if state.FailFastTriggered {
			if rec.Status == NodeStatusFailed || rec.ResultUnknown {
				failed = true
			}
			continue
		}
		if state.ForEachTemplates[addr] && state.MaterializedForEach[addr] {
			continue
		}
		if !IsTerminalNodeStatus(rec.Status) {
			return ErrDAGIncomplete
		}
		if rec.Status == NodeStatusFailed || rec.ResultUnknown {
			failed = true
		}
	}
	if failed {
		state.Status = RunStatusFailed
		state.TerminalOutcome = OutcomeFailed
		return nil
	}
	state.Status = RunStatusSucceeded
	state.TerminalOutcome = OutcomeSucceeded
	return nil
}

func propagateLocalIsolation(state *RunState, root string) {
	for _, addr := range descendants(*state, []string{root}) {
		if addr == root {
			continue
		}
		rec := state.Nodes[addr]
		if rec.Status == "" || rec.Status == NodeStatusPending {
			rec.Status = NodeStatusBlocked
			state.Nodes[addr] = rec
		}
	}
}

func descendants(state RunState, roots []string) []string {
	downstream := make(map[string][]string, len(state.Nodes))
	for addr, rec := range state.Nodes {
		for _, upstream := range rec.UpstreamAddrs {
			downstream[upstream] = append(downstream[upstream], addr)
		}
	}
	seen := map[string]bool{}
	queue := append([]string(nil), roots...)
	for len(queue) > 0 {
		addr := queue[0]
		queue = queue[1:]
		if seen[addr] {
			continue
		}
		seen[addr] = true
		queue = append(queue, downstream[addr]...)
	}
	out := make([]string, 0, len(seen))
	for addr := range seen {
		out = append(out, addr)
	}
	sort.Strings(out)
	return out
}

// GetRunState returns a deep-copied read-only projection of the run.
func GetRunState(state RunState) RunSnapshot {
	nodes := make([]NodeRecord, 0, len(state.Nodes))
	for _, rec := range state.Nodes {
		rec.UpstreamAddrs = append([]string(nil), rec.UpstreamAddrs...)
		nodes = append(nodes, rec)
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].Addr < nodes[j].Addr })
	materialized := make(map[string]bool, len(state.MaterializedForEach))
	maps.Copy(materialized, state.MaterializedForEach)
	status := EffectiveRunStatus(state.Status)
	outcome := state.TerminalOutcome
	if outcome == "" {
		outcome = OutcomeNone
	}
	return RunSnapshot{
		RunID:               state.RunID,
		Status:              status,
		FailFast:            state.FailFast,
		FailFastTriggered:   state.FailFastTriggered,
		QueuedResume:        state.QueuedResume,
		TerminalOutcome:     outcome,
		Nodes:               nodes,
		MaterializedForEach: materialized,
		CreatedAtUnix:       state.CreatedAtUnix,
		UpdatedAtUnix:       state.UpdatedAtUnix,
	}
}
