package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/itchyny/gojq"
	artifactpkg "github.com/lonegunmanb/r42/internal/artifact"
	"github.com/lonegunmanb/r42/internal/evidence"
	researchspec "github.com/lonegunmanb/r42/internal/research/spec"
	corespec "github.com/lonegunmanb/r42/internal/spec"
	"github.com/lonegunmanb/sofa/nib/harness/runtime"
)

const (
	toolListArtifacts          = "r42_list_artifacts"
	toolListArtifactFiles      = "r42_list_artifact_files"
	toolReadArtifact           = "r42_read_artifact"
	toolSearchArtifact         = "r42_search_artifact"
	toolSearchArtifacts        = "r42_search_artifacts"
	toolReadArtifactJSONSchema = "r42_read_artifact_json_schema"
	toolQueryArtifactJSON      = "r42_query_artifact_json"
	toolQCExpandQuote          = "r42_qc_expand_quote"
	toolSubmitFinalQC          = "r42_submit_final_qc"
	maxJSONArtifactBytes       = 4 * 1024 * 1024
	maxArtifactSearchMatches   = 100
	maxArtifactSearchContext   = 20
	defaultArtifactSearchMatch = 10
	defaultArtifactSearchCtx   = 3
)

// AuthorizedArtifactSet is the task-scoped whitelist of opaque artifact IDs.
// The run-scoped artifact.Registry may contain sibling task artifacts, so every
// projection tool must check this set before looking up an ID.
type AuthorizedArtifactSet struct {
	mu  sync.RWMutex
	ids map[string]struct{}
}

// NewAuthorizedArtifactSet creates an empty or pre-populated task whitelist.
func NewAuthorizedArtifactSet(ids ...string) *AuthorizedArtifactSet {
	set := &AuthorizedArtifactSet{ids: make(map[string]struct{}, len(ids))}
	set.AddAll(ids)
	return set
}

// Add authorizes one opaque artifact ID.
func (s *AuthorizedArtifactSet) Add(id string) {
	if s == nil {
		return
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return
	}
	s.mu.Lock()
	if s.ids == nil {
		s.ids = make(map[string]struct{})
	}
	s.ids[id] = struct{}{}
	s.mu.Unlock()
}

// AddAll authorizes a batch of opaque artifact IDs.
func (s *AuthorizedArtifactSet) AddAll(ids []string) {
	if s == nil {
		return
	}
	for _, id := range ids {
		s.Add(id)
	}
}

// Contains reports whether id is authorized for the current task.
func (s *AuthorizedArtifactSet) Contains(id string) bool {
	if s == nil {
		return false
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return false
	}
	s.mu.RLock()
	_, ok := s.ids[id]
	s.mu.RUnlock()
	return ok
}

// IDs returns a deterministic snapshot of authorized artifact IDs.
func (s *AuthorizedArtifactSet) IDs() []string {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	ids := make([]string, 0, len(s.ids))
	for id := range s.ids {
		ids = append(ids, id)
	}
	s.mu.RUnlock()
	slices.Sort(ids)
	return ids
}

// Len returns the number of authorized artifact IDs.
func (s *AuthorizedArtifactSet) Len() int {
	if s == nil {
		return 0
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.ids)
}

// QCLedgerSubmitter is the extension seam supplied by slice 020. The tools
// package deliberately knows nothing about QCLedger parsing or validation.
type QCLedgerSubmitter interface {
	SubmitFinalQC(ctx context.Context, rawJSON []byte) (accepted bool, canonicalJSON []byte, resp corespec.ToolResponse[json.RawMessage])
}

// QCLedgerSubmitterFunc adapts a function to QCLedgerSubmitter.
type QCLedgerSubmitterFunc func(ctx context.Context, rawJSON []byte) (accepted bool, canonicalJSON []byte, resp corespec.ToolResponse[json.RawMessage])

// SubmitFinalQC implements QCLedgerSubmitter.
func (f QCLedgerSubmitterFunc) SubmitFinalQC(ctx context.Context, rawJSON []byte) (bool, []byte, corespec.ToolResponse[json.RawMessage]) {
	return f(ctx, rawJSON)
}

func (p *protocolProvider) projectionToolSet() ([]runtime.HostToolSpec, map[string]runtime.ToolHandler, error) {
	specs := make([]runtime.HostToolSpec, 0, 8)
	handlers := make(map[string]runtime.ToolHandler, 8)
	add := func(name, description string, schema map[string]any, handler runtime.ToolHandler) error {
		encoded, err := json.Marshal(schema)
		if err != nil {
			return err
		}
		specs = append(specs, runtime.HostToolSpec{
			Name: name, Description: description, ParametersJSONSchema: encoded,
		})
		handlers[name] = handler
		return nil
	}

	if err := add(toolListArtifacts,
		"List run-scoped artifacts authorized for the current research block or dynamic task by ID",
		toolObjectSchema(map[string]any{}, nil),
		p.listArtifactsHandler(),
	); err != nil {
		return nil, nil, err
	}
	if err := add(toolListArtifactFiles,
		"List regular files inside an authorized directory artifact by ID. Use each returned child artifact ID with r42_read_artifact; paths are never accepted.",
		toolObjectSchema(map[string]any{
			"id": map[string]any{"type": "string", "description": "Authorized run-scoped directory artifact ID"},
		}, []string{"id"}),
		p.listArtifactFilesHandler(),
	); err != nil {
		return nil, nil, err
	}
	if err := add(toolReadArtifact,
		"Read a bounded page from an authorized run-scoped artifact by ID. Evidence artifacts include their source. Use offset_bytes=0 for the first page, then continue with next_offset_bytes while truncated is true. If the artifact ID is uncertain, call r42_list_artifacts to list valid IDs for the current block or dynamic task.",
		toolObjectSchema(map[string]any{
			"id":           map[string]any{"type": "string", "description": "Authorized run-scoped artifact ID"},
			"offset_bytes": map[string]any{"type": "integer", "minimum": 0, "default": 0},
			"max_bytes":    map[string]any{"type": "integer", "minimum": 1},
		}, []string{"id", "max_bytes"}),
		p.readArtifactHandler(),
	); err != nil {
		return nil, nil, err
	}
	if err := add(toolSearchArtifact,
		"Search an authorized evidence artifact by ID using a Go RE2 regular expression. Each match returns a trusted quote_ref that can be submitted directly or expanded with r42_capture_quote; do not copy matched text into terminal tools.",
		toolObjectSchema(map[string]any{
			"artifact_id":    map[string]any{"type": "string", "description": "Authorized evidence artifact ID; filesystem paths are not accepted"},
			"pattern":        map[string]any{"type": "string", "description": "Go RE2 regular expression applied after Unicode whitespace normalization"},
			"case_sensitive": map[string]any{"type": "boolean", "default": false},
			"max_matches":    map[string]any{"type": "integer", "minimum": 1, "maximum": maxArtifactSearchMatches, "default": defaultArtifactSearchMatch},
			"context_lines":  map[string]any{"type": "integer", "minimum": 0, "maximum": maxArtifactSearchContext, "default": defaultArtifactSearchCtx},
		}, []string{"artifact_id", "pattern"}),
		p.searchArtifactHandler(),
	); err != nil {
		return nil, nil, err
	}
	if err := add(toolSearchArtifacts,
		"Search all authorized readable artifacts for the current research block or dynamic task, including imported artifacts and files within authorized directory artifacts. Use a Go RE2 regular expression; every match includes its artifact_id for r42_read_artifact. Search uses Unicode-whitespace-normalized text and returns bounded context.",
		toolObjectSchema(map[string]any{
			"pattern":        map[string]any{"type": "string", "description": "Go RE2 regular expression applied after Unicode whitespace normalization"},
			"case_sensitive": map[string]any{"type": "boolean", "default": false},
			"max_matches":    map[string]any{"type": "integer", "minimum": 1, "maximum": maxArtifactSearchMatches, "default": defaultArtifactSearchMatch},
			"context_lines":  map[string]any{"type": "integer", "minimum": 0, "maximum": maxArtifactSearchContext, "default": defaultArtifactSearchCtx},
		}, []string{"pattern"}),
		p.searchArtifactsHandler(),
	); err != nil {
		return nil, nil, err
	}
	if err := add(toolReadArtifactJSONSchema,
		"Read the inferred JSON shape of an authorized artifact. The artifact must contain one complete JSON document.",
		toolObjectSchema(map[string]any{
			"id": map[string]any{"type": "string", "description": "Authorized run-scoped artifact ID"},
		}, []string{"id"}),
		p.readArtifactJSONSchemaHandler(),
	); err != nil {
		return nil, nil, err
	}
	if err := add(toolQueryArtifactJSON,
		"Run a read-only jq query against an authorized JSON artifact. The query must be jq syntax such as .claims[0].id or .claims[].",
		toolObjectSchema(map[string]any{
			"id":    map[string]any{"type": "string", "description": "Authorized run-scoped artifact ID"},
			"query": map[string]any{"type": "string", "description": "jq query expression"},
		}, []string{"id", "query"}),
		p.queryArtifactJSONHandler(),
	); err != nil {
		return nil, nil, err
	}
	return specs, handlers, nil
}

func (p *protocolProvider) qcExpandQuoteTool() (runtime.HostToolSpec, runtime.ToolHandler, error) {
	schema, err := json.Marshal(toolObjectSchema(map[string]any{
		"quote_ref": map[string]any{"type": "string", "description": "Trusted quote_ref from the candidate or an artifact search result"},
	}, []string{"quote_ref"}))
	if err != nil {
		return runtime.HostToolSpec{}, nil, err
	}
	spec := runtime.HostToolSpec{
		Name:                 toolQCExpandQuote,
		Description:          "Expand one trusted quote_ref by exactly one line before and after it for semantic QC review. Returns a new submit-ready quote_ref; this tool is read-only and does not modify the candidate artifact.",
		ParametersJSONSchema: schema,
	}
	return spec, p.qcExpandQuoteHandler(), nil
}

func (p *protocolProvider) submitFinalQCTool(submitter QCLedgerSubmitter) (runtime.HostToolSpec, runtime.ToolHandler, error) {
	schema, err := json.Marshal(toolObjectSchema(map[string]any{
		"verdict": map[string]any{"type": "string", "enum": []string{"pass", "revise"}},
		"findings": map[string]any{"type": "array", "items": toolObjectSchema(map[string]any{
			"id":             map[string]any{"type": "string"},
			"severity":       map[string]any{"type": "string", "enum": []string{"blocker", "nit", "suggestion"}},
			"category":       map[string]any{"type": "string"},
			"evidence_ref":   map[string]any{"type": "string"},
			"trigger":        map[string]any{"type": "string"},
			"summary":        map[string]any{"type": "string"},
			"recommendation": map[string]any{"type": "string"},
		}, []string{"id", "severity", "category", "evidence_ref", "trigger", "summary", "recommendation"})},
		"summary": map[string]any{"type": "string"},
	}, []string{"verdict", "findings", "summary"}))
	if err != nil {
		return runtime.HostToolSpec{}, nil, err
	}
	spec := runtime.HostToolSpec{
		Name:                 toolSubmitFinalQC,
		Description:          "Submit the final QC ledger exactly once. Use verdict=pass with no blocker findings or verdict=revise with at least one blocker finding. Every blocker must include a non-empty trigger.",
		ParametersJSONSchema: schema,
	}
	handler := func(ctx context.Context, call runtime.ToolInvocation) (runtime.ToolOutput, error) {
		if submitter == nil {
			return toolOutputFailure("final QC ledger submitter is not configured"), nil
		}
		if ctx == nil {
			ctx = context.Background()
		}
		raw := bytes.TrimSpace(call.ArgumentsJSON)
		if len(raw) == 0 {
			raw = []byte("{}")
		}
		accepted, canonical, resp := submitter.SubmitFinalQC(ctx, raw)
		if !accepted {
			encoded, err := json.Marshal(resp)
			if err != nil {
				return toolOutputFailure(err.Error()), nil
			}
			message := firstIssueMessage(resp.Issues)
			if message == "" {
				message = "final QC ledger was rejected"
			}
			return runtime.ToolOutput{
				ResultType:       runtime.HostToolResultFailure,
				TextResultForLLM: string(encoded),
				HandlerError:     message,
			}, nil
		}
		if len(canonical) == 0 {
			canonical = raw
		}
		return runtime.ToolOutput{
			ResultType:       runtime.HostToolResultSuccess,
			TextResultForLLM: string(canonical),
		}, nil
	}
	return spec, handler, nil
}

func (p *protocolProvider) listArtifactsHandler() runtime.ToolHandler {
	return func(ctx context.Context, call runtime.ToolInvocation) (runtime.ToolOutput, error) {
		_ = ctx
		_ = call
		registry := p.registry()
		records, err := registry.Records(p.authorized.IDs())
		if err != nil {
			return encodeToolRejection[[]artifactpkg.Record]("artifact_list_failed", err.Error()), nil
		}
		return encodeToolResponse(corespec.ToolResponse[[]artifactpkg.Record]{Accepted: true, Output: &records}), nil
	}
}

func (p *protocolProvider) listArtifactFilesHandler() runtime.ToolHandler {
	return func(ctx context.Context, call runtime.ToolInvocation) (runtime.ToolOutput, error) {
		_ = ctx
		var args struct {
			ID string `json:"id"`
		}
		if err := decodeToolArguments(call.ArgumentsJSON, &args); err != nil {
			return encodeToolRejection[[]artifactpkg.Record]("invalid_arguments", err.Error()), nil
		}
		if !p.authorized.Contains(args.ID) {
			return encodeToolRejection[[]artifactpkg.Record]("unknown_artifact", fmt.Sprintf("unknown artifact %q", args.ID)), nil
		}
		files, err := p.registry().ListDirectoryFiles(args.ID)
		if err != nil {
			return encodeToolRejection[[]artifactpkg.Record]("artifact_directory_read_failed", err.Error()), nil
		}
		for _, file := range files {
			p.authorized.Add(file.ID)
		}
		return encodeToolResponse(corespec.ToolResponse[[]artifactpkg.Record]{Accepted: true, Output: &files}), nil
	}
}

func (p *protocolProvider) readArtifactHandler() runtime.ToolHandler {
	type readOutput struct {
		artifactpkg.Page
		Source string `json:"source,omitempty"`
	}
	return func(ctx context.Context, call runtime.ToolInvocation) (runtime.ToolOutput, error) {
		_ = ctx
		var args struct {
			ID          string `json:"id"`
			OffsetBytes int    `json:"offset_bytes"`
			MaxBytes    int    `json:"max_bytes"`
		}
		if err := decodeToolArguments(call.ArgumentsJSON, &args); err != nil {
			return encodeToolRejection[readOutput]("invalid_arguments", err.Error()), nil
		}
		if !p.authorized.Contains(args.ID) {
			return encodeToolRejection[readOutput]("unknown_artifact", fmt.Sprintf("unknown artifact %q", args.ID)), nil
		}
		if args.MaxBytes <= 0 {
			return encodeToolRejection[readOutput]("invalid_arguments", "max_bytes must be positive"), nil
		}
		registry := p.registry()
		record, err := registry.Record(args.ID)
		if err != nil {
			return encodeToolRejection[readOutput]("artifact_read_failed", err.Error()), nil
		}
		page, err := registry.ReadPage(args.ID, args.OffsetBytes, args.MaxBytes)
		if err != nil {
			return encodeToolRejection[readOutput]("artifact_read_failed", err.Error()), nil
		}
		output := readOutput{Page: page, Source: record.Source}
		return encodeToolResponse(corespec.ToolResponse[readOutput]{Accepted: true, Output: &output}), nil
	}
}

type artifactSearchArguments struct {
	ArtifactID    string `json:"artifact_id"`
	Pattern       string `json:"pattern"`
	CaseSensitive bool   `json:"case_sensitive"`
	MaxMatches    *int   `json:"max_matches"`
	ContextLines  *int   `json:"context_lines"`
}

func normalizeSearchArguments(args artifactSearchArguments) (int, int, error) {
	maxMatches := defaultArtifactSearchMatch
	if args.MaxMatches != nil {
		maxMatches = *args.MaxMatches
	}
	if maxMatches < 1 || maxMatches > maxArtifactSearchMatches {
		return 0, 0, fmt.Errorf("max_matches must be between 1 and %d", maxArtifactSearchMatches)
	}
	contextLines := defaultArtifactSearchCtx
	if args.ContextLines != nil {
		contextLines = *args.ContextLines
	}
	if contextLines < 0 || contextLines > maxArtifactSearchContext {
		return 0, 0, fmt.Errorf("context_lines must be between 0 and %d", maxArtifactSearchContext)
	}
	return maxMatches, contextLines, nil
}

func (p *protocolProvider) searchArtifactHandler() runtime.ToolHandler {
	return func(ctx context.Context, call runtime.ToolInvocation) (runtime.ToolOutput, error) {
		_ = ctx
		var args artifactSearchArguments
		if err := decodeToolArguments(call.ArgumentsJSON, &args); err != nil {
			return encodeToolRejection[evidence.ArtifactSearchResult]("invalid_arguments", err.Error()), nil
		}
		if !p.authorized.Contains(args.ArtifactID) {
			return encodeToolRejection[evidence.ArtifactSearchResult]("unknown_artifact", fmt.Sprintf("unknown artifact %q", args.ArtifactID)), nil
		}
		maxMatches, contextLines, err := normalizeSearchArguments(args)
		if err != nil {
			return encodeToolRejection[evidence.ArtifactSearchResult]("invalid_arguments", err.Error()), nil
		}
		registry := p.registry()
		result, err := evidence.SearchArtifact(registry, args.ArtifactID, args.Pattern, args.CaseSensitive, maxMatches, contextLines)
		if err != nil {
			return encodeToolRejection[evidence.ArtifactSearchResult]("artifact_search_failed", err.Error()), nil
		}
		for index := range result.Matches {
			captured, captureErr := p.quotes.CaptureMatchWithContext(
				registry, args.ArtifactID, result.Matches[index], contextLines, contextLines,
			)
			if captureErr != nil {
				return encodeToolRejection[evidence.ArtifactSearchResult]("artifact_search_failed", captureErr.Error()), nil
			}
			result.Matches[index].QuoteRef = captured.Ref
			result.Matches[index].SubmitReady = captured.SubmitReady
		}
		return encodeToolResponse(corespec.ToolResponse[evidence.ArtifactSearchResult]{Accepted: true, Output: &result}), nil
	}
}

type artifactSearchAllMatch struct {
	ArtifactID   string `json:"artifact_id"`
	ArtifactName string `json:"artifact_name,omitempty"`
	evidence.ArtifactSearchMatch
}

type artifactSearchAllResult struct {
	Matches             []artifactSearchAllMatch `json:"matches"`
	SearchedArtifactIDs []string                 `json:"searched_artifact_ids"`
	Truncated           bool                     `json:"truncated"`
}

func (p *protocolProvider) searchArtifactsHandler() runtime.ToolHandler {
	return func(ctx context.Context, call runtime.ToolInvocation) (runtime.ToolOutput, error) {
		_ = ctx
		var args artifactSearchArguments
		if err := decodeToolArguments(call.ArgumentsJSON, &args); err != nil {
			return encodeToolRejection[artifactSearchAllResult]("invalid_arguments", err.Error()), nil
		}
		maxMatches, contextLines, err := normalizeSearchArguments(args)
		if err != nil {
			return encodeToolRejection[artifactSearchAllResult]("invalid_arguments", err.Error()), nil
		}
		registry := p.registry()
		records, err := registry.Records(p.authorized.IDs())
		if err != nil {
			return encodeToolRejection[artifactSearchAllResult]("artifact_search_failed", err.Error()), nil
		}
		searchable := make([]artifactpkg.Record, 0, len(records))
		seen := make(map[string]struct{}, len(records))
		for _, record := range records {
			if _, exists := seen[record.ID]; exists {
				continue
			}
			seen[record.ID] = struct{}{}
			searchable = append(searchable, record)
		}
		for index := 0; index < len(searchable); index++ {
			record := searchable[index]
			if record.Type != researchspec.ArtifactTypeDirectory {
				continue
			}
			files, listErr := registry.ListDirectoryFiles(record.ID)
			if listErr != nil {
				if errors.Is(listErr, os.ErrNotExist) {
					continue
				}
				return encodeToolRejection[artifactSearchAllResult]("artifact_search_failed", listErr.Error()), nil
			}
			for _, file := range files {
				p.authorized.Add(file.ID)
				if _, exists := seen[file.ID]; exists {
					continue
				}
				seen[file.ID] = struct{}{}
				searchable = append(searchable, file)
			}
		}
		sort.Slice(searchable, func(i, j int) bool { return searchable[i].ID < searchable[j].ID })
		result := artifactSearchAllResult{Matches: make([]artifactSearchAllMatch, 0)}
		for _, record := range searchable {
			if record.Type != researchspec.ArtifactTypeFile {
				continue
			}
			remaining := maxMatches - len(result.Matches)
			if remaining <= 0 {
				result.Truncated = true
				break
			}
			matches, searchErr := evidence.SearchArtifact(registry, record.ID, args.Pattern, args.CaseSensitive, remaining, contextLines)
			if searchErr != nil {
				if errors.Is(searchErr, os.ErrNotExist) {
					continue
				}
				return encodeToolRejection[artifactSearchAllResult]("artifact_search_failed", searchErr.Error()), nil
			}
			result.SearchedArtifactIDs = append(result.SearchedArtifactIDs, record.ID)
			for index := range matches.Matches {
				captured, captureErr := p.quotes.CaptureMatchWithContext(
					registry, record.ID, matches.Matches[index], contextLines, contextLines,
				)
				if captureErr != nil {
					return encodeToolRejection[artifactSearchAllResult]("artifact_search_failed", captureErr.Error()), nil
				}
				match := matches.Matches[index]
				match.QuoteRef = captured.Ref
				match.SubmitReady = captured.SubmitReady
				result.Matches = append(result.Matches, artifactSearchAllMatch{
					ArtifactID: record.ID, ArtifactName: record.Name, ArtifactSearchMatch: match,
				})
			}
			if matches.Truncated {
				result.Truncated = true
				break
			}
		}
		return encodeToolResponse(corespec.ToolResponse[artifactSearchAllResult]{Accepted: true, Output: &result}), nil
	}
}

func (p *protocolProvider) readArtifactJSONSchemaHandler() runtime.ToolHandler {
	return func(ctx context.Context, call runtime.ToolInvocation) (runtime.ToolOutput, error) {
		_ = ctx
		var args struct {
			ID string `json:"id"`
		}
		if err := decodeToolArguments(call.ArgumentsJSON, &args); err != nil {
			return encodeToolRejection[map[string]any]("invalid_arguments", err.Error()), nil
		}
		value, err := p.readAuthorizedJSONArtifact(args.ID)
		if err != nil {
			return encodeToolRejection[map[string]any]("artifact_json_read_failed", err.Error()), nil
		}
		schema := inferToolJSONSchema(value)
		return encodeToolResponse(corespec.ToolResponse[map[string]any]{Accepted: true, Output: &schema}), nil
	}
}

func (p *protocolProvider) queryArtifactJSONHandler() runtime.ToolHandler {
	return func(ctx context.Context, call runtime.ToolInvocation) (runtime.ToolOutput, error) {
		_ = ctx
		var args struct {
			ID    string `json:"id"`
			Query string `json:"query"`
		}
		if err := decodeToolArguments(call.ArgumentsJSON, &args); err != nil {
			return encodeToolRejection[map[string]any]("invalid_arguments", err.Error()), nil
		}
		value, err := p.readAuthorizedJSONArtifact(args.ID)
		if err != nil {
			return encodeToolRejection[map[string]any]("artifact_json_read_failed", err.Error()), nil
		}
		query, err := gojq.Parse(args.Query)
		if err != nil {
			return encodeToolRejection[map[string]any]("invalid_jq", err.Error()), nil
		}
		iterator := query.Run(value)
		results := make([]any, 0)
		for {
			item, ok := iterator.Next()
			if !ok {
				break
			}
			if queryErr, ok := item.(error); ok {
				return encodeToolRejection[map[string]any]("jq_failed", queryErr.Error()), nil
			}
			results = append(results, item)
		}
		output := map[string]any{"results": results, "count": len(results)}
		return encodeToolResponse(corespec.ToolResponse[map[string]any]{Accepted: true, Output: &output}), nil
	}
}

func (p *protocolProvider) readAuthorizedJSONArtifact(id string) (any, error) {
	if !p.authorized.Contains(id) {
		return nil, fmt.Errorf("unknown artifact %q", id)
	}
	page, err := p.registry().ReadPage(id, 0, maxJSONArtifactBytes)
	if err != nil {
		return nil, err
	}
	if page.Truncated {
		return nil, fmt.Errorf("JSON artifact %q exceeds %d bytes", id, maxJSONArtifactBytes)
	}
	decoder := json.NewDecoder(strings.NewReader(page.Content))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, fmt.Errorf("decode JSON artifact %q: %w", id, err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return nil, fmt.Errorf("decode JSON artifact %q: expected one complete JSON document", id)
		}
		return nil, fmt.Errorf("decode JSON artifact %q: %w", id, err)
	}
	return value, nil
}

type qcQuoteExpansion struct {
	BaseQuoteRef string `json:"base_quote_ref"`
	evidence.QuoteRecord
	BeforeLines int `json:"before_lines"`
	AfterLines  int `json:"after_lines"`
}

func (p *protocolProvider) qcExpandQuoteHandler() runtime.ToolHandler {
	return func(ctx context.Context, call runtime.ToolInvocation) (runtime.ToolOutput, error) {
		_ = ctx
		var args struct {
			QuoteRef string `json:"quote_ref"`
		}
		if err := decodeToolArguments(call.ArgumentsJSON, &args); err != nil {
			return encodeToolRejection[qcQuoteExpansion]("invalid_arguments", err.Error()), nil
		}
		base, ok := p.quotes.Resolve(args.QuoteRef)
		if !ok {
			return encodeToolRejection[qcQuoteExpansion]("unknown_quote_ref", fmt.Sprintf("unknown quote_ref %q", args.QuoteRef)), nil
		}
		if !p.authorized.Contains(base.ArtifactID) {
			return encodeToolRejection[qcQuoteExpansion]("foreign_quote_ref", "quote_ref is not authorized for this QC task"), nil
		}
		expanded, err := p.quotes.Expand(p.registry(), base.Ref, 1, 1)
		if err != nil {
			return encodeToolRejection[qcQuoteExpansion]("quote_capture_failed", err.Error()), nil
		}
		output := qcQuoteExpansion{
			BaseQuoteRef: base.Ref,
			QuoteRecord:  expanded,
			BeforeLines:  1,
			AfterLines:   1,
		}
		return encodeToolResponse(corespec.ToolResponse[qcQuoteExpansion]{Accepted: true, Output: &output}), nil
	}
}

func inferToolJSONSchema(value any) map[string]any {
	switch value := value.(type) {
	case nil:
		return map[string]any{"type": "null"}
	case map[string]any:
		properties := make(map[string]any, len(value))
		for key, item := range value {
			properties[key] = inferToolJSONSchema(item)
		}
		return map[string]any{"type": "object", "properties": properties}
	case []any:
		result := map[string]any{"type": "array"}
		if len(value) > 0 {
			result["items"] = inferToolJSONSchema(value[0])
		}
		return result
	case string:
		return map[string]any{"type": "string"}
	case bool:
		return map[string]any{"type": "boolean"}
	case json.Number:
		if strings.ContainsAny(string(value), ".eE") {
			return map[string]any{"type": "number"}
		}
		return map[string]any{"type": "integer"}
	default:
		return map[string]any{"type": "number"}
	}
}

func toolObjectSchema(properties map[string]any, required []string) map[string]any {
	if properties == nil {
		properties = map[string]any{}
	}
	schema := map[string]any{
		"type":                 "object",
		"properties":           properties,
		"additionalProperties": false,
	}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

func decodeToolArguments(raw []byte, target any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		trimmed = []byte("{}")
	}
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("tool arguments must be a JSON object")
	}
	if err := json.Unmarshal(trimmed, target); err != nil {
		return fmt.Errorf("decode tool arguments: %w", err)
	}
	return nil
}

func encodeToolResponse[T any](resp corespec.ToolResponse[T]) runtime.ToolOutput {
	encoded, err := json.Marshal(resp)
	if err != nil {
		return runtime.ToolOutput{
			ResultType:   runtime.HostToolResultFailure,
			HandlerError: err.Error(),
		}
	}
	return runtime.ToolOutput{
		ResultType:       runtime.HostToolResultSuccess,
		TextResultForLLM: string(encoded),
	}
}

func encodeToolRejection[T any](code, message string) runtime.ToolOutput {
	return encodeToolResponse(corespec.ToolResponse[T]{
		Issues: []corespec.Issue{{Code: code, Message: message}},
	})
}

func encodeTerminalResponse[T any](resp corespec.ToolResponse[T]) runtime.ToolOutput {
	out := encodeToolResponse(resp)
	if !resp.Accepted {
		out.ResultType = runtime.HostToolResultFailure
		out.HandlerError = firstIssueMessage(resp.Issues)
		if out.HandlerError == "" {
			out.HandlerError = "terminal tool rejected the submission"
		}
	}
	return out
}

func encodeTerminalRejection[T any](code, message string) runtime.ToolOutput {
	return encodeTerminalResponse(corespec.ToolResponse[T]{
		Issues: []corespec.Issue{{Code: code, Message: message}},
	})
}

func firstIssueMessage(issues []corespec.Issue) string {
	for _, issue := range issues {
		if message := strings.TrimSpace(issue.Message); message != "" {
			return message
		}
	}
	return ""
}

func pathWithinRoot(root, path string) bool {
	if strings.TrimSpace(root) == "" || strings.TrimSpace(path) == "" {
		return false
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	pathAbs, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	relative, err := filepath.Rel(filepath.Clean(rootAbs), filepath.Clean(pathAbs))
	if err != nil {
		return false
	}
	return relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}
