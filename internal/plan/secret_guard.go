package plan

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/zclconf/go-cty/cty"
)

var plaintextCredentialKeys = map[string]struct{}{
	normalizeCredentialKey("api_key"):           {},
	normalizeCredentialKey("bearer_token"):      {},
	normalizeCredentialKey("access_key"):        {},
	normalizeCredentialKey("access_key_id"):     {},
	normalizeCredentialKey("secret_key"):        {},
	normalizeCredentialKey("secret_access_key"): {},
	normalizeCredentialKey("session_token"):     {},
}

// ValidateZeroPlaintextSecrets rejects plaintext credentials in planned node
// configs and nested module plans. Errors identify only the node address and
// field path, never the plaintext value.
func ValidateZeroPlaintextSecrets(planned *Plan) error {
	if planned == nil {
		return fmt.Errorf("validate zero plaintext secrets: plan is nil")
	}
	return validatePlanPlaintextSecrets(planned, "")
}

func validatePlanPlaintextSecrets(planned *Plan, prefix string) error {
	for _, node := range planned.nodes {
		address := node.Address
		if prefix != "" {
			address = prefix + "." + address
		}
		if err := validateNodeConfigPlaintextSecrets(address, node.Config); err != nil {
			return err
		}
		if node.Module != nil && node.Module.Plan != nil {
			if err := validatePlanPlaintextSecrets(node.Module.Plan, address); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateNodeConfigPlaintextSecrets(address string, value cty.Value) error {
	if value.Type().Equals(cty.NilType) {
		return nil
	}
	unmarked, _ := value.UnmarkDeep()
	return scanCTYValue(address, "", unmarked)
}

func scanCTYValue(address, fieldPath string, value cty.Value) error {
	if value.Type().Equals(cty.NilType) || !value.IsKnown() || value.IsNull() {
		return nil
	}
	valueType := value.Type()
	switch {
	case valueType.IsObjectType(), valueType.IsMapType():
		iterator := value.ElementIterator()
		for iterator.Next() {
			keyValue, element := iterator.Element()
			key := keyValue.AsString()
			nextPath := joinCredentialPath(fieldPath, key)
			if isPlaintextCredentialKey(key) && credentialValueIsNonEmpty(element) {
				return plaintextCredentialError(address, nextPath)
			}
			if strings.EqualFold(key, "payload") {
				if err := scanPayloadString(address, nextPath, element); err != nil {
					return err
				}
			}
			if strings.EqualFold(key, "headers") {
				if err := scanCTYHeaders(address, nextPath, element); err != nil {
					return err
				}
			}
			if err := scanCTYValue(address, nextPath, element); err != nil {
				return err
			}
		}
	case valueType.IsListType(), valueType.IsSetType(), valueType.IsTupleType():
		iterator := value.ElementIterator()
		for index := 0; iterator.Next(); index++ {
			_, element := iterator.Element()
			nextPath := fmt.Sprintf("%s[%d]", fieldPath, index)
			if err := scanCTYValue(address, nextPath, element); err != nil {
				return err
			}
		}
	}
	return nil
}

func scanCTYHeaders(address, fieldPath string, value cty.Value) error {
	unmarked, _ := value.UnmarkDeep()
	if unmarked.Type().Equals(cty.NilType) || !unmarked.IsKnown() || unmarked.IsNull() {
		return nil
	}
	valueType := unmarked.Type()
	if !valueType.IsObjectType() && !valueType.IsMapType() {
		return nil
	}
	iterator := unmarked.ElementIterator()
	for iterator.Next() {
		keyValue, element := iterator.Element()
		key := keyValue.AsString()
		if strings.EqualFold(key, "authorization") && credentialValueIsNonEmpty(element) {
			return plaintextCredentialError(address, joinCredentialPath(fieldPath, key))
		}
	}
	return nil
}

func scanPayloadString(address, fieldPath string, value cty.Value) error {
	unmarked, _ := value.UnmarkDeep()
	if unmarked.Type().Equals(cty.NilType) || !unmarked.IsKnown() || unmarked.IsNull() || !unmarked.Type().Equals(cty.String) {
		return nil
	}
	if decoded, ok := decodeJSONString(unmarked.AsString()); ok {
		return scanJSONValue(address, fieldPath, decoded)
	}
	return nil
}

func scanJSONValue(address, fieldPath string, value any) error {
	switch typed := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(typed))
		for key := range typed {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			element := typed[key]
			nextPath := joinCredentialPath(fieldPath, key)
			if isPlaintextCredentialKey(key) && jsonValueIsNonEmpty(element) {
				return plaintextCredentialError(address, nextPath)
			}
			if strings.EqualFold(key, "payload") {
				if payload, ok := element.(string); ok {
					if nested, decoded := decodeJSONString(payload); decoded {
						if err := scanJSONValue(address, nextPath, nested); err != nil {
							return err
						}
					}
				}
			}
			if strings.EqualFold(key, "headers") {
				if err := scanJSONHeaders(address, nextPath, element); err != nil {
					return err
				}
			}
			if err := scanJSONValue(address, nextPath, element); err != nil {
				return err
			}
		}
	case []any:
		for index, element := range typed {
			nextPath := fmt.Sprintf("%s[%d]", fieldPath, index)
			if err := scanJSONValue(address, nextPath, element); err != nil {
				return err
			}
		}
	}
	return nil
}

func scanJSONHeaders(address, fieldPath string, value any) error {
	headers, ok := value.(map[string]any)
	if !ok {
		return nil
	}
	keys := make([]string, 0, len(headers))
	for key := range headers {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if strings.EqualFold(key, "authorization") && jsonValueIsNonEmpty(headers[key]) {
			return plaintextCredentialError(address, joinCredentialPath(fieldPath, key))
		}
	}
	return nil
}

func decodeJSONString(raw string) (any, bool) {
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	var decoded any
	if err := decoder.Decode(&decoded); err != nil {
		return nil, false
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, false
	}
	return decoded, true
}

func credentialValueIsNonEmpty(value cty.Value) bool {
	unmarked, _ := value.UnmarkDeep()
	if unmarked.Type().Equals(cty.NilType) || !unmarked.IsKnown() || unmarked.IsNull() {
		return false
	}
	valueType := unmarked.Type()
	switch {
	case valueType.Equals(cty.String):
		return strings.TrimSpace(unmarked.AsString()) != ""
	case valueType.IsObjectType(), valueType.IsMapType(), valueType.IsListType(), valueType.IsSetType(), valueType.IsTupleType():
		return unmarked.LengthInt() > 0
	default:
		return true
	}
}

func jsonValueIsNonEmpty(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case string:
		return strings.TrimSpace(typed) != ""
	case map[string]any:
		return len(typed) > 0
	case []any:
		return len(typed) > 0
	default:
		return true
	}
}

func isPlaintextCredentialKey(key string) bool {
	_, ok := plaintextCredentialKeys[normalizeCredentialKey(key)]
	return ok
}

func normalizeCredentialKey(key string) string {
	key = strings.ToLower(key)
	key = strings.ReplaceAll(key, "_", "")
	key = strings.ReplaceAll(key, "-", "")
	return key
}

func joinCredentialPath(base, key string) string {
	if base == "" {
		return key
	}
	return base + "." + key
}

func plaintextCredentialError(address, fieldPath string) error {
	return fmt.Errorf(
		"node %q config field %q contains a plaintext credential; use a *_ref or environment reference",
		address, fieldPath,
	)
}
