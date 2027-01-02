// Package taskapi holds the task execution contract shared by the nibexec
// server and executor implementations so executor packages can implement the
// server's TaskHandler without creating an import cycle.
package taskapi

import (
	"context"
	"sync"

	"github.com/lonegunmanb/sofa/nib/model"
	nibexecutorv1 "github.com/lonegunmanb/sofa/nib/pkg/nibexecutor/v1"
	"google.golang.org/grpc"
)

// ExecutionRequest carries the decoded task assignment handed to a TaskHandler.
type ExecutionRequest struct {
	Task            *nibexecutorv1.AssignedTask
	Spec            model.TaskSpec
	RuntimeEndpoint string
	Pause           <-chan struct{}
}

// TaskHandler executes one assigned task and emits stream events through emit.
type TaskHandler interface {
	Execute(ctx context.Context, req *ExecutionRequest, emit *EventEmitter) error
}

// EventEmitter serializes writes to the Execute event stream across the
// heartbeat goroutine and TaskHandler callbacks.
type EventEmitter struct {
	stream        grpc.ServerStreamingServer[nibexecutorv1.ExecuteEvent]
	stopHeartbeat func()

	mu           sync.Mutex
	terminalSent bool
}

// NewEventEmitter constructs an EventEmitter for one Execute stream.
func NewEventEmitter(stream grpc.ServerStreamingServer[nibexecutorv1.ExecuteEvent], stopHeartbeat func()) *EventEmitter {
	return &EventEmitter{stream: stream, stopHeartbeat: stopHeartbeat}
}

// Send writes one event to the Execute stream, stopping the heartbeat before a terminal Outcome.
func (e *EventEmitter) Send(event *nibexecutorv1.ExecuteEvent) error {
	if e == nil || event == nil {
		return nil
	}
	isOutcome := event.GetOutcome() != nil
	if isOutcome && e.stopHeartbeat != nil {
		e.stopHeartbeat()
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.terminalSent {
		return nil
	}
	if isOutcome {
		e.terminalSent = true
	}
	return e.stream.Send(event)
}

// Heartbeat emits one heartbeat event.
func (e *EventEmitter) Heartbeat(taskID string, generation, attempt uint64, message string) error {
	return e.Send(&nibexecutorv1.ExecuteEvent{Kind: &nibexecutorv1.ExecuteEvent_Heartbeat{Heartbeat: &nibexecutorv1.Heartbeat{
		TaskId: taskID, Generation: generation, Attempt: attempt, Message: message,
	}}})
}

// Progress emits one progress event.
func (e *EventEmitter) Progress(taskID string, checkpointSeq uint64, message string) error {
	return e.Send(&nibexecutorv1.ExecuteEvent{Kind: &nibexecutorv1.ExecuteEvent_Progress{Progress: &nibexecutorv1.Progress{
		TaskId: taskID, CheckpointSeq: checkpointSeq, Message: message,
	}}})
}

// Outcome emits the terminal outcome event.
func (e *EventEmitter) Outcome(outcome *nibexecutorv1.Outcome) error {
	return e.Send(&nibexecutorv1.ExecuteEvent{Kind: &nibexecutorv1.ExecuteEvent_Outcome{Outcome: outcome}})
}

// HasOutcome reports whether a terminal Outcome event has already been sent.
func (e *EventEmitter) HasOutcome() bool {
	if e == nil {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.terminalSent
}
