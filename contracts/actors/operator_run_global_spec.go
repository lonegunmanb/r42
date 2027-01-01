// Package actors also holds TLA-only protocol models with no production Go
// package. This file models the OperatorActor x RunActor global pause, E-Stop,
// resume, index-sync, stale-command replay and crash-reconcile protocol.
package actors

import (
	"time"

	"github.com/lonegunmanb/sofa/nib/actorspec"
)

//sofa:actor name=OperatorRunGlobal type=OperatorRunGlobalActor package=operatorrunglobal domain_type=OperatorRunGlobalDomain constructor=manual
//tla:model_set Runs = {r1, r2}
//tla:bound MaxEpoch = 2
//tla:bound MaxGlobalEpoch = 3
//tla:bound MaxAppliedEpoch = 3
//tla:bound MaxQueuedResumeEpoch = 3
//tla:bound MaxOpIndexRev = 6
//tla:bound MaxCrashCount = 1

// OperatorRunGlobalCtrl is the bounded control projection shared by the
// OperatorActor and RunActor sides of the cross-actor protocol. Command and
// report tokens carry ordered revision/epoch information so TLC can check late
// delivery, stale replay, crash recovery and index monotonicity.
type OperatorRunGlobalCtrl struct {
	GlobalMode           string            `tla:"kind=Scalar, values={NONE,PAUSED,ESTOP}, desc=Global control mode"`
	GlobalEpoch          uint64            `tla:"kind=Scalar, desc=Monotonic global control epoch"`
	PendingIntent        map[string]string `tla:"kind=Map, elem=Runs, values={NONE,PAUSE,ESTOP,RESUME}, desc=Durable per-run persisted control intent"`
	OpIndex              map[string]string `tla:"kind=Map, elem=Runs, values={NONE,QUEUED,RUNNING,PAUSING,PAUSED,SUCCEEDED,FAILED}, desc=OperatorActor run index projection"`
	OpIndexRev           map[string]uint64 `tla:"kind=Map, elem=Runs, desc=Revision of the OperatorActor run index projection"`
	IndexSettled         map[string]bool   `tla:"kind=Map, elem=Runs, desc=Receiver witness that the currently accepted index report is settled PAUSED"`
	RunStatus            map[string]string `tla:"kind=Map, elem=Runs, values={QUEUED,RUNNING,PAUSING,PAUSED,SUCCEEDED,FAILED}, desc=RunActor persisted run status"`
	PauseSource          map[string]string `tla:"kind=Map, elem=Runs, values={NONE,MANUAL,GLOBAL,ESTOP}, desc=Owner of the active pause"`
	AppliedEpoch         map[string]uint64 `tla:"kind=Map, elem=Runs, desc=Global epoch last applied by RunActor"`
	QueuedResumeEpoch    map[string]uint64 `tla:"kind=Map, elem=Runs, desc=Bounded queued resume witness (epoch+1)"`
	TerminalOutcome      map[string]string `tla:"kind=Map, elem=Runs, values={NONE,SUCCEEDED,FAILED}, desc=Chosen terminal outcome witness"`
	OpToRunCmd           map[string]string `tla:"kind=Map, elem=Runs, values={NONE,PAUSE1,PAUSE3,ESTOP1,ESTOP2,ESTOP3,RESUME2}, desc=Async OperatorActor to RunActor epoch-stamped command token"`
	PriorCmd             map[string]string `tla:"kind=Map, elem=Runs, values={NONE,PAUSE1,PAUSE3,ESTOP1,ESTOP2,ESTOP3,RESUME2}, desc=Bounded retained prior command token for stale replay"`
	OutboxReport         map[string]string `tla:"kind=Map, elem=Runs, values={NONE,RUNNING1,PAUSING2,PAUSED3,RUNNING4,PAUSED5,PAUSING5,PAUSED6,SUCCEEDED6,FAILED6}, desc=Durable status/source/revision report token"`
	PriorOutbox          map[string]string `tla:"kind=Map, elem=Runs, values={NONE,PAUSING2,PAUSING5}, desc=Bounded retained prior PAUSING report token"`
	CrashCount           uint64            `tla:"kind=Scalar, desc=Bounded OperatorActor restart count"`
	AdmissionViolation   string            `tla:"kind=Scalar, values={NONE,LOCKED}, desc=Bounded admission-under-lock witness"`
	StaleReplayViolation string            `tla:"kind=Scalar, values={NONE,STALE}, desc=Bounded stale PriorCmd replay witness"`
}

// RunControlRequest selects one run for a run-scoped action.
type RunControlRequest struct {
	Run string
}

// RunControlAck acknowledges one run-scoped action.
type RunControlAck struct{}

// GlobalControlRequest is the empty request of an operator-wide action.
type GlobalControlRequest struct{}

// ReminderRequest is the payload carried by durable internal reminder actions.
// Reminder records carry name and epoch, so reminder-driven actions use literal
// run ids rather than req.Run.
type ReminderRequest struct {
	Epoch uint64
}

// GlobalControlAck acknowledges one operator-wide action.
type GlobalControlAck struct{}

// OperatorRunGlobalDomain is the marker domain of the TLA-only model.
type OperatorRunGlobalDomain interface {
	actorspec.Domain
}

// OnOperatorAdmitRun registers a run while no global lock is active. The
// AdmissionViolation witness is reachable only when a negative-control mutant
// removes the lock guard.
//
//sofa:rpc method=OperatorAdmitRun req=RunControlRequest resp=*RunControlAck
func OnOperatorAdmitRun(s *actorspec.Ctx, ctrl *OperatorRunGlobalCtrl, dom OperatorRunGlobalDomain, req RunControlRequest) *RunControlAck {
	s.ScheduleReminder("operator-reconcile", time.Minute)
	s.Require(ctrl.GlobalMode == "NONE")
	s.Require(actorspec.MapGet(ctrl.OpIndex, req.Run) == "NONE")
	s.Require(actorspec.MapGet(ctrl.RunStatus, req.Run) == "QUEUED")
	if ctrl.GlobalMode != "NONE" {
		ctrl.AdmissionViolation = "LOCKED"
	}
	actorspec.MapSet(&ctrl.OpIndex, req.Run, "QUEUED")
	return &RunControlAck{}
}

// OnRunStartDispatch is the separate first-dispatch transition for an admitted
// run. It is fenced on the global lock so a run admitted before a lock stays
// parked instead of starting under the lock.
//
//sofa:rpc method=RunStartDispatch req=RunControlRequest resp=*RunControlAck
func OnRunStartDispatch(s *actorspec.Ctx, ctrl *OperatorRunGlobalCtrl, dom OperatorRunGlobalDomain, req RunControlRequest) *RunControlAck {
	s.ScheduleReminder("operator-reconcile", time.Minute)
	s.Require(ctrl.GlobalMode == "NONE")
	s.Require(actorspec.MapGet(ctrl.OpIndex, req.Run) == "QUEUED")
	s.Require(actorspec.MapGet(ctrl.RunStatus, req.Run) == "QUEUED")
	actorspec.MapSet(&ctrl.RunStatus, req.Run, "RUNNING")
	actorspec.MapSet(&ctrl.PauseSource, req.Run, "NONE")
	actorspec.MapSet(&ctrl.AppliedEpoch, req.Run, ctrl.GlobalEpoch)
	actorspec.MapSet(&ctrl.PendingIntent, req.Run, "NONE")
	actorspec.MapSet(&ctrl.QueuedResumeEpoch, req.Run, 0)
	actorspec.MapSet(&ctrl.TerminalOutcome, req.Run, "NONE")
	actorspec.MapSet(&ctrl.OpToRunCmd, req.Run, "NONE")
	actorspec.MapSet(&ctrl.PriorCmd, req.Run, "NONE")
	actorspec.MapSet(&ctrl.OutboxReport, req.Run, "RUNNING1")
	actorspec.MapSet(&ctrl.PriorOutbox, req.Run, "NONE")
	return &RunControlAck{}
}

// OnGlobalPause raises the monotonic global epoch, persists PAUSE for every
// active run, stamps an epoch-tagged command and retains the overwritten
// command for stale-replay checking.
//
//sofa:rpc method=GlobalPause req=GlobalControlRequest resp=*GlobalControlAck
func OnGlobalPause(s *actorspec.Ctx, ctrl *OperatorRunGlobalCtrl, dom OperatorRunGlobalDomain, req GlobalControlRequest) *GlobalControlAck {
	s.ScheduleReminder("operator-reconcile", time.Minute)
	s.Require(ctrl.GlobalMode == "NONE")
	s.Require(ctrl.GlobalEpoch < 3)
	ctrl.GlobalEpoch = ctrl.GlobalEpoch + 1 //nolint:gocritic // specgen requires explicit additive assignment.
	ctrl.GlobalMode = "PAUSED"
	actorspec.MapSet(&ctrl.QueuedResumeEpoch, "r1", 0)
	if actorspec.MapGet(ctrl.RunStatus, "r1") == "SUCCEEDED" ||
		actorspec.MapGet(ctrl.RunStatus, "r1") == "FAILED" ||
		actorspec.MapGet(ctrl.RunStatus, "r1") == "QUEUED" {
		actorspec.MapSet(&ctrl.PendingIntent, "r1", "NONE")
		actorspec.MapSet(&ctrl.OpToRunCmd, "r1", "NONE")
	} else {
		actorspec.MapSet(&ctrl.PendingIntent, "r1", "PAUSE")
		actorspec.MapSet(&ctrl.PriorCmd, "r1", actorspec.MapGet(ctrl.OpToRunCmd, "r1"))
		if ctrl.GlobalEpoch == 1 {
			actorspec.MapSet(&ctrl.OpToRunCmd, "r1", "PAUSE1")
		} else {
			actorspec.MapSet(&ctrl.OpToRunCmd, "r1", "PAUSE3")
		}
	}
	actorspec.MapSet(&ctrl.QueuedResumeEpoch, "r2", 0)
	if actorspec.MapGet(ctrl.RunStatus, "r2") == "SUCCEEDED" ||
		actorspec.MapGet(ctrl.RunStatus, "r2") == "FAILED" ||
		actorspec.MapGet(ctrl.RunStatus, "r2") == "QUEUED" {
		actorspec.MapSet(&ctrl.PendingIntent, "r2", "NONE")
		actorspec.MapSet(&ctrl.OpToRunCmd, "r2", "NONE")
	} else {
		actorspec.MapSet(&ctrl.PendingIntent, "r2", "PAUSE")
		actorspec.MapSet(&ctrl.PriorCmd, "r2", actorspec.MapGet(ctrl.OpToRunCmd, "r2"))
		if ctrl.GlobalEpoch == 1 {
			actorspec.MapSet(&ctrl.OpToRunCmd, "r2", "PAUSE1")
		} else {
			actorspec.MapSet(&ctrl.OpToRunCmd, "r2", "PAUSE3")
		}
	}
	return &GlobalControlAck{}
}

// OnGlobalEStop raises the monotonic global epoch, clears any queued resume,
// persists ESTOP for every active run and stamps an epoch-tagged command.
//
//sofa:rpc method=GlobalEStop req=GlobalControlRequest resp=*GlobalControlAck
func OnGlobalEStop(s *actorspec.Ctx, ctrl *OperatorRunGlobalCtrl, dom OperatorRunGlobalDomain, req GlobalControlRequest) *GlobalControlAck {
	s.ScheduleReminder("operator-reconcile", time.Minute)
	s.Require(ctrl.GlobalMode != "ESTOP")
	s.Require(ctrl.GlobalEpoch < 3)
	ctrl.GlobalEpoch = ctrl.GlobalEpoch + 1 //nolint:gocritic // specgen requires explicit additive assignment.
	ctrl.GlobalMode = "ESTOP"
	actorspec.MapSet(&ctrl.QueuedResumeEpoch, "r1", 0)
	if actorspec.MapGet(ctrl.RunStatus, "r1") == "SUCCEEDED" ||
		actorspec.MapGet(ctrl.RunStatus, "r1") == "FAILED" ||
		actorspec.MapGet(ctrl.RunStatus, "r1") == "QUEUED" {
		actorspec.MapSet(&ctrl.PendingIntent, "r1", "NONE")
		actorspec.MapSet(&ctrl.OpToRunCmd, "r1", "NONE")
	} else {
		actorspec.MapSet(&ctrl.PendingIntent, "r1", "ESTOP")
		actorspec.MapSet(&ctrl.PriorCmd, "r1", actorspec.MapGet(ctrl.OpToRunCmd, "r1"))
		if ctrl.GlobalEpoch == 1 { //nolint:gocritic,staticcheck // specgen lowers the epoch chain as ordered branches.
			actorspec.MapSet(&ctrl.OpToRunCmd, "r1", "ESTOP1")
		} else if ctrl.GlobalEpoch == 2 {
			actorspec.MapSet(&ctrl.OpToRunCmd, "r1", "ESTOP2")
		} else {
			actorspec.MapSet(&ctrl.OpToRunCmd, "r1", "ESTOP3")
		}
	}
	actorspec.MapSet(&ctrl.QueuedResumeEpoch, "r2", 0)
	if actorspec.MapGet(ctrl.RunStatus, "r2") == "SUCCEEDED" ||
		actorspec.MapGet(ctrl.RunStatus, "r2") == "FAILED" ||
		actorspec.MapGet(ctrl.RunStatus, "r2") == "QUEUED" {
		actorspec.MapSet(&ctrl.PendingIntent, "r2", "NONE")
		actorspec.MapSet(&ctrl.OpToRunCmd, "r2", "NONE")
	} else {
		actorspec.MapSet(&ctrl.PendingIntent, "r2", "ESTOP")
		actorspec.MapSet(&ctrl.PriorCmd, "r2", actorspec.MapGet(ctrl.OpToRunCmd, "r2"))
		if ctrl.GlobalEpoch == 1 { //nolint:gocritic,staticcheck // specgen lowers the epoch chain as ordered branches.
			actorspec.MapSet(&ctrl.OpToRunCmd, "r2", "ESTOP1")
		} else if ctrl.GlobalEpoch == 2 {
			actorspec.MapSet(&ctrl.OpToRunCmd, "r2", "ESTOP2")
		} else {
			actorspec.MapSet(&ctrl.OpToRunCmd, "r2", "ESTOP3")
		}
	}
	return &GlobalControlAck{}
}

// OnGlobalResume raises the monotonic global epoch, clears the global mode and
// persists RESUME for paused or pausing runs. Resume is only modeled from the
// first PAUSE epoch so the finite revision bound stays within MaxOpIndexRev.
//
//sofa:rpc method=GlobalResume req=GlobalControlRequest resp=*GlobalControlAck
func OnGlobalResume(s *actorspec.Ctx, ctrl *OperatorRunGlobalCtrl, dom OperatorRunGlobalDomain, req GlobalControlRequest) *GlobalControlAck {
	s.ScheduleReminder("operator-reconcile", time.Minute)
	s.Require(ctrl.GlobalMode == "PAUSED")
	s.Require(ctrl.GlobalEpoch == 1)
	ctrl.GlobalEpoch = ctrl.GlobalEpoch + 1 //nolint:gocritic // specgen requires explicit additive assignment.
	ctrl.GlobalMode = "NONE"
	if actorspec.MapGet(ctrl.RunStatus, "r1") == "SUCCEEDED" || //nolint:gocritic // specgen lowers the status chain as ordered branches.
		actorspec.MapGet(ctrl.RunStatus, "r1") == "FAILED" ||
		actorspec.MapGet(ctrl.RunStatus, "r1") == "QUEUED" {
		actorspec.MapSet(&ctrl.PendingIntent, "r1", "NONE")
		actorspec.MapSet(&ctrl.OpToRunCmd, "r1", "NONE")
	} else if actorspec.MapGet(ctrl.RunStatus, "r1") == "PAUSED" ||
		actorspec.MapGet(ctrl.RunStatus, "r1") == "PAUSING" {
		actorspec.MapSet(&ctrl.PendingIntent, "r1", "RESUME")
		actorspec.MapSet(&ctrl.PriorCmd, "r1", actorspec.MapGet(ctrl.OpToRunCmd, "r1"))
		actorspec.MapSet(&ctrl.OpToRunCmd, "r1", "RESUME2")
	} else {
		actorspec.MapSet(&ctrl.PendingIntent, "r1", "NONE")
	}
	if actorspec.MapGet(ctrl.RunStatus, "r2") == "SUCCEEDED" || //nolint:gocritic // specgen lowers the status chain as ordered branches.
		actorspec.MapGet(ctrl.RunStatus, "r2") == "FAILED" ||
		actorspec.MapGet(ctrl.RunStatus, "r2") == "QUEUED" {
		actorspec.MapSet(&ctrl.PendingIntent, "r2", "NONE")
		actorspec.MapSet(&ctrl.OpToRunCmd, "r2", "NONE")
	} else if actorspec.MapGet(ctrl.RunStatus, "r2") == "PAUSED" ||
		actorspec.MapGet(ctrl.RunStatus, "r2") == "PAUSING" {
		actorspec.MapSet(&ctrl.PendingIntent, "r2", "RESUME")
		actorspec.MapSet(&ctrl.PriorCmd, "r2", actorspec.MapGet(ctrl.OpToRunCmd, "r2"))
		actorspec.MapSet(&ctrl.OpToRunCmd, "r2", "RESUME2")
	} else {
		actorspec.MapSet(&ctrl.PendingIntent, "r2", "NONE")
	}
	return &GlobalControlAck{}
}

// OnRunFinishTerminal settles a running run to a sticky terminal outcome. The
// epoch chooses SUCCEEDED or FAILED so both terminal report tokens are
// reachable.
//
//sofa:rpc method=RunFinishTerminal req=RunControlRequest resp=*RunControlAck
func OnRunFinishTerminal(s *actorspec.Ctx, ctrl *OperatorRunGlobalCtrl, dom OperatorRunGlobalDomain, req RunControlRequest) *RunControlAck {
	s.ScheduleReminder("operator-reconcile", time.Minute)
	s.Require(actorspec.MapGet(ctrl.RunStatus, req.Run) == "RUNNING")
	if ctrl.GlobalEpoch == 0 {
		actorspec.MapSet(&ctrl.RunStatus, req.Run, "SUCCEEDED")
		actorspec.MapSet(&ctrl.TerminalOutcome, req.Run, "SUCCEEDED")
		actorspec.MapSet(&ctrl.OutboxReport, req.Run, "SUCCEEDED6")
	} else {
		actorspec.MapSet(&ctrl.RunStatus, req.Run, "FAILED")
		actorspec.MapSet(&ctrl.TerminalOutcome, req.Run, "FAILED")
		actorspec.MapSet(&ctrl.OutboxReport, req.Run, "FAILED6")
	}
	actorspec.MapSet(&ctrl.PauseSource, req.Run, "NONE")
	actorspec.MapSet(&ctrl.PendingIntent, req.Run, "NONE")
	actorspec.MapSet(&ctrl.QueuedResumeEpoch, req.Run, 0)
	actorspec.MapSet(&ctrl.AppliedEpoch, req.Run, ctrl.GlobalEpoch)
	actorspec.MapSet(&ctrl.OpToRunCmd, req.Run, "NONE")
	actorspec.MapSet(&ctrl.PriorCmd, req.Run, "NONE")
	actorspec.MapSet(&ctrl.PriorOutbox, req.Run, "NONE")
	return &RunControlAck{}
}

// OnCrashRestart models an OperatorActor crash/restart: the volatile in-flight
// command slots are lost while durable pending intents and report tokens
// survive. The fair reconcile actions re-drive the persisted intents.
//
//sofa:rpc method=CrashRestart req=ReminderRequest resp=*GlobalControlAck
func OnCrashRestart(s *actorspec.Ctx, ctrl *OperatorRunGlobalCtrl, dom OperatorRunGlobalDomain, req ReminderRequest) *GlobalControlAck {
	s.Require(ctrl.CrashCount < 1)
	ctrl.CrashCount = ctrl.CrashCount + 1 //nolint:gocritic // specgen requires explicit additive assignment.
	actorspec.MapSet(&ctrl.OpToRunCmd, "r1", "NONE")
	actorspec.MapSet(&ctrl.OpToRunCmd, "r2", "NONE")
	s.ScheduleReminder("operator-reconcile", time.Minute)
	return &GlobalControlAck{}
}

// OnDeliverOpToRunCmdR1 delivers the epoch-stamped in-flight command to r1.
// A command applies only when its token epoch equals the current global epoch,
// is newer than the run's applied epoch and matches the durable pending intent.
//
//sofa:rpc method=DeliverOpToRunCmdR1 req=ReminderRequest resp=*RunControlAck reminder=operator-reconcile
func OnDeliverOpToRunCmdR1(s *actorspec.Ctx, ctrl *OperatorRunGlobalCtrl, dom OperatorRunGlobalDomain, req ReminderRequest) *RunControlAck {
	s.ScheduleReminder("operator-reconcile", time.Minute)
	cmd := actorspec.MapGet(ctrl.OpToRunCmd, "r1")
	s.Require(cmd != "NONE")
	applied := actorspec.MapGet(ctrl.AppliedEpoch, "r1")
	pending := actorspec.MapGet(ctrl.PendingIntent, "r1")
	if (cmd == "PAUSE1" && ctrl.GlobalEpoch == 1 && 1 > applied && pending == "PAUSE") ||
		(cmd == "PAUSE3" && ctrl.GlobalEpoch == 3 && 3 > applied && pending == "PAUSE") ||
		(cmd == "ESTOP1" && ctrl.GlobalEpoch == 1 && 1 > applied && pending == "ESTOP") ||
		(cmd == "ESTOP2" && ctrl.GlobalEpoch == 2 && 2 > applied && pending == "ESTOP") ||
		(cmd == "ESTOP3" && ctrl.GlobalEpoch == 3 && 3 > applied && pending == "ESTOP") ||
		(cmd == "RESUME2" && ctrl.GlobalEpoch == 2 && 2 > applied && pending == "RESUME") {
		actorspec.MapSet(&ctrl.OpToRunCmd, "r1", "NONE")
		actorspec.MapSet(&ctrl.PriorCmd, "r1", cmd)
		if actorspec.MapGet(ctrl.RunStatus, "r1") == "SUCCEEDED" || actorspec.MapGet(ctrl.RunStatus, "r1") == "FAILED" {
			actorspec.MapSet(&ctrl.PendingIntent, "r1", "NONE")
		} else {
			actorspec.MapSet(&ctrl.AppliedEpoch, "r1", ctrl.GlobalEpoch)
			actorspec.MapSet(&ctrl.PendingIntent, "r1", "NONE")
			if cmd == "RESUME2" { //nolint:gocritic,staticcheck // specgen lowers the command dispatch chain as ordered branches.
				if actorspec.MapGet(ctrl.RunStatus, "r1") == "PAUSED" { //nolint:gocritic // specgen lowers the status chain as ordered branches.
					actorspec.MapSet(&ctrl.RunStatus, "r1", "RUNNING")
					actorspec.MapSet(&ctrl.PauseSource, "r1", "NONE")
					actorspec.MapSet(&ctrl.QueuedResumeEpoch, "r1", 0)
					actorspec.MapSet(&ctrl.PriorOutbox, "r1", "NONE")
					actorspec.MapSet(&ctrl.OutboxReport, "r1", "RUNNING4")
				} else if actorspec.MapGet(ctrl.RunStatus, "r1") == "PAUSING" {
					actorspec.MapSet(&ctrl.QueuedResumeEpoch, "r1", ctrl.GlobalEpoch+1)
				} else {
					actorspec.MapSet(&ctrl.QueuedResumeEpoch, "r1", 0)
				}
			} else if cmd == "ESTOP1" || cmd == "ESTOP2" || cmd == "ESTOP3" {
				if actorspec.MapGet(ctrl.RunStatus, "r1") != "QUEUED" {
					actorspec.MapSet(&ctrl.RunStatus, "r1", "PAUSED")
					actorspec.MapSet(&ctrl.PauseSource, "r1", "ESTOP")
					actorspec.MapSet(&ctrl.QueuedResumeEpoch, "r1", 0)
					actorspec.MapSet(&ctrl.PriorOutbox, "r1", "NONE")
					if actorspec.MapGet(ctrl.OutboxReport, "r1") == "RUNNING4" || actorspec.MapGet(ctrl.OutboxReport, "r1") == "PAUSING5" {
						actorspec.MapSet(&ctrl.OutboxReport, "r1", "PAUSED5")
					} else if actorspec.MapGet(ctrl.OutboxReport, "r1") == "PAUSING2" || actorspec.MapGet(ctrl.OutboxReport, "r1") == "PAUSED3" {
						actorspec.MapSet(&ctrl.OutboxReport, "r1", "PAUSED3")
					}
				}
			} else {
				if actorspec.MapGet(ctrl.RunStatus, "r1") == "RUNNING" { //nolint:gocritic // specgen lowers the status chain as ordered branches.
					actorspec.MapSet(&ctrl.RunStatus, "r1", "PAUSING")
					actorspec.MapSet(&ctrl.PauseSource, "r1", "GLOBAL")
					actorspec.MapSet(&ctrl.QueuedResumeEpoch, "r1", 0)
					actorspec.MapSet(&ctrl.PriorOutbox, "r1", "NONE")
					if actorspec.MapGet(ctrl.OutboxReport, "r1") == "RUNNING4" {
						actorspec.MapSet(&ctrl.OutboxReport, "r1", "PAUSING5")
					} else {
						actorspec.MapSet(&ctrl.OutboxReport, "r1", "PAUSING2")
					}
				} else if actorspec.MapGet(ctrl.RunStatus, "r1") == "PAUSING" {
					actorspec.MapSet(&ctrl.PauseSource, "r1", "GLOBAL")
					actorspec.MapSet(&ctrl.QueuedResumeEpoch, "r1", 0)
				} else if actorspec.MapGet(ctrl.RunStatus, "r1") == "PAUSED" {
					actorspec.MapSet(&ctrl.PauseSource, "r1", "GLOBAL")
					actorspec.MapSet(&ctrl.QueuedResumeEpoch, "r1", 0)
					if actorspec.MapGet(ctrl.OutboxReport, "r1") == "RUNNING4" {
						actorspec.MapSet(&ctrl.OutboxReport, "r1", "PAUSED5")
					} else if actorspec.MapGet(ctrl.OutboxReport, "r1") == "PAUSING2" {
						actorspec.MapSet(&ctrl.OutboxReport, "r1", "PAUSED3")
					}
				}
			}
		}
	} else {
		actorspec.MapSet(&ctrl.OpToRunCmd, "r1", "NONE")
		actorspec.MapSet(&ctrl.PriorCmd, "r1", cmd)
	}
	return &RunControlAck{}
}

// OnDeliverOpToRunCmdR2 delivers the epoch-stamped in-flight command to r2 with
// the same epoch, applied-epoch and pending-intent fences as r1.
//
//sofa:rpc method=DeliverOpToRunCmdR2 req=ReminderRequest resp=*RunControlAck reminder=operator-reconcile
func OnDeliverOpToRunCmdR2(s *actorspec.Ctx, ctrl *OperatorRunGlobalCtrl, dom OperatorRunGlobalDomain, req ReminderRequest) *RunControlAck {
	s.ScheduleReminder("operator-reconcile", time.Minute)
	cmd := actorspec.MapGet(ctrl.OpToRunCmd, "r2")
	s.Require(cmd != "NONE")
	applied := actorspec.MapGet(ctrl.AppliedEpoch, "r2")
	pending := actorspec.MapGet(ctrl.PendingIntent, "r2")
	if (cmd == "PAUSE1" && ctrl.GlobalEpoch == 1 && 1 > applied && pending == "PAUSE") ||
		(cmd == "PAUSE3" && ctrl.GlobalEpoch == 3 && 3 > applied && pending == "PAUSE") ||
		(cmd == "ESTOP1" && ctrl.GlobalEpoch == 1 && 1 > applied && pending == "ESTOP") ||
		(cmd == "ESTOP2" && ctrl.GlobalEpoch == 2 && 2 > applied && pending == "ESTOP") ||
		(cmd == "ESTOP3" && ctrl.GlobalEpoch == 3 && 3 > applied && pending == "ESTOP") ||
		(cmd == "RESUME2" && ctrl.GlobalEpoch == 2 && 2 > applied && pending == "RESUME") {
		actorspec.MapSet(&ctrl.OpToRunCmd, "r2", "NONE")
		actorspec.MapSet(&ctrl.PriorCmd, "r2", cmd)
		if actorspec.MapGet(ctrl.RunStatus, "r2") == "SUCCEEDED" || actorspec.MapGet(ctrl.RunStatus, "r2") == "FAILED" {
			actorspec.MapSet(&ctrl.PendingIntent, "r2", "NONE")
		} else {
			actorspec.MapSet(&ctrl.AppliedEpoch, "r2", ctrl.GlobalEpoch)
			actorspec.MapSet(&ctrl.PendingIntent, "r2", "NONE")
			if cmd == "RESUME2" { //nolint:gocritic,staticcheck // specgen lowers the command dispatch chain as ordered branches.
				if actorspec.MapGet(ctrl.RunStatus, "r2") == "PAUSED" { //nolint:gocritic // specgen lowers the status chain as ordered branches.
					actorspec.MapSet(&ctrl.RunStatus, "r2", "RUNNING")
					actorspec.MapSet(&ctrl.PauseSource, "r2", "NONE")
					actorspec.MapSet(&ctrl.QueuedResumeEpoch, "r2", 0)
					actorspec.MapSet(&ctrl.PriorOutbox, "r2", "NONE")
					actorspec.MapSet(&ctrl.OutboxReport, "r2", "RUNNING4")
				} else if actorspec.MapGet(ctrl.RunStatus, "r2") == "PAUSING" {
					actorspec.MapSet(&ctrl.QueuedResumeEpoch, "r2", ctrl.GlobalEpoch+1)
				} else {
					actorspec.MapSet(&ctrl.QueuedResumeEpoch, "r2", 0)
				}
			} else if cmd == "ESTOP1" || cmd == "ESTOP2" || cmd == "ESTOP3" {
				if actorspec.MapGet(ctrl.RunStatus, "r2") != "QUEUED" {
					actorspec.MapSet(&ctrl.RunStatus, "r2", "PAUSED")
					actorspec.MapSet(&ctrl.PauseSource, "r2", "ESTOP")
					actorspec.MapSet(&ctrl.QueuedResumeEpoch, "r2", 0)
					actorspec.MapSet(&ctrl.PriorOutbox, "r2", "NONE")
					if actorspec.MapGet(ctrl.OutboxReport, "r2") == "RUNNING4" || actorspec.MapGet(ctrl.OutboxReport, "r2") == "PAUSING5" {
						actorspec.MapSet(&ctrl.OutboxReport, "r2", "PAUSED5")
					} else if actorspec.MapGet(ctrl.OutboxReport, "r2") == "PAUSING2" || actorspec.MapGet(ctrl.OutboxReport, "r2") == "PAUSED3" {
						actorspec.MapSet(&ctrl.OutboxReport, "r2", "PAUSED3")
					}
				}
			} else {
				if actorspec.MapGet(ctrl.RunStatus, "r2") == "RUNNING" { //nolint:gocritic // specgen lowers the status chain as ordered branches.
					actorspec.MapSet(&ctrl.RunStatus, "r2", "PAUSING")
					actorspec.MapSet(&ctrl.PauseSource, "r2", "GLOBAL")
					actorspec.MapSet(&ctrl.QueuedResumeEpoch, "r2", 0)
					actorspec.MapSet(&ctrl.PriorOutbox, "r2", "NONE")
					if actorspec.MapGet(ctrl.OutboxReport, "r2") == "RUNNING4" {
						actorspec.MapSet(&ctrl.OutboxReport, "r2", "PAUSING5")
					} else {
						actorspec.MapSet(&ctrl.OutboxReport, "r2", "PAUSING2")
					}
				} else if actorspec.MapGet(ctrl.RunStatus, "r2") == "PAUSING" {
					actorspec.MapSet(&ctrl.PauseSource, "r2", "GLOBAL")
					actorspec.MapSet(&ctrl.QueuedResumeEpoch, "r2", 0)
				} else if actorspec.MapGet(ctrl.RunStatus, "r2") == "PAUSED" {
					actorspec.MapSet(&ctrl.PauseSource, "r2", "GLOBAL")
					actorspec.MapSet(&ctrl.QueuedResumeEpoch, "r2", 0)
					if actorspec.MapGet(ctrl.OutboxReport, "r2") == "RUNNING4" {
						actorspec.MapSet(&ctrl.OutboxReport, "r2", "PAUSED5")
					} else if actorspec.MapGet(ctrl.OutboxReport, "r2") == "PAUSING2" {
						actorspec.MapSet(&ctrl.OutboxReport, "r2", "PAUSED3")
					}
				}
			}
		}
	} else {
		actorspec.MapSet(&ctrl.OpToRunCmd, "r2", "NONE")
		actorspec.MapSet(&ctrl.PriorCmd, "r2", cmd)
	}
	return &RunControlAck{}
}

// OnReplayPriorCmdR1 replays the bounded retained prior command slot for r1.
// The AppliedEpoch and current-epoch fences make a stale replay a no-op.
//
//sofa:rpc method=ReplayPriorCmdR1 req=ReminderRequest resp=*RunControlAck reminder=operator-reconcile
func OnReplayPriorCmdR1(s *actorspec.Ctx, ctrl *OperatorRunGlobalCtrl, dom OperatorRunGlobalDomain, req ReminderRequest) *RunControlAck {
	s.ScheduleReminder("operator-reconcile", time.Minute)
	prior := actorspec.MapGet(ctrl.PriorCmd, "r1")
	s.Require(prior != "NONE")
	s.Require(actorspec.MapGet(ctrl.RunStatus, "r1") != "SUCCEEDED" && actorspec.MapGet(ctrl.RunStatus, "r1") != "FAILED")
	applied := actorspec.MapGet(ctrl.AppliedEpoch, "r1")
	if prior == "PAUSE1" && ctrl.GlobalEpoch == 1 && 1 > applied {
		if applied >= 1 || ctrl.GlobalEpoch != 1 {
			ctrl.StaleReplayViolation = "STALE"
		}
		actorspec.MapSet(&ctrl.AppliedEpoch, "r1", 1)
		actorspec.MapSet(&ctrl.PendingIntent, "r1", "NONE")
		actorspec.MapSet(&ctrl.PriorCmd, "r1", "NONE")
		actorspec.MapSet(&ctrl.RunStatus, "r1", "PAUSING")
		actorspec.MapSet(&ctrl.PauseSource, "r1", "GLOBAL")
		actorspec.MapSet(&ctrl.QueuedResumeEpoch, "r1", 0)
		actorspec.MapSet(&ctrl.OutboxReport, "r1", "PAUSING2")
	} else {
		actorspec.MapSet(&ctrl.PriorCmd, "r1", "NONE")
	}
	return &RunControlAck{}
}

// OnRunSettlePausedR1 settles a PAUSING run to PAUSED, or consumes a still
// current queued resume. The prior PAUSING report is retained for late-delivery
// checking.
//
//sofa:rpc method=RunSettlePausedR1 req=ReminderRequest resp=*RunControlAck reminder=operator-reconcile
func OnRunSettlePausedR1(s *actorspec.Ctx, ctrl *OperatorRunGlobalCtrl, dom OperatorRunGlobalDomain, req ReminderRequest) *RunControlAck {
	s.ScheduleReminder("operator-reconcile", time.Minute)
	s.Require(actorspec.MapGet(ctrl.RunStatus, "r1") == "PAUSING")
	queued := actorspec.MapGet(ctrl.QueuedResumeEpoch, "r1")
	if queued != 0 && ctrl.GlobalMode == "NONE" && queued == ctrl.GlobalEpoch+1 {
		actorspec.MapSet(&ctrl.RunStatus, "r1", "RUNNING")
		actorspec.MapSet(&ctrl.PauseSource, "r1", "NONE")
		actorspec.MapSet(&ctrl.QueuedResumeEpoch, "r1", 0)
		actorspec.MapSet(&ctrl.AppliedEpoch, "r1", ctrl.GlobalEpoch)
		actorspec.MapSet(&ctrl.PriorOutbox, "r1", actorspec.MapGet(ctrl.OutboxReport, "r1"))
		actorspec.MapSet(&ctrl.OutboxReport, "r1", "RUNNING4")
	} else {
		actorspec.MapSet(&ctrl.RunStatus, "r1", "PAUSED")
		actorspec.MapSet(&ctrl.QueuedResumeEpoch, "r1", 0)
		actorspec.MapSet(&ctrl.PriorOutbox, "r1", actorspec.MapGet(ctrl.OutboxReport, "r1"))
		if actorspec.MapGet(ctrl.OutboxReport, "r1") == "PAUSING5" {
			actorspec.MapSet(&ctrl.OutboxReport, "r1", "PAUSED6")
		} else {
			actorspec.MapSet(&ctrl.OutboxReport, "r1", "PAUSED3")
		}
	}
	return &RunControlAck{}
}

// OnRunSettlePausedR2 settles a PAUSING run to PAUSED with the same queued
// resume and prior-report semantics as r1.
//
//sofa:rpc method=RunSettlePausedR2 req=ReminderRequest resp=*RunControlAck reminder=operator-reconcile
func OnRunSettlePausedR2(s *actorspec.Ctx, ctrl *OperatorRunGlobalCtrl, dom OperatorRunGlobalDomain, req ReminderRequest) *RunControlAck {
	s.ScheduleReminder("operator-reconcile", time.Minute)
	s.Require(actorspec.MapGet(ctrl.RunStatus, "r2") == "PAUSING")
	queued := actorspec.MapGet(ctrl.QueuedResumeEpoch, "r2")
	if queued != 0 && ctrl.GlobalMode == "NONE" && queued == ctrl.GlobalEpoch+1 {
		actorspec.MapSet(&ctrl.RunStatus, "r2", "RUNNING")
		actorspec.MapSet(&ctrl.PauseSource, "r2", "NONE")
		actorspec.MapSet(&ctrl.QueuedResumeEpoch, "r2", 0)
		actorspec.MapSet(&ctrl.AppliedEpoch, "r2", ctrl.GlobalEpoch)
		actorspec.MapSet(&ctrl.PriorOutbox, "r2", actorspec.MapGet(ctrl.OutboxReport, "r2"))
		actorspec.MapSet(&ctrl.OutboxReport, "r2", "RUNNING4")
	} else {
		actorspec.MapSet(&ctrl.RunStatus, "r2", "PAUSED")
		actorspec.MapSet(&ctrl.QueuedResumeEpoch, "r2", 0)
		actorspec.MapSet(&ctrl.PriorOutbox, "r2", actorspec.MapGet(ctrl.OutboxReport, "r2"))
		if actorspec.MapGet(ctrl.OutboxReport, "r2") == "PAUSING5" {
			actorspec.MapSet(&ctrl.OutboxReport, "r2", "PAUSED6")
		} else {
			actorspec.MapSet(&ctrl.OutboxReport, "r2", "PAUSED3")
		}
	}
	return &RunControlAck{}
}

// OnDrainRunToOpOutboxR1 delivers the durable report token for r1 to the
// OperatorActor index using a strict revision guard.
//
//sofa:rpc method=DrainRunToOpOutboxR1 req=ReminderRequest resp=*RunControlAck reminder=operator-reconcile
func OnDrainRunToOpOutboxR1(s *actorspec.Ctx, ctrl *OperatorRunGlobalCtrl, dom OperatorRunGlobalDomain, req ReminderRequest) *RunControlAck {
	s.ScheduleReminder("operator-reconcile", time.Minute)
	report := actorspec.MapGet(ctrl.OutboxReport, "r1")
	s.Require(report != "NONE")
	rev := actorspec.MapGet(ctrl.OpIndexRev, "r1")
	if report == "RUNNING1" { //nolint:gocritic,staticcheck // specgen lowers the revision guard chain as ordered branches.
		if 1 > rev {
			actorspec.MapSet(&ctrl.OpIndex, "r1", "RUNNING")
			actorspec.MapSet(&ctrl.OpIndexRev, "r1", 1)
			actorspec.MapSet(&ctrl.IndexSettled, "r1", false)
		}
	} else if report == "PAUSING2" {
		if 2 > rev {
			actorspec.MapSet(&ctrl.OpIndex, "r1", "PAUSING")
			actorspec.MapSet(&ctrl.OpIndexRev, "r1", 2)
			actorspec.MapSet(&ctrl.IndexSettled, "r1", false)
		}
	} else if report == "PAUSED3" {
		if 3 > rev {
			actorspec.MapSet(&ctrl.OpIndex, "r1", "PAUSED")
			actorspec.MapSet(&ctrl.OpIndexRev, "r1", 3)
		}
		actorspec.MapSet(&ctrl.IndexSettled, "r1", true)
	} else if report == "RUNNING4" {
		if 4 > rev {
			actorspec.MapSet(&ctrl.OpIndex, "r1", "RUNNING")
			actorspec.MapSet(&ctrl.OpIndexRev, "r1", 4)
			actorspec.MapSet(&ctrl.IndexSettled, "r1", false)
		}
	} else if report == "PAUSING5" {
		if 5 > rev {
			actorspec.MapSet(&ctrl.OpIndex, "r1", "PAUSING")
			actorspec.MapSet(&ctrl.OpIndexRev, "r1", 5)
			actorspec.MapSet(&ctrl.IndexSettled, "r1", false)
		}
	} else if report == "PAUSED5" {
		if 5 > rev {
			actorspec.MapSet(&ctrl.OpIndex, "r1", "PAUSED")
			actorspec.MapSet(&ctrl.OpIndexRev, "r1", 5)
		}
		actorspec.MapSet(&ctrl.IndexSettled, "r1", true)
	} else if report == "PAUSED6" {
		if 6 > rev {
			actorspec.MapSet(&ctrl.OpIndex, "r1", "PAUSED")
			actorspec.MapSet(&ctrl.OpIndexRev, "r1", 6)
		}
		actorspec.MapSet(&ctrl.IndexSettled, "r1", true)
	} else if report == "SUCCEEDED6" {
		if 6 > rev {
			actorspec.MapSet(&ctrl.OpIndex, "r1", "SUCCEEDED")
			actorspec.MapSet(&ctrl.OpIndexRev, "r1", 6)
			actorspec.MapSet(&ctrl.IndexSettled, "r1", false)
		}
	} else if report == "FAILED6" {
		if 6 > rev {
			actorspec.MapSet(&ctrl.OpIndex, "r1", "FAILED")
			actorspec.MapSet(&ctrl.OpIndexRev, "r1", 6)
			actorspec.MapSet(&ctrl.IndexSettled, "r1", false)
		}
	}
	return &RunControlAck{}
}

// OnDrainRunToOpOutboxR2 delivers the durable report token for r2 with the same
// strict revision guard.
//
//sofa:rpc method=DrainRunToOpOutboxR2 req=ReminderRequest resp=*RunControlAck reminder=operator-reconcile
func OnDrainRunToOpOutboxR2(s *actorspec.Ctx, ctrl *OperatorRunGlobalCtrl, dom OperatorRunGlobalDomain, req ReminderRequest) *RunControlAck {
	s.ScheduleReminder("operator-reconcile", time.Minute)
	report := actorspec.MapGet(ctrl.OutboxReport, "r2")
	s.Require(report != "NONE")
	rev := actorspec.MapGet(ctrl.OpIndexRev, "r2")
	if report == "RUNNING1" { //nolint:gocritic,staticcheck // specgen lowers the revision guard chain as ordered branches.
		if 1 > rev {
			actorspec.MapSet(&ctrl.OpIndex, "r2", "RUNNING")
			actorspec.MapSet(&ctrl.OpIndexRev, "r2", 1)
			actorspec.MapSet(&ctrl.IndexSettled, "r2", false)
		}
	} else if report == "PAUSING2" {
		if 2 > rev {
			actorspec.MapSet(&ctrl.OpIndex, "r2", "PAUSING")
			actorspec.MapSet(&ctrl.OpIndexRev, "r2", 2)
			actorspec.MapSet(&ctrl.IndexSettled, "r2", false)
		}
	} else if report == "PAUSED3" {
		if 3 > rev {
			actorspec.MapSet(&ctrl.OpIndex, "r2", "PAUSED")
			actorspec.MapSet(&ctrl.OpIndexRev, "r2", 3)
		}
		actorspec.MapSet(&ctrl.IndexSettled, "r2", true)
	} else if report == "RUNNING4" {
		if 4 > rev {
			actorspec.MapSet(&ctrl.OpIndex, "r2", "RUNNING")
			actorspec.MapSet(&ctrl.OpIndexRev, "r2", 4)
			actorspec.MapSet(&ctrl.IndexSettled, "r2", false)
		}
	} else if report == "PAUSING5" {
		if 5 > rev {
			actorspec.MapSet(&ctrl.OpIndex, "r2", "PAUSING")
			actorspec.MapSet(&ctrl.OpIndexRev, "r2", 5)
			actorspec.MapSet(&ctrl.IndexSettled, "r2", false)
		}
	} else if report == "PAUSED5" {
		if 5 > rev {
			actorspec.MapSet(&ctrl.OpIndex, "r2", "PAUSED")
			actorspec.MapSet(&ctrl.OpIndexRev, "r2", 5)
		}
		actorspec.MapSet(&ctrl.IndexSettled, "r2", true)
	} else if report == "PAUSED6" {
		if 6 > rev {
			actorspec.MapSet(&ctrl.OpIndex, "r2", "PAUSED")
			actorspec.MapSet(&ctrl.OpIndexRev, "r2", 6)
		}
		actorspec.MapSet(&ctrl.IndexSettled, "r2", true)
	} else if report == "SUCCEEDED6" {
		if 6 > rev {
			actorspec.MapSet(&ctrl.OpIndex, "r2", "SUCCEEDED")
			actorspec.MapSet(&ctrl.OpIndexRev, "r2", 6)
			actorspec.MapSet(&ctrl.IndexSettled, "r2", false)
		}
	} else if report == "FAILED6" {
		if 6 > rev {
			actorspec.MapSet(&ctrl.OpIndex, "r2", "FAILED")
			actorspec.MapSet(&ctrl.OpIndexRev, "r2", 6)
			actorspec.MapSet(&ctrl.IndexSettled, "r2", false)
		}
	}
	return &RunControlAck{}
}

// OnDrainPriorOutboxR1 delivers the bounded retained prior PAUSING report for
// r1. Its revision guard prevents a delayed PAUSING2 from regressing a settled
// PAUSED index.
//
//sofa:rpc method=DrainPriorOutboxR1 req=ReminderRequest resp=*RunControlAck reminder=operator-reconcile
func OnDrainPriorOutboxR1(s *actorspec.Ctx, ctrl *OperatorRunGlobalCtrl, dom OperatorRunGlobalDomain, req ReminderRequest) *RunControlAck {
	s.ScheduleReminder("operator-reconcile", time.Minute)
	prior := actorspec.MapGet(ctrl.PriorOutbox, "r1")
	s.Require(prior != "NONE")
	if prior == "PAUSING2" { //nolint:staticcheck // specgen lowers the revision guard chain as ordered branches.
		if 2 > actorspec.MapGet(ctrl.OpIndexRev, "r1") {
			actorspec.MapSet(&ctrl.OpIndex, "r1", "PAUSING")
			actorspec.MapSet(&ctrl.OpIndexRev, "r1", 2)
			actorspec.MapSet(&ctrl.IndexSettled, "r1", false)
		}
	} else if prior == "PAUSING5" {
		if 5 > actorspec.MapGet(ctrl.OpIndexRev, "r1") {
			actorspec.MapSet(&ctrl.OpIndex, "r1", "PAUSING")
			actorspec.MapSet(&ctrl.OpIndexRev, "r1", 5)
			actorspec.MapSet(&ctrl.IndexSettled, "r1", false)
		}
	}
	actorspec.MapSet(&ctrl.PriorOutbox, "r1", "NONE")
	return &RunControlAck{}
}

// OnReconcileRedriveR1 re-drives the durable pending intent for r1 after a
// crash dropped the volatile command slot.
//
//sofa:rpc method=ReconcileRedriveR1 req=ReminderRequest resp=*GlobalControlAck reminder=operator-reconcile
func OnReconcileRedriveR1(s *actorspec.Ctx, ctrl *OperatorRunGlobalCtrl, dom OperatorRunGlobalDomain, req ReminderRequest) *GlobalControlAck {
	s.ScheduleReminder("operator-reconcile", time.Minute)
	s.Require(actorspec.MapGet(ctrl.OpToRunCmd, "r1") == "NONE")
	s.Require(actorspec.MapGet(ctrl.PendingIntent, "r1") != "NONE")
	s.Require(actorspec.MapGet(ctrl.AppliedEpoch, "r1") < ctrl.GlobalEpoch)
	s.Require(actorspec.MapGet(ctrl.RunStatus, "r1") != "SUCCEEDED" && actorspec.MapGet(ctrl.RunStatus, "r1") != "FAILED")
	if actorspec.MapGet(ctrl.PendingIntent, "r1") == "PAUSE" { //nolint:gocritic // specgen lowers the pending intent chain as ordered branches.
		if ctrl.GlobalEpoch == 1 {
			actorspec.MapSet(&ctrl.OpToRunCmd, "r1", "PAUSE1")
		} else {
			actorspec.MapSet(&ctrl.OpToRunCmd, "r1", "PAUSE3")
		}
	} else if actorspec.MapGet(ctrl.PendingIntent, "r1") == "ESTOP" {
		if ctrl.GlobalEpoch == 1 { //nolint:gocritic,staticcheck // specgen lowers the epoch chain as ordered branches.
			actorspec.MapSet(&ctrl.OpToRunCmd, "r1", "ESTOP1")
		} else if ctrl.GlobalEpoch == 2 {
			actorspec.MapSet(&ctrl.OpToRunCmd, "r1", "ESTOP2")
		} else {
			actorspec.MapSet(&ctrl.OpToRunCmd, "r1", "ESTOP3")
		}
	} else if actorspec.MapGet(ctrl.PendingIntent, "r1") == "RESUME" {
		actorspec.MapSet(&ctrl.OpToRunCmd, "r1", "RESUME2")
	}
	return &GlobalControlAck{}
}

// OnReconcileRedriveR2 re-drives the durable pending intent for r2 after a
// crash dropped the volatile command slot.
//
//sofa:rpc method=ReconcileRedriveR2 req=ReminderRequest resp=*GlobalControlAck reminder=operator-reconcile
func OnReconcileRedriveR2(s *actorspec.Ctx, ctrl *OperatorRunGlobalCtrl, dom OperatorRunGlobalDomain, req ReminderRequest) *GlobalControlAck {
	s.ScheduleReminder("operator-reconcile", time.Minute)
	s.Require(actorspec.MapGet(ctrl.OpToRunCmd, "r2") == "NONE")
	s.Require(actorspec.MapGet(ctrl.PendingIntent, "r2") != "NONE")
	s.Require(actorspec.MapGet(ctrl.AppliedEpoch, "r2") < ctrl.GlobalEpoch)
	s.Require(actorspec.MapGet(ctrl.RunStatus, "r2") != "SUCCEEDED" && actorspec.MapGet(ctrl.RunStatus, "r2") != "FAILED")
	if actorspec.MapGet(ctrl.PendingIntent, "r2") == "PAUSE" { //nolint:gocritic // specgen lowers the pending intent chain as ordered branches.
		if ctrl.GlobalEpoch == 1 {
			actorspec.MapSet(&ctrl.OpToRunCmd, "r2", "PAUSE1")
		} else {
			actorspec.MapSet(&ctrl.OpToRunCmd, "r2", "PAUSE3")
		}
	} else if actorspec.MapGet(ctrl.PendingIntent, "r2") == "ESTOP" {
		if ctrl.GlobalEpoch == 1 { //nolint:gocritic,staticcheck // specgen lowers the epoch chain as ordered branches.
			actorspec.MapSet(&ctrl.OpToRunCmd, "r2", "ESTOP1")
		} else if ctrl.GlobalEpoch == 2 {
			actorspec.MapSet(&ctrl.OpToRunCmd, "r2", "ESTOP2")
		} else {
			actorspec.MapSet(&ctrl.OpToRunCmd, "r2", "ESTOP3")
		}
	} else if actorspec.MapGet(ctrl.PendingIntent, "r2") == "RESUME" {
		actorspec.MapSet(&ctrl.OpToRunCmd, "r2", "RESUME2")
	}
	return &GlobalControlAck{}
}

// OnStutter models environment stuttering so bounded states are not reported as
// deadlocks. It changes no state and is intentionally unfair.
//
//sofa:rpc method=Stutter req=GlobalControlRequest resp=*GlobalControlAck
func OnStutter(s *actorspec.Ctx, ctrl *OperatorRunGlobalCtrl, dom OperatorRunGlobalDomain, req GlobalControlRequest) *GlobalControlAck {
	return &GlobalControlAck{}
}

// Inv_NoAdmissionUnderGlobalLock asserts no run is admitted while global mode
// is locked. It is named distinctly from Operator's Inv_NoAdmissionUnderLock to
// avoid a package-scope Go identifier collision while keeping the operator
// model's established invariant name intact.
func Inv_NoAdmissionUnderGlobalLock(ctrl *OperatorRunGlobalCtrl) bool {
	return ctrl.AdmissionViolation == "NONE"
}

// Inv_StaleReplayCannotRegressEpoch asserts every applied epoch stays bounded
// by the current global epoch, a newer global epoch left a PAUSING run with a
// pending command, a stale PriorCmd replay can never regress a settled run back
// into PAUSING, and the explicit stale-replay witness stays clear.
func Inv_StaleReplayCannotRegressEpoch(ctrl *OperatorRunGlobalCtrl) bool {
	return ctrl.StaleReplayViolation == "NONE" &&
		actorspec.MapForAll(ctrl.AppliedEpoch, func(run string, ep uint64) bool {
			return ep <= ctrl.GlobalEpoch &&
				actorspec.Implies(actorspec.MapGet(ctrl.RunStatus, run) == "PAUSING" &&
					actorspec.MapGet(ctrl.OutboxReport, run) == "PAUSING2" &&
					ep < ctrl.GlobalEpoch,
					actorspec.MapGet(ctrl.PendingIntent, run) != "NONE") &&
				actorspec.Implies(actorspec.MapGet(ctrl.RunStatus, run) == "PAUSING" &&
					actorspec.MapGet(ctrl.OutboxReport, run) == "PAUSING2",
					!actorspec.MapGet(ctrl.IndexSettled, run))
		})
}

// Inv_TerminalImmutableAcrossGlobalControl asserts terminal runs preserve
// their exact outcome and are never targeted by a later global intent.
func Inv_TerminalImmutableAcrossGlobalControl(ctrl *OperatorRunGlobalCtrl) bool {
	return actorspec.MapForAll(ctrl.RunStatus, func(run, status string) bool {
		return actorspec.Implies(status == "SUCCEEDED" || status == "FAILED",
			actorspec.MapGet(ctrl.TerminalOutcome, run) == status &&
				actorspec.MapGet(ctrl.PendingIntent, run) == "NONE" &&
				actorspec.MapGet(ctrl.QueuedResumeEpoch, run) == 0)
	})
}

// Inv_IndexRevMonotonic asserts a settled PAUSED index never regresses below
// revision 3, keeps PAUSED status while settled, and never pairs revision 3
// with a regressed PAUSING status when a delayed older report arrives.
func Inv_IndexRevMonotonic(ctrl *OperatorRunGlobalCtrl) bool {
	return actorspec.MapForAll(ctrl.IndexSettled, func(run string, settled bool) bool {
		return actorspec.Implies(settled,
			actorspec.MapGet(ctrl.OpIndexRev, run) >= 3 &&
				actorspec.MapGet(ctrl.OpIndex, run) == "PAUSED")
	}) && actorspec.MapForAll(ctrl.OpIndexRev, func(run string, rev uint64) bool {
		return actorspec.Implies(rev == 1, actorspec.MapGet(ctrl.OpIndex, run) == "RUNNING") &&
			actorspec.Implies(rev == 2, actorspec.MapGet(ctrl.OpIndex, run) == "PAUSING") &&
			actorspec.Implies(rev == 3, actorspec.MapGet(ctrl.OpIndex, run) == "PAUSED") &&
			actorspec.Implies(rev == 4, actorspec.MapGet(ctrl.OpIndex, run) == "RUNNING")
	})
}

// Inv_EStopSupersedesQueuedResume asserts EStop clears and suppresses any
// resume queued during a cooperative PAUSING window.
func Inv_EStopSupersedesQueuedResume(ctrl *OperatorRunGlobalCtrl) bool {
	return actorspec.MapForAll(ctrl.QueuedResumeEpoch, func(run string, queued uint64) bool {
		return actorspec.Implies(ctrl.GlobalMode == "ESTOP", queued == 0)
	})
}
