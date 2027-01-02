package research_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	modulespec "github.com/lonegunmanb/r42/internal/module/spec"
	"github.com/lonegunmanb/r42/internal/nibexec/research"
	"github.com/lonegunmanb/r42/internal/nibexec/taskapi"
	researchspec "github.com/lonegunmanb/r42/internal/research/spec"
	"github.com/lonegunmanb/sofa/nib/harness/runtime"
	"github.com/lonegunmanb/sofa/nib/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func runPreTool(t *testing.T, cfg runtime.SessionConfig, callID, name string, category runtime.ToolCategory, args string) runtime.PreToolUseOutput {
	t.Helper()
	require.NotNil(t, cfg.PreToolUseHook)
	out, err := cfg.PreToolUseHook(context.Background(), runtime.PreToolUseInput{
		HookCallID:    callID,
		ToolCallID:    callID,
		ToolName:      name,
		Category:      category,
		ArgumentsJSON: []byte(args),
	})
	require.NoError(t, err)
	return out
}

func runPostTool(t *testing.T, cfg runtime.SessionConfig, callID, name, args string, succeeded bool) {
	t.Helper()
	input := runtime.PostToolUseInput{
		HookCallID:    callID,
		ToolCallID:    callID,
		ToolName:      name,
		ArgumentsJSON: []byte(args),
		Succeeded:     succeeded,
	}
	if cfg.PostToolUseContextHook != nil {
		_, err := cfg.PostToolUseContextHook(context.Background(), input)
		require.NoError(t, err)
		return
	}
	require.NotNil(t, cfg.PostToolUseHook)
	require.NoError(t, cfg.PostToolUseHook(context.Background(), input))
}

func TestResearchExecutor_WorkspaceProbeRefillsReadBudget(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name       string
		mutate     bool
		wantRefill bool
	}{
		{name: "mutated_workspace_refills", mutate: true, wantRefill: true},
		{name: "unchanged_workspace_does_not_refill", mutate: false, wantRefill: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			workspace := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(workspace, "candidate.txt"), []byte("initial"), 0o600))
			plan := testPlan(researchspec.PhaseModeResearchOnly, 2, 2)
			plan.Config.ContextGovernor.ReadOnlyCallCap = 1
			opener := &fakeSessionOpener{behavior: func(_ context.Context, call fakeTurnCall) (runtime.TurnSummary, error) {
				if call.Phase == research.PhaseResearch {
					first := runPreTool(t, call.Config, "read-1", "read", runtime.ToolCategoryRead, `{"path":"one.txt"}`)
					require.True(t, first.Allow, "first read must be admitted: %s", first.DenyReason)
					runPostTool(t, call.Config, "read-1", "read", `{"path":"one.txt"}`, true)

					exhausted := runPreTool(t, call.Config, "read-2", "read", runtime.ToolCategoryRead, `{"path":"two.txt"}`)
					require.False(t, exhausted.Allow, "read cap must deny a second read without a workspace mutation")

					if tc.mutate {
						require.NoError(t, os.WriteFile(filepath.Join(workspace, "candidate.txt"), []byte("changed"), 0o600))
						writePre := runPreTool(t, call.Config, "write-1", "write_probe", runtime.ToolCategoryWrite, `{"path":"candidate.txt"}`)
						require.True(t, writePre.Allow, "write must be admitted at the read cap: %s", writePre.DenyReason)
						runPostTool(t, call.Config, "write-1", "write_probe", `{"path":"candidate.txt"}`, true)
					}

					reread := runPreTool(t, call.Config, "read-3", "read", runtime.ToolCategoryRead, `{"path":"three.txt"}`)
					assert.Equal(t, tc.wantRefill, reread.Allow, "reread admission must follow physical workspace progress")
					if reread.Allow {
						runPostTool(t, call.Config, "read-3", "read", `{"path":"three.txt"}`, true)
					}
				}
				summary := "done"
				if call.Phase == research.PhaseFinalQC {
					summary = "pass"
				}
				if _, err := invokeTool(call.Config, "complete", map[string]any{"summary": summary}); err != nil {
					return runtime.TurnSummary{}, err
				}
				return runtime.TurnSummary{FinalContent: summary}, nil
			}}
			executor := research.NewResearchExecutor(opener)
			stream := &recordingStream{}
			req := testExecutionRequest(t, plan, workspace, nil)

			require.NoError(t, executor.Execute(context.Background(), req, taskapi.NewEventEmitter(stream, nil)))
		})
	}
}

func TestResearchExecutor_WorkspaceProbeHandoffPromptCarriesChangedFile(t *testing.T) {
	t.Parallel()

	workspace := t.TempDir()
	candidate := filepath.Join(workspace, "candidate.txt")
	require.NoError(t, os.WriteFile(candidate, []byte("initial"), 0o600))

	var mu sync.Mutex
	researchSessions := 0
	handoffPrompt := ""
	opener := &fakeSessionOpener{behavior: func(_ context.Context, call fakeTurnCall) (runtime.TurnSummary, error) {
		if call.Phase == research.PhaseResearch {
			mu.Lock()
			researchSessions++
			sessionNumber := researchSessions
			mu.Unlock()
			if sessionNumber == 1 {
				require.NoError(t, os.WriteFile(candidate, []byte("changed workspace candidate"), 0o600))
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
					callID := "probe-" + string(rune('0'+index))
					pre := runPreTool(t, call.Config, callID, "write_probe", runtime.ToolCategoryWrite, `{}`)
					require.True(t, pre.Allow, "handoff grace tool %d must be admitted: %s", index, pre.DenyReason)
					runPostTool(t, call.Config, callID, "write_probe", `{}`, true)
				}
				return runtime.TurnSummary{FinalContent: "handoff requested"}, nil
			}
			mu.Lock()
			if strings.Contains(call.Prompt, "candidate.txt") {
				handoffPrompt = call.Prompt
			}
			mu.Unlock()
		}
		summary := "done"
		if call.Phase == research.PhaseFinalQC {
			summary = "pass"
		}
		if _, err := invokeTool(call.Config, "complete", map[string]any{"summary": summary}); err != nil {
			return runtime.TurnSummary{}, err
		}
		return runtime.TurnSummary{FinalContent: summary}, nil
	}}
	executor := research.NewResearchExecutor(opener)
	stream := &recordingStream{}
	req := testExecutionRequest(t, testPlan(researchspec.PhaseModeResearchOnly, 2, 2), workspace, nil)

	require.NoError(t, executor.Execute(context.Background(), req, taskapi.NewEventEmitter(stream, nil)))
	mu.Lock()
	defer mu.Unlock()
	require.GreaterOrEqual(t, researchSessions, 2)
	assert.Contains(t, handoffPrompt, "[HARNESS CONTEXT HANDOFF]")
	assert.Contains(t, handoffPrompt, "candidate.txt")
}

type metadataToolRegistry struct {
	specs    []runtime.HostToolSpec
	handlers map[string]runtime.ToolHandler
	metadata map[string]research.PhaseToolMetadata
}

func (r *metadataToolRegistry) ToolsForPhase(context.Context, string, modulespec.ResearchPlan, string) ([]runtime.HostToolSpec, map[string]runtime.ToolHandler, error) {
	return r.specs, r.handlers, nil
}

func (r *metadataToolRegistry) ToolMetadata(_ string, toolName string) research.PhaseToolMetadata {
	return r.metadata[toolName]
}

func TestResearchExecutor_RegistryHostToolsGatedByTurnGate(t *testing.T) {
	t.Parallel()

	pauseCh := make(chan struct{})
	var closeOnce sync.Once
	var businessCalls atomic.Int32
	registry := &metadataToolRegistry{
		specs: []runtime.HostToolSpec{{Name: "business_tool", Description: "counted business tool"}},
		handlers: map[string]runtime.ToolHandler{
			"business_tool": func(context.Context, runtime.ToolInvocation) (runtime.ToolOutput, error) {
				businessCalls.Add(1)
				return runtime.ToolOutput{ResultType: runtime.HostToolResultSuccess, TextResultForLLM: `{"ok":true}`}, nil
			},
		},
		metadata: map[string]research.PhaseToolMetadata{
			"business_tool": {Role: research.PhaseToolRoleBusiness, QuotaKey: "business"},
		},
	}
	opener := &fakeSessionOpener{behavior: func(_ context.Context, call fakeTurnCall) (runtime.TurnSummary, error) {
		if call.Phase == research.PhaseResearch {
			before, err := invokeTool(call.Config, "business_tool", map[string]any{"phase": "before"})
			require.NoError(t, err)
			require.Equal(t, runtime.HostToolResultSuccess, before.ResultType)
			require.Equal(t, int32(1), businessCalls.Load())

			closeOnce.Do(func() { close(pauseCh) })
			blocked, err := invokeTool(call.Config, "business_tool", map[string]any{"phase": "after"})
			if err == nil {
				assert.Equal(t, runtime.HostToolResultFailure, blocked.ResultType, "business host tool must be denied after pause")
			}
			assert.Equal(t, int32(1), businessCalls.Load(), "denied host tool must never invoke the registry handler")

			pauseHandler, ok := call.Config.ToolHandlers["pause"]
			require.True(t, ok, "registered pause tool must remain available")
			raw, err := json.Marshal(map[string]any{
				"completed":  []string{"verified business tool gate"},
				"next_steps": []string{"wait for resume"},
			})
			require.NoError(t, err)
			pauseOut, err := pauseHandler(context.Background(), runtime.ToolInvocation{ToolCallID: "pause-call", ToolName: "pause", ArgumentsJSON: raw})
			require.NoError(t, err)
			assert.NotEqual(t, runtime.HostToolResultFailure, pauseOut.ResultType, "pause tool must remain usable after pause is requested")
			return runtime.TurnSummary{FinalContent: "paused"}, nil
		}
		summary := "done"
		if call.Phase == research.PhaseFinalQC {
			summary = "pass"
		}
		if _, err := invokeTool(call.Config, "complete", map[string]any{"summary": summary}); err != nil {
			return runtime.TurnSummary{}, err
		}
		return runtime.TurnSummary{FinalContent: summary}, nil
	}}
	executor := research.NewResearchExecutorWithOptions(opener, registry, nil)
	stream := &recordingStream{}
	req := testExecutionRequest(t, testPlan(researchspec.PhaseModeResearchOnly, 2, 2), t.TempDir(), pauseCh)

	require.NoError(t, executor.Execute(context.Background(), req, taskapi.NewEventEmitter(stream, nil)))
	outcome := stream.outcome()
	require.NotNil(t, outcome)
	assert.Equal(t, int32(1), businessCalls.Load())
}

func TestResearchExecutor_RegistryReservedToolNameCollisionRejected(t *testing.T) {
	t.Parallel()

	registry := &metadataToolRegistry{
		specs: []runtime.HostToolSpec{{Name: "complete"}},
		handlers: map[string]runtime.ToolHandler{
			"complete": func(context.Context, runtime.ToolInvocation) (runtime.ToolOutput, error) {
				return runtime.ToolOutput{ResultType: runtime.HostToolResultSuccess, TextResultForLLM: "{}"}, nil
			},
		},
	}
	opener := &fakeSessionOpener{behavior: completePhaseBehavior(map[string]string{research.PhaseFinalQC: "pass"})}
	executor := research.NewResearchExecutorWithOptions(opener, registry, nil)
	stream := &recordingStream{}
	req := testExecutionRequest(t, testPlan(researchspec.PhaseModeResearchOnly, 2, 2), t.TempDir(), nil)

	err := executor.Execute(context.Background(), req, taskapi.NewEventEmitter(stream, nil))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "reserved protocol tool")
}

func TestResearchExecutor_OrdinaryRegistryToolCannotCompletePhase(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	researchTurns := 0
	registry := &metadataToolRegistry{
		specs: []runtime.HostToolSpec{
			{Name: "evidence_reader", Description: "ordinary evidence reader"},
			{Name: "submit_qc_verdict", Description: "collection QC terminal verdict", RequiresNonHostDrain: true},
			{Name: "submit_verdict", Description: "final QC terminal verdict", RequiresNonHostDrain: true},
		},
		handlers: map[string]runtime.ToolHandler{
			"evidence_reader": func(context.Context, runtime.ToolInvocation) (runtime.ToolOutput, error) {
				return runtime.ToolOutput{
					ResultType:       runtime.HostToolResultSuccess,
					TextResultForLLM: `{"verdict":"pass","complete":true}`,
				}, nil
			},
			"submit_qc_verdict": func(context.Context, runtime.ToolInvocation) (runtime.ToolOutput, error) {
				return runtime.ToolOutput{ResultType: runtime.HostToolResultSuccess, TextResultForLLM: `{"verdict":"sufficient"}`}, nil
			},
			"submit_verdict": func(context.Context, runtime.ToolInvocation) (runtime.ToolOutput, error) {
				return runtime.ToolOutput{ResultType: runtime.HostToolResultSuccess, TextResultForLLM: `{"verdict":"pass"}`}, nil
			},
		},
		metadata: map[string]research.PhaseToolMetadata{
			"evidence_reader":   {Role: research.PhaseToolRoleReadOnly, QuotaKey: "evidence"},
			"submit_qc_verdict": {Role: research.PhaseToolRoleTerminal, Terminal: true, QuotaKey: "qc_verdict"},
			"submit_verdict":    {Role: research.PhaseToolRoleTerminal, Terminal: true, QuotaKey: "final_verdict"},
		},
	}
	opener := &fakeSessionOpener{behavior: func(_ context.Context, call fakeTurnCall) (runtime.TurnSummary, error) {
		switch call.Phase {
		case research.PhaseCollection:
			_, err := invokeTool(call.Config, "complete", map[string]any{"summary": "done"})
			require.NoError(t, err)
		case research.PhaseCollectionQC:
			out, err := invokeTool(call.Config, "submit_qc_verdict", map[string]any{})
			require.NoError(t, err)
			assert.Equal(t, runtime.HostToolResultSuccess, out.ResultType)
		case research.PhaseResearch:
			mu.Lock()
			researchTurns++
			turn := researchTurns
			mu.Unlock()
			if turn == 1 {
				out, err := invokeTool(call.Config, "evidence_reader", map[string]any{"id": "evidence-1"})
				require.NoError(t, err)
				assert.Equal(t, runtime.HostToolResultSuccess, out.ResultType)
				assert.Contains(t, out.TextResultForLLM, `"verdict":"pass"`)
				return runtime.TurnSummary{FinalContent: "evidence observed"}, nil
			}
			_, err := invokeTool(call.Config, "complete", map[string]any{"summary": "done"})
			require.NoError(t, err)
		case research.PhaseFinalQC:
			out, err := invokeTool(call.Config, "submit_verdict", map[string]any{})
			require.NoError(t, err)
			assert.Equal(t, runtime.HostToolResultSuccess, out.ResultType)
		}
		return runtime.TurnSummary{FinalContent: "done"}, nil
	}}
	executor := research.NewResearchExecutorWithOptions(opener, registry, nil)
	stream := &recordingStream{}
	req := testExecutionRequest(t, testPlan(researchspec.PhaseModeFull, 2, 2), t.TempDir(), nil)

	require.NoError(t, executor.Execute(context.Background(), req, taskapi.NewEventEmitter(stream, nil)))
	mu.Lock()
	turns := researchTurns
	mu.Unlock()
	assert.Equal(t, 2, turns, "ordinary registry tool output must not complete Research")
	outcome := stream.outcome()
	require.NotNil(t, outcome)
	assert.Equal(t, string(model.TaskStatusSucceeded), outcome.GetStatus())
}
