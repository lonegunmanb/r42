// Package valid is a minimal actor spec fixture for tools/specgen unit tests.
package valid

import "github.com/lonegunmanb/sofa/nib/actorspec"

//sofa:actor name=Counter type=CounterActor package=valid domain_type=CounterDomain
//tla:model_set Workers = {w1, w2}
//tla:bound MaxStep = 2

// AdvanceRequest asks the actor to advance one worker step.
type AdvanceRequest struct {
	WorkerID string
}

// AdvanceResponse reports whether the step advanced.
type AdvanceResponse struct {
	Advanced bool
}

// CounterOutcome is the total domain verdict enum.
type CounterOutcome string

const (
	CounterIdle     CounterOutcome = "idle"
	CounterAdvanced CounterOutcome = "advanced"
)

// CounterCtrl is the orthogonal control-state snapshot.
type CounterCtrl struct {
	Step map[string]int `tla:"kind=Map, elem=Workers, desc=Per-worker step" json:"step,omitempty"`
	Done bool           `tla:"kind=Scalar, desc=Done flag" json:"done,omitempty"`
}

// CounterDomain is the pure decision core.
type CounterDomain interface {
	actorspec.Domain
	Classify(step int) CounterOutcome
	RecordAdvance(workerID string)
}

// CounterEffects is the boundary call surface.
type CounterEffects interface {
	actorspec.Effects
	//tla:rpc target=WorkerPool.Acquire
	Acquire(workerID string) bool
}

//sofa:rpc method=Advance req=AdvanceRequest resp=AdvanceResponse
func OnAdvance(s *actorspec.Ctx, ctrl *CounterCtrl, dom CounterDomain, fx CounterEffects, req AdvanceRequest) AdvanceResponse {
	s.SingleFlight()
	s.Require(!ctrl.Done)
	step := ctrl.Step[req.WorkerID] + 1
	actorspec.MapSet(&ctrl.Step, req.WorkerID, step)
	outcome := actorspec.Eval[CounterOutcome](dom.Classify(step))
	switch outcome {
	case CounterIdle:
		s.BranchRequire(ctrl.Step[req.WorkerID] == step)
		return AdvanceResponse{Advanced: false}
	case CounterAdvanced:
		dom.RecordAdvance(req.WorkerID)
		if fx.Acquire(req.WorkerID) {
			s.WakeSelf("Advance", "acquired")
		}
		return AdvanceResponse{Advanced: true}
	}
	return AdvanceResponse{Advanced: false}
}

// Inv_StepBounded asserts every worker stays within the model bound.
func Inv_StepBounded(ctrl *CounterCtrl) bool {
	return ctrl.Step["w1"] <= 2 && ctrl.Step["w2"] <= 2
}
