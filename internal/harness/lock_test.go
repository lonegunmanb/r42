package harness_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/lonegunmanb/r42/internal/harness"
	nibharness "github.com/lonegunmanb/sofa/nib/harness"
	harnessspec "github.com/lonegunmanb/sofa/nib/harness/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeReleaseFetcher struct {
	mu     sync.Mutex
	calls  []string
	assets map[string][]byte
	err    error
}

func newFakeReleaseFetcher(assets map[string][]byte) *fakeReleaseFetcher {
	return &fakeReleaseFetcher{assets: maps.Clone(assets)}
}

func fakeAssetKey(owner, repo, version, filename string) string {
	return strings.Join([]string{owner, repo, "v" + version, filename}, "/")
}

func (f *fakeReleaseFetcher) FetchReleaseAsset(
	_ context.Context, _, owner, repo, tag, filename, _ string,
) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, strings.Join([]string{owner, repo, tag, filename}, "/"))
	if f.err != nil {
		return nil, f.err
	}
	content, ok := f.assets[strings.Join([]string{owner, repo, tag, filename}, "/")]
	if !ok {
		return nil, fmt.Errorf("unexpected asset %q", filename)
	}
	return content, nil
}

func (f *fakeReleaseFetcher) setAsset(key string, content []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.assets[key] = content
}

func (f *fakeReleaseFetcher) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

type fakeAttestationVerifier struct {
	mu       sync.Mutex
	calls    int
	failRepo string
}

func (v *fakeAttestationVerifier) VerifyAttestation(
	_ context.Context, _, _, repo, _ string, _ []byte, _ string,
) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.calls++
	if repo == v.failRepo {
		return errors.New("forged attestation")
	}
	return nil
}

func (v *fakeAttestationVerifier) callCount() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.calls
}

func checksumsFor(name string, platforms map[string]string) []byte {
	var builder strings.Builder
	for _, platform := range slices.Sorted(maps.Keys(platforms)) {
		fmt.Fprintf(&builder, "%s  nib-harness-%s_%s.zip\n", platforms[platform], name, platform)
	}
	return []byte(builder.String())
}

func writeLockTestFile(t *testing.T, root, name, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(root, name), []byte(content), 0o600))
}

func TestToNibHarnessConfigValidatesAndNormalizes(t *testing.T) {
	t.Parallel()

	cfg, err := harness.ToNibHarnessConfig(harness.Spec{
		Address:  "harness.primary",
		Name:     "primary",
		Source:   "github.com/acme/harness-primary",
		Version:  "1.2.3",
		EnvRefs:  map[string]string{"GITHUB_TOKEN": "HARNESS_GITHUB_TOKEN"},
		Options:  map[string]any{"concurrency": float64(3)},
		Implicit: false,
	})
	require.NoError(t, err)
	assert.Equal(t, "primary", cfg.Name)
	assert.Equal(t, "github.com/acme/harness-primary", cfg.Source)
	assert.Equal(t, "github.com", cfg.SourceHost)
	assert.Equal(t, "acme", cfg.SourceOwner)
	assert.Equal(t, "harness-primary", cfg.SourceRepo)
	assert.Equal(t, "1.2.3", cfg.Version)
	assert.Equal(t, harnessspec.SignatureModeAuto, cfg.Signature)
	assert.Equal(t, map[string]string{"GITHUB_TOKEN": "HARNESS_GITHUB_TOKEN"}, cfg.EnvRefs)
	assert.Empty(t, cfg.SigningKey)

	_, err = harness.ToNibHarnessConfig(harness.Spec{
		Name: "invalid name", Source: "github.com/acme/harness-primary", Version: "1.2.3",
	})
	require.Error(t, err)
	require.ErrorContains(t, err, "harness name")

	_, err = harness.ToNibHarnessConfig(harness.Spec{
		Name: "pgp", Source: "github.com/acme/harness-primary", Version: "1.2.3", Signature: "pgp",
	})
	require.Error(t, err)
	require.ErrorContains(t, err, "signing_key is required")
}

func TestScanRemoteHarnessesExtractsRemoteBlocksSorted(t *testing.T) {
	t.Parallel()

	configDir := t.TempDir()
	writeLockTestFile(t, configDir, "main.r42.hcl", `
harness "copilot" {}

harness "zeta" {
  source  = "github.com/acme/harness-zeta"
  version = "2.0.0"
  signature = "attestation"
}

harness "alpha" {
  source      = "github.com/acme/harness-alpha"
  version     = "1.0.0"
  signature   = "pgp"
  signing_key = "KEY"
}
`)

	specs, err := harness.ScanRemoteHarnesses(t.Context(), configDir)
	require.NoError(t, err)
	require.Len(t, specs, 2)
	assert.Equal(t, "alpha", specs[0].Name)
	assert.Equal(t, "harness.alpha", specs[0].Address)
	assert.Equal(t, "github.com/acme/harness-alpha", specs[0].Source)
	assert.Equal(t, "1.0.0", specs[0].Version)
	assert.Equal(t, "pgp", specs[0].Signature)
	assert.Equal(t, "KEY", specs[0].SigningKey)
	assert.False(t, specs[0].LocalDiscovery)
	assert.Equal(t, "zeta", specs[1].Name)
	assert.Equal(t, "attestation", specs[1].Signature)
}

func TestScanRemoteHarnessesRejectsInvalidDeclarations(t *testing.T) {
	t.Parallel()

	remote := func(source string) string {
		return fmt.Sprintf(`
harness "demo" {
  source  = %s
  version = "1.0.0"
}
`, source)
	}
	tests := []struct {
		name        string
		files       map[string]string
		wantErrText string
	}{
		{
			name:  "syntax error",
			files: map[string]string{"main.r42.hcl": `harness "demo" { source = `},
		},
		{
			name: "cross-file duplicate name",
			files: map[string]string{
				"a.r42.hcl": remote(`"github.com/acme/harness-demo"`),
				"b.r42.hcl": remote(`"github.com/acme/harness-demo"`),
			},
			wantErrText: "declared more than once",
		},
		{
			name:        "non-constant source",
			files:       map[string]string{"main.r42.hcl": remote("var.source")},
			wantErrText: "constant string",
		},
		{
			name: "source without version",
			files: map[string]string{"main.r42.hcl": `
harness "demo" {
  source = "github.com/acme/harness-demo"
}
`},
			wantErrText: "source and version must be provided together",
		},
		{
			name: "version without source",
			files: map[string]string{"main.r42.hcl": `
harness "demo" {
  version = "1.0.0"
}
`},
			wantErrText: "source and version must be provided together",
		},
		{
			name: "empty source",
			files: map[string]string{"main.r42.hcl": `
harness "demo" {
  source  = " "
  version = "1.0.0"
}
`},
			wantErrText: "source must not be empty",
		},
		{
			name: "non-string source",
			files: map[string]string{"main.r42.hcl": `
harness "demo" {
  source  = 42
  version = "1.0.0"
}
`},
			wantErrText: "constant string",
		},
		{
			name: "non-constant version",
			files: map[string]string{"main.r42.hcl": `
harness "demo" {
  source  = "github.com/acme/harness-demo"
  version = var.version
}
`},
			wantErrText: "constant string",
		},
		{
			name: "non-constant signature",
			files: map[string]string{"main.r42.hcl": `
harness "demo" {
  source    = "github.com/acme/harness-demo"
  version   = "1.0.0"
  signature = var.signature
}
`},
			wantErrText: "constant string",
		},
		{
			name: "non-constant signing_key",
			files: map[string]string{"main.r42.hcl": `
harness "demo" {
  source      = "github.com/acme/harness-demo"
  version     = "1.0.0"
  signature   = "pgp"
  signing_key = var.key
}
`},
			wantErrText: "constant string",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			configDir := t.TempDir()
			for name, content := range tt.files {
				writeLockTestFile(t, configDir, name, content)
			}
			_, err := harness.ScanRemoteHarnesses(t.Context(), configDir)
			require.Error(t, err)
			if tt.wantErrText != "" {
				require.ErrorContains(t, err, tt.wantErrText)
			}
		})
	}
}

func TestSyncPluginLockFileSkipsLocalDiscoveryAndRemovesStaleLock(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		config string
	}{
		{name: "zero harness declarations", config: `output "answer" { value = "42" }`},
		{name: "local discovery harness", config: "harness \"copilot\" {}\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			configDir := t.TempDir()
			stateDir := t.TempDir()
			writeLockTestFile(t, configDir, "main.r42.hcl", tt.config)
			lockPath := filepath.Join(stateDir, nibharness.LockFileName)
			require.NoError(t, os.WriteFile(lockPath, []byte("{}\n"), 0o600))

			fetcher := newFakeReleaseFetcher(nil)
			verifier := &fakeAttestationVerifier{}
			lockFile, wrote, err := harness.SyncPluginLockFile(t.Context(), configDir, stateDir, nibharness.LockOptions{
				ReleaseFetcher:      fetcher,
				AttestationVerifier: verifier,
			})

			require.NoError(t, err)
			assert.False(t, wrote)
			assert.Equal(t, nibharness.PluginLockFile{}, lockFile)
			assert.Zero(t, fetcher.callCount())
			assert.Zero(t, verifier.callCount())
			assert.NoFileExists(t, lockPath)
		})
	}
}

func TestSyncPluginLockFileVerifiesAttestationAndWritesDeterministicLock(t *testing.T) {
	t.Parallel()

	configDir := t.TempDir()
	stateDir := t.TempDir()
	writeLockTestFile(t, configDir, "main.r42.hcl", `
harness "zeta" {
  source    = "github.com/acme/harness-zeta"
  version   = "2.0.0"
  signature = "attestation"
}

harness "alpha" {
  source    = "github.com/acme/harness-alpha"
  version   = "1.0.0"
  signature = "attestation"
}
`)
	alphaAMD64 := strings.Repeat("1", 64)
	alphaARM64 := strings.Repeat("2", 64)
	zetaAMD64 := strings.Repeat("a", 64)
	fetcher := newFakeReleaseFetcher(map[string][]byte{
		fakeAssetKey("acme", "harness-alpha", "1.0.0", "checksums.txt"): checksumsFor("alpha", map[string]string{
			"linux_amd64": alphaAMD64,
			"linux_arm64": alphaARM64,
		}),
		fakeAssetKey("acme", "harness-zeta", "2.0.0", "checksums.txt"): checksumsFor("zeta", map[string]string{
			"linux_amd64": zetaAMD64,
		}),
	})
	verifier := &fakeAttestationVerifier{}

	lockFile, wrote, err := harness.SyncPluginLockFile(t.Context(), configDir, stateDir, nibharness.LockOptions{
		ReleaseFetcher:      fetcher,
		AttestationVerifier: verifier,
	})
	require.NoError(t, err)
	assert.True(t, wrote)
	require.Len(t, lockFile.Plugins, 2)
	assert.Equal(t, "alpha", lockFile.Plugins[0].Name)
	assert.Equal(t, "zeta", lockFile.Plugins[1].Name)
	assert.Equal(t, "attestation", lockFile.Plugins[0].VerifiedSignature)
	assert.Equal(t, alphaAMD64, lockFile.Plugins[0].Assets["linux_amd64"].SHA256)
	assert.Equal(t, alphaARM64, lockFile.Plugins[0].Assets["linux_arm64"].SHA256)
	assert.Equal(t, zetaAMD64, lockFile.Plugins[1].Assets["linux_amd64"].SHA256)
	assert.Equal(t, 2, verifier.callCount())

	lockPath := filepath.Join(stateDir, nibharness.LockFileName)
	encoded, err := os.ReadFile(lockPath)
	require.NoError(t, err)
	assert.Contains(t, string(encoded), `"format_version": 1`)
	var persisted nibharness.PluginLockFile
	require.NoError(t, json.Unmarshal(encoded, &persisted))
	assert.Equal(t, lockFile, persisted)
	readBack, err := nibharness.ReadLockFileWithOptions(stateDir, nibharness.LockOptions{})
	require.NoError(t, err)
	assert.Equal(t, lockFile, readBack)

	// A fresh upgrade produces byte-identical deterministic output.
	upgradeOpts := nibharness.LockOptions{
		Upgrade: true, ReleaseFetcher: fetcher, AttestationVerifier: verifier,
	}
	_, wrote, err = harness.SyncPluginLockFile(t.Context(), configDir, stateDir, upgradeOpts)
	require.NoError(t, err)
	assert.True(t, wrote)
	upgraded, err := os.ReadFile(lockPath)
	require.NoError(t, err)
	assert.Equal(t, encoded, upgraded)
}

func TestSyncPluginLockFileReusesCacheUnlessUpgrade(t *testing.T) {
	t.Parallel()

	configDir := t.TempDir()
	stateDir := t.TempDir()
	writeLockTestFile(t, configDir, "main.r42.hcl", `
harness "demo" {
  source    = "github.com/acme/harness-demo"
  version   = "1.0.0"
  signature = "none"
}
`)
	firstDigest := strings.Repeat("a", 64)
	secondDigest := strings.Repeat("b", 64)
	assetKey := fakeAssetKey("acme", "harness-demo", "1.0.0", "checksums.txt")
	fetcher := newFakeReleaseFetcher(map[string][]byte{
		assetKey: checksumsFor("demo", map[string]string{"linux_amd64": firstDigest}),
	})
	opts := nibharness.LockOptions{
		ReleaseFetcher:      fetcher,
		AttestationVerifier: &fakeAttestationVerifier{},
	}

	first, wrote, err := harness.SyncPluginLockFile(t.Context(), configDir, stateDir, opts)
	require.NoError(t, err)
	assert.True(t, wrote)
	assert.Equal(t, 1, fetcher.callCount())
	assert.Equal(t, firstDigest, first.Plugins[0].Assets["linux_amd64"].SHA256)

	cached, wrote, err := harness.SyncPluginLockFile(t.Context(), configDir, stateDir, opts)
	require.NoError(t, err)
	assert.True(t, wrote)
	assert.Equal(t, 1, fetcher.callCount(), "cache reuse must not contact the release fetcher")
	assert.Equal(t, first, cached)

	fetcher.setAsset(assetKey, checksumsFor("demo", map[string]string{"linux_amd64": secondDigest}))
	upgradeOpts := opts
	upgradeOpts.Upgrade = true
	upgraded, wrote, err := harness.SyncPluginLockFile(t.Context(), configDir, stateDir, upgradeOpts)
	require.NoError(t, err)
	assert.True(t, wrote)
	assert.Equal(t, 2, fetcher.callCount(), "upgrade must refetch checksums")
	assert.Equal(t, secondDigest, upgraded.Plugins[0].Assets["linux_amd64"].SHA256)
}

func TestSyncPluginLockFileHandlesCorruptLockFile(t *testing.T) {
	t.Parallel()

	configDir := t.TempDir()
	stateDir := t.TempDir()
	writeLockTestFile(t, configDir, "main.r42.hcl", `
harness "demo" {
  source    = "github.com/acme/harness-demo"
  version   = "1.0.0"
  signature = "none"
}
`)
	lockPath := filepath.Join(stateDir, nibharness.LockFileName)
	require.NoError(t, os.WriteFile(lockPath, []byte("{not json"), 0o600))
	fetcher := newFakeReleaseFetcher(map[string][]byte{
		fakeAssetKey("acme", "harness-demo", "1.0.0", "checksums.txt"): checksumsFor("demo", map[string]string{
			"linux_amd64": strings.Repeat("c", 64),
		}),
	})
	opts := nibharness.LockOptions{
		ReleaseFetcher:      fetcher,
		AttestationVerifier: &fakeAttestationVerifier{},
	}

	_, _, err := harness.SyncPluginLockFile(t.Context(), configDir, stateDir, opts)
	require.Error(t, err)
	assert.Equal(t, 0, fetcher.callCount(), "corrupt lockfile must fail closed before fetching")
	content, readErr := os.ReadFile(lockPath)
	require.NoError(t, readErr)
	assert.Equal(t, "{not json", string(content))

	upgradeOpts := opts
	upgradeOpts.Upgrade = true
	lockFile, wrote, err := harness.SyncPluginLockFile(t.Context(), configDir, stateDir, upgradeOpts)
	require.NoError(t, err)
	assert.True(t, wrote)
	require.Len(t, lockFile.Plugins, 1)
	_, err = nibharness.ReadLockFileWithOptions(stateDir, nibharness.LockOptions{})
	require.NoError(t, err)
}

func TestSyncPluginLockFileWritesNothingWhenAnyHarnessFailsVerification(t *testing.T) {
	t.Parallel()

	configDir := t.TempDir()
	stateDir := t.TempDir()
	writeLockTestFile(t, configDir, "main.r42.hcl", `
harness "alpha" {
  source    = "github.com/acme/harness-alpha"
  version   = "1.0.0"
  signature = "attestation"
}

harness "beta" {
  source    = "github.com/acme/harness-beta"
  version   = "1.0.0"
  signature = "attestation"
}
`)
	fetcher := newFakeReleaseFetcher(map[string][]byte{
		fakeAssetKey("acme", "harness-alpha", "1.0.0", "checksums.txt"): checksumsFor("alpha", map[string]string{
			"linux_amd64": strings.Repeat("a", 64),
		}),
		fakeAssetKey("acme", "harness-beta", "1.0.0", "checksums.txt"): checksumsFor("beta", map[string]string{
			"linux_amd64": strings.Repeat("b", 64),
		}),
	})
	verifier := &fakeAttestationVerifier{failRepo: "harness-beta"}

	_, wrote, err := harness.SyncPluginLockFile(t.Context(), configDir, stateDir, nibharness.LockOptions{
		ReleaseFetcher:      fetcher,
		AttestationVerifier: verifier,
	})
	require.Error(t, err)
	assert.False(t, wrote)
	require.ErrorContains(t, err, "forged attestation")
	assert.NoFileExists(t, filepath.Join(stateDir, nibharness.LockFileName))
}

func TestSyncPluginLockFileVerifiesPGPAndRejectsBadSignature(t *testing.T) {
	t.Parallel()

	configDir := t.TempDir()
	stateDir := t.TempDir()
	checksums := checksumsFor("demo", map[string]string{
		"linux_amd64": strings.Repeat("d", 64),
	})
	armoredPublic := pgpFixturePublicKey
	signature := []byte(pgpFixtureSignature)
	assetKey := fakeAssetKey("acme", "harness-demo", "1.0.0", "checksums.txt")
	fetcher := newFakeReleaseFetcher(map[string][]byte{
		assetKey: checksums,
		fakeAssetKey("acme", "harness-demo", "1.0.0", "checksums.txt.sig"): signature,
	})
	writeLockTestFile(t, configDir, "main.r42.hcl", fmt.Sprintf(`
harness "demo" {
  source      = "github.com/acme/harness-demo"
  version     = "1.0.0"
  signature   = "pgp"
  signing_key = %q
}
`, armoredPublic))

	lockFile, wrote, err := harness.SyncPluginLockFile(t.Context(), configDir, stateDir, nibharness.LockOptions{
		ReleaseFetcher:      fetcher,
		AttestationVerifier: &fakeAttestationVerifier{},
	})
	require.NoError(t, err)
	assert.True(t, wrote)
	require.Len(t, lockFile.Plugins, 1)
	assert.Equal(t, "pgp", lockFile.Plugins[0].VerifiedSignature)
	assert.NotEmpty(t, lockFile.Plugins[0].SigningKeyFingerprint)
	expectedFingerprint, err := nibharness.PrimaryKeyFingerprint(armoredPublic)
	require.NoError(t, err)
	assert.Equal(t, expectedFingerprint, lockFile.Plugins[0].SigningKeyFingerprint)

	tamperedConfigDir := t.TempDir()
	tamperedStateDir := t.TempDir()
	writeLockTestFile(t, tamperedConfigDir, "main.r42.hcl", fmt.Sprintf(`
harness "demo" {
  source      = "github.com/acme/harness-demo"
  version     = "1.0.0"
  signature   = "pgp"
  signing_key = %q
}
`, armoredPublic))
	tamperedFetcher := newFakeReleaseFetcher(map[string][]byte{
		assetKey: checksumsFor("demo", map[string]string{"linux_amd64": strings.Repeat("e", 64)}),
		fakeAssetKey("acme", "harness-demo", "1.0.0", "checksums.txt.sig"): signature,
	})
	_, wrote, err = harness.SyncPluginLockFile(t.Context(), tamperedConfigDir, tamperedStateDir, nibharness.LockOptions{
		ReleaseFetcher:      tamperedFetcher,
		AttestationVerifier: &fakeAttestationVerifier{},
	})
	require.Error(t, err)
	assert.False(t, wrote)
	assert.NoFileExists(t, filepath.Join(tamperedStateDir, nibharness.LockFileName))
}

const pgpFixturePublicKey = `-----BEGIN PGP PUBLIC KEY BLOCK-----

mQENBGs4HZ8BCADCl8BMzLlbS4h0zpj2bamqNkRbR7R2Ua632pLrM1YpuIeOM2Gc
Tg+jdPoWFXMCyowBAFWjE+ILWHxVSzbVBHvBe7qn+pnX9K+7u7AWXzhrpGdtMRet
O4KWS592PZm+9nXaO9iGQB6H9EMGMlo+tzSiYDHLaQrfrSoH5WMDQlHErPeCLd4l
zekNe4y9mjsnwpUlxFoxuzO33OdtOEHO2d45EpHllc4gxdla63EWgNrieY/JDdnY
6mLx/1s/6J6/zTUOP75feqb1/eyRJQNJqCf7gtEwF7KGUMH5O0Hdj0I1bKYujl2z
yqBlq+BtsioOwWugSUes92BDz0JosPdnUbJfABEBAAG0GnI0MiB0ZXN0IDxyNDJA
ZXhhbXBsZS5jb20+iQFOBBMBCgA4FiEESjS147kCzo6mSM17d0MTnR60+JcFAms4
HZ8CGwMFCwkIBwIGFQoJCAsCBBYCAwECHgECF4AACgkQd0MTnR60+JeDHAf/fvr9
fRXfiogZ9xSBrw3LvjFdGe1qmB6YAj8DG0yjyNJhgm0y5Zym0MDTJGF+EfQCqCIV
7mtiNRKYGvsFdVT+rZGaPi1897DiYguXcfSSlhd+yKls0vFde9L1TpeMsf6u2TcU
9OZC2OJYQfLZ7JSYIeFUKA6ZEJ5IvdwZBJj0YvB/wJ+d407Ld1uc6y9rNRZ/HYdS
6H6C9Mp+EboSIJUYuJs7SstLn/nt0TxViwP3NMfqt3cwJ0zY7IsgmsO8Gd20t9V7
TuiTTp+9GS2XrKrSQAfJbQPzZum68fUuDCyWtHW6fRxKEWa/SrRvq2mbZontjhof
n/S8R3wHYhtS09qi9g==
=PX3A
-----END PGP PUBLIC KEY BLOCK-----
`

const pgpFixtureSignature = `-----BEGIN PGP SIGNATURE-----

iQEzBAABCgAdFiEESjS147kCzo6mSM17d0MTnR60+JcFAms4HaAACgkQd0MTnR60
+JcxkQgAhFDTnTG+nTI01B3Za9AWNewM82SMxDGMICmf/kyEmBwwVnUACxR6AoPD
9ON+4IhB5tPzIW48pkGG0OS6GLa5mkl0tI9fDvSe2IJnQXrTh1htSlMYVilwY16o
GgdmgmLV7CvOp6wQNB3/gr2+3VZkWbseypvL4jr9TH7nNEUAZtZR8cTT7o6dLVTS
6TWOlklWVdnPR7ilGD8wTO4/IOYQlBH6nAfuV2H8N26oCQGwL+lgTglYYOAPrUvF
UgeSKK2f9iJ3SOGA1ZbDuRttCGt/Dn3UbaQZ8fi5IZIECx61TLXJ7yA5ymHR+5Ot
6ikmH3D3UIGbXAzB/iFQhHx6NFEw0w==
=4Yr2
-----END PGP SIGNATURE-----
`

func TestVerifyHarnessLocksAcceptsSatisfiedLock(t *testing.T) {
	t.Parallel()

	stateDir := t.TempDir()
	writeLockTestLockFile(t, stateDir, lockTestEntry("demo", "1.0.0", "attestation"))
	specs := []harness.Spec{{
		Address:   "harness.demo",
		Name:      "demo",
		Source:    "github.com/acme/harness-demo",
		Version:   "1.0.0",
		Signature: "attestation",
	}}

	require.NoError(t, harness.VerifyHarnessLocks(stateDir, specs, nibharness.LockOptions{}))
	require.NoError(t, harness.VerifyHarnessLocks(t.TempDir(), nil, nibharness.LockOptions{}))
	require.NoError(t, harness.VerifyHarnessLocks(t.TempDir(), []harness.Spec{{
		Name:           "copilot",
		LocalDiscovery: true,
	}}, nibharness.LockOptions{}))

	raw, err := harness.ReadVerifiedHarnessLock(stateDir, specs, nibharness.LockOptions{})
	require.NoError(t, err)
	expected, err := os.ReadFile(filepath.Join(stateDir, nibharness.LockFileName))
	require.NoError(t, err)
	assert.Equal(t, expected, raw)

	raw, err = harness.ReadVerifiedHarnessLock(t.TempDir(), nil, nibharness.LockOptions{})
	require.NoError(t, err)
	assert.Nil(t, raw)
}

func TestVerifyHarnessLocksRejectsMalformedRemoteSpecs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		spec      harness.Spec
		wantError string
	}{
		{
			name: "missing source",
			spec: harness.Spec{
				Name:    "demo",
				Version: "1.0.0",
			},
			wantError: "source and version",
		},
		{
			name:      "remote spec without source and version",
			spec:      harness.Spec{Name: "demo"},
			wantError: "remote source and version",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			stateDir := t.TempDir()
			writeLockTestLockFile(t, stateDir, lockTestEntry("demo", "1.0.0", "attestation"))

			err := harness.VerifyHarnessLocks(
				stateDir,
				[]harness.Spec{tt.spec},
				nibharness.LockOptions{},
			)

			require.ErrorContains(t, err, tt.wantError)
		})
	}
}

func TestVerifyHarnessLocksFailsClosed(t *testing.T) {
	t.Parallel()

	spec := harness.Spec{
		Address:   "harness.demo",
		Name:      "demo",
		Source:    "github.com/acme/harness-demo",
		Version:   "1.0.0",
		Signature: "attestation",
	}
	drifted := spec
	drifted.Version = "2.0.0"
	pgpSpec := spec
	pgpSpec.Signature = "pgp"
	pgpSpec.SigningKey = pgpFixturePublicKey

	tests := []struct {
		name      string
		setup     func(t *testing.T) string
		spec      harness.Spec
		wantError string
	}{
		{
			name: "missing lock",
			setup: func(t *testing.T) string {
				t.Helper()
				return t.TempDir()
			},
			spec:      spec,
			wantError: "plugin lockfile",
		},
		{
			name: "version drift",
			setup: func(t *testing.T) string {
				t.Helper()
				stateDir := t.TempDir()
				writeLockTestLockFile(t, stateDir, lockTestEntry("demo", "1.0.0", "attestation"))
				return stateDir
			},
			spec:      drifted,
			wantError: "lockfile mismatch",
		},
		{
			name: "tampered digest",
			setup: func(t *testing.T) string {
				t.Helper()
				stateDir := t.TempDir()
				entry := lockTestEntry("demo", "1.0.0", "attestation")
				asset := entry.Assets["linux_amd64"]
				asset.SHA256 = strings.Repeat("z", 64)
				entry.Assets["linux_amd64"] = asset
				writeLockTestRawLockFile(t, stateDir, nibharness.PluginLockFile{
					FormatVersion: nibharness.LockFormatVersion,
					Plugins:       []nibharness.PluginLockEntry{entry},
				})
				return stateDir
			},
			spec:      spec,
			wantError: "plugin lockfile",
		},
		{
			name: "signature downgrade to none",
			setup: func(t *testing.T) string {
				t.Helper()
				stateDir := t.TempDir()
				writeLockTestLockFile(t, stateDir, lockTestEntry("demo", "1.0.0", "none"))
				return stateDir
			},
			spec:      spec,
			wantError: "signature policy",
		},
		{
			name: "pgp policy with attestation lock",
			setup: func(t *testing.T) string {
				t.Helper()
				stateDir := t.TempDir()
				writeLockTestLockFile(t, stateDir, lockTestEntry("demo", "1.0.0", "attestation"))
				return stateDir
			},
			spec:      pgpSpec,
			wantError: "signature policy",
		},
		{
			name: "missing plugin entry",
			setup: func(t *testing.T) string {
				t.Helper()
				stateDir := t.TempDir()
				writeLockTestLockFile(t, stateDir, lockTestEntry("other", "1.0.0", "attestation"))
				return stateDir
			},
			spec:      spec,
			wantError: "is not locked",
		},
		{
			name: "corrupt lock file",
			setup: func(t *testing.T) string {
				t.Helper()
				stateDir := t.TempDir()
				writeLockTestFile(t, stateDir, nibharness.LockFileName, "{not json")
				return stateDir
			},
			spec:      spec,
			wantError: "plugin lockfile",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := harness.VerifyHarnessLocks(tt.setup(t), []harness.Spec{tt.spec}, nibharness.LockOptions{})

			require.ErrorContains(t, err, tt.wantError)
		})
	}
}

func lockTestEntry(name, version, signature string) nibharness.PluginLockEntry {
	return nibharness.PluginLockEntry{
		Name:              name,
		Source:            "github.com/acme/harness-" + name,
		Version:           version,
		VerifiedSignature: signature,
		Assets: map[string]nibharness.PluginAsset{
			"linux_amd64": {
				Filename: fmt.Sprintf("nib-harness-%s_linux_amd64.zip", name),
				SHA256:   strings.Repeat("a", 64),
			},
		},
	}
}

func writeLockTestLockFile(t *testing.T, stateDir string, entries ...nibharness.PluginLockEntry) {
	t.Helper()
	lockFile := nibharness.PluginLockFile{
		FormatVersion: nibharness.LockFormatVersion,
		Plugins:       entries,
	}
	require.NoError(t, nibharness.WriteLockFile(filepath.Join(stateDir, nibharness.LockFileName), lockFile))
}

func writeLockTestRawLockFile(t *testing.T, stateDir string, lockFile nibharness.PluginLockFile) {
	t.Helper()
	encoded, err := json.Marshal(lockFile)
	require.NoError(t, err)
	writeLockTestFile(t, stateDir, nibharness.LockFileName, string(encoded))
}
