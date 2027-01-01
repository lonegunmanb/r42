// Package eventjournal hosts the generated EventJournalActor and the thin pure
// adapter that delegates every transition to internal/actor/eventjournal/domain.
package eventjournal

import ejdomain "github.com/lonegunmanb/r42/internal/actor/eventjournal/domain"

// EventJournalDomain is the persisted domain state of the global event journal actor.
type EventJournalDomain = ejdomain.JournalState

// Entry is one immutable journal record stored in the bounded ring.
type Entry = ejdomain.Entry

// CursorParts is the decoded epoch and sequence of a journal cursor.
type CursorParts = ejdomain.CursorParts

// AppendOutcome is the finite result of one journal append.
type AppendOutcome = ejdomain.AppendOutcome

// PruneOutcome is the finite result of one TTL prune step.
type PruneOutcome = ejdomain.PruneOutcome

// InitJournalRequest freezes the journal epoch and bounded ring capacity.
type InitJournalRequest = ejdomain.InitJournalRequest

// InitJournalAck reports the initialized journal projection.
type InitJournalAck = ejdomain.InitJournalAck

// AppendEventRequest is the append command for one control-plane event.
type AppendEventRequest = ejdomain.AppendEventRequest

// AppendEventResp reports the allocated sequence, cursor, and finite outcome.
type AppendEventResp = ejdomain.AppendEventResp

// PruneExpiredRequest asks for one TTL eviction step at the injected clock.
type PruneExpiredRequest = ejdomain.PruneExpiredRequest

// PruneExpiredAck reports the prune outcome and resulting window projection.
type PruneExpiredAck = ejdomain.PruneExpiredAck

// BumpEpochRequest advances the journal epoch to fence stale cursors.
type BumpEpochRequest = ejdomain.BumpEpochRequest

// BumpEpochAck reports the new journal epoch.
type BumpEpochAck = ejdomain.BumpEpochAck

// QueryEventsRequest asks for one cursor-paged read of the journal.
type QueryEventsRequest = ejdomain.QueryEventsRequest

// QueryEventsResp reports one page plus gap and continuation fences.
type QueryEventsResp = ejdomain.QueryEventsResp

const (
	// AppendNewStored reports a new event stored in a non-full ring.
	AppendNewStored = ejdomain.AppendNewStored
	// AppendNewEvicted reports a new event stored after evicting the oldest entry.
	AppendNewEvicted = ejdomain.AppendNewEvicted
	// AppendDuplicate reports an idempotent replay of a retained EventID.
	AppendDuplicate = ejdomain.AppendDuplicate
	// PruneNone reports that the oldest entry is still inside the retention window.
	PruneNone = ejdomain.PruneNone
	// PruneOneRemaining reports that one expired entry was evicted with entries left.
	PruneOneRemaining = ejdomain.PruneOneRemaining
	// PruneEmptied reports that the last retained entry was evicted.
	PruneEmptied = ejdomain.PruneEmptied
)

// eventJournalLogic implements the generated logic boundary without runtime fields.
type eventJournalLogic struct{}

// NewEventJournalLogic returns the pure production logic adapter.
func NewEventJournalLogic() *eventJournalLogic {
	return &eventJournalLogic{}
}

// IsActorDomainLogic marks the type as generated-actor domain logic.
func (eventJournalLogic) IsActorDomainLogic() {}

// InitJournal freezes the ring capacity and activates epoch 1 in the domain.
func (eventJournalLogic) InitJournal(_ EventJournalCtrl, dom EventJournalDomain, req ejdomain.InitJournalRequest) (EventJournalDomain, *ejdomain.InitJournalAck, error) {
	work := dom.Clone()
	if err := ejdomain.InitJournal(&work, 1, req.RingCap); err != nil {
		return dom, &ejdomain.InitJournalAck{}, err
	}
	return work, &ejdomain.InitJournalAck{JournalEpoch: work.JournalEpoch, RingCap: work.RingCap}, nil
}

// AppendEvent applies EventID idempotency and bounded-ring eviction in the domain.
func (eventJournalLogic) AppendEvent(_ EventJournalCtrl, dom EventJournalDomain, req ejdomain.AppendEventRequest) (EventJournalDomain, ejdomain.AppendOutcome, *ejdomain.AppendEventResp, error) {
	work := dom.Clone()
	stored, outcome, err := ejdomain.AppendOne(&work, ejdomain.Entry{
		EventID:       req.EventID,
		Name:          req.Name,
		RunID:         req.RunID,
		NodeAddr:      req.NodeAddr,
		TimestampUnix: req.TimestampUnix,
		Data:          req.Data,
	}, req.NowUnix)
	if err != nil {
		return dom, "", &ejdomain.AppendEventResp{}, err
	}
	resp := &ejdomain.AppendEventResp{
		Seq:          stored.Seq,
		EventID:      stored.EventID,
		Cursor:       ejdomain.EncodeCursor(uint64(work.JournalEpoch), uint64(stored.Seq)),
		Outcome:      outcome,
		JournalEpoch: work.JournalEpoch,
	}
	return work, outcome, resp, nil
}

// PruneExpired performs one TTL eviction step so control and domain stay locked.
func (eventJournalLogic) PruneExpired(_ EventJournalCtrl, dom EventJournalDomain, req ejdomain.PruneExpiredRequest) (EventJournalDomain, ejdomain.PruneOutcome, *ejdomain.PruneExpiredAck, error) {
	work := dom.Clone()
	outcome := ejdomain.PruneOneExpired(&work, req.NowUnix)
	resp := &ejdomain.PruneExpiredAck{
		Outcome:      outcome,
		Remaining:    len(work.Entries),
		OldestSeq:    ejdomain.OldestSeq(work),
		NextSeq:      work.NextSeq,
		JournalEpoch: work.JournalEpoch,
	}
	return work, outcome, resp, nil
}

// BumpEpoch advances the domain epoch from the turn snapshot to fence stale cursors.
func (eventJournalLogic) BumpEpoch(ctrl EventJournalCtrl, dom EventJournalDomain, req ejdomain.BumpEpochRequest) (EventJournalDomain, *ejdomain.BumpEpochAck, error) {
	work := dom.Clone()
	nextEpoch := ctrl.JournalEpoch + 1
	if err := ejdomain.BumpEpoch(&work, nextEpoch); err != nil {
		return dom, &ejdomain.BumpEpochAck{}, err
	}
	return work, &ejdomain.BumpEpochAck{JournalEpoch: work.JournalEpoch}, nil
}

// QueryEvents delegates the read-only cursor-paged projection to the domain.
func (eventJournalLogic) QueryEvents(_ EventJournalCtrl, dom EventJournalDomain, req ejdomain.QueryEventsRequest) (*ejdomain.QueryEventsResp, error) {
	resp, err := ejdomain.QueryPage(dom, req.Cursor, req.MaxEvents, req.NowUnix)
	if err != nil {
		return nil, err
	}
	return &resp, nil
}
