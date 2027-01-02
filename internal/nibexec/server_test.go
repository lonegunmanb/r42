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
	"sync"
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

type heartbeatGate struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

type gatedPlugin struct {
	nibexecutorv1.ExecutorPluginServer
	gate *heartbeatGate
}

func (p *gatedPlugin) Execute(req *nibexecutorv1.ExecuteRequest, stream grpc.ServerStreamingServer[nibexecutorv1.ExecuteEvent]) error {
	return p.ExecutorPluginServer.Execute(req, &gatedExecuteStream{ServerStreamingServer: stream, gate: p.gate})
}

type gatedExecuteStream struct {
	grpc.ServerStreamingServer[nibexecutorv1.ExecuteEvent]
	gate *heartbeatGate
}

func (s *gatedExecuteStream) Send(event *nibexecutorv1.ExecuteEvent) error {
	if event.GetHeartbeat() != nil {
		s.gate.once.Do(func() {
			close(s.gate.entered)
			<-s.gate.release
		})
	}
	return s.ServerStreamingServer.Send(event)
}

func startTestPluginServer(t *testing.T, plugin nibexecutorv1.ExecutorPluginServer) nibexecutorv1.ExecutorPluginClient {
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

func drainExecuteEvents(t *testing.T, stream grpc.ServerStreamingClient[nibexecutorv1.ExecuteEvent]) []*nibexecutorv1.ExecuteEvent {
	t.Helper()
	var events []*nibexecutorv1.ExecuteEvent
	for {
		event, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return events
		}
		require.NoError(t, err)
		events = append(events, event)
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
		dir := filepath.Join(t.TempDir(), "private")
		require.NoError(t, os.Mkdir(dir, 0o700))
		require.NoError(t, os.Chmod(dir, 0o700))
		path := filepath.Join(dir, "executor.sock")
		require.NoError(t, os.WriteFile(path, []byte("keep"), 0o600))
		_, _, err := listenEndpoint(t.Context(), "unix://"+path)
		require.Error(t, err)
		require.ErrorContains(t, err, "non-socket")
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

func TestListenEndpointLocalhostNormalizesToNumericLoopback(t *testing.T) {
	t.Parallel()
	network, address, err := parseEndpoint("tcp://localhost:0")
	require.NoError(t, err)
	assert.Equal(t, "tcp", network)
	assert.Equal(t, "127.0.0.1:0", address)

	_, address, err = parseEndpoint("tcp://LOCALHOST:9000")
	require.NoError(t, err)
	assert.Equal(t, "127.0.0.1:9000", address)

	_, address, err = parseEndpoint("tcp://[::1]:0")
	require.NoError(t, err)
	assert.Equal(t, "[::1]:0", address)

	listener, cleanup, err := listenEndpoint(t.Context(), "tcp://localhost:0")
	require.NoError(t, err)
	t.Cleanup(cleanup)
	tcpAddr, ok := listener.Addr().(*net.TCPAddr)
	require.True(t, ok)
	assert.True(t, tcpAddr.IP.IsLoopback())
	assert.NotNil(t, net.ParseIP(tcpAddr.IP.String()))
	assert.Positive(t, tcpAddr.Port)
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

//nolint:paralleltest // goleak.VerifyNone must observe this test without concurrent package tests.
func TestServeGRPCShutdownDoesNotWaitForHandlerCleanup(t *testing.T) {
	listener, cleanup, err := listenEndpoint(t.Context(), "tcp://127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(cleanup)

	plugin := NewServer()
	started := make(chan struct{})
	cancelObserved := make(chan struct{})
	cleanupRelease := make(chan struct{})
	handlerFinished := make(chan struct{})
	var releaseOnce sync.Once
	releaseCleanup := func() { releaseOnce.Do(func() { close(cleanupRelease) }) }
	t.Cleanup(releaseCleanup)

	require.NoError(t, plugin.RegisterExecutor(ExecutorResearch, taskHandlerFunc(func(ctx context.Context, req *ExecutionRequest, emit *EventEmitter) error {
		close(started)
		<-ctx.Done()
		close(cancelObserved)
		<-cleanupRelease
		close(handlerFinished)
		return ctx.Err()
	})))

	serveCtx, cancelServe := context.WithCancel(t.Context())
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- serveGRPC(serveCtx, newGRPCServer(plugin), listener)
	}()

	conn, err := grpc.NewClient(
		"passthrough:///"+listener.Addr().String(),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	client := nibexecutorv1.NewExecutorPluginClient(conn)

	stream, err := client.Execute(t.Context(), executeRequest(t, "task-shutdown", "lease-shutdown", ExecutorResearch))
	require.NoError(t, err)
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("handler did not start")
	}

	recvDone := make(chan error, 1)
	go func() {
		for {
			_, recvErr := stream.Recv()
			if recvErr != nil {
				recvDone <- recvErr
				return
			}
		}
	}()

	cancelServe()

	select {
	case err := <-serveDone:
		require.NoError(t, err)
	case <-time.After(gracefulStopTimeout + 2*time.Second):
		t.Fatal("serveGRPC waited for handler cleanup after the graceful stop deadline")
	}

	select {
	case <-cancelObserved:
	case <-time.After(5 * time.Second):
		t.Fatal("handler did not observe transport cancellation")
	}
	select {
	case err := <-recvDone:
		require.Error(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("client stream did not close after force stop")
	}
	select {
	case <-handlerFinished:
		t.Fatal("handler finished before cleanup latch was released")
	default:
	}

	releaseCleanup()
	select {
	case <-handlerFinished:
	case <-time.After(5 * time.Second):
		t.Fatal("handler did not finish after cleanup latch was released")
	}

	require.NoError(t, conn.Close())
	goleak.VerifyNone(t)
}

func TestRunRequiresListenEndpoint(t *testing.T) {
	t.Setenv("NIB_EXECUTOR_ENDPOINT", "")
	err := Run(t.Context(), []string{"--listen", ""}, io.Discard)
	require.Error(t, err)
	assert.ErrorContains(t, err, "listen")
}

func TestRunUsesEndpointFromEnvironment(t *testing.T) {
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

func TestExecuteRejectsEmptyAndStaleLeaseControls(t *testing.T) {
	t.Parallel()
	plugin := NewServer()
	started := make(chan struct{})
	paused := make(chan struct{})
	canceled := make(chan struct{})
	require.NoError(t, plugin.RegisterExecutor(ExecutorResearch, taskHandlerFunc(func(ctx context.Context, req *ExecutionRequest, emit *EventEmitter) error {
		close(started)
		select {
		case <-req.Pause:
			close(paused)
			<-ctx.Done()
			close(canceled)
			return ctx.Err()
		case <-ctx.Done():
			close(canceled)
			return ctx.Err()
		}
	})))
	client := startTestPluginServer(t, plugin)

	stream, err := client.Execute(t.Context(), executeRequest(t, "task-lease", "L2", ExecutorResearch))
	require.NoError(t, err)
	<-started

	//nolint:paralleltest // Subtests share one active execution and must run in order.
	for _, tc := range []struct {
		name  string
		lease string
	}{
		{name: "empty lease", lease: ""},
		{name: "stale lease", lease: "L1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pauseResp, pauseErr := client.Pause(t.Context(), &nibexecutorv1.PauseRequest{TaskId: "task-lease", LeaseId: tc.lease})
			require.NoError(t, pauseErr)
			assert.False(t, pauseResp.GetAccepted())
			assert.Equal(t, "no active execution", pauseResp.GetReason())

			cancelResp, cancelErr := client.Cancel(t.Context(), &nibexecutorv1.CancelRequest{TaskId: "task-lease", LeaseId: tc.lease})
			require.NoError(t, cancelErr)
			assert.False(t, cancelResp.GetAccepted())
			assert.Equal(t, "no active execution", cancelResp.GetReason())
		})
	}

	select {
	case <-paused:
		t.Fatal("pause fired for an empty or stale lease")
	case <-canceled:
		t.Fatal("cancel fired for an empty or stale lease")
	case <-time.After(100 * time.Millisecond):
	}

	pauseResp, err := client.Pause(t.Context(), &nibexecutorv1.PauseRequest{TaskId: "task-lease", LeaseId: "L2"})
	require.NoError(t, err)
	require.True(t, pauseResp.GetAccepted())
	select {
	case <-paused:
	case <-time.After(5 * time.Second):
		t.Fatal("matching pause did not fire")
	}

	cancelResp, err := client.Cancel(t.Context(), &nibexecutorv1.CancelRequest{TaskId: "task-lease", LeaseId: "L2"})
	require.NoError(t, err)
	require.True(t, cancelResp.GetAccepted())
	select {
	case <-canceled:
	case <-time.After(5 * time.Second):
		t.Fatal("matching cancel did not fire")
	}
	_, err = stream.Recv()
	assert.Equal(t, codes.Canceled, status.Code(err))
}

func TestExecuteOutcomeIsTerminalFrame(t *testing.T) {
	t.Parallel()
	plugin := NewServer()
	progressStarted := make(chan struct{})
	releaseProgress := make(chan struct{})
	progressDone := make(chan struct{})
	require.NoError(t, plugin.RegisterExecutor(ExecutorResearch, taskHandlerFunc(func(ctx context.Context, req *ExecutionRequest, emit *EventEmitter) error {
		go func() {
			close(progressStarted)
			<-releaseProgress
			_ = emit.Progress(req.Task.GetTaskId(), 1, "late progress")
			close(progressDone)
		}()
		<-progressStarted
		if err := emit.Outcome(&nibexecutorv1.Outcome{
			Status:             string(model.TaskStatusSucceeded),
			OutcomeDigest:      "first",
			FinishedAtUnixNano: time.Now().UnixNano(),
		}); err != nil {
			return err
		}
		close(releaseProgress)
		<-progressDone
		_ = emit.Outcome(&nibexecutorv1.Outcome{
			Status:             string(model.TaskStatusSucceeded),
			OutcomeDigest:      "duplicate",
			FinishedAtUnixNano: time.Now().UnixNano(),
		})
		return nil
	})))
	client := startTestPluginServer(t, plugin)
	stream, err := client.Execute(t.Context(), executeRequest(t, "task-terminal", "lease-terminal", ExecutorResearch))
	require.NoError(t, err)

	events := drainExecuteEvents(t, stream)
	outcomes := 0
	outcomeIndex := -1
	for index, event := range events {
		if event.GetOutcome() != nil {
			outcomes++
			outcomeIndex = index
		}
		if progress := event.GetProgress(); progress != nil {
			assert.NotEqual(t, "late progress", progress.GetMessage())
		}
	}
	assert.Equal(t, 1, outcomes)
	require.NotEqual(t, -1, outcomeIndex)
	assert.Equal(t, len(events)-1, outcomeIndex, "terminal outcome must be the last frame")
	assert.Equal(t, "first", events[outcomeIndex].GetOutcome().GetOutcomeDigest())
}

func TestExecuteCanceledHandlerDoesNotSynthesizeSuccess(t *testing.T) {
	t.Parallel()
	plugin := NewServer()
	started := make(chan struct{})
	require.NoError(t, plugin.RegisterExecutor(ExecutorResearch, taskHandlerFunc(func(ctx context.Context, req *ExecutionRequest, emit *EventEmitter) error {
		close(started)
		<-ctx.Done()
		return nil
	})))
	client := startTestPluginServer(t, plugin)
	stream, err := client.Execute(t.Context(), executeRequest(t, "task-canceled", "lease-canceled", ExecutorResearch))
	require.NoError(t, err)
	<-started

	cancelResp, err := client.Cancel(t.Context(), &nibexecutorv1.CancelRequest{TaskId: "task-canceled", LeaseId: "lease-canceled"})
	require.NoError(t, err)
	require.True(t, cancelResp.GetAccepted())

	var received []*nibexecutorv1.ExecuteEvent
	var terminalErr error
	for {
		event, recvErr := stream.Recv()
		if recvErr != nil {
			terminalErr = recvErr
			break
		}
		received = append(received, event)
	}
	assert.Equal(t, codes.Canceled, status.Code(terminalErr))
	for _, event := range received {
		if outcome := event.GetOutcome(); outcome != nil {
			assert.NotEqual(t, string(model.TaskStatusSucceeded), outcome.GetStatus())
		}
	}
}

func TestRegisterExecutorRejectsInvalidRegistrations(t *testing.T) {
	t.Parallel()
	plugin := NewServer()
	require.Error(t, plugin.RegisterExecutor("unknown.executor", taskHandlerFunc(func(context.Context, *ExecutionRequest, *EventEmitter) error {
		return nil
	})))
	require.Error(t, plugin.RegisterExecutor(ExecutorResearch, nil))
}

func TestNibExecServer_Adversarial(t *testing.T) {
	t.Parallel()

	t.Run("probe 1 duplicate task id and concurrent emitter heartbeat", func(t *testing.T) {
		t.Parallel()
		gate := &heartbeatGate{entered: make(chan struct{}), release: make(chan struct{})}
		plugin := NewServer()
		plugin.heartbeatInterval = 5 * time.Millisecond
		started := make(chan struct{})
		releaseHandler := make(chan struct{})
		progressAttempted := make(chan struct{})
		require.NoError(t, plugin.RegisterExecutor(ExecutorResearch, taskHandlerFunc(func(ctx context.Context, req *ExecutionRequest, emit *EventEmitter) error {
			close(started)
			<-releaseHandler
			close(progressAttempted)
			if err := emit.Progress(req.Task.GetTaskId(), 1, "progress-1"); err != nil {
				return err
			}
			return emit.Outcome(&nibexecutorv1.Outcome{
				Status:             string(model.TaskStatusSucceeded),
				OutcomeDigest:      "probe-1",
				FinishedAtUnixNano: time.Now().UnixNano(),
			})
		})))
		client := startTestPluginServer(t, &gatedPlugin{ExecutorPluginServer: plugin, gate: gate})

		first, err := client.Execute(t.Context(), executeRequest(t, "task-1", "lease-1", ExecutorResearch))
		require.NoError(t, err)
		<-started

		second, err := client.Execute(t.Context(), executeRequest(t, "task-1", "lease-2", ExecutorResearch))
		require.NoError(t, err)
		_, err = second.Recv()
		assert.Equal(t, codes.AlreadyExists, status.Code(err))

		select {
		case <-gate.entered:
		case <-time.After(5 * time.Second):
			t.Fatal("heartbeat did not contend with handler emission")
		}
		close(releaseHandler)
		<-progressAttempted
		time.Sleep(20 * time.Millisecond)
		close(gate.release)

		events := drainExecuteEvents(t, first)
		heartbeats := 0
		progresses := 0
		outcomes := 0
		outcomeIndex := -1
		for index, event := range events {
			switch {
			case event.GetHeartbeat() != nil:
				heartbeats++
			case event.GetProgress() != nil:
				progresses++
			case event.GetOutcome() != nil:
				outcomes++
				outcomeIndex = index
			}
		}
		assert.GreaterOrEqual(t, heartbeats, 1)
		assert.Equal(t, 1, progresses)
		assert.Equal(t, 1, outcomes)
		require.NotEqual(t, -1, outcomeIndex)
		assert.Equal(t, len(events)-1, outcomeIndex)
		assert.Equal(t, "probe-1", events[outcomeIndex].GetOutcome().GetOutcomeDigest())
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

		endedCancel, err := client.Cancel(t.Context(), &nibexecutorv1.CancelRequest{TaskId: "task-3", LeaseId: "lease-3"})
		require.NoError(t, err)
		assert.False(t, endedCancel.GetAccepted())
		assert.Equal(t, "no active execution", endedCancel.GetReason())
		endedPause, err := client.Pause(t.Context(), &nibexecutorv1.PauseRequest{TaskId: "task-3", LeaseId: "lease-3"})
		require.NoError(t, err)
		assert.False(t, endedPause.GetAccepted())
		assert.Equal(t, "no active execution", endedPause.GetReason())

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
		require.ErrorIs(t, err, io.EOF)
		_, err = execStream.Recv()
		assert.Equal(t, codes.Canceled, status.Code(err))
	})
}
