package slowtest_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lonegunmanb/r42/tools/slowtest"
)

func TestSlowtestDefaults(t *testing.T) {
	t.Parallel()

	assert.Equal(t, 15*time.Second, slowtest.DefaultBudget)
	assert.Equal(t, 64*1024, slowtest.MaxFailureOutputBytes)
	assert.Equal(t, "scripts/slow-test-allowlist.txt", slowtest.AllowlistPath)

	raw, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(slowtest.AllowlistPath)))
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(strings.TrimSpace(string(raw)), "#"))
}

func TestParseAllowlist(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		row     string
		wantErr bool
	}{
		{name: "valid entry", row: "internal/e2e TestDeepResearch # large fixture", wantErr: false},
		{name: "missing reason separator", row: "internal/e2e TestDeepResearch", wantErr: true},
		{name: "empty reason", row: "internal/e2e TestDeepResearch #   ", wantErr: true},
		{name: "duplicate key", row: "first/pkg TestFirst # duplicate", wantErr: true},
		{name: "missing test field", row: "internal/e2e # reason", wantErr: true},
		{name: "extra field", row: "internal/e2e TestDeepResearch extra # reason", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			entries, err := slowtest.ParseAllowlist(strings.NewReader("# header\nfirst/pkg TestFirst # first\n" + tc.row))
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Len(t, entries, 2)
			entry, ok := entries["internal/e2e TestDeepResearch"]
			require.True(t, ok)
			assert.Equal(t, "large fixture", entry.Reason)
		})
	}
}

func TestResolveBudget(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		env     string
		want    time.Duration
		wantErr bool
	}{
		{name: "empty uses default", env: "", want: 15 * time.Second},
		{name: "zero disables budget", env: "0", want: 0},
		{name: "valid duration", env: "25s", want: 25 * time.Second},
		{name: "negative rejected", env: "-1s", wantErr: true},
		{name: "malformed rejected", env: "invalid", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := slowtest.ResolveBudget(tc.env, 15*time.Second)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestSlowtest_Adversarial(t *testing.T) {
	// Probe 1: disabling budget (0) still ranks Top-N timings deterministically.
	// Probe 2: identical test names across distinct r42 packages never cross-allowlist.
	// Probe 3: subtests (TestParent/sub) are ignored for top-level budget accounting and skip events can be detected.
	// Probe 4: malformed JSON line fails closed while failed package output is promoted accurately.
	// Probe 5: oversized failure output is truncated cleanly at MaxFailureOutputBytes.
	t.Parallel()

	t.Run("disabled budget still formats top tests", func(t *testing.T) {
		t.Parallel()
		t1 := slowtest.Timing{Package: "internal/a", Test: "TestFast", Elapsed: 2 * time.Second}
		t2 := slowtest.Timing{Package: "internal/b", Test: "TestSlow", Elapsed: 20 * time.Second}
		report := slowtest.Evaluate([]slowtest.Timing{t1, t2}, 0, nil)
		assert.Empty(t, report.Violations)
		assert.Contains(t, report.FormatTop(1), "TestSlow")
	})

	t.Run("module-prefixed vs relative package allowlist isolation", func(t *testing.T) {
		t.Parallel()
		const stream = `{"Action":"pass","Package":"github.com/lonegunmanb/r42/internal/e2e","Test":"TestShared","Elapsed":22}
{"Action":"pass","Package":"github.com/lonegunmanb/r42/internal/cli","Test":"TestShared","Elapsed":21}
{"Action":"pass","Package":"github.com/lonegunmanb/r42/internal/cli","Test":"TestShared/sub","Elapsed":21}
{"Action":"skip","Package":"github.com/lonegunmanb/r42/internal/cli","Test":"TestSkipped"}`
		summary, err := slowtest.ParseJSON(strings.NewReader(stream))
		require.NoError(t, err)
		assert.Len(t, summary.Timings, 2)
		assert.Equal(t, []string{"github.com/lonegunmanb/r42/internal/cli TestSkipped"}, summary.SkippedTests)

		allow, err := slowtest.ParseAllowlist(strings.NewReader("internal/e2e TestShared # integration fixture\n"))
		require.NoError(t, err)
		report := slowtest.Evaluate(summary.Timings, slowtest.DefaultBudget, allow)
		require.Len(t, report.Violations, 1)
		assert.Equal(t, "github.com/lonegunmanb/r42/internal/cli", report.Violations[0].Package)
		assert.Contains(t, report.Error(), "TestShared")
	})

	t.Run("malformed JSON and failure output promotion", func(t *testing.T) {
		t.Parallel()
		_, err := slowtest.ParseJSON(strings.NewReader("{bad-json\n"))
		require.Error(t, err)

		const failedStream = `{"Action":"output","Package":"github.com/lonegunmanb/r42/internal/foo","Output":"FAIL: expected 42\n"}
{"Action":"fail","Package":"github.com/lonegunmanb/r42/internal/foo"}`
		summary, err := slowtest.ParseJSON(strings.NewReader(failedStream))
		require.NoError(t, err)
		assert.Equal(t, []string{"github.com/lonegunmanb/r42/internal/foo"}, summary.FailedPackages)
		assert.Contains(t, summary.FailureOutput, "expected 42")
	})

	t.Run("oversized failure output cap", func(t *testing.T) {
		t.Parallel()
		bigChunk := strings.Repeat("x", slowtest.MaxFailureOutputBytes+1024)
		stream := `{"Action":"build-output","ImportPath":"github.com/lonegunmanb/r42/internal/a","Output":"` + bigChunk[:30000] + `"}` + "\n" +
			`{"Action":"build-fail","ImportPath":"github.com/lonegunmanb/r42/internal/a"}` + "\n" +
			`{"Action":"build-output","ImportPath":"github.com/lonegunmanb/r42/internal/b","Output":"` + bigChunk[:30000] + `"}` + "\n" +
			`{"Action":"build-fail","ImportPath":"github.com/lonegunmanb/r42/internal/b"}` + "\n" +
			`{"Action":"build-output","ImportPath":"github.com/lonegunmanb/r42/internal/c","Output":"` + bigChunk[:30000] + `"}` + "\n" +
			`{"Action":"build-fail","ImportPath":"github.com/lonegunmanb/r42/internal/c"}`
		summary, err := slowtest.ParseJSON(strings.NewReader(stream))
		require.NoError(t, err)
		assert.LessOrEqual(t, len(summary.FailureOutput), slowtest.MaxFailureOutputBytes)
	})
}
