package harness

import (
	"maps"

	"github.com/lonegunmanb/r42/internal/config"
)

type Spec struct {
	Address        string
	Name           string
	Source         string
	Version        string
	Signature      string
	SigningKey     string
	EnvRefs        map[string]string
	Options        map[string]any
	LocalDiscovery bool
	Implicit       bool
}

func ImplicitCopilotHarnessSpec() Spec {
	return Spec{
		Address:        config.ImplicitCopilotAddress,
		Name:           "copilot",
		LocalDiscovery: true,
		Implicit:       true,
	}
}

func (s Spec) Clone() Spec {
	result := s
	result.EnvRefs = maps.Clone(s.EnvRefs)
	result.Options = cloneJSONMap(s.Options)
	return result
}

func cloneJSONMap(values map[string]any) map[string]any {
	if values == nil {
		return nil
	}
	result := make(map[string]any, len(values))
	for key, value := range values {
		result[key] = cloneJSONValue(value)
	}
	return result
}

func cloneJSONValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		return cloneJSONMap(typed)
	case []any:
		result := make([]any, len(typed))
		for index, item := range typed {
			result[index] = cloneJSONValue(item)
		}
		return result
	default:
		return value
	}
}
