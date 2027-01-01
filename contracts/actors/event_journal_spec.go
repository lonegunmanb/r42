// Package actors holds the model-driven actor specifications consumed by
// tools/specgen. This file is the single source of truth for
// internal/actor/gen/eventjournal and verification/tla/generated/EventJournal.
package actors

import (
	ejdomain "github.com/lonegunmanb/r42/internal/actor/eventjournal/domain"
	"github.com/lonegunmanb/sofa/nib/actorspec"
)

//sofa:actor name=EventJournal type=EventJournalActor package=eventjournal domain_type=EventJournalDomain
//tla:bound MaxRingCap = 2
//tla:bound MaxJournalEpoch = 2
//tla:bound MaxNextSeq = 4
//tla:bound MaxOldestSeq = 4
//tla:bound MaxRetainedCount = 3

// EventJournalCtrl is the O(1) finite control projection of the global event journal actor.
type EventJournalCtrl struct {
	JournalEpoch       int  `tla:"kind=Scalar, desc=Journal epoch; 0 uninitialized, >=1 active" json:"journal_epoch,omitempty"`
	RingCap            int  `tla:"kind=Scalar, desc=Frozen bounded ring capacity" json:"ring_cap,omitempty"`
	NextSeq            int  `tla:"kind=Scalar, desc=Strictly monotonic event sequence" json:"next_seq,omitempty"`
	OldestSeq          int  `tla:"kind=Scalar, desc=Smallest retained sequence; 0 means empty window" json:"oldest_seq,omitempty"`
	RetainedCount      int  `tla:"kind=Scalar, desc=Number of entries in the retained window" json:"retained_count,omitempty"`
	RingOverflowed     bool `tla:"kind=Scalar, desc=Negative-control witness for ring overflow" json:"ring_overflowed,omitempty"`
	WindowInconsistent bool `tla:"kind=Scalar, desc=Negative-control witness for retained/oldest drift" json:"window_inconsistent,omitempty"`
}

// EventJournalDomain is the pure decision surface of the global event journal actor.
type EventJournalDomain interface {
	actorspec.Domain
	InitJournal(ctrl *EventJournalCtrl, req ejdomain.InitJournalRequest)
	AppendEvent(ctrl *EventJournalCtrl, req ejdomain.AppendEventRequest) ejdomain.AppendOutcome
	PruneExpired(ctrl *EventJournalCtrl, req ejdomain.PruneExpiredRequest) ejdomain.PruneOutcome
	BumpEpoch(ctrl *EventJournalCtrl, req ejdomain.BumpEpochRequest)
	QueryEvents(ctrl *EventJournalCtrl, req ejdomain.QueryEventsRequest) *ejdomain.QueryEventsResp
}

//sofa:rpc method=InitJournal req=ejdomain.InitJournalRequest resp=*ejdomain.InitJournalAck
func OnInitJournal(s *actorspec.Ctx, ctrl *EventJournalCtrl, dom EventJournalDomain, req ejdomain.InitJournalRequest) *ejdomain.InitJournalAck {
	s.Require(ctrl.JournalEpoch == 0 && req.RingCap >= 1)
	ctrl.JournalEpoch = 1
	ctrl.RingCap = req.RingCap
	dom.InitJournal(ctrl, req)
	return actorspec.DomainResp[*ejdomain.InitJournalAck]()
}

//sofa:rpc method=AppendEvent req=ejdomain.AppendEventRequest resp=*ejdomain.AppendEventResp
func OnAppendEvent(s *actorspec.Ctx, ctrl *EventJournalCtrl, dom EventJournalDomain, req ejdomain.AppendEventRequest) *ejdomain.AppendEventResp {
	s.Require(ctrl.JournalEpoch >= 1)
	outcome := actorspec.Eval[ejdomain.AppendOutcome](dom.AppendEvent(ctrl, req))
	switch outcome {
	case ejdomain.AppendNewStored:
		s.BranchRequire(ctrl.RetainedCount < ctrl.RingCap)
		ctrl.NextSeq = ctrl.NextSeq + 1 //nolint:gocritic // specgen requires explicit additive assignment.
		if ctrl.RetainedCount == 0 {
			ctrl.OldestSeq = ctrl.NextSeq
			ctrl.RetainedCount = 1
		} else {
			ctrl.RetainedCount = ctrl.RetainedCount + 1 //nolint:gocritic // specgen requires explicit additive assignment.
		}
	case ejdomain.AppendNewEvicted:
		s.BranchRequire(ctrl.RetainedCount >= ctrl.RingCap)
		ctrl.NextSeq = ctrl.NextSeq + 1     //nolint:gocritic // specgen requires explicit additive assignment.
		ctrl.OldestSeq = ctrl.OldestSeq + 1 //nolint:gocritic // specgen requires explicit additive assignment.
	case ejdomain.AppendDuplicate:
	}
	if ctrl.RetainedCount > ctrl.RingCap {
		ctrl.RingOverflowed = true
	}
	if (ctrl.RetainedCount == 0) != (ctrl.OldestSeq == 0) {
		ctrl.WindowInconsistent = true
	}
	return actorspec.DomainResp[*ejdomain.AppendEventResp]()
}

//sofa:rpc method=PruneExpired req=ejdomain.PruneExpiredRequest resp=*ejdomain.PruneExpiredAck
func OnPruneExpired(s *actorspec.Ctx, ctrl *EventJournalCtrl, dom EventJournalDomain, req ejdomain.PruneExpiredRequest) *ejdomain.PruneExpiredAck {
	s.Require(ctrl.JournalEpoch >= 1)
	outcome := actorspec.Eval[ejdomain.PruneOutcome](dom.PruneExpired(ctrl, req))
	switch outcome {
	case ejdomain.PruneNone:
	case ejdomain.PruneOneRemaining:
		s.BranchRequire(ctrl.RetainedCount > 1)
		ctrl.RetainedCount = ctrl.RetainedCount - 1 //nolint:gocritic // specgen requires explicit additive assignment.
		ctrl.OldestSeq = ctrl.OldestSeq + 1         //nolint:gocritic // specgen requires explicit additive assignment.
	case ejdomain.PruneEmptied:
		s.BranchRequire(ctrl.RetainedCount == 1)
		ctrl.RetainedCount = 0
		ctrl.OldestSeq = 0
	}
	return actorspec.DomainResp[*ejdomain.PruneExpiredAck]()
}

//sofa:rpc method=BumpEpoch req=ejdomain.BumpEpochRequest resp=*ejdomain.BumpEpochAck
func OnBumpEpoch(s *actorspec.Ctx, ctrl *EventJournalCtrl, dom EventJournalDomain, req ejdomain.BumpEpochRequest) *ejdomain.BumpEpochAck {
	s.Require(ctrl.JournalEpoch >= 1)
	ctrl.JournalEpoch = ctrl.JournalEpoch + 1 //nolint:gocritic // specgen requires explicit additive assignment.
	dom.BumpEpoch(ctrl, req)
	return actorspec.DomainResp[*ejdomain.BumpEpochAck]()
}

//sofa:rpc method=QueryEvents readonly=true req=ejdomain.QueryEventsRequest resp=*ejdomain.QueryEventsResp
func OnQueryEvents(s *actorspec.Ctx, ctrl *EventJournalCtrl, dom EventJournalDomain, req ejdomain.QueryEventsRequest) *ejdomain.QueryEventsResp {
	return dom.QueryEvents(ctrl, req)
}

// Inv_RetainedBoundedByRingCap asserts the retained window never overflows the ring.
func Inv_RetainedBoundedByRingCap(ctrl *EventJournalCtrl) bool {
	return actorspec.Implies(ctrl.JournalEpoch >= 1, ctrl.RetainedCount <= ctrl.RingCap && !ctrl.RingOverflowed)
}

// Inv_OldestNeverExceedsNext asserts the oldest retained sequence never exceeds NextSeq.
func Inv_OldestNeverExceedsNext(ctrl *EventJournalCtrl) bool {
	return ctrl.OldestSeq <= ctrl.NextSeq
}

// Inv_RetainedEmptyIffZeroOldest asserts retained count and OldestSeq agree on emptiness.
func Inv_RetainedEmptyIffZeroOldest(ctrl *EventJournalCtrl) bool {
	return (ctrl.RetainedCount == 0) == (ctrl.OldestSeq == 0) && !ctrl.WindowInconsistent
}

// Inv_RetainedNeverExceedsNext asserts the retained window cannot exceed allocated sequences.
func Inv_RetainedNeverExceedsNext(ctrl *EventJournalCtrl) bool {
	return ctrl.RetainedCount <= ctrl.NextSeq
}

// Inv_EpochRequiresPositiveCap asserts an active journal always has a positive ring cap.
func Inv_EpochRequiresPositiveCap(ctrl *EventJournalCtrl) bool {
	return actorspec.Implies(ctrl.JournalEpoch >= 1, ctrl.RingCap >= 1)
}
