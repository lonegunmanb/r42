package config

import (
	"fmt"
	"sort"
	"strings"
)

const (
	ImplicitHostSandboxAddress = "sandbox.__implicit_host__"
	ImplicitCopilotAddress     = "harness.__implicit_copilot__"
	RootModuleScope            = "root"
)

type RefState string

const (
	RefUnset        RefState = ""
	RefExplicitNull RefState = "explicit_null"
	RefAddress      RefState = "address"
)

type OptionalRef struct {
	State   RefState `json:"state,omitempty"`
	Address string   `json:"address,omitempty"`
	Scope   string   `json:"scope,omitempty"`
}

type RootDefaultsCatalog struct {
	HarnessAddrs  []string `json:"harness_addrs,omitempty"`
	SandboxAddrs  []string `json:"sandbox_addrs,omitempty"`
	ProviderAddrs []string `json:"provider_addrs,omitempty"`
}

type ExecutionTargetRefs struct {
	Harness       OptionalRef
	Sandbox       OptionalRef
	ModelProvider OptionalRef
}

type ResolvedExecutionRefs struct {
	HarnessAddr       string
	SandboxAddr       string
	ModelProviderAddr string
}

type ResolvedPhaseRefs struct {
	HarnessAddr       string
	ModelProviderAddr string
	Model             string
}

type PhaseOverrideRefs struct {
	Harness       OptionalRef
	ModelProvider OptionalRef
	Model         string
}

func ResolveExecutionDefaults(root RootDefaultsCatalog, target ExecutionTargetRefs) (ResolvedExecutionRefs, error) {
	harnessAddr, err := resolveRequiredReference("harness", target.Harness, root.HarnessAddrs, ImplicitCopilotAddress)
	if err != nil {
		return ResolvedExecutionRefs{}, err
	}
	sandboxAddr, err := resolveRequiredReference("sandbox", target.Sandbox, root.SandboxAddrs, ImplicitHostSandboxAddress)
	if err != nil {
		return ResolvedExecutionRefs{}, err
	}
	providerAddr, err := resolveOptionalReference("model_provider", target.ModelProvider, root.ProviderAddrs)
	if err != nil {
		return ResolvedExecutionRefs{}, err
	}
	return ResolvedExecutionRefs{
		HarnessAddr:       harnessAddr,
		SandboxAddr:       sandboxAddr,
		ModelProviderAddr: providerAddr,
	}, nil
}

func ResolvePhaseOverride(parent ResolvedPhaseRefs, override PhaseOverrideRefs) ResolvedPhaseRefs {
	result := parent
	switch override.Harness.State {
	case RefExplicitNull:
		result.HarnessAddr = ""
	case RefAddress:
		result.HarnessAddr = override.Harness.Address
	}
	switch override.ModelProvider.State {
	case RefExplicitNull:
		result.ModelProviderAddr = ""
	case RefAddress:
		result.ModelProviderAddr = override.ModelProvider.Address
	}
	if override.Model != "" {
		result.Model = override.Model
	}
	return result
}

func resolveRequiredReference(dimension string, ref OptionalRef, candidates []string, implicit string) (string, error) {
	switch ref.State {
	case RefAddress:
		if strings.TrimSpace(ref.Address) == "" {
			return "", fmt.Errorf("%s reference address must not be empty", dimension)
		}
		return ref.Address, nil
	case RefExplicitNull:
		return "", fmt.Errorf("%s must be bound and cannot be explicitly null", dimension)
	case RefUnset:
		unique := uniqueSortedCandidates(candidates)
		switch len(unique) {
		case 0:
			return implicit, nil
		case 1:
			return unique[0], nil
		default:
			return "", fmt.Errorf(
				"%s must be explicitly specified when multiple %s blocks are declared: %s",
				dimension,
				dimension,
				strings.Join(unique, ", "),
			)
		}
	default:
		return "", fmt.Errorf("%s reference has unsupported state %q", dimension, ref.State)
	}
}

func resolveOptionalReference(dimension string, ref OptionalRef, candidates []string) (string, error) {
	switch ref.State {
	case RefAddress:
		if strings.TrimSpace(ref.Address) == "" {
			return "", fmt.Errorf("%s reference address must not be empty", dimension)
		}
		return ref.Address, nil
	case RefExplicitNull:
		return "", nil
	case RefUnset:
		unique := uniqueSortedCandidates(candidates)
		switch len(unique) {
		case 0:
			return "", nil
		case 1:
			return unique[0], nil
		default:
			return "", fmt.Errorf(
				"%s must be explicitly specified or set to null when multiple %s blocks are declared: %s",
				dimension,
				dimension,
				strings.Join(unique, ", "),
			)
		}
	default:
		return "", fmt.Errorf("%s reference has unsupported state %q", dimension, ref.State)
	}
}

func uniqueSortedCandidates(candidates []string) []string {
	seen := make(map[string]struct{}, len(candidates))
	result := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		if strings.TrimSpace(candidate) == "" {
			continue
		}
		if _, exists := seen[candidate]; exists {
			continue
		}
		seen[candidate] = struct{}{}
		result = append(result, candidate)
	}
	sort.Strings(result)
	return result
}
