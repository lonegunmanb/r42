package brand_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	nibbrand "github.com/lonegunmanb/sofa/nib/brand"

	"github.com/lonegunmanb/r42/internal/brand"
)

func TestDefaultR42BrandContract(t *testing.T) {
	t.Parallel()

	cfg := brand.DefaultR42()
	want := nibbrand.Config{
		AppName:          "r42",
		PubSubName:       "r42-pubsub",
		EventTopicPrefix: "r42",
		EnvVarPrefix:     "R42_VAR_",
		PlanExtension:    ".r42plan",
		ToolPrefix:       "r42_",
		ContainerRootDir: "/.r42",
	}
	require.Equal(t, want, cfg)

	fields := []struct {
		name  string
		value string
	}{
		{name: "AppName", value: cfg.AppName},
		{name: "PubSubName", value: cfg.PubSubName},
		{name: "EventTopicPrefix", value: cfg.EventTopicPrefix},
		{name: "EnvVarPrefix", value: cfg.EnvVarPrefix},
		{name: "PlanExtension", value: cfg.PlanExtension},
		{name: "ToolPrefix", value: cfg.ToolPrefix},
		{name: "ContainerRootDir", value: cfg.ContainerRootDir},
	}
	for _, field := range fields {
		assert.NotEmpty(t, field.value, "%s must be non-empty", field.name)
		assert.NotContains(t, strings.ToLower(field.value), "sofa", "%s must not contain sofa", field.name)
		assert.NotContains(t, strings.ToLower(field.value), "nib", "%s must not contain nib", field.name)
	}

	assert.Equal(t, cfg, cfg.WithDefaults(), "WithDefaults must not change DefaultR42")
	assert.Equal(t, cfg, cfg.WithDefaults().WithDefaults(), "WithDefaults must be idempotent")
	assert.Equal(t, "r42.worker.events", cfg.WorkerEventsTopic())
}
