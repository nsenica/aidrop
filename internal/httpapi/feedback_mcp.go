package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"time"

	"aidrop/internal/storage"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type feedbackMCPArtifactInput struct {
	Project    string `json:"project" jsonschema:"project slug"`
	Artifact   string `json:"artifact" jsonschema:"artifact slug"`
	RevisionID string `json:"revision_id,omitempty" jsonschema:"optional 32 lowercase hexadecimal retained revision ID"`
}

type feedbackMCPDiscoverInput struct {
	Project     string `json:"project" jsonschema:"project slug"`
	Artifact    string `json:"artifact" jsonschema:"artifact slug"`
	Limit       *int   `json:"limit,omitempty" jsonschema:"whole discussion items per page, 1–50, default 10"`
	TargetBytes *int   `json:"target_bytes,omitempty" jsonschema:"serialized page target in bytes, 1024–16384, default 8192"`
	Cursor      string `json:"cursor,omitempty" jsonschema:"opaque snapshot continuation cursor"`
}

type feedbackMCPThreadInput struct {
	Project    string `json:"project" jsonschema:"project slug"`
	Artifact   string `json:"artifact" jsonschema:"artifact slug"`
	ThreadID   string `json:"thread_id" jsonschema:"32 lowercase hexadecimal thread ID"`
	RevisionID string `json:"revision_id,omitempty" jsonschema:"optional retained revision ID that must match the thread"`
}

type feedbackMCPDeltaInput struct {
	Project     string  `json:"project" jsonschema:"project slug"`
	Artifact    string  `json:"artifact" jsonschema:"artifact slug"`
	After       *uint64 `json:"after,omitempty" jsonschema:"optional initial offset; only 0 is accepted without an artifact-bound checkpoint cursor"`
	Limit       *int    `json:"limit,omitempty" jsonschema:"whole events per page, 1–50, default 50"`
	TargetBytes *int    `json:"target_bytes,omitempty" jsonschema:"serialized page target in bytes, 1024–16384, default 8192"`
	Cursor      string  `json:"cursor,omitempty" jsonschema:"opaque fixed-watermark continuation cursor"`
}

type feedbackMCPCreateInput struct {
	Project     string                 `json:"project" jsonschema:"project slug"`
	Artifact    string                 `json:"artifact" jsonschema:"artifact slug"`
	ArtifactID  string                 `json:"artifact_id" jsonschema:"32 lowercase hexadecimal artifact ID"`
	RevisionID  string                 `json:"revision_id" jsonschema:"32 lowercase hexadecimal retained revision ID"`
	OperationID string                 `json:"operation_id" jsonschema:"32 lowercase hexadecimal idempotency key; reuse only with identical input"`
	Anchor      storage.FeedbackAnchor `json:"anchor" jsonschema:"strict typed revision_only, live_hint, stored_projection, markdown_source or markdown_rendered anchor"`
	Body        string                 `json:"body" jsonschema:"plain-text comment, at most 4096 UTF-8 bytes"`
	AuthorID    string                 `json:"author_id,omitempty" jsonschema:"optional declared participant ID; not verified and grants no privilege"`
	AuthorName  string                 `json:"author_name,omitempty" jsonschema:"optional declared display name; not verified"`
	AuthorKind  string                 `json:"author_kind,omitempty" jsonschema:"optional declared kind: human, agent or unknown"`
}

type feedbackMCPReplyInput struct {
	Project     string `json:"project" jsonschema:"project slug"`
	Artifact    string `json:"artifact" jsonschema:"artifact slug"`
	ArtifactID  string `json:"artifact_id" jsonschema:"32 lowercase hexadecimal artifact ID"`
	RevisionID  string `json:"revision_id" jsonschema:"32 lowercase hexadecimal retained revision ID"`
	ThreadID    string `json:"thread_id" jsonschema:"32 lowercase hexadecimal thread ID"`
	OperationID string `json:"operation_id" jsonschema:"32 lowercase hexadecimal idempotency key; reuse only with identical input"`
	Body        string `json:"body" jsonschema:"plain-text reply, at most 4096 UTF-8 bytes"`
	AuthorID    string `json:"author_id,omitempty" jsonschema:"optional declared participant ID; not verified and grants no privilege"`
	AuthorName  string `json:"author_name,omitempty" jsonschema:"optional declared display name; not verified"`
	AuthorKind  string `json:"author_kind,omitempty" jsonschema:"optional declared kind: human, agent or unknown"`
}

type feedbackMCPModerateInput struct {
	Project         string `json:"project" jsonschema:"project slug"`
	Artifact        string `json:"artifact" jsonschema:"artifact slug"`
	ArtifactID      string `json:"artifact_id" jsonschema:"32 lowercase hexadecimal artifact ID"`
	RevisionID      string `json:"revision_id" jsonschema:"32 lowercase hexadecimal retained revision ID"`
	ThreadID        string `json:"thread_id" jsonschema:"32 lowercase hexadecimal thread ID"`
	CommentID       string `json:"comment_id,omitempty" jsonschema:"required for delete_comment and omitted for state changes"`
	OperationID     string `json:"operation_id" jsonschema:"32 lowercase hexadecimal idempotency key; reuse only with identical input"`
	Action          string `json:"action" jsonschema:"resolve, reopen or delete_comment"`
	ExpectedVersion uint64 `json:"expected_version" jsonschema:"positive uint64 thread version"`
	AuthorID        string `json:"author_id,omitempty" jsonschema:"optional declared participant ID; not verified and grants no privilege"`
	AuthorName      string `json:"author_name,omitempty" jsonschema:"optional declared display name; not verified"`
	AuthorKind      string `json:"author_kind,omitempty" jsonschema:"optional declared kind: human, agent or unknown"`
}

type feedbackMCPWorkResult[T any] struct {
	value T
	err   error
}

func registerFeedbackMCPTools(mcpServer *mcp.Server, app *server) {
	readOnly := &mcp.ToolAnnotations{ReadOnlyHint: true}
	management := app.repository.ManagementMCPFeedback()
	inputSchemas := feedbackMCPInputSchemas()

	mcp.AddTool(mcpServer, &mcp.Tool{
		Name: "feedback_summary", Title: "Feedback summary", Annotations: readOnly,
		InputSchema: inputSchemas["summary"],
		Description: "Return source-free discussion counts for a public artifact, optionally filtered to one retained revision. The /mcp transport requires the existing management bearer; it proves management access, never authorship.",
	}, func(ctx context.Context, request *mcp.CallToolRequest, input feedbackMCPArtifactInput) (*mcp.CallToolResult, any, error) {
		if err := validateMCPRawFeedbackArguments(request, false); err != nil {
			return feedbackMCPError(err, ""), nil, nil
		}
		if err := validateFeedbackPath(input.Project, input.Artifact); err != nil {
			return feedbackMCPError(err, ""), nil, nil
		}
		if input.RevisionID != "" && !storage.ValidRevisionID(input.RevisionID) {
			return feedbackMCPError(feedbackError(http.StatusBadRequest, "invalid_query", "revision_id must be 32 lowercase hexadecimal characters"), ""), nil, nil
		}
		value, err := runMCPFeedbackRead(ctx, func(readCtx context.Context) (feedbackSummaryResponse, error) {
			state, err := app.loadBoundedFeedbackReadState(readCtx, input.Project, input.Artifact)
			if err != nil {
				return feedbackSummaryResponse{}, err
			}
			if input.RevisionID != "" && !state.view.HasRevision(input.RevisionID) {
				return feedbackSummaryResponse{}, feedbackError(http.StatusNotFound, "feedback_unavailable", "retained revision is unavailable")
			}
			return summarizeFeedbackViewContext(readCtx, state.view, state.identity.ArtifactID, input.RevisionID)
		})
		if err != nil {
			return feedbackMCPError(err, ""), nil, nil
		}
		return mcpSuccess(fmt.Sprintf("Found %d discussion threads at feedback version %d.", value.ThreadCount, value.Version), map[string]any{"ok": true, "summary": value}), nil, nil
	})

	mcp.AddTool(mcpServer, &mcp.Tool{
		Name: "feedback_discover", Title: "Discover feedback discussions", Annotations: readOnly,
		InputSchema: inputSchemas["discover"],
		Description: "Return one compact source-free snapshot: summary, ordered thread records, up to two surviving attributed comment previews, state, originating context, reply counts, recent activity and explicit continuations. A completed snapshot includes an artifact-bound events_cursor for the first delta pull. A public artifact link uses /p/{project}/{artifact}; pass those slugs. Snapshot cursors require an unchanged feedback version or a restart. /mcp requires the management bearer and does not prove authorship.",
	}, func(ctx context.Context, request *mcp.CallToolRequest, input feedbackMCPDiscoverInput) (*mcp.CallToolResult, any, error) {
		if err := validateMCPRawFeedbackArguments(request, false); err != nil {
			return feedbackMCPError(err, ""), nil, nil
		}
		query, err := input.discussionQuery()
		if err != nil {
			return feedbackMCPError(err, ""), nil, nil
		}
		if err := validateFeedbackPath(input.Project, input.Artifact); err != nil {
			return feedbackMCPError(err, ""), nil, nil
		}
		cursor, err := decodeDiscussionCursor(query.cursor)
		if err != nil {
			return feedbackMCPError(err, ""), nil, nil
		}
		page, err := runMCPFeedbackRead(ctx, func(readCtx context.Context) (discussionPageResponse, error) {
			state, err := app.loadBoundedFeedbackReadState(readCtx, input.Project, input.Artifact)
			if err != nil {
				return discussionPageResponse{}, err
			}
			scope := discussionScope(discussionCursorSnapshot, query.limit, query.targetBytes)
			after := uint64(0)
			if cursor != nil {
				if cursor.kind != discussionCursorSnapshot || cursor.scope != scope {
					return discussionPageResponse{}, feedbackError(http.StatusBadRequest, "invalid_cursor", "cursor belongs to a different endpoint, schema or query")
				}
				if cursor.artifactID != state.identity.ArtifactID || cursor.snapshotVersion != state.view.Version() {
					return discussionPageResponse{}, feedbackError(http.StatusConflict, "restart_required", "feedback changed or the artifact was recreated; restart discovery from the first page")
				}
				event, ok := state.view.Event(cursor.lastSequence)
				if !ok || event.Action != storage.FeedbackCreated {
					return discussionPageResponse{}, feedbackError(http.StatusBadRequest, "invalid_cursor", "snapshot cursor does not end at a delivered thread")
				}
				after = cursor.lastSequence
			}
			page, _, err := buildDiscussionPage(readCtx, state.view, state.identity.ArtifactID, query, after, scope)
			return page, err
		})
		if err != nil {
			return feedbackMCPError(err, ""), nil, nil
		}
		message := fmt.Sprintf("Discovered %d discussion threads at snapshot watermark %d.", len(page.Threads), page.Watermark)
		if page.Partial {
			message += " Continue with next_cursor."
		}
		return mcpSuccess(message, page), nil, nil
	})

	mcp.AddTool(mcpServer, &mcp.Tool{
		Name: "feedback_get_thread", Title: "Get feedback thread", Annotations: readOnly,
		InputSchema: inputSchemas["thread"],
		Description: "Return one source-free thread with its originating context, bounded surviving comment previews, current state, reply count, recent activity and a continuation cursor when comments are truncated. An optional revision_id must match the thread.",
	}, func(ctx context.Context, request *mcp.CallToolRequest, input feedbackMCPThreadInput) (*mcp.CallToolResult, any, error) {
		if err := validateMCPRawFeedbackArguments(request, false); err != nil {
			return feedbackMCPError(err, ""), nil, nil
		}
		if err := validateFeedbackPath(input.Project, input.Artifact); err != nil {
			return feedbackMCPError(err, ""), nil, nil
		}
		if !storage.ValidRevisionID(input.ThreadID) {
			return feedbackMCPError(feedbackError(http.StatusBadRequest, "invalid_feedback_path", "thread ID must be 32 lowercase hexadecimal characters"), ""), nil, nil
		}
		if input.RevisionID != "" && !storage.ValidRevisionID(input.RevisionID) {
			return feedbackMCPError(feedbackError(http.StatusBadRequest, "invalid_query", "revision_id must be 32 lowercase hexadecimal characters"), ""), nil, nil
		}
		item, err := runMCPFeedbackRead(ctx, func(readCtx context.Context) (discussionThreadResponse, error) {
			state, err := app.loadBoundedFeedbackReadState(readCtx, input.Project, input.Artifact)
			if err != nil {
				return discussionThreadResponse{}, err
			}
			thread, found := state.view.Thread(input.ThreadID)
			if !found || input.RevisionID != "" && thread.RevisionID != input.RevisionID {
				return discussionThreadResponse{}, feedbackError(http.StatusNotFound, "feedback_unavailable", "thread or retained revision is unavailable")
			}
			return buildDiscussionThread(readCtx, state.view, state.identity.ArtifactID, input.ThreadID)
		})
		if err != nil {
			return feedbackMCPError(err, ""), nil, nil
		}
		return mcpSuccess("Retrieved one feedback thread and its bounded preview.", map[string]any{"ok": true, "thread": item}), nil, nil
	})

	mcp.AddTool(mcpServer, &mcp.Tool{
		Name: "feedback_deltas", Title: "Pull feedback deltas", Annotations: readOnly,
		InputSchema: inputSchemas["deltas"],
		Description: "Pull ordered, body-free feedback events through a fixed watermark. Start with the completed snapshot's events_cursor, or after=0 for a full pull; later pages use next_cursor. A complete pull returns checkpoint_cursor for the next pull. Newer writes remain for that next pull.",
	}, func(ctx context.Context, request *mcp.CallToolRequest, input feedbackMCPDeltaInput) (*mcp.CallToolResult, any, error) {
		if err := validateMCPRawFeedbackArguments(request, false); err != nil {
			return feedbackMCPError(err, ""), nil, nil
		}
		query, err := input.deltaQuery()
		if err != nil {
			return feedbackMCPError(err, ""), nil, nil
		}
		if err := validateFeedbackPath(input.Project, input.Artifact); err != nil {
			return feedbackMCPError(err, ""), nil, nil
		}
		cursor, err := decodeDiscussionCursor(query.cursor)
		if err != nil {
			return feedbackMCPError(err, ""), nil, nil
		}
		page, err := runMCPFeedbackRead(ctx, func(readCtx context.Context) (feedbackDeltaPageResponse, error) {
			state, err := app.loadBoundedFeedbackReadState(readCtx, input.Project, input.Artifact)
			if err != nil {
				return feedbackDeltaPageResponse{}, err
			}
			scope := discussionScope(discussionCursorDelta, query.limit, query.targetBytes)
			after, watermark := query.after, state.view.Version()
			if cursor != nil {
				if cursor.kind == discussionCursorCheckpoint {
					if cursor.scope != discussionCheckpointScope() {
						return feedbackDeltaPageResponse{}, feedbackError(http.StatusBadRequest, "invalid_cursor", "checkpoint cursor belongs to a different schema or endpoint")
					}
					if cursor.artifactID != state.identity.ArtifactID || cursor.lastSequence > state.view.Version() {
						return feedbackDeltaPageResponse{}, feedbackError(http.StatusConflict, "restart_required", "the artifact identity or committed sequence no longer reaches this checkpoint")
					}
					if cursor.lastSequence > 0 {
						if _, ok := state.view.Event(cursor.lastSequence); !ok {
							return feedbackDeltaPageResponse{}, feedbackError(http.StatusConflict, "restart_required", "the committed event sequence no longer reaches this checkpoint")
						}
					}
					after, watermark = cursor.lastSequence, state.view.Version()
				} else if cursor.kind == discussionCursorDelta {
					if cursor.scope != scope {
						return feedbackDeltaPageResponse{}, feedbackError(http.StatusBadRequest, "invalid_cursor", "cursor belongs to a different endpoint, schema or query")
					}
					if cursor.artifactID != state.identity.ArtifactID || cursor.watermark > state.view.Version() || cursor.lastSequence > state.view.Version() {
						return feedbackDeltaPageResponse{}, feedbackError(http.StatusConflict, "restart_required", "the artifact identity or committed sequence no longer reaches this delta cursor")
					}
					if _, ok := state.view.Event(cursor.lastSequence); !ok {
						return feedbackDeltaPageResponse{}, feedbackError(http.StatusConflict, "restart_required", "the committed event sequence no longer reaches this delta cursor")
					}
					after, watermark = cursor.lastSequence, cursor.watermark
				} else {
					return feedbackDeltaPageResponse{}, feedbackError(http.StatusBadRequest, "invalid_cursor", "cursor belongs to a different endpoint, schema or query")
				}
			}
			if after > state.view.Version() || after > watermark {
				return feedbackDeltaPageResponse{}, feedbackError(http.StatusBadRequest, "invalid_cursor", "after sequence exceeds the committed watermark")
			}
			page, _, err := buildFeedbackDeltaPage(readCtx, state.view, state.identity.ArtifactID, after, watermark, query, scope)
			return page, err
		})
		if err != nil {
			return feedbackMCPError(err, ""), nil, nil
		}
		message := fmt.Sprintf("Pulled %d feedback events through watermark %d.", len(page.Events), page.Watermark)
		if page.Partial {
			message += " Continue with next_cursor."
		}
		return mcpSuccess(message, page), nil, nil
	})

	mcp.AddTool(mcpServer, &mcp.Tool{
		Name: "feedback_create", Title: "Create feedback discussion",
		InputSchema: inputSchemas["create"],
		Description: "Create a public feedback thread on a retained revision. The management bearer authorizes this MCP transport only; supplied author identity remains declared and unverified. Reuse operation_id only for an identical retry.",
	}, func(ctx context.Context, request *mcp.CallToolRequest, input feedbackMCPCreateInput) (*mcp.CallToolResult, any, error) {
		if err := validateMCPRawFeedbackArguments(request, true); err != nil {
			return feedbackMCPError(err, input.OperationID), nil, nil
		}
		if err := validateFeedbackPath(input.Project, input.Artifact); err != nil {
			return feedbackMCPError(err, input.OperationID), nil, nil
		}
		write := input.storageInput()
		if err := validateMCPFeedbackWrite(write, &write.Anchor); err != nil {
			return feedbackMCPError(err, input.OperationID), nil, nil
		}
		result, err := runMCPFeedback(ctx, input.OperationID, true, func() (storage.FeedbackResult, error) {
			return management.Comments().Create(input.Project, input.Artifact, write)
		})
		if err != nil {
			return feedbackMCPError(err, input.OperationID), nil, nil
		}
		return mcpSuccess("Created feedback thread "+result.ThreadID+".", map[string]any{"ok": true, "result": publicFeedbackResult(result)}), nil, nil
	})

	mcp.AddTool(mcpServer, &mcp.Tool{
		Name: "feedback_reply", Title: "Reply to feedback discussion",
		InputSchema: inputSchemas["reply"],
		Description: "Reply to a thread on its originating retained revision. The management bearer authorizes this MCP transport only; supplied author identity remains declared and unverified. Reuse operation_id only for an identical retry.",
	}, func(ctx context.Context, request *mcp.CallToolRequest, input feedbackMCPReplyInput) (*mcp.CallToolResult, any, error) {
		if err := validateMCPRawFeedbackArguments(request, false); err != nil {
			return feedbackMCPError(err, input.OperationID), nil, nil
		}
		if err := validateFeedbackPath(input.Project, input.Artifact); err != nil {
			return feedbackMCPError(err, input.OperationID), nil, nil
		}
		write := input.storageInput()
		if err := validateMCPFeedbackWrite(write, nil); err != nil {
			return feedbackMCPError(err, input.OperationID), nil, nil
		}
		result, err := runMCPFeedback(ctx, input.OperationID, true, func() (storage.FeedbackResult, error) {
			return management.Comments().Reply(input.Project, input.Artifact, write)
		})
		if err != nil {
			return feedbackMCPError(err, input.OperationID), nil, nil
		}
		return mcpSuccess("Added feedback reply to thread "+result.ThreadID+".", map[string]any{"ok": true, "result": publicFeedbackResult(result)}), nil, nil
	})

	mcp.AddTool(mcpServer, &mcp.Tool{
		Name: "feedback_moderate", Title: "Change feedback state or delete a comment",
		InputSchema: inputSchemas["moderate"],
		Description: "Resolve/reopen a thread or delete a comment using the existing management authorization and expected thread version. This tool cannot verify the supplied author identity.",
	}, func(ctx context.Context, request *mcp.CallToolRequest, input feedbackMCPModerateInput) (*mcp.CallToolResult, any, error) {
		if err := validateMCPRawFeedbackArguments(request, false); err != nil {
			return feedbackMCPError(err, input.OperationID), nil, nil
		}
		if err := validateFeedbackPath(input.Project, input.Artifact); err != nil {
			return feedbackMCPError(err, input.OperationID), nil, nil
		}
		if !storage.ValidRevisionID(input.ThreadID) || input.Action == string(storage.FeedbackCommentDeleted) && !storage.ValidRevisionID(input.CommentID) {
			return feedbackMCPError(feedbackError(http.StatusBadRequest, "invalid_feedback_path", "thread and comment IDs must be 32 lowercase hexadecimal characters"), input.OperationID), nil, nil
		}
		moderation := storage.ModerateFeedbackInput{
			FeedbackWrite: storage.FeedbackWrite{
				ArtifactID: input.ArtifactID, RevisionID: input.RevisionID, OperationID: input.OperationID,
				FeedbackAuthorInput: storage.FeedbackAuthorInput{AuthorID: input.AuthorID, AuthorName: input.AuthorName, AuthorKind: input.AuthorKind},
			},
			ThreadID: input.ThreadID, CommentID: input.CommentID,
			Action: storage.FeedbackAction(input.Action), ExpectedVersion: input.ExpectedVersion,
		}
		if err := validateMCPFeedbackPayload(moderation); err != nil {
			return feedbackMCPError(err, input.OperationID), nil, nil
		}
		result, err := runMCPFeedback(ctx, input.OperationID, true, func() (storage.FeedbackResult, error) {
			return management.Moderate(input.Project, input.Artifact, moderation)
		})
		if err != nil {
			return feedbackMCPError(err, input.OperationID), nil, nil
		}
		return mcpSuccess("Recorded feedback moderation event "+string(result.Action)+".", map[string]any{"ok": true, "result": publicFeedbackResult(result)}), nil, nil
	})
}

func feedbackMCPInputSchemas() map[string]any {
	apiSchema := buildFeedbackSchema()
	operations := apiSchema["operations"].(map[string]any)
	createOperation := operations["create"].(map[string]any)
	createRequest := createOperation["request_schema"].(map[string]any)
	createProperties := createRequest["properties"].(map[string]any)
	anchorSchema := createProperties["anchor"]
	definitions := apiSchema["$defs"].(map[string]any)

	slug := map[string]any{"type": "string", "minLength": 1, "maxLength": 63, "pattern": "^[a-z0-9]+(?:-[a-z0-9]+)*$"}
	id := map[string]any{"type": "string", "minLength": 32, "maxLength": 32, "pattern": "^[0-9a-f]{32}$"}
	cursor := map[string]any{"type": "string", "minLength": 1, "maxLength": discussionCursorMax, "pattern": "^[A-Za-z0-9_-]+$"}
	limit := func(defaultValue string) map[string]any {
		return map[string]any{"type": "integer", "minimum": 1, "maximum": discussionPageMax, "default": json.Number(defaultValue)}
	}
	targetBytes := func() map[string]any {
		return map[string]any{"type": "integer", "minimum": 1024, "maximum": discussionPageHardLimit, "default": json.Number("8192")}
	}
	authorFields := map[string]any{
		"author_id":   map[string]any{"type": "string", "maxLength": 128, "pattern": "^[A-Za-z0-9._:-]*$", "description": "declared, unverified participant ID"},
		"author_name": map[string]any{"type": "string", "maxLength": 128, "x-maxUtf8Bytes": 512, "description": "declared, unverified display name"},
		"author_kind": map[string]any{"type": "string", "enum": []string{"human", "agent", "unknown"}},
	}
	base := func() map[string]any {
		return map[string]any{"project": slug, "artifact": slug}
	}
	object := func(properties map[string]any, required []string, defs map[string]any) map[string]any {
		value := map[string]any{
			"type": "object", "properties": properties, "required": required,
			"additionalProperties": false, "x-maxEncodedBytes": feedbackRawBodyLimit,
		}
		if defs != nil {
			value["$defs"] = defs
		}
		return value
	}
	addAuthors := func(properties map[string]any) {
		for key, value := range authorFields {
			properties[key] = value
		}
	}
	writeBase := func() map[string]any {
		properties := base()
		properties["artifact_id"], properties["revision_id"], properties["operation_id"] = id, id, id
		addAuthors(properties)
		return properties
	}
	uint64Schema := map[string]any{"type": "integer", "const": json.Number("0"), "description": "only 0 is accepted without an artifact-bound checkpoint cursor"}
	positiveVersion := map[string]any{"type": "integer", "minimum": json.Number("1"), "maximum": json.Number("18446744073709551615")}

	discover := base()
	discover["limit"], discover["target_bytes"], discover["cursor"] = limit("10"), targetBytes(), cursor
	delta := base()
	delta["after"], delta["limit"], delta["target_bytes"], delta["cursor"] = uint64Schema, limit("50"), targetBytes(), cursor
	summary := base()
	summary["revision_id"] = id
	thread := base()
	thread["thread_id"] = id
	thread["revision_id"] = id
	create := writeBase()
	create["anchor"] = anchorSchema
	create["body"] = map[string]any{"type": "string", "minLength": 1, "maxLength": 4096, "x-maxUtf8Bytes": 4096}
	reply := writeBase()
	reply["thread_id"] = id
	reply["body"] = map[string]any{"type": "string", "minLength": 1, "maxLength": 4096, "x-maxUtf8Bytes": 4096}
	moderate := writeBase()
	moderate["thread_id"] = id
	moderate["comment_id"] = id
	moderate["action"] = map[string]any{"type": "string", "enum": []string{"resolve", "reopen", "delete_comment"}}
	moderate["expected_version"] = positiveVersion

	return map[string]any{
		"summary":  object(summary, []string{"project", "artifact"}, nil),
		"discover": object(discover, []string{"project", "artifact"}, nil),
		"thread":   object(thread, []string{"project", "artifact", "thread_id"}, nil),
		"deltas":   object(delta, []string{"project", "artifact"}, nil),
		"create":   object(create, []string{"project", "artifact", "artifact_id", "revision_id", "operation_id", "anchor", "body"}, definitions),
		"reply":    object(reply, []string{"project", "artifact", "artifact_id", "revision_id", "thread_id", "operation_id", "body"}, nil),
		"moderate": object(moderate, []string{"project", "artifact", "artifact_id", "revision_id", "thread_id", "operation_id", "action", "expected_version"}, nil),
	}
}

func validateMCPRawFeedbackArguments(request *mcp.CallToolRequest, anchor bool) error {
	if request == nil || request.Params == nil || len(request.Params.Arguments) == 0 {
		return feedbackError(http.StatusBadRequest, "invalid_feedback", "feedback tool arguments must be one strict JSON object")
	}
	body := request.Params.Arguments
	if len(body) > feedbackRawBodyLimit {
		return feedbackError(http.StatusRequestEntityTooLarge, "payload_too_large", "feedback tool input exceeds 8192 bytes")
	}
	if err := validateStrictJSONObject(body); err != nil {
		return feedbackError(http.StatusBadRequest, "invalid_feedback", "feedback tool arguments contain duplicate, null, malformed or trailing JSON fields")
	}
	if anchor {
		value, found, err := rawTopLevelJSONField(body, "anchor")
		if err != nil || !found {
			return feedbackError(http.StatusBadRequest, "invalid_feedback", "feedback create requires one strict anchor value")
		}
		if len(value) > feedbackAnchorLimit {
			return feedbackError(http.StatusRequestEntityTooLarge, "anchor_too_large", "raw anchor value exceeds 2048 bytes")
		}
	}
	return nil
}

func (input feedbackMCPDiscoverInput) discussionQuery() (discussionQuery, error) {
	query := discussionQuery{limit: discussionPageDefault, targetBytes: discussionTargetBytes, cursor: input.Cursor}
	if input.Limit != nil {
		if *input.Limit < 1 || *input.Limit > discussionPageMax {
			return discussionQuery{}, feedbackError(http.StatusBadRequest, "invalid_query", "limit must be from 1 through 50")
		}
		query.limit = *input.Limit
	}
	if input.TargetBytes != nil {
		if *input.TargetBytes < 1024 || *input.TargetBytes > discussionPageHardLimit {
			return discussionQuery{}, feedbackError(http.StatusBadRequest, "invalid_query", "target_bytes must be from 1024 through 16384")
		}
		query.targetBytes = *input.TargetBytes
	}
	if err := validateDiscussionCursorText(query.cursor); err != nil {
		return discussionQuery{}, err
	}
	return query, nil
}

func (input feedbackMCPDeltaInput) deltaQuery() (deltaQuery, error) {
	query := deltaQuery{limit: discussionPageMax, targetBytes: discussionTargetBytes, cursor: input.Cursor}
	if input.After != nil {
		query.afterSet, query.after = true, *input.After
	}
	if input.Limit != nil {
		if *input.Limit < 1 || *input.Limit > discussionPageMax {
			return deltaQuery{}, feedbackError(http.StatusBadRequest, "invalid_query", "limit must be from 1 through 50")
		}
		query.limit = *input.Limit
	}
	if input.TargetBytes != nil {
		if *input.TargetBytes < 1024 || *input.TargetBytes > discussionPageHardLimit {
			return deltaQuery{}, feedbackError(http.StatusBadRequest, "invalid_query", "target_bytes must be from 1024 through 16384")
		}
		query.targetBytes = *input.TargetBytes
	}
	if err := validateDiscussionCursorText(query.cursor); err != nil {
		return deltaQuery{}, err
	}
	if query.cursor != "" && query.afterSet {
		return deltaQuery{}, feedbackError(http.StatusBadRequest, "invalid_query", "after is only accepted on the first delta page; the cursor carries continuation")
	}
	if query.afterSet && query.after != 0 {
		return deltaQuery{}, feedbackError(http.StatusBadRequest, "identity_cursor_required", "nonzero checkpoints require an artifact-bound cursor from a completed snapshot or delta pull")
	}
	return query, nil
}

func (input feedbackMCPCreateInput) storageInput() storage.CreateFeedbackInput {
	return storage.CreateFeedbackInput{
		FeedbackWrite: storage.FeedbackWrite{
			ArtifactID: input.ArtifactID, RevisionID: input.RevisionID, OperationID: input.OperationID,
			FeedbackAuthorInput: storage.FeedbackAuthorInput{AuthorID: input.AuthorID, AuthorName: input.AuthorName, AuthorKind: input.AuthorKind},
		},
		Anchor: input.Anchor, Body: input.Body,
	}
}

func (input feedbackMCPReplyInput) storageInput() storage.ReplyFeedbackInput {
	return storage.ReplyFeedbackInput{
		FeedbackWrite: storage.FeedbackWrite{
			ArtifactID: input.ArtifactID, RevisionID: input.RevisionID, OperationID: input.OperationID,
			FeedbackAuthorInput: storage.FeedbackAuthorInput{AuthorID: input.AuthorID, AuthorName: input.AuthorName, AuthorKind: input.AuthorKind},
		},
		ThreadID: input.ThreadID, Body: input.Body,
	}
}

func validateMCPFeedbackWrite(input any, anchor *storage.FeedbackAnchor) error {
	if err := validateMCPFeedbackPayload(input); err != nil {
		return err
	}
	if anchor != nil {
		data, err := json.Marshal(anchor)
		if err != nil {
			return err
		}
		if len(data) > feedbackAnchorLimit {
			return feedbackError(http.StatusRequestEntityTooLarge, "anchor_too_large", "raw anchor value exceeds 2048 bytes")
		}
	}
	return nil
}

func validateMCPFeedbackPayload(value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if len(data) > feedbackRawBodyLimit {
		return feedbackError(http.StatusRequestEntityTooLarge, "payload_too_large", "feedback input exceeds 8192 encoded bytes")
	}
	return nil
}

func summarizeFeedbackView(view *storage.FeedbackView, artifactID, revisionFilter string) feedbackSummaryResponse {
	stats := collectFeedbackStats(view, revisionFilter)
	return feedbackSummaryResponse{
		ArtifactID: artifactID, RevisionID: revisionFilter, Version: view.Version(),
		ThreadCount: stats.threads, OpenThreadCount: stats.open,
		ResolvedThreadCount: stats.resolved, CommentCount: stats.comments,
	}
}

func summarizeFeedbackViewContext(ctx context.Context, view *storage.FeedbackView, artifactID, revisionFilter string) (feedbackSummaryResponse, error) {
	stats, err := collectFeedbackStatsWithContext(ctx, view, revisionFilter)
	if err != nil {
		return feedbackSummaryResponse{}, feedbackReadContextError(ctx)
	}
	return feedbackSummaryResponse{
		ArtifactID: artifactID, RevisionID: revisionFilter, Version: view.Version(),
		ThreadCount: stats.threads, OpenThreadCount: stats.open,
		ResolvedThreadCount: stats.resolved, CommentCount: stats.comments,
	}, nil
}

func buildDiscussionThread(ctx context.Context, view *storage.FeedbackView, artifactID, threadID string) (discussionThreadResponse, error) {
	thread, found := view.Thread(threadID)
	if !found {
		return discussionThreadResponse{}, feedbackError(http.StatusNotFound, "feedback_unavailable", "thread or retained revision is unavailable")
	}
	builder := discussionThreadBuilder{
		thread: thread, preview: make([]feedbackCommentPreview, 0, discussionPreviewMax),
	}
	for sequence := uint64(1); sequence <= view.Version(); sequence++ {
		if sequence&255 == 1 {
			if err := feedbackReadContextError(ctx); err != nil {
				return discussionThreadResponse{}, err
			}
		}
		event, ok := view.Event(sequence)
		if !ok || event.ThreadID != threadID {
			continue
		}
		if event.Action == storage.FeedbackCreated {
			builder.createdBy = event.FeedbackAttribution
		}
		builder.recentActivity = event
		if event.Action != storage.FeedbackCreated && event.Action != storage.FeedbackReplied || event.Deleted {
			continue
		}
		builder.commentCount++
		if event.Action == storage.FeedbackReplied {
			builder.replyCount++
		}
		if len(builder.preview) >= discussionPreviewMax {
			continue
		}
		comment, ok := view.Comment(event.CommentID)
		if !ok || comment.Body == nil {
			continue
		}
		builder.preview = append(builder.preview, feedbackCommentPreview{
			ThreadID: threadID, CommentID: event.CommentID, RevisionID: event.RevisionID,
			Sequence: event.Sequence, Body: *comment.Body, Attribution: event.FeedbackAttribution,
		})
	}
	item, err := builder.response(artifactID, view.Version())
	if err != nil {
		return discussionThreadResponse{}, err
	}
	for {
		if err := feedbackReadContextError(ctx); err != nil {
			return discussionThreadResponse{}, err
		}
		body, err := json.Marshal(map[string]any{"ok": true, "thread": item})
		if err != nil {
			return discussionThreadResponse{}, err
		}
		if len(body) <= discussionPageHardLimit {
			return item, nil
		}
		if len(item.Preview) == 0 {
			return discussionThreadResponse{}, feedbackError(http.StatusRequestEntityTooLarge, "feedback_page_item_too_large", "one discussion record without previews exceeds the 16 KiB hard page limit")
		}
		if err := trimDiscussionPreview(&item, artifactID, view.Version()); err != nil {
			return discussionThreadResponse{}, err
		}
	}
}

func runMCPFeedback[T any](ctx context.Context, operationID string, write bool, fn func() (T, error)) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, feedbackError(http.StatusServiceUnavailable, "feedback_timeout", "feedback operation was canceled before it started")
	}
	deadline := time.Now().Add(feedbackBudget)
	if contextDeadline, ok := ctx.Deadline(); ok && contextDeadline.Before(deadline) {
		deadline = contextDeadline
	}
	release, admitted := processFeedbackGate.acquire(deadline)
	if !admitted {
		return zero, feedbackError(http.StatusTooManyRequests, "feedback_overloaded", "feedback capacity is full; retry after two seconds")
	}
	result := make(chan feedbackMCPWorkResult[T], 1)
	var started atomic.Bool
	go func() {
		started.Store(true)
		value, err := fn()
		result <- feedbackMCPWorkResult[T]{value: value, err: err}
		release()
	}()
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	select {
	case outcome := <-result:
		return outcome.value, outcome.err
	case <-timer.C:
		return mcpTimeoutValue[T](operationID, write, started.Load())
	case <-ctx.Done():
		return mcpTimeoutValue[T](operationID, write, started.Load())
	}
}

func runMCPFeedbackRead[T any](ctx context.Context, fn func(context.Context) (T, error)) (T, error) {
	readCtx, cancel := context.WithTimeout(ctx, feedbackBudget)
	defer cancel()
	return runMCPFeedback(readCtx, "", false, func() (T, error) {
		return fn(readCtx)
	})
}

func mcpTimeoutValue[T any](operationID string, write, started bool) (T, error) {
	var zero T
	if write && started {
		return zero, &storage.UncertainFeedbackError{OperationID: operationID, Err: errors.New("MCP response budget expired after storage work started")}
	}
	return zero, feedbackError(http.StatusServiceUnavailable, "feedback_timeout", "feedback work exceeded its response budget")
}

func feedbackMCPError(err error, operationID string) *mcp.CallToolResult {
	var api *feedbackHTTPError
	if errors.As(err, &api) {
		value := map[string]any{"code": api.code, "message": api.message, "http_status": api.status}
		if api.code == "feedback_overloaded" {
			value["retry_after_seconds"] = 2
		}
		return mcpStructuredError(api.message, value, nil)
	}
	var uncertain *storage.UncertainFeedbackError
	if errors.As(err, &uncertain) {
		return mcpStructuredError("Feedback write outcome is uncertain; retry the identical intent with the same operation_id.", map[string]any{
			"code": "feedback_outcome_uncertain", "message": "storage may have committed the write; retry the identical intent",
			"operation_id": uncertain.OperationID,
		}, nil)
	}
	switch {
	case errors.Is(err, storage.ErrInvalidFeedback):
		return mcpErrorResult("invalid_feedback", "Feedback input is invalid.", nil)
	case errors.Is(err, storage.ErrFeedbackUnavailable), errors.Is(err, storage.ErrNotFound):
		return mcpErrorResult("feedback_unavailable", "The artifact, retained revision, thread or comment is unavailable.", nil)
	case errors.Is(err, storage.ErrFeedbackConflict):
		return mcpErrorResult("idempotency_conflict", "The operation_id is already bound to a different intent.", nil)
	case errors.Is(err, storage.ErrFeedbackVersion):
		return mcpErrorResult("stale_version", "The expected thread version does not match.", nil)
	case errors.Is(err, storage.ErrFeedbackState):
		return mcpErrorResult("state_conflict", "The requested thread state is already current.", nil)
	case errors.Is(err, storage.ErrStoredProjectionUnavailable):
		return mcpErrorResult("stored_projection_unavailable", "Trusted stored-text validation is unavailable.", nil)
	case errors.Is(err, storage.ErrRevisionStorageUnavailable):
		return mcpStructuredError("Revision storage is unavailable; retry after storage recovers.", map[string]any{
			"code": "feedback_storage_unavailable", "message": "revision storage is unavailable",
			"http_status": http.StatusServiceUnavailable, "retry_after_seconds": 2,
		}, nil)
	default:
		return toolStorageError(err)
	}
}
