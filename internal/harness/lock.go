package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/lonegunmanb/golden"
	"github.com/lonegunmanb/r42/internal/config"
	nibharness "github.com/lonegunmanb/sofa/nib/harness"
	harnessspec "github.com/lonegunmanb/sofa/nib/harness/spec"
	"github.com/zclconf/go-cty/cty"
)

func ToNibHarnessConfig(spec Spec) (harnessspec.HarnessConfig, error) {
	cfg := harnessspec.HarnessConfig{
		Name:       spec.Name,
		Source:     spec.Source,
		Version:    spec.Version,
		Signature:  harnessspec.SignatureMode(spec.Signature),
		SigningKey: spec.SigningKey,
		EnvRefs:    maps.Clone(spec.EnvRefs),
	}
	if err := cfg.Validate(); err != nil {
		return harnessspec.HarnessConfig{}, err
	}
	return cfg, nil
}

func ScanRemoteHarnesses(ctx context.Context, configDir string) ([]Spec, error) {
	loaded, diagnostics, err := config.LoadDirectoryContext(ctx, configDir)
	if err != nil {
		return nil, fmt.Errorf("load configuration directory %q: %w", configDir, err)
	}
	if diagnostics.HasErrors() {
		return nil, diagnostics
	}

	specs := make([]Spec, 0)
	seen := make(map[string]struct{})
	for _, block := range loaded.Blocks {
		if block.Type != "harness" {
			continue
		}
		name, ok := harnessBlockName(block.Labels)
		if !ok {
			return nil, errors.New("harness block must declare exactly one name label")
		}
		if _, duplicate := seen[name]; duplicate {
			return nil, fmt.Errorf("harness %q is declared more than once", name)
		}
		seen[name] = struct{}{}
		spec, localDiscovery, err := scanHarnessBlock(block, name)
		if err != nil {
			return nil, err
		}
		if localDiscovery {
			continue
		}
		specs = append(specs, spec)
	}
	sort.Slice(specs, func(i, j int) bool { return specs[i].Name < specs[j].Name })
	return specs, nil
}

func harnessBlockName(labels []string) (string, bool) {
	switch {
	case len(labels) == 1:
		return labels[0], labels[0] != ""
	case len(labels) == 2 && labels[0] == "":
		return labels[1], labels[1] != ""
	default:
		return "", false
	}
}

func scanHarnessBlock(block *golden.HclBlock, name string) (Spec, bool, error) {
	attributes := block.Attributes()
	source, err := staticHarnessString(name, "source", attributes)
	if err != nil {
		return Spec{}, false, err
	}
	version, err := staticHarnessString(name, "version", attributes)
	if err != nil {
		return Spec{}, false, err
	}
	signature, err := staticHarnessString(name, "signature", attributes)
	if err != nil {
		return Spec{}, false, err
	}
	signingKey, err := staticHarnessString(name, "signing_key", attributes)
	if err != nil {
		return Spec{}, false, err
	}

	if source == nil && version == nil {
		return Spec{}, true, nil
	}
	if source == nil || version == nil {
		return Spec{}, false, fmt.Errorf("harness %q source and version must be provided together", name)
	}
	if strings.TrimSpace(*source) == "" {
		return Spec{}, false, fmt.Errorf("harness %q source must not be empty", name)
	}
	if strings.TrimSpace(*version) == "" {
		return Spec{}, false, fmt.Errorf("harness %q version must not be empty", name)
	}
	return Spec{
		Address:    "harness." + name,
		Name:       name,
		Source:     stringValue(source),
		Version:    stringValue(version),
		Signature:  stringValue(signature),
		SigningKey: stringValue(signingKey),
	}, false, nil
}

func staticHarnessString(
	name string,
	attributeName string,
	attributes map[string]*golden.HclAttribute,
) (*string, error) {
	attribute, exists := attributes[attributeName]
	if !exists {
		return nil, nil
	}
	value, diagnostics := attribute.Expr.Value(nil)
	if diagnostics.HasErrors() {
		return nil, fmt.Errorf("harness %q %s must be a constant string: %w", name, attributeName, diagnostics)
	}
	if value.IsNull() {
		return nil, nil
	}
	if !value.IsWhollyKnown() || !value.Type().Equals(cty.String) {
		return nil, fmt.Errorf("harness %q %s must be a constant string", name, attributeName)
	}
	result := value.AsString()
	return &result, nil
}

func stringValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func SyncPluginLockFile(
	ctx context.Context,
	configDir string,
	stateDir string,
	opts nibharness.LockOptions,
) (nibharness.PluginLockFile, bool, error) {
	specs, err := ScanRemoteHarnesses(ctx, configDir)
	if err != nil {
		return nibharness.PluginLockFile{}, false, err
	}
	lockPath := filepath.Join(stateDir, nibharness.LockFileName)
	if len(specs) == 0 {
		if err = removeStaleLockFile(lockPath); err != nil {
			return nibharness.PluginLockFile{}, false, err
		}
		return nibharness.PluginLockFile{}, false, nil
	}

	if opts.ReleaseFetcher == nil {
		opts.ReleaseFetcher = nibharness.NewDefaultReleaseFetcher()
	}
	if opts.AttestationVerifier == nil {
		opts.AttestationVerifier = nibharness.NewDefaultAttestationVerifier()
	}
	if opts.LookupEnv == nil {
		opts.LookupEnv = os.LookupEnv
	}

	existing, err := nibharness.ReadLockFileWithOptions(stateDir, opts)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		if !opts.Upgrade {
			return nibharness.PluginLockFile{}, false, fmt.Errorf("read plugin lockfile: %w", err)
		}
		existing = nibharness.PluginLockFile{}
	}
	cached := make(map[string]nibharness.PluginLockEntry, len(existing.Plugins))
	for _, entry := range existing.Plugins {
		cached[entry.Name] = entry
	}

	entries := make([]nibharness.PluginLockEntry, 0, len(specs))
	for _, spec := range specs {
		cfg, err := ToNibHarnessConfig(spec)
		if err != nil {
			return nibharness.PluginLockFile{}, false, fmt.Errorf("harness %q: %w", spec.Name, err)
		}
		if !opts.Upgrade {
			if entry, ok := cached[spec.Name]; ok && nibharness.CanReuseCachedEntryWithOptions(cfg, entry, opts) {
				entries = append(entries, nibharness.CloneLockEntry(entry))
				continue
			}
		}
		entry, err := nibharness.ResolveAndVerifyPluginWithOptions(
			ctx, cfg, opts.ReleaseFetcher, opts.AttestationVerifier, opts.LookupEnv, opts,
		)
		if err != nil {
			return nibharness.PluginLockFile{}, false, err
		}
		entries = append(entries, entry)
	}

	lockFile := nibharness.PluginLockFile{
		FormatVersion: nibharness.LockFormatVersion,
		Plugins:       entries,
	}
	if err = nibharness.WriteLockFile(lockPath, lockFile); err != nil {
		return nibharness.PluginLockFile{}, false, err
	}
	return lockFile, true, nil
}

func removeStaleLockFile(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove stale plugin lockfile %q: %w", path, err)
	}
	return nil
}

// VerifyHarnessLocks fails closed unless every remote harness is satisfied by
// the lockfile in stateDir under opts.
func VerifyHarnessLocks(stateDir string, specs []Spec, opts nibharness.LockOptions) error {
	_, err := ReadVerifiedHarnessLock(stateDir, specs, opts)
	return err
}

// ReadVerifiedHarnessLock reads the plugin lockfile exactly once and returns
// the raw bytes that satisfied every remote harness in specs. A lockfile is
// required only when at least one non-local remote harness is configured.
func ReadVerifiedHarnessLock(stateDir string, specs []Spec, opts nibharness.LockOptions) ([]byte, error) {
	remote := make([]harnessspec.HarnessConfig, 0, len(specs))
	for _, spec := range specs {
		if spec.LocalDiscovery {
			continue
		}
		cfg, err := ToNibHarnessConfig(spec)
		if err != nil {
			return nil, fmt.Errorf("verify harness locks: harness %q: %w", spec.Name, err)
		}
		if cfg.Source == "" {
			return nil, fmt.Errorf("verify harness locks: harness %q must declare remote source and version", spec.Name)
		}
		remote = append(remote, cfg)
	}
	if len(remote) == 0 {
		return nil, nil
	}
	lockPath := filepath.Join(stateDir, nibharness.LockFileName)
	encoded, err := readPluginLockFileBytes(stateDir)
	if err != nil {
		return nil, fmt.Errorf("verify harness locks: read plugin lockfile %q: %w", lockPath, err)
	}
	var lockFile nibharness.PluginLockFile
	if err = json.Unmarshal(encoded, &lockFile); err != nil {
		return nil, fmt.Errorf("verify harness locks: decode plugin lockfile %q: %w", lockPath, err)
	}
	if err = nibharness.ValidateLockFileWithOptions(lockFile, opts); err != nil {
		return nil, fmt.Errorf("verify harness locks: invalid plugin lockfile %q: %w", lockPath, err)
	}
	if lockFile.Plugins == nil {
		lockFile.Plugins = []nibharness.PluginLockEntry{}
	}
	for _, cfg := range remote {
		if err = nibharness.CanSatisfyHarnessLockWithOptions(cfg, lockFile, opts); err != nil {
			return nil, fmt.Errorf("verify harness locks: %w", err)
		}
	}
	return encoded, nil
}

func readPluginLockFileBytes(stateDir string) ([]byte, error) {
	root, err := os.OpenRoot(stateDir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	info, err := root.Lstat(nibharness.LockFileName)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("%s must not be a symlink", nibharness.LockFileName)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s must be a regular file", nibharness.LockFileName)
	}
	file, err := root.Open(nibharness.LockFileName)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	handleInfo, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !handleInfo.Mode().IsRegular() || !os.SameFile(info, handleInfo) {
		return nil, fmt.Errorf("%s changed while opening", nibharness.LockFileName)
	}
	return io.ReadAll(file)
}
