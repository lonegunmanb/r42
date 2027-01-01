// Package domain implements the deterministic RunActor state core without
// persistence, transport, or runtime dependencies.
package domain

import (
	"errors"
	"maps"
)

const (
	// RunStatusUnset is the initial state before InitRun freezes the run.
	RunStatusUnset = "UNSET"
	// RunStatusRunning means new nodes may be dispatched.
	RunStatusRunning = "RUNNING"
	// RunStatusPausing waits for in-flight nodes to drain.
	RunStatusPausing = "PAUSING"
	// RunStatusPaused blocks new dispatches until resumed.
	RunStatusPaused = "PAUSED"
	// RunStatusSucceeded is a terminal successful run.
	RunStatusSucceeded = "SUCCEEDED"
	// RunStatusFailed is a terminal failed run.
	RunStatusFailed = "FAILED"

	// NodeStatusPending is a planned node that has not been dispatched.
	NodeStatusPending = "PENDING"
	// NodeStatusDispatched is an in-flight node awaiting a terminal callback.
	NodeStatusDispatched = "DISPATCHED"
	// NodeStatusSucceeded is a node with an accepted successful terminal callback.
	NodeStatusSucceeded = "SUCCEEDED"
	// NodeStatusFailed is a node with an accepted failed terminal callback.
	NodeStatusFailed = "FAILED"
	// NodeStatusBlocked is a node isolated because an upstream failed or was lost.
	NodeStatusBlocked = "BLOCKED"
	// NodeStatusResultUnknown is a node whose terminal callback exceeded the 7-day boundary.
	NodeStatusResultUnknown = "RESULT_UNKNOWN"

	// OutcomeNone is the non-terminal outcome witness.
	OutcomeNone = "NONE"
	// OutcomeSucceeded is a successful terminal callback outcome.
	OutcomeSucceeded = "SUCCEEDED"
	// OutcomeFailed is a failed terminal callback outcome.
	OutcomeFailed = "FAILED"

	// PauseModeCooperative drains in-flight nodes before pausing.
	PauseModeCooperative = "COOPERATIVE"
	// PauseModeImmediate pauses without waiting for in-flight nodes.
	PauseModeImmediate = "IMMEDIATE"

	// ResultUnknownHours is the 7-day terminal callback timeout boundary.
	ResultUnknownHours int64 = 168
)

var (
	// ErrInvalidState reports a nil domain state pointer.
	ErrInvalidState = errors.New("run: invalid state")
	// ErrRunNotInitialized rejects operations before InitRun.
	ErrRunNotInitialized = errors.New("run: run not initialized")
	// ErrRunAlreadyInitialized rejects a second InitRun.
	ErrRunAlreadyInitialized = errors.New("run: run already initialized")
	// ErrInvalidNode rejects operations for an unknown node address.
	ErrInvalidNode = errors.New("run: unknown node")
	// ErrInvalidNodeState rejects a transition from the node's current status.
	ErrInvalidNodeState = errors.New("run: invalid node state")
	// ErrNodeBlocked rejects dispatch of a locally isolated node.
	ErrNodeBlocked = errors.New("run: node blocked by upstream failure")
	// ErrNodeNotReady rejects dispatch before all upstream nodes succeeded.
	ErrNodeNotReady = errors.New("run: node not ready")
	// ErrStaleCallback rejects callbacks whose generation or attempt is fenced.
	ErrStaleCallback = errors.New("run: stale callback")
	// ErrInvalidOutcome rejects an outcome outside SUCCEEDED/FAILED.
	ErrInvalidOutcome = errors.New("run: invalid terminal outcome")
	// ErrAckPending rejects completion while a terminal acknowledgement is pending.
	ErrAckPending = errors.New("run: terminal acknowledgement pending")
	// ErrNoPendingAck rejects an acknowledgement with nothing pending.
	ErrNoPendingAck = errors.New("run: no pending terminal acknowledgement")
	// ErrDAGIncomplete rejects completion while planned nodes remain unfinished.
	ErrDAGIncomplete = errors.New("run: dag incomplete")
	// ErrRunTerminal rejects mutations after the run reached a terminal status.
	ErrRunTerminal = errors.New("run: run is terminal")
	// ErrRunNotRunning rejects dispatch or completion outside RUNNING.
	ErrRunNotRunning = errors.New("run: run is not running")
	// ErrDAGCycle rejects cyclic DAG declarations.
	ErrDAGCycle = errors.New("run: dag cycle detected")
	// ErrFailFastTriggered rejects new work after fail-fast tripped.
	ErrFailFastTriggered = errors.New("run: fail-fast triggered")
	// ErrInvalidPauseMode rejects pause modes outside COOPERATIVE/IMMEDIATE.
	ErrInvalidPauseMode = errors.New("run: invalid pause mode")
	// ErrInvalidPauseTransition rejects pause/resume outside valid statuses.
	ErrInvalidPauseTransition = errors.New("run: invalid pause transition")
	// ErrInFlight rejects settling a pause while nodes remain dispatched.
	ErrInFlight = errors.New("run: nodes still in flight")
	// ErrRerunNotAllowed rejects rerun outside the allowed status/terminal set.
	ErrRerunNotAllowed = errors.New("run: rerun not allowed")
	// ErrForEachAlreadyMaterialized rejects duplicate for_each expansion.
	ErrForEachAlreadyMaterialized = errors.New("run: for_each already materialized")
	// ErrInvalidForEach rejects an invalid for_each expansion request.
	ErrInvalidForEach = errors.New("run: invalid for_each materialization")
	// ErrResultUnknownTooEarly rejects marking a node unknown before 7 days.
	ErrResultUnknownTooEarly = errors.New("run: result unknown threshold not reached")
)

// NodeSpec is the immutable DAG planning input accepted by InitRun.
type NodeSpec struct {
	Addr           string
	UpstreamAddrs  []string
	ForEach        bool
	ArtifactPinned bool
}

// InitRunRequest initializes one run and its planned DAG.
type InitRunRequest struct {
	RunID         string
	FailFast      bool
	Nodes         []NodeSpec
	CreatedAtUnix int64
}

// NodeRecord is the persisted per-node execution state.
type NodeRecord struct {
	Addr           string
	Status         string
	Gen            int
	Attempt        int
	AckPending     bool
	ArtifactPinned bool
	ResultUnknown  bool
	UpstreamAddrs  []string
}

// DivergeArtifactRef pins one non-rerun upstream artifact reference.
type DivergeArtifactRef struct {
	Addr        string
	ArtifactRef string
	Gen         int
	Attempt     int
}

// DivergeClonePlan is the pure planning output for a diverge clone.
type DivergeClonePlan struct {
	SourceRunID             string
	OverrideTargets         []string
	RerunNodes              []string
	RerunSubgraph           []string
	PinnedUpstreamArtifacts map[string]DivergeArtifactRef
}

// RunSnapshot is the read-only projection returned by GetRunState.
type RunSnapshot struct {
	RunID               string
	Status              string
	FailFast            bool
	FailFastTriggered   bool
	QueuedResume        bool
	TerminalOutcome     string
	Nodes               []NodeRecord
	MaterializedForEach map[string]bool
	CreatedAtUnix       int64
	UpdatedAtUnix       int64
}

// RunState is the complete persisted domain state of one RunActor.
type RunState struct {
	RunID               string
	Status              string
	FailFast            bool
	FailFastTriggered   bool
	QueuedResume        bool
	TerminalOutcome     string
	Nodes               map[string]NodeRecord
	MaterializedForEach map[string]bool
	ForEachTemplates    map[string]bool
	CreatedAtUnix       int64
	UpdatedAtUnix       int64
}

// State is an alias for RunState used by generated actor wiring.
type State = RunState

// NewState returns an initialized, unstarted run state.
func NewState() RunState {
	return RunState{
		Status:              RunStatusUnset,
		TerminalOutcome:     OutcomeNone,
		Nodes:               map[string]NodeRecord{},
		MaterializedForEach: map[string]bool{},
		ForEachTemplates:    map[string]bool{},
	}
}

// Clone returns a deep copy so one turn can never alias a previous snapshot.
func (in RunState) Clone() RunState {
	out := in
	out.Nodes = make(map[string]NodeRecord, len(in.Nodes))
	for addr, rec := range in.Nodes {
		rec.UpstreamAddrs = append([]string(nil), rec.UpstreamAddrs...)
		out.Nodes[addr] = rec
	}
	out.MaterializedForEach = maps.Clone(in.MaterializedForEach)
	if out.MaterializedForEach == nil {
		out.MaterializedForEach = map[string]bool{}
	}
	out.ForEachTemplates = maps.Clone(in.ForEachTemplates)
	if out.ForEachTemplates == nil {
		out.ForEachTemplates = map[string]bool{}
	}
	return out
}

func ensureMaps(state *RunState) {
	if state.Nodes == nil {
		state.Nodes = map[string]NodeRecord{}
	}
	if state.MaterializedForEach == nil {
		state.MaterializedForEach = map[string]bool{}
	}
	if state.ForEachTemplates == nil {
		state.ForEachTemplates = map[string]bool{}
	}
}

// EffectiveRunStatus folds the Go zero value into UNSET.
func EffectiveRunStatus(status string) string {
	if status == "" {
		return RunStatusUnset
	}
	return status
}

// IsRunTerminalStatus reports whether a run status is terminal.
func IsRunTerminalStatus(status string) bool {
	return status == RunStatusSucceeded || status == RunStatusFailed
}

// IsTerminalNodeStatus reports whether a node status settles its DAG position.
func IsTerminalNodeStatus(status string) bool {
	return status == NodeStatusSucceeded || status == NodeStatusFailed || status == NodeStatusBlocked || status == NodeStatusResultUnknown
}
