// Package actors holds the model-driven actor specifications consumed by
// tools/specgen. This file is the single source of truth for
// internal/actor/gen/operator and verification/tla/generated/Operator.
package actors

import "github.com/lonegunmanb/sofa/nib/actorspec"

//sofa:actor name=Operator type=OperatorActor package=operator domain_type=OperatorDomain
//tla:model_set Runs = {r1, r2}
//tla:model_set RunStates = {RUNNING, PAUSED, SUCCEEDED, FAILED}
//tla:bound MaxGlobalEpoch = 3
//tla:bound MaxIndexRev = 3
//tla:bound MaxIntentEpoch = 3
//tla:bound MaxRev = 3
//tla:bound MaxEpoch = 3

// OperatorCtrl is the finite control projection of the global operator actor.
type OperatorCtrl struct {
	GlobalMode         string            `tla:"kind=Scalar, values={NONE,PAUSED,ESTOP}, desc=Global control mode" json:"global_mode,omitempty"`
	GlobalEpoch        int               `tla:"kind=Scalar, desc=Monotonic global control epoch" json:"global_epoch,omitempty"`
	RunIndex           map[string]string `tla:"kind=Map, elem=Runs, values={NONE,QUEUED,RUNNING,PAUSED,SUCCEEDED,FAILED}, desc=Run catalog status" json:"run_index,omitempty"`
	IndexRev           map[string]int    `tla:"kind=Map, elem=Runs, desc=Monotonic run status revision" json:"index_rev,omitempty"`
	PendingIntent      map[string]string `tla:"kind=Map, elem=Runs, values={NONE,PAUSE,ESTOP,RESUME}, desc=Pending per-run control intent" json:"pending_intent,omitempty"`
	IntentEpoch        map[string]int    `tla:"kind=Map, elem=Runs, desc=Epoch of the pending control intent" json:"intent_epoch,omitempty"`
	TerminalOutcome    map[string]string `tla:"kind=Map, elem=Runs, values={NONE,SUCCEEDED,FAILED}, desc=Sticky terminal outcome witness" json:"terminal_outcome,omitempty"`
	AdmissionUnderLock bool              `tla:"kind=Scalar, desc=Negative-control witness for admission under lock" json:"admission_under_lock,omitempty"`
}

type AdmitRunRequest struct {
	RunID         string
	CreatedAtUnix int64
	UpdatedAtUnix int64
}

type AdmitRunAck struct {
	Admitted bool
	RunID    string
	IndexRev int
}

type GlobalModeRequest struct{}

type GlobalModeAck struct {
	GlobalMode  string
	GlobalEpoch int
}

type ReconcileRunIntentRequest struct {
	RunID string
}

type ReconcileRunIntentAck struct {
	RunID string
}

type ReportRunStatusRequest struct {
	RunID         string
	RunState      string
	Rev           int
	UpdatedAtUnix int64
}

type ReportRunStatusAck struct {
	RunID    string
	RunState string
	IndexRev int
}

type AckRunIntentRequest struct {
	RunID string
	Epoch int
}

type AckRunIntentAck struct {
	RunID   string
	Cleared bool
}

type ListRunsRequest struct{}

type RunCatalogEntry struct {
	RunID         string
	Status        string
	IndexRev      int
	CreatedAtUnix int64
	UpdatedAtUnix int64
}

type ListRunsResp struct {
	Runs []RunCatalogEntry
}

type GetGlobalStateRequest struct{}

type GetGlobalStateResp struct {
	GlobalMode    string
	GlobalEpoch   int
	RunIndex      map[string]string
	IndexRev      map[string]int
	PendingIntent map[string]string
	IntentEpoch   map[string]int
	Runs          []RunCatalogEntry
}

// OperatorDomain is the pure decision surface of the global operator actor.
type OperatorDomain interface {
	actorspec.Domain
	AdmitRun(req AdmitRunRequest)
	TriggerGlobalPause(req GlobalModeRequest)
	TriggerGlobalEStop(req GlobalModeRequest)
	TriggerGlobalResume(req GlobalModeRequest)
	ReconcileRunIntent(req ReconcileRunIntentRequest)
	ReportRunStatus(req ReportRunStatusRequest)
	AckRunIntent(req AckRunIntentRequest)
	ListRuns(ctrl *OperatorCtrl, req ListRunsRequest) *ListRunsResp
	GetGlobalState(ctrl *OperatorCtrl, req GetGlobalStateRequest) *GetGlobalStateResp
}

//sofa:rpc method=AdmitRun req=AdmitRunRequest resp=*AdmitRunAck
func OnAdmitRun(s *actorspec.Ctx, ctrl *OperatorCtrl, dom OperatorDomain, req AdmitRunRequest) *AdmitRunAck {
	s.Require(ctrl.GlobalMode == "NONE")
	s.Require(actorspec.MapGet(ctrl.IndexRev, req.RunID) == 0)
	if ctrl.GlobalMode != "NONE" {
		ctrl.AdmissionUnderLock = true
	}
	dom.AdmitRun(req)
	actorspec.MapSet(&ctrl.RunIndex, req.RunID, "QUEUED")
	actorspec.MapSet(&ctrl.IndexRev, req.RunID, 1)
	return actorspec.DomainResp[*AdmitRunAck]()
}

//sofa:rpc method=TriggerGlobalPause req=GlobalModeRequest resp=*GlobalModeAck
func OnTriggerGlobalPause(s *actorspec.Ctx, ctrl *OperatorCtrl, dom OperatorDomain, req GlobalModeRequest) *GlobalModeAck {
	s.Require(ctrl.GlobalMode == "NONE")
	dom.TriggerGlobalPause(req)
	ctrl.GlobalMode = "PAUSED"
	ctrl.GlobalEpoch = ctrl.GlobalEpoch + 1 //nolint:gocritic // specgen requires explicit additive assignment.
	return actorspec.DomainResp[*GlobalModeAck]()
}

//sofa:rpc method=TriggerGlobalEStop req=GlobalModeRequest resp=*GlobalModeAck
func OnTriggerGlobalEStop(s *actorspec.Ctx, ctrl *OperatorCtrl, dom OperatorDomain, req GlobalModeRequest) *GlobalModeAck {
	s.Require(ctrl.GlobalMode != "ESTOP")
	dom.TriggerGlobalEStop(req)
	ctrl.GlobalMode = "ESTOP"
	ctrl.GlobalEpoch = ctrl.GlobalEpoch + 1 //nolint:gocritic // specgen requires explicit additive assignment.
	return actorspec.DomainResp[*GlobalModeAck]()
}

//sofa:rpc method=TriggerGlobalResume req=GlobalModeRequest resp=*GlobalModeAck
func OnTriggerGlobalResume(s *actorspec.Ctx, ctrl *OperatorCtrl, dom OperatorDomain, req GlobalModeRequest) *GlobalModeAck {
	s.Require(ctrl.GlobalMode != "NONE")
	dom.TriggerGlobalResume(req)
	ctrl.GlobalMode = "NONE"
	ctrl.GlobalEpoch = ctrl.GlobalEpoch + 1 //nolint:gocritic // specgen requires explicit additive assignment.
	return actorspec.DomainResp[*GlobalModeAck]()
}

//sofa:rpc method=ReconcileRunIntent req=ReconcileRunIntentRequest resp=*ReconcileRunIntentAck
func OnReconcileRunIntent(s *actorspec.Ctx, ctrl *OperatorCtrl, dom OperatorDomain, req ReconcileRunIntentRequest) *ReconcileRunIntentAck {
	s.Require(actorspec.MapGet(ctrl.IndexRev, req.RunID) >= 1)
	cur := actorspec.MapGet(ctrl.RunIndex, req.RunID)
	s.Require(cur != "SUCCEEDED" && cur != "FAILED")
	s.Require(actorspec.MapGet(ctrl.IntentEpoch, req.RunID) < ctrl.GlobalEpoch)
	dom.ReconcileRunIntent(req)
	actorspec.MapSet(&ctrl.IntentEpoch, req.RunID, ctrl.GlobalEpoch)
	if ctrl.GlobalMode == "PAUSED" { //nolint:gocritic,staticcheck // specgen lowers the global mode chain as ordered branches.
		actorspec.MapSet(&ctrl.PendingIntent, req.RunID, "PAUSE")
	} else if ctrl.GlobalMode == "ESTOP" {
		actorspec.MapSet(&ctrl.PendingIntent, req.RunID, "ESTOP")
	} else {
		actorspec.MapSet(&ctrl.PendingIntent, req.RunID, "RESUME")
	}
	return actorspec.DomainResp[*ReconcileRunIntentAck]()
}

//sofa:rpc method=ReportRunStatus req=ReportRunStatusRequest resp=*ReportRunStatusAck
func OnReportRunStatus(s *actorspec.Ctx, ctrl *OperatorCtrl, dom OperatorDomain, req ReportRunStatusRequest) *ReportRunStatusAck {
	s.Require(actorspec.MapGet(ctrl.IndexRev, req.RunID) >= 1)
	cur := actorspec.MapGet(ctrl.RunIndex, req.RunID)
	s.Require(cur != "SUCCEEDED" && cur != "FAILED")
	s.Require(req.Rev > actorspec.MapGet(ctrl.IndexRev, req.RunID))
	s.Require(req.RunState == "RUNNING" || req.RunState == "PAUSED" || req.RunState == "PAUSING" || req.RunState == "SUCCEEDED" || req.RunState == "FAILED")
	dom.ReportRunStatus(req)
	if req.RunState == "PAUSING" {
		actorspec.MapSet(&ctrl.RunIndex, req.RunID, "PAUSED")
	} else {
		actorspec.MapSet(&ctrl.RunIndex, req.RunID, req.RunState)
	}
	actorspec.MapSet(&ctrl.IndexRev, req.RunID, req.Rev)
	if req.RunState == "SUCCEEDED" || req.RunState == "FAILED" {
		actorspec.MapDelete(&ctrl.PendingIntent, req.RunID, "NONE")
		actorspec.MapSet(&ctrl.TerminalOutcome, req.RunID, req.RunState)
	}
	return actorspec.DomainResp[*ReportRunStatusAck]()
}

//sofa:rpc method=AckRunIntent req=AckRunIntentRequest resp=*AckRunIntentAck
func OnAckRunIntent(s *actorspec.Ctx, ctrl *OperatorCtrl, dom OperatorDomain, req AckRunIntentRequest) *AckRunIntentAck {
	curIntent := actorspec.MapGet(ctrl.PendingIntent, req.RunID)
	s.Require(curIntent != "" && curIntent != "NONE" && req.Epoch == actorspec.MapGet(ctrl.IntentEpoch, req.RunID))
	dom.AckRunIntent(req)
	actorspec.MapDelete(&ctrl.PendingIntent, req.RunID, "NONE")
	return actorspec.DomainResp[*AckRunIntentAck]()
}

//sofa:rpc method=ListRuns readonly=true req=ListRunsRequest resp=*ListRunsResp
func OnListRuns(s *actorspec.Ctx, ctrl *OperatorCtrl, dom OperatorDomain, req ListRunsRequest) *ListRunsResp {
	dom.ListRuns(ctrl, req)
	return actorspec.DomainResp[*ListRunsResp]()
}

//sofa:rpc method=GetGlobalState readonly=true req=GetGlobalStateRequest resp=*GetGlobalStateResp
func OnGetGlobalState(s *actorspec.Ctx, ctrl *OperatorCtrl, dom OperatorDomain, req GetGlobalStateRequest) *GetGlobalStateResp {
	dom.GetGlobalState(ctrl, req)
	return actorspec.DomainResp[*GetGlobalStateResp]()
}

// Inv_NoAdmissionUnderLock asserts no run is admitted while global mode is locked.
func Inv_NoAdmissionUnderLock(ctrl *OperatorCtrl) bool {
	return !ctrl.AdmissionUnderLock
}

// Inv_IntentEpochBoundedByGlobal asserts every intent epoch stays bounded by the global epoch.
func Inv_IntentEpochBoundedByGlobal(ctrl *OperatorCtrl) bool {
	return actorspec.MapForAll(ctrl.IntentEpoch, func(r string, ep int) bool { return ep <= ctrl.GlobalEpoch })
}

// Inv_TerminalRunNeverTargeted asserts terminal runs never carry a pending intent.
func Inv_TerminalRunNeverTargeted(ctrl *OperatorCtrl) bool {
	return actorspec.MapForAll(ctrl.RunIndex, func(r, st string) bool {
		return actorspec.Implies(st == "SUCCEEDED" || st == "FAILED", actorspec.MapGet(ctrl.PendingIntent, r) == "" || actorspec.MapGet(ctrl.PendingIntent, r) == "NONE")
	})
}

// Inv_TerminalOutcomeImmutable asserts a sticky terminal outcome matches the run index.
func Inv_TerminalOutcomeImmutable(ctrl *OperatorCtrl) bool {
	return actorspec.MapForAll(ctrl.TerminalOutcome, func(r, out string) bool {
		return actorspec.Implies(out != "" && out != "NONE", actorspec.MapGet(ctrl.RunIndex, r) == out)
	})
}

// Inv_ActiveRunHasPositiveRev asserts every active run has a positive revision.
func Inv_ActiveRunHasPositiveRev(ctrl *OperatorCtrl) bool {
	return actorspec.MapForAll(ctrl.RunIndex, func(r, st string) bool {
		return actorspec.Implies(st != "" && st != "NONE", actorspec.MapGet(ctrl.IndexRev, r) >= 1)
	})
}
