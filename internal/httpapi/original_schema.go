package httpapi

import (
	"context"
	"encoding/json"
	"net/http"

	"aidrop/internal/storage"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type originalMCPArguments struct {
	Project    string `json:"project"`
	Artifact   string `json:"artifact"`
	ArtifactID string `json:"artifact_id"`
	RevisionID string `json:"revision_id"`
	ThreadID   string `json:"thread_id,omitempty"`
	CommentID  string `json:"comment_id,omitempty"`
	Cursor     string `json:"cursor,omitempty"`
	FilePath   string `json:"file_path,omitempty"`
	FileSHA256 string `json:"file_sha256,omitempty"`
	StartByte  int64  `json:"start_byte,omitempty"`
	LimitBytes *int   `json:"limit_bytes,omitempty"`
}

type originalOperationSpec struct {
	op          contextOperation
	path        string
	name        string
	summary     string
	description string
}

var originalOperationSpecs = []originalOperationSpec{
	{originalContext, "/context", "feedback_original_context", "Read the saved original discussion context.",
		"Recover a saved anchor by thread_id or comment_id on its original artifact_id and revision_id. Live hints remain unverified. Keep the same arguments when following next_cursor or evidence_cursor."},
	{originalFiles, "/revisions/{revision}/files", "feedback_revision_files", "List retained text files for the pinned revision.",
		"Discover retained Markdown, HTML, and ZIP text files including scripts, stylesheets and other eligible dependencies. Membership comes from the manifest. Each page contains at most 50 files and 8 KiB. Follow next_cursor with the same scope."},
	{originalExcerpt, "/revisions/{revision}/excerpt", "feedback_revision_excerpt", "Read a bounded UTF-8 excerpt from the pinned file.",
		"Use a file_sha256 from retained inventory or original context. file_path is omitted for standalone HTML or Markdown. start_byte and limit_bytes use raw bytes; next_cursor starts after the last complete UTF-8 scalar delivered. Omit the cursor for an explicit new range."},
}

func registerOriginalMCPTools(server *mcp.Server, app *server) {
	// Check the raw argument object before the SDK materializes typed input.
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if call, ok := req.(*mcp.CallToolRequest); method == "tools/call" && ok && call.Params != nil {
				for _, spec := range originalOperationSpecs {
					if call.Params.Name == spec.name {
						if err := validateOriginalMCPArguments(call, spec.op); err != nil {
							return feedbackMCPError(err, ""), nil
						}
						break
					}
				}
			}
			return next(ctx, method, req)
		}
	})
	defs := buildFeedbackSchema()["$defs"].(map[string]any)
	for _, spec := range originalOperationSpecs {
		mcp.AddTool(server, &mcp.Tool{
			Name: spec.name, Description: spec.description, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
			InputSchema:  originalInputSchema(spec.op, true),
			OutputSchema: originalMCPOutput(spec.op, defs),
		}, func(ctx context.Context, _ *mcp.CallToolRequest, input originalMCPArguments) (*mcp.CallToolResult, any, error) {
			q := originalQuery{
				op: spec.op, ref: storage.RetainedRevision{Project: input.Project, Artifact: input.Artifact, ArtifactID: input.ArtifactID, RevisionID: input.RevisionID},
				thread: input.ThreadID, comment: input.CommentID, path: input.FilePath, digest: input.FileSHA256,
				start: input.StartByte,
			}
			if spec.op == originalExcerpt {
				q.limit = storage.RetainedTextExcerptBytes
				if input.LimitBytes != nil {
					q.limit = *input.LimitBytes
				}
			}
			body, err := runMCPFeedbackRead(ctx, func(ctx context.Context) (json.RawMessage, error) {
				return app.readOriginal(ctx, q, input.Cursor)
			})
			if err != nil {
				return feedbackMCPError(err, ""), nil, nil
			}
			return mcpSuccess(spec.summary, body), nil, nil
		})
	}
}

func validateOriginalMCPArguments(call *mcp.CallToolRequest, op contextOperation) error {
	body := call.Params.Arguments
	if op != originalExcerpt || len(body) <= feedbackRawBodyLimit {
		return validateMCPRawFeedbackArguments(call, false)
	}
	if err := validateMCPRawFeedbackArgumentsWithLimit(call, false, excerptMCPWireLimit); err != nil {
		return err
	}
	// Only a single valid top-level cursor earns the extra encoded bytes.
	raw, found, err := rawTopLevelJSONField(body, "cursor")
	if err != nil || !found {
		return feedbackError(http.StatusRequestEntityTooLarge, "payload_too_large", "excerpt tool input without a cursor exceeds 8192 bytes")
	}
	var token string
	if json.Unmarshal(raw, &token) != nil || !storage.ValidRevisionID(token) {
		return invalidOriginalCursor()
	}
	return nil
}

func originalMCPOutput(op contextOperation, defs map[string]any) map[string]any {
	referenced := []string{"original_file"}
	if op == originalContext {
		referenced = []string{"original_evidence", "original_byte_range", "original_comment", "original_context_origin",
			"revision_only_anchor", "live_hint_anchor", "stored_projection_anchor", "markdown_source_anchor", "markdown_rendered_anchor"}
	}
	out := make(map[string]any, len(referenced))
	for _, name := range referenced {
		out[name] = defs[name]
	}
	response := make(map[string]any)
	for key, value := range defs[string(op)].(map[string]any) {
		response[key] = value
	}
	response["$defs"] = out
	return response
}

func originalObject(required []string, fields map[string]any) map[string]any {
	return map[string]any{"type": "object", "required": required, "properties": fields, "additionalProperties": false}
}

func originalIDSchema() map[string]any {
	return map[string]any{"type": "string", "pattern": "^[0-9a-f]{32}$", "minLength": 32, "maxLength": 32}
}

func originalDigestSchema() map[string]any {
	return map[string]any{"type": "string", "pattern": "^[0-9a-f]{64}$", "minLength": 64, "maxLength": 64}
}

func originalInputSchema(op contextOperation, mcp bool) map[string]any {
	id := originalIDSchema()
	props := map[string]any{"artifact_id": id, "cursor": id}
	required := []string{"artifact_id"}
	if mcp {
		slug := map[string]any{"type": "string", "maxLength": 63, "pattern": "^[a-z0-9]+(?:-[a-z0-9]+)*$"}
		props["project"], props["artifact"] = slug, slug
		required = append(required, "project", "artifact")
	}
	if mcp || op == originalContext {
		props["revision_id"] = id
		required = append(required, "revision_id")
	}
	if op == originalContext {
		props["thread_id"], props["comment_id"] = id, id
	}
	if op == originalExcerpt {
		props["file_path"] = map[string]any{"type": "string", "minLength": 1, "maxLength": 4095, "x-maxUtf8Bytes": 4095, "description": "exact relative retained path; omit for standalone source"}
		props["file_sha256"] = originalDigestSchema()
		required = append(required, "file_sha256")
		if mcp {
			props["start_byte"] = map[string]any{"type": "integer", "minimum": 0, "maximum": int64(1<<53 - 1), "default": 0}
			props["limit_bytes"] = map[string]any{"type": "integer", "minimum": 4, "maximum": storage.RetainedTextExcerptBytes, "default": storage.RetainedTextExcerptBytes}
		} else {
			props["start_byte"] = map[string]any{"type": "string", "pattern": "^(?:0|[1-9][0-9]{0,15})$", "default": "0", "description": "canonical decimal, maximum 9007199254740991"}
			props["limit_bytes"] = map[string]any{"type": "string", "pattern": "^(?:[4-9]|[1-9][0-9]{1,2}|1[0-9]{3}|20[0-3][0-9]|204[0-8])$", "default": "2048"}
		}
	}
	schema := originalObject(required, props)
	if op == originalContext {
		schema["anyOf"] = []any{
			map[string]any{"required": []string{"thread_id"}},
			map[string]any{"required": []string{"comment_id"}},
		}
	}
	schema["x-maxEncodedBytes"] = feedbackRawBodyLimit
	if op == originalExcerpt {
		schema["x-maxEncodedBytesWithoutCursor"] = feedbackRawBodyLimit
		schema["x-maxEncodedBytes"] = excerptQueryWireLimit
		if mcp {
			schema["x-maxEncodedBytes"] = excerptMCPWireLimit
		}
	}
	return schema
}

func extendOriginalSchema(schema map[string]any) {
	operations := schema["operations"].(map[string]any)
	queries := schema["queries"].(map[string]any)
	defs := schema["$defs"].(map[string]any)
	schema["path_parameters"].(map[string]any)["revision"] = originalIDSchema()
	for name, definition := range originalResponseDefinitions() {
		defs[name] = definition
	}
	for _, spec := range originalOperationSpecs {
		key := string(spec.op)
		queries[key] = originalInputSchema(spec.op, false)
		operations[key] = map[string]any{
			"method": http.MethodGet, "path": feedbackRESTBase + spec.path, "query": "queries." + key,
			"response_schema": map[string]any{"$ref": "#/$defs/" + key},
			"mcp":             spec.name, "description": spec.description,
		}
	}
	schema["original_context_contract"] = map[string]any{
		"limits": map[string]any{
			"raw_query_or_arguments_bytes": feedbackRawBodyLimit, "excerpt_utf8_bytes": storage.RetainedTextExcerptBytes,
			"excerpt_raw_query_bytes_with_cursor": excerptQueryWireLimit, "excerpt_raw_arguments_bytes_with_cursor": excerptMCPWireLimit,
			"encoded_excerpt_text_bytes": contextFileLimit, "context_envelope_bytes": contextEnvelopeLimit,
			"files_envelope_bytes": contextFileLimit, "files_per_page": storage.RetainedTextPageFiles,
			"contributions_per_match_per_page": contextRangesPerPage,
			"cursor_chars":                     contextCursorChars, "cursor_ttl_seconds": int(contextCursorTTL.Seconds()), "cursor_cache_entries": contextCursorEntries,
		},
		"byte_intervals": "half-open offsets in the original file, measured in UTF-8 bytes; projection coordinates are separate and use UTF-16 code units",
		"cursor":         "opaque and service-local; bound to operation, project, artifact and revision identity and the effective query. Repeat that query with the returned cursor. Excerpt continuations reserve the encoded bytes for one cursor. Append &cursor=<token> to the REST query or add the compact cursor member to the MCP arguments. Expiry, eviction or restart require repeating the first request. Use next_cursor for search/file/byte progress and evidence_cursor for additional contributions.",
		"coverage":       "unique and missing require full supported prose coverage. Ambiguous means at least two stored-text matches. Unsupported or unreadable files and bounded work can leave incomplete coverage. Historical verification is independent of recovery outcome; live_page_verified is always false.",
		"dependencies":   "inventory reports retained eligible text files, not resolved imports or runtime dependencies; JavaScript and other assets are never searched as HTML prose.",
	}
	errs := schema["errors"].(map[string]any)
	for code, message := range map[string]string{
		"400 invalid_context_cursor":    "malformed or wrong-scope original context continuation",
		"404 original_unavailable":      "the pinned artifact, revision, discussion or original file is unavailable",
		"409 context_restart_required":  "cursor expired, was evicted, or the service restarted; repeat the first request",
		"413 context_item_too_large":    "a whole retained context or file record exceeds the response limit",
		"422 unsupported_text_encoding": "the requested range is not valid UTF-8",
		"503 original_work_limit":       "retained metadata exceeds a bounded work limit",
	} {
		errs[code] = message
	}
}

func originalResponseDefinitions() map[string]any {
	id := originalIDSchema()
	text := map[string]any{"type": "string"}
	boolean := map[string]any{"type": "boolean"}
	offset := map[string]any{"type": "integer", "minimum": 0}
	ref := func(key string) map[string]any { return map[string]any{"$ref": "#/$defs/" + key} }
	array := func(items string, max int) map[string]any {
		return map[string]any{"type": "array", "items": ref(items), "maxItems": max}
	}
	enum := func(values ...string) map[string]any { return map[string]any{"type": "string", "enum": values} }
	defs := map[string]any{
		"original_byte_range": originalObject([]string{"start_byte", "end_byte"}, map[string]any{"start_byte": offset, "end_byte": offset}),
		"original_file": originalObject([]string{"file_path", "file_sha256", "size_bytes", "kind"}, map[string]any{
			"file_path": text, "file_sha256": originalDigestSchema(), "size_bytes": offset,
			"kind": enum("html", "markdown", "javascript", "stylesheet", "text"),
		}),
		"original_evidence": originalObject([]string{"file_path", "file_sha256"}, map[string]any{
			"file_path": text, "file_sha256": originalDigestSchema(), "exact_raw_quote": ref("original_byte_range"),
			"contributions": array("original_byte_range", contextRangesPerPage),
			"projection": originalObject([]string{"mapping_version", "units", "start", "end"}, map[string]any{
				"mapping_version": text, "units": enum("utf16-code-units"), "start": offset, "end": offset, "block": offset,
			}),
		}),
		"original_comment": originalObject([]string{"comment_id", "author_id", "author_name", "author_kind", "identity_status", "submission_channel"}, map[string]any{
			"comment_id": id, "author_id": text, "author_name": text, "author_kind": enum("human", "agent", "unknown"),
			"identity_status": enum("declared"), "submission_channel": enum("web", "rest", "management_mcp"),
		}),
		"original_context_origin": originalObject([]string{"anchor_type", "verification_status", "live_page_verified"}, map[string]any{
			"anchor_type": enum("revision_only", "live_hint", "stored_projection", "markdown_source", "markdown_rendered"),
			"anchor": map[string]any{"oneOf": []any{
				ref("revision_only_anchor"), ref("live_hint_anchor"), ref("stored_projection_anchor"),
				ref("markdown_source_anchor"), ref("markdown_rendered_anchor"),
			}},
			"verification_status": enum("unverified", "verified_source", "verified_rendered_projection"),
			"live_page_verified":  map[string]any{"const": false},
			"anchor_omitted":      map[string]any{"const": true, "description": "anchor would exceed the context envelope; use existing discussion detail for the full saved anchor"},
		}),
		"original_context": originalObject([]string{"artifact_id", "revision_id", "thread_id", "origin", "outcome", "complete"}, map[string]any{
			"artifact_id": id, "revision_id": id, "thread_id": id, "origin": ref("original_context_origin"), "comment": ref("original_comment"),
			"outcome":  enum("recovered", "revision_only", "unique", "ambiguous", "missing", "unavailable", "incomplete", "evidence_page"),
			"complete": boolean, "reason": text, "files_examined": offset, "files_searched": offset,
			"first_gap": originalObject([]string{"file_path", "reason"}, map[string]any{"file_path": text, "reason": text}),
			"evidence":  array("original_evidence", 2), "contribution_offset": offset, "next_cursor": id, "evidence_cursor": id,
		}),
		"revision_files": originalObject([]string{"artifact_id", "revision_id", "format", "files", "complete"}, map[string]any{
			"artifact_id": id, "revision_id": id, "format": enum("text/markdown", "text/html", "application/zip"), "entry_point": text,
			"files": array("original_file", storage.RetainedTextPageFiles), "complete": boolean, "next_cursor": id,
		}),
		"revision_excerpt": originalObject([]string{"artifact_id", "revision_id", "units", "file", "start_byte", "end_byte", "text", "complete"}, map[string]any{
			"artifact_id": id, "revision_id": id, "units": enum("bytes"), "file": ref("original_file"),
			"start_byte": offset, "end_byte": offset,
			"text":     map[string]any{"type": "string", "x-maxUtf8Bytes": storage.RetainedTextExcerptBytes},
			"complete": boolean, "next_cursor": id,
		}),
	}
	return defs
}
