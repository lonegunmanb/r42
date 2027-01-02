package sandbox

import (
	"slices"

	"github.com/lonegunmanb/r42/internal/config"
)

type Spec struct {
	Address     string
	Name        string
	Runtime     string
	Image       string
	Network     string
	Mounts      []MountSpec
	Resources   *ResourcesSpec
	Constraints []ConstraintSpec
	Affinities  []AffinitySpec
	Implicit    bool
}

type MountSpec struct {
	Source   string
	Target   string
	ReadOnly bool
}

type ResourcesSpec struct {
	CPUs   string
	Memory string
	Device []string
}

type ConstraintSpec struct {
	Key    string
	Op     string
	Values []string
}

type AffinitySpec struct {
	Key    string
	Op     string
	Values []string
	Weight int
}

func ImplicitHostSandboxSpec() Spec {
	return Spec{
		Address:  config.ImplicitHostSandboxAddress,
		Runtime:  "host",
		Network:  "host",
		Implicit: true,
	}
}

func (s Spec) Clone() Spec {
	result := s
	result.Mounts = slices.Clone(s.Mounts)
	if s.Resources != nil {
		resources := *s.Resources
		resources.Device = slices.Clone(s.Resources.Device)
		result.Resources = &resources
	}
	result.Constraints = slices.Clone(s.Constraints)
	for index := range result.Constraints {
		result.Constraints[index].Values = slices.Clone(s.Constraints[index].Values)
	}
	result.Affinities = slices.Clone(s.Affinities)
	for index := range result.Affinities {
		result.Affinities[index].Values = slices.Clone(s.Affinities[index].Values)
	}
	return result
}
