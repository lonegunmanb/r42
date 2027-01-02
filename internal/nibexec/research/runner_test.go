package research_test

import (
	"context"
	"testing"

	"github.com/lonegunmanb/r42/internal/nibexec/research"
	"github.com/lonegunmanb/sofa/nib/harness/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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
	assert.NotContains(t, research.BlockedToolsForPhase(research.PhaseCollection), "curl")
	assert.Contains(t, research.BlockedToolsForPhase(research.PhaseResearch), "bash")
	assert.True(t, research.IsReadOnlyPhase(research.PhaseCollectionQC))
	assert.True(t, research.IsReadOnlyPhase(research.PhaseFinalQC))
	assert.False(t, research.IsReadOnlyPhase(research.PhaseCollection))
	assert.False(t, research.IsReadOnlyPhase(research.PhaseResearch))
}
