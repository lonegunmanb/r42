package tools

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/lonegunmanb/r42/internal/config"
	"github.com/lonegunmanb/r42/internal/mcp"
	modulespec "github.com/lonegunmanb/r42/internal/module/spec"
	"github.com/lonegunmanb/r42/internal/nibexec/research"
	"github.com/lonegunmanb/r42/internal/plan"
	researchspec "github.com/lonegunmanb/r42/internal/research/spec"
	"github.com/lonegunmanb/r42/internal/tool/document"
	"github.com/lonegunmanb/r42/internal/tool/gotool"
	"github.com/lonegunmanb/r42/internal/tool/starlarktool"
	"github.com/lonegunmanb/sofa/nib/harness/runtime"
	"github.com/lonegunmanb/sofa/nib/model"
	"github.com/lonegunmanb/sofa/nib/redact"
	nibsecrets "github.com/lonegunmanb/sofa/nib/worker/secrets"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"
)

const (
	testGoToolID  = "tool_go_echo_00000000-0000-0000-0000-000000000001"
	testExtToolID = "tool_ext_echo_00000000-0000-0000-0000-000000000002"
)

const testGoToolSource = `import "context"

type Input struct {
	Query string ` + "`json:\"query\"`" + `
}

type Output struct {
	Summary string ` + "`json:\"summary\"`" + `
}

func Invoke(_ context.Context, input Input) (ToolResponse[Output], error) {
	return ToolResponse[Output]{Accepted: true, Output: &Output{Summary: input.Query}}, nil
}
`

func TestRedactingToolHandler_ScrubsAllThreeRoutes(t *testing.T) {
	t.Parallel()

	const secret = "sk-live-very-secret-value-019a"
	redactor := redact.NewStrict([]string{secret})
	basicAuth := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + secret))
	colonAuth := base64.StdEncoding.EncodeToString([]byte(":" + secret))
	encoded, err := json.Marshal(secret)
	require.NoError(t, err)
	jsonEscaped := strings.Trim(string(encoded), `"`)

	handler := RedactingToolHandler(func(context.Context, runtime.ToolInvocation) (runtime.ToolOutput, error) {
		return runtime.ToolOutput{
				ResultType:       runtime.HostToolResultFailure,
				TextResultForLLM: "text " + secret + " " + basicAuth + " " + colonAuth + " " + jsonEscaped,
				HandlerError:     "handler " + secret + " " + basicAuth + " " + colonAuth + " " + jsonEscaped,
			},
			fmt.Errorf("failed with %s %s %s %s", secret, basicAuth, colonAuth, jsonEscaped)
	}, redactor)

	out, err := handler(context.Background(), runtime.ToolInvocation{ToolName: "probe"})
	require.Error(t, err)
	for _, leaked := range []string{secret, basicAuth, colonAuth, jsonEscaped} {
		assert.NotContains(t, out.TextResultForLLM, leaked)
		assert.NotContains(t, out.HandlerError, leaked)
		assert.NotContains(t, err.Error(), leaked)
	}
	assert.Contains(t, out.TextResultForLLM, redact.Placeholder)
	assert.Contains(t, out.HandlerError, redact.Placeholder)
	assert.Contains(t, err.Error(), redact.Placeholder)
}

func TestRedactingToolHandler_PreservesContextErrorsWithoutLeakingSecret(t *testing.T) {
	t.Parallel()

	const secret = "sk-context-secret-019a"
	redactor := redact.NewStrict([]string{secret})
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		handler := RedactingToolHandler(func(context.Context, runtime.ToolInvocation) (runtime.ToolOutput, error) {
			return runtime.ToolOutput{}, fmt.Errorf("secret=%s: %w", secret, cause)
		}, redactor)
		_, err := handler(context.Background(), runtime.ToolInvocation{})
		require.Error(t, err)
		assert.NotContains(t, err.Error(), secret)
		assert.NotContains(t, fmt.Sprintf("%#v", err), secret)
		require.ErrorIs(t, err, cause)
		assert.NoError(t, errors.Unwrap(err), "redacted errors must not expose the raw cause")
	}
}

func TestRedactingStreamWriter_SplitsSecretAcross8KiBBoundary(t *testing.T) {
	t.Parallel()

	secret := strings.Repeat("S", 40)
	redactor := redact.NewStrict([]string{secret})
	var dst bytes.Buffer
	writer := NewRedactingStreamWriter(&dst, redactor)

	prefix := strings.Repeat("é", 4086) // 8172 bytes, valid UTF-8
	require.Len(t, prefix, 8172)
	payload := prefix + secret + strings.Repeat("tail-é", 4)
	require.Equal(t, 8172, strings.Index(payload, secret))

	_, err := writer.Write([]byte(payload[:8192]))
	require.NoError(t, err)
	_, err = writer.Write([]byte(payload[8192:]))
	require.NoError(t, err)
	require.NoError(t, writer.Close())

	out := dst.String()
	assert.NotContains(t, out, secret)
	assert.Contains(t, out, redact.Placeholder)
	assert.True(t, strings.HasPrefix(out, prefix))
	assert.True(t, strings.HasSuffix(out, strings.Repeat("tail-é", 4)))
	assert.True(t, utf8.ValidString(out))
}

//nolint:paralleltest // goleak.VerifyNone must observe this test without concurrent package tests.
func TestRedactingStreamWriter_ConcurrentWrites(t *testing.T) {
	defer goleak.VerifyNone(t)

	const secret = "sk-concurrent-stream-secret-019a"
	redactor := redact.NewStrict([]string{secret})
	var dst bytes.Buffer
	writer := NewRedactingStreamWriter(&dst, redactor)

	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			_, writeErr := io.WriteString(writer, "prefix "+secret+" suffix\n")
			assert.NoError(t, writeErr)
		})
	}
	wg.Wait()
	require.NoError(t, writer.Close())
	assert.NotContains(t, dst.String(), secret)
	assert.Equal(t, 16, strings.Count(dst.String(), redact.Placeholder))
}

//nolint:paralleltest // goleak.VerifyNone must observe this test without concurrent package tests.
func TestToolCallQuota_ConcurrentReserve(t *testing.T) {
	defer goleak.VerifyNone(t)

	quota := newToolCallQuota(map[string]int{"r42_starlark": 5})
	var wg sync.WaitGroup
	var mu sync.Mutex
	granted := 0
	for range 32 {
		wg.Go(func() {
			if reserveErr := quota.reserve("r42_starlark"); reserveErr == nil {
				mu.Lock()
				granted++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	assert.Equal(t, 5, granted)
}

func TestHostToolAdapters_PhaseVisibilityMatrix(t *testing.T) {
	t.Parallel()

	registry, cleanup := NewTaskToolRegistry(nil)
	t.Cleanup(func() { require.NoError(t, cleanup()) })
	taskRegistry, ok := registry.(*TaskToolRegistry)
	require.True(t, ok)
	taskRegistry.RegisterToolDefinitions(map[string]plan.ToolSpec{
		testGoToolID: {
			ID: testGoToolID, Address: "go_tool.echo", Kind: string(config.AddressKindGo),
			Description: "Echo a query.", Source: testGoToolSource,
		},
		testExtToolID: {
			ID: testExtToolID, Address: "external_tool.echo", Kind: string(config.AddressKindExternal),
			Description: "External echo.", Program: externalHelperProgram(),
			InputTypeExpression: "object({ note = string })", OutputTypeExpression: "string",
		},
	})
	plan := modulespec.ResearchPlan{Config: researchspec.Config{
		Starlark:          researchspec.DefaultStarlarkConfig(),
		CollectionToolIDs: []string{testGoToolID, testExtToolID},
		Policy: researchspec.SessionPolicy{
			ToolIDs: []string{researchspec.StarlarkToolName, testGoToolID, testExtToolID},
		},
	}}
	workDir := t.TempDir()

	cases := []struct {
		phase    string
		contains []string
		absent   []string
		exact    []string
	}{
		{phase: research.PhaseCollection, contains: []string{testGoToolID, testExtToolID, documentToolName}, absent: []string{researchspec.StarlarkToolName, "mcp_server"}},
		{phase: research.PhaseCollectionQC, absent: []string{testGoToolID, testExtToolID, documentToolName, researchspec.StarlarkToolName, "mcp_server"}, exact: []string{
			"r42_collection_qc_verdict", "r42_list_artifact_files", "r42_list_artifacts", "r42_qc_expand_quote",
			"r42_query_artifact_json", "r42_read_artifact", "r42_read_artifact_json_schema",
			"r42_read_information_needs", "r42_search_artifact", "r42_search_artifacts",
		}},
		{phase: research.PhaseResearch, contains: []string{researchspec.StarlarkToolName, documentToolName, testGoToolID}, absent: []string{testExtToolID, "mcp_server"}},
		{phase: research.PhaseFinalQC, absent: []string{testGoToolID, testExtToolID, documentToolName, "mcp_server"}, exact: []string{
			"r42_list_artifact_files", "r42_list_artifacts", "r42_qc_expand_quote", "r42_query_artifact_json",
			"r42_read_artifact", "r42_read_artifact_json_schema", "r42_search_artifact",
			"r42_search_artifacts", researchspec.StarlarkToolName,
		}},
	}
	for _, tc := range cases {
		t.Run(tc.phase, func(t *testing.T) {
			t.Parallel()
			specs, handlers, err := registry.ToolsForPhase(context.Background(), tc.phase, plan, workDir)
			require.NoError(t, err)
			names := make([]string, 0, len(specs))
			for _, spec := range specs {
				names = append(names, spec.Name)
			}
			sort.Strings(names)
			if tc.exact != nil {
				expected := append([]string{}, tc.exact...)
				sort.Strings(expected)
				assert.Equal(t, expected, names)
			}
			for _, want := range tc.contains {
				assert.Contains(t, names, want)
			}
			for _, unwanted := range tc.absent {
				assert.NotContains(t, names, unwanted)
			}
			assert.Len(t, handlers, len(specs))
			for _, name := range names {
				assert.Contains(t, handlers, name)
			}
		})
	}
}

func TestBuildSessionMCPServers_PhaseIsolation(t *testing.T) {
	t.Parallel()

	bearerRef := "MARKET_TOKEN"
	stdioRef := "MARKET_KEY"
	plan := modulespec.ResearchPlan{MCPServers: []mcp.Config{
		{
			Name: "market-http", Transport: mcp.TransportHTTP, Tools: []string{"quote"}, Timeout: 5 * time.Second,
			HTTP: &mcp.HTTPConfig{URL: "https://mcp.example.test/mcp", BearerTokenRef: &bearerRef},
		},
		{
			Name: "market-stdio", Transport: mcp.TransportStdio, Tools: []string{"history"}, Timeout: 5 * time.Second,
			Stdio: &mcp.StdioConfig{Command: "market-mcp", Args: []string{"--stdio"}, EnvRefs: map[string]string{"API_KEY": stdioRef}},
		},
	}}
	secrets := map[string]string{bearerRef: "bearer-secret-value", stdioRef: "stdio-secret-value"}

	servers, err := BuildSessionMCPServers(research.PhaseCollection, plan, secrets)
	require.NoError(t, err)
	require.Len(t, servers, 2)
	assert.Equal(t, "market-http", servers[0].Name)
	assert.Equal(t, "Bearer bearer-secret-value", servers[0].HTTP.Headers["Authorization"])
	assert.Equal(t, []string{"quote"}, servers[0].Tools)
	assert.Equal(t, "market-stdio", servers[1].Name)
	assert.Equal(t, "stdio-secret-value", servers[1].Stdio.Env["API_KEY"])
	assert.Equal(t, []string{"--stdio"}, servers[1].Stdio.Args)

	for _, phase := range []string{research.PhaseCollectionQC, research.PhaseResearch, research.PhaseFinalQC} {
		servers, err := BuildSessionMCPServers(phase, plan, secrets)
		require.NoError(t, err)
		assert.Empty(t, servers, "phase %s must not expose MCP servers", phase)
	}

	_, err = BuildSessionMCPServers(research.PhaseCollection, plan, map[string]string{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), bearerRef)
}

func TestTaskToolRegistry_SessionMCPServersIgnoresAmbientEnv(t *testing.T) {
	bearerRef := "R42_TEST_TOOLS_AMBIENT_MCP"
	t.Setenv(bearerRef, "ambient-secret-value")

	plan := modulespec.ResearchPlan{MCPServers: []mcp.Config{{
		Name: "ambient-http", Transport: mcp.TransportHTTP, Tools: []string{"quote"}, Timeout: 5 * time.Second,
		HTTP: &mcp.HTTPConfig{URL: "https://mcp.example.test/mcp", BearerTokenRef: &bearerRef},
	}}}
	registry, cleanup := NewTaskToolRegistry(nil)
	t.Cleanup(func() { require.NoError(t, cleanup()) })
	taskRegistry, ok := registry.(*TaskToolRegistry)
	require.True(t, ok)

	_, err := taskRegistry.SessionMCPServers(research.PhaseCollection, plan)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is not set")
	assert.NotContains(t, err.Error(), "ambient-secret-value")
}

func TestNewTaskToolRegistryFromResolved_ScopesCredentialsAndRedaction(t *testing.T) {
	t.Parallel()

	const harnessRef = "R42_TOOLS_HARNESS_TOKEN"
	const redactOnlyRef = "R42_TOOLS_REDACT_ONLY"
	const harnessValue = "harness-secret-value"
	const redactOnlyValue = "redact-only-secret-value"
	lookup := map[string]string{
		harnessRef:    harnessValue,
		redactOnlyRef: redactOnlyValue,
	}
	resolver := nibsecrets.NewHostResolver(nibsecrets.HostResolverOptions{
		LookupEnv: func(key string) (string, bool) {
			value, ok := lookup[key]
			return value, ok
		},
	})
	resolved, err := resolver.Resolve(context.Background(), model.OwnerRef{
		Namespace: "r42", Kind: "r42.research", ID: "task-tools",
	}, []model.SecretRef{
		{Name: harnessRef, Source: harnessRef, Scope: model.SecretScopeHarnessEnv},
		{Name: redactOnlyRef, Source: redactOnlyRef, Scope: model.SecretScopeRedactOnly},
	})
	require.NoError(t, err)

	provider := staticProtocolProvider{
		specs: []runtime.HostToolSpec{{Name: "leaky"}},
		handlers: map[string]runtime.ToolHandler{
			"leaky": func(context.Context, runtime.ToolInvocation) (runtime.ToolOutput, error) {
				return runtime.ToolOutput{
					ResultType:       runtime.HostToolResultSuccess,
					TextResultForLLM: harnessValue + " " + redactOnlyValue,
				}, nil
			},
		},
	}
	registry, cleanup := NewTaskToolRegistryFromResolved(resolved, provider)
	t.Cleanup(func() { require.NoError(t, cleanup()) })
	taskRegistry, ok := registry.(*TaskToolRegistry)
	require.True(t, ok)

	harnessPlan := modulespec.ResearchPlan{MCPServers: []mcp.Config{{
		Name: "harness-http", Transport: mcp.TransportHTTP, Tools: []string{"quote"}, Timeout: 5 * time.Second,
		HTTP: &mcp.HTTPConfig{URL: "https://mcp.example.test/mcp", BearerTokenRef: ptrRef(harnessRef)},
	}}}
	servers, err := taskRegistry.SessionMCPServers(research.PhaseCollection, harnessPlan)
	require.NoError(t, err)
	require.Len(t, servers, 1)
	require.NotNil(t, servers[0].HTTP)
	assert.Equal(t, "Bearer "+harnessValue, servers[0].HTTP.Headers["Authorization"])

	redactOnlyPlan := modulespec.ResearchPlan{MCPServers: []mcp.Config{{
		Name: "redact-only-http", Transport: mcp.TransportHTTP, Tools: []string{"quote"}, Timeout: 5 * time.Second,
		HTTP: &mcp.HTTPConfig{URL: "https://mcp.example.test/mcp", BearerTokenRef: ptrRef(redactOnlyRef)},
	}}}
	_, err = taskRegistry.SessionMCPServers(research.PhaseCollection, redactOnlyPlan)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is not set")

	_, handlers, err := taskRegistry.ToolsForPhase(context.Background(), research.PhaseCollectionQC, modulespec.ResearchPlan{}, t.TempDir())
	require.NoError(t, err)
	output, err := handlers["leaky"](context.Background(), runtime.ToolInvocation{ToolName: "leaky"})
	require.NoError(t, err)
	assert.NotContains(t, output.TextResultForLLM, harnessValue)
	assert.NotContains(t, output.TextResultForLLM, redactOnlyValue)
	assert.Contains(t, output.TextResultForLLM, redact.Placeholder)
}

func ptrRef(value string) *string {
	return &value
}

func TestReadDocumentAdapter_RejectsForbiddenFieldsBeforeInvoke(t *testing.T) {
	t.Parallel()

	for _, field := range []string{"output", "use_docintel", "endpoint", "use_cu", "cu_endpoint", "cu_analyzer", "cu_file_types"} {
		t.Run(field, func(t *testing.T) {
			t.Parallel()
			runner := &fakeDocumentRunner{available: true, result: document.Result{Content: "# hi"}}
			_, handler, err := newDocumentAdapter(runner, t.TempDir(), newToolCallQuota(nil))
			require.NoError(t, err)
			handler = RedactingToolHandler(handler, redact.NewStrict(nil))
			args := map[string]any{"filename": "report.pdf"}
			if field == "use_docintel" || field == "use_cu" {
				args[field] = true
			} else {
				args[field] = "leak.md"
			}
			encoded, err := json.Marshal(args)
			require.NoError(t, err)
			out, err := handler(context.Background(), runtime.ToolInvocation{ToolName: documentToolName, ArgumentsJSON: encoded})
			require.NoError(t, err)
			assert.Equal(t, runtime.HostToolResultFailure, out.ResultType)
			assert.Contains(t, out.HandlerError, field)
			assert.Equal(t, 0, runner.callCount())
		})
	}
}

func TestReadDocumentAdapter_RejectsNonObjectArguments(t *testing.T) {
	t.Parallel()

	for _, arguments := range [][]byte{[]byte(`null`), []byte(`[]`), []byte(`"report.pdf"`)} {
		t.Run(string(arguments), func(t *testing.T) {
			t.Parallel()
			runner := &fakeDocumentRunner{available: true, result: document.Result{Content: "# hi"}}
			_, handler, err := newDocumentAdapter(runner, t.TempDir(), newToolCallQuota(nil))
			require.NoError(t, err)
			out, err := handler(context.Background(), runtime.ToolInvocation{
				ToolName: documentToolName, ArgumentsJSON: arguments,
			})
			require.NoError(t, err)
			assert.Equal(t, runtime.HostToolResultFailure, out.ResultType)
			assert.Equal(t, 0, runner.callCount())
		})
	}
}

func TestReadDocumentAdapter_UnavailableRunnerFails(t *testing.T) {
	t.Parallel()

	runner := &fakeDocumentRunner{available: false}
	_, handler, err := newDocumentAdapter(runner, t.TempDir(), newToolCallQuota(nil))
	require.NoError(t, err)
	out, err := handler(context.Background(), runtime.ToolInvocation{
		ToolName: documentToolName, ArgumentsJSON: []byte(`{"filename":"report.pdf"}`),
	})
	require.NoError(t, err)
	assert.Equal(t, runtime.HostToolResultFailure, out.ResultType)
	assert.Contains(t, strings.ToLower(out.HandlerError), "markitdown")
	assert.Equal(t, 0, runner.callCount())
}

func TestReadDocumentAdapter_SchemaOmitsForbiddenFields(t *testing.T) {
	t.Parallel()

	runner := &fakeDocumentRunner{available: true}
	spec, _, err := newDocumentAdapter(runner, t.TempDir(), newToolCallQuota(nil))
	require.NoError(t, err)
	var schema map[string]any
	require.NoError(t, json.Unmarshal(spec.ParametersJSONSchema, &schema))
	properties, ok := schema["properties"].(map[string]any)
	require.True(t, ok)
	for _, forbidden := range []string{"output", "use_docintel", "endpoint", "use_cu", "cu_endpoint", "cu_analyzer", "cu_file_types"} {
		assert.NotContains(t, properties, forbidden)
	}
	assert.Contains(t, properties, "filename")
}

func TestReadDocumentAdapter_ZeroesForbiddenFieldsAndReturnsContent(t *testing.T) {
	t.Parallel()

	runner := &fakeDocumentRunner{available: true, result: document.Result{Content: "# converted"}}
	_, handler, err := newDocumentAdapter(runner, t.TempDir(), newToolCallQuota(nil))
	require.NoError(t, err)
	out, err := handler(context.Background(), runtime.ToolInvocation{
		ToolName: documentToolName, ArgumentsJSON: []byte(`{"filename":"report.pdf"}`),
	})
	require.NoError(t, err)
	assert.Equal(t, runtime.HostToolResultSuccess, out.ResultType)
	assert.Contains(t, out.TextResultForLLM, "# converted")
	require.Equal(t, 1, runner.callCount())
	got := runner.lastInput()
	assert.Equal(t, "report.pdf", got.Filename)
	assert.Empty(t, got.Output)
	assert.False(t, got.UseDocIntel)
	assert.Empty(t, got.Endpoint)
	assert.False(t, got.UseCU)
	assert.Empty(t, got.CUEndpoint)
	assert.Empty(t, got.CUAnalyzer)
	assert.Empty(t, got.CUFileTypes)
}

func TestReadDocumentAdapter_QuotaRejectsOverLimitWithoutChargingInvalidArgs(t *testing.T) {
	t.Parallel()

	runner := &fakeDocumentRunner{available: true, result: document.Result{Content: "# converted"}}
	quota := newToolCallQuota(map[string]int{documentToolName: 1})
	_, handler, err := newDocumentAdapter(runner, t.TempDir(), quota)
	require.NoError(t, err)

	invalid, err := handler(context.Background(), runtime.ToolInvocation{
		ToolName: documentToolName, ArgumentsJSON: []byte(`{"output":"leak.md"}`),
	})
	require.NoError(t, err)
	assert.Equal(t, runtime.HostToolResultFailure, invalid.ResultType)
	assert.Equal(t, 0, runner.callCount())

	first, err := handler(context.Background(), runtime.ToolInvocation{
		ToolName: documentToolName, ArgumentsJSON: []byte(`{"filename":"report.pdf"}`),
	})
	require.NoError(t, err)
	assert.Equal(t, runtime.HostToolResultSuccess, first.ResultType)
	assert.Equal(t, 1, runner.callCount())

	second, err := handler(context.Background(), runtime.ToolInvocation{
		ToolName: documentToolName, ArgumentsJSON: []byte(`{"filename":"report.pdf"}`),
	})
	require.NoError(t, err)
	assert.Equal(t, runtime.HostToolResultFailure, second.ResultType)
	assert.Contains(t, strings.ToLower(second.HandlerError), "quota")
	assert.Equal(t, 1, runner.callCount())
}

func TestStarlarkAdapter_QuotaNotConsumedByInvalidArgs(t *testing.T) {
	t.Parallel()

	registry, cleanup := NewTaskToolRegistry(nil)
	t.Cleanup(func() { require.NoError(t, cleanup()) })
	taskRegistry, ok := registry.(*TaskToolRegistry)
	require.True(t, ok)
	taskRegistry.starlarkRunner = evaluateStarlarkRunner{}

	plan := modulespec.ResearchPlan{Config: researchspec.Config{
		Starlark: researchspec.DefaultStarlarkConfig(),
		QC:       &researchspec.QCConfig{ToolCallQuota: map[string]int{researchspec.StarlarkToolName: 1}},
	}}
	_, handlers, err := registry.ToolsForPhase(context.Background(), research.PhaseFinalQC, plan, t.TempDir())
	require.NoError(t, err)
	handler, ok := handlers[researchspec.StarlarkToolName]
	require.True(t, ok)

	invalid, err := handler(context.Background(), runtime.ToolInvocation{
		ToolName: researchspec.StarlarkToolName, ArgumentsJSON: []byte(`{"code":["not","a","string"],"data_json":"null"}`),
	})
	require.NoError(t, err)
	assert.Equal(t, runtime.HostToolResultFailure, invalid.ResultType)

	validArgs := []byte(`{"code":"result = data + 1","data_json":"41"}`)
	first, err := handler(context.Background(), runtime.ToolInvocation{ToolName: researchspec.StarlarkToolName, ArgumentsJSON: validArgs})
	require.NoError(t, err)
	assert.Equal(t, runtime.HostToolResultSuccess, first.ResultType)
	assert.Contains(t, first.TextResultForLLM, `"accepted":true`)

	second, err := handler(context.Background(), runtime.ToolInvocation{ToolName: researchspec.StarlarkToolName, ArgumentsJSON: validArgs})
	require.NoError(t, err)
	assert.Equal(t, runtime.HostToolResultFailure, second.ResultType)
	assert.Contains(t, strings.ToLower(second.HandlerError), "quota")
}

func TestTaskToolRegistry_CleanupRemovesCompilerDirectory(t *testing.T) {
	tempRoot := t.TempDir()
	t.Setenv("TMPDIR", tempRoot)
	t.Setenv("TMP", tempRoot)
	t.Setenv("TEMP", tempRoot)

	registry, cleanup := NewTaskToolRegistry(nil)
	require.NotNil(t, registry)
	before, err := filepath.Glob(filepath.Join(tempRoot, "r42-go-tools-*"))
	require.NoError(t, err)
	require.Len(t, before, 1)

	require.NoError(t, cleanup())
	after, err := filepath.Glob(filepath.Join(tempRoot, "r42-go-tools-*"))
	require.NoError(t, err)
	assert.Empty(t, after)
	require.NoError(t, cleanup(), "cleanup must be idempotent")
}

func TestGoToolAdapter_InvokeAndQuotaRollback(t *testing.T) {
	t.Parallel()

	const source = `import "context"

type Input struct {
	Query string ` + "`json:\"query\"`" + `
}

type Output struct {
	Summary string ` + "`json:\"summary\"`" + `
}

func Invoke(_ context.Context, input Input) (ToolResponse[Output], error) {
	if input.Query == "reject" {
		return ToolResponse[Output]{
			Accepted: false,
			Issues:   []Issue{{Code: "rejected", Message: "rejected by test tool"}},
		}, nil
	}
	return ToolResponse[Output]{Accepted: true, Output: &Output{Summary: "ok:" + input.Query}}, nil
}
`
	const toolID = "tool_go_reject_00000000-0000-0000-0000-000000000003"
	registry, cleanup := NewTaskToolRegistry(nil)
	t.Cleanup(func() { require.NoError(t, cleanup()) })
	taskRegistry, ok := registry.(*TaskToolRegistry)
	require.True(t, ok)
	taskRegistry.RegisterToolDefinitions(map[string]plan.ToolSpec{
		toolID: {
			ID: toolID, Address: "go_tool.reject", Kind: string(config.AddressKindGo),
			Description: "Reject or echo.", Source: source,
		},
	})
	plan := modulespec.ResearchPlan{Config: researchspec.Config{
		CollectionToolIDs: []string{toolID},
		Policy:            researchspec.SessionPolicy{ToolCallQuota: map[string]int{toolID: 1}},
	}}
	_, handlers, err := registry.ToolsForPhase(context.Background(), research.PhaseCollection, plan, t.TempDir())
	require.NoError(t, err)
	handler := handlers[toolID]
	require.NotNil(t, handler)

	frozen, err := handlers["r42_set_information_needs"](context.Background(), runtime.ToolInvocation{
		ToolName:      "r42_set_information_needs",
		ArgumentsJSON: []byte(`{"information_needs":[{"question":"does it work?","stop_conditions":[{"condition":"source confirms it"}]}]}`),
	})
	require.NoError(t, err)
	require.Equal(t, runtime.HostToolResultSuccess, frozen.ResultType, frozen.TextResultForLLM)
	require.Contains(t, frozen.TextResultForLLM, `"accepted":true`)

	invalid, err := handler(context.Background(), runtime.ToolInvocation{
		ToolName: toolID, ArgumentsJSON: []byte(`{"query":[]}`),
	})
	require.NoError(t, err)
	assert.Equal(t, runtime.HostToolResultFailure, invalid.ResultType)

	rejected, err := handler(context.Background(), runtime.ToolInvocation{
		ToolName: toolID, ArgumentsJSON: []byte(`{"query":"reject"}`),
	})
	require.NoError(t, err)
	assert.Equal(t, runtime.HostToolResultSuccess, rejected.ResultType)
	assert.Contains(t, rejected.TextResultForLLM, `"accepted":false`)

	accepted, err := handler(context.Background(), runtime.ToolInvocation{
		ToolName: toolID, ArgumentsJSON: []byte(`{"query":"ok"}`),
	})
	require.NoError(t, err)
	assert.Equal(t, runtime.HostToolResultSuccess, accepted.ResultType)
	assert.Contains(t, accepted.TextResultForLLM, `"accepted":true`)
	assert.Contains(t, accepted.TextResultForLLM, `"summary":"ok:ok"`)

	exhausted, err := handler(context.Background(), runtime.ToolInvocation{
		ToolName: toolID, ArgumentsJSON: []byte(`{"query":"again"}`),
	})
	require.NoError(t, err)
	assert.Equal(t, runtime.HostToolResultFailure, exhausted.ResultType)
	assert.Contains(t, strings.ToLower(exhausted.HandlerError), "quota")
}

type staticProtocolProvider struct {
	specs    []runtime.HostToolSpec
	handlers map[string]runtime.ToolHandler
}

func (p staticProtocolProvider) ToolsForPhase(context.Context, string, modulespec.ResearchPlan, string) ([]runtime.HostToolSpec, map[string]runtime.ToolHandler, error) {
	return p.specs, p.handlers, nil
}

func TestTaskToolRegistry_IgnoresUnadvertisedProviderHandlers(t *testing.T) {
	t.Parallel()

	provider := staticProtocolProvider{
		specs: []runtime.HostToolSpec{{Name: "advertised"}},
		handlers: map[string]runtime.ToolHandler{
			"advertised": func(context.Context, runtime.ToolInvocation) (runtime.ToolOutput, error) {
				return runtime.ToolOutput{ResultType: runtime.HostToolResultSuccess, TextResultForLLM: "{}"}, nil
			},
			"hidden": func(context.Context, runtime.ToolInvocation) (runtime.ToolOutput, error) {
				return runtime.ToolOutput{ResultType: runtime.HostToolResultSuccess, TextResultForLLM: "{}"}, nil
			},
		},
	}
	registry, cleanup := NewTaskToolRegistry(nil, provider)
	t.Cleanup(func() { require.NoError(t, cleanup()) })
	specs, handlers, err := registry.ToolsForPhase(
		context.Background(), research.PhaseCollectionQC, modulespec.ResearchPlan{}, t.TempDir(),
	)
	require.NoError(t, err)
	names := make([]string, 0, len(specs))
	for _, spec := range specs {
		names = append(names, spec.Name)
	}
	assert.Contains(t, names, "advertised")
	assert.NotContains(t, names, "hidden")
	assert.Contains(t, handlers, "advertised")
	assert.NotContains(t, handlers, "hidden")
	assert.Len(t, handlers, len(specs))
}

func TestHostToolAdapters_Adversarial(t *testing.T) {
	t.Run("Probe1_StreamSecretAcross8KiBBoundary", func(t *testing.T) {
		t.Parallel()
		secret := strings.Repeat("K", 40)
		redactor := redact.NewStrict([]string{secret})
		var dst bytes.Buffer
		writer := NewRedactingStreamWriter(&dst, redactor)
		prefix := strings.Repeat("é", 4086) // 8172 bytes
		payload := prefix + secret + "tail"
		_, err := writer.Write([]byte(payload[:8192]))
		require.NoError(t, err)
		_, err = writer.Write([]byte(payload[8192:]))
		require.NoError(t, err)
		require.NoError(t, writer.Close())
		assert.Equal(t, prefix+redact.Placeholder+"tail", dst.String())
		assert.True(t, utf8.ValidString(dst.String()))
	})

	t.Run("Probe2_ThreeRoutesAllEncodings", func(t *testing.T) {
		t.Parallel()
		const secret = "sk-probe2-\"<>\\-secret-019a"
		redactor := redact.NewStrict([]string{secret})
		variants := []string{
			secret,
			base64.StdEncoding.EncodeToString([]byte("x-access-token:" + secret)),
			base64.StdEncoding.EncodeToString([]byte(":" + secret)),
		}
		encoded, err := json.Marshal(secret)
		require.NoError(t, err)
		variants = append(variants, string(encoded[1:len(encoded)-1]))
		joined := strings.Join(variants, " | ")
		handler := RedactingToolHandler(func(context.Context, runtime.ToolInvocation) (runtime.ToolOutput, error) {
			return runtime.ToolOutput{TextResultForLLM: joined, HandlerError: joined}, errors.New(joined)
		}, redactor)
		out, err := handler(context.Background(), runtime.ToolInvocation{})
		require.Error(t, err)
		for _, route := range []string{out.TextResultForLLM, out.HandlerError, err.Error()} {
			for _, variant := range variants {
				assert.NotContains(t, route, variant)
			}
			assert.Contains(t, route, redact.Placeholder)
		}
	})

	t.Run("Probe3_ContextErrorChainWithoutPlaintext", func(t *testing.T) {
		t.Parallel()
		const secret = "sk-probe3-secret-019a"
		handler := RedactingToolHandler(func(context.Context, runtime.ToolInvocation) (runtime.ToolOutput, error) {
			return runtime.ToolOutput{}, fmt.Errorf("secret=%s: %w", secret, context.Canceled)
		}, redact.NewStrict([]string{secret}))
		_, err := handler(context.Background(), runtime.ToolInvocation{})
		require.Error(t, err)
		assert.NotContains(t, err.Error(), secret)
		require.ErrorIs(t, err, context.Canceled)
		assert.NoError(t, errors.Unwrap(err))
	})

	t.Run("Probe4_ExternalToolEnvAndStderrRedactionIsolatedPerTask", func(t *testing.T) {
		t.Parallel()
		definition := plan.ToolSpec{
			ID: testExtToolID, Address: "external_tool.echo", Kind: string(config.AddressKindExternal),
			Description: "External echo.", Program: externalHelperProgram(),
			InputTypeExpression: "object({ note = string })", OutputTypeExpression: "string",
		}
		secretA := "sk-probe4-task-a-secret"
		secretB := "sk-probe4-task-b-secret"
		var stderrA, stderrB bytes.Buffer
		_, handlerA, err := newExternalToolAdapter(definition, map[string]string{
			"R42_TOOLS_EXTERNAL_HELPER": "1", "TASK_SECRET": secretA,
		}, t.TempDir(), &stderrA, redact.NewStrict([]string{secretA}), newToolCallQuota(nil))
		require.NoError(t, err)
		_, handlerB, err := newExternalToolAdapter(definition, map[string]string{
			"R42_TOOLS_EXTERNAL_HELPER": "1", "TASK_SECRET": secretB,
		}, t.TempDir(), &stderrB, redact.NewStrict([]string{secretB}), newToolCallQuota(nil))
		require.NoError(t, err)
		handlerA = RedactingToolHandler(handlerA, redact.NewStrict([]string{secretA}))
		handlerB = RedactingToolHandler(handlerB, redact.NewStrict([]string{secretB}))

		var wg sync.WaitGroup
		results := make([]runtime.ToolOutput, 2)
		errs := make([]error, 2)
		for index, handler := range []runtime.ToolHandler{handlerA, handlerB} {
			wg.Go(func() {
				results[index], errs[index] = handler(context.Background(), runtime.ToolInvocation{
					ToolName: testExtToolID, ArgumentsJSON: []byte(`{"note":"probe"}`),
				})
			})
		}
		wg.Wait()
		for index := range results {
			require.NoError(t, errs[index])
			assert.Equal(t, runtime.HostToolResultSuccess, results[index].ResultType)
		}
		assert.NotContains(t, stderrA.String(), secretA)
		assert.NotContains(t, stderrA.String(), secretB)
		assert.Contains(t, stderrA.String(), redact.Placeholder)
		assert.NotContains(t, stderrB.String(), secretB)
		assert.NotContains(t, stderrB.String(), secretA)
		assert.Contains(t, stderrB.String(), redact.Placeholder)
	})

	//nolint:paralleltest // goleak.VerifyNone must observe this subtest without concurrent package tests.
	t.Run("Probe5_ConcurrentRedactionStreamAndQuota", func(t *testing.T) {
		defer goleak.VerifyNone(t)
		const secret = "sk-probe5-concurrent-secret"
		redactor := redact.NewStrict([]string{secret})
		quota := newToolCallQuota(map[string]int{"probe": 8})
		var dst bytes.Buffer
		writer := NewRedactingStreamWriter(&dst, redactor)
		handler := RedactingToolHandler(func(context.Context, runtime.ToolInvocation) (runtime.ToolOutput, error) {
			return runtime.ToolOutput{TextResultForLLM: secret}, nil
		}, redactor)

		var wg sync.WaitGroup
		for range 16 {
			wg.Go(func() {
				out, err := handler(context.Background(), runtime.ToolInvocation{})
				require.NoError(t, err)
				assert.NotContains(t, out.TextResultForLLM, secret)
				_, writeErr := io.WriteString(writer, "x "+secret+" y\n")
				require.NoError(t, writeErr)
				_ = quota.reserve("probe")
			})
		}
		wg.Wait()
		require.NoError(t, writer.Close())
		assert.NotContains(t, dst.String(), secret)
	})
}

//nolint:paralleltest // Helper subprocess modes use os.Exit and intentionally own process-global state.
func TestExternalToolHelperProcess(t *testing.T) {
	if os.Getenv("R42_TOOLS_EXTERNAL_HELPER") != "1" {
		return
	}
	secret := os.Getenv("TASK_SECRET")
	_, _ = fmt.Fprintf(os.Stderr, "stderr secret=%s\n", secret)
	_, _ = fmt.Fprint(os.Stdout, `{"accepted":true,"output":"ok"}`)
	os.Exit(0)
}

func externalHelperProgram() []string {
	return []string{os.Args[0], "-test.run=^TestExternalToolHelperProcess$"}
}

type fakeDocumentRunner struct {
	mu          sync.Mutex
	available   bool
	result      document.Result
	err         error
	invocations []document.Input
}

func (r *fakeDocumentRunner) Available() bool {
	return r.available
}

func (r *fakeDocumentRunner) Invoke(_ context.Context, _ string, input document.Input) (document.Result, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.invocations = append(r.invocations, input)
	return r.result, r.err
}

func (r *fakeDocumentRunner) callCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.invocations)
}

func (r *fakeDocumentRunner) lastInput() document.Input {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.invocations) == 0 {
		return document.Input{}
	}
	return r.invocations[len(r.invocations)-1]
}

type evaluateStarlarkRunner struct{}

func (evaluateStarlarkRunner) Run(ctx context.Context, request starlarktool.WorkerRequest) (starlarktool.WorkerResponse, error) {
	result, err := starlarktool.Evaluate(ctx, request.Config, request.Code, request.DataJSON)
	if err != nil {
		var evaluationErr *starlarktool.Error
		if errors.As(err, &evaluationErr) {
			return starlarktool.WorkerResponse{Error: &starlarktool.WorkerError{
				Code: evaluationErr.Code, Message: evaluationErr.Error(),
				Stdout: evaluationErr.Stdout, Steps: evaluationErr.Steps,
			}}, nil
		}
		return starlarktool.WorkerResponse{}, err
	}
	return starlarktool.WorkerResponse{Result: &result}, nil
}

var _ = gotool.Analyze
