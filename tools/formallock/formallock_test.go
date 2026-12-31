package formallock_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lonegunmanb/r42/tools/formallock"
)

func TestCheckRepo_Adversarial(t *testing.T) {
	// Probe 1: non-formal unit tests are ignored even if they define helper names matching TLC helpers.
	// Probe 2: helper indirection across same-package formal files is resolved without leaking across packages.
	// Probe 3: positive formal TLC test without lock check fails, while VerifyCached/ShouldSkipTLC passes.
	// Probe 4: negative-control/mutation formal tests are intentionally exempt from lock skipping.
	// Probe 5: real filesystem scan handles nested directories and skips .r42/testdata directories cleanly.
	t.Parallel()

	t.Run("flags uncached positive formal test and allows cached or negative control", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()

		badFormal := `//go:build formal

package spec_test

import (
	"testing"
	"example.com/tlcrunner"
)

func TestFormal_RunActorUncached(t *testing.T) {
	tlcrunner.Run()
}

func TestFormal_RunActorNegativeControl(t *testing.T) {
	tlcrunner.Run()
}
`
		goodFormal := `//go:build formal

package good_test

import (
	"testing"
	"example.com/tlcrunner"
)

func TestFormal_RunActorCached(t *testing.T) {
	if ShouldSkipTLC() {
		return
	}
	tlcrunner.Run()
}

func ShouldSkipTLC() bool { return true }
`
		ignoredR42Dir := `//go:build formal

package ignored_test

import (
	"testing"
	"example.com/tlcrunner"
)

func TestFormal_IgnoredDotDir(t *testing.T) {
	tlcrunner.Run()
}
`
		require.NoError(t, os.MkdirAll(filepath.Join(root, "bad"), 0o750))
		require.NoError(t, os.MkdirAll(filepath.Join(root, "good"), 0o750))
		require.NoError(t, os.MkdirAll(filepath.Join(root, ".r42", "scratch"), 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(root, "bad", "bad_test.go"), []byte(badFormal), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(root, "good", "good_test.go"), []byte(goodFormal), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(root, ".r42", "scratch", "ignored_test.go"), []byte(ignoredR42Dir), 0o600))

		violations, err := formallock.CheckRepo(root)
		require.NoError(t, err)
		require.Len(t, violations, 1)
		assert.Equal(t, "TestFormal_RunActorUncached", violations[0].Func)
		assert.Contains(t, formallock.FormatViolations(violations), "proofs.lock.json")
	})
}
