package nibexec

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lonegunmanb/sofa/nib/model"
	nibexecutorv1 "github.com/lonegunmanb/sofa/nib/pkg/nibexecutor/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}

type taskHandlerFunc func(context.Context, *ExecutionRequest, *EventEmitter) error

func (f taskHandlerFunc) Execute(ctx context.Context, req *ExecutionRequest, emit *EventEmitter) error {
	return f(ctx, req, emit)
}

type interactHandlerFunc func(context.Context, *nibexecutorv1.InteractRequest, grpc.ServerStreamingServer[nibexecutorv1.InteractEvent]) error

func (f interactHandlerFunc) Interact(ctx context.Context, req *nibexecutorv1.InteractRequest, stream grpc.ServerStreamingServer[nibexecutorv1.InteractEvent]) error {
	return f(ctx, req, stream)
}

func startTestPluginServer(t *testing.T, plugin *Server) nibexecutorv1.ExecutorPluginClient {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	grpcServer := newGRPCServer(plugin)
	serveErr := make(chan error, 1)
	go func() {
		serveErr <- grpcServer.Serve(listener)
	}()
	t.Cleanup(func() {
		grpcServer.Stop()
		_ = listener.Close()
		select {
		case err := <-serveErr:
			if err != nil && !errors.Is(err, grpc.ErrServerStopped) {
				t.Errorf("grpc serve: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("grpc server did not stop")
		}
	})
	conn, err := grpc.NewClient(
		"passthrough:///"+listener.Addr().String(),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	require.NoError(t, err)
	t.Cleanup(func() {
		assert.NoError(t, conn.Close())
	})
	return nibexecutorv1.NewExecutorPluginClient(conn)
}

func executeRequest(t *testing.T, taskID, leaseID, executor string) *nibexecutorv1.ExecuteRequest {
	t.Helper()
	raw, err := json.Marshal(model.TaskSpec{TaskID: taskID, Executor: executor})
	require.NoError(t, err)
	return &nibexecutorv1.ExecuteRequest{
		Task: &nibexecutorv1.AssignedTask{
			TaskId:     taskID,
			LeaseId:    leaseID,
			SpecJson:   raw,
			Generation: 1,
			Attempt:    1,
		},
		RuntimeEndpoint: "unix:///tmp/runtime.sock",
	}
}

func drainExecuteStream(t *testing.T, stream grpc.ServerStreamingClient[nibexecutorv1.ExecuteEvent]) *nibexecutorv1.Outcome {
	t.Helper()
	var outcome *nibexecutorv1.Outcome
	for {
		event, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return outcome
		}
		require.NoError(t, err)
		if event.GetOutcome() != nil {
			outcome = event.GetOutcome()
		}
	}
}

func stageIDs(stages []*nibexecutorv1.StageDefinition) []string {
	ids := make([]string, 0, len(stages))
	for _, stage := range stages {
		ids = append(ids, stage.GetId())
	}
	return ids
}

func TestHandshake(t *testing.T) {
	t.Parallel()
	client := startTestPluginServer(t, NewServer())

	resp, err := client.Handshake(t.Context(), &nibexecutorv1.HandshakeRequest{ProtocolVersion: 2})
	require.NoError(t, err)
	assert.Equal(t, uint32(2), resp.GetProtocolVersion())
	assert.Equal(t, "r42-executor", resp.GetPluginName())
	assert.NotEmpty(t, resp.GetPluginVersion())
	assert.Equal(t, []string{"r42.research.v1", "r42.s3_folder.v1"}, resp.GetSupportedExecutors())

	schemas := resp.GetSchemas()
	require.Len(t, schemas, 2)
	research := schemas[0]
	assert.Equal(t, "r42", research.GetService())
	assert.Equal(t, "r42.research.v1", research.GetExecutor())
	require.Len(t, research.GetTaskKinds(), 1)
	researchKind := research.GetTaskKinds()[0]
	assert.Equal(t, "research", researchKind.GetKind())
	assert.Equal(t, []string{"collection", "collection_qc", "research", "final_qc"}, stageIDs(researchKind.GetStages()))
	for _, stage := range researchKind.GetStages() {
		assert.NotEmpty(t, stage.GetId())
		assert.NotEmpty(t, stage.GetLabel())
		assert.NotEmpty(t, stage.GetColor())
	}
	require.NotNil(t, researchKind.GetCapabilities())
	assert.True(t, researchKind.GetCapabilities().GetCheckpoint())
	assert.True(t, researchKind.GetCapabilities().GetPause())
	assert.True(t, researchKind.GetCapabilities().GetDecision())
	assert.True(t, researchKind.GetCapabilities().GetLiveQuery())

	s3 := schemas[1]
	assert.Equal(t, "r42", s3.GetService())
	assert.Equal(t, "r42.s3_folder.v1", s3.GetExecutor())
	require.Len(t, s3.GetTaskKinds(), 1)
	s3Kind := s3.GetTaskKinds()[0]
	assert.Equal(t, "s3_folder", s3Kind.GetKind())
	assert.Equal(t, []string{"upload"}, stageIDs(s3Kind.GetStages()))
	for _, stage := range s3Kind.GetStages() {
		assert.NotEmpty(t, stage.GetId())
		assert.NotEmpty(t, stage.GetLabel())
		assert.NotEmpty(t, stage.GetColor())
	}
	require.NotNil(t, s3Kind.GetCapabilities())
	assert.False(t, s3Kind.GetCapabilities().GetCheckpoint())
	assert.False(t, s3Kind.GetCapabilities().GetPause())
	assert.False(t, s3Kind.GetCapabilities().GetDecision())
	assert.False(t, s3Kind.GetCapabilities().GetLiveQuery())

	for _, version := range []uint32{0, 1, 99} {
		t.Run(fmt.Sprintf("rejects protocol version %d", version), func(t *testing.T) {
			t.Parallel()
			_, handshakeErr := client.Handshake(t.Context(), &nibexecutorv1.HandshakeRequest{ProtocolVersion: version})
			assert.Equal(t, codes.FailedPrecondition, status.Code(handshakeErr))
		})
	}
}

func TestBuildExecutorSchemasIsStableAcrossCalls(t *testing.T) {
	t.Parallel()
	first := BuildExecutorSchemas()
	second := BuildExecutorSchemas()
	require.Len(t, first, 2)
	require.Len(t, second, 2)
	first[0].GetTaskKinds()[0].GetStages()[0].Label = "mutated"
	assert.NotEqual(t, "mutated", second[0].GetTaskKinds()[0].GetStages()[0].GetLabel())
}

func TestListenEndpointValidation(t *testing.T) {
	t.Parallel()
	t.Run("rejects non-loopback tcp", func(t *testing.T) {
		t.Parallel()
		for _, endpoint := range []string{"tcp://0.0.0.0:9000", "tcp://:9000", "tcp://192.168.1.10:9000"} {
			_, _, err := listenEndpoint(t.Context(), endpoint)
			require.Error(t, err, endpoint)
			assert.ErrorContains(t, err, "loopback", endpoint)
		}
	})
	t.Run("refuses to remove regular file at unix endpoint", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "executor.sock")
		require.NoError(t, os.WriteFile(path, []byte("keep"), 0o600))
		_, _, err := listenEndpoint(t.Context(), "unix://"+path)
		require.Error(t, err)
		assert.ErrorContains(t, err, "non-socket")
		data, readErr := os.ReadFile(path)
		require.NoError(t, readErr)
		assert.Equal(t, "keep", string(data))
	})
	t.Run("listens on loopback tcp random port", func(t *testing.T) {
		t.Parallel()
		listener, cleanup, err := listenEndpoint(t.Context(), "tcp://127.0.0.1:0")
		require.NoError(t, err)
		t.Cleanup(cleanup)
		addr, ok := listener.Addr().(*net.TCPAddr)
		require.True(t, ok)
		assert.True(t, addr.IP.IsLoopback())
		assert.Positive(t, addr.Port)
	})
	t.Run("rejects malformed endpoints", func(t *testing.T) {
		t.Parallel()
		for _, endpoint := range []string{
			"",
			"http://127.0.0.1:1",
			"unix://relative.sock",
			"tcp://127.0.0.1",
			"tcp://127.0.0.1:notaport",
		} {
			_, _, err := listenEndpoint(t.Context(), endpoint)
			assert.Error(t, err, endpoint)
		}
	})
}

func TestRunServesUnixSocketAndCleansUp(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "run")
	socket := filepath.Join(dir, "executor.sock")
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, []string{"--listen", "unix://" + socket}, io.Discard)
	}()

	require.Eventually(t, func() bool {
		info, err := os.Lstat(socket)
		return err == nil && info.Mode()&os.ModeSocket != 0
	}, 5*time.Second, 10*time.Millisecond)

	info, err := os.Lstat(socket)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	dirInfo, err := os.Stat(dir)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), dirInfo.Mode().Perm())

	cancel()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not exit after context cancellation")
	}
	_, err = os.Lstat(socket)
	assert.ErrorIs(t, err, os.ErrNotExist)
}

func TestServeLoopbackTCPGracefulShutdown(t *testing.T) {
	t.Parallel()
	listener, cleanup, err := listenEndpoint(t.Context(), "tcp://127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(cleanup)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- serveGRPC(ctx, newGRPCServer(NewServer()), listener)
	}()

	conn, err := grpc.NewClient(
		"passthrough:///"+listener.Addr().String(),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	require.NoError(t, err)
	t.Cleanup(func() {
		assert.NoError(t, conn.Close())
	})
	client := nibexecutorv1.NewExecutorPluginClient(conn)
	resp, err := client.Handshake(t.Context(), &nibexecutorv1.HandshakeRequest{ProtocolVersion: 2})
	require.NoError(t, err)
	assert.Equal(t, "r42-executor", resp.GetPluginName())

	cancel()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("serveGRPC did not exit after context cancellation")
	}
}

func TestRunRequiresListenEndpoint(t *testing.T) { //nolint:paralleltest // t.Setenv forbids parallel execution.
	t.Setenv("NIB_EXECUTOR_ENDPOINT", "")
	err := Run(t.Context(), []string{"--listen", ""}, io.Discard)
	require.Error(t, err)
	assert.ErrorContains(t, err, "listen")
}

func TestRunUsesEndpointFromEnvironment(t *testing.T) { //nolint:paralleltest // t.Setenv forbids parallel execution.
	t.Setenv("NIB_EXECUTOR_ENDPOINT", "tcp://0.0.0.0:9000")
	err := Run(t.Context(), nil, io.Discard)
	require.Error(t, err)
	assert.ErrorContains(t, err, "loopback")
}

func TestRunRejectsInvalidArguments(t *testing.T) {
	t.Parallel()
	require.Error(t, Run(t.Context(), []string{"--unknown"}, io.Discard))
	require.Error(t, Run(t.Context(), []string{"--listen", "tcp://127.0.0.1:0", "extra"}, io.Discard))
}

func TestExecuteHandlerErrorMapping(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		handlerErr error
		want       codes.Code
	}{
		{name: "status error", handlerErr: status.Error(codes.FailedPrecondition, "nope"), want: codes.FailedPrecondition},
		{name: "context canceled", handlerErr: context.Canceled, want: codes.Canceled},
		{name: "plain error", handlerErr: errors.New("boom"), want: codes.Internal},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			plugin := NewServer()
			require.NoError(t, plugin.RegisterExecutor(ExecutorResearch, taskHandlerFunc(func(context.Context, *ExecutionRequest, *EventEmitter) error {
				return tc.handlerErr
			})))
			client := startTestPluginServer(t, plugin)
			stream, err := client.Execute(t.Context(), executeRequest(t, "task-error", "lease-error", ExecutorResearch))
			require.NoError(t, err)
			_, err = stream.Recv()
			assert.Equal(t, tc.want, status.Code(err))
		})
	}
}

func TestRegisterExecutorRejectsInvalidRegistrations(t *testing.T) {
	t.Parallel()
	plugin := NewServer()
	assert.Error(t, plugin.RegisterExecutor("unknown.executor", taskHandlerFunc(func(context.Context, *ExecutionRequest, *EventEmitter) error {
		return nil
	})))
	assert.Error(t, plugin.RegisterExecutor(ExecutorResearch, nil))
}

func TestNibExecServer_Adversarial(t *testing.T) {
	t.Parallel()

	t.Run("probe 1 duplicate task id and concurrent emitter heartbeat", func(t *testing.T) {
		t.Parallel()
		plugin := NewServer()
		plugin.heartbeatInterval = time.Millisecond
		started := make(chan struct{})
		release := make(chan struct{})
		require.NoError(t, plugin.RegisterExecutor(ExecutorResearch, taskHandlerFunc(func(ctx context.Context, req *ExecutionRequest, emit *EventEmitter) error {
			close(started)
			<-release
			for index := range 50 {
				if err := emit.Progress(req.Task.GetTaskId(), uint64(index), fmt.Sprintf("progress %d", index)); err != nil {
					return err
				}
			}
			return emit.Outcome(&nibexecutorv1.Outcome{
				Status:             string(model.TaskStatusSucceeded),
				OutcomeDigest:      "probe-1",
				FinishedAtUnixNano: time.Now().UnixNano(),
			})
		})))
		client := startTestPluginServer(t, plugin)

		first, err := client.Execute(t.Context(), executeRequest(t, "task-1", "lease-1", ExecutorResearch))
		require.NoError(t, err)
		<-started

		second, err := client.Execute(t.Context(), executeRequest(t, "task-1", "lease-2", ExecutorResearch))
		require.NoError(t, err)
		_, err = second.Recv()
		assert.Equal(t, codes.AlreadyExists, status.Code(err))

		close(release)
		outcome := drainExecuteStream(t, first)
		require.NotNil(t, outcome)
		assert.Equal(t, "probe-1", outcome.GetOutcomeDigest())
	})

	t.Run("probe 2 lease matching pause idempotency and cancel cleanup", func(t *testing.T) {
		t.Parallel()
		plugin := NewServer()
		started := make(chan struct{})
		paused := make(chan struct{})
		finished := make(chan struct{})
		require.NoError(t, plugin.RegisterExecutor(ExecutorResearch, taskHandlerFunc(func(ctx context.Context, req *ExecutionRequest, emit *EventEmitter) error {
			defer close(finished)
			close(started)
			select {
			case <-req.Pause:
				close(paused)
				<-ctx.Done()
				return ctx.Err()
			case <-ctx.Done():
				return ctx.Err()
			}
		})))
		client := startTestPluginServer(t, plugin)

		stream, err := client.Execute(t.Context(), executeRequest(t, "task-2", "lease-2", ExecutorResearch))
		require.NoError(t, err)
		<-started

		wrongPause, err := client.Pause(t.Context(), &nibexecutorv1.PauseRequest{TaskId: "task-2", LeaseId: "wrong"})
		require.NoError(t, err)
		assert.False(t, wrongPause.GetAccepted())
		wrongCancel, err := client.Cancel(t.Context(), &nibexecutorv1.CancelRequest{TaskId: "task-2", LeaseId: "wrong"})
		require.NoError(t, err)
		assert.False(t, wrongCancel.GetAccepted())

		for range 3 {
			resp, pauseErr := client.Pause(t.Context(), &nibexecutorv1.PauseRequest{TaskId: "task-2", LeaseId: "lease-2"})
			require.NoError(t, pauseErr)
			assert.True(t, resp.GetAccepted())
		}
		<-paused

		cancelResp, err := client.Cancel(t.Context(), &nibexecutorv1.CancelRequest{TaskId: "task-2", LeaseId: "lease-2"})
		require.NoError(t, err)
		assert.True(t, cancelResp.GetAccepted())

		select {
		case <-finished:
		case <-time.After(5 * time.Second):
			t.Fatal("handler did not stop after cancel")
		}
		_, err = stream.Recv()
		assert.Equal(t, codes.Canceled, status.Code(err))

		afterCancel, err := client.Cancel(t.Context(), &nibexecutorv1.CancelRequest{TaskId: "task-2", LeaseId: "lease-2"})
		require.NoError(t, err)
		assert.False(t, afterCancel.GetAccepted())

		reused := make(chan struct{})
		require.NoError(t, plugin.RegisterExecutor(ExecutorResearch, taskHandlerFunc(func(context.Context, *ExecutionRequest, *EventEmitter) error {
			close(reused)
			return nil
		})))
		reuseStream, err := client.Execute(t.Context(), executeRequest(t, "task-2", "lease-3", ExecutorResearch))
		require.NoError(t, err)
		drainExecuteStream(t, reuseStream)
		<-reused
	})

	t.Run("probe 3 missing and ended executions", func(t *testing.T) {
		t.Parallel()
		plugin := NewServer()
		client := startTestPluginServer(t, plugin)

		cancelResp, err := client.Cancel(t.Context(), &nibexecutorv1.CancelRequest{TaskId: "missing", LeaseId: "lease"})
		require.NoError(t, err)
		assert.False(t, cancelResp.GetAccepted())
		assert.Equal(t, "no active execution", cancelResp.GetReason())
		pauseResp, err := client.Pause(t.Context(), &nibexecutorv1.PauseRequest{TaskId: "missing", LeaseId: "lease"})
		require.NoError(t, err)
		assert.False(t, pauseResp.GetAccepted())
		assert.Equal(t, "no active execution", pauseResp.GetReason())

		interactStream, err := client.Interact(t.Context(), &nibexecutorv1.InteractRequest{TaskId: "missing", LeaseId: "lease", Method: "ask"})
		require.NoError(t, err)
		_, err = interactStream.Recv()
		assert.Equal(t, codes.FailedPrecondition, status.Code(err))

		for _, req := range []*nibexecutorv1.InteractRequest{
			{LeaseId: "lease", Method: "ask"},
			{TaskId: "missing", Method: "ask"},
			{TaskId: "missing", LeaseId: "lease"},
		} {
			stream, callErr := client.Interact(t.Context(), req)
			require.NoError(t, callErr)
			_, recvErr := stream.Recv()
			assert.Equal(t, codes.InvalidArgument, status.Code(recvErr))
		}

		completed := make(chan struct{})
		require.NoError(t, plugin.RegisterExecutor(ExecutorResearch, taskHandlerFunc(func(context.Context, *ExecutionRequest, *EventEmitter) error {
			close(completed)
			return nil
		})))
		stream, err := client.Execute(t.Context(), executeRequest(t, "task-3", "lease-3", ExecutorResearch))
		require.NoError(t, err)
		drainExecuteStream(t, stream)
		<-completed

		endedStream, err := client.Interact(t.Context(), &nibexecutorv1.InteractRequest{TaskId: "task-3", LeaseId: "lease-3", Method: "ask"})
		require.NoError(t, err)
		_, err = endedStream.Recv()
		assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	})

	t.Run("probe 4 invalid specs and unknown executors", func(t *testing.T) {
		t.Parallel()
		plugin := NewServer()
		client := startTestPluginServer(t, plugin)

		cases := []struct {
			name string
			req  *nibexecutorv1.ExecuteRequest
			want codes.Code
		}{
			{name: "nil task", req: &nibexecutorv1.ExecuteRequest{}, want: codes.InvalidArgument},
			{name: "invalid spec json", req: &nibexecutorv1.ExecuteRequest{Task: &nibexecutorv1.AssignedTask{TaskId: "t", SpecJson: []byte("{")}}, want: codes.InvalidArgument},
			{name: "missing task id", req: executeRequest(t, "", "lease", ExecutorResearch), want: codes.InvalidArgument},
			{name: "empty executor", req: executeRequest(t, "t", "lease", ""), want: codes.InvalidArgument},
			{name: "unknown executor", req: executeRequest(t, "t", "lease", "sofa.worker.v1"), want: codes.InvalidArgument},
			{name: "declared but not injected", req: executeRequest(t, "t", "lease", ExecutorResearch), want: codes.Unimplemented},
		}
		for _, tc := range cases {
			stream, err := client.Execute(t.Context(), tc.req)
			require.NoError(t, err, tc.name)
			_, recvErr := stream.Recv()
			assert.Equal(t, tc.want, status.Code(recvErr), tc.name)
		}

		reused := make(chan struct{})
		require.NoError(t, plugin.RegisterExecutor(ExecutorResearch, taskHandlerFunc(func(context.Context, *ExecutionRequest, *EventEmitter) error {
			close(reused)
			return nil
		})))
		stream, err := client.Execute(t.Context(), executeRequest(t, "t", "lease-ok", ExecutorResearch))
		require.NoError(t, err)
		drainExecuteStream(t, stream)
		<-reused
	})

	t.Run("probe 5 interact forwarding and parent context binding", func(t *testing.T) {
		t.Parallel()
		plugin := NewServer()
		started := make(chan struct{})
		release := make(chan struct{})
		require.NoError(t, plugin.RegisterExecutor(ExecutorResearch, taskHandlerFunc(func(ctx context.Context, req *ExecutionRequest, emit *EventEmitter) error {
			close(started)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-release:
				return nil
			}
		})))

		interactSeen := make(chan *nibexecutorv1.InteractRequest, 1)
		interactCtxDone := make(chan struct{})
		plugin.RegisterInteractHandler(interactHandlerFunc(func(ctx context.Context, req *nibexecutorv1.InteractRequest, stream grpc.ServerStreamingServer[nibexecutorv1.InteractEvent]) error {
			interactSeen <- req
			if err := stream.Send(&nibexecutorv1.InteractEvent{
				InteractionId: req.GetInteractionId(),
				EventType:     "completed",
				Terminal:      true,
			}); err != nil {
				return err
			}
			<-ctx.Done()
			close(interactCtxDone)
			return nil
		}))
		client := startTestPluginServer(t, plugin)

		execStream, err := client.Execute(t.Context(), executeRequest(t, "task-4", "lease-4", ExecutorResearch))
		require.NoError(t, err)
		<-started

		interactStream, err := client.Interact(t.Context(), &nibexecutorv1.InteractRequest{
			TaskId:        "task-4",
			LeaseId:       "lease-4",
			InteractionId: "i-1",
			Channel:       "researcher",
			Method:        "ask",
			PayloadJson:   []byte(`{"question":"why"}`),
		})
		require.NoError(t, err)
		event, err := interactStream.Recv()
		require.NoError(t, err)
		assert.Equal(t, "completed", event.GetEventType())
		assert.True(t, event.GetTerminal())
		seen := <-interactSeen
		assert.Equal(t, "ask", seen.GetMethod())
		assert.Equal(t, "researcher", seen.GetChannel())
		assert.JSONEq(t, `{"question":"why"}`, string(seen.GetPayloadJson()))

		cancelResp, err := client.Cancel(t.Context(), &nibexecutorv1.CancelRequest{TaskId: "task-4", LeaseId: "lease-4"})
		require.NoError(t, err)
		require.True(t, cancelResp.GetAccepted())
		select {
		case <-interactCtxDone:
		case <-time.After(5 * time.Second):
			t.Fatal("interact context was not bound to parent execution context")
		}
		_, err = interactStream.Recv()
		assert.ErrorIs(t, err, io.EOF)
		_, err = execStream.Recv()
		assert.Equal(t, codes.Canceled, status.Code(err))
	})
}
