package research_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	goruntime "runtime"
	"sync"
	"testing"

	"github.com/lonegunmanb/r42/internal/harness"
	modulespec "github.com/lonegunmanb/r42/internal/module/spec"
	"github.com/lonegunmanb/r42/internal/nibexec/research"
	"github.com/lonegunmanb/r42/internal/nibexec/taskapi"
	researchspec "github.com/lonegunmanb/r42/internal/research/spec"
	"github.com/lonegunmanb/r42/internal/sandbox"
	nibharness "github.com/lonegunmanb/sofa/nib/harness"
	harnessinstaller "github.com/lonegunmanb/sofa/nib/harness/installer"
	"github.com/lonegunmanb/sofa/nib/harness/runtime"
	"github.com/lonegunmanb/sofa/nib/model"
	nibexecutorv1 "github.com/lonegunmanb/sofa/nib/pkg/nibexecutor/v1"
	harnessv2 "github.com/lonegunmanb/sofa/nib/sdk/go/harnessv2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
)

type countingReleaseFetcher struct {
	mu    sync.Mutex
	calls int
	err   error
}

func (f *countingReleaseFetcher) FetchReleaseAsset(context.Context, string, string, string, string, string, string) ([]byte, error) {
	f.mu.Lock()
	f.calls++
	f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	return nil, errors.New("unexpected release fetch")
}

func (f *countingReleaseFetcher) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

type launcherSpy struct {
	mu       sync.Mutex
	prepared []harnessinstaller.PreparedPlugin
	requests []research.PhaseOpenRequest
	behavior func(context.Context, fakeTurnCall) (runtime.TurnSummary, error)
}

func (s *launcherSpy) launch(_ context.Context, prepared harnessinstaller.PreparedPlugin, req research.PhaseOpenRequest) (runtime.Opener, func() error, error) {
	s.mu.Lock()
	s.prepared = append(s.prepared, prepared)
	s.requests = append(s.requests, req)
	s.mu.Unlock()
	return &fakeOpener{phase: req.Phase, behavior: s.behavior}, func() error { return nil }, nil
}

func (s *launcherSpy) calls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.requests)
}

func remoteHarnessPlan() modulespec.ResearchPlan {
	plan := testPlan(researchspec.PhaseModeResearchOnly, 2, 2)
	plan.Harness = &harness.Spec{
		Name:      "remote-harness",
		Source:    "github.com/acme/harness-remote",
		Version:   "1.2.3",
		Signature: "none",
	}
	plan.Sandbox = &sandbox.Spec{Runtime: "container", Image: "research:latest", Network: "bridge"}
	return plan
}

func remoteHarnessLock(platformKey, assetName, digest, version string) nibharness.PluginLockFile {
	assets := map[string]nibharness.PluginAsset{
		platformKey: {Filename: assetName, SHA256: digest},
	}
	if platformKey != "linux_amd64" {
		assets["linux_amd64"] = nibharness.PluginAsset{
			Filename: "nib-harness-remote-harness_linux_amd64.zip",
			SHA256:   digest,
		}
	}
	return nibharness.PluginLockFile{
		FormatVersion: nibharness.LockFormatVersion,
		Plugins: []nibharness.PluginLockEntry{
			{
				Name:              "remote-harness",
				Source:            "github.com/acme/harness-remote",
				Version:           version,
				VerifiedSignature: "none",
				Assets:            assets,
			},
		},
	}
}

func writeRemoteHarnessCache(t *testing.T, cacheRoot, platformKey, digest string) string {
	t.Helper()
	cacheDir := filepath.Join(cacheRoot, "github.com", "acme", "harness-remote", "1.2.3", platformKey)
	require.NoError(t, os.MkdirAll(cacheDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(cacheDir, ".verified.sha256"), []byte(digest+"\n"), 0o600))
	exeName := "nib-harness-remote-harness"
	if goruntime.GOOS == "windows" {
		exeName += ".exe"
	}
	exePath := filepath.Join(cacheDir, exeName)
	require.NoError(t, os.WriteFile(exePath, []byte("fixture"), 0o755))
	return exePath
}

func requestWithPayload(t *testing.T, payload []byte) *taskapi.ExecutionRequest {
	t.Helper()
	return &taskapi.ExecutionRequest{
		Task: &nibexecutorv1.AssignedTask{TaskId: "task-1", LeaseId: "lease-1"},
		Spec: model.TaskSpec{
			TaskID:   "task-1",
			Executor: research.ExecutorResearchV1,
			Payload:  payload,
		},
	}
}

func TestResearchExecutor_RemoteHarnessLockResolution(t *testing.T) {
	t.Parallel()

	const digest = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	platformKey := goruntime.GOOS + "_" + goruntime.GOARCH
	assetName := "nib-harness-remote-harness_" + platformKey + ".zip"

	t.Run("valid_lock_cache_reaches_launcher", func(t *testing.T) {
		t.Parallel()

		workspace := t.TempDir()
		cacheRoot := t.TempDir()
		exePath := writeRemoteHarnessCache(t, cacheRoot, platformKey, digest)
		lock := remoteHarnessLock(platformKey, assetName, digest, "1.2.3")
		plan := remoteHarnessPlan()
		payload, err := json.Marshal(research.ResearchTaskPayload{
			ResearchPlan: plan,
			WorkspaceDir: workspace,
			PluginLock:   &lock,
		})
		require.NoError(t, err)

		fetcher := &countingReleaseFetcher{}
		spy := &launcherSpy{behavior: completePhaseBehavior(map[string]string{research.PhaseFinalQC: "pass"})}
		opener := &research.ContainerSessionOpener{
			Installer:      harnessinstaller.NewInstaller(),
			CacheRoot:      cacheRoot,
			ReleaseFetcher: fetcher,
			Launcher:       spy.launch,
		}
		executor := research.NewResearchExecutor(opener)
		stream := &recordingStream{}
		req := requestWithPayload(t, payload)

		require.NoError(t, executor.Execute(context.Background(), req, taskapi.NewEventEmitter(stream, nil)))
		assert.Equal(t, 0, fetcher.callCount(), "verified cache hit must not fetch a release")
		require.Positive(t, spy.calls())
		spy.mu.Lock()
		prepared := append([]harnessinstaller.PreparedPlugin(nil), spy.prepared...)
		requests := append([]research.PhaseOpenRequest(nil), spy.requests...)
		spy.mu.Unlock()
		assert.Equal(t, exePath, prepared[0].HostPath)
		assert.Equal(t, workspace, requests[0].WorkspaceDir)
		assert.Equal(t, "bridge", requests[0].Sandbox.Network)
	})

	for _, tc := range []struct {
		name      string
		lock      *nibharness.PluginLockFile
		withCache bool
	}{
		{name: "missing_lock_fails_closed", lock: nil, withCache: true},
		{name: "wrong_version_fails_closed", lock: func() *nibharness.PluginLockFile {
			lock := remoteHarnessLock(platformKey, assetName, digest, "9.9.9")
			return &lock
		}(), withCache: true},
		{name: "wrong_digest_fails_closed", lock: func() *nibharness.PluginLockFile {
			lock := remoteHarnessLock(platformKey, assetName, "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff", "1.2.3")
			return &lock
		}(), withCache: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			workspace := t.TempDir()
			cacheRoot := t.TempDir()
			if tc.withCache {
				writeRemoteHarnessCache(t, cacheRoot, platformKey, digest)
			}
			plan := remoteHarnessPlan()
			payload, err := json.Marshal(research.ResearchTaskPayload{
				ResearchPlan: plan,
				WorkspaceDir: workspace,
				PluginLock:   tc.lock,
			})
			require.NoError(t, err)

			fetcher := &countingReleaseFetcher{}
			spy := &launcherSpy{behavior: completePhaseBehavior(map[string]string{research.PhaseFinalQC: "pass"})}
			opener := &research.ContainerSessionOpener{
				Installer:      harnessinstaller.NewInstaller(),
				CacheRoot:      cacheRoot,
				ReleaseFetcher: fetcher,
				Launcher:       spy.launch,
			}
			executor := research.NewResearchExecutor(opener)
			stream := &recordingStream{}
			req := requestWithPayload(t, payload)

			err = executor.Execute(context.Background(), req, taskapi.NewEventEmitter(stream, nil))
			require.Error(t, err)
			assert.Zero(t, spy.calls(), "invalid or absent lock must never reach the launcher")
		})
	}
}

type capturingV2Client struct {
	harnessv2.AgentHarnessClient
	mu     sync.Mutex
	opened []*harnessv2.OpenSessionRequest
}

func (c *capturingV2Client) GetCapabilities(context.Context, *harnessv2.GetCapabilitiesRequest, ...grpc.CallOption) (*harnessv2.GetCapabilitiesResponse, error) {
	return &harnessv2.GetCapabilitiesResponse{
		ProtocolVersion: 2,
		BuiltinTools:    []*harnessv2.BuiltinToolSpec{{Name: "read"}},
	}, nil
}

func (c *capturingV2Client) OpenSession(_ context.Context, in *harnessv2.OpenSessionRequest, _ ...grpc.CallOption) (*harnessv2.OpenSessionResponse, error) {
	c.mu.Lock()
	c.opened = append(c.opened, in)
	c.mu.Unlock()
	return nil, errors.New("capture complete")
}

func (c *capturingV2Client) lastOpenSession() *harnessv2.OpenSessionRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.opened) == 0 {
		return nil
	}
	return c.opened[len(c.opened)-1]
}

func captureV2OpenSessionRequest(t *testing.T, cfg runtime.SessionConfig) *harnessv2.OpenSessionRequest {
	t.Helper()
	client := &capturingV2Client{}
	opener := runtime.NewGRPCClientOpener(client)
	_, err := opener.Open(context.Background(), cfg)
	require.Error(t, err)
	req := client.lastOpenSession()
	require.NotNil(t, req)
	return req
}

func TestResearchExecutor_ContainerAndHostWorkingDirectoryAtV2Seam(t *testing.T) {
	t.Parallel()

	workspace := t.TempDir()
	for _, tc := range []struct {
		name        string
		runtimeName string
		wantWorkDir string
	}{
		{name: "oci_uses_mounted_workspace", runtimeName: "container", wantWorkDir: "/workspace"},
		{name: "host_uses_host_workspace", runtimeName: "host", wantWorkDir: workspace},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			plan := testPlan(researchspec.PhaseModeResearchOnly, 2, 2)
			plan.Sandbox = &sandbox.Spec{Runtime: tc.runtimeName, Image: "research:latest", Network: "bridge"}
			opener := &fakeSessionOpener{behavior: completePhaseBehavior(map[string]string{research.PhaseFinalQC: "pass"})}
			stream := &recordingStream{}
			req := testExecutionRequest(t, plan, workspace, nil)
			require.NoError(t, research.NewResearchExecutor(opener).Execute(context.Background(), req, taskapi.NewEventEmitter(stream, nil)))

			var researchRecord *recordedPhase
			for _, record := range opener.snapshot() {
				if record.Request.Phase == research.PhaseResearch {
					researchRecord = record
					break
				}
			}
			require.NotNil(t, researchRecord)
			assert.Equal(t, workspace, researchRecord.Request.WorkspaceDir)
			assert.Equal(t, "bridge", researchRecord.Request.Sandbox.Network)
			require.Len(t, researchRecord.Openers, 1)
			require.Len(t, researchRecord.Openers[0].configs, 1)

			v2Req := captureV2OpenSessionRequest(t, researchRecord.Openers[0].configs[0])
			assert.Equal(t, tc.wantWorkDir, v2Req.GetWorkingDirectory())
		})
	}
}

func TestResearchExecutor_HarnessOptionsAtV2Seam(t *testing.T) {
	t.Parallel()

	researchOptions := map[string]any{
		"mode":   "research",
		"nested": map[string]any{"depth": float64(2)},
	}
	qcOptions := map[string]any{
		"mode":   "qc",
		"nested": map[string]any{"depth": float64(1)},
	}
	plan := testPlan(researchspec.PhaseModeFull, 2, 2)
	plan.Harness = &harness.Spec{Name: "research-harness", Source: "local", Version: "1.0.0", Options: researchOptions}
	plan.QCPhase = &modulespec.PhaseExecutionSpec{
		Harness: &harness.Spec{Name: "qc-harness", Source: "local", Version: "1.0.0", Options: qcOptions},
		Model:   "qc-model",
	}
	opener := &fakeSessionOpener{behavior: completePhaseBehavior(map[string]string{
		research.PhaseCollectionQC: "sufficient",
		research.PhaseFinalQC:      "pass",
	})}
	stream := &recordingStream{}
	req := testExecutionRequest(t, plan, t.TempDir(), nil)
	require.NoError(t, research.NewResearchExecutor(opener).Execute(context.Background(), req, taskapi.NewEventEmitter(stream, nil)))

	configsByPhase := map[string]runtime.SessionConfig{}
	for _, record := range opener.snapshot() {
		require.Len(t, record.Openers, 1)
		require.Len(t, record.Openers[0].configs, 1)
		configsByPhase[record.Request.Phase] = record.Openers[0].configs[0]
	}
	researchReq := captureV2OpenSessionRequest(t, configsByPhase[research.PhaseResearch])
	var gotResearch map[string]any
	require.NoError(t, json.Unmarshal(researchReq.GetHarnessOptionsJson(), &gotResearch))
	assert.Equal(t, researchOptions, gotResearch)

	qcReq := captureV2OpenSessionRequest(t, configsByPhase[research.PhaseFinalQC])
	var gotQC map[string]any
	require.NoError(t, json.Unmarshal(qcReq.GetHarnessOptionsJson(), &gotQC))
	assert.Equal(t, qcOptions, gotQC)

	omittedPlan := testPlan(researchspec.PhaseModeResearchOnly, 2, 2)
	omittedPlan.Harness.Options = nil
	omittedPlan.QCPhase = &modulespec.PhaseExecutionSpec{Harness: &harness.Spec{Name: "qc-harness", Source: "local", Version: "1.0.0"}, Model: "qc-model"}
	omittedOpener := &fakeSessionOpener{behavior: completePhaseBehavior(map[string]string{research.PhaseFinalQC: "pass"})}
	omittedStream := &recordingStream{}
	omittedReq := testExecutionRequest(t, omittedPlan, t.TempDir(), nil)
	require.NoError(t, research.NewResearchExecutor(omittedOpener).Execute(context.Background(), omittedReq, taskapi.NewEventEmitter(omittedStream, nil)))
	for _, record := range omittedOpener.snapshot() {
		require.Len(t, record.Openers, 1)
		require.Len(t, record.Openers[0].configs, 1)
		v2Req := captureV2OpenSessionRequest(t, record.Openers[0].configs[0])
		assert.Empty(t, v2Req.GetHarnessOptionsJson())
	}
}
