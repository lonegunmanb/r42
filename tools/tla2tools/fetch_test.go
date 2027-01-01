package tla2tools

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"

	"github.com/lonegunmanb/sofa/nib/tlcrunner"
)

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestMain(m *testing.M) { goleak.VerifyTestMain(m) }

func newTestServer(t *testing.T, handler http.HandlerFunc) (*httptest.Server, *http.Client) {
	t.Helper()
	server := httptest.NewServer(handler)
	client := server.Client()
	t.Cleanup(func() {
		client.CloseIdleConnections()
		server.Close()
	})
	return server, client
}

func newStaticServer(t *testing.T, payload []byte, hits *atomic.Int64) (*httptest.Server, *http.Client) {
	t.Helper()
	return newTestServer(t, func(writer http.ResponseWriter, _ *http.Request) {
		if hits != nil {
			hits.Add(1)
		}
		_, _ = writer.Write(payload)
	})
}

func testOptions(root, url, expected string, client *http.Client) Options {
	return Options{
		RepoRoot:       root,
		URL:            url,
		ExpectedSHA256: expected,
		Client:         client,
		Getenv:         func(string) string { return "" },
	}
}

func TestTLA2Tools_EnsureAndCacheHit(t *testing.T) {
	t.Parallel()

	payload := []byte("pinned-tla2tools-jar-test-payload")
	expected := sha256Hex(payload)
	var hits atomic.Int64
	server, client := newStaticServer(t, payload, &hits)
	root := t.TempDir()

	opts := testOptions(root, server.URL, expected, client)
	jarPath, err := EnsureWithOptions(t.Context(), opts)
	require.NoError(t, err)
	require.Equal(t, filepath.Join(root, "tools", "tla", "tla2tools.jar"), jarPath)

	info, err := os.Stat(jarPath)
	require.NoError(t, err)
	if runtime.GOOS != "windows" {
		assert.Equal(t, os.FileMode(0o644), info.Mode().Perm())
	}
	got, err := os.ReadFile(jarPath)
	require.NoError(t, err)
	assert.Equal(t, payload, got)
	assert.Equal(t, int64(1), hits.Load())

	// A second Ensure must hit the on-disk cache with zero HTTP requests.
	hits.Store(0)
	jarPath, err = EnsureWithOptions(t.Context(), opts)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(root, "tools", "tla", "tla2tools.jar"), jarPath)
	assert.Equal(t, int64(0), hits.Load(), "cache hit must not issue HTTP requests")
}

func TestTLA2Tools_EnsureRejectsEmptyRepoRoot(t *testing.T) {
	t.Parallel()

	_, err := Ensure(t.Context(), "")
	require.Error(t, err)
}

func TestTLA2Tools_Adversarial(t *testing.T) {
	t.Parallel()

	// Probe 1: concurrent Ensure calls racing to install the same jar must all
	// succeed and leave no temporary files behind.
	t.Run("probe 1 concurrent ensure", func(t *testing.T) {
		t.Parallel()

		payload := []byte("concurrent-tla2tools-payload")
		expected := sha256Hex(payload)
		var hits atomic.Int64
		server, client := newStaticServer(t, payload, &hits)
		root := t.TempDir()
		opts := testOptions(root, server.URL, expected, client)

		start := make(chan struct{})
		var wait sync.WaitGroup
		errs := make([]error, 4)
		for index := range errs {
			wait.Go(func() {
				<-start
				_, errs[index] = EnsureWithOptions(t.Context(), opts)
			})
		}
		close(start)
		wait.Wait()

		for _, err := range errs {
			require.NoError(t, err)
		}
		jarDir := filepath.Join(root, "tools", "tla")
		jarPath := filepath.Join(jarDir, "tla2tools.jar")
		got, err := os.ReadFile(jarPath)
		require.NoError(t, err)
		assert.Equal(t, payload, got)
		assert.Equal(t, expected, sha256Hex(got))
		entries, err := os.ReadDir(jarDir)
		require.NoError(t, err)
		for _, entry := range entries {
			assert.False(t, strings.HasPrefix(entry.Name(), ".tla2tools-"), "leftover temp file %s", entry.Name())
		}
		assert.GreaterOrEqual(t, hits.Load(), int64(1))
	})

	// Probe 2: tampered bytes, non-200 responses and oversized bodies are
	// rejected without overwriting an existing jar or leaking temp files.
	t.Run("probe 2 tamper non-200 and oversized", func(t *testing.T) {
		t.Parallel()

		payload := []byte("good-tla2tools-payload")
		expected := sha256Hex(payload)

		cases := []struct {
			name    string
			handler http.HandlerFunc
			wantErr string
		}{
			{
				name: "tampered digest",
				handler: func(writer http.ResponseWriter, _ *http.Request) {
					_, _ = writer.Write([]byte("tampered-bytes"))
				},
				wantErr: "sha256",
			},
			{
				name: "http 500",
				handler: func(writer http.ResponseWriter, _ *http.Request) {
					writer.WriteHeader(http.StatusInternalServerError)
				},
				wantErr: "500",
			},
			{
				name: "oversized body",
				handler: func(writer http.ResponseWriter, _ *http.Request) {
					_, _ = io.CopyN(writer, zeroReader{}, maxJarBytes+1)
				},
				wantErr: "exceeds",
			},
		}
		for _, testCase := range cases {
			t.Run(testCase.name, func(t *testing.T) {
				t.Parallel()

				server, client := newTestServer(t, testCase.handler)
				root := t.TempDir()
				jarDir := filepath.Join(root, "tools", "tla")
				jarPath := filepath.Join(jarDir, "tla2tools.jar")
				require.NoError(t, os.MkdirAll(jarDir, 0o755))
				existing := []byte("existing-file-must-survive")
				require.NoError(t, os.WriteFile(jarPath, existing, 0o644))

				opts := testOptions(root, server.URL, expected, client)
				_, err := EnsureWithOptions(t.Context(), opts)
				require.Error(t, err)
				assert.Contains(t, err.Error(), testCase.wantErr)

				got, readErr := os.ReadFile(jarPath)
				require.NoError(t, readErr)
				assert.Equal(t, existing, got, "failed download must not overwrite the existing jar")
				entries, readDirErr := os.ReadDir(jarDir)
				require.NoError(t, readDirErr)
				for _, entry := range entries {
					assert.False(t, strings.HasPrefix(entry.Name(), ".tla2tools-"), "leftover temp file %s", entry.Name())
				}
			})
		}
	})

	// Probe 3: a cached jar makes zero HTTP requests even when the remote is
	// failing, so a healthy local jar is never replaced.
	t.Run("probe 3 cache hit zero http", func(t *testing.T) {
		t.Parallel()

		payload := []byte("cached-tla2tools-payload")
		expected := sha256Hex(payload)
		var hits atomic.Int64
		server, client := newTestServer(t, func(writer http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			writer.WriteHeader(http.StatusInternalServerError)
		})
		root := t.TempDir()
		jarPath := filepath.Join(root, "tools", "tla", "tla2tools.jar")
		require.NoError(t, os.MkdirAll(filepath.Dir(jarPath), 0o755))
		require.NoError(t, os.WriteFile(jarPath, payload, 0o644))

		opts := testOptions(root, server.URL, expected, client)
		gotPath, err := EnsureWithOptions(t.Context(), opts)
		require.NoError(t, err)
		assert.Equal(t, jarPath, gotPath)
		assert.Equal(t, int64(0), hits.Load())

		got, readErr := os.ReadFile(jarPath)
		require.NoError(t, readErr)
		assert.Equal(t, payload, got)
	})

	// Probe 4: repo-local jar wins over TLA2TOOLS_JAR, and an external
	// TLA2TOOLS_JAR is validated read-only and fails closed when broken.
	t.Run("probe 4 env jar priority and read-only fail closed", func(t *testing.T) {
		t.Parallel()

		payload := []byte("env-tla2tools-payload")
		expected := sha256Hex(payload)
		var hits atomic.Int64
		server, client := newStaticServer(t, payload, &hits)

		envJarDir := t.TempDir()
		validEnvJar := filepath.Join(envJarDir, "external.jar")
		require.NoError(t, os.WriteFile(validEnvJar, payload, 0o444))

		root := t.TempDir()
		opts := Options{
			RepoRoot:       root,
			URL:            server.URL,
			ExpectedSHA256: expected,
			Client:         client,
			Getenv: func(key string) string {
				if key == PathEnvVar {
					return validEnvJar
				}
				return ""
			},
		}
		gotPath, err := EnsureWithOptions(t.Context(), opts)
		require.NoError(t, err)
		assert.Equal(t, validEnvJar, gotPath)
		assert.Equal(t, int64(0), hits.Load(), "read-only env jar must not trigger a download")
		assert.NoFileExists(t, filepath.Join(root, "tools", "tla", "tla2tools.jar"))

		// A corrupt external jar fails closed without being rewritten.
		corruptJar := filepath.Join(envJarDir, "corrupt.jar")
		corruptBytes := []byte("corrupt")
		require.NoError(t, os.WriteFile(corruptJar, corruptBytes, 0o444))
		corruptOpts := opts
		corruptOpts.Getenv = func(key string) string {
			if key == PathEnvVar {
				return corruptJar
			}
			return ""
		}
		_, err = EnsureWithOptions(t.Context(), corruptOpts)
		require.Error(t, err)
		got, readErr := os.ReadFile(corruptJar)
		require.NoError(t, readErr)
		assert.Equal(t, corruptBytes, got)
		assert.NoFileExists(t, filepath.Join(root, "tools", "tla", "tla2tools.jar"))

		// A missing external jar fails closed instead of writing to the repo.
		missingJar := filepath.Join(envJarDir, "missing.jar")
		missingOpts := opts
		missingOpts.Getenv = func(key string) string {
			if key == PathEnvVar {
				return missingJar
			}
			return ""
		}
		_, err = EnsureWithOptions(t.Context(), missingOpts)
		require.Error(t, err)
		assert.NoFileExists(t, filepath.Join(root, "tools", "tla", "tla2tools.jar"))

		// A repo-local jar takes priority over TLA2TOOLS_JAR.
		localJar := filepath.Join(root, "tools", "tla", "tla2tools.jar")
		require.NoError(t, os.MkdirAll(filepath.Dir(localJar), 0o755))
		require.NoError(t, os.WriteFile(localJar, payload, 0o644))
		localOpts := opts
		localOpts.Getenv = func(key string) string {
			if key == PathEnvVar {
				return validEnvJar
			}
			return ""
		}
		gotPath, err = EnsureWithOptions(t.Context(), localOpts)
		require.NoError(t, err)
		assert.Equal(t, localJar, gotPath)
		assert.Equal(t, ResolveJarPath(root), tlcrunner.ResolveJarPath(root))
	})
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}
