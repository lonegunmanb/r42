package gotool

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zclconf/go-cty/cty"
)

func TestCompilerBuildsCachesInvokesAndCleansProgram(t *testing.T) {
	t.Parallel()
	compiler, err := NewCompiler()
	require.NoError(t, err)

	program, err := compiler.Compile(t.Context(), readFixture(t, "decision.go.txt"))
	require.NoError(t, err)
	require.True(t, filepath.IsAbs(program.Path()))
	_, err = os.Stat(program.Path())
	require.NoError(t, err)

	cached, err := compiler.Compile(t.Context(), readFixture(t, "decision.go.txt"))
	require.NoError(t, err)
	assert.Equal(t, program.Path(), cached.Path())

	accepted, err := program.Invoke(t.Context(), json.RawMessage(`{"action":"accept"}`), "")
	require.NoError(t, err)
	assert.True(t, accepted.Accepted)
	require.NotNil(t, accepted.Output)
	assert.JSONEq(t, `{"message":"done"}`, string(*accepted.Output))
	assert.Empty(t, accepted.Issues)

	rejected, err := program.Invoke(t.Context(), json.RawMessage(`{"action":"reject"}`), "")
	require.NoError(t, err)
	assert.False(t, rejected.Accepted)
	assert.Nil(t, rejected.Output)
	require.Len(t, rejected.Issues, 1)
	assert.Equal(t, "invalid_action", rejected.Issues[0].Code)

	_, err = program.Invoke(t.Context(), json.RawMessage(`{"action":"error"}`), "")
	require.Error(t, err)
	require.ErrorContains(t, err, "tool returned an error")
	var invocationErr *InvocationError
	require.ErrorAs(t, err, &invocationErr)
	assert.Contains(t, invocationErr.Stderr(), "tool returned an error")

	_, err = program.Invoke(t.Context(), json.RawMessage(`{"action":"invalid_response"}`), "")
	require.Error(t, err)
	require.ErrorContains(t, err, "running inline Go tool")
	require.ErrorContains(t, err, "issue 0 code is required")
	require.ErrorAs(t, err, &invocationErr)

	path := program.Path()
	require.NoError(t, compiler.Close())
	_, err = os.Stat(path)
	require.ErrorIs(t, err, os.ErrNotExist)
	assert.NoError(t, compiler.Close())
}

func TestCompilerCloseRetriesFailedCleanup(t *testing.T) {
	t.Parallel()
	compiler, err := NewCompiler()
	require.NoError(t, err)

	removeAttempts := 0
	compiler.removeAll = func(path string) error {
		removeAttempts++
		if removeAttempts == 1 {
			return errors.New("directory is busy")
		}
		return os.RemoveAll(path)
	}

	require.ErrorContains(t, compiler.Close(), "directory is busy")
	require.NoError(t, compiler.Close())
	assert.Equal(t, 2, removeAttempts)
}

func TestCompilerReportsBuildErrors(t *testing.T) {
	t.Parallel()
	compiler, err := NewCompiler()
	require.NoError(t, err)
	t.Cleanup(func() { _ = compiler.Close() })

	_, err = compiler.Compile(context.Background(), readFixture(t, "build_error.go.txt"))
	require.Error(t, err)
	assert.ErrorContains(t, err, "compiling inline Go tool")
}

func TestCompilerBuildsDeclaredGoModuleDependencies(t *testing.T) {
	t.Parallel()
	compiler, err := NewCompiler()
	require.NoError(t, err)
	t.Cleanup(func() { _ = compiler.Close() })

	program, err := compiler.Compile(t.Context(), `
import (
    "context"
    "github.com/google/uuid"
)

type Input struct{}
type Output string

func Invoke(context.Context, Input) (ToolResponse[Output], error) {
    output := Output(uuid.NewString())
    return ToolResponse[Output]{Accepted: true, Output: &output}, nil
}
`, "github.com/google/uuid@v1.6.0")
	require.NoError(t, err)

	response, err := program.Invoke(t.Context(), json.RawMessage(`{}`), t.TempDir())
	require.NoError(t, err)
	require.NotNil(t, response.Output)
	var output string
	require.NoError(t, json.Unmarshal(*response.Output, &output))
	assert.Regexp(t, `^[0-9a-f-]{36}$`, output)
}

func TestCompilerDoesNotReuseProgramAcrossDependencySets(t *testing.T) {
	t.Parallel()
	compiler, err := NewCompiler()
	require.NoError(t, err)
	t.Cleanup(func() { _ = compiler.Close() })

	source := readFixture(t, "decision.go.txt")
	withoutDependencies, err := compiler.Compile(t.Context(), source)
	require.NoError(t, err)
	withDependencies, err := compiler.Compile(t.Context(), source, "github.com/google/uuid@v1.6.0")
	require.NoError(t, err)
	assert.NotEqual(t, withoutDependencies.Path(), withDependencies.Path())

	withReversedDependencies, err := compiler.Compile(t.Context(), source, "golang.org/x/text@v0.3.0", "github.com/google/uuid@v1.6.0")
	require.NoError(t, err)
	assert.NotEqual(t, withDependencies.Path(), withReversedDependencies.Path())
}

func TestCompilerBuildsBareModuleDependencyFromOfflineProxy(t *testing.T) {
	const modulePath = "example.com/r42fixture"
	const version = "v1.0.0"
	const source = `import (
    "context"
    "example.com/r42fixture"
)

type Input struct{}
type Output string

func Invoke(context.Context, Input) (ToolResponse[Output], error) {
    output := Output(r42fixture.Value())
    return ToolResponse[Output]{Accepted: true, Output: &output}, nil
}`

	proxy := newOfflineModuleProxy(t, modulePath, version, "r42fixture", `package r42fixture

func Value() string { return "fixture-output-019a" }
`)
	t.Setenv("GOPROXY", proxy.URL)
	t.Setenv("GOSUMDB", "off")
	t.Setenv("GOMODCACHE", t.TempDir())
	t.Setenv("GOTOOLCHAIN", "local")

	analysis, err := AnalyzeWithDependencies(source, []string{modulePath})
	require.NoError(t, err)
	assert.True(t, analysis.OutputType.Equals(cty.String))

	_, err = AnalyzeWithDependencies(source, []string{modulePath + "@latest"})
	require.NoError(t, err)

	compiler, err := NewCompiler()
	require.NoError(t, err)
	t.Cleanup(func() { _ = compiler.Close() })

	program, err := compiler.Compile(t.Context(), source, modulePath)
	require.NoError(t, err)
	response, err := program.Invoke(t.Context(), json.RawMessage(`{}`), t.TempDir())
	require.NoError(t, err)
	require.NotNil(t, response.Output)
	var output string
	require.NoError(t, json.Unmarshal(*response.Output, &output))
	assert.Equal(t, "fixture-output-019a", output)
}

func TestCompilerBuildsVersionedSubpackageDependencyFromFileProxy(t *testing.T) {
	const modulePath = "example.com/mod"
	const version = "v1.0.0"
	const selector = "example.com/mod/subpkg@v1.0.0"
	const source = `import (
    "context"
    "example.com/mod/subpkg"
)

type Input struct{}
type Output string

func Invoke(context.Context, Input) (ToolResponse[Output], error) {
    output := Output(subpkg.Value())
    return ToolResponse[Output]{Accepted: true, Output: &output}, nil
}`

	proxyURL := newFileModuleProxy(t, modulePath, version, map[string]string{
		"subpkg/subpkg.go": "package subpkg\n\nfunc Value() string { return \"subpkg-fixture-output-019a\" }\n",
	})
	t.Setenv("GOPROXY", proxyURL)
	t.Setenv("GOSUMDB", "off")
	t.Setenv("GOMODCACHE", t.TempDir())
	t.Setenv("GOTOOLCHAIN", "local")

	analysis, err := AnalyzeWithDependencies(source, []string{selector})
	require.NoError(t, err)
	assert.True(t, analysis.OutputType.Equals(cty.String))

	compiler, err := NewCompiler()
	require.NoError(t, err)
	t.Cleanup(func() { _ = compiler.Close() })

	program, err := compiler.Compile(t.Context(), source, selector)
	require.NoError(t, err)
	response, err := program.Invoke(t.Context(), json.RawMessage(`{}`), t.TempDir())
	require.NoError(t, err)
	require.NotNil(t, response.Output)
	var output string
	require.NoError(t, json.Unmarshal(*response.Output, &output))
	assert.Equal(t, "subpkg-fixture-output-019a", output)
}

func TestCompilerPinnedUnusedDependencyDoesNotRequireModuleCache(t *testing.T) {
	t.Setenv("GOMODCACHE", t.TempDir())
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOSUMDB", "off")
	t.Setenv("GOTOOLCHAIN", "local")

	source := readFixture(t, "decision.go.txt")
	_, err := AnalyzeWithDependencies(source, []string{"example.com/unused@v1.0.0"})
	require.NoError(t, err)

	compiler, err := NewCompiler()
	require.NoError(t, err)
	t.Cleanup(func() { _ = compiler.Close() })

	program, err := compiler.Compile(t.Context(), source, "example.com/unused@v1.0.0")
	require.NoError(t, err)
	response, err := program.Invoke(t.Context(), json.RawMessage(`{"action":"accept"}`), t.TempDir())
	require.NoError(t, err)
	assert.True(t, response.Accepted)
	require.NotNil(t, response.Output)
	assert.JSONEq(t, `{"message":"done"}`, string(*response.Output))
}

func TestCompilerResolvesTransitiveDependencyVersionOverrideFromFileProxy(t *testing.T) {
	const source = `import (
    "context"
    "example.com/a"
)

type Input struct{}
type Output string

func Invoke(context.Context, Input) (ToolResponse[Output], error) {
    output := Output(a.Value())
    return ToolResponse[Output]{Accepted: true, Output: &output}, nil
}`

	proxyURL := newFileModuleProxyVersions(t, map[string]map[string]proxyModuleVersion{
		"example.com/a": {
			"v1.0.0": {
				goMod: "module example.com/a\n\ngo 1.21\n\nrequire example.com/b v1.0.0\n",
				files: map[string]string{
					"a.go": "package a\n\nimport \"example.com/b\"\n\nfunc Value() string { return b.Version() }\n",
				},
			},
		},
		"example.com/b": {
			"v1.0.0": {
				files: map[string]string{
					"b.go": "package b\n\nfunc Version() string { return \"b-v1.0.0\" }\n",
				},
			},
			"v1.1.0": {
				files: map[string]string{
					"b.go": "package b\n\nfunc Version() string { return \"b-v1.1.0\" }\n",
				},
			},
		},
	})
	t.Setenv("GOPROXY", proxyURL)
	t.Setenv("GOSUMDB", "off")
	t.Setenv("GOMODCACHE", t.TempDir())
	t.Setenv("GOTOOLCHAIN", "local")

	dependencies := []string{"example.com/a@v1.0.0", "example.com/b@v1.1.0"}
	analysis, err := AnalyzeWithDependencies(source, dependencies)
	require.NoError(t, err)
	assert.True(t, analysis.OutputType.Equals(cty.String))

	compiler, err := NewCompiler()
	require.NoError(t, err)
	t.Cleanup(func() { _ = compiler.Close() })

	program, err := compiler.Compile(t.Context(), source, dependencies...)
	require.NoError(t, err)
	response, err := program.Invoke(t.Context(), json.RawMessage(`{}`), t.TempDir())
	require.NoError(t, err)
	require.NotNil(t, response.Output)
	var output string
	require.NoError(t, json.Unmarshal(*response.Output, &output))
	assert.Equal(t, "b-v1.1.0", output)
}

func TestCompilerRejectsInvalidDependencySelector(t *testing.T) {
	t.Parallel()
	compiler, err := NewCompiler()
	require.NoError(t, err)
	t.Cleanup(func() { _ = compiler.Close() })

	for _, dependency := range []string{"-u", "@v1.0.0", "example.com/mod@", "example.com/mod@v1.0.0@v2.0.0"} {
		_, err = compiler.Compile(t.Context(), readFixture(t, "decision.go.txt"), dependency)
		require.Error(t, err)
		assert.ErrorContains(t, err, `invalid Go module dependency "`+dependency+`"`)
	}
}

func newOfflineModuleProxy(t *testing.T, modulePath, version, packageName, packageSource string) *httptest.Server {
	t.Helper()
	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	prefix := modulePath + "@" + version + "/"
	goMod := []byte("module " + modulePath + "\n\ngo 1.21\n")
	writeZipEntry(t, writer, prefix+"go.mod", goMod)
	writeZipEntry(t, writer, prefix+packageName+".go", []byte(packageSource))
	require.NoError(t, writer.Close())

	info := []byte(`{"Version":"` + version + `","Time":"2024-01-01T00:00:00Z"}`)
	mux := http.NewServeMux()
	mux.HandleFunc("/"+modulePath+"/@latest", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(info)
	})
	mux.HandleFunc("/"+modulePath+"/@v/list", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(version + "\n"))
	})
	mux.HandleFunc("/"+modulePath+"/@v/"+version+".info", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(info)
	})
	mux.HandleFunc("/"+modulePath+"/@v/"+version+".mod", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(goMod)
	})
	mux.HandleFunc("/"+modulePath+"/@v/"+version+".zip", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(archive.Bytes())
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func newFileModuleProxy(t *testing.T, modulePath, version string, files map[string]string) string {
	t.Helper()
	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	prefix := modulePath + "@" + version + "/"
	goMod := []byte("module " + modulePath + "\n\ngo 1.21\n")
	writeZipEntry(t, writer, prefix+"go.mod", goMod)
	for name, content := range files {
		writeZipEntry(t, writer, prefix+name, []byte(content))
	}
	require.NoError(t, writer.Close())

	proxyDir := t.TempDir()
	moduleDir := filepath.Join(proxyDir, filepath.FromSlash(modulePath))
	versionDir := filepath.Join(moduleDir, "@v")
	require.NoError(t, os.MkdirAll(versionDir, 0o755))
	info := []byte(`{"Version":"` + version + `","Time":"2024-01-01T00:00:00Z"}`)
	require.NoError(t, os.WriteFile(filepath.Join(versionDir, "list"), []byte(version+"\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(versionDir, version+".info"), info, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(versionDir, version+".mod"), goMod, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(versionDir, version+".zip"), archive.Bytes(), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(moduleDir, "@latest"), info, 0o600))
	return fileProxyURL(proxyDir)
}

type proxyModuleVersion struct {
	goMod string
	files map[string]string
}

func newFileModuleProxyVersions(t *testing.T, modules map[string]map[string]proxyModuleVersion) string {
	t.Helper()
	proxyDir := t.TempDir()
	for modulePath, versions := range modules {
		moduleDir := filepath.Join(proxyDir, filepath.FromSlash(modulePath))
		versionDir := filepath.Join(moduleDir, "@v")
		require.NoError(t, os.MkdirAll(versionDir, 0o755))
		var listEntries strings.Builder
		latestVersion := ""
		var latestInfo []byte
		for version, module := range versions {
			goMod := module.goMod
			if goMod == "" {
				goMod = "module " + modulePath + "\n\ngo 1.21\n"
			}
			var archive bytes.Buffer
			writer := zip.NewWriter(&archive)
			prefix := modulePath + "@" + version + "/"
			writeZipEntry(t, writer, prefix+"go.mod", []byte(goMod))
			for name, content := range module.files {
				writeZipEntry(t, writer, prefix+name, []byte(content))
			}
			require.NoError(t, writer.Close())
			info := []byte(`{"Version":"` + version + `","Time":"2024-01-01T00:00:00Z"}`)
			require.NoError(t, os.WriteFile(filepath.Join(versionDir, version+".info"), info, 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(versionDir, version+".mod"), []byte(goMod), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(versionDir, version+".zip"), archive.Bytes(), 0o600))
			listEntries.WriteString(version + "\n")
			if version > latestVersion {
				latestVersion = version
				latestInfo = info
			}
		}
		require.NoError(t, os.WriteFile(filepath.Join(versionDir, "list"), []byte(listEntries.String()), 0o600))
		if latestVersion != "" {
			require.NoError(t, os.WriteFile(filepath.Join(moduleDir, "@latest"), latestInfo, 0o600))
		}
	}
	return fileProxyURL(proxyDir)
}

func fileProxyURL(path string) string {
	slashPath := filepath.ToSlash(path)
	if slashPath == "" || slashPath[0] != '/' {
		slashPath = "/" + slashPath
	}
	return (&url.URL{Scheme: "file", Path: slashPath}).String()
}

func writeZipEntry(t *testing.T, writer *zip.Writer, name string, content []byte) {
	t.Helper()
	entry, err := writer.Create(name)
	require.NoError(t, err)
	_, err = entry.Write(content)
	require.NoError(t, err)
}

func TestProgramInvokeUsesWorkingDirectory(t *testing.T) {
	t.Parallel()
	compiler, err := NewCompiler()
	require.NoError(t, err)
	t.Cleanup(func() { _ = compiler.Close() })

	program, err := compiler.Compile(t.Context(), readFixture(t, "working_directory.go.txt"))
	require.NoError(t, err)
	workingDirectory := t.TempDir()

	response, err := program.Invoke(t.Context(), json.RawMessage(`{}`), workingDirectory)
	require.NoError(t, err)
	require.NotNil(t, response.Output)
	var output struct {
		WorkingDirectory string `json:"working_directory"`
	}
	require.NoError(t, json.Unmarshal(*response.Output, &output))
	assert.Equal(t, workingDirectory, output.WorkingDirectory)
}
