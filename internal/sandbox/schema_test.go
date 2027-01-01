package sandbox_test

import (
	"sync"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/hashicorp/hcl/v2/hclwrite"
	"github.com/lonegunmanb/golden"
	"github.com/lonegunmanb/r42/internal/config"
	"github.com/lonegunmanb/r42/internal/sandbox"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type sandboxTestConfig struct {
	*golden.BaseConfig
}

var registerSandboxBlock sync.Once

func TestSandboxBlockContract(t *testing.T) {
	t.Parallel()

	block := new(sandbox.SandboxBlock)
	assert.Empty(t, block.Type())
	assert.Equal(t, "sandbox", block.BlockType())
	assert.Equal(t, 2, block.AddressLength())
	assert.False(t, block.CanExecutePrePlan())
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestSandboxBlockPlansAllRuntimes(t *testing.T) {
	registerSandboxBlock.Do(func() { golden.RegisterBlock(new(sandbox.SandboxBlock)) })

	tests := []struct {
		name        string
		body        string
		wantRuntime string
		wantImage   string
		wantNetwork string
	}{
		{
			name:        "host runtime defaults network to host",
			body:        `runtime = "host"`,
			wantRuntime: "host",
			wantNetwork: "host",
		},
		{
			name:        "host runtime accepts explicit host network",
			body:        "runtime = \"host\"\nnetwork = \"host\"",
			wantRuntime: "host",
			wantNetwork: "host",
		},
		{
			name:        "podman runtime defaults network to bridge",
			body:        "runtime = \"podman\"\nimage = \"registry.example.test/agent:latest\"",
			wantRuntime: "podman",
			wantImage:   "registry.example.test/agent:latest",
			wantNetwork: "bridge",
		},
		{
			name:        "docker runtime keeps explicit none network",
			body:        "runtime = \"docker\"\nimage = \"agent:1\"\nnetwork = \"none\"",
			wantRuntime: "docker",
			wantImage:   "agent:1",
			wantNetwork: "none",
		},
		{
			name:        "nerdctl runtime keeps explicit host network",
			body:        "runtime = \"nerdctl\"\nimage = \"agent:2\"\nnetwork = \"host\"",
			wantRuntime: "nerdctl",
			wantImage:   "agent:2",
			wantNetwork: "host",
		},
		{
			name:        "katacontainer runtime defaults network to bridge",
			body:        "runtime = \"katacontainer\"\nimage = \"agent:3\"",
			wantRuntime: "katacontainer",
			wantImage:   "agent:3",
			wantNetwork: "bridge",
		},
		{
			name:        "gvisor runtime keeps explicit bridge network",
			body:        "runtime = \"gvisor\"\nimage = \"agent:4\"\nnetwork = \"bridge\"",
			wantRuntime: "gvisor",
			wantImage:   "agent:4",
			wantNetwork: "bridge",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := parseSandboxConfig(t, "sandbox \"primary\" {\n"+tc.body+"\n}\n")
			require.NoError(t, cfg.RunPlan())

			blocks := golden.Blocks[*sandbox.SandboxBlock](cfg)
			require.Len(t, blocks, 1)
			block := blocks[0]

			spec := block.SandboxSpec()
			assert.Equal(t, "sandbox.primary", spec.Address)
			assert.Equal(t, "primary", spec.Name)
			assert.Equal(t, tc.wantRuntime, spec.Runtime)
			assert.Equal(t, tc.wantImage, spec.Image)
			assert.Equal(t, tc.wantNetwork, spec.Network)
			assert.False(t, spec.Implicit)
			assert.Empty(t, spec.Mounts)
			assert.Nil(t, spec.Resources)
			assert.Empty(t, spec.Constraints)
			assert.Empty(t, spec.Affinities)

			value := block.Value()
			assert.Equal(t, "sandbox.primary", value.GetAttr("address").AsString())
			assert.Equal(t, "sandbox", value.GetAttr("kind").AsString())
			assert.Equal(t, "primary", value.GetAttr("name").AsString())
			assert.Equal(t, tc.wantRuntime, value.GetAttr("runtime").AsString())
			assert.Equal(t, tc.wantImage, value.GetAttr("image").AsString())
			assert.Equal(t, tc.wantNetwork, value.GetAttr("network").AsString())

			exported := cfg.EvalContext().Variables["sandbox"].GetAttr("primary")
			assert.Equal(t, tc.wantRuntime, exported.GetAttr("runtime").AsString())
		})
	}
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestSandboxBlockPlansNestedBlocks(t *testing.T) {
	registerSandboxBlock.Do(func() { golden.RegisterBlock(new(sandbox.SandboxBlock)) })

	cfg := parseSandboxConfig(t, `
sandbox "full" {
  runtime = "docker"
  image   = "registry.example.test/agent:1"
  network = "none"

  mount {
    source    = "/host/src"
    target    = "/work/src"
    read_only = true
  }

  mount {
    source    = "/host/out"
    target    = "/work/out"
    read_only = false
  }

  resources {
    cpus   = "2"
    memory = "4Gi"
    device = ["/dev/kvm", "/dev/fuse"]
  }

  constraint {
    key    = "zone"
    op     = "in"
    values = ["a", "b"]
  }

  constraint {
    key = "gpu"
    op  = "exists"
  }

  affinity {
    key    = "zone"
    op     = "eq"
    values = ["a"]
  }

  affinity {
    key    = "rack"
    op     = "exists"
    weight = 100
  }
}
`)
	require.NoError(t, cfg.RunPlan())
	blocks := golden.Blocks[*sandbox.SandboxBlock](cfg)
	require.Len(t, blocks, 1)

	spec := blocks[0].SandboxSpec()
	assert.Equal(t, "none", spec.Network)
	require.Len(t, spec.Mounts, 2)
	assert.Equal(t, sandbox.MountSpec{Source: "/host/src", Target: "/work/src", ReadOnly: true}, spec.Mounts[0])
	assert.Equal(t, sandbox.MountSpec{Source: "/host/out", Target: "/work/out", ReadOnly: false}, spec.Mounts[1])

	require.NotNil(t, spec.Resources)
	assert.Equal(t, "2", spec.Resources.CPUs)
	assert.Equal(t, "4Gi", spec.Resources.Memory)
	assert.Equal(t, []string{"/dev/kvm", "/dev/fuse"}, spec.Resources.Device)

	require.Len(t, spec.Constraints, 2)
	assert.Equal(t, sandbox.ConstraintSpec{Key: "zone", Op: "in", Values: []string{"a", "b"}}, spec.Constraints[0])
	assert.Equal(t, sandbox.ConstraintSpec{Key: "gpu", Op: "exists"}, spec.Constraints[1])

	require.Len(t, spec.Affinities, 2)
	assert.Equal(t, sandbox.AffinitySpec{Key: "zone", Op: "eq", Values: []string{"a"}, Weight: 1}, spec.Affinities[0])
	assert.Equal(t, sandbox.AffinitySpec{Key: "rack", Op: "exists", Weight: 100}, spec.Affinities[1])
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestSandboxBlockPlansEmptyResourcesAndMinimalAffinityWeight(t *testing.T) {
	registerSandboxBlock.Do(func() { golden.RegisterBlock(new(sandbox.SandboxBlock)) })

	cfg := parseSandboxConfig(t, `
sandbox "minimal" {
  runtime = "podman"
  image   = "agent:1"

  resources {}

  affinity {
    key    = "rack"
    op     = "eq"
    values = ["r1"]
    weight = 1
  }
}
`)
	require.NoError(t, cfg.RunPlan())
	blocks := golden.Blocks[*sandbox.SandboxBlock](cfg)
	require.Len(t, blocks, 1)

	spec := blocks[0].SandboxSpec()
	require.NotNil(t, spec.Resources)
	assert.Empty(t, spec.Resources.CPUs)
	assert.Empty(t, spec.Resources.Memory)
	assert.Empty(t, spec.Resources.Device)
	require.Len(t, spec.Affinities, 1)
	assert.Equal(t, 1, spec.Affinities[0].Weight)
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestSandboxBlockRejectsInvalidSchemaValues(t *testing.T) {
	registerSandboxBlock.Do(func() { golden.RegisterBlock(new(sandbox.SandboxBlock)) })

	tests := []struct {
		name    string
		body    string
		wantErr string
	}{
		{
			name:    "missing runtime",
			body:    `image = "agent:1"`,
			wantErr: "runtime",
		},
		{
			name:    "unknown runtime",
			body:    `runtime = "lxc"`,
			wantErr: "sandbox runtime must be one of host, podman, docker, nerdctl, katacontainer, or gvisor",
		},
		{
			name:    "host runtime rejects image",
			body:    "runtime = \"host\"\nimage = \"agent:1\"",
			wantErr: "sandbox image is not allowed when runtime is host",
		},
		{
			name:    "host runtime rejects bridge network",
			body:    "runtime = \"host\"\nnetwork = \"bridge\"",
			wantErr: "sandbox network must be host when runtime is host",
		},
		{
			name:    "host runtime rejects none network",
			body:    "runtime = \"host\"\nnetwork = \"none\"",
			wantErr: "sandbox network must be host when runtime is host",
		},
		{
			name:    "container runtime rejects unknown network",
			body:    "runtime = \"docker\"\nimage = \"agent:1\"\nnetwork = \"overlay\"",
			wantErr: "sandbox network must be one of bridge, none, or host",
		},
		{
			name:    "container runtime requires image",
			body:    `runtime = "docker"`,
			wantErr: "sandbox image is required when runtime is docker",
		},
		{
			name:    "container runtime rejects blank image",
			body:    "runtime = \"podman\"\nimage = \"  \"",
			wantErr: "sandbox image is required when runtime is podman",
		},
		{
			name:    "host runtime rejects mounts",
			body:    "runtime = \"host\"\nmount {\nsource = \"/host\"\ntarget = \"/work\"\n}",
			wantErr: "sandbox mount is not allowed when runtime is host",
		},
		{
			name:    "mount requires source",
			body:    "runtime = \"docker\"\nimage = \"agent:1\"\nmount { target = \"/work\" }",
			wantErr: "sandbox mount source must not be empty",
		},
		{
			name:    "mount requires target",
			body:    "runtime = \"docker\"\nimage = \"agent:1\"\nmount { source = \"/host\" }",
			wantErr: "sandbox mount target must not be empty",
		},
		{
			name:    "mount rejects blank source",
			body:    "runtime = \"docker\"\nimage = \"agent:1\"\nmount {\nsource = \" \"\ntarget = \"/work\"\n}",
			wantErr: "sandbox mount source must not be empty",
		},
		{
			name:    "mount rejects duplicate target",
			body:    "runtime = \"docker\"\nimage = \"agent:1\"\nmount {\nsource = \"/a\"\ntarget = \"/data\"\n}\nmount {\nsource = \"/b\"\ntarget = \"/data\"\n}",
			wantErr: `sandbox mount target "/data" is duplicated`,
		},
		{
			name:    "at most one resources block",
			body:    "runtime = \"docker\"\nimage = \"agent:1\"\nresources {}\nresources {}",
			wantErr: "sandbox must have at most one resources block",
		},
		{
			name:    "resources cpus must not be empty",
			body:    "runtime = \"docker\"\nimage = \"agent:1\"\nresources { cpus = \"\" }",
			wantErr: "sandbox resources cpus must not be empty",
		},
		{
			name:    "resources memory must not be empty",
			body:    "runtime = \"docker\"\nimage = \"agent:1\"\nresources { memory = \"  \" }",
			wantErr: "sandbox resources memory must not be empty",
		},
		{
			name:    "resources device must not contain empty values",
			body:    "runtime = \"docker\"\nimage = \"agent:1\"\nresources { device = [\"\"] }",
			wantErr: "sandbox resources device must not contain empty values",
		},
		{
			name:    "constraint requires key",
			body:    "runtime = \"docker\"\nimage = \"agent:1\"\nconstraint {\nop = \"eq\"\nvalues = [\"a\"]\n}",
			wantErr: "sandbox constraint key must not be empty",
		},
		{
			name:    "constraint rejects invalid op",
			body:    "runtime = \"docker\"\nimage = \"agent:1\"\nconstraint {\nkey = \"k\"\nop = \"like\"\nvalues = [\"a\"]\n}",
			wantErr: "sandbox constraint op must be one of eq, neq, in, not_in, or exists",
		},
		{
			name:    "constraint rejects values with exists",
			body:    "runtime = \"docker\"\nimage = \"agent:1\"\nconstraint {\nkey = \"k\"\nop = \"exists\"\nvalues = [\"a\"]\n}",
			wantErr: "sandbox constraint values must be empty when op is exists",
		},
		{
			name:    "constraint requires values for non exists ops",
			body:    "runtime = \"docker\"\nimage = \"agent:1\"\nconstraint {\nkey = \"k\"\nop = \"eq\"\n}",
			wantErr: "sandbox constraint values must not be empty when op is eq",
		},
		{
			name:    "affinity requires key",
			body:    "runtime = \"docker\"\nimage = \"agent:1\"\naffinity {\nop = \"eq\"\nvalues = [\"a\"]\n}",
			wantErr: "sandbox affinity key must not be empty",
		},
		{
			name:    "affinity rejects invalid op",
			body:    "runtime = \"docker\"\nimage = \"agent:1\"\naffinity {\nkey = \"k\"\nop = \"like\"\nvalues = [\"a\"]\n}",
			wantErr: "sandbox affinity op must be one of eq, neq, in, not_in, or exists",
		},
		{
			name:    "affinity rejects values with exists",
			body:    "runtime = \"docker\"\nimage = \"agent:1\"\naffinity {\nkey = \"k\"\nop = \"exists\"\nvalues = [\"a\"]\n}",
			wantErr: "sandbox affinity values must be empty when op is exists",
		},
		{
			name:    "affinity requires values for non exists ops",
			body:    "runtime = \"docker\"\nimage = \"agent:1\"\naffinity {\nkey = \"k\"\nop = \"not_in\"\n}",
			wantErr: "sandbox affinity values must not be empty when op is not_in",
		},
		{
			name:    "affinity weight below range",
			body:    "runtime = \"docker\"\nimage = \"agent:1\"\naffinity {\nkey = \"k\"\nop = \"eq\"\nvalues = [\"a\"]\nweight = 0\n}",
			wantErr: "sandbox affinity weight must be between 1 and 100",
		},
		{
			name:    "affinity weight above range",
			body:    "runtime = \"docker\"\nimage = \"agent:1\"\naffinity {\nkey = \"k\"\nop = \"eq\"\nvalues = [\"a\"]\nweight = 101\n}",
			wantErr: "sandbox affinity weight must be between 1 and 100",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := parseSandboxConfig(t, "sandbox \"invalid\" {\n"+tc.body+"\n}\n")
			err := cfg.RunPlan()
			require.Error(t, err)
			assert.ErrorContains(t, err, tc.wantErr)
		})
	}
}

//nolint:paralleltest // Golden's block registry is process-global.
func TestSandboxSpecAndImplicitAreDefensivelyCloned(t *testing.T) {
	registerSandboxBlock.Do(func() { golden.RegisterBlock(new(sandbox.SandboxBlock)) })

	cfg := parseSandboxConfig(t, `
sandbox "cloned" {
  runtime = "docker"
  image   = "agent:1"
  mount {
    source = "/host/src"
    target = "/work/src"
  }
  resources {
    cpus   = "2"
    device = ["/dev/kvm"]
  }
  constraint {
    key    = "zone"
    op     = "eq"
    values = ["a"]
  }
  affinity {
    key    = "zone"
    op     = "eq"
    values = ["a"]
  }
}
`)
	require.NoError(t, cfg.RunPlan())
	blocks := golden.Blocks[*sandbox.SandboxBlock](cfg)
	require.Len(t, blocks, 1)
	block := blocks[0]

	original := block.SandboxSpec()
	cloned := block.SandboxSpec()
	cloned.Mounts[0].Source = "mutated"
	cloned.Resources.CPUs = "mutated"
	cloned.Resources.Device[0] = "mutated"
	cloned.Constraints[0].Key = "mutated"
	cloned.Constraints[0].Values[0] = "mutated"
	cloned.Affinities[0].Key = "mutated"
	cloned.Affinities[0].Values[0] = "mutated"

	fresh := block.SandboxSpec()
	assert.Equal(t, original, fresh)
	assert.Equal(t, "/host/src", fresh.Mounts[0].Source)
	assert.Equal(t, "2", fresh.Resources.CPUs)
	assert.Equal(t, "/dev/kvm", fresh.Resources.Device[0])
	assert.Equal(t, "zone", fresh.Constraints[0].Key)
	assert.Equal(t, "a", fresh.Constraints[0].Values[0])
	assert.Equal(t, "zone", fresh.Affinities[0].Key)
	assert.Equal(t, "a", fresh.Affinities[0].Values[0])

	implicit := sandbox.ImplicitHostSandboxSpec()
	assert.Equal(t, config.ImplicitHostSandboxAddress, implicit.Address)
	assert.Equal(t, "host", implicit.Runtime)
	assert.Equal(t, "host", implicit.Network)
	assert.True(t, implicit.Implicit)
	assert.Empty(t, implicit.Image)

	source := sandbox.Spec{
		Address:     "sandbox.source",
		Resources:   &sandbox.ResourcesSpec{CPUs: "1", Device: []string{"/dev/a"}},
		Mounts:      []sandbox.MountSpec{{Source: "s", Target: "t"}},
		Constraints: []sandbox.ConstraintSpec{{Key: "k", Op: "eq", Values: []string{"v"}}},
		Affinities:  []sandbox.AffinitySpec{{Key: "k", Op: "eq", Values: []string{"v"}, Weight: 1}},
	}
	independent := source.Clone()
	independent.Address = "mutated"
	independent.Mounts[0].Source = "mutated"
	independent.Resources.CPUs = "mutated"
	independent.Resources.Device[0] = "mutated"
	independent.Constraints[0].Values[0] = "mutated"
	independent.Affinities[0].Values[0] = "mutated"

	assert.Equal(t, "sandbox.source", source.Address)
	assert.Equal(t, "s", source.Mounts[0].Source)
	assert.Equal(t, "1", source.Resources.CPUs)
	assert.Equal(t, "/dev/a", source.Resources.Device[0])
	assert.Equal(t, "v", source.Constraints[0].Values[0])
	assert.Equal(t, "v", source.Affinities[0].Values[0])

	empty := sandbox.Spec{}
	assert.Equal(t, empty, empty.Clone())
}

func parseSandboxConfig(t *testing.T, source string) *sandboxTestConfig {
	t.Helper()

	syntaxFile, diagnostics := hclsyntax.ParseConfig([]byte(source), "sandbox.r42", hcl.InitialPos)
	require.False(t, diagnostics.HasErrors(), diagnostics.Error())
	writeFile, diagnostics := hclwrite.ParseConfig([]byte(source), "sandbox.r42", hcl.InitialPos)
	require.False(t, diagnostics.HasErrors(), diagnostics.Error())
	body, ok := syntaxFile.Body.(*hclsyntax.Body)
	require.True(t, ok)

	cfg := &sandboxTestConfig{BaseConfig: golden.NewBasicConfig("", "r42", "r42", nil, nil, nil)}
	err := golden.InitConfig(cfg, golden.AsHclBlocks(body.Blocks, writeFile.Body().Blocks()))
	require.NoError(t, err)
	return cfg
}
