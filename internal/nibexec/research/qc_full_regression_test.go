package research_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/lonegunmanb/r42/internal/config"
	"github.com/lonegunmanb/r42/internal/harness"
	modulespec "github.com/lonegunmanb/r42/internal/module/spec"
	"github.com/lonegunmanb/r42/internal/nibexec/research"
	"github.com/lonegunmanb/r42/internal/nibexec/taskapi"
	"github.com/lonegunmanb/r42/internal/provider"
	researchspec "github.com/lonegunmanb/r42/internal/research/spec"
	"github.com/lonegunmanb/sofa/nib/harness/runtime"
	"github.com/lonegunmanb/sofa/nib/model"
	"github.com/lonegunmanb/sofa/nib/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zclconf/go-cty/cty"
)

type cleanupPauseOpener struct {
	behavior       func(ctx context.Context, call fakeTurnCall) (runtime.TurnSummary, error)
	pause          chan struct{}
	pauseOnCleanup bool
	mu             sync.Mutex
	phases         []string
	researchOpened bool
	pauseCloseOnce sync.Once
}

func (o *cleanupPauseOpener) OpenPhase(_ context.Context, req research.PhaseOpenRequest) (runtime.Opener, func() error, error) {
	o.mu.Lock()
	o.phases = append(o.phases, req.Phase)
	if req.Phase == research.PhaseResearch {
		o.researchOpened = true
	}
	o.mu.Unlock()
	if req.Phase == research.PhaseResearch {
		return nil, nil, errors.New("research must not open after a pause at the Collection QC boundary")
	}
	opener := &fakeOpener{phase: req.Phase, behavior: o.behavior}
	cleanup := func() error {
		if o.pauseOnCleanup && req.Phase == research.PhaseCollectionQC && o.pause != nil {
			o.pauseCloseOnce.Do(func() { close(o.pause) })
		}
		return nil
	}
	return opener, cleanup, nil
}

func TestResearchExecutor_PauseDuringCollectionQCCleanup(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name       string
		mode       researchspec.PhaseMode
		wantStatus model.TaskStatus
	}{
		{name: "full_pauses", mode: researchspec.PhaseModeFull, wantStatus: model.TaskStatusPaused},
		{name: "collection_only_complete_wins", mode: researchspec.PhaseModeCollectionOnly, wantStatus: model.TaskStatusSucceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			pauseCh := make(chan struct{})
			opener := &cleanupPauseOpener{
				pause:          pauseCh,
				pauseOnCleanup: true,
				behavior: func(_ context.Context, call fakeTurnCall) (runtime.TurnSummary, error) {
					summary := "done"
					if call.Phase == research.PhaseCollectionQC {
						summary = "sufficient"
					}
					_, err := invokeTool(call.Config, "complete", map[string]any{"summary": summary})
					if err != nil {
						return runtime.TurnSummary{}, err
					}
					return runtime.TurnSummary{FinalContent: "done"}, nil
				},
			}
			executor := research.NewResearchExecutor(opener)
			stream := &recordingStream{}
			req := testExecutionRequest(t, testPlan(tc.mode, 2, 2), t.TempDir(), pauseCh)

			require.NoError(t, executor.Execute(context.Background(), req, taskapi.NewEventEmitter(stream, nil)))

			outcome := stream.outcome()
			require.NotNil(t, outcome)
			assert.Equal(t, string(tc.wantStatus), outcome.GetStatus())
			opener.mu.Lock()
			defer opener.mu.Unlock()
			assert.False(t, opener.researchOpened)
			if tc.mode == researchspec.PhaseModeFull {
				assert.Equal(t, []string{research.PhaseCollection, research.PhaseCollectionQC}, opener.phases)
			}
		})
	}
}

func completePhaseBehavior(summaries map[string]string) func(context.Context, fakeTurnCall) (runtime.TurnSummary, error) {
	return func(_ context.Context, call fakeTurnCall) (runtime.TurnSummary, error) {
		summary := summaries[call.Phase]
		if summary == "" {
			summary = "done"
		}
		if _, err := invokeTool(call.Config, "complete", map[string]any{"summary": summary}); err != nil {
			return runtime.TurnSummary{}, err
		}
		return runtime.TurnSummary{FinalContent: summary}, nil
	}
}

func TestResearchExecutor_PhaseProviderExplicitNullAndInherited(t *testing.T) {
	t.Parallel()

	rootEndpoint := "http://127.0.0.1:8080"
	cases := []struct {
		name      string
		phase     string
		explicit  bool
		configure func(*modulespec.ResearchPlan)
	}{
		{
			name: "collection_explicit_null", phase: research.PhaseCollection, explicit: true,
			configure: func(plan *modulespec.ResearchPlan) {
				plan.CollectionProvider = nil
				plan.Config.Collection = &researchspec.CollectionConfig{ModelProviderRef: config.OptionalRef{State: config.RefExplicitNull}}
			},
		},
		{
			name: "collection_omitted_inherits", phase: research.PhaseCollection,
			configure: func(plan *modulespec.ResearchPlan) {
				plan.CollectionProvider = nil
				plan.Config.Collection = &researchspec.CollectionConfig{}
			},
		},
		{
			name: "collection_qc_explicit_null", phase: research.PhaseCollectionQC, explicit: true,
			configure: func(plan *modulespec.ResearchPlan) {
				plan.CollectionQCProvider = nil
				plan.Config.CollectionQC = &researchspec.CollectionQCConfig{ModelProviderRef: config.OptionalRef{State: config.RefExplicitNull}}
			},
		},
		{
			name: "collection_qc_omitted_inherits", phase: research.PhaseCollectionQC,
			configure: func(plan *modulespec.ResearchPlan) {
				plan.CollectionQCProvider = nil
				plan.Config.CollectionQC = &researchspec.CollectionQCConfig{}
			},
		},
		{
			name: "final_qc_explicit_null", phase: research.PhaseFinalQC, explicit: true,
			configure: func(plan *modulespec.ResearchPlan) {
				plan.QCProvider = nil
				plan.Config.QC.ModelProviderRef = config.OptionalRef{State: config.RefExplicitNull}
			},
		},
		{
			name: "final_qc_omitted_inherits", phase: research.PhaseFinalQC,
			configure: func(plan *modulespec.ResearchPlan) {
				plan.QCProvider = nil
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			plan := testPlan(researchspec.PhaseModeFull, 2, 2)
			plan.Provider = &provider.Config{Type: provider.TypeOpenAI, Endpoint: rootEndpoint}
			tc.configure(&plan)
			opener := &fakeSessionOpener{behavior: completePhaseBehavior(map[string]string{
				research.PhaseCollectionQC: "sufficient",
				research.PhaseFinalQC:      "pass",
			})}
			executor := research.NewResearchExecutor(opener)
			stream := &recordingStream{}
			req := testExecutionRequest(t, plan, t.TempDir(), nil)

			require.NoError(t, executor.Execute(context.Background(), req, taskapi.NewEventEmitter(stream, nil)))

			var selected *recordedPhase
			for _, record := range opener.snapshot() {
				if record.Request.Phase == tc.phase {
					selected = record
					break
				}
			}
			require.NotNil(t, selected)
			require.Len(t, selected.Openers, 1)
			require.Len(t, selected.Openers[0].configs, 1)
			sessionProvider := selected.Openers[0].configs[0].Provider
			if tc.explicit {
				assert.Nil(t, selected.Request.Provider, "explicit null must clear PhaseOpenRequest provider")
				assert.Nil(t, sessionProvider, "explicit null must clear SessionConfig provider")
			} else {
				require.NotNil(t, selected.Request.Provider, "omitted provider override must inherit")
				assert.Equal(t, rootEndpoint, selected.Request.Provider.Endpoint)
				require.NotNil(t, sessionProvider, "omitted provider override must inherit into the session")
				assert.Equal(t, rootEndpoint, sessionProvider.BaseURL)
			}
		})
	}
}

type capturingToolRegistry struct {
	mu    sync.Mutex
	plans []modulespec.ResearchPlan
}

func (r *capturingToolRegistry) ToolsForPhase(_ context.Context, _ string, plan modulespec.ResearchPlan, _ string) ([]runtime.HostToolSpec, map[string]runtime.ToolHandler, error) {
	r.mu.Lock()
	r.plans = append(r.plans, plan)
	r.mu.Unlock()
	return nil, nil, nil
}

func (r *capturingToolRegistry) snapshot() []modulespec.ResearchPlan {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]modulespec.ResearchPlan, len(r.plans))
	copy(out, r.plans)
	return out
}

func TestResearchExecutor_TaskPayloadPreservesHeadersAndCriteria(t *testing.T) {
	t.Parallel()

	for _, withHeaders := range []bool{true, false} {
		t.Run(map[bool]string{true: "headers", false: "absent_headers_control"}[withHeaders], func(t *testing.T) {
			t.Parallel()

			plan := testPlan(researchspec.PhaseModeResearchOnly, 2, 2)
			plan.Provider.Headers = cty.NilVal
			if withHeaders {
				plan.Provider.Headers = cty.MapVal(map[string]cty.Value{
					"X-Tenant": cty.StringVal("tenant-a"),
				})
			}
			plan.Config.QC.Criteria = cty.MapVal(map[string]cty.Value{
				"coverage": cty.StringVal("every claim needs evidence"),
			})
			registry := &capturingToolRegistry{}
			opener := &fakeSessionOpener{behavior: completePhaseBehavior(map[string]string{
				research.PhaseFinalQC: "pass",
			})}
			executor := research.NewResearchExecutorWithOptions(opener, registry, nil)
			stream := &recordingStream{}
			req := testExecutionRequest(t, plan, t.TempDir(), nil)

			require.NoError(t, executor.Execute(context.Background(), req, taskapi.NewEventEmitter(stream, nil)))

			for _, record := range opener.snapshot() {
				if record.Request.Phase != research.PhaseResearch && record.Request.Phase != research.PhaseFinalQC {
					continue
				}
				require.Len(t, record.Openers, 1)
				require.Len(t, record.Openers[0].configs, 1)
				sessionProvider := record.Openers[0].configs[0].Provider
				require.NotNil(t, sessionProvider)
				if withHeaders {
					assert.Equal(t, "tenant-a", sessionProvider.Headers["X-Tenant"])
				} else {
					assert.Empty(t, sessionProvider.Headers)
				}
			}
			plans := registry.snapshot()
			require.NotEmpty(t, plans)
			for _, decoded := range plans {
				require.NotNil(t, decoded.Config.QC)
				require.False(t, decoded.Config.QC.Criteria.Type().Equals(cty.NilType))
				criteria := decoded.Config.QC.Criteria.AsValueMap()
				require.Contains(t, criteria, "coverage")
				assert.Equal(t, "every claim needs evidence", criteria["coverage"].AsString())
			}
		})
	}
}

func TestResearchExecutor_EventStreamCarriesPhaseOutput(t *testing.T) {
	t.Parallel()

	opener := &fakeSessionOpener{behavior: func(_ context.Context, call fakeTurnCall) (runtime.TurnSummary, error) {
		if call.Phase == research.PhaseResearch {
			call.OnEvent(runtime.Event{Kind: runtime.EventAssistantMessageDelta, Text: "first delta"})
			call.OnEvent(runtime.Event{Kind: runtime.EventAssistantMessageDelta, Text: "second delta"})
			call.OnEvent(runtime.Event{Kind: runtime.EventToolExecutionProgress, ToolName: "read", Text: "tool output"})
			call.OnEvent(runtime.Event{Kind: runtime.EventAssistantMessageDelta, Text: "Bearer supersecret"})
		}
		summary := "done"
		if call.Phase == research.PhaseFinalQC {
			summary = "pass"
		}
		_, err := invokeTool(call.Config, "complete", map[string]any{"summary": summary})
		if err != nil {
			return runtime.TurnSummary{}, err
		}
		return runtime.TurnSummary{FinalContent: summary}, nil
	}}
	executor := research.NewResearchExecutor(opener)
	stream := &recordingStream{}
	req := testExecutionRequest(t, testPlan(researchspec.PhaseModeResearchOnly, 2, 2), t.TempDir(), nil)

	require.NoError(t, executor.Execute(context.Background(), req, taskapi.NewEventEmitter(stream, nil)))

	messages := stream.progressMessages()
	joined := strings.Join(messages, "\n")
	first := indexOfMessage(messages, "research: assistant_message: first delta")
	second := indexOfMessage(messages, "research: assistant_message: second delta")
	tool := indexOfMessage(messages, "research: tool_progress: read: tool output")
	require.NotEqual(t, -1, first, joined)
	require.NotEqual(t, -1, second, joined)
	require.NotEqual(t, -1, tool, joined)
	assert.Less(t, first, second)
	assert.Less(t, second, tool)
	assert.Contains(t, joined, "research: assistant_message: Bearer [REDACTED]")
	assert.NotContains(t, joined, "supersecret")
	require.NotNil(t, stream.outcome())
}

func indexOfMessage(messages []string, want string) int {
	for index, message := range messages {
		if message == want {
			return index
		}
	}
	return -1
}

func TestResearchExecutor_CollectionGapsCarriedToResearchAndDegradedCompletion(t *testing.T) {
	t.Parallel()

	const gapSummary = `{"verdict":"needs_more","gaps":["missing evidence item"]}`
	for _, tc := range []struct {
		name           string
		mode           researchspec.PhaseMode
		wantResearch   bool
		wantDegraded   bool
		wantDigestPart string
	}{
		{name: "full_carries_gap_to_research", mode: researchspec.PhaseModeFull, wantResearch: true},
		{name: "collection_only_degraded_complete", mode: researchspec.PhaseModeCollectionOnly, wantDegraded: true, wantDigestPart: "missing evidence item"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var mu sync.Mutex
			var researchPrompts []string
			opener := &fakeSessionOpener{behavior: func(_ context.Context, call fakeTurnCall) (runtime.TurnSummary, error) {
				summary := "done"
				switch call.Phase {
				case research.PhaseCollectionQC:
					summary = gapSummary
				case research.PhaseResearch:
					mu.Lock()
					researchPrompts = append(researchPrompts, call.Prompt)
					mu.Unlock()
				case research.PhaseFinalQC:
					summary = "pass"
				}
				if _, err := invokeTool(call.Config, "complete", map[string]any{"summary": summary}); err != nil {
					return runtime.TurnSummary{}, err
				}
				return runtime.TurnSummary{FinalContent: summary}, nil
			}}
			executor := research.NewResearchExecutor(opener)
			stream := &recordingStream{}
			plan := testPlan(tc.mode, 1, 2)
			req := testExecutionRequest(t, plan, t.TempDir(), nil)

			require.NoError(t, executor.Execute(context.Background(), req, taskapi.NewEventEmitter(stream, nil)))

			mu.Lock()
			prompts := append([]string(nil), researchPrompts...)
			mu.Unlock()
			if tc.wantResearch {
				require.NotEmpty(t, prompts)
				assert.Contains(t, prompts[0], "missing evidence item")
			}
			outcome := stream.outcome()
			require.NotNil(t, outcome)
			assert.Equal(t, string(model.TaskStatusSucceeded), outcome.GetStatus())
			if tc.wantDegraded {
				assert.Contains(t, outcome.GetOutcomeDigest(), "DEGRADED")
				assert.Contains(t, outcome.GetOutcomeDigest(), tc.wantDigestPart)
			}
		})
	}
}

type feedbackFinalQCHook struct {
	mu       sync.Mutex
	verdicts []string
	feedback []string
	calls    int
}

func (h *feedbackFinalQCHook) AfterFinalQC(context.Context, modulespec.ResearchPlan, session.PhaseOutcome) (string, string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	index := h.calls
	h.calls++
	if index < len(h.verdicts) {
		feedback := ""
		if index < len(h.feedback) {
			feedback = h.feedback[index]
		}
		return h.verdicts[index], feedback, nil
	}
	return "pass", "", nil
}

func TestResearchExecutor_FinalQCHookFeedbackReachesOnlyNextResearch(t *testing.T) {
	t.Parallel()

	hook := &feedbackFinalQCHook{
		verdicts: []string{"revise", "pass"},
		feedback: []string{"Fix citation 4", ""},
	}
	var mu sync.Mutex
	var researchPrompts []string
	opener := &fakeSessionOpener{behavior: func(_ context.Context, call fakeTurnCall) (runtime.TurnSummary, error) {
		summary := "done"
		switch call.Phase {
		case research.PhaseCollectionQC:
			summary = "sufficient"
		case research.PhaseResearch:
			mu.Lock()
			researchPrompts = append(researchPrompts, call.Prompt)
			mu.Unlock()
		case research.PhaseFinalQC:
			summary = "pass"
		}
		if _, err := invokeTool(call.Config, "complete", map[string]any{"summary": summary}); err != nil {
			return runtime.TurnSummary{}, err
		}
		return runtime.TurnSummary{FinalContent: summary}, nil
	}}
	executor := research.NewResearchExecutorWithOptions(opener, nil, hook)
	stream := &recordingStream{}
	req := testExecutionRequest(t, testPlan(researchspec.PhaseModeFull, 2, 2), t.TempDir(), nil)

	require.NoError(t, executor.Execute(context.Background(), req, taskapi.NewEventEmitter(stream, nil)))

	mu.Lock()
	prompts := append([]string(nil), researchPrompts...)
	mu.Unlock()
	require.Len(t, prompts, 2)
	assert.NotContains(t, prompts[0], "Fix citation 4")
	assert.Contains(t, prompts[1], "Fix citation 4")
}

func TestResearchExecutor_HarnessOptionsPerPhase(t *testing.T) {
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
	executor := research.NewResearchExecutor(opener)
	stream := &recordingStream{}
	req := testExecutionRequest(t, plan, t.TempDir(), nil)

	require.NoError(t, executor.Execute(context.Background(), req, taskapi.NewEventEmitter(stream, nil)))

	seen := map[string]map[string]any{}
	for _, record := range opener.snapshot() {
		require.Len(t, record.Openers, 1)
		require.Len(t, record.Openers[0].configs, 1)
		raw := record.Openers[0].configs[0].HarnessOptionsJSON
		if len(raw) == 0 {
			seen[record.Request.Phase] = nil
			continue
		}
		var decoded map[string]any
		require.NoError(t, json.Unmarshal(raw, &decoded), "phase %s options must be valid JSON", record.Request.Phase)
		seen[record.Request.Phase] = decoded
	}
	assert.Equal(t, researchOptions, seen[research.PhaseResearch])
	assert.Equal(t, qcOptions, seen[research.PhaseFinalQC])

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
		assert.Empty(t, record.Openers[0].configs[0].HarnessOptionsJSON, "omitted options must remain absent for phase %s", record.Request.Phase)
	}
}

func TestResearchExecutor_Adversarial(t *testing.T) {
	t.Parallel()

	probes := []struct {
		name string
		run  func(*testing.T)
	}{
		{name: "probe1_closed_world_blocks_before_gate", run: TestResearchExecutor_Adversarial_ClosedWorldBlocksBeforeGate},
		{name: "probe2_watermark_handoff", run: TestResearchExecutor_Adversarial_WatermarkHandoff},
		{name: "probe3_pause_at_boundary", run: TestResearchExecutor_Adversarial_PauseAtBoundary},
		{name: "probe4_final_qc_revise_budget", run: TestResearchExecutor_Adversarial_FinalQCReviseBudget},
		{name: "probe5_cancellation_cleans_up", run: TestResearchExecutor_Adversarial_CancellationCleansUp},
	}
	require.Len(t, probes, 5)
	//nolint:paralleltest // Probe functions call t.Parallel on the subtest themselves.
	for _, probe := range probes {
		t.Run(probe.name, probe.run)
	}
}
