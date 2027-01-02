package plan

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/lonegunmanb/r42/internal/harness"
	nibharness "github.com/lonegunmanb/sofa/nib/harness"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zclconf/go-cty/cty"
)

//nolint:paralleltest // mutates the package-level lock snapshot seam.
func TestSaveArchiveEmbedsVerifiedLockSnapshot(t *testing.T) {
	bundleDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(bundleDir, "keep.txt"), []byte("keep"), 0o644))
	planned := internalArchivePlan(t, bundleDir, nil)

	stateDir := t.TempDir()
	v1Lock := nibharness.PluginLockFile{
		FormatVersion: nibharness.LockFormatVersion,
		Plugins:       []nibharness.PluginLockEntry{internalArchiveLockEntry("demo", "1.0.0", "attestation")},
	}
	require.NoError(t, nibharness.WriteLockFile(filepath.Join(stateDir, nibharness.LockFileName), v1Lock))
	v1Raw, err := os.ReadFile(filepath.Join(stateDir, nibharness.LockFileName))
	require.NoError(t, err)
	v2Lock := nibharness.PluginLockFile{
		FormatVersion: nibharness.LockFormatVersion,
		Plugins:       []nibharness.PluginLockEntry{internalArchiveLockEntry("demo", "2.0.0", "attestation")},
	}
	spec := harness.Spec{
		Address:   "harness.demo",
		Name:      "demo",
		Source:    "github.com/acme/harness-demo",
		Version:   "1.0.0",
		Signature: "attestation",
	}

	original := verifyHarnessLockSnapshot
	t.Cleanup(func() { verifyHarnessLockSnapshot = original })
	verifyHarnessLockSnapshot = func(snapshotStateDir string, specs []harness.Spec, opts nibharness.LockOptions) ([]byte, error) {
		raw, readErr := original(snapshotStateDir, specs, opts)
		if readErr != nil {
			return nil, readErr
		}
		if writeErr := nibharness.WriteLockFile(filepath.Join(snapshotStateDir, nibharness.LockFileName), v2Lock); writeErr != nil {
			return nil, writeErr
		}
		return raw, nil
	}

	target := filepath.Join(t.TempDir(), "snapshot.r42plan")
	require.NoError(t, SaveArchive(target, planned, ArchiveOptions{
		StateDir:        stateDir,
		RemoteHarnesses: []harness.Spec{spec},
	}))

	loaded, err := LoadArchive(target)
	require.NoError(t, err)
	assert.Equal(t, v1Raw, loaded.PluginsLockRaw)
	var embedded nibharness.PluginLockFile
	require.NoError(t, json.Unmarshal(loaded.PluginsLockRaw, &embedded))
	require.Len(t, embedded.Plugins, 1)
	assert.Equal(t, "1.0.0", embedded.Plugins[0].Version)
}

func TestSaveArchiveRejectsPlanJSONExceedingMaxSingleFileBytes(t *testing.T) {
	t.Parallel()

	limits := archiveLimits{maxArchiveBytes: 64 << 10, maxSingleFileBytes: 4 << 10, maxEntries: 10}
	bundleDir := t.TempDir()
	planned := internalArchivePlan(t, bundleDir, []NodeSpec{{
		Address: "research.large",
		Kind:    "research",
		Config: cty.ObjectVal(map[string]cty.Value{
			"prompt": cty.StringVal(strings.Repeat("x", 4096)),
		}),
	}})
	planJSON, err := Marshal(planned)
	require.NoError(t, err)
	require.Greater(t, int64(len(planJSON)), limits.maxSingleFileBytes)

	targetDir := t.TempDir()
	target := filepath.Join(targetDir, "existing.r42plan")
	require.NoError(t, os.WriteFile(target, []byte("sentinel"), 0o600))

	err = saveArchive(target, planned, ArchiveOptions{BundleDir: bundleDir}, limits)
	require.ErrorContains(t, err, "maximum file size")
	content, err := os.ReadFile(target)
	require.NoError(t, err)
	assert.Equal(t, []byte("sentinel"), content)
	entries, err := os.ReadDir(targetDir)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Equal(t, "existing.r42plan", entries[0].Name())
}

func TestLoadArchiveRejectsDecompressedStreamOverArchiveLimit(t *testing.T) {
	t.Parallel()

	limits := archiveLimits{maxArchiveBytes: 3000, maxSingleFileBytes: 2048, maxEntries: 10}
	files := []struct {
		name    string
		content []byte
	}{
		{name: "bundle/first.txt", content: bytes.Repeat([]byte("a"), 1500)},
		{name: "bundle/second.txt", content: bytes.Repeat([]byte("b"), 1500)},
	}
	var payloadTotal int64
	for _, file := range files {
		require.LessOrEqual(t, int64(len(file.content)), limits.maxSingleFileBytes)
		payloadTotal += int64(len(file.content))
	}
	require.Equal(t, limits.maxArchiveBytes, payloadTotal)

	path := filepath.Join(t.TempDir(), "stream-boundary.r42plan")
	out, err := os.Create(path)
	require.NoError(t, err)
	gz := gzip.NewWriter(out)
	gz.ModTime = time.Time{}
	counter := &internalCountingWriter{w: gz}
	tw := tar.NewWriter(counter)
	for _, file := range files {
		require.NoError(t, tw.WriteHeader(&tar.Header{
			Name:     file.name,
			Mode:     0o644,
			Size:     int64(len(file.content)),
			ModTime:  time.Unix(0, 0).UTC(),
			Typeflag: tar.TypeReg,
		}))
		_, err = tw.Write(file.content)
		require.NoError(t, err)
	}
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
	require.NoError(t, out.Close())
	require.Greater(t, counter.count, limits.maxArchiveBytes)

	_, err = loadArchive(path, limits)
	require.ErrorContains(t, err, "decompressed")
	assert.NotContains(t, err.Error(), "truncated")
}

//nolint:paralleltest // mutates the package-level bundle read seam.
func TestSaveArchiveRejectsBundleEntryReplacedBySymlink(t *testing.T) {
	bundleDir := t.TempDir()
	promptPath := filepath.Join(bundleDir, "prompt.txt")
	require.NoError(t, os.WriteFile(promptPath, []byte("legit"), 0o644))
	outsideDir := t.TempDir()
	outsidePath := filepath.Join(outsideDir, "secret.txt")
	require.NoError(t, os.WriteFile(outsidePath, []byte("outside-secret"), 0o600))
	planned := internalArchivePlan(t, bundleDir, nil)
	targetDir := t.TempDir()
	target := filepath.Join(targetDir, "swap.r42plan")

	original := readBundleEntryFile
	t.Cleanup(func() { readBundleEntryFile = original })
	readBundleEntryFile = func(filePath string, inspected fs.FileInfo, maxBytes int64) ([]byte, error) {
		if filepath.Base(filePath) == "prompt.txt" {
			if err := os.Remove(filePath); err != nil {
				return nil, err
			}
			if err := os.Symlink(outsidePath, filePath); err != nil {
				return nil, err
			}
		}
		return original(filePath, inspected, maxBytes)
	}

	err := SaveArchive(target, planned, ArchiveOptions{BundleDir: bundleDir})
	require.ErrorContains(t, err, "changed")
	assert.NotContains(t, err.Error(), "outside-secret")
	assert.NoFileExists(t, target)
	entries, err := os.ReadDir(targetDir)
	require.NoError(t, err)
	assert.Empty(t, entries)
}

//nolint:paralleltest // mutates the package-level magic-read seam.
func TestLoadDispatchesFromOriginalOpenHandle(t *testing.T) {
	dir := t.TempDir()
	v1Path := filepath.Join(dir, "current.r42plan")
	v2Path := filepath.Join(dir, "replacement.r42plan")
	v1Plan := internalArchivePlan(t, dir, []NodeSpec{{
		Address: "research.v1",
		Kind:    "research",
		Config:  cty.ObjectVal(map[string]cty.Value{"model": cty.StringVal("v1")}),
	}})
	v2Plan := internalArchivePlan(t, dir, []NodeSpec{{
		Address: "research.v2",
		Kind:    "research",
		Config:  cty.ObjectVal(map[string]cty.Value{"model": cty.StringVal("v2")}),
	}})
	v1Bytes, err := Marshal(v1Plan)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(v1Path, v1Bytes, 0o600))
	require.NoError(t, SaveArchive(v2Path, v2Plan, ArchiveOptions{BundleDir: t.TempDir()}))
	staged := filepath.Join(dir, "staged.r42plan")
	require.NoError(t, os.Rename(v2Path, staged))

	original := afterPlanMagicRead
	t.Cleanup(func() { afterPlanMagicRead = original })
	var hookErr error
	replaced := false
	afterPlanMagicRead = func() {
		if replaced {
			return
		}
		replaced = true
		hookErr = os.Rename(staged, v1Path)
	}

	loadedV1, err := Load(v1Path)
	if hookErr != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("atomic replacement of an open file is unavailable: %v", hookErr)
		}
		require.NoError(t, hookErr)
	}
	require.NoError(t, err)
	internalAssertPlanJSONEqual(t, v1Plan, loadedV1)

	loadedArchive, err := LoadArchive(v1Path)
	require.NoError(t, err)
	internalAssertPlanJSONEqual(t, v2Plan, loadedArchive.Plan)
}

func internalArchivePlan(t *testing.T, directory string, nodes []NodeSpec) *Plan {
	t.Helper()
	planned, err := NewWithContextAndLocals(directory, nodes, map[string]OutputSpec{
		"answer": {Value: cty.StringVal("42")},
	}, nil, nil)
	require.NoError(t, err)
	return planned
}

func internalAssertPlanJSONEqual(t *testing.T, expected, actual *Plan) {
	t.Helper()
	expectedJSON, err := Marshal(expected)
	require.NoError(t, err)
	actualJSON, err := Marshal(actual)
	require.NoError(t, err)
	assert.JSONEq(t, string(expectedJSON), string(actualJSON))
}

func internalArchiveLockEntry(name, version, signature string) nibharness.PluginLockEntry {
	return nibharness.PluginLockEntry{
		Name:              name,
		Source:            "github.com/acme/harness-" + name,
		Version:           version,
		VerifiedSignature: signature,
		Assets: map[string]nibharness.PluginAsset{
			"linux_amd64": {
				Filename: "nib-harness-" + name + "_linux_amd64.zip",
				SHA256:   strings.Repeat("a", 64),
			},
		},
	}
}

type internalCountingWriter struct {
	w     io.Writer
	count int64
}

func (w *internalCountingWriter) Write(p []byte) (int, error) {
	n, err := w.w.Write(p)
	w.count += int64(n)
	return n, err
}
