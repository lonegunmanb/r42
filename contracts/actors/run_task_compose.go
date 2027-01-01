package actors

import "github.com/lonegunmanb/sofa/nib/actorspec"

// RunTaskCluster is the cross-actor composition proof for RunActor driving a
// nib TaskActor. The logical clock makes the SubmitDeadline and seven-day
// ResultHorizon boundaries explicit, while MaxExecutions bounds the duplicate
// execution witness used by the negative-control proof.
//
//nib:compose name=RunTaskCluster pattern=controller_task specs=run_controller_participant.go,nib_task_participant.go
//tla:model_set Tasks = {t1, t2}
//tla:bound MaxTime = 8
//tla:bound MaxExecutions = 2
//tla:bound SubmitDeadline = 2
//tla:bound ResultHorizon = 7
//tla:logical_clock name=Now max=MaxTime

// RunControllerBindings is the controller-side compile-time anchor. Each
// method mirrors a RunActor operation wired into the composed protocol.
type RunControllerBindings struct{}

func (RunControllerBindings) SubmitTask() {}

func (RunControllerBindings) AckTerminal() {}

func (RunControllerBindings) CancelTask() {}

// NibTaskBindings is the nib TaskActor-side compile-time anchor.
type NibTaskBindings struct{}

func (NibTaskBindings) OnSubmitTask() {}

func (NibTaskBindings) OnAckTerminal() {}

func (NibTaskBindings) OnCancelTask() {}

// ComposeRunAndNibTask records the RunActor x TaskActor interaction topology.
func ComposeRunAndNibTask(c *actorspec.ClusterCtx, ctrl RunControllerBindings, task NibTaskBindings) {
	actorspec.WireRPC(c, ctrl.SubmitTask, task.OnSubmitTask)
	actorspec.WireRPC(c, ctrl.AckTerminal, task.OnAckTerminal)
	actorspec.WireRPC(c, ctrl.CancelTask, task.OnCancelTask)
	actorspec.WireOutbox(c, "TaskActor", "TASK_TO_CONTROLLER", "Controller", "OnTaskComplete")
}
