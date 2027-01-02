package nibexec

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"sync"
	"testing"
	"time"

	"github.com/lonegunmanb/r42/internal/config"
	"github.com/lonegunmanb/r42/internal/harness"
	"github.com/lonegunmanb/r42/internal/mcp"
	modulespec "github.com/lonegunmanb/r42/internal/module/spec"
	"github.com/lonegunmanb/r42/internal/nibexec/research"
	"github.com/lonegunmanb/r42/internal/nibexec/taskapi"
	"github.com/lonegunmanb/r42/internal/plan"
	"github.com/lonegunmanb/r42/internal/provider"
	researchspec "github.com/lonegunmanb/r42/internal/research/spec"
	"github.com/lonegunmanb/r42/internal/sandbox"
	"github.com/lonegunmanb/sofa/nib/harness/runtime"
	"github.com/lonegunmanb/sofa/nib/model"
	nibexecutorv1 "github.com/lonegunmanb/sofa/nib/pkg/nibexecutor/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
)

const regressionGoToolSource = `import "context"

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

type captureSessionOpener struct {
	mu      sync.Mutex
	configs map[string]runtime.SessionConfig
}

func (o *captureSessionOpener) OpenPhase(_ context.Context, req research.PhaseOpenRequest) (runtime.Opener, func() error, error) {
	return &captureOpener{phase: req.Phase, parent: o}, func() error { return nil }, nil
}

func (o *captureSessionOpener) config(phase string) runtime.SessionConfig {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.configs[phase]
}

type captureOpener struct {
	phase  string
	parent *captureSessionOpener
}

func (o *captureOpener) Capabilities(context.Context) (runtime.Capabilities, error) {
	return runtime.Capabilities{
		ProtocolVersion: 2,
		BuiltinTools: []runtime.BuiltinToolSpec{
			{Name: "read", Category: runtime.ToolCategoryRead},
			{Name: "edit", Category: runtime.ToolCategoryWrite},
			{Name: "bash", Category: runtime.ToolCategoryExec},
		},
	}, nil
}

func (o *captureOpener) Open(_ context.Context, cfg runtime.SessionConfig) (runtime.Session, error) {
	o.parent.mu.Lock()
	if o.parent.configs == nil {
		o.parent.configs = make(map[string]runtime.SessionConfig)
	}
	o.parent.configs[o.phase] = cfg
	o.parent.mu.Unlock()
	return &captureSession{phase: o.phase, cfg: cfg}, nil
}

type captureSession struct {
	phase string
	cfg   runtime.SessionConfig
}

func (s *captureSession) ID() string { return "capture-" + s.phase }

func (s *captureSession) RunTurn(ctx context.Context, _ string, _ func(runtime.Event)) (runtime.TurnSummary, error) {
	summary := "done"
	switch s.phase {
	case research.PhaseCollectionQC:
		summary = "sufficient"
	case research.PhaseFinalQC:
		summary = "pass"
	}
	handler := s.cfg.ToolHandlers["complete"]
	if handler == nil {
		return runtime.TurnSummary{}, fmt.Errorf("phase %s has no complete handler", s.phase)
	}
	raw, err := json.Marshal(map[string]any{"summary": summary})
	if err != nil {
		return runtime.TurnSummary{}, err
	}
	if _, err := handler(ctx, runtime.ToolInvocation{ToolName: "complete", ArgumentsJSON: raw}); err != nil {
		return runtime.TurnSummary{}, err
	}
	return runtime.TurnSummary{FinalContent: "done"}, nil
}

func (s *captureSession) Flush(context.Context) error  { return nil }
func (s *captureSession) Abort(context.Context) error  { return nil }
func (s *captureSession) Resume(context.Context) error { return nil }
func (s *captureSession) ReadMCPResource(context.Context, string, string) ([]runtime.MCPResourceContent, error) {
	return nil, nil
}
func (s *captureSession) Close(context.Context) error { return nil }

type captureEventStream struct {
	grpc.ServerStream
	mu     sync.Mutex
	events []*nibexecutorv1.ExecuteEvent
}

func (s *captureEventStream) Context() context.Context { return context.Background() }

func (s *captureEventStream) Send(event *nibexecutorv1.ExecuteEvent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, event)
	return nil
}

func regressionPlan() modulespec.ResearchPlan {
	maxRounds := 2
	return modulespec.ResearchPlan{
		Config: researchspec.Config{
			PhaseMode:           researchspec.PhaseModeFull,
			Model:               "test-model",
			SystemPrompt:        "test",
			CollectionBatchSize: 10,
			MaxCollectionRounds: &maxRounds,
			ContextGovernor: researchspec.ContextGovernorConfig{
				ContextWindow:         128000,
				AutoCompactTokenLimit: 102400,
				ReadOnlyCallCap:       25,
			},
			QC: &researchspec.QCConfig{MaxRounds: maxRounds},
		},
		Harness:  &harness.Spec{Name: "test-harness", Source: "local", Version: "1.0.0"},
		Provider: &provider.Config{Type: provider.TypeOpenAI, Endpoint: "http://127.0.0.1:8080"},
		Sandbox:  &sandbox.Spec{Runtime: "container", Image: "test:latest", Network: "bridge"},
	}
}

func defaultExecutorForTest(t *testing.T, opener research.SessionOpener) *research.ResearchExecutor {
	t.Helper()
	server := NewServerWithOptions(ServerOptions{SessionOpener: opener})
	handler := server.handlers[research.ExecutorResearchV1]
	executor, ok := handler.(*research.ResearchExecutor)
	require.True(t, ok, "default factory must register a *research.ResearchExecutor")
	return executor
}

func marshalRegressionPayload(t *testing.T, researchPlan modulespec.ResearchPlan, workspace string, extra map[string]any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(research.ResearchTaskPayload{
		ResearchPlan: researchPlan,
		WorkspaceDir: workspace,
	})
	require.NoError(t, err)
	var payload map[string]any
	require.NoError(t, json.Unmarshal(raw, &payload))
	maps.Copy(payload, extra)
	encoded, err := json.Marshal(payload)
	require.NoError(t, err)
	return encoded
}

func executeRegressionPayload(t *testing.T, executor *research.ResearchExecutor, payload json.RawMessage) {
	t.Helper()
	stream := &captureEventStream{}
	req := &taskapi.ExecutionRequest{
		Task: &nibexecutorv1.AssignedTask{TaskId: "task-regression", LeaseId: "lease-regression"},
		Spec: model.TaskSpec{TaskID: "task-regression", Executor: research.ExecutorResearchV1, Payload: payload},
	}
	require.NoError(t, executor.Execute(context.Background(), req, taskapi.NewEventEmitter(stream, nil)))
}

func hostToolNames(specs []runtime.HostToolSpec) []string {
	names := make([]string, 0, len(specs))
	for _, spec := range specs {
		names = append(names, spec.Name)
	}
	return names
}

func TestDefaultExecutor_TaskScopedToolDefinitions(t *testing.T) {
	t.Parallel()

	const goToolID = "tool_go_echo_00000000-0000-0000-0000-000000000011"
	const externalToolID = "tool_external_echo_00000000-0000-0000-0000-000000000012"
	researchPlan := regressionPlan()
	researchPlan.Config.CollectionToolIDs = []string{goToolID, externalToolID}
	researchPlan.Config.Policy.ToolIDs = []string{researchspec.StarlarkToolName, goToolID, externalToolID}
	definitions := map[string]plan.ToolSpec{
		goToolID: {
			ID: goToolID, Address: "go_tool.echo", Kind: string(config.AddressKindGo),
			Description: "Echo a query.", Source: regressionGoToolSource,
		},
		externalToolID: {
			ID: externalToolID, Address: "external_tool.echo", Kind: string(config.AddressKindExternal),
			Description: "External echo.", Program: []string{"/bin/echo"},
			InputTypeExpression: "object({ note = string })", OutputTypeExpression: "string",
		},
	}
	payload := marshalRegressionPayload(t, researchPlan, t.TempDir(), map[string]any{
		"tool_definitions": definitions,
	})
	opener := &captureSessionOpener{}
	executor := defaultExecutorForTest(t, opener)

	executeRegressionPayload(t, executor, payload)

	collection := opener.config(research.PhaseCollection)
	collectionTools := hostToolNames(collection.HostTools)
	assert.Contains(t, collectionTools, goToolID)
	assert.Contains(t, collectionTools, externalToolID)
	assert.Contains(t, collection.ToolHandlers, goToolID)
	assert.Contains(t, collection.ToolHandlers, externalToolID)

	researchCfg := opener.config(research.PhaseResearch)
	researchTools := hostToolNames(researchCfg.HostTools)
	assert.Contains(t, researchTools, goToolID)
	assert.NotContains(t, researchTools, externalToolID)
	assert.Contains(t, researchCfg.ToolHandlers, goToolID)
	assert.NotContains(t, researchCfg.ToolHandlers, externalToolID)
}

func TestDefaultExecutor_CollectionOnlyMCPServers(t *testing.T) {
	bearerRef := "R42_TEST_MCP_BEARER"
	stdioRef := "R42_TEST_MCP_KEY"
	t.Setenv(bearerRef, "http-secret-value")
	t.Setenv(stdioRef, "stdio-secret-value")

	researchPlan := regressionPlan()
	researchPlan.MCPServers = []mcp.Config{
		{
			Name: "market-http", Transport: mcp.TransportHTTP, Tools: []string{"quote"}, Timeout: 5 * time.Second,
			HTTP: &mcp.HTTPConfig{URL: "https://mcp.example.test/mcp", BearerTokenRef: &bearerRef},
		},
		{
			Name: "market-stdio", Transport: mcp.TransportStdio, Tools: []string{"history"}, Timeout: 5 * time.Second,
			Stdio: &mcp.StdioConfig{Command: "market-mcp", Args: []string{"--stdio"}, EnvRefs: map[string]string{"API_KEY": stdioRef}},
		},
	}
	payload := marshalRegressionPayload(t, researchPlan, t.TempDir(), nil)
	opener := &captureSessionOpener{}
	executor := defaultExecutorForTest(t, opener)

	executeRegressionPayload(t, executor, payload)

	collection := opener.config(research.PhaseCollection)
	require.Len(t, collection.MCPServers, 2)
	byName := make(map[string]runtime.MCPServerConfig, len(collection.MCPServers))
	for _, server := range collection.MCPServers {
		byName[server.Name] = server
	}
	httpServer := byName["market-http"]
	require.NotNil(t, httpServer.HTTP)
	assert.Equal(t, "Bearer http-secret-value", httpServer.HTTP.Headers["Authorization"])
	stdioServer := byName["market-stdio"]
	require.NotNil(t, stdioServer.Stdio)
	assert.Equal(t, "stdio-secret-value", stdioServer.Stdio.Env["API_KEY"])

	for _, phase := range []string{research.PhaseCollectionQC, research.PhaseResearch, research.PhaseFinalQC} {
		cfg := opener.config(phase)
		assert.Empty(t, cfg.MCPServers, "phase %s must not receive MCP servers", phase)
	}
}

func TestDefaultExecutor_MissingDeclaredToolDefinitionErrors(t *testing.T) {
	t.Parallel()

	const missingID = "tool_go_missing_00000000-0000-0000-0000-000000000013"
	researchPlan := regressionPlan()
	researchPlan.Config.CollectionToolIDs = []string{missingID}
	payload := marshalRegressionPayload(t, researchPlan, t.TempDir(), nil)
	opener := &captureSessionOpener{}
	executor := defaultExecutorForTest(t, opener)

	stream := &captureEventStream{}
	req := &taskapi.ExecutionRequest{
		Task: &nibexecutorv1.AssignedTask{TaskId: "task-missing", LeaseId: "lease-missing"},
		Spec: model.TaskSpec{TaskID: "task-missing", Executor: research.ExecutorResearchV1, Payload: payload},
	}
	err := executor.Execute(context.Background(), req, taskapi.NewEventEmitter(stream, nil))
	require.Error(t, err)
	assert.Contains(t, err.Error(), `declared tool "`+missingID+`" has no definition`)
}

func TestDefaultExecutor_MCPServersPreferTaskSecrets(t *testing.T) {
	bearerRef := "R42_TEST_MCP_TASK_BEARER"
	t.Setenv(bearerRef, "env-secret-value")

	researchPlan := regressionPlan()
	researchPlan.MCPServers = []mcp.Config{{
		Name: "task-secret-http", Transport: mcp.TransportHTTP, Tools: []string{"quote"}, Timeout: 5 * time.Second,
		HTTP: &mcp.HTTPConfig{URL: "https://mcp.example.test/mcp", BearerTokenRef: &bearerRef},
	}}
	payload := marshalRegressionPayload(t, researchPlan, t.TempDir(), map[string]any{
		"secrets": map[string]string{bearerRef: "task-secret-value"},
	})
	opener := &captureSessionOpener{}
	executor := defaultExecutorForTest(t, opener)

	executeRegressionPayload(t, executor, payload)

	collection := opener.config(research.PhaseCollection)
	require.Len(t, collection.MCPServers, 1)
	require.NotNil(t, collection.MCPServers[0].HTTP)
	assert.Equal(t, "Bearer task-secret-value", collection.MCPServers[0].HTTP.Headers["Authorization"])
}

func TestResearchTaskPayload_RoundTripsToolDefinitionsAndSecrets(t *testing.T) {
	t.Parallel()

	goToolID := "tool_go_roundtrip_00000000-0000-0000-0000-000000000014"
	original := research.ResearchTaskPayload{
		ResearchPlan: regressionPlan(),
		WorkspaceDir: t.TempDir(),
		ToolDefinitions: map[string]plan.ToolSpec{
			goToolID: {
				ID: goToolID, Address: "go_tool.roundtrip", Kind: string(config.AddressKindGo),
				Description: "Round trip.", Source: regressionGoToolSource,
			},
		},
		Secrets: map[string]string{"ROUNDTRIP_SECRET": "roundtrip-value"},
	}
	encoded, err := json.Marshal(original)
	require.NoError(t, err)

	var decoded research.ResearchTaskPayload
	require.NoError(t, json.Unmarshal(encoded, &decoded))
	assert.Equal(t, original.ToolDefinitions, decoded.ToolDefinitions)
	assert.Equal(t, original.Secrets, decoded.Secrets)
}
