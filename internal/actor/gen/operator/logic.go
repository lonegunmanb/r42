// Package operator hosts the generated OperatorActor and the thin pure adapter
// that delegates read-only projections to internal/actor/operator/domain.
package operator

import (
	"maps"

	"github.com/lonegunmanb/r42/internal/actor/operator/domain"
)

// OperatorDomain is the persisted domain state of the global operator actor.
type OperatorDomain = domain.State

// RunCatalogEntry is one read-only catalog row in the operator projection.
type RunCatalogEntry = domain.RunCatalogEntry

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

// OperatorLogic implements the generated read-only logic boundary by delegating
// to the pure domain projection.
type OperatorLogic struct{}

// NewOperatorLogic returns the pure production logic adapter.
func NewOperatorLogic() *OperatorLogic {
	return &OperatorLogic{}
}

// IsActorDomainLogic marks the type as generated-actor domain logic.
func (l *OperatorLogic) IsActorDomainLogic() {}

// AdmitRun delegates timestamp-bearing run admission to the domain catalog.
func (l *OperatorLogic) AdmitRun(ctrl OperatorCtrl, dom OperatorDomain, req AdmitRunRequest) (OperatorDomain, *AdmitRunAck, error) {
	work := operatorStateFromCtrl(ctrl, dom)
	if err := domain.AdmitRun(&work, req.RunID, req.CreatedAtUnix); err != nil {
		return dom, &AdmitRunAck{}, err
	}
	return work, &AdmitRunAck{Admitted: true, RunID: req.RunID, IndexRev: 1}, nil
}

// TriggerGlobalPause delegates the NONE -> PAUSED transition to the domain.
func (l *OperatorLogic) TriggerGlobalPause(ctrl OperatorCtrl, dom OperatorDomain, _ GlobalModeRequest) (OperatorDomain, *GlobalModeAck, error) {
	work := operatorStateFromCtrl(ctrl, dom)
	if err := domain.TriggerGlobalPause(&work); err != nil {
		return dom, &GlobalModeAck{}, err
	}
	return work, &GlobalModeAck{GlobalMode: work.GlobalMode, GlobalEpoch: work.GlobalEpoch}, nil
}

// TriggerGlobalEStop delegates the NONE|PAUSED -> ESTOP transition to the domain.
func (l *OperatorLogic) TriggerGlobalEStop(ctrl OperatorCtrl, dom OperatorDomain, _ GlobalModeRequest) (OperatorDomain, *GlobalModeAck, error) {
	work := operatorStateFromCtrl(ctrl, dom)
	if err := domain.TriggerGlobalEStop(&work); err != nil {
		return dom, &GlobalModeAck{}, err
	}
	return work, &GlobalModeAck{GlobalMode: work.GlobalMode, GlobalEpoch: work.GlobalEpoch}, nil
}

// TriggerGlobalResume delegates the PAUSED|ESTOP -> NONE transition to the domain.
func (l *OperatorLogic) TriggerGlobalResume(ctrl OperatorCtrl, dom OperatorDomain, _ GlobalModeRequest) (OperatorDomain, *GlobalModeAck, error) {
	work := operatorStateFromCtrl(ctrl, dom)
	if err := domain.TriggerGlobalResume(&work); err != nil {
		return dom, &GlobalModeAck{}, err
	}
	return work, &GlobalModeAck{GlobalMode: work.GlobalMode, GlobalEpoch: work.GlobalEpoch}, nil
}

// ReconcileRunIntent delegates epoch-fenced intent dispatch to the domain.
func (l *OperatorLogic) ReconcileRunIntent(ctrl OperatorCtrl, dom OperatorDomain, req ReconcileRunIntentRequest) (OperatorDomain, *ReconcileRunIntentAck, error) {
	work := operatorStateFromCtrl(ctrl, dom)
	if err := domain.ReconcileRunIntent(&work, req.RunID); err != nil {
		return dom, &ReconcileRunIntentAck{}, err
	}
	return work, &ReconcileRunIntentAck{RunID: req.RunID}, nil
}

// ReportRunStatus delegates monotonic revision updates and PAUSING folding to
// the domain catalog.
func (l *OperatorLogic) ReportRunStatus(ctrl OperatorCtrl, dom OperatorDomain, req ReportRunStatusRequest) (OperatorDomain, *ReportRunStatusAck, error) {
	work := operatorStateFromCtrl(ctrl, dom)
	normalized, err := domain.NormalizeRunStatus(req.RunState)
	if err != nil {
		return dom, &ReportRunStatusAck{}, err
	}
	if err := domain.ReportRunStatus(&work, req.RunID, req.RunState, req.Rev, req.UpdatedAtUnix); err != nil {
		return dom, &ReportRunStatusAck{}, err
	}
	return work, &ReportRunStatusAck{RunID: req.RunID, RunState: normalized, IndexRev: req.Rev}, nil
}

// AckRunIntent delegates epoch-fenced intent acknowledgement to the domain.
func (l *OperatorLogic) AckRunIntent(ctrl OperatorCtrl, dom OperatorDomain, req AckRunIntentRequest) (OperatorDomain, *AckRunIntentAck, error) {
	work := operatorStateFromCtrl(ctrl, dom)
	if err := domain.AckRunIntent(&work, req.RunID, req.Epoch); err != nil {
		return dom, &AckRunIntentAck{}, err
	}
	return work, &AckRunIntentAck{RunID: req.RunID, Cleared: true}, nil
}

// QueryListRuns returns the deterministic run catalog projection.
func (l *OperatorLogic) QueryListRuns(ctrl OperatorCtrl, dom OperatorDomain, _ ListRunsRequest) (*ListRunsResp, error) {
	return &ListRunsResp{Runs: domain.ListRuns(operatorStateFromCtrl(ctrl, dom))}, nil
}

// QueryGetGlobalState returns the global mode, epoch, pending intents and catalog.
func (l *OperatorLogic) QueryGetGlobalState(ctrl OperatorCtrl, dom OperatorDomain, _ GetGlobalStateRequest) (*GetGlobalStateResp, error) {
	global := domain.GetGlobalState(operatorStateFromCtrl(ctrl, dom))
	return &GetGlobalStateResp{
		GlobalMode:    global.GlobalMode,
		GlobalEpoch:   global.GlobalEpoch,
		RunIndex:      global.RunIndex,
		IndexRev:      global.IndexRev,
		PendingIntent: global.PendingIntent,
		IntentEpoch:   global.IntentEpoch,
		Runs:          global.Runs,
	}, nil
}

func operatorStateFromCtrl(ctrl OperatorCtrl, dom OperatorDomain) domain.State {
	return domain.State{
		GlobalMode:         ctrl.GlobalMode,
		GlobalEpoch:        ctrl.GlobalEpoch,
		RunIndex:           maps.Clone(ctrl.RunIndex),
		IndexRev:           maps.Clone(ctrl.IndexRev),
		PendingIntent:      maps.Clone(ctrl.PendingIntent),
		IntentEpoch:        maps.Clone(ctrl.IntentEpoch),
		TerminalOutcome:    maps.Clone(ctrl.TerminalOutcome),
		AdmissionUnderLock: ctrl.AdmissionUnderLock,
		CreatedAtUnix:      maps.Clone(dom.CreatedAtUnix),
		UpdatedAtUnix:      maps.Clone(dom.UpdatedAtUnix),
	}
}
