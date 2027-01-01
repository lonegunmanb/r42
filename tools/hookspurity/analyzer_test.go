package hookspurity

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/tools/go/analysis/analysistest"
)

func TestHookspurity_AnalyzerFixtures(t *testing.T) {
	t.Parallel()

	analysistest.Run(
		t,
		analysistest.TestData(),
		Analyzer,
		"r42/internal/actor/sample/domain",
		"r42/internal/actor/gen/sample",
		"r42/internal/phasegate/domain",
		"r42/internal/other",
	)
}

func TestHookspurity_Adversarial(t *testing.T) {
	// Probe 1: alias imports and nested closures are resolved through go/types in the fixture subtest.
	// Probe 2: ClassifyImportViolation enforces exact path boundaries for stdlib and nib trees.
	// Probe 3: sentinel error reassignment, range assignment, and address-taking are rejected in the fixture subtest.
	// Probe 4: target-package _test.go files are exempt in the fixture subtest.
	// Probe 5: the real singlechecker CLI fails on violations and exits 0 on a valid mini-module.
	t.Parallel()

	t.Run("probes 1 3 4 fixture boundaries", func(t *testing.T) {
		t.Parallel()

		analysistest.Run(
			t,
			analysistest.TestData(),
			Analyzer,
			"r42/internal/actor/sample/domain",
			"r42/internal/phasegate/domain",
		)
	})

	t.Run("probe 2 import path classification boundaries", func(t *testing.T) {
		t.Parallel()

		tests := []struct {
			importPath string
			want       string
		}{
			{importPath: "github.com/lonegunmanb/sofa/nib/model", want: ""},
			{importPath: "github.com/lonegunmanb/sofa/nib/protocol", want: ""},
			{importPath: "github.com/lonegunmanb/sofa/nib/brand", want: ""},
			{importPath: "net/url", want: ""},
			{importPath: "net/netip", want: ""},
			{importPath: "log/slog", want: ""},
			{importPath: "example.com/sync", want: ""},
			{importPath: "example.com/nib/clientkit", want: ""},
			{importPath: "sync", want: "HP001"},
			{importPath: "sync/atomic", want: "HP001"},
			{importPath: "golang.org/x/sync", want: "HP001"},
			{importPath: "golang.org/x/sync/errgroup", want: "HP001"},
			{importPath: "context", want: "HP002"},
			{importPath: "os", want: "HP002"},
			{importPath: "os/exec", want: "HP002"},
			{importPath: "net", want: "HP002"},
			{importPath: "net/http", want: "HP002"},
			{importPath: "io/fs", want: "HP002"},
			{importPath: "log", want: "HP002"},
			{importPath: "github.com/dapr/go-sdk", want: "HP002"},
			{importPath: "github.com/lonegunmanb/sofa/nib/blob/s3", want: "HP002"},
			{importPath: "github.com/lonegunmanb/sofa/nib/sandbox", want: "HP002"},
			{importPath: "github.com/lonegunmanb/sofa/nib/sandbox/runtime", want: "HP002"},
			{importPath: "github.com/lonegunmanb/sofa/nib/turnrt", want: "HP002"},
			{importPath: "github.com/lonegunmanb/sofa/nib/actorrt", want: "HP002"},
			{importPath: "github.com/lonegunmanb/sofa/nib/client", want: "HP002"},
			{importPath: "github.com/lonegunmanb/sofa/nib/actor/relay", want: "HP002"},
		}

		for _, tc := range tests {
			t.Run(tc.importPath, func(t *testing.T) {
				t.Parallel()

				assert.Equal(t, tc.want, ClassifyImportViolation(tc.importPath))
			})
		}
	})

	t.Run("probe 5 real cli positive and negative controls", func(t *testing.T) {
		t.Parallel()

		workDir := t.TempDir()
		binName := "hookspurity"
		if runtime.GOOS == "windows" {
			binName += ".exe"
		}
		binary := filepath.Join(workDir, binName)
		build := exec.Command("go", "build", "-o", binary, "./cmd/hookspurity")
		buildOutput, err := build.CombinedOutput()
		require.NoError(t, err, "build hookspurity CLI: %s", buildOutput)

		moduleDir := filepath.Join(workDir, "module")
		writeModuleFile(t, moduleDir, "go.mod", "module example.com/hookspuritymini\n\ngo 1.27.3\n")
		writeModuleFile(t, moduleDir, "internal/actor/bad/domain/bad.go", `package domain

import (
	"errors"
	_ "os"
	_ "sync"
	"time"
)

var ErrBad = errors.New("bad")
var global = []int{1}

type Service struct {
	Count int
	Items []string
}

func (s *Service) Write() {
	s.Count++
}

func trigger(ch chan int) {
	ch <- 1
	<-ch
	go func() {}()
	select {
	case <-ch:
	default:
	}
	_ = time.Now()
	ErrBad = nil
	_ = &ErrBad
}
`)
		writeModuleFile(t, moduleDir, "internal/phasegate/domain/valid.go", `package domain

import (
	"errors"
	_ "net/url"
	"time"
)

var ErrValid = errors.New("valid")

type Data struct {
	Values []string
}

func (d Data) Len() int {
	return len(d.Values)
}

func After(later, earlier time.Time) bool {
	return later.After(earlier)
}
`)

		negative := exec.Command(binary, "./internal/actor/bad/domain")
		negative.Dir = moduleDir
		var negativeStdout, negativeStderr bytes.Buffer
		negative.Stdout = &negativeStdout
		negative.Stderr = &negativeStderr
		err = negative.Run()
		require.Error(t, err, "violating package must fail; stdout=%s stderr=%s", negativeStdout.String(), negativeStderr.String())
		for _, code := range []string{"[HP001]", "[HP002]", "[HP003]", "[HP004]", "[HP005]"} {
			assert.Contains(t, negativeStderr.String(), code)
		}

		positive := exec.Command(binary, "./internal/phasegate/domain")
		positive.Dir = moduleDir
		var positiveStdout, positiveStderr bytes.Buffer
		positive.Stdout = &positiveStdout
		positive.Stderr = &positiveStderr
		err = positive.Run()
		require.NoError(t, err, "valid package must pass; stdout=%s stderr=%s", positiveStdout.String(), positiveStderr.String())
		assert.Empty(t, strings.TrimSpace(positiveStderr.String()))
	})
}

func writeModuleFile(t *testing.T, root, relPath, content string) {
	t.Helper()

	path := filepath.Join(root, filepath.FromSlash(relPath))
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}
