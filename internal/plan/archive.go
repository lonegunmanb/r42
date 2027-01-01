package plan

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	cryptorand "crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/lonegunmanb/r42/internal/harness"
	nibharness "github.com/lonegunmanb/sofa/nib/harness"
)

const (
	// ArchiveFormatVersion is the frozen .r42plan archive manifest version.
	ArchiveFormatVersion = 2
	// MaxArchiveBytes bounds both the compressed archive and decompressed tar stream.
	MaxArchiveBytes int64 = 256 << 20
	// MaxSingleFileBytes bounds any single archive entry.
	MaxSingleFileBytes int64 = 64 << 20
	// MaxEntries bounds the number of tar entries in an archive.
	MaxEntries = 10000
)

var (
	errArchiveBudgetExceeded  = errors.New("plan archive decompressed size exceeded")
	windowsDrivePattern       = regexp.MustCompile(`^[A-Za-z]:`)
	verifyHarnessLockSnapshot = harness.ReadVerifiedHarnessLock
	readBundleEntryFile       = readInspectedBundleFile
	afterPlanMagicRead        = func() {}
)

type archiveLimits struct {
	maxArchiveBytes    int64
	maxSingleFileBytes int64
	maxEntries         int
}

func defaultArchiveLimits() archiveLimits {
	return archiveLimits{
		maxArchiveBytes:    MaxArchiveBytes,
		maxSingleFileBytes: MaxSingleFileBytes,
		maxEntries:         MaxEntries,
	}
}

// ArchiveOptions configures deterministic self-contained .r42plan v2 archives.
// SaveArchive verifies and embeds <StateDir>/plugins.lock.json only when
// RemoteHarnesses contains at least one non-local remote harness. A lockfile
// left behind for a plan without remote harnesses is intentionally ignored.
type ArchiveOptions struct {
	BundleDir                   string
	StateDir                    string
	RemoteHarnesses             []harness.Spec
	LockOpts                    nibharness.LockOptions
	AllowLegacyPlaintextSecrets bool
}

// ArchiveManifest is the integrity manifest stored at manifest.json.
type ArchiveManifest struct {
	FormatVersion     int    `json:"format_version"`
	PlanSHA256        string `json:"plan_sha256"`
	BundleSHA256      string `json:"bundle_sha256"`
	PluginsLockSHA256 string `json:"plugins_lock_sha256"`
	HasPluginsLock    bool   `json:"has_plugins_lock"`
}

// LoadedArchive is a fully verified in-memory archive snapshot.
type LoadedArchive struct {
	Plan           *Plan
	Manifest       ArchiveManifest
	PluginsLockRaw []byte
	bundleEntries  []bundleEntry
}

type bundleEntry struct {
	relPath string
	perm    int64
	content []byte
}

type archiveTarEntry struct {
	name    string
	perm    int64
	content []byte
}

type archiveRawEntry struct {
	mode    int64
	content []byte
}

// SaveArchive writes a deterministic, self-contained .r42plan v2 tar.gz archive
// atomically to path.
func SaveArchive(path string, planned *Plan, opts ArchiveOptions) error {
	return saveArchive(path, planned, opts, defaultArchiveLimits())
}

func saveArchive(path string, planned *Plan, opts ArchiveOptions, limits archiveLimits) error {
	if planned == nil {
		return fmt.Errorf("save plan archive: plan is nil")
	}
	if strings.TrimSpace(path) == "" {
		return fmt.Errorf("save plan archive: path is required")
	}
	if !opts.AllowLegacyPlaintextSecrets {
		if err := ValidateZeroPlaintextSecrets(planned); err != nil {
			return fmt.Errorf("save plan archive: %w", err)
		}
	}

	bundleDir := opts.BundleDir
	if bundleDir == "" {
		bundleDir = planned.Directory()
	}
	bundleEntries, err := collectBundleEntries(bundleDir, path, limits)
	if err != nil {
		return fmt.Errorf("save plan archive: %w", err)
	}
	if err = validateUniqueBundlePaths(bundleEntries); err != nil {
		return fmt.Errorf("save plan archive: %w", err)
	}
	pluginsLockRaw, err := archivePluginsLock(opts)
	if err != nil {
		return fmt.Errorf("save plan archive: %w", err)
	}
	planJSON, err := Marshal(planned)
	if err != nil {
		return fmt.Errorf("save plan archive: %w", err)
	}

	manifest := ArchiveManifest{
		FormatVersion:  ArchiveFormatVersion,
		PlanSHA256:     sha256Hex(planJSON),
		BundleSHA256:   computeBundleSHA256(bundleEntries),
		HasPluginsLock: len(pluginsLockRaw) > 0,
	}
	if manifest.HasPluginsLock {
		manifest.PluginsLockSHA256 = sha256Hex(pluginsLockRaw)
	}
	manifestJSON, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		// note: untested because ArchiveManifest contains only JSON-compatible fields.
		return fmt.Errorf("save plan archive: encode manifest: %w", err)
	}

	entries := make([]archiveTarEntry, 0, len(bundleEntries)+3)
	entries = append(entries,
		archiveTarEntry{name: "manifest.json", perm: 0o644, content: manifestJSON},
		archiveTarEntry{name: "plan.json", perm: 0o644, content: planJSON},
	)
	if manifest.HasPluginsLock {
		entries = append(entries, archiveTarEntry{name: "plugins.lock.json", perm: 0o644, content: pluginsLockRaw})
	}
	for _, entry := range bundleEntries {
		entries = append(entries, archiveTarEntry{
			name:    "bundle/" + entry.relPath,
			perm:    entry.perm,
			content: entry.content,
		})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].name < entries[j].name })
	if len(entries) > limits.maxEntries {
		return fmt.Errorf("save plan archive: archive exceeds maximum entry count of %d", limits.maxEntries)
	}
	for _, entry := range entries {
		if int64(len(entry.content)) > limits.maxSingleFileBytes {
			return fmt.Errorf(
				"save plan archive: archive entry %q exceeds maximum file size of %d bytes",
				entry.name, limits.maxSingleFileBytes,
			)
		}
	}
	if err = writeArchiveAtomic(path, entries, limits); err != nil {
		return fmt.Errorf("save plan archive: %w", err)
	}
	return nil
}

func archivePluginsLock(opts ArchiveOptions) ([]byte, error) {
	remote := make([]harness.Spec, 0, len(opts.RemoteHarnesses))
	for _, spec := range opts.RemoteHarnesses {
		if spec.LocalDiscovery {
			continue
		}
		remote = append(remote, spec)
	}
	if len(remote) == 0 {
		return nil, nil
	}
	encoded, err := verifyHarnessLockSnapshot(opts.StateDir, remote, opts.LockOpts)
	if err != nil {
		return nil, err
	}
	return encoded, nil
}

func collectBundleEntries(bundleDir, destinationPath string, limits archiveLimits) ([]bundleEntry, error) {
	if strings.TrimSpace(bundleDir) == "" {
		return nil, nil
	}
	info, err := os.Lstat(bundleDir)
	if err != nil {
		return nil, fmt.Errorf("bundle directory %q: %w", bundleDir, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("bundle directory %q must not be a symlink", bundleDir)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("bundle path %q is not a directory", bundleDir)
	}
	absBundle, err := filepath.Abs(bundleDir)
	if err != nil {
		return nil, fmt.Errorf("resolve bundle directory %q: %w", bundleDir, err)
	}
	absBundle = filepath.Clean(absBundle)

	var absDestination string
	var destinationInfo fs.FileInfo
	if strings.TrimSpace(destinationPath) != "" {
		absDestination, err = filepath.Abs(destinationPath)
		if err != nil {
			return nil, fmt.Errorf("resolve plan archive destination %q: %w", destinationPath, err)
		}
		absDestination = filepath.Clean(absDestination)
		if destInfo, statErr := os.Lstat(absDestination); statErr == nil {
			destinationInfo = destInfo
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return nil, fmt.Errorf("inspect plan archive destination %q: %w", destinationPath, statErr)
		}
	}

	entries := make([]bundleEntry, 0)
	var totalBytes int64
	err = filepath.WalkDir(absBundle, func(current string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		current = filepath.Clean(current)
		if current == absBundle {
			return nil
		}
		if absDestination != "" && current == absDestination {
			return nil
		}
		rel, err := filepath.Rel(absBundle, current)
		if err != nil {
			return fmt.Errorf("resolve bundle path %q: %w", current, err)
		}
		relSlash := filepath.ToSlash(rel)
		if hasExcludedBundleComponent(relSlash) {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("bundle entry %q is not a regular file", relSlash)
		}
		fileInfo, err := entry.Info()
		if err != nil {
			return fmt.Errorf("inspect bundle entry %q: %w", relSlash, err)
		}
		if destinationInfo != nil && os.SameFile(fileInfo, destinationInfo) {
			return nil
		}
		if err = validateBundleRelativePath(relSlash); err != nil {
			return fmt.Errorf("unsupported bundle entry: %w", err)
		}
		if fileInfo.Size() > limits.maxSingleFileBytes {
			return fmt.Errorf("bundle entry %q exceeds maximum file size of %d bytes", relSlash, limits.maxSingleFileBytes)
		}
		content, err := readBundleEntryFile(current, fileInfo, limits.maxSingleFileBytes)
		if err != nil {
			return fmt.Errorf("read bundle entry %q: %w", relSlash, err)
		}
		if len(entries) >= limits.maxEntries {
			return fmt.Errorf("bundle exceeds maximum entry count of %d", limits.maxEntries)
		}
		totalBytes += int64(len(content))
		if totalBytes > limits.maxArchiveBytes {
			return fmt.Errorf("bundle exceeds maximum decompressed size of %d bytes", limits.maxArchiveBytes)
		}
		perm := int64(0o644)
		if fileInfo.Mode().Perm()&0o111 != 0 {
			perm = 0o755
		}
		entries = append(entries, bundleEntry{relPath: relSlash, perm: perm, content: content})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].relPath < entries[j].relPath })
	return entries, nil
}

func readInspectedBundleFile(filePath string, inspected fs.FileInfo, maxBytes int64) ([]byte, error) {
	file, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	handleInfo, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !handleInfo.Mode().IsRegular() || !os.SameFile(inspected, handleInfo) {
		return nil, fmt.Errorf("bundle entry changed during collection")
	}
	content, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(content)) > maxBytes {
		return nil, fmt.Errorf("file exceeds maximum size of %d bytes", maxBytes)
	}
	return content, nil
}

func hasExcludedBundleComponent(relSlash string) bool {
	for component := range strings.SplitSeq(relSlash, "/") {
		if isExcludedBundleComponent(component) {
			return true
		}
	}
	return false
}

func isExcludedBundleComponent(name string) bool {
	lower := strings.ToLower(name)
	switch lower {
	case ".r42", ".git", ".env":
		return true
	}
	return strings.HasPrefix(lower, ".env.") || strings.HasSuffix(lower, ".r42vars")
}

func validateUniqueBundlePaths(entries []bundleEntry) error {
	files := make(map[string]string, len(entries))
	dirs := make(map[string]string, len(entries))
	for _, entry := range entries {
		if err := validateBundleRelativePath(entry.relPath); err != nil {
			return fmt.Errorf("bundle entry %q: %w", entry.relPath, err)
		}
		folded := strings.ToLower(entry.relPath)
		if previous, exists := files[folded]; exists {
			return fmt.Errorf("bundle entries %q and %q collide case-insensitively", previous, entry.relPath)
		}
		if previous, exists := dirs[folded]; exists {
			return fmt.Errorf("bundle entry %q conflicts with directory used by %q", entry.relPath, previous)
		}
		files[folded] = entry.relPath
		for dir := path.Dir(entry.relPath); dir != "." && dir != "/"; dir = path.Dir(dir) {
			foldedDir := strings.ToLower(dir)
			if previous, exists := files[foldedDir]; exists {
				return fmt.Errorf("bundle entry %q conflicts with file %q", entry.relPath, previous)
			}
			if _, exists := dirs[foldedDir]; !exists {
				dirs[foldedDir] = entry.relPath
			}
		}
	}
	return nil
}

func computeBundleSHA256(entries []bundleEntry) string {
	sorted := append([]bundleEntry(nil), entries...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].relPath < sorted[j].relPath })
	hasher := sha256.New()
	for _, entry := range sorted {
		_, _ = fmt.Fprintf(hasher, "%s\x00%04o\x00%d\x00", entry.relPath, entry.perm, len(entry.content))
		_, _ = hasher.Write(entry.content)
	}
	return hex.EncodeToString(hasher.Sum(nil))
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func writeArchiveAtomic(targetPath string, entries []archiveTarEntry, limits archiveLimits) error {
	temp, err := os.CreateTemp(filepath.Dir(targetPath), ".r42plan-*.tmp")
	if err != nil {
		return fmt.Errorf("create temporary plan archive: %w", err)
	}
	tempPath := temp.Name()
	cleanup := func() {
		_ = temp.Close()
		_ = os.Remove(tempPath)
	}
	if err = restrictPlanFile(tempPath, temp); err != nil {
		cleanup()
		return fmt.Errorf("restrict plan archive permissions: %w", err)
	}

	gz := gzip.NewWriter(temp)
	gz.ModTime = time.Time{}
	gz.OS = 255
	budget := &archiveBudgetWriter{w: gz, remaining: limits.maxArchiveBytes}
	tw := tar.NewWriter(budget)
	for _, entry := range entries {
		header := &tar.Header{
			Name:     entry.name,
			Mode:     entry.perm,
			Size:     int64(len(entry.content)),
			ModTime:  time.Unix(0, 0).UTC(),
			Uid:      0,
			Gid:      0,
			Typeflag: tar.TypeReg,
		}
		if err = tw.WriteHeader(header); err != nil {
			cleanup()
			return archiveWriteError(entry.name, err, limits)
		}
		if _, err = tw.Write(entry.content); err != nil {
			cleanup()
			return archiveWriteError(entry.name, err, limits)
		}
	}
	if err = tw.Close(); err != nil {
		cleanup()
		return archiveWriteError("", err, limits)
	}
	if budget.exceeded {
		cleanup()
		return decompressedLimitError(limits)
	}
	if err = gz.Close(); err != nil {
		cleanup()
		return fmt.Errorf("close plan archive gzip stream: %w", err)
	}
	if err = temp.Close(); err != nil {
		_ = os.Remove(tempPath)
		return fmt.Errorf("close temporary plan archive: %w", err)
	}
	tempInfo, err := os.Stat(tempPath)
	if err != nil {
		_ = os.Remove(tempPath)
		return fmt.Errorf("stat temporary plan archive: %w", err)
	}
	if tempInfo.Size() > limits.maxArchiveBytes {
		// note: untested because tar headers and padding compress well below the decompressed budget; kept to enforce the reader's compressed cap before rename.
		_ = os.Remove(tempPath)
		return fmt.Errorf("plan archive compressed size exceeds maximum of %d bytes", limits.maxArchiveBytes)
	}
	if err = os.Rename(tempPath, targetPath); err != nil {
		_ = os.Remove(tempPath)
		return fmt.Errorf("replace plan archive: %w", err)
	}
	return nil
}

func archiveWriteError(entryName string, err error, limits archiveLimits) error {
	if errors.Is(err, errArchiveBudgetExceeded) {
		return decompressedLimitError(limits)
	}
	if entryName != "" {
		return fmt.Errorf("write archive entry %q: %w", entryName, err)
	}
	return fmt.Errorf("finalize plan archive: %w", err)
}

type archiveBudgetWriter struct {
	w         io.Writer
	remaining int64
	exceeded  bool
}

func (w *archiveBudgetWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > w.remaining {
		w.exceeded = true
		return 0, errArchiveBudgetExceeded
	}
	n, err := w.w.Write(p)
	w.remaining -= int64(n)
	return n, err
}

// LoadArchive opens, bounds-checks, hashes, and decodes a .r42plan v2 archive
// without writing anything to disk.
func LoadArchive(archivePath string) (*LoadedArchive, error) {
	return loadArchive(archivePath, defaultArchiveLimits())
}

func loadArchive(archivePath string, limits archiveLimits) (*LoadedArchive, error) {
	file, err := os.Open(archivePath)
	if err != nil {
		return nil, fmt.Errorf("read plan archive: %w", err)
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat plan archive: %w", err)
	}
	return loadArchiveFromReader(file, info.Size(), limits)
}

func loadArchiveFromReader(source io.Reader, compressedSize int64, limits archiveLimits) (*LoadedArchive, error) {
	if compressedSize > limits.maxArchiveBytes {
		return nil, fmt.Errorf("plan archive compressed size exceeds maximum of %d bytes", limits.maxArchiveBytes)
	}
	compressed := io.LimitReader(source, limits.maxArchiveBytes+1)
	gz, err := gzip.NewReader(compressed)
	if err != nil {
		return nil, fmt.Errorf("open plan archive gzip: %w", err)
	}
	defer func() { _ = gz.Close() }()
	decompressed := &archiveCountingReader{r: io.LimitReader(gz, limits.maxArchiveBytes+1)}
	tr := tar.NewReader(decompressed)
	seen := make(map[string]struct{})
	rawEntries := make(map[string]archiveRawEntry)
	count := 0
	var declaredTotal int64
	for {
		hdr, nextErr := tr.Next()
		if errors.Is(nextErr, io.EOF) {
			break
		}
		if nextErr != nil {
			if decompressed.count > limits.maxArchiveBytes {
				return nil, decompressedLimitError(limits)
			}
			return nil, fmt.Errorf("read plan archive entry: %w", nextErr)
		}
		count++
		if count > limits.maxEntries {
			return nil, fmt.Errorf("plan archive exceeds maximum entry count of %d", limits.maxEntries)
		}
		if err = validateArchivePath(hdr.Name); err != nil {
			return nil, err
		}
		if _, duplicate := seen[hdr.Name]; duplicate {
			return nil, fmt.Errorf("plan archive contains duplicate entry %q", hdr.Name)
		}
		seen[hdr.Name] = struct{}{}
		if !isAllowedArchivePath(hdr.Name) {
			return nil, fmt.Errorf("plan archive contains unknown entry %q", hdr.Name)
		}
		if hdr.Typeflag != tar.TypeReg {
			return nil, fmt.Errorf("plan archive entry %q must be a regular file", hdr.Name)
		}
		if hdr.Size < 0 {
			return nil, fmt.Errorf("plan archive entry %q has negative size", hdr.Name)
		}
		if hdr.Size > limits.maxArchiveBytes-declaredTotal {
			return nil, decompressedLimitError(limits)
		}
		declaredTotal += hdr.Size
		if hdr.Size > limits.maxSingleFileBytes {
			return nil, fmt.Errorf("plan archive entry %q exceeds maximum file size of %d bytes", hdr.Name, limits.maxSingleFileBytes)
		}
		content, readErr := io.ReadAll(io.LimitReader(tr, limits.maxSingleFileBytes+1))
		if decompressed.count > limits.maxArchiveBytes {
			return nil, decompressedLimitError(limits)
		}
		if readErr != nil {
			return nil, fmt.Errorf("read plan archive entry %q: %w", hdr.Name, readErr)
		}
		if int64(len(content)) > limits.maxSingleFileBytes {
			return nil, fmt.Errorf("plan archive entry %q exceeds maximum file size of %d bytes", hdr.Name, limits.maxSingleFileBytes)
		}
		if int64(len(content)) != hdr.Size {
			return nil, fmt.Errorf("plan archive entry %q is truncated", hdr.Name)
		}
		rawEntries[hdr.Name] = archiveRawEntry{mode: hdr.Mode, content: content}
	}
	if _, err = io.Copy(io.Discard, decompressed); err != nil {
		if decompressed.count > limits.maxArchiveBytes {
			return nil, decompressedLimitError(limits)
		}
		return nil, fmt.Errorf("verify plan archive gzip stream: %w", err)
	}
	if decompressed.count > limits.maxArchiveBytes {
		return nil, decompressedLimitError(limits)
	}
	return decodeLoadedArchive(rawEntries)
}

func decompressedLimitError(limits archiveLimits) error {
	return fmt.Errorf("plan archive exceeds maximum decompressed size of %d bytes", limits.maxArchiveBytes)
}

type archiveCountingReader struct {
	r     io.Reader
	count int64
}

func (r *archiveCountingReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	r.count += int64(n)
	return n, err
}

func validateArchivePath(name string) error {
	if err := validatePOSIXRelativePath(name); err != nil {
		return fmt.Errorf("plan archive entry %w", err)
	}
	return nil
}

func validateBundleRelativePath(rel string) error {
	return validatePOSIXRelativePath(rel)
}

func validatePOSIXRelativePath(name string) error {
	if name == "" {
		return fmt.Errorf("path is empty")
	}
	if strings.ContainsRune(name, 0) {
		return fmt.Errorf("path contains NUL")
	}
	if strings.ContainsRune(name, '\\') {
		return fmt.Errorf("path %q is not a POSIX relative path", name)
	}
	if path.IsAbs(name) || filepath.IsAbs(name) || windowsDrivePattern.MatchString(name) {
		return fmt.Errorf("path %q is absolute", name)
	}
	if path.Clean(name) != name {
		return fmt.Errorf("path %q is not a clean relative path", name)
	}
	for part := range strings.SplitSeq(name, "/") {
		if part == "" || part == "." || part == ".." {
			return fmt.Errorf("path %q contains an invalid component", name)
		}
	}
	return nil
}

func isAllowedArchivePath(name string) bool {
	switch name {
	case "manifest.json", "plan.json", "plugins.lock.json":
		return true
	default:
		return strings.HasPrefix(name, "bundle/") && len(name) > len("bundle/")
	}
}

func decodeLoadedArchive(rawEntries map[string]archiveRawEntry) (*LoadedArchive, error) {
	manifestRaw, ok := rawEntries["manifest.json"]
	if !ok {
		return nil, fmt.Errorf("plan archive is missing manifest.json")
	}
	planRaw, ok := rawEntries["plan.json"]
	if !ok {
		return nil, fmt.Errorf("plan archive is missing plan.json")
	}
	lockRaw, hasLockEntry := rawEntries["plugins.lock.json"]

	var manifest ArchiveManifest
	if err := json.Unmarshal(manifestRaw.content, &manifest); err != nil {
		return nil, fmt.Errorf("decode plan archive manifest: %w", err)
	}
	if manifest.FormatVersion != ArchiveFormatVersion {
		return nil, fmt.Errorf("unsupported plan archive format version %d", manifest.FormatVersion)
	}
	if manifest.HasPluginsLock != hasLockEntry {
		return nil, fmt.Errorf(
			"plan archive manifest HasPluginsLock=%t does not match plugins.lock.json presence=%t",
			manifest.HasPluginsLock, hasLockEntry,
		)
	}
	if hasLockEntry {
		if sha256Hex(lockRaw.content) != manifest.PluginsLockSHA256 {
			return nil, fmt.Errorf("plan archive plugins.lock.json sha256 mismatch")
		}
	} else if manifest.PluginsLockSHA256 != "" {
		return nil, fmt.Errorf("plan archive manifest plugins_lock_sha256 must be empty without plugins.lock.json")
	}
	if sha256Hex(planRaw.content) != manifest.PlanSHA256 {
		return nil, fmt.Errorf("plan archive plan.json sha256 mismatch")
	}

	bundleEntries := make([]bundleEntry, 0)
	for name, raw := range rawEntries {
		if !strings.HasPrefix(name, "bundle/") {
			continue
		}
		rel := strings.TrimPrefix(name, "bundle/")
		if err := validateBundleRelativePath(rel); err != nil {
			return nil, fmt.Errorf("plan archive bundle entry %q: %w", name, err)
		}
		var perm int64
		switch raw.mode {
		case 0o644:
			perm = 0o644
		case 0o755:
			perm = 0o755
		default:
			return nil, fmt.Errorf("plan archive entry %q has unsupported mode %04o", name, raw.mode)
		}
		bundleEntries = append(bundleEntries, bundleEntry{relPath: rel, perm: perm, content: raw.content})
	}
	sort.Slice(bundleEntries, func(i, j int) bool { return bundleEntries[i].relPath < bundleEntries[j].relPath })
	if err := validateUniqueBundlePaths(bundleEntries); err != nil {
		return nil, fmt.Errorf("plan archive: %w", err)
	}
	if computeBundleSHA256(bundleEntries) != manifest.BundleSHA256 {
		return nil, fmt.Errorf("plan archive bundle sha256 mismatch")
	}

	planned, err := Unmarshal(planRaw.content)
	if err != nil {
		return nil, fmt.Errorf("decode plan archive plan.json: %w", err)
	}
	var lockCopy []byte
	if hasLockEntry {
		lockCopy = bytes.Clone(lockRaw.content)
	}
	return &LoadedArchive{
		Plan:           planned,
		Manifest:       manifest,
		PluginsLockRaw: lockCopy,
		bundleEntries:  bundleEntries,
	}, nil
}

// ExtractBundle materializes the verified in-memory bundle entries beneath
// dstDir without re-reading the archive file.
func (a *LoadedArchive) ExtractBundle(dstDir string) error {
	if a == nil {
		return fmt.Errorf("extract bundle: loaded archive is nil")
	}
	if strings.TrimSpace(dstDir) == "" {
		return fmt.Errorf("extract bundle: destination directory is required")
	}
	if err := validateUniqueBundlePaths(a.bundleEntries); err != nil {
		return fmt.Errorf("extract bundle: %w", err)
	}
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return fmt.Errorf("extract bundle: create destination %q: %w", dstDir, err)
	}
	root, err := os.OpenRoot(dstDir)
	if err != nil {
		return fmt.Errorf("extract bundle: open destination root %q: %w", dstDir, err)
	}
	defer func() { _ = root.Close() }()
	for _, entry := range a.bundleEntries {
		native := filepath.FromSlash(entry.relPath)
		dir := filepath.Dir(native)
		if dir != "." {
			if err = root.MkdirAll(dir, 0o755); err != nil {
				return fmt.Errorf("extract bundle: create directory for %q: %w", entry.relPath, err)
			}
		}
		if err = extractBundleEntry(root, native, entry); err != nil {
			return fmt.Errorf("extract bundle: %w", err)
		}
	}
	return nil
}

func extractBundleEntry(root *os.Root, native string, entry bundleEntry) error {
	tempName, file, err := createRootTempFile(root, filepath.Dir(native), os.FileMode(entry.perm))
	if err != nil {
		return fmt.Errorf("create temporary file for %q: %w", entry.relPath, err)
	}
	if _, err = file.Write(entry.content); err != nil {
		_ = file.Close()
		_ = root.Remove(tempName)
		return fmt.Errorf("write %q: %w", entry.relPath, err)
	}
	if err = file.Chmod(os.FileMode(entry.perm)); err != nil {
		_ = file.Close()
		_ = root.Remove(tempName)
		return fmt.Errorf("set permissions for %q: %w", entry.relPath, err)
	}
	if err = file.Close(); err != nil {
		_ = root.Remove(tempName)
		return fmt.Errorf("close %q: %w", entry.relPath, err)
	}
	if err = root.Rename(tempName, native); err != nil {
		_ = root.Remove(tempName)
		return fmt.Errorf("replace %q: %w", entry.relPath, err)
	}
	return nil
}

func createRootTempFile(root *os.Root, dir string, perm os.FileMode) (string, *os.File, error) {
	for range 16 {
		var random [8]byte
		if _, err := cryptorand.Read(random[:]); err != nil {
			return "", nil, err
		}
		name := filepath.Join(dir, ".r42plan-extract-"+hex.EncodeToString(random[:])+".tmp")
		file, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
		if err == nil {
			return name, file, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return "", nil, err
		}
	}
	return "", nil, fmt.Errorf("could not allocate temporary extraction file")
}
