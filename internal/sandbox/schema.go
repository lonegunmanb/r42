package sandbox

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/lonegunmanb/golden"
	"github.com/lonegunmanb/r42/internal/debuglog"
	"github.com/zclconf/go-cty/cty"
)

type SandboxBlock struct {
	*golden.BaseBlock
	Runtime          string            `hcl:"runtime"`
	Image            *string           `hcl:"image,optional"`
	Network          *string           `hcl:"network,optional"`
	MountBlocks      []MountBlock      `hcl:"mount,block"`
	ResourcesBlocks  []ResourcesBlock  `hcl:"resources,block"`
	ConstraintBlocks []ConstraintBlock `hcl:"constraint,block"`
	AffinityBlocks   []AffinityBlock   `hcl:"affinity,block"`

	planned Spec
}

type MountBlock struct {
	Source   *string `hcl:"source,optional"`
	Target   *string `hcl:"target,optional"`
	ReadOnly *bool   `hcl:"read_only,optional"`
}

type ResourcesBlock struct {
	CPUs   *string  `hcl:"cpus,optional"`
	Memory *string  `hcl:"memory,optional"`
	Device []string `hcl:"device,optional"`
}

type ConstraintBlock struct {
	Key    *string  `hcl:"key,optional"`
	Op     *string  `hcl:"op,optional"`
	Values []string `hcl:"values,optional"`
}

type AffinityBlock struct {
	Key    *string  `hcl:"key,optional"`
	Op     *string  `hcl:"op,optional"`
	Values []string `hcl:"values,optional"`
	Weight *int     `hcl:"weight,optional"`
}

var (
	_ golden.SingleValueBlock = (*SandboxBlock)(nil)
	_ golden.PlanBlock        = (*SandboxBlock)(nil)
)

func (*SandboxBlock) Type() string { return "" }

func (*SandboxBlock) BlockType() string { return "sandbox" }

func (*SandboxBlock) AddressLength() int { return 2 }

func (*SandboxBlock) CanExecutePrePlan() bool { return false }

func (b *SandboxBlock) ExecuteDuringPlan() error {
	return debuglog.PlanBlock(b.Context(), b.Address(), b.BlockType(), func() error {
		spec, err := b.resolveSpec()
		if err != nil {
			return err
		}
		b.planned = spec
		return nil
	})
}

func (b *SandboxBlock) SandboxSpec() Spec {
	return b.planned.Clone()
}

func (b *SandboxBlock) Value() cty.Value {
	image := ""
	if b.Image != nil {
		image = *b.Image
	}
	return cty.ObjectVal(map[string]cty.Value{
		"address": cty.StringVal(b.Address()),
		"kind":    cty.StringVal("sandbox"),
		"name":    cty.StringVal(b.Name()),
		"runtime": cty.StringVal(b.Runtime),
		"image":   cty.StringVal(image),
		"network": cty.StringVal(b.effectiveNetwork()),
	})
}

func (b *SandboxBlock) effectiveNetwork() string {
	if b.Network != nil {
		return *b.Network
	}
	if b.Runtime == "host" {
		return "host"
	}
	return "bridge"
}

func (b *SandboxBlock) resolveSpec() (Spec, error) {
	runtime := b.Runtime
	switch runtime {
	case "host", "podman", "docker", "nerdctl", "katacontainer", "gvisor":
	default:
		return Spec{}, errors.New("sandbox runtime must be one of host, podman, docker, nerdctl, katacontainer, or gvisor")
	}

	image := ""
	if runtime == "host" {
		if b.Image != nil {
			return Spec{}, errors.New("sandbox image is not allowed when runtime is host")
		}
	} else {
		if b.Image == nil || strings.TrimSpace(*b.Image) == "" {
			return Spec{}, fmt.Errorf("sandbox image is required when runtime is %s", runtime)
		}
		image = *b.Image
	}

	network, err := resolveSandboxNetwork(runtime, b.Network)
	if err != nil {
		return Spec{}, err
	}
	mounts, err := resolveSandboxMounts(runtime, b.MountBlocks)
	if err != nil {
		return Spec{}, err
	}
	resources, err := resolveSandboxResources(b.ResourcesBlocks)
	if err != nil {
		return Spec{}, err
	}
	constraints, err := resolveSandboxConstraints(b.ConstraintBlocks)
	if err != nil {
		return Spec{}, err
	}
	affinities, err := resolveSandboxAffinities(b.AffinityBlocks)
	if err != nil {
		return Spec{}, err
	}

	return Spec{
		Address:     b.Address(),
		Name:        b.Name(),
		Runtime:     runtime,
		Image:       image,
		Network:     network,
		Mounts:      mounts,
		Resources:   resources,
		Constraints: constraints,
		Affinities:  affinities,
		Implicit:    false,
	}, nil
}

func resolveSandboxNetwork(runtime string, explicit *string) (string, error) {
	if explicit != nil {
		switch *explicit {
		case "bridge", "none", "host":
		default:
			return "", errors.New("sandbox network must be one of bridge, none, or host")
		}
		if runtime == "host" && *explicit != "host" {
			return "", errors.New("sandbox network must be host when runtime is host")
		}
		return *explicit, nil
	}
	if runtime == "host" {
		return "host", nil
	}
	return "bridge", nil
}

func resolveSandboxMounts(runtime string, blocks []MountBlock) ([]MountSpec, error) {
	if runtime == "host" && len(blocks) > 0 {
		return nil, errors.New("sandbox mount is not allowed when runtime is host")
	}
	if len(blocks) == 0 {
		return nil, nil
	}

	targets := make(map[string]struct{}, len(blocks))
	mounts := make([]MountSpec, 0, len(blocks))
	for _, block := range blocks {
		if block.Source == nil || strings.TrimSpace(*block.Source) == "" {
			return nil, errors.New("sandbox mount source must not be empty")
		}
		if block.Target == nil || strings.TrimSpace(*block.Target) == "" {
			return nil, errors.New("sandbox mount target must not be empty")
		}
		if _, exists := targets[*block.Target]; exists {
			return nil, fmt.Errorf("sandbox mount target %q is duplicated", *block.Target)
		}
		targets[*block.Target] = struct{}{}
		readOnly := false
		if block.ReadOnly != nil {
			readOnly = *block.ReadOnly
		}
		mounts = append(mounts, MountSpec{Source: *block.Source, Target: *block.Target, ReadOnly: readOnly})
	}
	return mounts, nil
}

func resolveSandboxResources(blocks []ResourcesBlock) (*ResourcesSpec, error) {
	if len(blocks) > 1 {
		return nil, errors.New("sandbox must have at most one resources block")
	}
	if len(blocks) == 0 {
		return nil, nil
	}

	block := blocks[0]
	if block.CPUs != nil && strings.TrimSpace(*block.CPUs) == "" {
		return nil, errors.New("sandbox resources cpus must not be empty")
	}
	if block.Memory != nil && strings.TrimSpace(*block.Memory) == "" {
		return nil, errors.New("sandbox resources memory must not be empty")
	}
	for _, device := range block.Device {
		if strings.TrimSpace(device) == "" {
			return nil, errors.New("sandbox resources device must not contain empty values")
		}
	}

	result := &ResourcesSpec{Device: cloneStrings(block.Device)}
	if block.CPUs != nil {
		result.CPUs = *block.CPUs
	}
	if block.Memory != nil {
		result.Memory = *block.Memory
	}
	return result, nil
}

func resolveSandboxConstraints(blocks []ConstraintBlock) ([]ConstraintSpec, error) {
	if len(blocks) == 0 {
		return nil, nil
	}
	result := make([]ConstraintSpec, 0, len(blocks))
	for _, block := range blocks {
		key := optionalString(block.Key)
		op := optionalString(block.Op)
		if err := validateSandboxSelector("constraint", key, op, block.Values); err != nil {
			return nil, err
		}
		result = append(result, ConstraintSpec{Key: key, Op: op, Values: cloneStrings(block.Values)})
	}
	return result, nil
}

func resolveSandboxAffinities(blocks []AffinityBlock) ([]AffinitySpec, error) {
	if len(blocks) == 0 {
		return nil, nil
	}
	result := make([]AffinitySpec, 0, len(blocks))
	for _, block := range blocks {
		key := optionalString(block.Key)
		op := optionalString(block.Op)
		if err := validateSandboxSelector("affinity", key, op, block.Values); err != nil {
			return nil, err
		}
		weight := 1
		if block.Weight != nil {
			weight = *block.Weight
			if weight < 1 || weight > 100 {
				return nil, errors.New("sandbox affinity weight must be between 1 and 100")
			}
		}
		result = append(result, AffinitySpec{Key: key, Op: op, Values: cloneStrings(block.Values), Weight: weight})
	}
	return result, nil
}

func validateSandboxSelector(kind, key, op string, values []string) error {
	if strings.TrimSpace(key) == "" {
		return fmt.Errorf("sandbox %s key must not be empty", kind)
	}
	switch op {
	case "eq", "neq", "in", "not_in", "exists":
	default:
		return fmt.Errorf("sandbox %s op must be one of eq, neq, in, not_in, or exists", kind)
	}
	if op == "exists" {
		if len(values) != 0 {
			return fmt.Errorf("sandbox %s values must be empty when op is exists", kind)
		}
		return nil
	}
	if len(values) == 0 {
		return fmt.Errorf("sandbox %s values must not be empty when op is %s", kind, op)
	}
	return nil
}

func optionalString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func cloneStrings(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	return slices.Clone(values)
}
