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
	nibsecrets "github.com/lonegunmanb/sofa/nib/worker/secrets"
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
	return defaultExecutorForTestWithResolver(t, opener, nil)
}

func defaultExecutorForTestWithResolver(t *testing.T, opener research.SessionOpener, resolver nibsecrets.SecretResolver) *research.ResearchExecutor {
	t.Helper()
	server := NewServerWithOptions(ServerOptions{SessionOpener: opener, SecretResolver: resolver})
	handler := server.handlers[research.ExecutorResearchV1]
	executor, ok := handler.(*research.ResearchExecutor)
	require.True(t, ok, "default factory must register a *research.ResearchExecutor")
	return executor
}

func authorizedSecretResolver(values map[string]string, allowedNamespaces ...string) nibsecrets.SecretResolver {
	return nibsecrets.NewHostResolver(nibsecrets.HostResolverOptions{
		LookupEnv: func(key string) (string, bool) {
			value, ok := values[key]
			return value, ok
		},
		Authorizer: nibsecrets.NewNamespacePolicy(nibsecrets.PolicyConfig{AllowedNamespaces: allowedNamespaces}),
	})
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

func regressionTaskSpec(payload json.RawMessage) model.TaskSpec {
	return model.TaskSpec{
		TaskID:   "task-regression",
		Owner:    model.OwnerRef{Namespace: "r42", Kind: "r42.research", ID: "task-regression"},
		Executor: research.ExecutorResearchV1,
		Payload:  payload,
	}
}

func executeRegressionSpec(t *testing.T, executor *research.ResearchExecutor, spec model.TaskSpec) error {
	t.Helper()
	stream := &captureEventStream{}
	req := &taskapi.ExecutionRequest{
		Task: &nibexecutorv1.AssignedTask{TaskId: spec.TaskID, LeaseId: "lease-regression"},
		Spec: spec,
	}
	return executor.Execute(context.Background(), req, taskapi.NewEventEmitter(stream, nil))
}

func executeRegressionPayload(t *testing.T, executor *research.ResearchExecutor, payload json.RawMessage) {
	t.Helper()
	require.NoError(t, executeRegressionSpec(t, executor, regressionTaskSpec(payload)))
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
	t.Setenv(bearerRef, "ambient-http-secret-value")
	t.Setenv(stdioRef, "ambient-stdio-secret-value")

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
	spec := regressionTaskSpec(payload)
	spec.SecretRefs = []model.SecretRef{
		{Name: bearerRef, Source: bearerRef, Scope: model.SecretScopeHarnessEnv},
		{Name: stdioRef, Source: stdioRef, Scope: model.SecretScopeHarnessEnv},
	}
	opener := &captureSessionOpener{}
	executor := defaultExecutorForTestWithResolver(t, opener, authorizedSecretResolver(map[string]string{
		bearerRef: "http-secret-value",
		stdioRef:  "stdio-secret-value",
	}, "r42"))

	require.NoError(t, executeRegressionSpec(t, executor, spec))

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

func TestDefaultExecutor_MCPCredentialsFromAuthorizedSecretRefs(t *testing.T) {
	bearerRef := "R42_TEST_MCP_AUTH_BEARER"
	const secretValue = "synthetic-mcp-secret-019a"
	const ambientValue = "ambient-must-not-be-used-019a"
	t.Setenv(bearerRef, ambientValue)

	researchPlan := regressionPlan()
	researchPlan.MCPServers = []mcp.Config{{
		Name: "authorized-http", Transport: mcp.TransportHTTP, Tools: []string{"quote"}, Timeout: 5 * time.Second,
		HTTP: &mcp.HTTPConfig{URL: "https://mcp.example.test/mcp", BearerTokenRef: &bearerRef},
	}}
	payload := marshalRegressionPayload(t, researchPlan, t.TempDir(), nil)
	spec := regressionTaskSpec(payload)
	spec.SecretRefs = []model.SecretRef{{
		Name: bearerRef, Source: bearerRef, Scope: model.SecretScopeHarnessEnv,
	}}

	specJSON, err := json.Marshal(spec)
	require.NoError(t, err)
	assigned := &nibexecutorv1.AssignedTask{TaskId: spec.TaskID, LeaseId: "lease-secrets", SpecJson: specJSON}
	assert.NotContains(t, string(assigned.SpecJson), secretValue, "plaintext credentials must never cross the assignment wire")
	assert.NotContains(t, string(assigned.SpecJson), ambientValue, "ambient environment values must never cross the assignment wire")
	assert.Contains(t, string(assigned.SpecJson), bearerRef, "logical SecretRef must remain on the assignment wire")

	var decoded model.TaskSpec
	require.NoError(t, json.Unmarshal(assigned.SpecJson, &decoded))
	require.Len(t, decoded.SecretRefs, 1)
	assert.Equal(t, bearerRef, decoded.SecretRefs[0].Name)

	resolver := authorizedSecretResolver(map[string]string{bearerRef: secretValue}, "r42")
	opener := &captureSessionOpener{}
	executor := defaultExecutorForTestWithResolver(t, opener, resolver)
	require.NoError(t, executeRegressionSpec(t, executor, decoded))

	collection := opener.config(research.PhaseCollection)
	require.Len(t, collection.MCPServers, 1)
	require.NotNil(t, collection.MCPServers[0].HTTP)
	assert.Equal(t, "Bearer "+secretValue, collection.MCPServers[0].HTTP.Headers["Authorization"])
	for _, phase := range []string{research.PhaseCollectionQC, research.PhaseResearch, research.PhaseFinalQC} {
		assert.Empty(t, opener.config(phase).MCPServers, "phase %s must not receive MCP servers", phase)
	}

	t.Run("default executor resolves authorized ref from host env", func(t *testing.T) {
		t.Setenv(bearerRef, secretValue)
		defaultOpener := &captureSessionOpener{}
		defaultExecutor := defaultExecutorForTest(t, defaultOpener)
		require.NoError(t, executeRegressionSpec(t, defaultExecutor, decoded))

		collection := defaultOpener.config(research.PhaseCollection)
		require.Len(t, collection.MCPServers, 1)
		require.NotNil(t, collection.MCPServers[0].HTTP)
		assert.Equal(t, "Bearer "+secretValue, collection.MCPServers[0].HTTP.Headers["Authorization"])
		for _, phase := range []string{research.PhaseCollectionQC, research.PhaseResearch, research.PhaseFinalQC} {
			assert.Empty(t, defaultOpener.config(phase).MCPServers, "phase %s must not receive MCP servers", phase)
		}
	})

	t.Run("default executor fails when declared source is missing", func(t *testing.T) {
		const missingRef = "R42_TEST_MCP_MISSING_SOURCE_019A"
		t.Setenv(missingRef, "")
		missingRefPtr := missingRef
		missingPlan := regressionPlan()
		missingPlan.MCPServers = []mcp.Config{{
			Name: "missing-http", Transport: mcp.TransportHTTP, Tools: []string{"quote"}, Timeout: 5 * time.Second,
			HTTP: &mcp.HTTPConfig{URL: "https://mcp.example.test/mcp", BearerTokenRef: &missingRefPtr},
		}}
		missingPayload := marshalRegressionPayload(t, missingPlan, t.TempDir(), nil)
		missingSpec := regressionTaskSpec(missingPayload)
		missingSpec.SecretRefs = []model.SecretRef{{
			Name: missingRef, Source: missingRef, Scope: model.SecretScopeHarnessEnv,
		}}
		missingOpener := &captureSessionOpener{}
		missingExecutor := defaultExecutorForTest(t, missingOpener)
		err := executeRegressionSpec(t, missingExecutor, missingSpec)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "SECRET_SOURCE_EMPTY")
		assert.NotContains(t, err.Error(), secretValue)
		assert.Empty(t, missingOpener.config(research.PhaseCollection).MCPServers)
	})

	t.Run("default executor rejects unauthorized host source", func(t *testing.T) {
		const foreignRef = "FOREIGN_DEFAULT_MCP_BEARER"
		t.Setenv(foreignRef, secretValue)
		foreignRefPtr := foreignRef
		foreignPlan := regressionPlan()
		foreignPlan.MCPServers = []mcp.Config{{
			Name: "foreign-default-http", Transport: mcp.TransportHTTP, Tools: []string{"quote"}, Timeout: 5 * time.Second,
			HTTP: &mcp.HTTPConfig{URL: "https://mcp.example.test/mcp", BearerTokenRef: &foreignRefPtr},
		}}
		foreignPayload := marshalRegressionPayload(t, foreignPlan, t.TempDir(), nil)
		foreignSpec := regressionTaskSpec(foreignPayload)
		foreignSpec.SecretRefs = []model.SecretRef{{
			Name: foreignRef, Source: foreignRef, Scope: model.SecretScopeHarnessEnv,
		}}
		foreignOpener := &captureSessionOpener{}
		foreignExecutor := defaultExecutorForTest(t, foreignOpener)
		err := executeRegressionSpec(t, foreignExecutor, foreignSpec)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "SECRET_OWNER_UNAUTHORIZED")
		assert.NotContains(t, err.Error(), secretValue)
		assert.Empty(t, foreignOpener.config(research.PhaseCollection).MCPServers)
	})

	t.Run("default executor ignores undeclared ambient env", func(t *testing.T) {
		t.Setenv(bearerRef, secretValue)
		undeclaredOpener := &captureSessionOpener{}
		undeclaredExecutor := defaultExecutorForTest(t, undeclaredOpener)
		err := executeRegressionSpec(t, undeclaredExecutor, regressionTaskSpec(payload))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "is not set")
		assert.NotContains(t, err.Error(), secretValue)
		assert.Empty(t, undeclaredOpener.config(research.PhaseCollection).MCPServers)
	})

	t.Run("absent ref fails closed despite ambient env", func(t *testing.T) {
		t.Setenv(bearerRef, secretValue)
		absentOpener := &captureSessionOpener{}
		absentExecutor := defaultExecutorForTestWithResolver(t, absentOpener, authorizedSecretResolver(map[string]string{bearerRef: secretValue}, "r42"))
		err := executeRegressionSpec(t, absentExecutor, regressionTaskSpec(payload))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "is not set")
		assert.NotContains(t, err.Error(), secretValue)
		assert.Empty(t, absentOpener.config(research.PhaseCollection).MCPServers)
	})

	t.Run("unauthorized namespace fails closed despite ambient env", func(t *testing.T) {
		const foreignRef = "FOREIGN_MCP_BEARER"
		t.Setenv(foreignRef, secretValue)
		foreignRefPtr := foreignRef
		foreignPlan := regressionPlan()
		foreignPlan.MCPServers = []mcp.Config{{
			Name: "foreign-http", Transport: mcp.TransportHTTP, Tools: []string{"quote"}, Timeout: 5 * time.Second,
			HTTP: &mcp.HTTPConfig{URL: "https://mcp.example.test/mcp", BearerTokenRef: &foreignRefPtr},
		}}
		foreignPayload := marshalRegressionPayload(t, foreignPlan, t.TempDir(), nil)
		foreignSpec := regressionTaskSpec(foreignPayload)
		foreignSpec.SecretRefs = []model.SecretRef{{
			Name: foreignRef, Source: foreignRef, Scope: model.SecretScopeHarnessEnv,
		}}
		foreignOpener := &captureSessionOpener{}
		foreignExecutor := defaultExecutorForTestWithResolver(t, foreignOpener, authorizedSecretResolver(map[string]string{foreignRef: secretValue}, "r42"))
		err := executeRegressionSpec(t, foreignExecutor, foreignSpec)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "SECRET_OWNER_UNAUTHORIZED")
		assert.NotContains(t, err.Error(), secretValue)
		assert.Empty(t, foreignOpener.config(research.PhaseCollection).MCPServers)
	})

	t.Run("unauthorized owner namespace fails closed despite ambient env", func(t *testing.T) {
		t.Setenv(bearerRef, secretValue)
		foreignSpec := decoded
		foreignSpec.Owner.Namespace = "other"
		foreignOpener := &captureSessionOpener{}
		foreignExecutor := defaultExecutorForTestWithResolver(t, foreignOpener, authorizedSecretResolver(map[string]string{bearerRef: secretValue}, "r42"))
		err := executeRegressionSpec(t, foreignExecutor, foreignSpec)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "SECRET_OWNER_UNAUTHORIZED")
		assert.NotContains(t, err.Error(), secretValue)
		assert.Empty(t, foreignOpener.config(research.PhaseCollection).MCPServers)
	})

	t.Run("non-tool scope fails closed despite ambient env", func(t *testing.T) {
		t.Setenv(bearerRef, secretValue)
		redactOnlySpec := regressionTaskSpec(payload)
		redactOnlySpec.SecretRefs = []model.SecretRef{{
			Name: bearerRef, Source: bearerRef, Scope: model.SecretScopeRedactOnly,
		}}
		redactOnlyOpener := &captureSessionOpener{}
		redactOnlyExecutor := defaultExecutorForTestWithResolver(t, redactOnlyOpener, authorizedSecretResolver(map[string]string{bearerRef: secretValue}, "r42"))
		err := executeRegressionSpec(t, redactOnlyExecutor, redactOnlySpec)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "is not set")
		assert.NotContains(t, err.Error(), secretValue)
		assert.Empty(t, redactOnlyOpener.config(research.PhaseCollection).MCPServers)
	})
}

func TestResearchTaskPayload_RoundTripsToolDefinitionsWithoutSecrets(t *testing.T) {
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
	}
	encoded, err := json.Marshal(original)
	require.NoError(t, err)
	var raw map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(encoded, &raw))
	assert.NotContains(t, raw, "secrets")

	var decoded research.ResearchTaskPayload
	require.NoError(t, json.Unmarshal(encoded, &decoded))
	assert.Equal(t, original.ToolDefinitions, decoded.ToolDefinitions)

	legacy := []byte(`{"workspace_dir":"/tmp","secrets":{"R42_LEGACY_SECRET":"legacy-plaintext-value"}}`)
	require.NoError(t, json.Unmarshal(legacy, &decoded))
	reserialized, err := json.Marshal(decoded)
	require.NoError(t, err)
	assert.NotContains(t, string(reserialized), "legacy-plaintext-value")
	assert.NotContains(t, string(reserialized), `"secrets"`)
}
