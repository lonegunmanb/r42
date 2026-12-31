package qualityscope_test

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lonegunmanb/r42/scripts/qualityscope"
)

func TestSelect(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		changed []string
		want    qualityscope.Selection
	}{
		{
			name:    "nil diff defaults to full",
			changed: nil,
			want:    qualityscope.Selection{Full: true, LintAll: true, NonDocChanged: true},
		},
		{
			name:    "empty diff defaults to full",
			changed: []string{},
			want:    qualityscope.Selection{Full: true, LintAll: true, NonDocChanged: true},
		},
		{
			name:    "documents and skills only",
			changed: []string{"docs/design.md", "specs/001/spec.md", `.specify\memory\constitution.md`, ".agents/skills/slice-sizing/SKILL.md"},
			want:    qualityscope.Selection{},
		},
		{
			name:    "lint config triggers lint all",
			changed: []string{".golangci.yml"},
			want:    qualityscope.Selection{LintAll: true, NonDocChanged: true, AddDirs: []string{"."}},
		},
		{
			name:    "testdata folds into owning package",
			changed: []string{"tools/hookspurity/testdata/src/bad.go"},
			want:    qualityscope.Selection{NonDocChanged: true, AddDirs: []string{"tools/hookspurity"}},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := qualityscope.Select(tc.changed)
			assertSelectionEqual(t, tc.want, got)
		})
	}
}

func TestSelectTriggers(t *testing.T) {
	t.Parallel()

	for _, p := range []string{
		"go.mod",
		"go.sum",
		"scripts/check-go-quality.go",
		"scripts/slow-test-allowlist.txt",
		"scripts/deadcode-allowlist.txt",
		"internal/spec/types.go",
	} {
		t.Run("full/"+p, func(t *testing.T) {
			t.Parallel()
			got := qualityscope.Select([]string{p})
			assert.True(t, got.Full)
			assert.True(t, got.NonDocChanged)
			assert.False(t, got.RunFormalCheck)
		})
	}

	for _, p := range []string{
		"contracts/actors/run_spec.go",
		"tools/specgen/main.go",
		"scripts/verify-tla.go",
		"verification/tla/generated/RunActor.tla",
	} {
		t.Run("formal/"+p, func(t *testing.T) {
			t.Parallel()
			got := qualityscope.Select([]string{p})
			assert.True(t, got.RunFormalCheck)
			assert.True(t, got.NonDocChanged)
			assert.False(t, got.Full)
		})
	}
}

func TestIsDocOnly(t *testing.T) {
	t.Parallel()

	tests := []struct {
		path string
		want bool
	}{
		{"README.md", true},
		{`./docs\toolchain.md`, true},
		{"specs/001/schema.json", true},
		{".specify/init-options.json", true},
		{".agents/skills/golang-gopls/SKILL.md", true},
		{"internal/workflow/state.go", false},
		{"notes.md.go", false},
	}

	for _, tc := range tests {
		t.Run(tc.path, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, qualityscope.IsDocOnly(tc.path))
		})
	}
}

func TestQualityscope_Adversarial(t *testing.T) {
	// Probe 1: overlap planning keeps deadcode and formal checks independent of hookspurity presence.
	// Probe 2: environment-key collision deduplicates case-insensitive CGO_ENABLED without aliasing input capacity.
	// Probe 3: reverse dependency closure resolves cycles and test/xtest import edges deterministically.
	// Probe 4: a deleted package seed amid valid seeds forces safe full fallback without poisoning subsequent calls.
	// Probe 5: Windows backslashes, leading './', and nested testdata paths normalize cleanly without prefix collision.
	t.Parallel()

	t.Run("overlap planning", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t, qualityscope.OverlapChecks{Deadcode: true, HooksPurity: true, FormalLock: true}, qualityscope.PlanOverlapChecks(true))
		assert.Equal(t, qualityscope.OverlapChecks{Deadcode: true, HooksPurity: false, FormalLock: true}, qualityscope.PlanOverlapChecks(false))
	})

	t.Run("environment-key collision and zero aliasing", func(t *testing.T) {
		t.Parallel()
		backing := []string{"PATH=/bin", "cgo_enabled=1", "CGO_ENABLED=1", "CGO_ENABLED_EXTRA=keep", "sentinel"}
		input := backing[:4]
		original := slices.Clone(backing)

		got := qualityscope.PureGoEnv(input)
		require.Equal(t, original, backing)
		assert.ElementsMatch(t, []string{"PATH=/bin", "CGO_ENABLED_EXTRA=keep", "CGO_ENABLED=0"}, got)

		got[0] = "mutated"
		assert.Equal(t, original, backing)
		assert.Equal(t, []string{"CGO_ENABLED=0"}, qualityscope.PureGoEnv(nil))
	})

	t.Run("reverse graph closure with cycles and test edges", func(t *testing.T) {
		t.Parallel()
		pkgs := sampleReverseGraph()
		got, fallback := qualityscope.ExpandReverseDeps(pkgs, []string{"leaf", "leaf"})
		assert.False(t, fallback)
		assert.Equal(t, []string{".", "./leaf", "./middle", "./z/consumer"}, got)
	})

	t.Run("deleted seed forces full fallback cleanly", func(t *testing.T) {
		t.Parallel()
		pkgs := sampleReverseGraph()
		_, fallback := qualityscope.ExpandReverseDeps(pkgs, []string{"leaf", "deleted/pkg"})
		assert.True(t, fallback)

		got, nextFallback := qualityscope.ExpandReverseDeps(pkgs, []string{"unrelated"})
		assert.False(t, nextFallback)
		assert.Equal(t, []string{"./unrelated"}, got)
	})

	t.Run("windows and nested testdata path normalization", func(t *testing.T) {
		t.Parallel()
		got := qualityscope.Select([]string{
			`.\tools\hookspurity\testdata\src\bad.go`,
			"tools/hookspurity/check.go",
			"tools/hookspurity-extra/check.go",
			`.\docs\notes.txt`,
		})
		assertSelectionEqual(t, qualityscope.Selection{
			NonDocChanged: true,
			AddDirs:       []string{"tools/hookspurity", "tools/hookspurity-extra"},
		}, got)
	})
}

func sampleReverseGraph() []qualityscope.PackageMeta {
	return []qualityscope.PackageMeta{
		{Dir: "z/consumer", ImportPath: "github.com/lonegunmanb/r42/z/consumer", XTestImports: []string{"github.com/lonegunmanb/r42/middle"}},
		{Dir: "leaf", ImportPath: "github.com/lonegunmanb/r42/leaf", TestImports: []string{"github.com/lonegunmanb/r42/z/consumer"}},
		{Dir: "unrelated", ImportPath: "github.com/lonegunmanb/r42/unrelated", Imports: []string{"example.com/external/leaf"}},
		{Dir: "middle", ImportPath: "github.com/lonegunmanb/r42/middle", Imports: []string{"github.com/lonegunmanb/r42/leaf", "fmt"}},
		{Dir: ".", ImportPath: "github.com/lonegunmanb/r42", TestImports: []string{"github.com/lonegunmanb/r42/z/consumer"}},
	}
}

func assertSelectionEqual(t *testing.T, want, got qualityscope.Selection) {
	t.Helper()
	assert.Equal(t, want.Full, got.Full)
	assert.Equal(t, want.LintAll, got.LintAll)
	assert.Equal(t, want.NonDocChanged, got.NonDocChanged)
	assert.Equal(t, want.RunFormalCheck, got.RunFormalCheck)
	assert.ElementsMatch(t, want.AddDirs, got.AddDirs)
}
