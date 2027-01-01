package config

import "github.com/lonegunmanb/sofa/nib/actorrt"

const configModelMaxRevision = 3

// NewConfigActor builds ConfigActor bound to one actor instance.
//
// The generated safety invariants describe the finite TLA+ model, whose
// revision bound is configModelMaxRevision. Production revisions remain
// monotonic and may exceed that model bound, so generated invariant checks run
// on a copy with only the upper revision bound saturated while persistence and
// the caller's InvariantHook receive the real control state.
func NewConfigActor(actorID string, cfg actorrt.Config[ConfigCtrl, ConfigDomain], logic ConfigDomainLogic) *ConfigActor {
	a := &ConfigActor{}
	if invariantHook := cfg.InvariantHook; invariantHook != nil {
		cfg.InvariantHook = func(ctrl ConfigCtrl, dom ConfigDomain) error {
			if err := CheckInvariants(projectConfigInvariantCtrl(ctrl)); err != nil {
				return err
			}
			if verifier, ok := any(logic).(interface {
				VerifyDomainParity(ConfigCtrl, ConfigDomain) error
			}); ok {
				if err := verifier.VerifyDomainParity(ctrl, dom); err != nil {
					return err
				}
			}
			return invariantHook(ctrl, dom)
		}
	}
	if cfg.ActorIDFunc == nil {
		cfg.ActorIDFunc = a.ID
	}
	a.rt = actorrt.NewRuntime(actorID, cfg)
	a.logic = logic
	if actorID != "" {
		a.SetID(actorID)
	}
	return a
}

func projectConfigInvariantCtrl(ctrl ConfigCtrl) ConfigCtrl {
	if ctrl.Revision > configModelMaxRevision {
		ctrl.Revision = configModelMaxRevision
	}
	return ctrl
}
