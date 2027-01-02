package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/lonegunmanb/r42/internal/artifact"
	"github.com/lonegunmanb/r42/internal/evidence"
	modulespec "github.com/lonegunmanb/r42/internal/module/spec"
	"github.com/lonegunmanb/r42/internal/nibexec/research"
	researchspec "github.com/lonegunmanb/r42/internal/research/spec"
	corespec "github.com/lonegunmanb/r42/internal/spec"
	"github.com/lonegunmanb/sofa/nib/harness/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"
)

func TestCollectionAndQCProjection_PhaseVisibility(t *testing.T) {
	t.Parallel()

	registry, cleanup := NewTaskToolRegistry(nil)
	t.Cleanup(func() { require.NoError(t, cleanup()) })

	plan := modulespec.ResearchPlan{Config: researchspec.Config{
		Starlark:            researchspec.DefaultStarlarkConfig(),
		CollectionBatchSize: 10,
	}}

	collectionSpecs, collectionHandlers, err := registry.ToolsForPhase(context.Background(), research.PhaseCollection, plan, t.TempDir())
	require.NoError(t, err)
	collectionNames := specNames(collectionSpecs)
	for _, want := range []string{
		"r42_set_information_needs", "r42_read_information_needs", "r42_register_artifact",
		"r42_save_artifact", "r42_collection_checkpoint", documentToolName,
		"r42_list_artifacts", "r42_list_artifact_files", "r42_read_artifact", "r42_search_artifact",
		"r42_search_artifacts", "r42_read_artifact_json_schema", "r42_query_artifact_json",
	} {
		assert.Contains(t, collectionNames, want)
		assert.Contains(t, collectionHandlers, want)
	}

	qcSpecs, qcHandlers, err := registry.ToolsForPhase(context.Background(), research.PhaseCollectionQC, plan, t.TempDir())
	require.NoError(t, err)
	qcNames := specNames(qcSpecs)
	for _, want := range []string{
		"r42_list_artifacts", "r42_list_artifact_files", "r42_read_artifact",
		"r42_search_artifact", "r42_search_artifacts", "r42_read_artifact_json_schema",
		"r42_query_artifact_json", "r42_qc_expand_quote", "r42_read_information_needs",
		"r42_collection_qc_verdict",
	} {
		assert.Contains(t, qcNames, want)
		assert.Contains(t, qcHandlers, want)
	}
	for _, forbidden := range []string{"r42_save_artifact", "r42_write_markdown", "r42_patch_markdown", "r42_register_artifact", "shell", "bash"} {
		assert.NotContains(t, qcNames, forbidden)
	}

	finalSpecs, finalHandlers, err := registry.ToolsForPhase(context.Background(), research.PhaseFinalQC, plan, t.TempDir())
	require.NoError(t, err)
	finalNames := specNames(finalSpecs)
	for _, want := range []string{
		"r42_list_artifacts", "r42_read_artifact", "r42_qc_expand_quote", researchspec.StarlarkToolName,
	} {
		assert.Contains(t, finalNames, want)
		assert.Contains(t, finalHandlers, want)
	}
	for _, forbidden := range []string{"r42_save_artifact", "r42_write_markdown", "r42_patch_markdown", "r42_register_artifact", "shell", "bash"} {
		assert.NotContains(t, finalNames, forbidden)
	}
	assert.NotContains(t, finalNames, "r42_submit_final_qc")
}

func TestCollectionAndQCProjection_CollectionProtocol(t *testing.T) {
	t.Parallel()

	registry, cleanup := NewTaskToolRegistry(nil)
	t.Cleanup(func() { require.NoError(t, cleanup()) })
	taskRegistry := mustTaskToolRegistry(t, registry)
	workDir := t.TempDir()
	plan := modulespec.ResearchPlan{Config: researchspec.Config{
		CollectionBatchSize: 10,
		Artifacts: []researchspec.Artifact{{
			Name: "sources", Path: "sources", Type: researchspec.ArtifactTypeDirectory,
		}},
	}}

	_, handlers, err := registry.ToolsForPhase(context.Background(), research.PhaseCollection, plan, workDir)
	require.NoError(t, err)

	// Acquisition is rejected before the plan is frozen.
	acq := WrapCollectionAcquisitionTools(map[string]runtime.ToolHandler{
		"acquire": func(context.Context, runtime.ToolInvocation) (runtime.ToolOutput, error) {
			return runtime.ToolOutput{ResultType: runtime.HostToolResultSuccess, TextResultForLLM: `{"accepted":true}`}, nil
		},
	}, taskRegistry.CollectionContext(workDir))
	out := callTool(t, acq["acquire"], "acquire", map[string]any{})
	assert.Equal(t, runtime.HostToolResultFailure, out.ResultType)

	needs := map[string]any{"information_needs": []any{map[string]any{
		"question":        "What changed?",
		"stop_conditions": []any{map[string]any{"condition": "primary source confirms change"}},
	}}}
	out = callTool(t, handlers["r42_set_information_needs"], "r42_set_information_needs", needs)
	require.Equal(t, runtime.HostToolResultSuccess, out.ResultType, out.TextResultForLLM)
	assert.Contains(t, out.TextResultForLLM, `"accepted":true`)

	out = callTool(t, acq["acquire"], "acquire", map[string]any{})
	require.Equal(t, runtime.HostToolResultSuccess, out.ResultType, out.TextResultForLLM)
	assert.Contains(t, out.TextResultForLLM, `"accepted":true`)

	// Save artifact exclusively and prompt checkpoint once batch is reached.
	var savedID string
	for i := range 10 {
		out = callTool(t, handlers["r42_save_artifact"], "r42_save_artifact", map[string]any{
			"artifact_path": filepath.Join("sources", "evidence-"+string(rune('a'+i))+".md"),
			"content":       "material",
			"source":        "https://example.test/source",
			"description":   "source material",
		})
		require.Equal(t, runtime.HostToolResultSuccess, out.ResultType, out.TextResultForLLM)
		assert.Contains(t, out.TextResultForLLM, `"accepted":true`)
		var resp struct {
			Output struct {
				ArtifactID string `json:"artifact_id"`
				NextAction string `json:"next_action"`
			} `json:"output"`
		}
		require.NoError(t, json.Unmarshal([]byte(out.TextResultForLLM), &resp))
		savedID = resp.Output.ArtifactID
		if i == 9 {
			assert.Equal(t, "r42_collection_checkpoint", resp.Output.NextAction)
		}
	}
	require.NotEmpty(t, savedID)

	// Exclusive create rejects an existing path.
	dup := callTool(t, handlers["r42_save_artifact"], "r42_save_artifact", map[string]any{
		"artifact_path": filepath.Join("sources", "evidence-a.md"),
		"content":       "overwrite",
		"source":        "https://example.test/source",
	})
	assert.Contains(t, dup.TextResultForLLM, "accepted\":false")

	// Acquisition is blocked once batch=10 is pending.
	blocked := callTool(t, acq["acquire"], "acquire", map[string]any{})
	assert.Equal(t, runtime.HostToolResultFailure, blocked.ResultType)

	// Checkpoint persists dispositions for Collection QC.
	out = callTool(t, handlers["r42_collection_checkpoint"], "r42_collection_checkpoint", map[string]any{
		"need_dispositions": []any{map[string]any{
			"information_need_id": "NEED-001", "search_disposition": "continue",
		}},
	})
	require.Equal(t, runtime.HostToolResultSuccess, out.ResultType, out.TextResultForLLM)
	assert.Contains(t, out.TextResultForLLM, `"accepted":true`)

	// Collection QC exposes read_information_needs and the verdict tool.
	_, qcHandlers, err := registry.ToolsForPhase(context.Background(), research.PhaseCollectionQC, plan, workDir)
	require.NoError(t, err)
	require.Contains(t, qcHandlers, "r42_read_information_needs")
	require.Contains(t, qcHandlers, "r42_collection_qc_verdict")
	needsOut := callTool(t, qcHandlers["r42_read_information_needs"], "r42_read_information_needs", map[string]any{})
	assert.Contains(t, needsOut.TextResultForLLM, "NEED-001")

	verdictOut := callTool(t, qcHandlers["r42_collection_qc_verdict"], "r42_collection_qc_verdict", map[string]any{
		"assessments": []any{map[string]any{
			"information_need_id": "NEED-001", "status": "sufficient",
			"unsatisfied_condition_ids": []any{}, "evidence_progress": "material",
		}},
	})
	require.Equal(t, runtime.HostToolResultSuccess, verdictOut.ResultType, verdictOut.TextResultForLLM)
	assert.Contains(t, verdictOut.TextResultForLLM, `"verdict":"sufficient"`)
}

func TestCollectionAndQCProjection_CollectionRoundGateAndHook(t *testing.T) {
	t.Parallel()

	registry, cleanup := NewTaskToolRegistry(nil)
	t.Cleanup(func() { require.NoError(t, cleanup()) })
	taskRegistry := mustTaskToolRegistry(t, registry)
	workDir := t.TempDir()
	plan := modulespec.ResearchPlan{Config: researchspec.Config{
		CollectionBatchSize: 1,
		Artifacts: []researchspec.Artifact{{
			Name: "sources", Path: "sources", Type: researchspec.ArtifactTypeDirectory,
		}},
	}}
	_, handlers, err := registry.ToolsForPhase(context.Background(), research.PhaseCollection, plan, workDir)
	require.NoError(t, err)
	hook := taskRegistry.CollectionPreToolUseHook(workDir)

	readBeforePlan, err := hook(context.Background(), runtime.PreToolUseInput{
		ToolName: "read_file", Category: runtime.ToolCategoryRead,
	})
	require.NoError(t, err)
	assert.True(t, readBeforePlan.Allow)

	acquireBeforePlan, err := hook(context.Background(), runtime.PreToolUseInput{
		ToolName: "web_fetch", Category: runtime.ToolCategoryExec,
	})
	require.NoError(t, err)
	assert.False(t, acquireBeforePlan.Allow)

	needs := map[string]any{"information_needs": []any{map[string]any{
		"question":        "What changed?",
		"stop_conditions": []any{map[string]any{"condition": "source confirms it"}},
	}}}
	setOut := callTool(t, handlers["r42_set_information_needs"], "r42_set_information_needs", needs)
	require.Equal(t, runtime.HostToolResultSuccess, setOut.ResultType, setOut.TextResultForLLM)
	saveOut := callTool(t, handlers["r42_save_artifact"], "r42_save_artifact", map[string]any{
		"artifact_path": "sources/one.md", "content": "material", "source": "source-1",
	})
	require.Equal(t, runtime.HostToolResultSuccess, saveOut.ResultType, saveOut.TextResultForLLM)
	checkpointOut := callTool(t, handlers["r42_collection_checkpoint"], "r42_collection_checkpoint", map[string]any{
		"need_dispositions": []any{map[string]any{
			"information_need_id": "NEED-001", "search_disposition": "continue",
		}},
	})
	require.Equal(t, runtime.HostToolResultSuccess, checkpointOut.ResultType, checkpointOut.TextResultForLLM)

	afterCheckpoint, err := hook(context.Background(), runtime.PreToolUseInput{
		ToolName: "read_file", Category: runtime.ToolCategoryRead,
	})
	require.NoError(t, err)
	assert.False(t, afterCheckpoint.Allow)

	for _, name := range []string{"r42_read_information_needs", "r42_list_artifacts"} {
		out := callTool(t, handlers[name], name, map[string]any{})
		assert.Equal(t, runtime.HostToolResultFailure, out.ResultType, name)
	}
}

func TestCollectionAndQCProjection_Adversarial(t *testing.T) {
	t.Run("Probe1_SiblingArtifactAndRawPathRejected", func(t *testing.T) {
		t.Parallel()

		shared := artifact.NewRegistry()
		taskDir := t.TempDir()
		siblingDir := t.TempDir()
		authorizedPath := filepath.Join(taskDir, "evidence.md")
		siblingPath := filepath.Join(siblingDir, "secret.md")
		require.NoError(t, os.WriteFile(authorizedPath, []byte("line one\ntask evidence\nline three\n"), 0o600))
		require.NoError(t, os.WriteFile(siblingPath, []byte("sibling secret\n"), 0o600))
		authorized, _, err := shared.RegisterEvidence(taskDir, authorizedPath, "https://example.test/task", "task")
		require.NoError(t, err)
		sibling, _, err := shared.RegisterEvidence(siblingDir, siblingPath, "https://example.test/sibling", "sibling")
		require.NoError(t, err)

		registry, cleanup := NewTaskToolRegistry(nil)
		t.Cleanup(func() { require.NoError(t, cleanup()) })
		taskRegistry := mustTaskToolRegistry(t, registry)
		taskRegistry.SetArtifactRegistry(shared)
		taskRegistry.AuthorizeArtifact(authorized.ID)

		_, handlers, err := registry.ToolsForPhase(context.Background(), research.PhaseFinalQC, modulespec.ResearchPlan{}, taskDir)
		require.NoError(t, err)

		out := callTool(t, handlers["r42_read_artifact"], "r42_read_artifact", map[string]any{
			"id": sibling.ID, "max_bytes": 1024,
		})
		assert.Contains(t, out.TextResultForLLM, `"accepted":false`)

		out = callTool(t, handlers["r42_read_artifact"], "r42_read_artifact", map[string]any{
			"id": "../../etc/passwd", "max_bytes": 1024,
		})
		assert.Contains(t, out.TextResultForLLM, `"accepted":false`)

		search := callTool(t, handlers["r42_search_artifact"], "r42_search_artifact", map[string]any{
			"artifact_id": authorized.ID, "pattern": "task evidence",
		})
		require.Equal(t, runtime.HostToolResultSuccess, search.ResultType)
		var searchResp struct {
			Output struct {
				Matches []struct {
					QuoteRef string `json:"quote_ref"`
				} `json:"matches"`
			} `json:"output"`
		}
		require.NoError(t, json.Unmarshal([]byte(search.TextResultForLLM), &searchResp))
		require.NotEmpty(t, searchResp.Output.Matches)
		quoteRef := searchResp.Output.Matches[0].QuoteRef

		// The authorized quote_ref expands successfully.
		out = callTool(t, handlers["r42_qc_expand_quote"], "r42_qc_expand_quote", map[string]any{
			"quote_ref": quoteRef,
		})
		require.Equal(t, runtime.HostToolResultSuccess, out.ResultType)
		assert.Contains(t, out.TextResultForLLM, `"accepted":true`)

		// A quote_ref minted from the shared registry for a sibling task's
		// artifact must be rejected by qc_expand_quote.
		siblingResult, err := evidence.SearchArtifact(shared, sibling.ID, "sibling secret", false, 1, 0)
		require.NoError(t, err)
		require.NotEmpty(t, siblingResult.Matches)
		siblingQuote, err := taskRegistry.QuoteRegistry().CaptureMatchWithContext(shared, sibling.ID, siblingResult.Matches[0], 0, 0)
		require.NoError(t, err)
		out = callTool(t, handlers["r42_qc_expand_quote"], "r42_qc_expand_quote", map[string]any{
			"quote_ref": siblingQuote.Ref,
		})
		assert.Contains(t, out.TextResultForLLM, `"accepted":false`)
		assert.Contains(t, out.TextResultForLLM, "foreign_quote_ref")
	})

	t.Run("Probe2_SymlinkExcludedAndEscapeRejected", func(t *testing.T) {
		t.Parallel()

		shared := artifact.NewRegistry()
		workDir := t.TempDir()
		outside := t.TempDir()
		outsideFile := filepath.Join(outside, "outside.txt")
		require.NoError(t, os.WriteFile(outsideFile, []byte("outside secret"), 0o600))
		evidenceDir := filepath.Join(workDir, "sources")
		require.NoError(t, os.MkdirAll(evidenceDir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(evidenceDir, "ok.md"), []byte("ok"), 0o600))
		require.NoError(t, os.Symlink(outsideFile, filepath.Join(evidenceDir, "escape.md")))

		declared := researchspec.Artifact{Name: "sources", Path: "sources", Type: researchspec.ArtifactTypeDirectory, Description: "collected sources"}
		parent, err := shared.Declare(workDir, declared)
		require.NoError(t, err)

		registry, cleanup := NewTaskToolRegistry(nil)
		t.Cleanup(func() { require.NoError(t, cleanup()) })
		taskRegistry := mustTaskToolRegistry(t, registry)
		taskRegistry.SetArtifactRegistry(shared)
		taskRegistry.AuthorizeArtifact(parent.ID)

		_, handlers, err := registry.ToolsForPhase(context.Background(), research.PhaseFinalQC, modulespec.ResearchPlan{}, workDir)
		require.NoError(t, err)

		listed := callTool(t, handlers["r42_list_artifact_files"], "r42_list_artifact_files", map[string]any{"id": parent.ID})
		require.Equal(t, runtime.HostToolResultSuccess, listed.ResultType, listed.TextResultForLLM)
		assert.Contains(t, listed.TextResultForLLM, "ok.md")
		assert.NotContains(t, listed.TextResultForLLM, "escape.md")

		children, err := shared.ListDirectoryFiles(parent.ID)
		require.NoError(t, err)
		require.Len(t, children, 1)
		assert.Equal(t, "ok.md", children[0].Name)
		out := callTool(t, handlers["r42_read_artifact"], "r42_read_artifact", map[string]any{
			"id": parent.ID, "max_bytes": 128,
		})
		assert.Contains(t, out.TextResultForLLM, `"accepted":false`)
		out = callTool(t, handlers["r42_read_artifact"], "r42_read_artifact", map[string]any{
			"id": filepath.Join(workDir, "sources", "escape.md"), "max_bytes": 128,
		})
		assert.Contains(t, out.TextResultForLLM, `"accepted":false`)
	})

	t.Run("Probe3_UTF8Pagination", func(t *testing.T) {
		t.Parallel()

		shared := artifact.NewRegistry()
		workDir := t.TempDir()
		content := strings.Repeat("é", 200)
		path := filepath.Join(workDir, "utf8.md")
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
		record, _, err := shared.RegisterEvidence(workDir, path, "", "utf8")
		require.NoError(t, err)

		registry, cleanup := NewTaskToolRegistry(nil)
		t.Cleanup(func() { require.NoError(t, cleanup()) })
		taskRegistry := mustTaskToolRegistry(t, registry)
		taskRegistry.SetArtifactRegistry(shared)
		taskRegistry.AuthorizeArtifact(record.ID)

		_, handlers, err := registry.ToolsForPhase(context.Background(), research.PhaseFinalQC, modulespec.ResearchPlan{}, workDir)
		require.NoError(t, err)

		out := callTool(t, handlers["r42_read_artifact"], "r42_read_artifact", map[string]any{
			"id": record.ID, "offset_bytes": 0, "max_bytes": 5,
		})
		require.Equal(t, runtime.HostToolResultSuccess, out.ResultType, out.TextResultForLLM)
		var resp struct {
			Output struct {
				Content   string `json:"content"`
				Truncated bool   `json:"truncated"`
				Next      int    `json:"next_offset_bytes"`
			} `json:"output"`
		}
		require.NoError(t, json.Unmarshal([]byte(out.TextResultForLLM), &resp))
		assert.True(t, resp.Output.Truncated)
		assert.True(t, len(resp.Output.Content) > 0 && len(resp.Output.Content) <= 5)
		assert.Equal(t, 0, len(resp.Output.Content)%2, "must not split a two-byte rune")
		assert.Equal(t, len(resp.Output.Content), resp.Output.Next)
	})

	t.Run("Probe4_ExpandQuoteAndRedaction", func(t *testing.T) {
		t.Parallel()

		const secret = "sk-probe4-secret-value"
		shared := artifact.NewRegistry()
		workDir := t.TempDir()
		path := filepath.Join(workDir, "evidence.md")
		require.NoError(t, os.WriteFile(path, []byte("alpha\nbefore\n"+secret+"\nafter\nomega\n"), 0o600))
		record, _, err := shared.RegisterEvidence(workDir, path, "https://example.test/source", "source")
		require.NoError(t, err)

		registry, cleanup := NewTaskToolRegistry(map[string]string{"SECRET": secret})
		t.Cleanup(func() { require.NoError(t, cleanup()) })
		taskRegistry := mustTaskToolRegistry(t, registry)
		taskRegistry.SetArtifactRegistry(shared)
		taskRegistry.AuthorizeArtifact(record.ID)

		_, handlers, err := registry.ToolsForPhase(context.Background(), research.PhaseFinalQC, modulespec.ResearchPlan{}, workDir)
		require.NoError(t, err)

		search := callTool(t, handlers["r42_search_artifact"], "r42_search_artifact", map[string]any{
			"artifact_id": record.ID, "pattern": secret, "context_lines": 0,
		})
		require.Equal(t, runtime.HostToolResultSuccess, search.ResultType, search.TextResultForLLM)
		assert.NotContains(t, search.TextResultForLLM, secret)
		assert.Contains(t, search.TextResultForLLM, "[redacted]")
		var searchResp struct {
			Output struct {
				Matches []struct {
					QuoteRef string `json:"quote_ref"`
				} `json:"matches"`
			} `json:"output"`
		}
		require.NoError(t, json.Unmarshal([]byte(search.TextResultForLLM), &searchResp))
		require.NotEmpty(t, searchResp.Output.Matches)

		expand := callTool(t, handlers["r42_qc_expand_quote"], "r42_qc_expand_quote", map[string]any{
			"quote_ref": searchResp.Output.Matches[0].QuoteRef,
		})
		require.Equal(t, runtime.HostToolResultSuccess, expand.ResultType, expand.TextResultForLLM)
		assert.Contains(t, expand.TextResultForLLM, `"accepted":true`)
		assert.Contains(t, expand.TextResultForLLM, `"before_lines":1`)
		assert.Contains(t, expand.TextResultForLLM, `"after_lines":1`)
		assert.NotContains(t, expand.TextResultForLLM, secret)
		assert.Contains(t, expand.TextResultForLLM, "[redacted]")
	})
	//nolint:paralleltest // goleak.VerifyNone must observe this subtest without concurrent package tests.
	t.Run("Probe5_ConcurrentReadAndSearch", func(t *testing.T) {
		defer goleak.VerifyNone(t)

		shared := artifact.NewRegistry()
		workDir := t.TempDir()
		for _, name := range []string{"a.md", "b.md"} {
			path := filepath.Join(workDir, name)
			require.NoError(t, os.WriteFile(path, []byte("concurrent evidence "+name), 0o600))
			_, _, err := shared.RegisterEvidence(workDir, path, "https://example.test/"+name, name)
			require.NoError(t, err)
		}
		ids := make([]string, 0, 2)
		for _, record := range shared.RecordsByPurpose(artifact.PurposeEvidence) {
			ids = append(ids, record.ID)
		}
		require.Len(t, ids, 2)

		registry, cleanup := NewTaskToolRegistry(nil)
		t.Cleanup(func() { require.NoError(t, cleanup()) })
		taskRegistry := mustTaskToolRegistry(t, registry)
		taskRegistry.SetArtifactRegistry(shared)
		for _, id := range ids {
			taskRegistry.AuthorizeArtifact(id)
		}
		_, handlers, err := registry.ToolsForPhase(context.Background(), research.PhaseFinalQC, modulespec.ResearchPlan{}, workDir)
		require.NoError(t, err)

		readArgs, err := json.Marshal(map[string]any{"id": ids[0], "max_bytes": 64})
		require.NoError(t, err)
		searchArgs, err := json.Marshal(map[string]any{"pattern": "concurrent"})
		require.NoError(t, err)

		type toolResult struct {
			out runtime.ToolOutput
			err error
		}
		results := make(chan toolResult, 32)
		var wg sync.WaitGroup
		for range 16 {
			wg.Add(2)
			go func() {
				defer wg.Done()
				out, err := handlers["r42_read_artifact"](context.Background(), runtime.ToolInvocation{
					ToolName: "r42_read_artifact", ArgumentsJSON: readArgs,
				})
				results <- toolResult{out: out, err: err}
			}()
			go func() {
				defer wg.Done()
				out, err := handlers["r42_search_artifacts"](context.Background(), runtime.ToolInvocation{
					ToolName: "r42_search_artifacts", ArgumentsJSON: searchArgs,
				})
				results <- toolResult{out: out, err: err}
			}()
		}
		wg.Wait()
		close(results)
		for result := range results {
			require.NoError(t, result.err)
			assert.Equal(t, runtime.HostToolResultSuccess, result.out.ResultType, result.out.TextResultForLLM)
		}
	})
}

func TestCollectionAndQCProjection_FinalQCSubmitterSeam(t *testing.T) {
	t.Parallel()

	registry, cleanup := NewTaskToolRegistry(nil)
	t.Cleanup(func() { require.NoError(t, cleanup()) })
	taskRegistry := mustTaskToolRegistry(t, registry)
	workDir := t.TempDir()
	plan := modulespec.ResearchPlan{Config: researchspec.Config{
		Starlark: researchspec.DefaultStarlarkConfig(),
		QC:       &researchspec.QCConfig{},
	}}
	// Without a submitter the tool stays hidden.
	_, handlers, err := registry.ToolsForPhase(context.Background(), research.PhaseFinalQC, plan, workDir)
	require.NoError(t, err)
	assert.NotContains(t, handlers, "r42_submit_final_qc")

	taskRegistry.SetQCLedgerSubmitter(QCLedgerSubmitterFunc(func(context.Context, []byte) (bool, []byte, corespec.ToolResponse[json.RawMessage]) {
		return true, []byte(`{"verdict":"pass","findings":[],"summary":"ok"}`), corespec.ToolResponse[json.RawMessage]{Accepted: true}
	}))
	_, handlers, err = registry.ToolsForPhase(context.Background(), research.PhaseFinalQC, plan, workDir)
	require.NoError(t, err)
	require.Contains(t, handlers, "r42_submit_final_qc")
	out := callTool(t, handlers["r42_submit_final_qc"], "r42_submit_final_qc", map[string]any{"verdict": "pass", "summary": "ok"})
	assert.Equal(t, runtime.HostToolResultSuccess, out.ResultType)
	assert.Contains(t, out.TextResultForLLM, `"verdict":"pass"`)

	taskRegistry.SetQCLedgerSubmitter(QCLedgerSubmitterFunc(func(context.Context, []byte) (bool, []byte, corespec.ToolResponse[json.RawMessage]) {
		return false, nil, corespec.ToolResponse[json.RawMessage]{Issues: []corespec.Issue{{Code: "invalid_ledger", Message: "bad"}}}
	}))
	_, handlers, err = registry.ToolsForPhase(context.Background(), research.PhaseFinalQC, plan, workDir)
	require.NoError(t, err)
	rejected := callTool(t, handlers["r42_submit_final_qc"], "r42_submit_final_qc", map[string]any{"verdict": "pass", "summary": ""})
	assert.Equal(t, runtime.HostToolResultFailure, rejected.ResultType)
	assert.Contains(t, rejected.TextResultForLLM, `"accepted":false`)
	assert.Contains(t, rejected.TextResultForLLM, "invalid_ledger")
}

func specNames(specs []runtime.HostToolSpec) []string {
	names := make([]string, len(specs))
	for i, spec := range specs {
		names[i] = spec.Name
	}
	return names
}

func callTool(t *testing.T, handler runtime.ToolHandler, name string, args map[string]any) runtime.ToolOutput {
	t.Helper()
	encoded, err := json.Marshal(args)
	require.NoError(t, err)
	out, err := handler(context.Background(), runtime.ToolInvocation{ToolName: name, ArgumentsJSON: encoded})
	require.NoError(t, err)
	return out
}

func mustTaskToolRegistry(t *testing.T, registry research.PhaseToolRegistry) *TaskToolRegistry {
	t.Helper()
	taskRegistry, ok := registry.(*TaskToolRegistry)
	require.True(t, ok)
	return taskRegistry
}
