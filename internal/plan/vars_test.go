package plan_test

import (
	"testing"

	"github.com/lonegunmanb/r42/internal/plan"
	"github.com/stretchr/testify/assert"
)

func TestMergeTieredVarsPrecedenceAndMonotonicSensitivity(t *testing.T) {
	t.Parallel()

	global := map[string]plan.VarValue{
		"a": {ValueJSON: "1"},
		"b": {ValueJSON: `"global"`, Sensitive: true},
		"c": {ValueJSON: `"global"`},
	}
	project := map[string]plan.VarValue{
		"a": {ValueJSON: "2"},
		"b": {ValueJSON: `"project"`},
		"d": {ValueJSON: `"project"`, Sensitive: true},
	}
	run := map[string]plan.VarValue{
		"a": {ValueJSON: "3"},
		"d": {ValueJSON: `"run"`},
		"e": {ValueJSON: `"run"`},
	}
	cliOverrides := map[string]plan.VarValue{
		"a": {ValueJSON: "4"},
		"e": {ValueJSON: `"cli"`, Sensitive: true},
	}

	merged := plan.MergeTieredVars(global, project, run, cliOverrides)

	assert.Equal(t, map[string]plan.VarValue{
		"a": {ValueJSON: "4"},
		"b": {ValueJSON: `"project"`, Sensitive: true},
		"c": {ValueJSON: `"global"`},
		"d": {ValueJSON: `"run"`, Sensitive: true},
		"e": {ValueJSON: `"cli"`, Sensitive: true},
	}, merged)
	assert.Equal(t, plan.VarValue{ValueJSON: "1"}, global["a"])
	assert.True(t, global["b"].Sensitive)
	assert.False(t, project["b"].Sensitive)

	empty := plan.MergeTieredVars(nil, nil, nil, nil)
	assert.NotNil(t, empty)
	assert.Empty(t, empty)
}

func TestBuildForkVarSetMergesOverridesMonotonically(t *testing.T) {
	t.Parallel()

	baseRunVars := map[string]plan.VarValue{
		"limit": {ValueJSON: "10"},
		"token": {ValueJSON: `"base-secret"`, Sensitive: true},
		"keep":  {ValueJSON: `"base"`},
	}
	forkOverrides := map[string]plan.VarValue{
		"limit": {ValueJSON: "20"},
		"token": {ValueJSON: `"fork-secret"`},
		"new":   {ValueJSON: `"fork"`, Sensitive: true},
	}

	forkVars := plan.BuildForkVarSet(baseRunVars, forkOverrides)

	assert.Equal(t, map[string]plan.VarValue{
		"limit": {ValueJSON: "20"},
		"token": {ValueJSON: `"fork-secret"`, Sensitive: true},
		"keep":  {ValueJSON: `"base"`},
		"new":   {ValueJSON: `"fork"`, Sensitive: true},
	}, forkVars)
	assert.True(t, baseRunVars["token"].Sensitive)
	assert.Equal(t, `"base-secret"`, baseRunVars["token"].ValueJSON)
}

func TestRedactVarPreviewMasksSensitiveValues(t *testing.T) {
	t.Parallel()

	vars := map[string]plan.VarValue{
		"token": {ValueJSON: `"super-secret"`, Sensitive: true},
		"limit": {ValueJSON: "42"},
		"text":  {ValueJSON: `"hello"`},
	}

	preview := plan.RedactVarPreview(vars)

	assert.Equal(t, map[string]string{
		"token": "<sensitive>",
		"limit": "42",
		"text":  `"hello"`,
	}, preview)
	assert.Equal(t, `"super-secret"`, vars["token"].ValueJSON)

	empty := plan.RedactVarPreview(nil)
	assert.NotNil(t, empty)
	assert.Empty(t, empty)
}
