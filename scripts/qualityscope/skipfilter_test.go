package qualityscope_test

import (
	"io"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lonegunmanb/r42/scripts/qualityscope"
)

const pendingImplMarker = "PENDING" + "_IMPL"

const (
	cliSymlinkSkip      = "github.com/lonegunmanb/r42/internal/cli TestCollectionProtocolToolsRejectArtifactSymlinkOutsideWorkspace"
	s3WalkSymlinkSkip   = "github.com/lonegunmanb/r42/internal/s3/spec TestListSourceFilesSkipsSymlinksAndSpecialFiles"
	s3RootSymlinkSkip   = "github.com/lonegunmanb/r42/internal/s3/spec TestResolveSourceRejectsRootSymlink"
	s3WindowsVolumeSkip = "github.com/lonegunmanb/r42/internal/s3/spec TestResolveSourceRejectsPathOnAnotherWindowsVolume"
	e2eInterruptSkip    = "github.com/lonegunmanb/r42/internal/e2e TestJSONLWorkerSubprocessCancellationUsesTerminalAndExitStatus"
)

func TestCollectSkipReasons(t *testing.T) {
	t.Parallel()

	t.Run("collects reason lines for skipped tests", func(t *testing.T) {
		t.Parallel()
		stream := strings.Join([]string{
			`{"Action":"output","Package":"example/pkg","Test":"TestPlatform","Output":"=== RUN   TestPlatform\n"}`,
			`{"Action":"output","Package":"example/pkg","Test":"TestPlatform","Output":"    path_test.go:75: volume-relative paths are Windows-specific\n"}`,
			`{"Action":"output","Package":"example/pkg","Test":"TestPlatform","Output":"--- SKIP: TestPlatform (0.00s)\n"}`,
			`{"Action":"skip","Package":"example/pkg","Test":"TestPlatform"}`,
			`{"Action":"output","Package":"example/other","Test":"TestEnvironment","Output":"    walk_test.go:45: symlinks unavailable: operation not permitted\n"}`,
			`{"Action":"skip","Package":"example/other","Test":"TestEnvironment"}`,
		}, "\n")

		got, err := qualityscope.CollectSkipReasons(strings.NewReader(stream))
		require.NoError(t, err)
		assert.Equal(t, map[string]string{
			"example/pkg TestPlatform":      "path_test.go:75: volume-relative paths are Windows-specific",
			"example/other TestEnvironment": "walk_test.go:45: symlinks unavailable: operation not permitted",
		}, got)
	})

	t.Run("ignores non-json command chatter and rejects malformed events", func(t *testing.T) {
		t.Parallel()
		got, err := qualityscope.CollectSkipReasons(strings.NewReader("go: downloading example.com/mod v1.0.0\n"))
		require.NoError(t, err)
		assert.Empty(t, got)

		_, err = qualityscope.CollectSkipReasons(strings.NewReader("{not-json}\n"))
		require.Error(t, err)
		assert.ErrorContains(t, err, "decode go test JSON")
	})

	t.Run("retains the diagnostic tail of large output", func(t *testing.T) {
		t.Parallel()
		stream := `{"Action":"output","Package":"example/pkg","Test":"TestLarge","Output":"` +
			strings.Repeat("x", 20*1024) +
			`\n    path_test.go:12: symlinks unavailable\n"}` + "\n" +
			`{"Action":"skip","Package":"example/pkg","Test":"TestLarge"}`

		got, err := qualityscope.CollectSkipReasons(strings.NewReader(stream))
		require.NoError(t, err)
		assert.Contains(t, got["example/pkg TestLarge"], "symlinks unavailable")
	})

	t.Run("surfaces reader errors", func(t *testing.T) {
		t.Parallel()
		_, err := qualityscope.CollectSkipReasons(failingReader{})
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	})
}

func TestPendingGateRequiresRegisteredExactSingleLineDiagnostic(t *testing.T) {
	t.Parallel()

	output := func(pkg, test, text string) string {
		return `{"Action":"output","Package":"` + pkg + `","Test":"` + test + `","Output":"` + text + `\n"}`
	}
	skip := func(pkg, test string) string {
		return `{"Action":"skip","Package":"` + pkg + `","Test":"` + test + `"}`
	}

	t.Run("registered test with only expected diagnostic passes", func(t *testing.T) {
		t.Parallel()
		stream := strings.Join([]string{
			output("github.com/lonegunmanb/r42/internal/s3/spec", "TestListSourceFilesSkipsSymlinksAndSpecialFiles", "    walk_test.go:45: symlinks unavailable: operation not permitted"),
			skip("github.com/lonegunmanb/r42/internal/s3/spec", "TestListSourceFilesSkipsSymlinksAndSpecialFiles"),
		}, "\n")
		got, err := qualityscope.CollectSkipReasons(strings.NewReader(stream))
		require.NoError(t, err)
		assert.Empty(t, qualityscope.UnexpectedSkips([]string{s3WalkSymlinkSkip}, got))
	})

	t.Run("registered platform line plus unknown diagnostic is unexpected", func(t *testing.T) {
		t.Parallel()
		stream := strings.Join([]string{
			output("github.com/lonegunmanb/r42/internal/s3/spec", "TestListSourceFilesSkipsSymlinksAndSpecialFiles", "    walk_test.go:45: symlinks unavailable: operation not permitted"),
			output("github.com/lonegunmanb/r42/internal/s3/spec", "TestListSourceFilesSkipsSymlinksAndSpecialFiles", "    handler_test.go:9: handler not implemented yet"),
			skip("github.com/lonegunmanb/r42/internal/s3/spec", "TestListSourceFilesSkipsSymlinksAndSpecialFiles"),
		}, "\n")
		got, err := qualityscope.CollectSkipReasons(strings.NewReader(stream))
		require.NoError(t, err)
		assert.Equal(t, []string{s3WalkSymlinkSkip}, qualityscope.UnexpectedSkips([]string{s3WalkSymlinkSkip}, got))
	})

	t.Run("unregistered test with platform log and bare skip is unexpected", func(t *testing.T) {
		t.Parallel()
		stream := strings.Join([]string{
			output("example/pkg", "TestUnregistered", "    walk_test.go:45: symlinks unavailable: operation not permitted"),
			skip("example/pkg", "TestUnregistered"),
		}, "\n")
		got, err := qualityscope.CollectSkipReasons(strings.NewReader(stream))
		require.NoError(t, err)
		assert.Equal(t, []string{"example/pkg TestUnregistered"}, qualityscope.UnexpectedSkips([]string{"example/pkg TestUnregistered"}, got))
	})

	t.Run("later approved skip does not erase earlier unknown skip", func(t *testing.T) {
		t.Parallel()
		stream := strings.Join([]string{
			output("github.com/lonegunmanb/r42/internal/s3/spec", "TestListSourceFilesSkipsSymlinksAndSpecialFiles", "    handler_test.go:9: handler not implemented yet"),
			skip("github.com/lonegunmanb/r42/internal/s3/spec", "TestListSourceFilesSkipsSymlinksAndSpecialFiles"),
			output("github.com/lonegunmanb/r42/internal/s3/spec", "TestListSourceFilesSkipsSymlinksAndSpecialFiles", "    walk_test.go:45: symlinks unavailable: operation not permitted"),
			skip("github.com/lonegunmanb/r42/internal/s3/spec", "TestListSourceFilesSkipsSymlinksAndSpecialFiles"),
		}, "\n")
		got, err := qualityscope.CollectSkipReasons(strings.NewReader(stream))
		require.NoError(t, err)
		assert.Equal(t, []string{s3WalkSymlinkSkip}, qualityscope.UnexpectedSkips([]string{s3WalkSymlinkSkip}, got))
	})

	t.Run("truncated or same-line mixed diagnostics are unexpected", func(t *testing.T) {
		t.Parallel()
		truncated := `{"Action":"output","Package":"github.com/lonegunmanb/r42/internal/s3/spec","Test":"TestListSourceFilesSkipsSymlinksAndSpecialFiles","Output":"` +
			strings.Repeat("x", 20*1024) +
			`\n    walk_test.go:45: symlinks unavailable: operation not permitted\n"}` + "\n" +
			`{"Action":"skip","Package":"github.com/lonegunmanb/r42/internal/s3/spec","Test":"TestListSourceFilesSkipsSymlinksAndSpecialFiles"}`
		got, err := qualityscope.CollectSkipReasons(strings.NewReader(truncated))
		require.NoError(t, err)
		assert.Equal(t, []string{s3WalkSymlinkSkip}, qualityscope.UnexpectedSkips([]string{s3WalkSymlinkSkip}, got))

		mixed := strings.Join([]string{
			output("github.com/lonegunmanb/r42/internal/s3/spec", "TestListSourceFilesSkipsSymlinksAndSpecialFiles", "    walk_test.go:45: symlinks unavailable: handler not implemented yet"),
			skip("github.com/lonegunmanb/r42/internal/s3/spec", "TestListSourceFilesSkipsSymlinksAndSpecialFiles"),
		}, "\n")
		got, err = qualityscope.CollectSkipReasons(strings.NewReader(mixed))
		require.NoError(t, err)
		assert.Equal(t, []string{s3WalkSymlinkSkip}, qualityscope.UnexpectedSkips([]string{s3WalkSymlinkSkip}, got))
	})
}

func TestUnexpectedSkips(t *testing.T) {
	t.Parallel()

	allowed := map[string]string{
		cliSymlinkSkip:    "runtime_workflow_tools_test.go:1974: symlinks unavailable: operation not permitted",
		s3WalkSymlinkSkip: "walk_test.go:45: symlinks unavailable: operation not permitted",
		s3RootSymlinkSkip: "path_test.go:56: symlinks unavailable on linux: operation not permitted",
		e2eInterruptSkip:  "jsonl_worker_test.go:90: os.Process.Signal does not support os.Interrupt on Windows",
	}
	allowedNames := []string{
		cliSymlinkSkip,
		s3WalkSymlinkSkip,
		s3RootSymlinkSkip,
	}
	if runtime.GOOS == "windows" {
		allowedNames = append(allowedNames, e2eInterruptSkip)
	}

	windowsVolumeDiagnostic := "path_test.go:75: volume-relative paths are Windows-specific"
	windowsVolumeDeny := []string(nil)
	if runtime.GOOS == "windows" {
		windowsVolumeDeny = []string{s3WindowsVolumeSkip}
	}

	tests := []struct {
		name     string
		skipped  []string
		reasons  map[string]string
		wantDeny []string
	}{
		{
			name:    "known platform and environment skips pass",
			skipped: allowedNames,
			reasons: allowed,
		},
		{
			name:    "pending implementation marker is rejected",
			skipped: []string{s3WalkSymlinkSkip},
			reasons: map[string]string{
				s3WalkSymlinkSkip: "walk_test.go:45: " + pendingImplMarker + ": wire handler",
			},
			wantDeny: []string{s3WalkSymlinkSkip},
		},
		{
			name:    "pending marker overrides platform wording",
			skipped: []string{s3WalkSymlinkSkip},
			reasons: map[string]string{
				s3WalkSymlinkSkip: "walk_test.go:45: symlinks unavailable: " + pendingImplMarker,
			},
			wantDeny: []string{s3WalkSymlinkSkip},
		},
		{
			name:     "unexplained skip is rejected",
			skipped:  []string{s3WalkSymlinkSkip},
			reasons:  map[string]string{},
			wantDeny: []string{s3WalkSymlinkSkip},
		},
		{
			name:    "unknown skip reason is rejected",
			skipped: []string{s3WalkSymlinkSkip},
			reasons: map[string]string{
				s3WalkSymlinkSkip: "walk_test.go:45: handler not implemented yet",
			},
			wantDeny: []string{s3WalkSymlinkSkip},
		},
		{
			name:    "unregistered test with platform wording is rejected",
			skipped: []string{"example/pkg TestFeature"},
			reasons: map[string]string{
				"example/pkg TestFeature": "feature_test.go:12: symlinks unavailable: operation not permitted",
			},
			wantDeny: []string{"example/pkg TestFeature"},
		},
		{
			name:     "windows-only diagnostic respects applicable platform",
			skipped:  []string{s3WindowsVolumeSkip},
			reasons:  map[string]string{s3WindowsVolumeSkip: windowsVolumeDiagnostic},
			wantDeny: windowsVolumeDeny,
		},
		{
			name:    "mixed skips preserve rejected order",
			skipped: append(append([]string{}, allowedNames...), "example/pkg TestFeature", s3WindowsVolumeSkip),
			reasons: map[string]string{
				cliSymlinkSkip:            allowed[cliSymlinkSkip],
				s3WalkSymlinkSkip:         allowed[s3WalkSymlinkSkip],
				s3RootSymlinkSkip:         allowed[s3RootSymlinkSkip],
				e2eInterruptSkip:          allowed[e2eInterruptSkip],
				"example/pkg TestFeature": "feature_test.go:12: handler not implemented yet",
				s3WindowsVolumeSkip:       "walk_test.go:45: handler not implemented yet",
			},
			wantDeny: []string{"example/pkg TestFeature", s3WindowsVolumeSkip},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.wantDeny, qualityscope.UnexpectedSkips(tc.skipped, tc.reasons))
		})
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) {
	return 0, io.ErrUnexpectedEOF
}
