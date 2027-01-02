package research_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/lonegunmanb/r42/internal/nibexec/research"
	"github.com/lonegunmanb/r42/internal/nibexec/taskapi"
	researchspec "github.com/lonegunmanb/r42/internal/research/spec"
	"github.com/lonegunmanb/sofa/nib/harness/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type capabilitiesOverrideSessionOpener struct {
	base research.SessionOpener
	caps runtime.Capabilities
}

func (o *capabilitiesOverrideSessionOpener) OpenPhase(ctx context.Context, req research.PhaseOpenRequest) (runtime.Opener, func() error, error) {
	opener, cleanup, err := o.base.OpenPhase(ctx, req)
	if err != nil {
		return nil, nil, err
	}
	return &capabilitiesOverrideOpener{Opener: opener, caps: o.caps}, cleanup, nil
}

type capabilitiesOverrideOpener struct {
	runtime.Opener
	caps runtime.Capabilities
}

func (o *capabilitiesOverrideOpener) Capabilities(context.Context) (runtime.Capabilities, error) {
	return o.caps, nil
}

func TestResearchExecutor_ClosedWorldNativeHarnessAliases(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		manifest []runtime.BuiltinToolSpec
		blocked  []string
	}{
		{
			name: "claude",
			manifest: []runtime.BuiltinToolSpec{
				{Name: "Read", Category: runtime.ToolCategoryRead},
				{Name: "WebFetch", Category: runtime.ToolCategoryRead},
				{Name: "WebSearch", Category: runtime.ToolCategoryRead},
			},
			blocked: []string{"WebFetch", "WebSearch"},
		},
		{
			name: "antigravity",
			manifest: []runtime.BuiltinToolSpec{
				{Name: "Read", Category: runtime.ToolCategoryRead},
				{Name: "read_url_content", Category: runtime.ToolCategoryRead},
				{Name: "search_web", Category: runtime.ToolCategoryRead},
				{Name: "run_command", Category: runtime.ToolCategoryExec},
			},
			blocked: []string{"read_url_content", "search_web", "run_command"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			base := &fakeSessionOpener{
				behavior: func(_ context.Context, call fakeTurnCall) (runtime.TurnSummary, error) {
					if call.Phase == research.PhaseResearch || call.Phase == research.PhaseFinalQC {
						require.NotNil(t, call.Config.PreToolUseHook)
						for _, blocked := range tc.blocked {
							out, err := call.Config.PreToolUseHook(context.Background(), runtime.PreToolUseInput{
								ToolCallID: "call-" + blocked,
								ToolName:   blocked,
								Category:   runtime.ToolCategoryRead,
							})
							require.NoError(t, err)
							assert.False(t, out.Allow, "phase %s must deny advertised native tool %s", call.Phase, blocked)
						}
						allowed, err := call.Config.PreToolUseHook(context.Background(), runtime.PreToolUseInput{
							ToolCallID: "call-read",
							ToolName:   "Read",
							Category:   runtime.ToolCategoryRead,
						})
						require.NoError(t, err)
						assert.True(t, allowed.Allow, "ordinary local Read must still delegate")
						if call.Config.PostToolUseHook != nil {
							require.NoError(t, call.Config.PostToolUseHook(context.Background(), runtime.PostToolUseInput{
								ToolCallID: "call-read",
								ToolName:   "Read",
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
					raw, err := json.Marshal(map[string]any{"summary": summary})
					require.NoError(t, err)
					_, err = handler(context.Background(), runtime.ToolInvocation{ToolName: "complete", ArgumentsJSON: raw})
					require.NoError(t, err)
					return runtime.TurnSummary{FinalContent: "done"}, nil
				},
			}
			opener := &capabilitiesOverrideSessionOpener{
				base: base,
				caps: runtime.Capabilities{ProtocolVersion: 2, BuiltinTools: tc.manifest},
			}
			executor := research.NewResearchExecutor(opener)
			stream := &recordingStream{}
			req := testExecutionRequest(t, testPlan(researchspec.PhaseModeFull, 2, 2), t.TempDir(), nil)

			require.NoError(t, executor.Execute(context.Background(), req, taskapi.NewEventEmitter(stream, nil)))

			for _, record := range base.snapshot() {
				if record.Request.Phase != research.PhaseResearch && record.Request.Phase != research.PhaseFinalQC {
					continue
				}
				require.Len(t, record.Openers, 1)
				require.Len(t, record.Openers[0].configs, 1)
				excluded := record.Openers[0].configs[0].ExcludedTools.Names
				for _, blocked := range tc.blocked {
					assert.Contains(t, excluded, blocked, "phase %s must exclude advertised native name %s", record.Request.Phase, blocked)
				}
			}
		})
	}
}

func TestWrapClosedWorldOpener_NativeAliasesDenyBeforeDelegate(t *testing.T) {
	t.Parallel()

	inner := &stubOpener{}
	delegateCalls := 0
	wrapped := research.WrapClosedWorldOpener(inner, []string{"web_fetch", "bash"})
	_, err := wrapped.Open(context.Background(), runtime.SessionConfig{
		PreToolUseHook: func(context.Context, runtime.PreToolUseInput) (runtime.PreToolUseOutput, error) {
			delegateCalls++
			return runtime.PreToolUseOutput{Allow: true}, nil
		},
	})
	require.NoError(t, err)

	for _, alias := range []string{"WebFetch", "WebSearch", "read_url_content", "search_web", "run_command", "BASH"} {
		out, hookErr := inner.openedCfg.PreToolUseHook(context.Background(), runtime.PreToolUseInput{ToolName: alias})
		require.NoError(t, hookErr)
		assert.False(t, out.Allow, "alias %s must be denied", alias)
	}
	assert.Zero(t, delegateCalls, "blocked native aliases must not reach the delegated hook")

	allowed, err := inner.openedCfg.PreToolUseHook(context.Background(), runtime.PreToolUseInput{ToolName: "Read"})
	require.NoError(t, err)
	assert.True(t, allowed.Allow)
	assert.Equal(t, 1, delegateCalls)
}
