package domain

import (
	"encoding/base64"
	"sort"
)

// SecretRecord is one encrypted secret ledger entry. CiphertextB64 is the only
// secret material held by the domain; plaintext never enters this package.
type SecretRecord struct {
	Key           string
	CiphertextB64 string
	KeyVersion    string
	Revision      int
	UpdatedAtUnix int64
}

// SecretMetadata is the ciphertext-free list projection.
type SecretMetadata struct {
	Key           string
	KeyVersion    string
	Revision      int
	UpdatedAtUnix int64
}

// ValidateSecretKey checks the ASCII identifier grammar ^[A-Za-z_][A-Za-z0-9_]*$
// with a byte loop, never a regular expression or package-level global.
func ValidateSecretKey(key string) error {
	if len(key) == 0 {
		return ErrInvalidSecretKey
	}
	first := key[0]
	if !isASCIILetter(first) && first != '_' {
		return ErrInvalidSecretKey
	}
	for index := 1; index < len(key); index++ {
		current := key[index]
		if !isASCIILetter(current) && !isASCIIDigit(current) && current != '_' {
			return ErrInvalidSecretKey
		}
	}
	return nil
}

func isASCIILetter(char byte) bool {
	return (char >= 'A' && char <= 'Z') || (char >= 'a' && char <= 'z')
}

func isASCIIDigit(char byte) bool {
	return char >= '0' && char <= '9'
}

// ValidateCiphertextB64 enforces the host-prepared opaque ciphertext contract.
// The domain never encrypts or decrypts, so this boundary requires non-empty
// canonical standard Base64 and rejects empty or raw credential-shaped input
// before any ledger state can change. Errors never echo the rejected payload.
func ValidateCiphertextB64(ciphertext string) error {
	if ciphertext == "" {
		return ErrInvalidCiphertext
	}
	decoded, err := base64.StdEncoding.DecodeString(ciphertext)
	if err != nil || len(decoded) == 0 {
		return ErrInvalidCiphertext
	}
	if base64.StdEncoding.EncodeToString(decoded) != ciphertext {
		return ErrInvalidCiphertext
	}
	return nil
}

// ConfigureMode freezes the runtime mode exactly once.
func ConfigureMode(state *State, mode Mode) error {
	if state == nil {
		return ErrModeUnset
	}
	if effectiveMode(state.Mode) != ModeUnset {
		return ErrModeAlreadyConfigured
	}
	if mode != ModeDev && mode != ModeCluster {
		return ErrInvalidMode
	}
	state.Mode = mode
	return nil
}

// SetSecret inserts or overwrites one encrypted secret record and advances the
// monotonic revision. UpdatedAtUnix is supplied by the request payload.
func SetSecret(state *State, record SecretRecord) (SecretRecord, error) {
	if err := requireConfiguredMode(state); err != nil {
		return SecretRecord{}, err
	}
	if err := ValidateSecretKey(record.Key); err != nil {
		return SecretRecord{}, err
	}
	if err := ValidateCiphertextB64(record.CiphertextB64); err != nil {
		return SecretRecord{}, err
	}
	if state.Secrets == nil {
		state.Secrets = map[string]SecretRecord{}
	}
	state.Revision++
	record.Revision = state.Revision
	state.Secrets[record.Key] = record
	return record, nil
}

// DeleteSecret removes one secret record idempotently without bumping revision.
func DeleteSecret(state *State, key string) error {
	if err := requireConfiguredMode(state); err != nil {
		return err
	}
	if err := ValidateSecretKey(key); err != nil {
		return err
	}
	delete(state.Secrets, key)
	return nil
}

// ListSecrets returns the ciphertext-free metadata projection sorted by key.
func ListSecrets(state State) []SecretMetadata {
	out := make([]SecretMetadata, 0, len(state.Secrets))
	for _, record := range state.Secrets {
		out = append(out, SecretMetadata{
			Key:           record.Key,
			KeyVersion:    record.KeyVersion,
			Revision:      record.Revision,
			UpdatedAtUnix: record.UpdatedAtUnix,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// ResolveSecretDecision returns the deterministic dual-mode resolution verdict.
// CLUSTER is strictly fail-closed; DEV may fall back to the server environment
// only when the key is not registered in the actor ledger.
func ResolveSecretDecision(mode Mode, storedRecordExists, envFallbackPresent bool) (ResolveDecision, error) {
	switch effectiveMode(mode) {
	case ModeUnset:
		return "", ErrModeUnset
	case ModeDev, ModeCluster:
	default:
		return "", ErrInvalidMode
	}
	if storedRecordExists {
		return ResolveUseStored, nil
	}
	if mode == ModeDev && envFallbackPresent {
		return ResolveUseDevEnvFallback, nil
	}
	return ResolveErrNotFound, nil
}

// ResolveSecret applies ResolveSecretDecision to the ledger and returns the
// stored record when the verdict is USE_STORED.
func ResolveSecret(state State, key string, envFallbackPresent bool) (ResolveDecision, SecretRecord, error) {
	if err := requireConfiguredMode(&state); err != nil {
		return "", SecretRecord{}, err
	}
	if err := ValidateSecretKey(key); err != nil {
		return "", SecretRecord{}, err
	}
	record, exists := state.Secrets[key]
	decision, err := ResolveSecretDecision(state.Mode, exists, envFallbackPresent)
	if err != nil {
		return "", SecretRecord{}, err
	}
	if decision != ResolveUseStored {
		record = SecretRecord{}
	}
	return decision, record, nil
}
