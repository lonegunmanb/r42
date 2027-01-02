package research_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lonegunmanb/r42/internal/harness"
	modulespec "github.com/lonegunmanb/r42/internal/module/spec"
	"github.com/lonegunmanb/r42/internal/nibexec/research"
	"github.com/lonegunmanb/r42/internal/nibexec/taskapi"
	"github.com/lonegunmanb/r42/internal/provider"
	researchspec "github.com/lonegunmanb/r42/internal/research/spec"
	"github.com/lonegunmanb/r42/internal/sandbox"
	"github.com/lonegunmanb/sofa/nib/harness/runtime"
	"github.com/lonegunmanb/sofa/nib/model"
	nibexecutorv1 "github.com/lonegunmanb/sofa/nib/pkg/nibexecutor/v1"
	"github.com/lonegunmanb/sofa/nib/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"
	"google.golang.org/grpc"
)

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m, goleak.Cleanup(func(exitCode int) {
		os.Exit(exitCode)
	}))
}

type stubOpener struct {
	openedCfg runtime.SessionConfig
}

func (s *stubOpener) Capabilities(context.Context) (runtime.Capabilities, error) {
	return runtime.Capabilities{
		ProtocolVersion: 2,
		BuiltinTools:    []runtime.BuiltinToolSpec{{Name: "read"}},
	}, nil
}

func (s *stubOpener) Open(_ context.Context, cfg runtime.SessionConfig) (runtime.Session, error) {
	s.openedCfg = cfg
	return nil, nil
}

func TestWrapClosedWorldOpener_BlocksCaseInsensitiveAndDelegates(t *testing.T) {
	t.Parallel()

	inner := &stubOpener{}
	wrapped := research.WrapClosedWorldOpener(inner, []string{"bash", "web_fetch"})

	caps, err := wrapped.Capabilities(context.Background())
	require.NoError(t, err)
	assert.Equal(t, uint32(2), caps.ProtocolVersion)

	_, err = wrapped.Open(context.Background(), runtime.SessionConfig{
		PreToolUseHook: func(context.Context, runtime.PreToolUseInput) (runtime.PreToolUseOutput, error) {
			return runtime.PreToolUseOutput{Allow: true, AdditionalContext: "delegated"}, nil
		},
	})
	require.NoError(t, err)
	require.NotNil(t, inner.openedCfg.PreToolUseHook)

	denied, err := inner.openedCfg.PreToolUseHook(context.Background(), runtime.PreToolUseInput{ToolName: "BASH"})
	require.NoError(t, err)
	assert.False(t, denied.Allow)
	assert.NotEmpty(t, denied.DenyReason)

	allowed, err := inner.openedCfg.PreToolUseHook(context.Background(), runtime.PreToolUseInput{ToolName: "read"})
	require.NoError(t, err)
	assert.True(t, allowed.Allow)
	assert.Equal(t, "delegated", allowed.AdditionalContext)
}

func TestContextGovernor_AppliesSessionLimits(t *testing.T) {
	t.Parallel()

	inner := &stubOpener{}
	wrapped := research.NewContextGovernor(inner, 128000, 102400)

	_, err := wrapped.Open(context.Background(), runtime.SessionConfig{})
	require.NoError(t, err)
	assert.Equal(t, int64(128000), inner.openedCfg.ContextWindowTokens)
	assert.Equal(t, int64(102400), inner.openedCfg.AutoCompactTokenLimit)
}

func TestBlockedToolsForPhaseAndReadOnly(t *testing.T) {
	t.Parallel()

	assert.Contains(t, research.BlockedToolsForPhase(research.PhaseCollection), "web_fetch")
	assert.Contains(t, research.BlockedToolsForPhase(research.PhaseCollection), "curl")
	assert.Contains(t, research.BlockedToolsForPhase(research.PhaseResearch), "bash")
	assert.True(t, research.IsReadOnlyPhase(research.PhaseCollectionQC))
	assert.True(t, research.IsReadOnlyPhase(research.PhaseFinalQC))
	assert.False(t, research.IsReadOnlyPhase(research.PhaseCollection))
	assert.False(t, research.IsReadOnlyPhase(research.PhaseResearch))
}

// --- fake harness infrastructure ---

type fakeTurnCall struct {
	Phase        string
	SessionIndex int
	Turn         int
	Prompt       string
	Config       runtime.SessionConfig
	OnEvent      func(runtime.Event)
}

type fakeOpener struct {
	phase    string
	behavior func(ctx context.Context, call fakeTurnCall) (runtime.TurnSummary, error)

	mu       sync.Mutex
	configs  []runtime.SessionConfig
	sessions []*fakeSession
}

func (o *fakeOpener) Capabilities(context.Context) (runtime.Capabilities, error) {
	return runtime.Capabilities{
		ProtocolVersion: 2,
		BuiltinTools: []runtime.BuiltinToolSpec{
			{Name: "read", Category: runtime.ToolCategoryRead},
			{Name: "edit", Category: runtime.ToolCategoryWrite},
			{Name: "bash", Category: runtime.ToolCategoryExec},
		},
	}, nil
}

func (o *fakeOpener) Open(_ context.Context, cfg runtime.SessionConfig) (runtime.Session, error) {
	o.mu.Lock()
	index := len(o.configs)
	o.configs = append(o.configs, cfg)
	sess := &fakeSession{
		id:           fmt.Sprintf("%s-session-%d", o.phase, index),
		phase:        o.phase,
		sessionIndex: index,
		cfg:          cfg,
		behavior:     o.behavior,
	}
	o.sessions = append(o.sessions, sess)
	o.mu.Unlock()
	return sess, nil
}

type fakeSession struct {
	id           string
	phase        string
	sessionIndex int
	cfg          runtime.SessionConfig
	behavior     func(ctx context.Context, call fakeTurnCall) (runtime.TurnSummary, error)

	mu       sync.Mutex
	prompts  []string
	turns    int
	closeCnt int
}

func (s *fakeSession) ID() string { return s.id }

func (s *fakeSession) RunTurn(ctx context.Context, prompt string, onEvent func(runtime.Event)) (runtime.TurnSummary, error) {
	s.mu.Lock()
	s.turns++
	turn := s.turns
	s.prompts = append(s.prompts, prompt)
	s.mu.Unlock()
	if s.behavior == nil {
		return runtime.TurnSummary{FinalContent: "ok"}, nil
	}
	return s.behavior(ctx, fakeTurnCall{
		Phase:        s.phase,
		SessionIndex: s.sessionIndex,
		Turn:         turn,
		Prompt:       prompt,
		Config:       s.cfg,
		OnEvent:      onEvent,
	})
}

func (s *fakeSession) Flush(context.Context) error  { return nil }
func (s *fakeSession) Abort(context.Context) error  { return nil }
func (s *fakeSession) Resume(context.Context) error { return nil }
func (s *fakeSession) ReadMCPResource(context.Context, string, string) ([]runtime.MCPResourceContent, error) {
	return nil, nil
}

func (s *fakeSession) Close(context.Context) error {
	s.mu.Lock()
	s.closeCnt++
	s.mu.Unlock()
	return nil
}

type recordedPhase struct {
	Request      research.PhaseOpenRequest
	CleanupCalls int
	Openers      []*fakeOpener
}

type fakeSessionOpener struct {
	behavior func(ctx context.Context, call fakeTurnCall) (runtime.TurnSummary, error)

	mu     sync.Mutex
	phases []*recordedPhase
}

func (s *fakeSessionOpener) OpenPhase(_ context.Context, req research.PhaseOpenRequest) (runtime.Opener, func() error, error) {
	opener := &fakeOpener{phase: req.Phase, behavior: s.behavior}
	record := &recordedPhase{Request: req, Openers: []*fakeOpener{opener}}
	s.mu.Lock()
	s.phases = append(s.phases, record)
	s.mu.Unlock()
	cleanup := func() error {
		s.mu.Lock()
		record.CleanupCalls++
		s.mu.Unlock()
		return nil
	}
	return opener, cleanup, nil
}

func (s *fakeSessionOpener) snapshot() []*recordedPhase {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*recordedPhase, len(s.phases))
	copy(out, s.phases)
	return out
}

type recordingStream struct {
	grpc.ServerStream
	mu     sync.Mutex
	events []*nibexecutorv1.ExecuteEvent
}

func (s *recordingStream) Context() context.Context { return context.Background() }

func (s *recordingStream) Send(event *nibexecutorv1.ExecuteEvent) error {
	s.mu.Lock()
	s.events = append(s.events, event)
	s.mu.Unlock()
	return nil
}

func (s *recordingStream) progressMessages() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, event := range s.events {
		if progress := event.GetProgress(); progress != nil {
			out = append(out, progress.GetMessage())
		}
	}
	return out
}

func (s *recordingStream) outcome() *nibexecutorv1.Outcome {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, event := range s.events {
		if outcome := event.GetOutcome(); outcome != nil {
			return outcome
		}
	}
	return nil
}

func testPlan(mode researchspec.PhaseMode, maxCollectionRounds, maxFinalQCRounds int) modulespec.ResearchPlan {
	maxCollection := maxCollectionRounds
	plan := modulespec.ResearchPlan{
		Config: researchspec.Config{
			PhaseMode:           mode,
			Model:               "root-model",
			Profile:             "root-profile",
			SystemPrompt:        "research system prompt",
			CollectionBatchSize: 10,
			MaxCollectionRounds: &maxCollection,
			ContextGovernor: researchspec.ContextGovernorConfig{
				ContextWindow:         128000,
				AutoCompactTokenLimit: 102400,
				ReadOnlyCallCap:       25,
			},
			QC: &researchspec.QCConfig{MaxRounds: maxFinalQCRounds},
		},
		Harness:  &harness.Spec{Name: "root-harness", Source: "local", Version: "1.0.0"},
		Provider: &provider.Config{Type: provider.TypeOpenAI, Endpoint: "http://127.0.0.1:8080"},
		Sandbox:  &sandbox.Spec{Runtime: "container", Image: "research:latest", Network: "bridge"},
	}
	return plan
}

func testExecutionRequest(t *testing.T, plan modulespec.ResearchPlan, workspace string, pause <-chan struct{}) *taskapi.ExecutionRequest {
	t.Helper()
	payload, err := json.Marshal(research.ResearchTaskPayload{
		ResearchPlan: plan,
		WorkspaceDir: workspace,
	})
	require.NoError(t, err)
	return &taskapi.ExecutionRequest{
		Task: &nibexecutorv1.AssignedTask{TaskId: "task-1", LeaseId: "lease-1"},
		Spec: model.TaskSpec{
			TaskID:   "task-1",
			Executor: research.ExecutorResearchV1,
			Payload:  payload,
		},
		Pause: pause,
	}
}

func invokeTool(cfg runtime.SessionConfig, name string, arguments any) (runtime.ToolOutput, error) {
	handler, ok := cfg.ToolHandlers[name]
	if !ok {
		return runtime.ToolOutput{}, fmt.Errorf("tool %q is not registered", name)
	}
	raw, err := json.Marshal(arguments)
	if err != nil {
		return runtime.ToolOutput{}, err
	}
	return handler(context.Background(), runtime.ToolInvocation{
		ToolCallID:    name + "-call",
		ToolName:      name,
		ArgumentsJSON: raw,
	})
}

// --- phase mode and heterogeneous execution tests ---

func TestResearchExecutor_PhaseModes(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		mode       researchspec.PhaseMode
		wantPhases []string
	}{
		{name: "full", mode: researchspec.PhaseModeFull, wantPhases: []string{research.PhaseCollection, research.PhaseCollectionQC, research.PhaseResearch, research.PhaseFinalQC}},
		{name: "collection_only", mode: researchspec.PhaseModeCollectionOnly, wantPhases: []string{research.PhaseCollection, research.PhaseCollectionQC}},
		{name: "research_only", mode: researchspec.PhaseModeResearchOnly, wantPhases: []string{research.PhaseResearch, research.PhaseFinalQC}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			opener := &fakeSessionOpener{
				behavior: func(_ context.Context, call fakeTurnCall) (runtime.TurnSummary, error) {
					summary := "done"
					switch call.Phase {
					case research.PhaseCollectionQC:
						summary = "sufficient"
					case research.PhaseFinalQC:
						summary = "pass"
					}
					handler := call.Config.ToolHandlers["complete"]
					require.NotNil(t, handler)
					raw, err := json.Marshal(map[string]any{"summary": summary})
					require.NoError(t, err)
					_, err = handler(context.Background(), runtime.ToolInvocation{ToolName: "complete", ArgumentsJSON: raw})
					require.NoError(t, err)
					return runtime.TurnSummary{FinalContent: "done"}, nil
				},
			}
			executor := research.NewResearchExecutor(opener)
			stream := &recordingStream{}
			emitter := taskapi.NewEventEmitter(stream, nil)
			req := testExecutionRequest(t, testPlan(tc.mode, 2, 2), t.TempDir(), nil)

			require.NoError(t, executor.Execute(context.Background(), req, emitter))

			phases := opener.snapshot()
			got := make([]string, 0, len(phases))
			for _, record := range phases {
				got = append(got, record.Request.Phase)
				assert.Equal(t, 1, record.CleanupCalls, "cleanup must run once for phase %s", record.Request.Phase)
				assert.Equal(t, "bridge", record.Request.Sandbox.Network, "sandbox network must be preserved")
				require.Len(t, record.Openers, 1)
				require.Len(t, record.Openers[0].configs, 1)
				sessionCfg := record.Openers[0].configs[0]
				assert.Equal(t, int64(128000), sessionCfg.ContextWindowTokens)
				assert.Equal(t, int64(102400), sessionCfg.AutoCompactTokenLimit)
				assert.True(t, sessionCfg.ExcludedTools.Configured)
				assert.NotEmpty(t, sessionCfg.ExcludedTools.Names)
			}
			assert.Equal(t, tc.wantPhases, got)
			outcome := stream.outcome()
			require.NotNil(t, outcome)
			assert.Equal(t, string(model.TaskStatusSucceeded), outcome.GetStatus())
			messages := strings.Join(stream.progressMessages(), "\n")
			for _, phase := range tc.wantPhases {
				assert.Contains(t, messages, "phase:"+phase)
			}
		})
	}
}

func TestResearchExecutor_HeterogeneousPhaseModelsAndNetwork(t *testing.T) {
	t.Parallel()

	plan := testPlan(researchspec.PhaseModeFull, 2, 2)
	researchHarness := harness.Spec{Name: "research-harness", Source: "local", Version: "2.0.0"}
	researchKey := "research-secret"
	researchProvider := &provider.Config{Type: provider.TypeAnthropic, Endpoint: "http://127.0.0.1:9000", APIKey: &researchKey}
	plan.Harness = &researchHarness
	plan.Provider = researchProvider
	plan.Config.Model = "research-model"
	qcHarness := harness.Spec{Name: "qc-harness", Source: "local", Version: "3.0.0"}
	qcProvider := &provider.Config{Type: provider.TypeOpenAI, Endpoint: "http://127.0.0.1:9001"}
	plan.QCPhase = &modulespec.PhaseExecutionSpec{Harness: &qcHarness, Model: "qc-model"}
	plan.QCProvider = qcProvider
	plan.Sandbox.Network = "bridge"

	opener := &fakeSessionOpener{
		behavior: func(_ context.Context, call fakeTurnCall) (runtime.TurnSummary, error) {
			summary := "done"
			if call.Phase == research.PhaseCollectionQC {
				summary = "sufficient"
			}
			if call.Phase == research.PhaseFinalQC {
				summary = "pass"
			}
			handler := call.Config.ToolHandlers["complete"]
			raw, _ := json.Marshal(map[string]any{"summary": summary})
			_, err := handler(context.Background(), runtime.ToolInvocation{ToolName: "complete", ArgumentsJSON: raw})
			require.NoError(t, err)
			return runtime.TurnSummary{FinalContent: "done"}, nil
		},
	}
	executor := research.NewResearchExecutor(opener)
	stream := &recordingStream{}
	emitter := taskapi.NewEventEmitter(stream, nil)
	req := testExecutionRequest(t, plan, t.TempDir(), nil)

	require.NoError(t, executor.Execute(context.Background(), req, emitter))

	byPhase := make(map[string]research.PhaseOpenRequest)
	configsByPhase := make(map[string]runtime.SessionConfig)
	for _, record := range opener.snapshot() {
		byPhase[record.Request.Phase] = record.Request
		assert.Equal(t, 1, record.CleanupCalls)
		require.Len(t, record.Openers, 1)
		require.Len(t, record.Openers[0].configs, 1)
		configsByPhase[record.Request.Phase] = record.Openers[0].configs[0]
	}
	researchReq := byPhase[research.PhaseResearch]
	assert.Equal(t, researchHarness.Name, researchReq.Harness.Name)
	assert.Equal(t, "research-model", researchReq.Model)
	require.NotNil(t, researchReq.Provider)
	assert.Equal(t, researchProvider.Endpoint, researchReq.Provider.Endpoint)
	assert.Equal(t, "bridge", researchReq.Sandbox.Network)

	finalQCReq := byPhase[research.PhaseFinalQC]
	assert.Equal(t, qcHarness.Name, finalQCReq.Harness.Name)
	assert.Equal(t, "qc-model", finalQCReq.Model)
	require.NotNil(t, finalQCReq.Provider)
	assert.Equal(t, qcProvider.Endpoint, finalQCReq.Provider.Endpoint)
	assert.Equal(t, "bridge", finalQCReq.Sandbox.Network)

	researchCfg := configsByPhase[research.PhaseResearch]
	require.NotNil(t, researchCfg.Provider)
	assert.Equal(t, "anthropic", researchCfg.Provider.Type)
	assert.Equal(t, researchProvider.Endpoint, researchCfg.Provider.BaseURL)
	assert.Equal(t, "research-model", researchCfg.Provider.ModelID)
	assert.Equal(t, researchKey, researchCfg.Provider.APIKey)
	assert.Empty(t, researchCfg.HarnessEnv, "credentials must travel via SessionConfig.Provider")

	finalQCCfg := configsByPhase[research.PhaseFinalQC]
	require.NotNil(t, finalQCCfg.Provider)
	assert.Equal(t, "openai", finalQCCfg.Provider.Type)
	assert.Equal(t, qcProvider.Endpoint, finalQCCfg.Provider.BaseURL)
	assert.Equal(t, "qc-model", finalQCCfg.Provider.ModelID)
}

func TestResearchExecutor_CollectionQCNeedsMoreRetriesUntilBudget(t *testing.T) {
	t.Parallel()

	var collectionQCAttempts int
	opener := &fakeSessionOpener{
		behavior: func(_ context.Context, call fakeTurnCall) (runtime.TurnSummary, error) {
			summary := "done"
			if call.Phase == research.PhaseCollectionQC {
				collectionQCAttempts++
				if collectionQCAttempts == 1 {
					summary = "needs_more"
				} else {
					summary = "sufficient"
				}
			}
			if call.Phase == research.PhaseFinalQC {
				summary = "pass"
			}
			handler := call.Config.ToolHandlers["complete"]
			raw, _ := json.Marshal(map[string]any{"summary": summary})
			_, err := handler(context.Background(), runtime.ToolInvocation{ToolName: "complete", ArgumentsJSON: raw})
			require.NoError(t, err)
			return runtime.TurnSummary{FinalContent: "done"}, nil
		},
	}
	executor := research.NewResearchExecutor(opener)
	stream := &recordingStream{}
	emitter := taskapi.NewEventEmitter(stream, nil)
	req := testExecutionRequest(t, testPlan(researchspec.PhaseModeFull, 2, 2), t.TempDir(), nil)

	require.NoError(t, executor.Execute(context.Background(), req, emitter))

	var phases []string
	for _, record := range opener.snapshot() {
		phases = append(phases, record.Request.Phase)
	}
	assert.Equal(t, []string{
		research.PhaseCollection,
		research.PhaseCollectionQC,
		research.PhaseCollection,
		research.PhaseCollectionQC,
		research.PhaseResearch,
		research.PhaseFinalQC,
	}, phases)
}

func TestResearchExecutor_ResumeFromPhase(t *testing.T) {
	t.Parallel()

	opener := &fakeSessionOpener{
		behavior: func(_ context.Context, call fakeTurnCall) (runtime.TurnSummary, error) {
			summary := "done"
			if call.Phase == research.PhaseFinalQC {
				summary = "pass"
			}
			handler := call.Config.ToolHandlers["complete"]
			raw, _ := json.Marshal(map[string]any{"summary": summary})
			_, err := handler(context.Background(), runtime.ToolInvocation{ToolName: "complete", ArgumentsJSON: raw})
			require.NoError(t, err)
			return runtime.TurnSummary{FinalContent: "done"}, nil
		},
	}
	executor := research.NewResearchExecutor(opener)
	stream := &recordingStream{}
	emitter := taskapi.NewEventEmitter(stream, nil)
	payload, err := json.Marshal(research.ResearchTaskPayload{
		ResearchPlan:    testPlan(researchspec.PhaseModeFull, 2, 2),
		WorkspaceDir:    t.TempDir(),
		ResumeFromPhase: research.PhaseResearch,
	})
	require.NoError(t, err)
	req := &taskapi.ExecutionRequest{
		Task: &nibexecutorv1.AssignedTask{TaskId: "task-resume", LeaseId: "lease"},
		Spec: model.TaskSpec{TaskID: "task-resume", Executor: research.ExecutorResearchV1, Payload: payload},
	}

	require.NoError(t, executor.Execute(context.Background(), req, emitter))
	var phases []string
	for _, record := range opener.snapshot() {
		phases = append(phases, record.Request.Phase)
	}
	assert.Equal(t, []string{research.PhaseResearch, research.PhaseFinalQC}, phases)
}

// --- adversarial probes ---

func TestResearchExecutor_Adversarial_ClosedWorldBlocksBeforeGate(t *testing.T) {
	t.Parallel()

	blocked := []string{"web_fetch", "bash", "powershell", "edit", "BASH"}
	checked := make(map[string]bool)
	var mu sync.Mutex
	opener := &fakeSessionOpener{
		behavior: func(_ context.Context, call fakeTurnCall) (runtime.TurnSummary, error) {
			if call.Phase == research.PhaseResearch || call.Phase == research.PhaseFinalQC {
				require.NotNil(t, call.Config.PreToolUseHook)
				for _, tool := range blocked {
					out, err := call.Config.PreToolUseHook(context.Background(), runtime.PreToolUseInput{
						ToolCallID: "call-" + tool,
						ToolName:   tool,
						Category:   runtime.ToolCategoryExec,
					})
					require.NoError(t, err)
					assert.False(t, out.Allow, "phase %s must deny %s", call.Phase, tool)
					assert.Contains(t, out.DenyReason, "closed-world")
					mu.Lock()
					checked[call.Phase+"/"+strings.ToLower(tool)] = true
					mu.Unlock()
				}
				// Non-blocked read must still pass through to the session gate hook.
				allowed, err := call.Config.PreToolUseHook(context.Background(), runtime.PreToolUseInput{
					ToolCallID: "call-read",
					ToolName:   "read",
					Category:   runtime.ToolCategoryRead,
				})
				require.NoError(t, err)
				assert.True(t, allowed.Allow, "read must remain allowed in %s", call.Phase)
				if call.Config.PostToolUseHook != nil {
					require.NoError(t, call.Config.PostToolUseHook(context.Background(), runtime.PostToolUseInput{
						ToolCallID: "call-read",
						ToolName:   "read",
						Succeeded:  true,
					}))
				}
			}
			summary := "done"
			if call.Phase == research.PhaseCollectionQC {
				summary = "sufficient"
			}
			if call.Phase == research.PhaseFinalQC {
				summary = "pass"
			}
			handler := call.Config.ToolHandlers["complete"]
			raw, _ := json.Marshal(map[string]any{"summary": summary})
			_, err := handler(context.Background(), runtime.ToolInvocation{ToolName: "complete", ArgumentsJSON: raw})
			require.NoError(t, err)
			return runtime.TurnSummary{FinalContent: "done"}, nil
		},
	}
	executor := research.NewResearchExecutor(opener)
	stream := &recordingStream{}
	emitter := taskapi.NewEventEmitter(stream, nil)
	req := testExecutionRequest(t, testPlan(researchspec.PhaseModeFull, 2, 2), t.TempDir(), nil)

	require.NoError(t, executor.Execute(context.Background(), req, emitter))
	for _, phase := range []string{research.PhaseResearch, research.PhaseFinalQC} {
		for _, tool := range []string{"web_fetch", "bash", "powershell", "edit"} {
			assert.True(t, checked[phase+"/"+tool], "expected closed-world check for %s/%s", phase, tool)
		}
	}
}

func TestResearchExecutor_Adversarial_WatermarkHandoff(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	researchSessions := 0
	handoffPromptSeen := false
	opener := &fakeSessionOpener{
		behavior: func(_ context.Context, call fakeTurnCall) (runtime.TurnSummary, error) {
			switch call.Phase {
			case research.PhaseResearch:
				mu.Lock()
				researchSessions++
				sessionNumber := researchSessions
				mu.Unlock()
				if sessionNumber == 1 {
					// Drive the governor past the 80% watermark and exhaust the non-read grace window.
					call.OnEvent(runtime.Event{
						Kind: runtime.EventContextPressure,
						ContextPressure: &runtime.ContextPressure{
							Known:                     true,
							CurrentContextTokens:      85000,
							ReportedWindowTokens:      128000,
							EffectiveAutoCompactLimit: 102400,
							FillRatio:                 0.85,
						},
					})
					for index := range 5 {
						toolCallID := fmt.Sprintf("probe-%d", index)
						pre, err := call.Config.PreToolUseHook(context.Background(), runtime.PreToolUseInput{
							HookCallID:    toolCallID,
							ToolCallID:    toolCallID,
							ToolName:      "write_probe",
							Category:      runtime.ToolCategoryWrite,
							ArgumentsJSON: []byte(`{}`),
						})
						require.NoError(t, err)
						require.True(t, pre.Allow, "grace tool %d must be admitted", index)
						if call.Config.PostToolUseHook != nil {
							require.NoError(t, call.Config.PostToolUseHook(context.Background(), runtime.PostToolUseInput{
								HookCallID:    toolCallID,
								ToolCallID:    toolCallID,
								ToolName:      "write_probe",
								Succeeded:     true,
								ArgumentsJSON: []byte(`{}`),
							}))
						}
					}
					return runtime.TurnSummary{FinalContent: "handoff requested"}, nil
				}
				mu.Lock()
				if strings.Contains(call.Prompt, "[HARNESS CONTEXT HANDOFF]") {
					handoffPromptSeen = true
				}
				mu.Unlock()
			case research.PhaseCollectionQC:
			}
			summary := "done"
			if call.Phase == research.PhaseCollectionQC {
				summary = "sufficient"
			}
			if call.Phase == research.PhaseFinalQC {
				summary = "pass"
			}
			handler := call.Config.ToolHandlers["complete"]
			raw, _ := json.Marshal(map[string]any{"summary": summary})
			_, err := handler(context.Background(), runtime.ToolInvocation{ToolName: "complete", ArgumentsJSON: raw})
			require.NoError(t, err)
			return runtime.TurnSummary{FinalContent: "done"}, nil
		},
	}
	executor := research.NewResearchExecutor(opener)
	stream := &recordingStream{}
	emitter := taskapi.NewEventEmitter(stream, nil)
	req := testExecutionRequest(t, testPlan(researchspec.PhaseModeFull, 2, 2), t.TempDir(), nil)

	require.NoError(t, executor.Execute(context.Background(), req, emitter))
	mu.Lock()
	defer mu.Unlock()
	assert.GreaterOrEqual(t, researchSessions, 2, "handoff must open a fresh session")
	assert.True(t, handoffPromptSeen, "fresh session must receive the watermark handoff prompt")
}

func TestResearchExecutor_Adversarial_PauseAtBoundary(t *testing.T) {
	t.Parallel()

	pauseCh := make(chan struct{})
	var closeOnce sync.Once
	opener := &fakeSessionOpener{
		behavior: func(_ context.Context, call fakeTurnCall) (runtime.TurnSummary, error) {
			if call.Phase == research.PhaseCollectionQC {
				// Complete collection QC, then request a pause before Research begins.
				_, err := invokeTool(call.Config, "complete", map[string]any{"summary": "sufficient"})
				if err != nil {
					return runtime.TurnSummary{}, err
				}
				closeOnce.Do(func() { close(pauseCh) })
				return runtime.TurnSummary{FinalContent: "done"}, nil
			}
			if call.Phase == research.PhaseResearch {
				output, err := invokeTool(call.Config, "pause", map[string]any{
					"completed":  []string{"collection complete"},
					"next_steps": []string{"resume research"},
				})
				if err != nil {
					return runtime.TurnSummary{}, err
				}
				if output.ResultType == runtime.HostToolResultFailure {
					return runtime.TurnSummary{}, fmt.Errorf("pause rejected: %s", output.TextResultForLLM)
				}
				return runtime.TurnSummary{FinalContent: "paused"}, nil
			}
			summary := "done"
			if call.Phase == research.PhaseFinalQC {
				summary = "pass"
			}
			handler := call.Config.ToolHandlers["complete"]
			raw, _ := json.Marshal(map[string]any{"summary": summary})
			_, err := handler(context.Background(), runtime.ToolInvocation{ToolName: "complete", ArgumentsJSON: raw})
			require.NoError(t, err)
			return runtime.TurnSummary{FinalContent: "done"}, nil
		},
	}
	executor := research.NewResearchExecutor(opener)
	stream := &recordingStream{}
	emitter := taskapi.NewEventEmitter(stream, nil)
	req := testExecutionRequest(t, testPlan(researchspec.PhaseModeFull, 2, 2), t.TempDir(), pauseCh)

	require.NoError(t, executor.Execute(context.Background(), req, emitter))

	outcome := stream.outcome()
	require.NotNil(t, outcome)
	assert.Equal(t, string(model.TaskStatusPaused), outcome.GetStatus())
	for _, record := range opener.snapshot() {
		assert.Equal(t, 1, record.CleanupCalls)
	}
	var phases []string
	for _, record := range opener.snapshot() {
		phases = append(phases, record.Request.Phase)
	}
	assert.Equal(t, []string{research.PhaseCollection, research.PhaseCollectionQC, research.PhaseResearch}, phases)
}

func TestResearchExecutor_Adversarial_FinalQCReviseBudget(t *testing.T) {
	t.Parallel()

	opener := &fakeSessionOpener{
		behavior: func(_ context.Context, call fakeTurnCall) (runtime.TurnSummary, error) {
			summary := "done"
			if call.Phase == research.PhaseCollectionQC {
				summary = "sufficient"
			}
			if call.Phase == research.PhaseFinalQC {
				summary = "revise"
			}
			handler := call.Config.ToolHandlers["complete"]
			raw, _ := json.Marshal(map[string]any{"summary": summary})
			_, err := handler(context.Background(), runtime.ToolInvocation{ToolName: "complete", ArgumentsJSON: raw})
			require.NoError(t, err)
			return runtime.TurnSummary{FinalContent: "done"}, nil
		},
	}
	executor := research.NewResearchExecutor(opener)
	stream := &recordingStream{}
	emitter := taskapi.NewEventEmitter(stream, nil)
	req := testExecutionRequest(t, testPlan(researchspec.PhaseModeFull, 2, 2), t.TempDir(), nil)

	require.NoError(t, executor.Execute(context.Background(), req, emitter))

	var phases []string
	for _, record := range opener.snapshot() {
		phases = append(phases, record.Request.Phase)
	}
	assert.Equal(t, []string{
		research.PhaseCollection,
		research.PhaseCollectionQC,
		research.PhaseResearch,
		research.PhaseFinalQC,
		research.PhaseResearch,
		research.PhaseFinalQC,
	}, phases)
	outcome := stream.outcome()
	require.NotNil(t, outcome)
	assert.Equal(t, string(model.TaskStatusFailed), outcome.GetStatus())
	assert.Equal(t, "FINAL_QC_BUDGET_EXHAUSTED", outcome.GetOutcomeDigest())
}

func TestResearchExecutor_Adversarial_CancellationCleansUp(t *testing.T) {
	t.Parallel()

	entered := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	opener := &fakeSessionOpener{
		behavior: func(runCtx context.Context, call fakeTurnCall) (runtime.TurnSummary, error) {
			if call.Phase == research.PhaseResearch {
				close(entered)
				<-runCtx.Done()
				return runtime.TurnSummary{}, runCtx.Err()
			}
			summary := "done"
			if call.Phase == research.PhaseCollectionQC {
				summary = "sufficient"
			}
			handler := call.Config.ToolHandlers["complete"]
			raw, _ := json.Marshal(map[string]any{"summary": summary})
			_, err := handler(context.Background(), runtime.ToolInvocation{ToolName: "complete", ArgumentsJSON: raw})
			require.NoError(t, err)
			return runtime.TurnSummary{FinalContent: "done"}, nil
		},
	}
	executor := research.NewResearchExecutor(opener)
	stream := &recordingStream{}
	emitter := taskapi.NewEventEmitter(stream, nil)
	req := testExecutionRequest(t, testPlan(researchspec.PhaseModeFull, 2, 2), t.TempDir(), nil)

	done := make(chan error, 1)
	go func() {
		done <- executor.Execute(ctx, req, emitter)
	}()

	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for research phase")
	}
	cancel()

	select {
	case err := <-done:
		require.Error(t, err)
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for executor cancellation")
	}
	for _, record := range opener.snapshot() {
		assert.Equal(t, 1, record.CleanupCalls, "cleanup must run for phase %s", record.Request.Phase)
	}
}

func TestResearchExecutor_FinalQCHookOverride(t *testing.T) {
	t.Parallel()

	hook := &fakeFinalQCHook{verdicts: []string{"revise", "pass"}}
	opener := &fakeSessionOpener{
		behavior: func(_ context.Context, call fakeTurnCall) (runtime.TurnSummary, error) {
			summary := "done"
			if call.Phase == research.PhaseCollectionQC {
				summary = "sufficient"
			}
			if call.Phase == research.PhaseFinalQC {
				summary = "pass"
			}
			handler := call.Config.ToolHandlers["complete"]
			raw, _ := json.Marshal(map[string]any{"summary": summary})
			_, err := handler(context.Background(), runtime.ToolInvocation{ToolName: "complete", ArgumentsJSON: raw})
			require.NoError(t, err)
			return runtime.TurnSummary{FinalContent: "done"}, nil
		},
	}
	executor := research.NewResearchExecutorWithOptions(opener, nil, hook)
	stream := &recordingStream{}
	emitter := taskapi.NewEventEmitter(stream, nil)
	req := testExecutionRequest(t, testPlan(researchspec.PhaseModeFull, 2, 2), t.TempDir(), nil)

	require.NoError(t, executor.Execute(context.Background(), req, emitter))
	assert.Equal(t, 2, hook.calls)
	outcome := stream.outcome()
	require.NotNil(t, outcome)
	assert.Equal(t, string(model.TaskStatusSucceeded), outcome.GetStatus())
}

type fakeFinalQCHook struct {
	mu       sync.Mutex
	verdicts []string
	calls    int
}

func (h *fakeFinalQCHook) AfterFinalQC(context.Context, modulespec.ResearchPlan, session.PhaseOutcome) (string, string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	index := h.calls
	h.calls++
	if index < len(h.verdicts) {
		return h.verdicts[index], "feedback", nil
	}
	return "pass", "", nil
}
