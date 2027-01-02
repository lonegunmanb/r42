package nibexec

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/lonegunmanb/sofa/nib/model"
	nibexecutorv1 "github.com/lonegunmanb/sofa/nib/pkg/nibexecutor/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const defaultHeartbeatInterval = 2 * time.Second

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

// InteractHandler serves side-channel interactions for active executions.
type InteractHandler interface {
	Interact(ctx context.Context, req *nibexecutorv1.InteractRequest, stream grpc.ServerStreamingServer[nibexecutorv1.InteractEvent]) error
}

// EventEmitter serializes writes to the Execute event stream across the
// heartbeat goroutine and TaskHandler callbacks.
type EventEmitter struct {
	stream        grpc.ServerStreamingServer[nibexecutorv1.ExecuteEvent]
	stopHeartbeat func()

	mu           sync.Mutex
	terminalSent bool
}

func newEventEmitter(stream grpc.ServerStreamingServer[nibexecutorv1.ExecuteEvent], stopHeartbeat func()) *EventEmitter {
	return &EventEmitter{stream: stream, stopHeartbeat: stopHeartbeat}
}

// Send writes one event to the Execute stream, stopping the heartbeat before a terminal Outcome.
func (e *EventEmitter) Send(event *nibexecutorv1.ExecuteEvent) error {
	if event == nil {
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

func (e *EventEmitter) hasOutcome() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.terminalSent
}

type activeExecution struct {
	taskID    string
	leaseID   string
	ctx       context.Context
	cancel    context.CancelFunc
	pauseCh   chan struct{}
	pauseOnce sync.Once
}

// Server implements nibexecutorv1.ExecutorPluginServer with a concurrency-safe active execution table.
type Server struct {
	nibexecutorv1.UnimplementedExecutorPluginServer

	mu                sync.Mutex
	handlers          map[string]TaskHandler
	interactHandler   InteractHandler
	active            map[string]*activeExecution
	heartbeatInterval time.Duration
}

// NewServer returns an executor plugin server with no task handlers registered.
func NewServer() *Server {
	return &Server{
		handlers:          make(map[string]TaskHandler),
		active:            make(map[string]*activeExecution),
		heartbeatInterval: defaultHeartbeatInterval,
	}
}

// RegisterExecutor installs the TaskHandler for one supported executor identifier.
func (s *Server) RegisterExecutor(executor string, handler TaskHandler) error {
	if !isSupportedExecutor(executor) {
		return fmt.Errorf("nibexec: unsupported executor %q", executor)
	}
	if handler == nil {
		return fmt.Errorf("nibexec: nil task handler for executor %q", executor)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.handlers == nil {
		s.handlers = make(map[string]TaskHandler)
	}
	s.handlers[executor] = handler
	return nil
}

// RegisterInteractHandler installs the InteractHandler for active executions.
func (s *Server) RegisterInteractHandler(handler InteractHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.interactHandler = handler
}

// Execute validates and dispatches one assigned task, streaming heartbeat and outcome events.
func (s *Server) Execute(req *nibexecutorv1.ExecuteRequest, stream grpc.ServerStreamingServer[nibexecutorv1.ExecuteEvent]) error {
	task := req.GetTask()
	if task == nil {
		return status.Error(codes.InvalidArgument, "execute request is missing task")
	}
	var spec model.TaskSpec
	if err := json.Unmarshal(task.GetSpecJson(), &spec); err != nil {
		return status.Errorf(codes.InvalidArgument, "decode task spec: %v", err)
	}
	if spec.Executor == "" {
		return status.Error(codes.InvalidArgument, "task spec executor is required")
	}
	if !isSupportedExecutor(spec.Executor) {
		return status.Errorf(codes.InvalidArgument, "unsupported executor %q", spec.Executor)
	}
	taskID := task.GetTaskId()
	if taskID == "" {
		return status.Error(codes.InvalidArgument, "task id is required")
	}

	s.mu.Lock()
	handler := s.handlers[spec.Executor]
	if handler == nil {
		s.mu.Unlock()
		return status.Errorf(codes.Unimplemented, "executor %q has no registered handler", spec.Executor)
	}
	if s.active == nil {
		s.active = make(map[string]*activeExecution)
	}
	if _, exists := s.active[taskID]; exists {
		s.mu.Unlock()
		return status.Errorf(codes.AlreadyExists, "task %q is already executing", taskID)
	}
	execCtx, cancel := context.WithCancel(stream.Context())
	execution := &activeExecution{
		taskID:  taskID,
		leaseID: task.GetLeaseId(),
		ctx:     execCtx,
		cancel:  cancel,
		pauseCh: make(chan struct{}),
	}
	s.active[taskID] = execution
	interval := s.heartbeatInterval
	s.mu.Unlock()

	heartbeatCtx, heartbeatCancel := context.WithCancel(execCtx)
	heartbeatDone := make(chan struct{})
	var stopOnce sync.Once
	stopHeartbeat := func() {
		stopOnce.Do(func() {
			heartbeatCancel()
			<-heartbeatDone
		})
	}
	emitter := newEventEmitter(stream, stopHeartbeat)
	defer func() {
		s.removeActive(taskID, execution)
		cancel()
	}()
	if interval <= 0 {
		interval = defaultHeartbeatInterval
	}
	go func() {
		defer close(heartbeatDone)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-heartbeatCtx.Done():
				return
			case <-ticker.C:
				_ = emitter.Heartbeat(taskID, task.GetGeneration(), task.GetAttempt(), "running")
			}
		}
	}()

	handlerErr := handler.Execute(execCtx, &ExecutionRequest{
		Task:            task,
		Spec:            spec,
		RuntimeEndpoint: req.GetRuntimeEndpoint(),
		Pause:           execution.pauseCh,
	}, emitter)
	stopHeartbeat()
	if handlerErr != nil {
		return executeError(handlerErr)
	}
	if emitter.hasOutcome() {
		return nil
	}
	if err := execCtx.Err(); err != nil {
		return executeError(err)
	}
	return emitter.Outcome(&nibexecutorv1.Outcome{
		Status:             string(model.TaskStatusSucceeded),
		OutcomeDigest:      string(model.TaskStatusSucceeded),
		FinishedAtUnixNano: time.Now().UnixNano(),
	})
}

func executeError(err error) error {
	if _, ok := status.FromError(err); ok {
		return err
	}
	ctxStatus := status.FromContextError(err)
	if ctxStatus.Code() != codes.Unknown {
		return ctxStatus.Err()
	}
	return status.Error(codes.Internal, err.Error())
}

func (s *Server) removeActive(taskID string, execution *activeExecution) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if current, exists := s.active[taskID]; exists && current == execution {
		delete(s.active, taskID)
	}
}

func (s *Server) findActive(taskID, leaseID string) *activeExecution {
	s.mu.Lock()
	defer s.mu.Unlock()
	if taskID == "" || leaseID == "" {
		return nil
	}
	execution := s.active[taskID]
	if execution == nil || execution.leaseID != leaseID {
		return nil
	}
	return execution
}

// Cancel aborts the active execution matching task_id and non-empty lease_id.
func (s *Server) Cancel(_ context.Context, req *nibexecutorv1.CancelRequest) (*nibexecutorv1.CancelResponse, error) {
	execution := s.findActive(req.GetTaskId(), req.GetLeaseId())
	if execution == nil {
		return &nibexecutorv1.CancelResponse{Accepted: false, Reason: "no active execution"}, nil
	}
	execution.cancel()
	return &nibexecutorv1.CancelResponse{Accepted: true}, nil
}

// Pause signals a cooperative pause to the active execution matching task_id and lease_id.
func (s *Server) Pause(_ context.Context, req *nibexecutorv1.PauseRequest) (*nibexecutorv1.PauseResponse, error) {
	execution := s.findActive(req.GetTaskId(), req.GetLeaseId())
	if execution == nil {
		return &nibexecutorv1.PauseResponse{Accepted: false, Reason: "no active execution"}, nil
	}
	execution.pauseOnce.Do(func() { close(execution.pauseCh) })
	return &nibexecutorv1.PauseResponse{Accepted: true}, nil
}

// Interact forwards a side-channel request to the active execution and binds its lifetime to the parent.
func (s *Server) Interact(req *nibexecutorv1.InteractRequest, stream grpc.ServerStreamingServer[nibexecutorv1.InteractEvent]) error {
	if req.GetTaskId() == "" || req.GetLeaseId() == "" || req.GetMethod() == "" {
		return status.Error(codes.InvalidArgument, "interact request requires task_id, lease_id, and method")
	}
	execution := s.findActive(req.GetTaskId(), req.GetLeaseId())
	if execution == nil || execution.ctx.Err() != nil {
		return status.Error(codes.FailedPrecondition, "no active execution for interact")
	}
	s.mu.Lock()
	handler := s.interactHandler
	s.mu.Unlock()
	if handler == nil {
		return status.Error(codes.Unimplemented, "interact is not supported")
	}
	ctx, cancelInteract := context.WithCancel(stream.Context())
	stop := context.AfterFunc(execution.ctx, cancelInteract)
	defer func() {
		stop()
		cancelInteract()
	}()
	return handler.Interact(ctx, req, stream)
}
