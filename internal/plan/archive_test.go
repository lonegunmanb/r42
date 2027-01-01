package plan_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/lonegunmanb/r42/internal/harness"
	"github.com/lonegunmanb/r42/internal/plan"
	s3spec "github.com/lonegunmanb/r42/internal/s3/spec"
	nibharness "github.com/lonegunmanb/sofa/nib/harness"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zclconf/go-cty/cty"
)

func TestSaveArchiveIsDeterministicAndLoadRoundTrips(t *testing.T) {
	t.Parallel()

	bundleDir := t.TempDir()
	archiveWriteFile(t, filepath.Join(bundleDir, "config.txt"), "hello", 0o644)
	archiveWriteFile(t, filepath.Join(bundleDir, "scripts", "run.sh"), "#!/bin/sh\necho hi\n", 0o755)
	archiveWriteFile(t, filepath.Join(bundleDir, "docs", "readme.md"), "# docs\n", 0o644)

	planned := archivePlan(t, t.TempDir(), []plan.NodeSpec{{
		Address: "research.static.demo",
		Kind:    "research",
		Config: cty.ObjectVal(map[string]cty.Value{
			"model": cty.StringVal("test-model"),
		}),
	}})
	options := plan.ArchiveOptions{BundleDir: bundleDir}

	outputDir := t.TempDir()
	firstPath := filepath.Join(outputDir, "first.r42plan")
	secondPath := filepath.Join(outputDir, "second.r42plan")
	require.NoError(t, plan.SaveArchive(firstPath, planned, options))
	require.NoError(t, plan.SaveArchive(secondPath, planned, options))

	firstBytes, err := os.ReadFile(firstPath)
	require.NoError(t, err)
	secondBytes, err := os.ReadFile(secondPath)
	require.NoError(t, err)
	assert.Equal(t, firstBytes, secondBytes)
	if runtime.GOOS != "windows" {
		info, statErr := os.Stat(firstPath)
		require.NoError(t, statErr)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}

	entries := archiveReadEntries(t, firstPath)
	modes := make(map[string]int64, len(entries))
	for _, entry := range entries {
		modes[entry.name] = entry.mode
	}
	assert.Equal(t, int64(0o644), modes["bundle/config.txt"])
	assert.Equal(t, int64(0o644), modes["manifest.json"])
	assert.Equal(t, int64(0o644), modes["plan.json"])
	if runtime.GOOS != "windows" {
		assert.Equal(t, int64(0o755), modes["bundle/scripts/run.sh"])
	}

	loaded, err := plan.Load(firstPath)
	require.NoError(t, err)
	archiveAssertPlansEqual(t, planned, loaded)

	archive, err := plan.LoadArchive(firstPath)
	require.NoError(t, err)
	assert.Equal(t, 2, archive.Manifest.FormatVersion)
	planBytes, err := plan.Marshal(planned)
	require.NoError(t, err)
	assert.Equal(t, archiveSHA256Hex(planBytes), archive.Manifest.PlanSHA256)
	assert.Len(t, archive.Manifest.BundleSHA256, 64)
	assert.False(t, archive.Manifest.HasPluginsLock)
	assert.Empty(t, archive.Manifest.PluginsLockSHA256)
	assert.Empty(t, archive.PluginsLockRaw)
	archiveAssertPlansEqual(t, planned, archive.Plan)

	dstDir := filepath.Join(t.TempDir(), "bundle-out")
	require.NoError(t, archive.ExtractBundle(dstDir))
	archiveAssertFileContent(t, filepath.Join(dstDir, "config.txt"), "hello")
	archiveAssertFileContent(t, filepath.Join(dstDir, "scripts", "run.sh"), "#!/bin/sh\necho hi\n")
	archiveAssertFileContent(t, filepath.Join(dstDir, "docs", "readme.md"), "# docs\n")
	if runtime.GOOS != "windows" {
		info, statErr := os.Stat(filepath.Join(dstDir, "scripts", "run.sh"))
		require.NoError(t, statErr)
		assert.Equal(t, os.FileMode(0o755), info.Mode().Perm())
		info, statErr = os.Stat(filepath.Join(dstDir, "config.txt"))
		require.NoError(t, statErr)
		assert.Equal(t, os.FileMode(0o644), info.Mode().Perm())
	}
	require.Error(t, archive.ExtractBundle(""))

	// v1 bare JSON compatibility with leading whitespace and UTF-8 BOM.
	v1Dir := t.TempDir()
	whitespacePath := filepath.Join(v1Dir, "whitespace.r42plan")
	require.NoError(t, os.WriteFile(whitespacePath, append([]byte(" \n\t"), planBytes...), 0o600))
	whitespacePlan, err := plan.Load(whitespacePath)
	require.NoError(t, err)
	archiveAssertPlansEqual(t, planned, whitespacePlan)

	bomPath := filepath.Join(v1Dir, "bom.r42plan")
	require.NoError(t, os.WriteFile(bomPath, append([]byte{0xEF, 0xBB, 0xBF}, planBytes...), 0o600))
	bomPlan, err := plan.Load(bomPath)
	require.NoError(t, err)
	archiveAssertPlansEqual(t, planned, bomPlan)

	_, err = plan.LoadArchive(filepath.Join(v1Dir, "missing.r42plan"))
	require.Error(t, err)
}

func TestSaveArchiveRejectsNilPlan(t *testing.T) {
	t.Parallel()

	err := plan.SaveArchive(filepath.Join(t.TempDir(), "plan.r42plan"), nil, plan.ArchiveOptions{})

	require.Error(t, err)
}

func TestLoadArchiveRejectsTampering(t *testing.T) {
	t.Parallel()

	bundleDir := t.TempDir()
	archiveWriteFile(t, filepath.Join(bundleDir, "config.txt"), "hello", 0o644)
	planned := archivePlan(t, bundleDir, []plan.NodeSpec{{
		Address: "research.static.demo",
		Kind:    "research",
		Config:  cty.EmptyObjectVal,
	}})
	basePath := filepath.Join(t.TempDir(), "base.r42plan")
	require.NoError(t, plan.SaveArchive(basePath, planned, plan.ArchiveOptions{}))

	tests := []struct {
		name      string
		mutate    func(t *testing.T, entries []archiveTestEntry) []archiveTestEntry
		wantError string
	}{
		{
			name: "plan byte tampered",
			mutate: func(t *testing.T, entries []archiveTestEntry) []archiveTestEntry {
				t.Helper()
				index := archiveFindEntry(t, entries, "plan.json")
				entries[index].content = append(entries[index].content, ' ')
				return entries
			},
			wantError: "plan.json sha256 mismatch",
		},
		{
			name: "bundle byte tampered",
			mutate: func(t *testing.T, entries []archiveTestEntry) []archiveTestEntry {
				t.Helper()
				index := archiveFindEntry(t, entries, "bundle/config.txt")
				entries[index].content = []byte("hellO")
				return entries
			},
			wantError: "bundle sha256 mismatch",
		},
		{
			name: "unsupported format version",
			mutate: func(t *testing.T, entries []archiveTestEntry) []archiveTestEntry {
				t.Helper()
				index := archiveFindEntry(t, entries, "manifest.json")
				var manifest plan.ArchiveManifest
				require.NoError(t, json.Unmarshal(entries[index].content, &manifest))
				manifest.FormatVersion = 1
				entries[index].content = archiveMarshalJSON(t, manifest)
				return entries
			},
			wantError: "format version",
		},
		{
			name: "has plugins lock true without entry",
			mutate: func(t *testing.T, entries []archiveTestEntry) []archiveTestEntry {
				t.Helper()
				index := archiveFindEntry(t, entries, "manifest.json")
				var manifest plan.ArchiveManifest
				require.NoError(t, json.Unmarshal(entries[index].content, &manifest))
				manifest.HasPluginsLock = true
				entries[index].content = archiveMarshalJSON(t, manifest)
				return entries
			},
			wantError: "HasPluginsLock",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			entries := archiveReadEntries(t, basePath)
			path := filepath.Join(t.TempDir(), "tampered.r42plan")
			archiveWriteEntries(t, path, tt.mutate(t, entries))

			_, err := plan.LoadArchive(path)
			require.ErrorContains(t, err, tt.wantError)
			_, err = plan.Load(path)
			require.Error(t, err)
		})
	}

	t.Run("plugins lock byte tampered", func(t *testing.T) {
		t.Parallel()

		stateDir := t.TempDir()
		writeArchiveLockFile(t, stateDir, archiveValidLockEntry("demo", "1.0.0", "attestation"))
		spec := archiveRemoteSpec("demo", "1.0.0", "attestation")
		withLockPath := filepath.Join(t.TempDir(), "with-lock.r42plan")
		require.NoError(t, plan.SaveArchive(withLockPath, planned, plan.ArchiveOptions{
			StateDir:        stateDir,
			RemoteHarnesses: []harness.Spec{spec},
		}))

		entries := archiveReadEntries(t, withLockPath)
		index := archiveFindEntry(t, entries, "plugins.lock.json")
		entries[index].content = bytes.Replace(
			entries[index].content,
			[]byte(strings.Repeat("a", 64)),
			[]byte(strings.Repeat("b", 64)),
			1,
		)
		tamperedPath := filepath.Join(t.TempDir(), "tampered-lock.r42plan")
		archiveWriteEntries(t, tamperedPath, entries)

		_, err := plan.LoadArchive(tamperedPath)
		require.ErrorContains(t, err, "plugins.lock.json sha256 mismatch")
	})

	t.Run("has plugins lock false with entry present", func(t *testing.T) {
		t.Parallel()

		stateDir := t.TempDir()
		writeArchiveLockFile(t, stateDir, archiveValidLockEntry("demo", "1.0.0", "attestation"))
		spec := archiveRemoteSpec("demo", "1.0.0", "attestation")
		withLockPath := filepath.Join(t.TempDir(), "with-lock.r42plan")
		require.NoError(t, plan.SaveArchive(withLockPath, planned, plan.ArchiveOptions{
			StateDir:        stateDir,
			RemoteHarnesses: []harness.Spec{spec},
		}))

		entries := archiveReadEntries(t, withLockPath)
		index := archiveFindEntry(t, entries, "manifest.json")
		var manifest plan.ArchiveManifest
		require.NoError(t, json.Unmarshal(entries[index].content, &manifest))
		manifest.HasPluginsLock = false
		manifest.PluginsLockSHA256 = ""
		entries[index].content = archiveMarshalJSON(t, manifest)
		tamperedPath := filepath.Join(t.TempDir(), "tampered-manifest.r42plan")
		archiveWriteEntries(t, tamperedPath, entries)

		_, err := plan.LoadArchive(tamperedPath)
		require.ErrorContains(t, err, "HasPluginsLock")
	})

	t.Run("gzip trailer corrupted", func(t *testing.T) {
		t.Parallel()

		raw, err := os.ReadFile(basePath)
		require.NoError(t, err)
		raw[len(raw)-1] ^= 0xff
		corruptedPath := filepath.Join(t.TempDir(), "corrupted-trailer.r42plan")
		require.NoError(t, os.WriteFile(corruptedPath, raw, 0o600))

		_, err = plan.LoadArchive(corruptedPath)
		require.Error(t, err)
	})
}

func TestLoadArchiveRejectsMaliciousEntries(t *testing.T) {
	t.Parallel()

	planBytes, err := plan.Marshal(archivePlan(t, t.TempDir(), nil))
	require.NoError(t, err)
	manifestBytes := archiveMarshalJSON(t, plan.ArchiveManifest{
		FormatVersion:  2,
		PlanSHA256:     archiveSHA256Hex(planBytes),
		BundleSHA256:   archiveSHA256Hex(nil),
		HasPluginsLock: false,
	})
	validEntries := []archiveTestEntry{
		{name: "manifest.json", mode: 0o644, content: manifestBytes},
		{name: "plan.json", mode: 0o644, content: planBytes},
	}

	tests := []struct {
		name      string
		entries   func() []archiveTestEntry
		wantError string
	}{
		{
			name: "duplicate plan.json",
			entries: func() []archiveTestEntry {
				result := slices.Clone(validEntries)
				result = append(result, archiveTestEntry{name: "plan.json", mode: 0o644, content: planBytes})
				return result
			},
			wantError: "duplicate",
		},
		{
			name: "unknown top-level entry",
			entries: func() []archiveTestEntry {
				result := slices.Clone(validEntries)
				result = append(result, archiveTestEntry{name: "evil.txt", mode: 0o644, content: []byte("x")})
				return result
			},
			wantError: "unknown",
		},
		{
			name: "parent traversal",
			entries: func() []archiveTestEntry {
				result := slices.Clone(validEntries)
				result = append(result, archiveTestEntry{name: "../escape.txt", mode: 0o644, content: []byte("x")})
				return result
			},
			wantError: "path",
		},
		{
			name: "nested parent traversal",
			entries: func() []archiveTestEntry {
				result := slices.Clone(validEntries)
				result = append(result, archiveTestEntry{name: "bundle/../escape.txt", mode: 0o644, content: []byte("x")})
				return result
			},
			wantError: "path",
		},
		{
			name: "absolute path",
			entries: func() []archiveTestEntry {
				result := slices.Clone(validEntries)
				result = append(result, archiveTestEntry{name: "/escape.txt", mode: 0o644, content: []byte("x")})
				return result
			},
			wantError: "path",
		},
		{
			name: "windows absolute path",
			entries: func() []archiveTestEntry {
				result := slices.Clone(validEntries)
				result = append(result, archiveTestEntry{name: "C:/escape.txt", mode: 0o644, content: []byte("x")})
				return result
			},
			wantError: "path",
		},
		{
			name: "symlink entry",
			entries: func() []archiveTestEntry {
				result := slices.Clone(validEntries)
				result = append(result, archiveTestEntry{
					name: "bundle/link", mode: 0o777, typeflag: tar.TypeSymlink, linkname: "../outside",
				})
				return result
			},
			wantError: "regular file",
		},
		{
			name: "hardlink entry",
			entries: func() []archiveTestEntry {
				result := slices.Clone(validEntries)
				result = append(result, archiveTestEntry{
					name: "bundle/hard", mode: 0o644, typeflag: tar.TypeLink, linkname: "plan.json",
				})
				return result
			},
			wantError: "regular file",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			parent := t.TempDir()
			archiveDir := filepath.Join(parent, "archives")
			require.NoError(t, os.MkdirAll(archiveDir, 0o755))
			path := filepath.Join(archiveDir, "malicious.r42plan")
			archiveWriteEntries(t, path, tt.entries())

			_, err := plan.LoadArchive(path)
			require.ErrorContains(t, err, tt.wantError)
			_, statErr := os.Stat(filepath.Join(parent, "escape.txt"))
			require.ErrorIs(t, statErr, os.ErrNotExist)
			_, statErr = os.Stat(filepath.Join(archiveDir, "escape.txt"))
			require.ErrorIs(t, statErr, os.ErrNotExist)
		})
	}
}

func TestLoadArchiveRejectsGzipBombs(t *testing.T) {
	t.Parallel()

	t.Run("compressed input exceeds max archive bytes", func(t *testing.T) {
		t.Parallel()

		path := filepath.Join(t.TempDir(), "sparse.r42plan")
		file, err := os.Create(path)
		require.NoError(t, err)
		_, err = file.Write([]byte{0x1f, 0x8b})
		require.NoError(t, err)
		require.NoError(t, file.Truncate(plan.MaxArchiveBytes+1))
		require.NoError(t, file.Close())

		_, err = plan.LoadArchive(path)
		require.ErrorContains(t, err, "compressed")
	})

	t.Run("declared archive size exceeds max archive bytes", func(t *testing.T) {
		t.Parallel()

		path := filepath.Join(t.TempDir(), "archive-bomb.r42plan")
		archiveWriteHeaderOnlyGzip(t, path, archiveUSTARHeader("bundle/huge", plan.MaxArchiveBytes+1, tar.TypeReg, ""))

		_, err := plan.LoadArchive(path)
		require.ErrorContains(t, err, "decompressed")
	})

	t.Run("declared single file exceeds max single file bytes", func(t *testing.T) {
		t.Parallel()

		path := filepath.Join(t.TempDir(), "file-bomb.r42plan")
		archiveWriteHeaderOnlyGzip(t, path, archiveUSTARHeader("bundle/big", plan.MaxSingleFileBytes+1, tar.TypeReg, ""))

		_, err := plan.LoadArchive(path)
		require.ErrorContains(t, err, "maximum file size")
	})

	t.Run("entry count exceeds max entries", func(t *testing.T) {
		t.Parallel()

		headers := make([][]byte, 0, plan.MaxEntries+1)
		for index := 0; index <= plan.MaxEntries; index++ {
			headers = append(headers, archiveUSTARHeader(fmt.Sprintf("bundle/f%05d", index), 0, tar.TypeReg, ""))
		}
		path := filepath.Join(t.TempDir(), "entries-bomb.r42plan")
		archiveWriteHeaderOnlyGzip(t, path, headers...)

		_, err := plan.LoadArchive(path)
		require.ErrorContains(t, err, "entry count")
	})
}

func TestSaveArchiveExcludesSecretsCaseInsensitively(t *testing.T) {
	t.Parallel()

	bundleDir := t.TempDir()
	archiveWriteFile(t, filepath.Join(bundleDir, "keep.txt"), "keep", 0o644)
	archiveWriteFile(t, filepath.Join(bundleDir, "sub", "keep2.txt"), "keep2", 0o644)
	excluded := []string{
		filepath.Join(bundleDir, "Secrets.R42VARS"),
		filepath.Join(bundleDir, "nested", "deep", "Other.r42vars"),
		filepath.Join(bundleDir, "nested", "deep", "vars.auto.r42vars"),
		filepath.Join(bundleDir, ".ENV"),
		filepath.Join(bundleDir, "nested", ".env.local"),
		filepath.Join(bundleDir, ".r42", "plugins.lock.json"),
		filepath.Join(bundleDir, "nested", ".r42", "tmp", "data.txt"),
		filepath.Join(bundleDir, ".git", "config"),
		filepath.Join(bundleDir, "nested", ".GIT", "HEAD"),
	}
	for _, path := range excluded {
		archiveWriteFile(t, path, "excluded-secret-value", 0o600)
	}

	planned := archivePlan(t, bundleDir, nil)
	path := filepath.Join(t.TempDir(), "excluded.r42plan")
	require.NoError(t, plan.SaveArchive(path, planned, plan.ArchiveOptions{}))

	entries := archiveReadEntries(t, path)
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.name)
		assert.NotContains(t, string(entry.content), "excluded-secret-value")
	}
	assert.Equal(t, []string{
		"bundle/keep.txt",
		"bundle/sub/keep2.txt",
		"manifest.json",
		"plan.json",
	}, names)
}

func TestSaveArchiveExcludesSymlinks(t *testing.T) {
	t.Parallel()

	bundleDir := t.TempDir()
	outsideDir := t.TempDir()
	outsideSecret := filepath.Join(outsideDir, "secret.txt")
	archiveWriteFile(t, outsideSecret, "outside-secret-value", 0o600)
	archiveWriteFile(t, filepath.Join(bundleDir, "keep.txt"), "keep", 0o644)
	if err := os.Symlink(outsideSecret, filepath.Join(bundleDir, "link.txt")); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(bundleDir, "dir-link")); err != nil {
		t.Skipf("directory symlink creation unavailable: %v", err)
	}

	planned := archivePlan(t, bundleDir, nil)
	path := filepath.Join(t.TempDir(), "symlinks.r42plan")
	require.NoError(t, plan.SaveArchive(path, planned, plan.ArchiveOptions{}))

	entries := archiveReadEntries(t, path)
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.name)
		assert.NotContains(t, string(entry.content), "outside-secret-value")
	}
	assert.Equal(t, []string{"bundle/keep.txt", "manifest.json", "plan.json"}, names)
}

func TestSaveArchiveVerifiesAndEmbedsPluginsLock(t *testing.T) {
	t.Parallel()

	bundleDir := t.TempDir()
	archiveWriteFile(t, filepath.Join(bundleDir, "keep.txt"), "keep", 0o644)
	planned := archivePlan(t, bundleDir, nil)
	stateDir := t.TempDir()
	writeArchiveLockFile(t, stateDir, archiveValidLockEntry("demo", "1.0.0", "attestation"))
	lockBytes, err := os.ReadFile(filepath.Join(stateDir, nibharness.LockFileName))
	require.NoError(t, err)
	spec := archiveRemoteSpec("demo", "1.0.0", "attestation")

	path := filepath.Join(t.TempDir(), "with-lock.r42plan")
	require.NoError(t, plan.SaveArchive(path, planned, plan.ArchiveOptions{
		StateDir:        stateDir,
		RemoteHarnesses: []harness.Spec{spec},
	}))

	entries := archiveReadEntries(t, path)
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.name)
	}
	assert.Contains(t, names, "plugins.lock.json")
	assert.NotContains(t, names, "bundle/.r42/plugins.lock.json")
	assert.Contains(t, names, "bundle/keep.txt")

	archive, err := plan.LoadArchive(path)
	require.NoError(t, err)
	assert.True(t, archive.Manifest.HasPluginsLock)
	assert.Equal(t, archiveSHA256Hex(lockBytes), archive.Manifest.PluginsLockSHA256)
	assert.Equal(t, lockBytes, archive.PluginsLockRaw)

	dstDir := filepath.Join(t.TempDir(), "bundle-out")
	require.NoError(t, archive.ExtractBundle(dstDir))
	assert.NoFileExists(t, filepath.Join(dstDir, ".r42", "plugins.lock.json"))
	assert.NoFileExists(t, filepath.Join(dstDir, "plugins.lock.json"))
}

func TestSaveArchiveFailsClosedOnInvalidHarnessLocks(t *testing.T) {
	t.Parallel()

	bundleDir := t.TempDir()
	planned := archivePlan(t, bundleDir, nil)

	tests := []struct {
		name      string
		setup     func(t *testing.T) (string, harness.Spec)
		wantError string
	}{
		{
			name: "missing lock",
			setup: func(t *testing.T) (string, harness.Spec) {
				t.Helper()
				return t.TempDir(), archiveRemoteSpec("demo", "1.0.0", "attestation")
			},
			wantError: "plugin lockfile",
		},
		{
			name: "version drift",
			setup: func(t *testing.T) (string, harness.Spec) {
				t.Helper()
				stateDir := t.TempDir()
				writeArchiveLockFile(t, stateDir, archiveValidLockEntry("demo", "1.0.0", "attestation"))
				return stateDir, archiveRemoteSpec("demo", "2.0.0", "attestation")
			},
			wantError: "lockfile mismatch",
		},
		{
			name: "tampered digest",
			setup: func(t *testing.T) (string, harness.Spec) {
				t.Helper()
				stateDir := t.TempDir()
				entry := archiveValidLockEntry("demo", "1.0.0", "attestation")
				asset := entry.Assets["linux_amd64"]
				asset.SHA256 = strings.Repeat("z", 64)
				entry.Assets["linux_amd64"] = asset
				writeArchiveLockFile(t, stateDir, entry)
				return stateDir, archiveRemoteSpec("demo", "1.0.0", "attestation")
			},
			wantError: "plugin lockfile",
		},
		{
			name: "signature downgrade",
			setup: func(t *testing.T) (string, harness.Spec) {
				t.Helper()
				stateDir := t.TempDir()
				writeArchiveLockFile(t, stateDir, archiveValidLockEntry("demo", "1.0.0", "none"))
				return stateDir, archiveRemoteSpec("demo", "1.0.0", "attestation")
			},
			wantError: "signature policy",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			stateDir, spec := tt.setup(t)
			targetDir := t.TempDir()
			targetPath := filepath.Join(targetDir, "failed.r42plan")
			err := plan.SaveArchive(targetPath, planned, plan.ArchiveOptions{
				StateDir:        stateDir,
				RemoteHarnesses: []harness.Spec{spec},
			})
			require.ErrorContains(t, err, tt.wantError)
			assert.NoFileExists(t, targetPath)
			entries, readErr := os.ReadDir(targetDir)
			require.NoError(t, readErr)
			assert.Empty(t, entries)

			existingPath := filepath.Join(targetDir, "existing.r42plan")
			require.NoError(t, os.WriteFile(existingPath, []byte("sentinel"), 0o600))
			err = plan.SaveArchive(existingPath, planned, plan.ArchiveOptions{
				StateDir:        stateDir,
				RemoteHarnesses: []harness.Spec{spec},
			})
			require.ErrorContains(t, err, tt.wantError)
			content, readErr := os.ReadFile(existingPath)
			require.NoError(t, readErr)
			assert.Equal(t, []byte("sentinel"), content)
			entries, readErr = os.ReadDir(targetDir)
			require.NoError(t, readErr)
			assert.Len(t, entries, 1)
		})
	}
}

func TestSaveArchivePlaintextSecretGuard(t *testing.T) {
	t.Parallel()

	bundleDir := t.TempDir()
	planned := archivePlan(t, bundleDir, []plan.NodeSpec{{
		Address: "model_provider.primary",
		Kind:    "model_provider",
		Config: cty.ObjectVal(map[string]cty.Value{
			"api_key": cty.StringVal("sk-secret-123"),
		}),
	}})
	targetDir := t.TempDir()
	targetPath := filepath.Join(targetDir, "guard.r42plan")

	err := plan.SaveArchive(targetPath, planned, plan.ArchiveOptions{})

	require.ErrorContains(t, err, "model_provider.primary")
	require.ErrorContains(t, err, "api_key")
	assert.NotContains(t, err.Error(), "sk-secret-123")
	assert.NoFileExists(t, targetPath)

	legacyPath := filepath.Join(targetDir, "legacy.r42plan")
	require.NoError(t, plan.SaveArchive(legacyPath, planned, plan.ArchiveOptions{
		AllowLegacyPlaintextSecrets: true,
	}))
	loaded, err := plan.LoadArchive(legacyPath)
	require.NoError(t, err)
	archiveAssertPlansEqual(t, planned, loaded.Plan)
}

func TestSaveArchiveSkipsDestinationInsideBundleDir(t *testing.T) {
	t.Parallel()

	bundleDir := t.TempDir()
	archiveWriteFile(t, filepath.Join(bundleDir, "keep.txt"), "keep", 0o644)
	planned := archivePlan(t, bundleDir, nil)
	options := plan.ArchiveOptions{BundleDir: bundleDir}
	target := filepath.Join(bundleDir, "research.r42plan")

	require.NoError(t, plan.SaveArchive(target, planned, options))
	first, err := os.ReadFile(target)
	require.NoError(t, err)
	require.NoError(t, plan.SaveArchive(target, planned, options))
	second, err := os.ReadFile(target)
	require.NoError(t, err)
	assert.Equal(t, first, second)

	entries := archiveReadEntries(t, target)
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.name)
	}
	assert.Equal(t, []string{"bundle/keep.txt", "manifest.json", "plan.json"}, names)

	legacyBundleDir := t.TempDir()
	archiveWriteFile(t, filepath.Join(legacyBundleDir, "keep.txt"), "keep", 0o644)
	legacyPlan := archivePlan(t, legacyBundleDir, nil)
	legacyTarget := filepath.Join(legacyBundleDir, "legacy.r42plan")
	v1Bytes, err := plan.Marshal(legacyPlan)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(legacyTarget, v1Bytes, 0o600))

	require.NoError(t, plan.SaveArchive(legacyTarget, legacyPlan, plan.ArchiveOptions{BundleDir: legacyBundleDir}))
	legacyEntries := archiveReadEntries(t, legacyTarget)
	legacyNames := make([]string, 0, len(legacyEntries))
	for _, entry := range legacyEntries {
		legacyNames = append(legacyNames, entry.name)
	}
	assert.Equal(t, []string{"bundle/keep.txt", "manifest.json", "plan.json"}, legacyNames)
}

func TestSaveArchiveExcludesDotenvDirectorySubtrees(t *testing.T) {
	t.Parallel()

	bundleDir := t.TempDir()
	archiveWriteFile(t, filepath.Join(bundleDir, "nested", "keep.txt"), "keep", 0o644)
	archiveWriteFile(t, filepath.Join(bundleDir, "nested", ".ENV.local", "service.conf"), "secret-a", 0o600)
	archiveWriteFile(t, filepath.Join(bundleDir, ".env", "service.conf"), "secret-b", 0o600)

	path := filepath.Join(t.TempDir(), "dotenv-dirs.r42plan")
	require.NoError(t, plan.SaveArchive(path, archivePlan(t, bundleDir, nil), plan.ArchiveOptions{BundleDir: bundleDir}))

	entries := archiveReadEntries(t, path)
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.name)
		assert.NotContains(t, string(entry.content), "secret-a")
		assert.NotContains(t, string(entry.content), "secret-b")
	}
	assert.Equal(t, []string{"bundle/nested/keep.txt", "manifest.json", "plan.json"}, names)
}

func TestSaveArchiveRejectsSymlinkBundleRoot(t *testing.T) {
	t.Parallel()

	realDir := t.TempDir()
	archiveWriteFile(t, filepath.Join(realDir, "prompt.txt"), "prompt", 0o644)
	linkDir := filepath.Join(t.TempDir(), "current")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	planned := archivePlan(t, realDir, nil)
	targetDir := t.TempDir()
	target := filepath.Join(targetDir, "symlink-root.r42plan")

	err := plan.SaveArchive(target, planned, plan.ArchiveOptions{BundleDir: linkDir})

	require.ErrorContains(t, err, "symlink")
	assert.NoFileExists(t, target)
	entries, readErr := os.ReadDir(targetDir)
	require.NoError(t, readErr)
	assert.Empty(t, entries)
}

func TestSaveArchiveRejectsCaseInsensitiveBundleCollision(t *testing.T) {
	t.Parallel()

	bundleDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(bundleDir, "Prompt.txt"), []byte("upper"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(bundleDir, "prompt.txt"), []byte("lower"), 0o644))
	entries, err := os.ReadDir(bundleDir)
	require.NoError(t, err)
	if len(entries) < 2 {
		t.Skip("filesystem is case-insensitive; case-colliding files cannot coexist")
	}
	target := filepath.Join(t.TempDir(), "collision.r42plan")

	err = plan.SaveArchive(target, archivePlan(t, bundleDir, nil), plan.ArchiveOptions{BundleDir: bundleDir})

	require.ErrorContains(t, err, "case")
	assert.NoFileExists(t, target)
}

func TestLoadArchiveRejectsCaseInsensitiveBundleCollision(t *testing.T) {
	t.Parallel()

	planBytes, err := plan.Marshal(archivePlan(t, t.TempDir(), nil))
	require.NoError(t, err)
	contents := map[string][]byte{
		"Prompt.txt": []byte("upper"),
		"prompt.txt": []byte("lower"),
	}
	modes := map[string]int64{"Prompt.txt": 0o644, "prompt.txt": 0o644}
	manifestBytes := archiveMarshalJSON(t, plan.ArchiveManifest{
		FormatVersion: 2,
		PlanSHA256:    archiveSHA256Hex(planBytes),
		BundleSHA256:  archiveTestBundleSHA256([]string{"Prompt.txt", "prompt.txt"}, modes, contents),
	})
	archivePath := filepath.Join(t.TempDir(), "collision.r42plan")
	archiveWriteEntries(t, archivePath, []archiveTestEntry{
		{name: "manifest.json", mode: 0o644, content: manifestBytes},
		{name: "plan.json", mode: 0o644, content: planBytes},
		{name: "bundle/Prompt.txt", mode: 0o644, content: contents["Prompt.txt"]},
		{name: "bundle/prompt.txt", mode: 0o644, content: contents["prompt.txt"]},
	})
	dstDir := filepath.Join(t.TempDir(), "extract")

	_, err = plan.LoadArchive(archivePath)

	require.ErrorContains(t, err, "case")
	_, statErr := os.Stat(dstDir)
	require.ErrorIs(t, statErr, os.ErrNotExist)
}

func TestLoadArchiveRejectsBundleModeOutsideAllowedSet(t *testing.T) {
	t.Parallel()

	bundleDir := t.TempDir()
	archiveWriteFile(t, filepath.Join(bundleDir, "prompt.txt"), "hello", 0o644)
	planned := archivePlan(t, bundleDir, nil)
	basePath := filepath.Join(t.TempDir(), "base.r42plan")
	require.NoError(t, plan.SaveArchive(basePath, planned, plan.ArchiveOptions{BundleDir: bundleDir}))

	entries := archiveReadEntries(t, basePath)
	index := archiveFindEntry(t, entries, "bundle/prompt.txt")
	require.Equal(t, int64(0o644), entries[index].mode)
	entries[index].mode = 0o600
	tamperedPath := filepath.Join(t.TempDir(), "changed-mode.r42plan")
	archiveWriteEntries(t, tamperedPath, entries)

	_, err := plan.LoadArchive(tamperedPath)

	require.ErrorContains(t, err, "mode")
}

func TestSaveArchiveRejectsUnsupportedBackslashPath(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("windows does not permit a literal backslash in a file name")
	}

	bundleDir := t.TempDir()
	archiveWriteFile(t, filepath.Join(bundleDir, "nested", "keep.txt"), "keep", 0o644)
	badPath := filepath.Join(bundleDir, `bad\name.txt`)
	require.NoError(t, os.WriteFile(badPath, []byte("bad"), 0o644))
	planned := archivePlan(t, bundleDir, nil)
	targetDir := t.TempDir()
	target := filepath.Join(targetDir, "existing.r42plan")
	require.NoError(t, os.WriteFile(target, []byte("sentinel"), 0o600))

	err := plan.SaveArchive(target, planned, plan.ArchiveOptions{BundleDir: bundleDir})

	require.ErrorContains(t, err, "POSIX")
	content, readErr := os.ReadFile(target)
	require.NoError(t, readErr)
	assert.Equal(t, []byte("sentinel"), content)
	dirEntries, readErr := os.ReadDir(targetDir)
	require.NoError(t, readErr)
	assert.Len(t, dirEntries, 1)

	require.NoError(t, os.Remove(badPath))
	require.NoError(t, plan.SaveArchive(target, planned, plan.ArchiveOptions{BundleDir: bundleDir}))
	loaded, err := plan.LoadArchive(target)
	require.NoError(t, err)
	dstDir := filepath.Join(t.TempDir(), "bundle-out")
	require.NoError(t, loaded.ExtractBundle(dstDir))
	archiveAssertFileContent(t, filepath.Join(dstDir, "nested", "keep.txt"), "keep")
}

func TestSaveArchiveRejectsSupportedPlaintextCredentials(t *testing.T) {
	t.Parallel()

	bundleDir := t.TempDir()
	sessionToken := "synthetic-session-token-9f3a"
	accessKeyRef := "AWS_ACCESS_KEY_ID"
	secretKeyRef := "AWS_SECRET_ACCESS_KEY"
	s3Snapshot, err := s3spec.EncodeFolderPlan(s3spec.ProviderConfig{
		Region:          "us-east-1",
		AccessKeyRef:    &accessKeyRef,
		SecretKeyRef:    &secretKeyRef,
		SessionToken:    &sessionToken,
		ForcePathStyle:  false,
		SessionTokenRef: nil,
	}, s3spec.FolderConfig{Bucket: "reports", Source: "s3"})
	require.NoError(t, err)
	s3Plan := archivePlan(t, bundleDir, []plan.NodeSpec{{
		Address: "s3_folder.reports",
		Kind:    "s3_folder",
		Config:  s3Snapshot,
	}})
	s3TargetDir := t.TempDir()
	s3Target := filepath.Join(s3TargetDir, "s3-literal.r42plan")

	err = plan.SaveArchive(s3Target, s3Plan, plan.ArchiveOptions{BundleDir: bundleDir})

	require.ErrorContains(t, err, "s3_folder.reports")
	require.ErrorContains(t, err, "SessionToken")
	assert.NotContains(t, err.Error(), sessionToken)
	assert.NoFileExists(t, s3Target)
	s3Entries, readErr := os.ReadDir(s3TargetDir)
	require.NoError(t, readErr)
	assert.Empty(t, s3Entries)

	const authValue = "Bearer synthetic-auth-token-7c2d"
	modelPlan := archivePlan(t, bundleDir, []plan.NodeSpec{{
		Address: "research.model",
		Kind:    "research",
		Config: cty.ObjectVal(map[string]cty.Value{
			"payload": cty.StringVal(`{"provider":{"headers":{"Authorization":"` + authValue + `"}}}`),
		}),
	}})
	modelTargetDir := t.TempDir()
	modelTarget := filepath.Join(modelTargetDir, "model-auth.r42plan")

	err = plan.SaveArchive(modelTarget, modelPlan, plan.ArchiveOptions{BundleDir: bundleDir})

	require.ErrorContains(t, err, "research.model")
	require.ErrorContains(t, err, "Authorization")
	assert.NotContains(t, err.Error(), authValue)
	assert.NoFileExists(t, modelTarget)
	modelEntries, readErr := os.ReadDir(modelTargetDir)
	require.NoError(t, readErr)
	assert.Empty(t, modelEntries)

	sessionTokenRef := "AWS_SESSION_TOKEN"
	acceptedSnapshot, err := s3spec.EncodeFolderPlan(s3spec.ProviderConfig{
		Region:          "us-east-1",
		AccessKeyRef:    &accessKeyRef,
		SecretKeyRef:    &secretKeyRef,
		SessionTokenRef: &sessionTokenRef,
	}, s3spec.FolderConfig{Bucket: "reports", Source: "s3"})
	require.NoError(t, err)
	acceptedPlan := archivePlan(t, bundleDir, []plan.NodeSpec{
		{Address: "s3_folder.reports", Kind: "s3_folder", Config: acceptedSnapshot},
		{
			Address: "research.model",
			Kind:    "research",
			Config: cty.ObjectVal(map[string]cty.Value{
				"payload": cty.StringVal(`{"provider":{"headers":{"X-Project":"r42"},"session_token_ref":"AWS_SESSION_TOKEN"}}`),
			}),
		},
	})
	acceptedTarget := filepath.Join(t.TempDir(), "accepted.r42plan")
	require.NoError(t, plan.SaveArchive(acceptedTarget, acceptedPlan, plan.ArchiveOptions{BundleDir: bundleDir}))
	loaded, err := plan.LoadArchive(acceptedTarget)
	require.NoError(t, err)
	archiveAssertPlansEqual(t, acceptedPlan, loaded.Plan)
}

func TestExtractBundleDoesNotMutateHardlinkedDestinationTarget(t *testing.T) {
	t.Parallel()

	priorDir := t.TempDir()
	priorPath := filepath.Join(priorDir, "prompt.txt")
	archiveWriteFile(t, priorPath, "prior", 0o600)
	if runtime.GOOS != "windows" {
		require.NoError(t, os.Chmod(priorPath, 0o600))
	}
	dstDir := t.TempDir()
	dstPath := filepath.Join(dstDir, "prompt.txt")
	if err := os.Link(priorPath, dstPath); err != nil {
		t.Skipf("hard link creation unavailable: %v", err)
	}

	bundleDir := t.TempDir()
	archiveWriteFile(t, filepath.Join(bundleDir, "prompt.txt"), "restored", 0o644)
	planned := archivePlan(t, bundleDir, nil)
	archivePath := filepath.Join(t.TempDir(), "hardlink.r42plan")
	require.NoError(t, plan.SaveArchive(archivePath, planned, plan.ArchiveOptions{BundleDir: bundleDir}))
	loaded, err := plan.LoadArchive(archivePath)
	require.NoError(t, err)

	require.NoError(t, loaded.ExtractBundle(dstDir))

	archiveAssertFileContent(t, priorPath, "prior")
	if runtime.GOOS != "windows" {
		info, statErr := os.Stat(priorPath)
		require.NoError(t, statErr)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}
	archiveAssertFileContent(t, dstPath, "restored")
}

func archiveTestBundleSHA256(relPaths []string, modes map[string]int64, contents map[string][]byte) string {
	sorted := slices.Clone(relPaths)
	sort.Strings(sorted)
	hasher := sha256.New()
	for _, rel := range sorted {
		content := contents[rel]
		_, _ = fmt.Fprintf(hasher, "%s\x00%04o\x00%d\x00", rel, modes[rel], len(content))
		_, _ = hasher.Write(content)
	}
	return hex.EncodeToString(hasher.Sum(nil))
}

type archiveTestEntry struct {
	name     string
	mode     int64
	content  []byte
	typeflag byte
	linkname string
}

func archiveReadEntries(t *testing.T, path string) []archiveTestEntry {
	t.Helper()
	file, err := os.Open(path)
	require.NoError(t, err)
	defer func() { assert.NoError(t, file.Close()) }()
	gz, err := gzip.NewReader(file)
	require.NoError(t, err)
	defer func() { assert.NoError(t, gz.Close()) }()
	tr := tar.NewReader(gz)
	entries := make([]archiveTestEntry, 0)
	for {
		hdr, nextErr := tr.Next()
		if errors.Is(nextErr, io.EOF) {
			break
		}
		require.NoError(t, nextErr)
		content, readErr := io.ReadAll(tr)
		require.NoError(t, readErr)
		entries = append(entries, archiveTestEntry{
			name: hdr.Name, mode: hdr.Mode, content: content,
			typeflag: hdr.Typeflag, linkname: hdr.Linkname,
		})
	}
	return entries
}

func archiveWriteEntries(t *testing.T, path string, entries []archiveTestEntry) {
	t.Helper()
	file, err := os.Create(path)
	require.NoError(t, err)
	gz := gzip.NewWriter(file)
	gz.ModTime = time.Time{}
	tw := tar.NewWriter(gz)
	sorted := slices.Clone(entries)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].name < sorted[j].name })
	for _, entry := range sorted {
		typeflag := entry.typeflag
		if typeflag == 0 {
			typeflag = tar.TypeReg
		}
		mode := entry.mode
		if mode == 0 {
			mode = 0o644
		}
		size := int64(len(entry.content))
		if typeflag != tar.TypeReg {
			size = 0
		}
		hdr := &tar.Header{
			Name: entry.name, Mode: mode, Size: size,
			ModTime: time.Unix(0, 0).UTC(), Typeflag: typeflag, Linkname: entry.linkname,
		}
		require.NoError(t, tw.WriteHeader(hdr))
		if size > 0 {
			_, err = tw.Write(entry.content)
			require.NoError(t, err)
		}
	}
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
	require.NoError(t, file.Close())
}

func archiveFindEntry(t *testing.T, entries []archiveTestEntry, name string) int {
	t.Helper()
	for index, entry := range entries {
		if entry.name == name {
			return index
		}
	}
	t.Fatalf("archive entry %q not found", name)
	return -1
}

func archiveWriteHeaderOnlyGzip(t *testing.T, path string, headers ...[]byte) {
	t.Helper()
	file, err := os.Create(path)
	require.NoError(t, err)
	gz := gzip.NewWriter(file)
	for _, header := range headers {
		_, err = gz.Write(header)
		require.NoError(t, err)
	}
	require.NoError(t, gz.Close())
	require.NoError(t, file.Close())
}

func archiveUSTARHeader(name string, size int64, typeflag byte, linkname string) []byte {
	header := make([]byte, 512)
	copy(header[0:100], name)
	copy(header[100:108], fmt.Sprintf("%07o\x00", 0o644))
	copy(header[108:116], "0000000\x00")
	copy(header[116:124], "0000000\x00")
	copy(header[124:136], fmt.Sprintf("%011o\x00", size))
	copy(header[136:148], "00000000000\x00")
	copy(header[148:156], "        ")
	header[156] = typeflag
	copy(header[157:257], linkname)
	copy(header[257:263], "ustar\x00")
	copy(header[263:265], "00")
	checksum := 0
	for _, b := range header {
		checksum += int(b)
	}
	copy(header[148:156], fmt.Sprintf("%06o\x00 ", checksum))
	return header
}

func archiveWriteFile(t *testing.T, path, content string, perm os.FileMode) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(content), perm))
	if runtime.GOOS != "windows" {
		require.NoError(t, os.Chmod(path, perm))
	}
}

func archiveAssertFileContent(t *testing.T, path, expected string) {
	t.Helper()
	content, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, expected, string(content))
}

func archivePlan(t *testing.T, directory string, nodes []plan.NodeSpec) *plan.Plan {
	t.Helper()
	planned, err := plan.NewWithContextAndLocals(directory, nodes, map[string]plan.OutputSpec{
		"answer": {Value: cty.StringVal("42")},
	}, nil, nil)
	require.NoError(t, err)
	return planned
}

func archiveAssertPlansEqual(t *testing.T, expected, actual *plan.Plan) {
	t.Helper()
	expectedJSON, err := plan.Marshal(expected)
	require.NoError(t, err)
	actualJSON, err := plan.Marshal(actual)
	require.NoError(t, err)
	assert.JSONEq(t, string(expectedJSON), string(actualJSON))
}

func archiveSHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func archiveMarshalJSON(t *testing.T, value any) []byte {
	t.Helper()
	encoded, err := json.Marshal(value)
	require.NoError(t, err)
	return encoded
}

func archiveValidLockEntry(name, version, signature string) nibharness.PluginLockEntry {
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

func archiveRemoteSpec(name, version, signature string) harness.Spec {
	return harness.Spec{
		Address:   "harness." + name,
		Name:      name,
		Source:    "github.com/acme/harness-" + name,
		Version:   version,
		Signature: signature,
	}
}

func writeArchiveLockFile(t *testing.T, stateDir string, entries ...nibharness.PluginLockEntry) {
	t.Helper()
	lockFile := nibharness.PluginLockFile{
		FormatVersion: nibharness.LockFormatVersion,
		Plugins:       entries,
	}
	require.NoError(t, nibharness.WriteLockFile(filepath.Join(stateDir, nibharness.LockFileName), lockFile))
}
