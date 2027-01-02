package main

import (
	"bytes"
	"testing"

	"github.com/lonegunmanb/r42/internal/cli"
	"github.com/stretchr/testify/assert"
)

func TestRunDispatchesNibExecutorBeforeCLI(t *testing.T) {
	t.Setenv("NIB_EXECUTOR_ENDPOINT", "")
	var stdout bytes.Buffer
	var stderr bytes.Buffer

	code := run(t.Context(), []string{"nib-executor", "--listen", ""}, nil, &stdout, &stderr, stubRuntime{})

	assert.NotEqual(t, cli.ExitSuccess, code)
	assert.Contains(t, stderr.String(), "nib-executor")
	assert.Contains(t, stderr.String(), "listen")
}

func TestRunHelpHidesNibExecutor(t *testing.T) {
	t.Parallel()
	var stdout bytes.Buffer
	var stderr bytes.Buffer

	code := run(t.Context(), []string{"--help"}, nil, &stdout, &stderr, stubRuntime{})

	assert.Equal(t, cli.ExitSuccess, code)
	assert.NotContains(t, stdout.String(), "nib-executor")
}

func TestRunNibExecutorHelpExitsSuccessfully(t *testing.T) {
	t.Parallel()
	var stdout bytes.Buffer
	var stderr bytes.Buffer

	code := run(t.Context(), []string{"nib-executor", "--help"}, nil, &stdout, &stderr, stubRuntime{})

	assert.Equal(t, cli.ExitSuccess, code)
	assert.Contains(t, stderr.String(), "-listen")
}
