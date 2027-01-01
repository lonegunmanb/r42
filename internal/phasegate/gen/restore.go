package phasegate

import (
	"errors"
	"fmt"

	"github.com/lonegunmanb/r42/internal/phasegate/domain"
	"github.com/lonegunmanb/sofa/nib/turnrt"
)

const runtimeProofHorizon = 2147483647

func validateResearchPhaseGateRunLimits(ctrl ResearchPhaseGateCtrl, dom ResearchPhaseGateDomain) error {
	if domain.ValidConfig(dom.Config) || isPreStartSnapshot(ctrl, dom) {
		return nil
	}
	return fmt.Errorf("ResearchPhaseGateActor: invalid or missing run limits for snapshot state")
}

func isPreStartSnapshot(ctrl ResearchPhaseGateCtrl, dom ResearchPhaseGateDomain) bool {
	if dom.Config != (domain.Config{}) || dom.PhaseMode != "" || ctrl.PhaseMode != "FULL" {
		return false
	}
	if ctrl.FinalQCEnabled || ctrl.ReviseTriageEnabled || ctrl.CheckpointPending || ctrl.PausePending ||
		ctrl.CollectionRounds != 0 || ctrl.FinalQCRounds != 0 || ctrl.UnreviewedCount != 0 ||
		ctrl.SuspendedUnreviewedCount != 0 || ctrl.SuspendedCheckpointPending || ctrl.DecisionEpoch != 0 ||
		ctrl.UnresolvedCollectionGaps || ctrl.ProofResumedEpoch != 0 {
		return false
	}
	if dom.FinalQCEnabled || dom.ReviseTriageEnabled || dom.CheckpointPending || dom.PausePending ||
		dom.CollectionRounds != 0 || dom.FinalQCRounds != 0 || dom.UnreviewedCount != 0 ||
		dom.SuspendedUnreviewedCount != 0 || dom.SuspendedCheckpointPending || dom.DecisionEpoch != 0 ||
		dom.UnresolvedCollectionGaps {
		return false
	}
	if !noneOrEmpty(ctrl.SuspendedFromPhase) || !noneOrEmpty(ctrl.PausedNextPhase) ||
		!noneOrEmpty(string(dom.SuspendedFromPhase)) || !noneOrEmpty(string(dom.PausedNextPhase)) {
		return false
	}
	if (dom.Phase == "" || dom.Phase == domain.PhaseIdle) && ctrl.Phase == "IDLE" &&
		noneOrEmpty(ctrl.TerminalPhase) && noneOrEmpty(ctrl.TerminalReason) &&
		noneOrEmpty(string(dom.TerminalPhase)) && noneOrEmpty(string(dom.TerminalReason)) {
		return true
	}
	return dom.Phase == domain.PhaseFailed && ctrl.Phase == "FAILED" &&
		ctrl.TerminalPhase == "FAILED" && ctrl.TerminalReason == "CANCELLED" &&
		dom.TerminalPhase == domain.TerminalPhaseFailed && dom.TerminalReason == domain.TerminalReasonCancelled
}

func noneOrEmpty(value string) bool {
	return value == "" || value == "NONE"
}

func normalizeRestoredCtrl(ctrl ResearchPhaseGateCtrl) ResearchPhaseGateCtrl {
	if ctrl.Phase == "" {
		ctrl.Phase = "IDLE"
	}
	if ctrl.PhaseMode == "" {
		ctrl.PhaseMode = "FULL"
	}
	if ctrl.TerminalPhase == "" {
		ctrl.TerminalPhase = "NONE"
	}
	if ctrl.TerminalReason == "" {
		ctrl.TerminalReason = "NONE"
	}
	if ctrl.SuspendedFromPhase == "" {
		ctrl.SuspendedFromPhase = "NONE"
	}
	if ctrl.PausedNextPhase == "" {
		ctrl.PausedNextPhase = "NONE"
	}
	ctrl.ProofCollectionHorizon = runtimeProofHorizon
	ctrl.ProofFinalQCHorizon = runtimeProofHorizon
	ctrl.ProofBatchHorizon = runtimeProofHorizon
	ctrl.ProofDecisionHorizon = runtimeProofHorizon
	return ctrl
}

// RestoreResearchPhaseGateActor rebuilds an in-memory actor from a persisted
// control/domain snapshot after validating invariants, parity, and configured
// limits. It shares the generated action registration without adding storage.
func RestoreResearchPhaseGateActor(cfg turnrt.Config[ResearchPhaseGateCtrl, ResearchPhaseGateDomain], logic ResearchPhaseGateDomainLogic, ctrl ResearchPhaseGateCtrl, dom ResearchPhaseGateDomain) (*ResearchPhaseGateActor, error) {
	if logic == nil {
		return nil, errors.New("ResearchPhaseGateActor: restore requires domain logic")
	}
	ctrl = normalizeRestoredCtrl(ctrl)
	if cfg.CloneCtrl == nil {
		cfg.CloneCtrl = cloneResearchPhaseGateCtrl
	}
	if cfg.CloneDomain == nil {
		cfg.CloneDomain = cloneResearchPhaseGateActorDomain
		if cfg.CloneDomainChecked == nil {
			cfg.CloneDomainChecked = cloneResearchPhaseGateActorDomainChecked
		}
	}
	if err := CheckInvariants(ctrl); err != nil {
		return nil, err
	}
	if err := validateResearchPhaseGateRunLimits(ctrl, dom); err != nil {
		return nil, err
	}
	if verifier, ok := any(logic).(interface {
		VerifyDomainParity(ResearchPhaseGateCtrl, ResearchPhaseGateDomain) error
	}); ok {
		if err := verifier.VerifyDomainParity(ctrl, dom); err != nil {
			return nil, err
		}
	}
	if invariantHook := cfg.InvariantHook; invariantHook != nil {
		if err := invariantHook(ctrl, dom); err != nil {
			return nil, err
		}
		cfg.InvariantHook = func(ctrl ResearchPhaseGateCtrl, dom ResearchPhaseGateDomain) error {
			if err := CheckInvariants(ctrl); err != nil {
				return err
			}
			if verifier, ok := any(logic).(interface {
				VerifyDomainParity(ResearchPhaseGateCtrl, ResearchPhaseGateDomain) error
			}); ok {
				if err := verifier.VerifyDomainParity(ctrl, dom); err != nil {
					return err
				}
			}
			return invariantHook(ctrl, dom)
		}
	}

	actor := &ResearchPhaseGateActor{}
	actor.logic = logic
	_, actor.transactionalLogic = logic.(TransactionalResearchPhaseGateDomainLogic)
	actor.rt = turnrt.NewMachine(cfg, ctrl, dom)

	handlers := []func() error{
		func() error { return actor.rt.RegisterAction("Start", actor.handleStart) },
		func() error { return actor.rt.RegisterAction("RegisterEvidence", actor.handleRegisterEvidence) },
		func() error {
			return actor.rt.RegisterAction("AcceptCollectionCheckpoint", actor.handleAcceptCollectionCheckpoint)
		},
		func() error { return actor.rt.RegisterAction("CompleteCollection", actor.handleCompleteCollection) },
		func() error { return actor.rt.RegisterAction("SubmitCollectionQC", actor.handleSubmitCollectionQC) },
		func() error { return actor.rt.RegisterAction("CompleteResearch", actor.handleCompleteResearch) },
		func() error { return actor.rt.RegisterAction("SubmitFinalQC", actor.handleSubmitFinalQC) },
		func() error { return actor.rt.RegisterAction("SubmitTriage", actor.handleSubmitTriage) },
		func() error { return actor.rt.RegisterAction("RequestDecision", actor.handleRequestDecision) },
		func() error { return actor.rt.RegisterAction("ResumeFromDecision", actor.handleResumeFromDecision) },
		func() error { return actor.rt.RegisterAction("RequestPause", actor.handleRequestPause) },
		func() error { return actor.rt.RegisterAction("ResumeFromPause", actor.handleResumeFromPause) },
		func() error { return actor.rt.RegisterAction("Cancel", actor.handleCancel) },
	}
	for _, register := range handlers {
		if err := register(); err != nil {
			actor.rt.Close()
			return nil, err
		}
	}
	return actor, nil
}
