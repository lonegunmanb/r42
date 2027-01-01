// Package run hosts the generated RunActor and the thin pure adapter that
// delegates state transitions to internal/actor/run/domain.
package run

import (
	"encoding/json"
	"slices"

	"github.com/lonegunmanb/r42/internal/actor/run/domain"
)

// RunDomain is the persisted domain state of one run actor.
type RunDomain = domain.RunState

// NodeSpec is the immutable DAG planning input accepted by InitRun.
type NodeSpec = domain.NodeSpec

// NodeRecord is the read-only per-node projection returned by GetRunState.
type NodeRecord = domain.NodeRecord

type InitRunRequest struct {
	RunID         string
	FailFast      bool
	Nodes         []NodeSpec
	CreatedAtUnix int64
}

type InitRunAck struct {
	Applied  bool
	RunID    string
	FailFast bool
}

type NodeActionRequest struct {
	NodeID string
}

type NodeActionAck struct {
	Applied   bool
	NodeID    string
	RunStatus string
	Gen       int
	Attempt   int
}

type TaskTerminalRequest struct {
	NodeID  string
	Gen     int
	Attempt int
	Outcome string
}

type TaskTerminalAck struct {
	Accepted bool
	NodeID   string
	Outcome  string
}

type PauseRunRequest struct {
	PauseMode string
}

type PauseRunAck struct {
	RunStatus    string
	QueuedResume bool
}

type SettlePauseRequest struct{}

// SettlePauseAck shares the pause acknowledgement projection.
type SettlePauseAck = PauseRunAck

type ResumeRunRequest struct{}

// ResumeRunAck shares the pause acknowledgement projection.
type ResumeRunAck = PauseRunAck

type FinishRunRequest struct{}

type FinishRunAck struct {
	RunStatus       string
	TerminalOutcome string
}

type GetRunStateRequest struct{}

type GetRunStateResp struct {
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

// runLogic is a stateless value-receiver adapter guarded by hookspurity HP005.
type runLogic struct{}

// newRunLogic returns the pure production logic adapter.
func newRunLogic() runLogic {
	return NewRunLogic()
}

// NewRunLogic returns the pure production logic adapter for cross-package tests.
func NewRunLogic() runLogic {
	return runLogic{}
}

// IsActorDomainLogic marks the type as generated-actor domain logic.
func (runLogic) IsActorDomainLogic() {}

// InitRun delegates one-shot DAG initialization to the domain.
func (runLogic) InitRun(_ RunCtrl, dom RunDomain, req InitRunRequest) (RunDomain, *InitRunAck, error) {
	work := dom.Clone()
	if err := domain.InitRun(&work, domain.InitRunRequest{
		RunID:         req.RunID,
		FailFast:      req.FailFast,
		Nodes:         req.Nodes,
		CreatedAtUnix: req.CreatedAtUnix,
	}); err != nil {
		return dom, &InitRunAck{}, err
	}
	return work, &InitRunAck{Applied: true, RunID: work.RunID, FailFast: work.FailFast}, nil
}

// DispatchNode delegates readiness-gated node dispatch to the domain.
func (runLogic) DispatchNode(_ RunCtrl, dom RunDomain, req NodeActionRequest) (RunDomain, *NodeActionAck, error) {
	work := dom.Clone()
	if err := domain.DispatchNode(&work, req.NodeID); err != nil {
		return dom, &NodeActionAck{}, err
	}
	rec := work.Nodes[req.NodeID]
	return work, &NodeActionAck{Applied: true, NodeID: req.NodeID, RunStatus: work.Status, Gen: rec.Gen, Attempt: rec.Attempt}, nil
}

// TaskTerminal delegates the generation- and attempt-fenced terminal callback.
func (runLogic) TaskTerminal(_ RunCtrl, dom RunDomain, req TaskTerminalRequest) (RunDomain, *TaskTerminalAck, error) {
	work := dom.Clone()
	if err := domain.TaskTerminal(&work, req.NodeID, req.Gen, req.Attempt, req.Outcome); err != nil {
		return dom, &TaskTerminalAck{}, err
	}
	return work, &TaskTerminalAck{Accepted: true, NodeID: req.NodeID, Outcome: req.Outcome}, nil
}

// AckNodeTerminal delegates terminal callback acknowledgement.
func (runLogic) AckNodeTerminal(_ RunCtrl, dom RunDomain, req NodeActionRequest) (RunDomain, *NodeActionAck, error) {
	work := dom.Clone()
	if err := domain.AckNodeTerminal(&work, req.NodeID); err != nil {
		return dom, &NodeActionAck{}, err
	}
	return work, &NodeActionAck{Applied: true, NodeID: req.NodeID, RunStatus: work.Status}, nil
}

// PauseRun delegates cooperative or immediate pause to the domain.
func (runLogic) PauseRun(_ RunCtrl, dom RunDomain, req PauseRunRequest) (RunDomain, *PauseRunAck, error) {
	work := dom.Clone()
	if err := domain.PauseRun(&work, req.PauseMode); err != nil {
		return dom, &PauseRunAck{}, err
	}
	return work, &PauseRunAck{RunStatus: work.Status, QueuedResume: work.QueuedResume}, nil
}

// SettlePause delegates cooperative pause settlement to the domain.
func (runLogic) SettlePause(_ RunCtrl, dom RunDomain, _ SettlePauseRequest) (RunDomain, *SettlePauseAck, error) {
	work := dom.Clone()
	if err := domain.SettlePause(&work); err != nil {
		return dom, &SettlePauseAck{}, err
	}
	return work, &SettlePauseAck{RunStatus: work.Status, QueuedResume: work.QueuedResume}, nil
}

// ResumeRun delegates pause resume or queued resume to the domain.
func (runLogic) ResumeRun(_ RunCtrl, dom RunDomain, _ ResumeRunRequest) (RunDomain, *ResumeRunAck, error) {
	work := dom.Clone()
	if err := domain.ResumeRun(&work); err != nil {
		return dom, &ResumeRunAck{}, err
	}
	return work, &ResumeRunAck{RunStatus: work.Status, QueuedResume: work.QueuedResume}, nil
}

// RerunNode delegates transitive rerun invalidation to the domain.
func (runLogic) RerunNode(_ RunCtrl, dom RunDomain, req NodeActionRequest) (RunDomain, *NodeActionAck, error) {
	work := dom.Clone()
	if err := domain.RerunNode(&work, req.NodeID); err != nil {
		return dom, &NodeActionAck{}, err
	}
	rec := work.Nodes[req.NodeID]
	return work, &NodeActionAck{Applied: true, NodeID: req.NodeID, RunStatus: work.Status, Gen: rec.Gen, Attempt: rec.Attempt}, nil
}

// FinishRun delegates complete-DAG sealing to the domain.
func (runLogic) FinishRun(_ RunCtrl, dom RunDomain, _ FinishRunRequest) (RunDomain, *FinishRunAck, error) {
	work := dom.Clone()
	if err := domain.FinishRun(&work); err != nil {
		return dom, &FinishRunAck{}, err
	}
	return work, &FinishRunAck{RunStatus: work.Status, TerminalOutcome: work.TerminalOutcome}, nil
}

// QueryGetRunState returns the deterministic read-only run projection.
func (runLogic) QueryGetRunState(_ RunCtrl, dom RunDomain, _ GetRunStateRequest) (*GetRunStateResp, error) {
	snapshot := domain.GetRunState(dom)
	return &GetRunStateResp{
		RunID:               snapshot.RunID,
		Status:              snapshot.Status,
		FailFast:            snapshot.FailFast,
		FailFastTriggered:   snapshot.FailFastTriggered,
		QueuedResume:        snapshot.QueuedResume,
		TerminalOutcome:     snapshot.TerminalOutcome,
		Nodes:               snapshot.Nodes,
		MaterializedForEach: snapshot.MaterializedForEach,
		CreatedAtUnix:       snapshot.CreatedAtUnix,
		UpdatedAtUnix:       snapshot.UpdatedAtUnix,
	}, nil
}

func initUpstream(upstream *map[string]string, req InitRunRequest) bool {
	if *upstream == nil {
		*upstream = map[string]string{}
	}
	for _, spec := range req.Nodes {
		encoded, err := json.Marshal(spec.UpstreamAddrs)
		if err != nil {
			encoded = []byte("[]")
		}
		(*upstream)[spec.Addr] = string(encoded)
	}
	return true
}

func cascadeRerun(nodeState *map[string]string, gen, attempt *map[string]int, failed, ackPending, inFlight *map[string]bool, upstream *map[string]string, root string) bool {
	if *nodeState == nil {
		*nodeState = map[string]string{}
	}
	if *gen == nil {
		*gen = map[string]int{}
	}
	if *attempt == nil {
		*attempt = map[string]int{}
	}
	if *failed == nil {
		*failed = map[string]bool{}
	}
	if *ackPending == nil {
		*ackPending = map[string]bool{}
	}
	if *inFlight == nil {
		*inFlight = map[string]bool{}
	}
	for _, descendant := range transitiveDescendants(*upstream, root) {
		(*nodeState)[descendant] = "PENDING"
		(*gen)[descendant]++
		(*attempt)[descendant] = 0
		(*failed)[descendant] = false
		(*ackPending)[descendant] = false
		(*inFlight)[descendant] = false
	}
	return true
}

func transitiveDescendants(upstream map[string]string, root string) []string {
	children := make(map[string][]string, len(upstream))
	for addr, encoded := range upstream {
		var parents []string
		if err := json.Unmarshal([]byte(encoded), &parents); err != nil {
			continue
		}
		for _, parent := range parents {
			children[parent] = append(children[parent], addr)
		}
	}
	seen := map[string]bool{root: true}
	queue := []string{root}
	for len(queue) > 0 {
		addr := queue[0]
		queue = queue[1:]
		for _, child := range children[addr] {
			if seen[child] {
				continue
			}
			seen[child] = true
			queue = append(queue, child)
		}
	}
	out := make([]string, 0, len(seen)-1)
	for addr := range seen {
		if addr != root {
			out = append(out, addr)
		}
	}
	slices.Sort(out)
	return out
}
