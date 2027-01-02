package gotool

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	corespec "github.com/lonegunmanb/r42/internal/spec"
)

type Compiler struct {
	mu        sync.Mutex
	directory string
	programs  map[string]*Program
	removeAll func(string) error
	closed    bool
}

type Program struct {
	path     string
	analysis Analysis
}

type Response struct {
	Accepted bool             `json:"accepted"`
	Output   *json.RawMessage `json:"output,omitempty"`
	Issues   []corespec.Issue `json:"issues,omitempty"`
	Stderr   string           `json:"-"`
}

type InvocationError struct {
	cause  error
	stdout string
	stderr string
}

func (e *InvocationError) Error() string { return e.cause.Error() }

func (e *InvocationError) Unwrap() error { return e.cause }

func (e *InvocationError) Stdout() string { return e.stdout }

func (e *InvocationError) Stderr() string { return e.stderr }

func NewCompiler() (*Compiler, error) {
	directory, err := os.MkdirTemp("", "r42-go-tools-")
	if err != nil {
		return nil, fmt.Errorf("creating inline Go tool directory: %w", err)
	}
	return &Compiler{
		directory: directory,
		programs:  make(map[string]*Program),
		removeAll: os.RemoveAll,
	}, nil
}

func (c *Compiler) Compile(ctx context.Context, source string, dependencies ...string) (*Program, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, fmt.Errorf("inline Go compiler is closed")
	}

	declaredDependencies := dependencies
	key := sourceKey(source, declaredDependencies)
	if cached, ok := c.programs[key]; ok {
		return cached, nil
	}
	analysis, err := AnalyzeWithDependencies(source, declaredDependencies)
	if err != nil {
		return nil, err
	}

	buildDirectory := filepath.Join(c.directory, key)
	if err = os.Mkdir(buildDirectory, 0o700); err != nil {
		return nil, fmt.Errorf("creating inline Go build directory: %w", err)
	}
	sourcePath := filepath.Join(buildDirectory, "main.go")
	if err = os.WriteFile(filepath.Join(buildDirectory, "go.mod"), []byte(moduleFile()), 0o600); err != nil {
		_ = c.removeAll(buildDirectory)
		return nil, fmt.Errorf("writing inline Go module: %w", err)
	}
	if err = os.WriteFile(sourcePath, []byte(wrapperSource(source)), 0o600); err != nil {
		_ = c.removeAll(buildDirectory)
		return nil, fmt.Errorf("writing inline Go wrapper: %w", err)
	}
	if err = declareDependencies(ctx, buildDirectory, source, declaredDependencies); err != nil {
		_ = c.removeAll(buildDirectory)
		return nil, err
	}
	executable := filepath.Join(buildDirectory, executableName())
	command := exec.CommandContext(ctx, "go", "build", "-o", executable, sourcePath)
	command.Dir = buildDirectory
	command.Env = append(os.Environ(), "GO111MODULE=on", "GOWORK=off", "GOFLAGS=-mod=mod")
	output, err := command.CombinedOutput()
	if err != nil {
		_ = c.removeAll(buildDirectory)
		return nil, fmt.Errorf("compiling inline Go tool: %w: %s", err, strings.TrimSpace(string(output)))
	}
	absolute, err := filepath.Abs(executable)
	if err != nil {
		_ = c.removeAll(buildDirectory)
		return nil, fmt.Errorf("resolving inline Go executable: %w", err)
	}
	program := &Program{path: absolute, analysis: analysis}
	c.programs[key] = program
	return program, nil
}

func moduleFile() string {
	version := runtime.Version()
	version = strings.TrimPrefix(version, "go")
	if index := strings.IndexByte(version, '.'); index >= 0 {
		if second := strings.IndexByte(version[index+1:], '.'); second >= 0 {
			version = version[:index+1+second]
		}
	}
	lines := []string{"module r42.inline.tool", "", "go " + version}
	return strings.Join(lines, "\n") + "\n"
}

func declareDependencies(ctx context.Context, directory, source string, dependencies []string) error {
	imports, err := importedPackagePaths(source)
	if err != nil {
		return err
	}
	for _, dependency := range dependencies {
		if err := validateDependencySelector(dependency); err != nil {
			return err
		}
		if !dependencyUsed(dependency, imports) {
			continue
		}
		command := exec.CommandContext(ctx, "go", "get", dependency)
		command.Dir = directory
		command.Env = append(os.Environ(), "GO111MODULE=on", "GOWORK=off", "GOFLAGS=-mod=mod")
		if output, err := command.CombinedOutput(); err != nil {
			return fmt.Errorf("running go get %q for inline Go tool: %w: %s", dependency, err, strings.TrimSpace(string(output)))
		}
	}
	return nil
}

func validateDependencySelector(dependency string) error {
	if dependency == "" || strings.HasPrefix(dependency, "-") || strings.ContainsAny(dependency, " \t\r\n") {
		return fmt.Errorf("invalid Go module dependency %q for inline Go tool", dependency)
	}
	modulePath, version, hasVersion := strings.Cut(dependency, "@")
	if modulePath == "" || (hasVersion && (version == "" || strings.Contains(version, "@"))) {
		return fmt.Errorf("invalid Go module dependency %q for inline Go tool", dependency)
	}
	return nil
}

func dependencyUsed(dependency string, imports []string) bool {
	modulePath := dependency
	if at := strings.LastIndexByte(modulePath, '@'); at >= 0 {
		modulePath = modulePath[:at]
	}
	if modulePath == "" {
		return false
	}
	for _, importPath := range imports {
		if importPath == modulePath || strings.HasPrefix(importPath, modulePath+"/") {
			return true
		}
	}
	return false
}

func (c *Compiler) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	if err := c.removeAll(c.directory); err != nil {
		return fmt.Errorf("removing inline Go tool directory: %w", err)
	}
	c.closed = true
	c.programs = nil
	return nil
}

func (p *Program) Path() string {
	return p.path
}

func (p *Program) Analysis() Analysis {
	return p.analysis
}

func (p *Program) Invoke(ctx context.Context, input json.RawMessage, workingDirectory string) (Response, error) {
	command := exec.CommandContext(ctx, p.path)
	command.Dir = workingDirectory
	command.Stdin = bytes.NewReader(input)
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	if err := command.Run(); err != nil {
		if contextError := ctx.Err(); contextError != nil {
			return Response{}, invocationError(
				fmt.Errorf("running inline Go tool: %w", contextError), stdout.String(), stderr.String(),
			)
		}
		return Response{}, invocationError(
			fmt.Errorf("running inline Go tool: %w: %s", err, strings.TrimSpace(stderr.String())),
			stdout.String(), stderr.String(),
		)
	}

	decoder := json.NewDecoder(&stdout)
	var response Response
	if err := decoder.Decode(&response); err != nil {
		return Response{}, invocationError(
			fmt.Errorf("decoding inline Go tool response: %w", err), stdout.String(), stderr.String(),
		)
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return Response{}, invocationError(
			errors.New("decoding inline Go tool response: expected exactly one JSON value"),
			stdout.String(), stderr.String(),
		)
	}
	validation := corespec.ToolResponse[json.RawMessage]{
		Accepted: response.Accepted,
		Output:   response.Output,
		Issues:   response.Issues,
	}
	if err := validation.Validate(); err != nil {
		return Response{}, invocationError(
			fmt.Errorf("validating inline Go tool response: %w", err), stdout.String(), stderr.String(),
		)
	}
	response.Stderr = stderr.String()
	return response, nil
}

func invocationError(cause error, stdout, stderr string) error {
	return &InvocationError{cause: cause, stdout: stdout, stderr: stderr}
}

func sourceKey(source string, dependencies []string) string {
	var builder strings.Builder
	builder.WriteString(runtime.Version())
	builder.WriteString("\x00")
	builder.WriteString(source)
	for _, dependency := range dependencies {
		builder.WriteString("\x00")
		builder.WriteString(dependency)
	}
	digest := sha256.Sum256([]byte(builder.String()))
	return hex.EncodeToString(digest[:])
}

func executableName() string {
	if runtime.GOOS == "windows" {
		return "tool.exe"
	}
	return "tool"
}
