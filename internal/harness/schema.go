package harness

import (
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/lonegunmanb/golden"
	"github.com/lonegunmanb/r42/internal/debuglog"
	"github.com/zclconf/go-cty/cty"
)

type HarnessBlock struct {
	*golden.BaseBlock
	Source     *string   `hcl:"source,optional"`
	Version    *string   `hcl:"version,optional"`
	Signature  *string   `hcl:"signature,optional"`
	SigningKey *string   `hcl:"signing_key,optional"`
	EnvRefs    cty.Value `hcl:"env_refs,optional"`
	Options    cty.Value `hcl:"options,optional"`

	planned Spec
}

var (
	_ golden.SingleValueBlock = (*HarnessBlock)(nil)
	_ golden.PlanBlock        = (*HarnessBlock)(nil)
)

func (*HarnessBlock) Type() string { return "" }

func (*HarnessBlock) BlockType() string { return "harness" }

func (*HarnessBlock) AddressLength() int { return 2 }

func (*HarnessBlock) CanExecutePrePlan() bool { return false }

func (b *HarnessBlock) ExecuteDuringPlan() error {
	return debuglog.PlanBlock(b.Context(), b.Address(), b.BlockType(), func() error {
		spec, err := b.resolveSpec()
		if err != nil {
			return err
		}
		b.planned = spec
		return nil
	})
}

func (b *HarnessBlock) HarnessSpec() Spec {
	return b.planned.Clone()
}

func (b *HarnessBlock) Value() cty.Value {
	source := optionalString(b.Source)
	version := optionalString(b.Version)
	signature := "auto"
	if b.Signature != nil {
		signature = *b.Signature
	}
	return cty.ObjectVal(map[string]cty.Value{
		"address":         cty.StringVal(b.Address()),
		"kind":            cty.StringVal("harness"),
		"name":            cty.StringVal(b.Name()),
		"source":          cty.StringVal(source),
		"version":         cty.StringVal(version),
		"signature":       cty.StringVal(signature),
		"local_discovery": cty.BoolVal(b.Source == nil && b.Version == nil),
	})
}

func (b *HarnessBlock) resolveSpec() (Spec, error) {
	source := optionalString(b.Source)
	version := optionalString(b.Version)
	localDiscovery := false
	switch {
	case b.Source == nil && b.Version == nil:
		localDiscovery = true
	case b.Source == nil || b.Version == nil:
		return Spec{}, errors.New("harness source and version must be provided together")
	case strings.TrimSpace(source) == "":
		return Spec{}, errors.New("harness source must not be empty")
	case strings.TrimSpace(version) == "":
		return Spec{}, errors.New("harness version must not be empty")
	}

	signature := "auto"
	if b.Signature != nil {
		signature = *b.Signature
	}
	switch signature {
	case "auto", "attestation", "pgp", "none":
	default:
		return Spec{}, errors.New("harness signature must be one of auto, attestation, pgp, or none")
	}

	signingKey := ""
	if b.SigningKey != nil {
		signingKey = *b.SigningKey
		if strings.TrimSpace(signingKey) == "" {
			return Spec{}, errors.New("harness signing_key must not be empty")
		}
		switch signature {
		case "none", "attestation":
			return Spec{}, fmt.Errorf("harness signing_key is not allowed with signature %q", signature)
		}
	} else if signature == "pgp" {
		return Spec{}, errors.New("harness signing_key is required when signature is pgp")
	}

	envRefs, err := decodeHarnessEnvRefs(b.EnvRefs)
	if err != nil {
		return Spec{}, err
	}
	options, err := decodeHarnessOptions(b.Options)
	if err != nil {
		return Spec{}, err
	}

	return Spec{
		Address:        b.Address(),
		Name:           b.Name(),
		Source:         source,
		Version:        version,
		Signature:      signature,
		SigningKey:     signingKey,
		EnvRefs:        envRefs,
		Options:        options,
		LocalDiscovery: localDiscovery,
	}, nil
}

func decodeHarnessEnvRefs(value cty.Value) (map[string]string, error) {
	result := map[string]string{}
	if !hasCtyValue(value) {
		return result, nil
	}
	unmarked, _ := value.UnmarkDeep()
	if !unmarked.IsWhollyKnown() {
		return nil, errors.New("harness env_refs must be known during plan")
	}
	if !unmarked.Type().IsObjectType() && !unmarked.Type().IsMapType() {
		return nil, errors.New("harness env_refs must be a map of strings")
	}

	iterator := unmarked.ElementIterator()
	for iterator.Next() {
		keyValue, item := iterator.Element()
		key := keyValue.AsString()
		if strings.TrimSpace(key) == "" {
			return nil, errors.New("harness env_refs keys must not be empty")
		}
		if item.Type().Equals(cty.NilType) || item.IsNull() {
			return nil, fmt.Errorf("harness env_refs[%q] must not be empty or null", key)
		}
		if !item.Type().Equals(cty.String) {
			return nil, fmt.Errorf("harness env_refs[%q] must be a string", key)
		}
		if strings.TrimSpace(item.AsString()) == "" {
			return nil, fmt.Errorf("harness env_refs[%q] must not be empty or null", key)
		}
		result[key] = item.AsString()
	}
	return result, nil
}

func decodeHarnessOptions(value cty.Value) (map[string]any, error) {
	result := map[string]any{}
	if !hasCtyValue(value) {
		return result, nil
	}
	unmarked, _ := value.UnmarkDeep()
	if !unmarked.IsWhollyKnown() {
		return nil, errors.New("harness options must not contain unknown values")
	}
	if !unmarked.Type().IsObjectType() && !unmarked.Type().IsMapType() {
		return nil, errors.New("harness options must be an object or map")
	}

	iterator := unmarked.ElementIterator()
	for iterator.Next() {
		keyValue, item := iterator.Element()
		converted, err := ctyJSONValue(item)
		if err != nil {
			return nil, fmt.Errorf("harness options[%q]: %w", keyValue.AsString(), err)
		}
		result[keyValue.AsString()] = converted
	}
	return result, nil
}

func ctyJSONValue(value cty.Value) (any, error) {
	if value.IsNull() {
		return nil, nil
	}
	valueType := value.Type()
	switch {
	case valueType.Equals(cty.String):
		return value.AsString(), nil
	case valueType.Equals(cty.Bool):
		return value.True(), nil
	case valueType.Equals(cty.Number):
		number, _ := value.AsBigFloat().Float64()
		if math.IsInf(number, 0) || math.IsNaN(number) {
			return nil, errors.New("number is outside the finite float64 range")
		}
		return number, nil
	case valueType.IsObjectType() || valueType.IsMapType():
		result := make(map[string]any, value.LengthInt())
		iterator := value.ElementIterator()
		for iterator.Next() {
			key, item := iterator.Element()
			converted, err := ctyJSONValue(item)
			if err != nil {
				return nil, err
			}
			result[key.AsString()] = converted
		}
		return result, nil
	case valueType.IsListType() || valueType.IsSetType() || valueType.IsTupleType():
		result := make([]any, 0, value.LengthInt())
		iterator := value.ElementIterator()
		for iterator.Next() {
			_, item := iterator.Element()
			converted, err := ctyJSONValue(item)
			if err != nil {
				return nil, err
			}
			result = append(result, converted)
		}
		return result, nil
	default:
		// note: untested because HCL option values cannot construct a cty capsule or other non-JSON type.
		return nil, fmt.Errorf("unsupported value type %s", valueType.FriendlyName())
	}
}

func hasCtyValue(value cty.Value) bool {
	return !value.Type().Equals(cty.NilType) && !value.IsNull()
}

func optionalString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
