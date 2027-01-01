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

func TestFormallock_DetectsUncachedNibRunnerVerify(t *testing.T) {
	t.Parallel()

	t.Run("direct runner Verify without lock check is flagged", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		src := `//go:build formal

package spec_test

import (
	"context"
	"testing"

	"github.com/lonegunmanb/sofa/nib/tlcrunner"
)

func TestFormal_DirectVerify(t *testing.T) {
	runner := &tlcrunner.Runner{RepoRoot: "."}
	_, _ = runner.Verify(context.Background(), tlcrunner.ModelArtifact{Name: "Ticket"})
}
`
		require.NoError(t, os.WriteFile(filepath.Join(root, "direct_test.go"), []byte(src), 0o600))

		violations, err := formallock.CheckRepo(root)
		require.NoError(t, err)
		require.Len(t, violations, 1)
		assert.Equal(t, "TestFormal_DirectVerify", violations[0].Func)
	})

	t.Run("SmartRunner.Execute counts as lock check", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		src := `//go:build formal

package spec_test

import (
	"context"
	"testing"

	"github.com/lonegunmanb/sofa/nib/tlcrunner"
)

func TestFormal_SmartExecute(t *testing.T) {
	smart := &tlcrunner.SmartRunner{Verifier: &tlcrunner.Runner{RepoRoot: "."}}
	_, _ = smart.Execute(context.Background(), nil)
}
`
		require.NoError(t, os.WriteFile(filepath.Join(root, "smart_test.go"), []byte(src), 0o600))

		violations, err := formallock.CheckRepo(root)
		require.NoError(t, err)
		assert.Empty(t, violations)
	})

	t.Run("LoadLock before runner Verify counts as lock check", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		src := `//go:build formal

package spec_test

import (
	"context"
	"testing"

	"github.com/lonegunmanb/sofa/nib/tlcrunner"
)

func TestFormal_LoadLockThenVerify(t *testing.T) {
	lock, _ := tlcrunner.LoadLock("proofs.lock.json")
	_ = lock
	runner := &tlcrunner.Runner{RepoRoot: "."}
	_, _ = runner.Verify(context.Background(), tlcrunner.ModelArtifact{Name: "Ticket"})
}
`
		require.NoError(t, os.WriteFile(filepath.Join(root, "loadlock_test.go"), []byte(src), 0o600))

		violations, err := formallock.CheckRepo(root)
		require.NoError(t, err)
		assert.Empty(t, violations)
	})

	t.Run("other nib lock helpers count as lock check", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		src := `//go:build formal

package spec_test

import (
	"context"
	"testing"

	"github.com/lonegunmanb/sofa/nib/tlcrunner"
)

func TestFormal_CheckDriftThenVerify(t *testing.T) {
	_ = tlcrunner.CheckDrift(nil, nil, "proofs.lock.json")
	_ = tlcrunner.CheckModelDrift(nil, nil, "proofs.lock.json")
	_ = tlcrunner.SelectAffectedModels(nil, tlcrunner.SelectOptions{})
	runner := &tlcrunner.Runner{RepoRoot: "."}
	_, _ = runner.Verify(context.Background(), tlcrunner.ModelArtifact{Name: "Ticket"})
}
`
		require.NoError(t, os.WriteFile(filepath.Join(root, "helpers_test.go"), []byte(src), 0o600))

		violations, err := formallock.CheckRepo(root)
		require.NoError(t, err)
		assert.Empty(t, violations)
	})
}

func TestFormallock_VerifyRequiresRealRunnerReceiver(t *testing.T) {
	t.Parallel()

	t.Run("local fixture Verify with real ModelArtifact is ignored", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		src := `//go:build formal

package spec_test

import (
	"context"
	"testing"

	"github.com/lonegunmanb/sofa/nib/tlcrunner"
)

type fixtureValidator struct{}

func (fixtureValidator) Verify(context.Context, tlcrunner.ModelArtifact) error { return nil }

func TestFormal_LocalFixtureVerify(t *testing.T) {
	var fixture fixtureValidator
	_ = fixture.Verify(context.Background(), tlcrunner.ModelArtifact{Name: "Ticket"})
}
`
		require.NoError(t, os.WriteFile(filepath.Join(root, "fixture_test.go"), []byte(src), 0o600))

		violations, err := formallock.CheckRepo(root)
		require.NoError(t, err)
		assert.Empty(t, violations)
	})

	importCases := []struct {
		name       string
		importLine string
		runnerType string
		modelType  string
	}{
		{name: "normal import", importLine: `"github.com/lonegunmanb/sofa/nib/tlcrunner"`, runnerType: "tlcrunner.Runner", modelType: "tlcrunner.ModelArtifact"},
		{name: "aliased import", importLine: `tr "github.com/lonegunmanb/sofa/nib/tlcrunner"`, runnerType: "tr.Runner", modelType: "tr.ModelArtifact"},
		{name: "dot import", importLine: `. "github.com/lonegunmanb/sofa/nib/tlcrunner"`, runnerType: "Runner", modelType: "ModelArtifact"},
	}
	for _, tc := range importCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			src := `//go:build formal

package spec_test

import (
	"context"
	"testing"

	` + tc.importLine + `
)

func TestFormal_ActualRunnerVerify(t *testing.T) {
	runner := &` + tc.runnerType + `{RepoRoot: "."}
	_, _ = runner.Verify(context.Background(), ` + tc.modelType + `{Name: "Ticket"})
}
`
			require.NoError(t, os.WriteFile(filepath.Join(root, tc.name+"_test.go"), []byte(src), 0o600))

			violations, err := formallock.CheckRepo(root)
			require.NoError(t, err)
			require.Len(t, violations, 1)
			assert.Equal(t, "TestFormal_ActualRunnerVerify", violations[0].Func)
		})
	}
}

func TestFormallock_LockAPIsResolvePackageAndReceiver(t *testing.T) {
	t.Parallel()

	negativeCases := []struct {
		name     string
		imports  string
		lockCall string
	}{
		{
			name:     "template Execute is not SmartRunner Execute",
			imports:  "\t\"text/template\"\n",
			lockCall: "\tvar tpl template.Template\n\t_ = tpl.Execute(nil, nil)\n",
		},
		{
			name:     "local LoadLock is not tlcrunner LoadLock",
			lockCall: "\tLoadLock(\"proofs.lock.json\")\n",
		},
	}
	for _, tc := range negativeCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			src := `//go:build formal

package spec_test

import (
	"context"
` + tc.imports + `	"testing"

	tr "github.com/lonegunmanb/sofa/nib/tlcrunner"
)

func LoadLock(string) {}

func TestFormal_UnrelatedLockLikeCall(t *testing.T) {
` + tc.lockCall + `	runner := &tr.Runner{RepoRoot: "."}
	_, _ = runner.Verify(context.Background(), tr.ModelArtifact{Name: "Ticket"})
}
`
			require.NoError(t, os.WriteFile(filepath.Join(root, tc.name+"_test.go"), []byte(src), 0o600))

			violations, err := formallock.CheckRepo(root)
			require.NoError(t, err)
			require.Len(t, violations, 1)
			assert.Equal(t, "TestFormal_UnrelatedLockLikeCall", violations[0].Func)
		})
	}

	realLockCases := []struct {
		name     string
		lockCall string
	}{
		{
			name:     "SmartRunner Execute",
			lockCall: "\tsmart := &tlcrunner.SmartRunner{}\n\t_, _ = smart.Execute(context.Background(), nil)\n",
		},
		{
			name:     "SelectAffectedModels",
			lockCall: "\t_ = tlcrunner.SelectAffectedModels(nil, tlcrunner.SelectOptions{})\n",
		},
		{
			name:     "LoadLock",
			lockCall: "\t_, _ = tlcrunner.LoadLock(\"proofs.lock.json\")\n",
		},
		{
			name:     "CheckDrift",
			lockCall: "\t_ = tlcrunner.CheckDrift(nil, nil, \"proofs.lock.json\")\n",
		},
		{
			name:     "CheckModelDrift",
			lockCall: "\t_ = tlcrunner.CheckModelDrift(nil, nil, \"proofs.lock.json\")\n",
		},
	}
	for _, tc := range realLockCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			src := `//go:build formal

package spec_test

import (
	"context"
	"testing"

	"github.com/lonegunmanb/sofa/nib/tlcrunner"
)

func TestFormal_RealLockAPI(t *testing.T) {
` + tc.lockCall + `	runner := &tlcrunner.Runner{RepoRoot: "."}
	_, _ = runner.Verify(context.Background(), tlcrunner.ModelArtifact{Name: "Ticket"})
}
`
			require.NoError(t, os.WriteFile(filepath.Join(root, tc.name+"_test.go"), []byte(src), 0o600))

			violations, err := formallock.CheckRepo(root)
			require.NoError(t, err)
			assert.Empty(t, violations)
		})
	}
}
