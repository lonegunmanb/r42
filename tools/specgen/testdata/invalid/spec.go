// Package invalid is an intentionally invalid actor spec fixture.
package invalid

import "github.com/lonegunmanb/sofa/nib/actorspec"

//sofa:actor name=Broken type=BrokenActor package=invalid domain_type=BrokenDomain

// AdvanceRequest asks the actor to advance one step.
type AdvanceRequest struct {
	WorkerID string
}

// AdvanceResponse reports whether the step advanced.
type AdvanceResponse struct {
	Advanced bool
}

// BrokenOutcome is the total domain verdict enum.
type BrokenOutcome string

const (
	BrokenIdle     BrokenOutcome = "idle"
	BrokenAdvanced BrokenOutcome = "advanced"
)

// BrokenCtrl is the orthogonal control-state snapshot.
type BrokenCtrl struct {
	Done bool `tla:"kind=Scalar, desc=Done flag" json:"done,omitempty"`
}

// BrokenDomain is the pure decision core.
type BrokenDomain interface {
	actorspec.Domain
	Classify() BrokenOutcome
	Record()
}

// BrokenEffects is the boundary call surface.
type BrokenEffects interface {
	actorspec.Effects
}

//sofa:rpc method=Advance req=AdvanceRequest resp=AdvanceResponse
func OnAdvance(s *actorspec.Ctx, ctrl *BrokenCtrl, dom BrokenDomain, fx BrokenEffects, req AdvanceRequest) AdvanceResponse {
	for index := 0; index < 1; index++ {
		_ = index
	}
	s.SingleFlight()
	s.Require(!ctrl.Done)
	outcome := actorspec.Eval[BrokenOutcome](dom.Classify())
	switch outcome {
	case BrokenIdle:
		s.BranchRequire(!ctrl.Done)
		return AdvanceResponse{Advanced: false}
	case BrokenAdvanced:
		ctrl.Done = true
		dom.Record()
		s.BranchRequire(ctrl.Done)
		return AdvanceResponse{Advanced: true}
	}
	return AdvanceResponse{Advanced: false}
}
