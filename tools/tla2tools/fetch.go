// Package tla2tools downloads and verifies r42's pinned tla2tools.jar.
package tla2tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/lonegunmanb/sofa/nib/tlcrunner"
)

const (
	// PinnedURL is the official TLA+ v1.7.1 tla2tools.jar release asset.
	PinnedURL = "https://github.com/tlaplus/tlaplus/releases/download/v1.7.1/tla2tools.jar"
	// PinnedSHA256 is the locked digest of the v1.7.1 tla2tools.jar asset.
	PinnedSHA256 = "d532ba31aafe17afba1130f92410d9257454ff7393d1eb2fe032f0c07f352da5"
	// URLEnvVar overrides the download URL (for mirrors or httptest servers)
	// while still enforcing PinnedSHA256.
	URLEnvVar = "R42_TLA2TOOLS_URL"
	// PathEnvVar points at a pre-baked read-only jar inside a container image.
	PathEnvVar = "TLA2TOOLS_JAR"

	maxJarBytes = 64 << 20
)

// Options configures a tla2tools fetch. The zero value uses production defaults.
type Options struct {
	RepoRoot       string
	URL            string
	ExpectedSHA256 string
	Client         *http.Client
	Getenv         func(string) string
}

// ResolveJarPath mirrors nib/tlcrunner.ResolveJarPath so the downloader and the
// TLC runner never select different jars: the repository-local jar wins, then
// TLA2TOOLS_JAR when it exists, then the repository-local path again.
func ResolveJarPath(repoRoot string) string {
	return tlcrunner.ResolveJarPath(repoRoot)
}

// Ensure downloads or verifies the pinned tla2tools.jar for repoRoot.
func Ensure(ctx context.Context, repoRoot string) (string, error) {
	return EnsureWithOptions(ctx, Options{RepoRoot: repoRoot})
}

// EnsureWithOptions is Ensure with injectable URL, digest, client and env
// lookup so tests never touch the network or process environment.
func EnsureWithOptions(ctx context.Context, opts Options) (string, error) {
	if strings.TrimSpace(opts.RepoRoot) == "" {
		return "", errors.New("tla2tools: repo root is empty")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	client := opts.Client
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Minute}
	}
	url := strings.TrimSpace(opts.URL)
	if url == "" {
		url = strings.TrimSpace(getenv(URLEnvVar))
	}
	if url == "" {
		url = PinnedURL
	}
	expected := strings.ToLower(strings.TrimSpace(opts.ExpectedSHA256))
	if expected == "" {
		expected = PinnedSHA256
	}

	localJar := filepath.Join(opts.RepoRoot, filepath.FromSlash(tlcrunner.JarRelPath))
	if _, err := os.Stat(localJar); err == nil {
		sum, sumErr := fileSHA256(localJar)
		if sumErr == nil && sum == expected {
			return localJar, nil
		}
		return downloadTo(ctx, client, url, expected, localJar)
	}

	if envJar := strings.TrimSpace(getenv(PathEnvVar)); envJar != "" {
		return verifyReadOnlyJar(envJar, expected)
	}
	return downloadTo(ctx, client, url, expected, localJar)
}

func verifyReadOnlyJar(path, expected string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("tla2tools: %s=%q is not usable: %w", PathEnvVar, path, err)
	}
	if info.IsDir() {
		return "", fmt.Errorf("tla2tools: %s=%q is a directory", PathEnvVar, path)
	}
	sum, err := fileSHA256(path)
	if err != nil {
		return "", fmt.Errorf("tla2tools: hash %s=%q: %w", PathEnvVar, path, err)
	}
	if sum != expected {
		return "", fmt.Errorf("tla2tools: %s=%q sha256 %s does not match pinned %s", PathEnvVar, path, sum, expected)
	}
	return path, nil
}

func downloadTo(ctx context.Context, client *http.Client, url, expected, jarPath string) (string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", fmt.Errorf("tla2tools: build request for %s: %w", url, err)
	}
	response, err := client.Do(request)
	if err != nil {
		return "", fmt.Errorf("tla2tools: download %s: %w", url, err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("tla2tools: download %s: unexpected HTTP status %s", url, response.Status)
	}
	dir := filepath.Dir(jarPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("tla2tools: create %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".tla2tools-*.tmp")
	if err != nil {
		return "", fmt.Errorf("tla2tools: create temp file in %s: %w", dir, err)
	}
	tmpPath := tmp.Name()
	removeTemp := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}
	hasher := sha256.New()
	written, err := io.Copy(io.MultiWriter(tmp, hasher), io.LimitReader(response.Body, maxJarBytes+1))
	if err != nil {
		removeTemp()
		return "", fmt.Errorf("tla2tools: download %s: %w", url, err)
	}
	if written > maxJarBytes {
		removeTemp()
		return "", fmt.Errorf("tla2tools: download %s exceeds %d MiB limit", url, maxJarBytes>>20)
	}
	sum := hex.EncodeToString(hasher.Sum(nil))
	if sum != expected {
		removeTemp()
		return "", fmt.Errorf("tla2tools: download %s sha256 %s does not match pinned %s", url, sum, expected)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("tla2tools: close temp file %s: %w", tmpPath, err)
	}
	if err := os.Chmod(tmpPath, 0o644); err != nil {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("tla2tools: chmod temp file %s: %w", tmpPath, err)
	}
	if err := os.Rename(tmpPath, jarPath); err != nil {
		// On Windows a concurrent Ensure may have won the rename race; accept
		// the installed jar only when its digest verifies.
		if winnerSum, sumErr := fileSHA256(jarPath); sumErr == nil && winnerSum == expected {
			_ = os.Remove(tmpPath)
			return jarPath, nil
		}
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("tla2tools: install %s: %w", jarPath, err)
	}
	return jarPath, nil
}

func fileSHA256(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	hasher := sha256.New()
	if _, err := io.Copy(hasher, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}
