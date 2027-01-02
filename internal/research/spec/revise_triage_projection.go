package spec

import (
	"errors"
	"fmt"
	"strings"

	r42config "github.com/lonegunmanb/r42/internal/config"
	"github.com/zclconf/go-cty/cty"
)

// ReviseTriageProviderProjection captures the plan-known portion of the
// revise_triage provider inheritance chain for deferred static research blocks
// and partially known dynamic research tasks.
type ReviseTriageProviderProjection struct {
	Enabled      bool                  `json:"enabled,omitempty"`
	ReviseTriage ProviderRefProjection `json:"revise_triage,omitempty"`
	QC           ProviderRefProjection `json:"qc,omitempty"`
	Research     ProviderRefProjection `json:"research,omitempty"`
}

// ProviderRefProjection classifies one provider reference in the inheritance
// chain without requiring the rest of the research block to be known.
type ProviderRefProjection struct {
	State   string `json:"state,omitempty"`
	Address string `json:"address,omitempty"`
	Kind    string `json:"kind,omitempty"`
	Scope   string `json:"scope,omitempty"`
}

const (
	providerRefUnset   = "unset"
	providerRefNull    = "null"
	providerRefAddress = "address"
	providerRefUnknown = "unknown"
	providerRefInvalid = "invalid"
)

// ExtractReviseTriageProviderProjection extracts the plan-known triage
// provider inheritance chain from a potentially partial research task value.
// It returns nil when triage presence itself is unknown or disabled.
func ExtractReviseTriageProviderProjection(task cty.Value) (*ReviseTriageProviderProjection, error) {
	unmarked, _ := task.UnmarkDeep()
	if isAbsentCtyValue(unmarked) || !unmarked.IsKnown() {
		return nil, nil
	}
	if unmarked.IsNull() || (!unmarked.Type().IsObjectType() && !unmarked.Type().IsMapType()) {
		return nil, nil
	}
	qc, hasQC := taskAttribute(unmarked, "qc")
	if !hasQC || qc.IsNull() {
		return nil, nil
	}
	qcUnmarked, _ := qc.UnmarkDeep()
	if isAbsentCtyValue(qcUnmarked) || !qcUnmarked.IsKnown() {
		return nil, nil
	}
	if qcUnmarked.IsNull() {
		return nil, nil
	}
	if !qcUnmarked.Type().IsObjectType() && !qcUnmarked.Type().IsMapType() {
		return nil, errors.New("qc must be an object")
	}
	revise, hasRevise := taskAttribute(qcUnmarked, "revise_triage")
	if !hasRevise || revise.IsNull() {
		return nil, nil
	}
	reviseUnmarked, _ := revise.UnmarkDeep()
	if isAbsentCtyValue(reviseUnmarked) || !reviseUnmarked.IsKnown() {
		return nil, nil
	}
	if reviseUnmarked.IsNull() {
		return nil, nil
	}
	if !reviseUnmarked.Type().IsObjectType() && !reviseUnmarked.Type().IsMapType() {
		return nil, errors.New("revise_triage must be an object")
	}
	if err := validateProjectedReviseTriageAttributes(reviseUnmarked); err != nil {
		return nil, err
	}

	projection := &ReviseTriageProviderProjection{
		Enabled:      true,
		ReviseTriage: classifyProviderRef(reviseUnmarked, "model_provider"),
		QC:           classifyProviderRef(qcUnmarked, "model_provider"),
		Research:     classifyProviderRef(unmarked, "model_provider"),
	}
	return projection, nil
}

func validateProjectedReviseTriageAttributes(revise cty.Value) error {
	if !revise.Type().IsObjectType() {
		return nil
	}
	for name := range revise.Type().AttributeTypes() {
		switch name {
		case "model_provider", "model", "reasoning_effort", "timeout", "max_output_tokens":
		case "enabled":
			return errors.New("revise_triage does not support enabled; omit the block to disable")
		default:
			return fmt.Errorf("revise_triage contains unsupported attribute %q", name)
		}
	}
	return nil
}

// ExtractDynamicReviseTriageProjections returns one projection per task element,
// using nil for tasks whose triage presence is not yet known.
func ExtractDynamicReviseTriageProjections(tasks cty.Value) ([]*ReviseTriageProviderProjection, error) {
	if isAbsentCtyValue(tasks) {
		return nil, nil
	}
	unmarked, _ := tasks.UnmarkDeep()
	if !unmarked.IsKnown() || unmarked.IsNull() {
		return nil, nil
	}
	if !unmarked.Type().IsListType() && !unmarked.Type().IsTupleType() {
		return nil, nil
	}
	result := make([]*ReviseTriageProviderProjection, 0, unmarked.LengthInt())
	iterator := unmarked.ElementIterator()
	for iterator.Next() {
		_, task := iterator.Element()
		projection, err := ExtractReviseTriageProviderProjection(task)
		if err != nil {
			return nil, err
		}
		result = append(result, projection)
	}
	return result, nil
}

func taskAttribute(object cty.Value, name string) (cty.Value, bool) {
	if isAbsentCtyValue(object) || !object.IsKnown() {
		return cty.NilVal, false
	}
	if object.Type().IsObjectType() {
		if _, exists := object.Type().AttributeTypes()[name]; !exists {
			return cty.NilVal, false
		}
		return object.GetAttr(name), true
	}
	if object.Type().IsMapType() {
		if object.IsNull() {
			return cty.NilVal, false
		}
		key := cty.StringVal(name)
		hasIndex := object.HasIndex(key)
		if !hasIndex.IsKnown() || !hasIndex.True() {
			return cty.NilVal, false
		}
		return object.Index(key), true
	}
	return cty.NilVal, false
}

func classifyProviderRef(object cty.Value, name string) ProviderRefProjection {
	value, ok := taskAttribute(object, name)
	if !ok {
		return ProviderRefProjection{State: providerRefUnset}
	}
	unmarked, _ := value.UnmarkDeep()
	if !unmarked.IsKnown() {
		return ProviderRefProjection{State: providerRefUnknown}
	}
	if unmarked.IsNull() {
		return ProviderRefProjection{State: providerRefNull}
	}
	address, kind, scope, ok := providerReferenceFromValue(unmarked)
	if !ok {
		if isProviderReferenceIndeterminate(unmarked) {
			return ProviderRefProjection{State: providerRefUnknown}
		}
		return ProviderRefProjection{State: providerRefInvalid}
	}
	return ProviderRefProjection{State: providerRefAddress, Address: address, Kind: kind, Scope: scope}
}

func providerReferenceFromValue(value cty.Value) (string, string, string, bool) {
	if !value.Type().IsObjectType() && !value.Type().IsMapType() {
		return "", "", "", false
	}
	attributes := value.AsValueMap()
	addressValue, ok := attributes["address"]
	if !ok {
		return "", "", "", false
	}
	addressUnmarked, _ := addressValue.UnmarkDeep()
	if !addressUnmarked.IsKnown() || addressUnmarked.IsNull() || !addressUnmarked.Type().Equals(cty.String) {
		return "", "", "", false
	}
	kindValue, ok := attributes["kind"]
	if !ok {
		return "", "", "", false
	}
	kindUnmarked, _ := kindValue.UnmarkDeep()
	if !kindUnmarked.IsKnown() || kindUnmarked.IsNull() || !kindUnmarked.Type().Equals(cty.String) {
		return "", "", "", false
	}
	scope := ""
	if scopeValue, exists := attributes["scope"]; exists {
		scopeUnmarked, _ := scopeValue.UnmarkDeep()
		if scopeUnmarked.IsKnown() && !scopeUnmarked.IsNull() && scopeUnmarked.Type().Equals(cty.String) {
			scope = scopeUnmarked.AsString()
		}
	}
	return addressUnmarked.AsString(), kindUnmarked.AsString(), scope, true
}

func isProviderReferenceIndeterminate(value cty.Value) bool {
	if !value.Type().IsObjectType() && !value.Type().IsMapType() {
		return false
	}
	attributes := value.AsValueMap()
	for _, name := range []string{"address", "kind", "scope"} {
		field, exists := attributes[name]
		if !exists {
			continue
		}
		unmarked, _ := field.UnmarkDeep()
		if !unmarked.IsKnown() {
			return true
		}
	}
	return false
}

func (p *ReviseTriageProviderProjection) ValidatePhase1() error {
	if p == nil || !p.Enabled {
		return nil
	}
	for _, ref := range []ProviderRefProjection{p.ReviseTriage, p.QC, p.Research} {
		switch ref.State {
		case "", providerRefUnset:
			continue
		case providerRefNull:
			return errors.New("revise_triage model_provider cannot be explicitly null")
		case providerRefAddress:
			if ref.Kind != "provider" || !strings.HasPrefix(ref.Address, "model_provider.") || len(ref.Address) <= len("model_provider.") {
				return fmt.Errorf("revise_triage model_provider must reference a model_provider, got %q", ref.Address)
			}
			return nil
		case providerRefUnknown:
			return nil
		case providerRefInvalid:
			return errors.New("revise_triage model_provider must be a provider reference")
		default:
			return fmt.Errorf("revise_triage model_provider reference has unsupported state %q", ref.State)
		}
	}
	return nil
}

// EffectiveKnownRef returns the first consulted provider reference in the
// inheritance chain. The boolean reports whether the reference can be resolved
// during Post-Root-Plan; unknown references defer resolution until apply time.
func (p *ReviseTriageProviderProjection) EffectiveKnownRef() (r42config.OptionalRef, bool, error) {
	if p == nil || !p.Enabled {
		return r42config.OptionalRef{State: r42config.RefUnset}, true, nil
	}
	for _, ref := range []ProviderRefProjection{p.ReviseTriage, p.QC, p.Research} {
		switch ref.State {
		case "", providerRefUnset:
			continue
		case providerRefNull:
			return r42config.OptionalRef{State: r42config.RefExplicitNull}, true, nil
		case providerRefAddress:
			return r42config.OptionalRef{State: r42config.RefAddress, Address: ref.Address, Scope: ref.Scope}, true, nil
		case providerRefUnknown:
			return r42config.OptionalRef{}, false, nil
		case providerRefInvalid:
			return r42config.OptionalRef{}, true, errors.New("revise_triage model_provider must be a provider reference")
		default:
			return r42config.OptionalRef{}, true, fmt.Errorf("revise_triage model_provider reference has unsupported state %q", ref.State)
		}
	}
	return r42config.OptionalRef{State: r42config.RefUnset}, true, nil
}
