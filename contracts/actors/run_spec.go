// Package actors holds the model-driven actor specifications consumed by
// tools/specgen. This file is the single source of truth for
// internal/actor/gen/run and verification/tla/generated/Run.
package actors

import "github.com/lonegunmanb/sofa/nib/actorspec"

//sofa:actor name=Run type=RunActor package=run domain_type=RunDomain
//tla:model_set Nodes = {n1, n2}
//tla:model_set Outcomes = {SUCCEEDED, FAILED}
//tla:model_set PauseModes = {COOPERATIVE, IMMEDIATE}
//tla:bound MaxGen = 1
//tla:bound MaxAttempt = 2

// RunCtrl is the finite control projection of one run actor.
type RunCtrl struct {
	RunStatus             string            `tla:"kind=Scalar, values={UNSET,RUNNING,PAUSING,PAUSED,SUCCEEDED,FAILED}, desc=Run lifecycle status" json:"run_status,omitempty"`
	FailFast              bool              `tla:"kind=Scalar, desc=Frozen fail-fast policy" json:"fail_fast,omitempty"`
	FailFastTriggered     bool              `tla:"kind=Scalar, desc=Run stopped dispatching after a node failure" json:"fail_fast_triggered,omitempty"`
	QueuedResume          bool              `tla:"kind=Scalar, desc=Resume queued while draining a cooperative pause" json:"queued_resume,omitempty"`
	TerminalOutcome       string            `tla:"kind=Scalar, values={NONE,SUCCEEDED,FAILED}, desc=Sticky terminal outcome witness" json:"terminal_outcome,omitempty"`
	NodeState             map[string]string `tla:"kind=Map, elem=Nodes, values={PENDING,DISPATCHED,SUCCEEDED,FAILED}, desc=Per-node lifecycle status" json:"node_state,omitempty"`
	NodeOpen              map[string]bool   `tla:"kind=Map, elem=Nodes, desc=Planned nodes still requiring settlement before FinishRun" json:"node_open,omitempty"`
	Upstream              map[string]string `tla:"kind=Map, elem=Nodes, values={NONE}, desc=Production DAG upstream adjacency for rerun and isolation cascades" json:"upstream,omitempty"`
	InFlight              map[string]bool   `tla:"kind=Map, elem=Nodes, desc=Nodes awaiting a terminal callback" json:"in_flight,omitempty"`
	Failed                map[string]bool   `tla:"kind=Map, elem=Nodes, desc=Nodes whose terminal outcome failed" json:"failed,omitempty"`
	Gen                   map[string]int    `tla:"kind=Map, elem=Nodes, desc=Per-node rerun generation" json:"gen,omitempty"`
	Attempt               map[string]int    `tla:"kind=Map, elem=Nodes, desc=Per-node dispatch attempt" json:"attempt,omitempty"`
	AckPending            map[string]bool   `tla:"kind=Map, elem=Nodes, desc=Terminal callbacks awaiting acknowledgement" json:"ack_pending,omitempty"`
	StaleCallbackAccepted bool              `tla:"kind=Scalar, desc=Negative-control witness for stale callbacks" json:"stale_callback_accepted,omitempty"`
	IllegalDispatch       bool              `tla:"kind=Scalar, desc=Negative-control witness for illegal dispatch" json:"illegal_dispatch,omitempty"`
}

// NodeSpec is the immutable DAG planning input accepted by InitRun.
type NodeSpec struct {
	Addr           string
	UpstreamAddrs  []string
	ForEach        bool
	ArtifactPinned bool
}

// NodeRecord is the read-only per-node projection returned by GetRunState.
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

type SettlePauseAck struct {
	RunStatus    string
	QueuedResume bool
}

type ResumeRunRequest struct{}

type ResumeRunAck struct {
	RunStatus    string
	QueuedResume bool
}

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

// RunDomain is the pure decision surface of one run actor.
type RunDomain interface {
	actorspec.Domain
	InitRun(ctrl *RunCtrl, req InitRunRequest)
	DispatchNode(ctrl *RunCtrl, req NodeActionRequest)
	TaskTerminal(ctrl *RunCtrl, req TaskTerminalRequest)
	AckNodeTerminal(ctrl *RunCtrl, req NodeActionRequest)
	PauseRun(ctrl *RunCtrl, req PauseRunRequest)
	SettlePause(ctrl *RunCtrl, req SettlePauseRequest)
	ResumeRun(ctrl *RunCtrl, req ResumeRunRequest)
	RerunNode(ctrl *RunCtrl, req NodeActionRequest)
	FinishRun(ctrl *RunCtrl, req FinishRunRequest)
	GetRunState(ctrl *RunCtrl, req GetRunStateRequest) *GetRunStateResp
}

//sofa:rpc method=InitRun req=InitRunRequest resp=*InitRunAck
func OnInitRun(s *actorspec.Ctx, ctrl *RunCtrl, dom RunDomain, req InitRunRequest) *InitRunAck {
	s.Require(ctrl.RunStatus == "UNSET")
	ctrl.RunStatus = "RUNNING"
	ctrl.FailFast = req.FailFast
	for nodeID := range ctrl.NodeOpen {
		actorspec.MapSet(&ctrl.NodeOpen, nodeID, true)
	}
	_ = initUpstream(&ctrl.Upstream, req)
	dom.InitRun(ctrl, req)
	return actorspec.DomainResp[*InitRunAck]()
}

//sofa:rpc method=DispatchNode req=NodeActionRequest resp=*NodeActionAck
func OnDispatchNode(s *actorspec.Ctx, ctrl *RunCtrl, dom RunDomain, req NodeActionRequest) *NodeActionAck {
	s.Require(ctrl.RunStatus == "RUNNING" && !ctrl.FailFastTriggered)
	cur := actorspec.MapGet(ctrl.NodeState, req.NodeID)
	s.Require(cur == "" || cur == "PENDING")
	if ctrl.RunStatus != "RUNNING" || ctrl.FailFastTriggered {
		ctrl.IllegalDispatch = true
	}
	actorspec.MapSet(&ctrl.NodeState, req.NodeID, "DISPATCHED")
	actorspec.MapSet(&ctrl.InFlight, req.NodeID, true)
	actorspec.MapSet(&ctrl.Attempt, req.NodeID, actorspec.MapGet(ctrl.Attempt, req.NodeID)+1)
	actorspec.MapSet(&ctrl.AckPending, req.NodeID, false)
	dom.DispatchNode(ctrl, req)
	return actorspec.DomainResp[*NodeActionAck]()
}

//sofa:rpc method=TaskTerminal req=TaskTerminalRequest resp=*TaskTerminalAck
func OnTaskTerminal(s *actorspec.Ctx, ctrl *RunCtrl, dom RunDomain, req TaskTerminalRequest) *TaskTerminalAck {
	s.Require(actorspec.MapGet(ctrl.NodeState, req.NodeID) == "DISPATCHED")
	s.Require(req.Gen == actorspec.MapGet(ctrl.Gen, req.NodeID) && req.Attempt == actorspec.MapGet(ctrl.Attempt, req.NodeID))
	if req.Gen != actorspec.MapGet(ctrl.Gen, req.NodeID) || req.Attempt != actorspec.MapGet(ctrl.Attempt, req.NodeID) {
		ctrl.StaleCallbackAccepted = true
	}
	actorspec.MapSet(&ctrl.NodeState, req.NodeID, req.Outcome)
	for nodeID := range ctrl.NodeOpen {
		if nodeID == req.NodeID {
			actorspec.MapSet(&ctrl.NodeOpen, nodeID, false)
		}
	}
	actorspec.MapSet(&ctrl.InFlight, req.NodeID, false)
	actorspec.MapSet(&ctrl.AckPending, req.NodeID, true)
	actorspec.MapSet(&ctrl.Failed, req.NodeID, req.Outcome == "FAILED")
	if req.Outcome == "FAILED" && ctrl.FailFast {
		ctrl.FailFastTriggered = true
	}
	dom.TaskTerminal(ctrl, req)
	return actorspec.DomainResp[*TaskTerminalAck]()
}

//sofa:rpc method=AckNodeTerminal req=NodeActionRequest resp=*NodeActionAck
func OnAckNodeTerminal(s *actorspec.Ctx, ctrl *RunCtrl, dom RunDomain, req NodeActionRequest) *NodeActionAck {
	s.Require(actorspec.MapGet(ctrl.AckPending, req.NodeID))
	actorspec.MapSet(&ctrl.AckPending, req.NodeID, false)
	dom.AckNodeTerminal(ctrl, req)
	return actorspec.DomainResp[*NodeActionAck]()
}

//sofa:rpc method=PauseRun req=PauseRunRequest resp=*PauseRunAck
func OnPauseRun(s *actorspec.Ctx, ctrl *RunCtrl, dom RunDomain, req PauseRunRequest) *PauseRunAck {
	s.Require(ctrl.RunStatus == "RUNNING")
	if req.PauseMode == "IMMEDIATE" || actorspec.MapTrueCount(ctrl.InFlight) == 0 {
		ctrl.RunStatus = "PAUSED"
	} else {
		ctrl.RunStatus = "PAUSING"
	}
	dom.PauseRun(ctrl, req)
	return actorspec.DomainResp[*PauseRunAck]()
}

//sofa:rpc method=SettlePause req=SettlePauseRequest resp=*SettlePauseAck
func OnSettlePause(s *actorspec.Ctx, ctrl *RunCtrl, dom RunDomain, req SettlePauseRequest) *SettlePauseAck {
	s.Require(ctrl.RunStatus == "PAUSING")
	s.Require(actorspec.MapTrueCount(ctrl.InFlight) == 0)
	if ctrl.QueuedResume {
		ctrl.RunStatus = "RUNNING"
		ctrl.QueuedResume = false
	} else {
		ctrl.RunStatus = "PAUSED"
	}
	dom.SettlePause(ctrl, req)
	return actorspec.DomainResp[*SettlePauseAck]()
}

//sofa:rpc method=ResumeRun req=ResumeRunRequest resp=*ResumeRunAck
func OnResumeRun(s *actorspec.Ctx, ctrl *RunCtrl, dom RunDomain, req ResumeRunRequest) *ResumeRunAck {
	s.Require(ctrl.RunStatus == "PAUSED" || ctrl.RunStatus == "PAUSING")
	if ctrl.RunStatus == "PAUSED" {
		ctrl.RunStatus = "RUNNING"
	} else {
		ctrl.QueuedResume = true
	}
	dom.ResumeRun(ctrl, req)
	return actorspec.DomainResp[*ResumeRunAck]()
}

//sofa:rpc method=RerunNode req=NodeActionRequest resp=*NodeActionAck
func OnRerunNode(s *actorspec.Ctx, ctrl *RunCtrl, dom RunDomain, req NodeActionRequest) *NodeActionAck {
	s.Require((ctrl.RunStatus == "RUNNING" || ctrl.RunStatus == "PAUSED") && !ctrl.FailFastTriggered)
	cur := actorspec.MapGet(ctrl.NodeState, req.NodeID)
	s.Require((cur == "SUCCEEDED" || cur == "FAILED") && !actorspec.MapGet(ctrl.AckPending, req.NodeID))
	actorspec.MapSet(&ctrl.Gen, req.NodeID, actorspec.MapGet(ctrl.Gen, req.NodeID)+1)
	actorspec.MapSet(&ctrl.Attempt, req.NodeID, 0)
	actorspec.MapSet(&ctrl.NodeState, req.NodeID, "PENDING")
	actorspec.MapSet(&ctrl.Failed, req.NodeID, false)
	for nodeID := range ctrl.NodeOpen {
		if nodeID == req.NodeID {
			actorspec.MapSet(&ctrl.NodeOpen, nodeID, true)
		}
	}
	_ = cascadeRerun(&ctrl.NodeState, &ctrl.Gen, &ctrl.Attempt, &ctrl.Failed, &ctrl.AckPending, &ctrl.InFlight, &ctrl.Upstream, req.NodeID)
	dom.RerunNode(ctrl, req)
	return actorspec.DomainResp[*NodeActionAck]()
}

//sofa:rpc method=FinishRun req=FinishRunRequest resp=*FinishRunAck
func OnFinishRun(s *actorspec.Ctx, ctrl *RunCtrl, dom RunDomain, req FinishRunRequest) *FinishRunAck {
	s.Require(ctrl.RunStatus == "RUNNING" && actorspec.MapTrueCount(ctrl.InFlight) == 0 && actorspec.MapTrueCount(ctrl.AckPending) == 0 && (ctrl.FailFastTriggered || actorspec.MapTrueCount(ctrl.NodeOpen) == 0))
	dom.FinishRun(ctrl, req)
	if ctrl.FailFastTriggered || actorspec.MapTrueCount(ctrl.Failed) > 0 {
		ctrl.RunStatus = "FAILED"
		ctrl.TerminalOutcome = "FAILED"
	} else {
		ctrl.RunStatus = "SUCCEEDED"
		ctrl.TerminalOutcome = "SUCCEEDED"
	}
	return actorspec.DomainResp[*FinishRunAck]()
}

//sofa:rpc method=GetRunState readonly=true req=GetRunStateRequest resp=*GetRunStateResp
func OnGetRunState(s *actorspec.Ctx, ctrl *RunCtrl, dom RunDomain, req GetRunStateRequest) *GetRunStateResp {
	return dom.GetRunState(ctrl, req)
}

// Inv_TerminalRunImmutable asserts a sticky terminal outcome matches the run status.
func Inv_TerminalRunImmutable(ctrl *RunCtrl) bool {
	return actorspec.Implies(ctrl.TerminalOutcome != "" && ctrl.TerminalOutcome != "NONE", ctrl.RunStatus == ctrl.TerminalOutcome)
}

// Inv_TerminalRunNoPendingAck asserts a terminal run has no pending terminal acknowledgements.
func Inv_TerminalRunNoPendingAck(ctrl *RunCtrl) bool {
	return actorspec.Implies(ctrl.RunStatus == "SUCCEEDED" || ctrl.RunStatus == "FAILED", actorspec.MapForAll(ctrl.AckPending, func(n string, p bool) bool { return !p }))
}

// Inv_AckPendingOnlyOnTerminalNode asserts only terminal nodes await acknowledgement.
func Inv_AckPendingOnlyOnTerminalNode(ctrl *RunCtrl) bool {
	return actorspec.MapForAll(ctrl.AckPending, func(n string, p bool) bool {
		return actorspec.Implies(p, actorspec.MapGet(ctrl.NodeState, n) == "SUCCEEDED" || actorspec.MapGet(ctrl.NodeState, n) == "FAILED")
	})
}

// Inv_NoStaleCallbackAccepted asserts no stale callback was accepted.
func Inv_NoStaleCallbackAccepted(ctrl *RunCtrl) bool {
	return !ctrl.StaleCallbackAccepted
}

// Inv_NoIllegalDispatch asserts no node was dispatched while paused or fail-fast tripped.
func Inv_NoIllegalDispatch(ctrl *RunCtrl) bool {
	return !ctrl.IllegalDispatch
}

// initUpstream is a generator-only hook implemented by the generated package.
func initUpstream(_ *map[string]string, _ InitRunRequest) bool { return true }

// cascadeRerun is a generator-only hook implemented by the generated package.
func cascadeRerun(
	_ *map[string]string,
	_ *map[string]int,
	_ *map[string]int,
	_ *map[string]bool,
	_ *map[string]bool,
	_ *map[string]bool,
	_ *map[string]string,
	_ string,
) bool {
	return true
}
