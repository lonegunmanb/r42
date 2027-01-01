// Package refticket is the minimal 3-state reference actor fixture for Stage 0
// specgen, MemHarness and TLC acceptance tests.
package refticket

import (
	"time"

	"github.com/lonegunmanb/sofa/nib/actorspec"
)

//sofa:actor name=Ticket type=TicketActor package=refticket domain_type=TicketDomain
//tla:bound MaxEpoch = 2

// ClaimRequest asks the actor to claim an idle ticket.
type ClaimRequest struct{}

// ClaimResponse reports whether the ticket was claimed.
type ClaimResponse struct {
	Claimed bool
}

// CompleteRequest asks the actor to complete a claimed ticket.
type CompleteRequest struct{}

// CompleteResponse reports whether the ticket was completed.
type CompleteResponse struct {
	Done bool
}

// TicketDomain is the pure decision core of the reference actor.
type TicketDomain interface {
	actorspec.Domain
}

// TicketCtrl is the orthogonal control-state snapshot.
type TicketCtrl struct {
	Status string `tla:"kind=Scalar, values={IDLE,CLAIMED,DONE}, desc=Ticket lifecycle status"`
	Epoch  uint64 `tla:"kind=Scalar, desc=Monotonic claim epoch fence"`
}

// OnClaim moves an IDLE ticket to CLAIMED and arms the completion reminder.
//
//sofa:rpc method=Claim req=ClaimRequest resp=ClaimResponse
func OnClaim(s *actorspec.Ctx, ctrl *TicketCtrl, dom TicketDomain, req ClaimRequest) ClaimResponse {
	s.Require(ctrl.Status == "IDLE")
	ctrl.Status = "CLAIMED"
	ctrl.Epoch = ctrl.Epoch + 1
	s.ScheduleReminder("ticket-complete", time.Minute, 0)
	return ClaimResponse{Claimed: true}
}

// OnComplete moves a CLAIMED ticket to DONE when the durable reminder fires.
//
//sofa:rpc method=Complete req=CompleteRequest resp=CompleteResponse reminder=ticket-complete
func OnComplete(s *actorspec.Ctx, ctrl *TicketCtrl, dom TicketDomain, req CompleteRequest) CompleteResponse {
	s.Require(ctrl.Status == "CLAIMED")
	ctrl.Status = "DONE"
	ctrl.Epoch = ctrl.Epoch + 1
	return CompleteResponse{Done: true}
}

// Inv_DoneHasPositiveEpoch asserts a completed ticket carries a positive epoch fence.
func Inv_DoneHasPositiveEpoch(ctrl *TicketCtrl) bool {
	return actorspec.Implies(ctrl.Status == "DONE", ctrl.Epoch > 0)
}

// Live_ClaimedEventuallyDone asserts a claimed ticket is eventually completed.
func Live_ClaimedEventuallyDone(ctrl *TicketCtrl) bool {
	return actorspec.Always(actorspec.Implies(ctrl.Status == "CLAIMED", actorspec.Eventually(ctrl.Status == "DONE")))
}
