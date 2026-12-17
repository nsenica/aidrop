package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"aidrop/internal/storage"
)

const (
	discussionSchemaVersion = 2
	discussionPageDefault   = 10
	discussionPageMax       = 50
	discussionPreviewMax    = 2
	discussionTargetBytes   = 8 << 10
	discussionPageHardLimit = 16 << 10
	discussionCursorMax     = 128
	discussionCursorSize    = 58
)

const (
	discussionCursorSnapshot   byte = 1
	discussionCursorDelta      byte = 2
	discussionCursorCheckpoint byte = 3
)

type discussionQuery struct {
	limit       int
	targetBytes int
	cursor      string
}

type deltaQuery struct {
	after       uint64
	afterSet    bool
	limit       int
	targetBytes int
	cursor      string
}

type discussionCursor struct {
	kind            byte
	artifactID      string
	scope           [16]byte
	snapshotVersion uint64
	watermark       uint64
	lastSequence    uint64
}

type feedbackCommentPreview struct {
	ThreadID    string                      `json:"thread_id"`
	CommentID   string                      `json:"comment_id"`
	RevisionID  string                      `json:"revision_id"`
	Sequence    uint64                      `json:"sequence"`
	Body        string                      `json:"body"`
	Attribution storage.FeedbackAttribution `json:"attribution"`
}

type discussionActivity struct {
	Sequence      uint64                 `json:"sequence"`
	ArtifactID    string                 `json:"artifact_id"`
	RevisionID    string                 `json:"revision_id"`
	ThreadID      string                 `json:"thread_id"`
	CommentID     string                 `json:"comment_id,omitempty"`
	Action        storage.FeedbackAction `json:"action"`
	State         storage.FeedbackState  `json:"state"`
	ThreadVersion uint64                 `json:"thread_version"`
	storage.FeedbackAttribution
}

type discussionThreadResponse struct {
	Thread             storage.FeedbackThread      `json:"thread"`
	CreatedBy          storage.FeedbackAttribution `json:"created_by"`
	CommentCount       int                         `json:"comment_count"`
	ReplyCount         int                         `json:"reply_count"`
	RecentActivity     discussionActivity          `json:"recent_activity"`
	Preview            []feedbackCommentPreview    `json:"preview"`
	PreviewTruncated   bool                        `json:"preview_truncated"`
	CommentsNextCursor string                      `json:"comments_next_cursor,omitempty"`
}

type discussionPageResponse struct {
	SchemaVersion   int                        `json:"schema_version"`
	ArtifactID      string                     `json:"artifact_id"`
	SnapshotVersion uint64                     `json:"snapshot_version"`
	Watermark       uint64                     `json:"watermark"`
	TargetBytes     int                        `json:"target_bytes"`
	Summary         feedbackSummaryResponse    `json:"summary"`
	Threads         []discussionThreadResponse `json:"threads"`
	Complete        bool                       `json:"complete"`
	Partial         bool                       `json:"partial"`
	NextCursor      string                     `json:"next_cursor,omitempty"`
	EventsCursor    string                     `json:"events_cursor,omitempty"`
}

type feedbackDeltaPageResponse struct {
	SchemaVersion        int                     `json:"schema_version"`
	ArtifactID           string                  `json:"artifact_id"`
	AfterSequence        uint64                  `json:"after_sequence"`
	Watermark            uint64                  `json:"watermark"`
	CurrentVersion       uint64                  `json:"current_version"`
	LastSequence         uint64                  `json:"last_sequence"`
	TargetBytes          int                     `json:"target_bytes"`
	Events               []storage.FeedbackEvent `json:"events"`
	Complete             bool                    `json:"complete"`
	Partial              bool                    `json:"partial"`
	NewerEventsAvailable bool                    `json:"newer_events_available"`
	NextCursor           string                  `json:"next_cursor,omitempty"`
	CheckpointCursor     string                  `json:"checkpoint_cursor,omitempty"`
}

type discussionThreadBuilder struct {
	thread         storage.FeedbackThread
	createdBy      storage.FeedbackAttribution
	commentCount   int
	replyCount     int
	recentActivity storage.FeedbackEvent
	preview        []feedbackCommentPreview
}

func (b *discussionThreadBuilder) response(artifactID string, snapshotVersion uint64) (discussionThreadResponse, error) {
	event := b.recentActivity
	item := discussionThreadResponse{
		Thread: publicFeedbackThread(b.thread), CreatedBy: b.createdBy,
		CommentCount: b.commentCount, ReplyCount: b.replyCount,
		RecentActivity: discussionActivity{
			Sequence: event.Sequence, ArtifactID: event.ArtifactID, RevisionID: event.RevisionID,
			ThreadID: event.ThreadID, CommentID: event.CommentID, Action: event.Action,
			State: event.State, ThreadVersion: event.ThreadVersion, FeedbackAttribution: event.FeedbackAttribution,
		},
		Preview: b.preview, PreviewTruncated: b.commentCount > len(b.preview),
	}
	if item.PreviewTruncated {
		if err := setCommentsContinuation(&item, artifactID, snapshotVersion); err != nil {
			return discussionThreadResponse{}, err
		}
	}
	return item, nil
}

func feedbackReadContextError(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return feedbackError(http.StatusServiceUnavailable, "feedback_timeout", "bounded feedback work expired before a complete result was available")
	}
	return nil
}

func setCommentsContinuation(item *discussionThreadResponse, artifactID string, snapshotVersion uint64) error {
	lastSequence := uint64(0)
	if len(item.Preview) > 0 {
		lastSequence = item.Preview[len(item.Preview)-1].Sequence
	}
	cursor, err := encodeFeedbackCursor(feedbackCursor{
		View: "comments", ArtifactID: artifactID, RevisionID: item.Thread.RevisionID,
		ThreadID: item.Thread.ID, Limit: feedbackPageDefault, SnapshotVersion: snapshotVersion, LastSequence: lastSequence,
	})
	if err != nil {
		return err
	}
	item.CommentsNextCursor = cursor
	return nil
}

func trimDiscussionPreview(item *discussionThreadResponse, artifactID string, snapshotVersion uint64) error {
	item.Preview = item.Preview[:len(item.Preview)-1]
	item.PreviewTruncated = true
	return setCommentsContinuation(item, artifactID, snapshotVersion)
}

func parseDiscussionQuery(r *http.Request) (discussionQuery, error) {
	values, err := parseBoundedFeedbackQuery(r)
	if err != nil {
		return discussionQuery{}, err
	}
	if err := validateQueryNames(values, "limit", "target_bytes", "cursor"); err != nil {
		return discussionQuery{}, err
	}
	query := discussionQuery{limit: discussionPageDefault, targetBytes: discussionTargetBytes}
	if raw := oneQueryValue(values, "limit"); raw != "" {
		query.limit, err = parseCanonicalBoundedInt(raw, 1, discussionPageMax, "limit")
		if err != nil {
			return discussionQuery{}, err
		}
	}
	if raw := oneQueryValue(values, "target_bytes"); raw != "" {
		query.targetBytes, err = parseCanonicalBoundedInt(raw, 1024, discussionPageHardLimit, "target_bytes")
		if err != nil {
			return discussionQuery{}, err
		}
	}
	query.cursor = oneQueryValue(values, "cursor")
	if err := validateDiscussionCursorText(query.cursor); err != nil {
		return discussionQuery{}, err
	}
	return query, nil
}

func parseDeltaQuery(r *http.Request) (deltaQuery, error) {
	values, err := parseBoundedFeedbackQuery(r)
	if err != nil {
		return deltaQuery{}, err
	}
	if err := validateQueryNames(values, "after", "limit", "target_bytes", "cursor"); err != nil {
		return deltaQuery{}, err
	}
	query := deltaQuery{limit: discussionPageMax, targetBytes: discussionTargetBytes}
	if raw, found := values["after"]; found {
		if len(raw) != 1 || raw[0] == "" {
			return deltaQuery{}, feedbackError(http.StatusBadRequest, "invalid_query", "after must occur once as a canonical non-negative sequence")
		}
		query.afterSet = true
		query.after, err = strconv.ParseUint(raw[0], 10, 64)
		if err != nil || strconv.FormatUint(query.after, 10) != raw[0] {
			return deltaQuery{}, feedbackError(http.StatusBadRequest, "invalid_query", "after must be a canonical non-negative sequence")
		}
	}
	if raw := oneQueryValue(values, "limit"); raw != "" {
		query.limit, err = parseCanonicalBoundedInt(raw, 1, discussionPageMax, "limit")
		if err != nil {
			return deltaQuery{}, err
		}
	}
	if raw := oneQueryValue(values, "target_bytes"); raw != "" {
		query.targetBytes, err = parseCanonicalBoundedInt(raw, 1024, discussionPageHardLimit, "target_bytes")
		if err != nil {
			return deltaQuery{}, err
		}
	}
	query.cursor = oneQueryValue(values, "cursor")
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

func parseBoundedFeedbackQuery(r *http.Request) (url.Values, error) {
	if len(r.URL.RawQuery) > feedbackQueryLimit {
		return nil, feedbackError(http.StatusBadRequest, "invalid_query", "raw query exceeds 1024 bytes")
	}
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, feedbackError(http.StatusBadRequest, "invalid_query", "query string is malformed")
	}
	return values, nil
}

func validateQueryNames(values url.Values, allowed ...string) error {
	allowedSet := make(map[string]struct{}, len(allowed))
	for _, key := range allowed {
		allowedSet[key] = struct{}{}
	}
	for key, entries := range values {
		if _, ok := allowedSet[key]; !ok || len(entries) != 1 || entries[0] == "" {
			return feedbackError(http.StatusBadRequest, "invalid_query", "unknown, duplicate or blank query parameter")
		}
	}
	return nil
}

func oneQueryValue(values url.Values, key string) string {
	entries := values[key]
	if len(entries) != 1 {
		return ""
	}
	return entries[0]
}

func parseCanonicalBoundedInt(value string, minimum, maximum int, field string) (int, error) {
	n, err := strconv.Atoi(value)
	if err != nil || strconv.Itoa(n) != value || n < minimum || n > maximum {
		return 0, feedbackError(http.StatusBadRequest, "invalid_query", fmt.Sprintf("%s must be a canonical decimal from %d through %d", field, minimum, maximum))
	}
	return n, nil
}

func validateDiscussionCursorText(value string) error {
	if value == "" {
		return nil
	}
	if len(value) > discussionCursorMax {
		return feedbackError(http.StatusBadRequest, "invalid_cursor", "cursor exceeds 128 unpadded base64url characters")
	}
	for _, char := range value {
		if !(char >= 'A' && char <= 'Z' || char >= 'a' && char <= 'z' || char >= '0' && char <= '9' || char == '_' || char == '-') {
			return feedbackError(http.StatusBadRequest, "invalid_cursor", "cursor is not unpadded base64url")
		}
	}
	return nil
}

func discussionScope(kind byte, limit, targetBytes int) [16]byte {
	name := "snapshot"
	if kind == discussionCursorDelta {
		name = "deltas"
	}
	value := fmt.Sprintf("aidrop-feedback-cursor|schema=%d|kind=%s|limit=%d|target_bytes=%d|preview=%d", discussionSchemaVersion, name, limit, targetBytes, discussionPreviewMax)
	digest := sha256.Sum256([]byte(value))
	var scope [16]byte
	copy(scope[:], digest[:len(scope)])
	return scope
}

func discussionCheckpointScope() [16]byte {
	digest := sha256.Sum256([]byte(fmt.Sprintf("aidrop-feedback-cursor|schema=%d|kind=checkpoint", discussionSchemaVersion)))
	var scope [16]byte
	copy(scope[:], digest[:len(scope)])
	return scope
}

func encodeDiscussionCheckpoint(artifactID string, sequence uint64) (string, error) {
	return encodeDiscussionCursor(discussionCursor{
		kind: discussionCursorCheckpoint, artifactID: artifactID, scope: discussionCheckpointScope(),
		lastSequence: sequence,
	})
}

func encodeDiscussionCursor(cursor discussionCursor) (string, error) {
	if !storage.ValidRevisionID(cursor.artifactID) ||
		(cursor.kind != discussionCursorSnapshot && cursor.kind != discussionCursorDelta && cursor.kind != discussionCursorCheckpoint) ||
		(cursor.kind == discussionCursorSnapshot && (cursor.snapshotVersion == 0 || cursor.watermark != 0 || cursor.lastSequence == 0 || cursor.lastSequence > cursor.snapshotVersion)) ||
		(cursor.kind == discussionCursorDelta && (cursor.snapshotVersion != 0 || cursor.watermark == 0 || cursor.lastSequence == 0 || cursor.lastSequence > cursor.watermark)) ||
		(cursor.kind == discussionCursorCheckpoint && (cursor.snapshotVersion != 0 || cursor.watermark != 0)) {
		return "", feedbackError(http.StatusInternalServerError, "invalid_feedback_cursor", "synchronization cursor fields are invalid")
	}
	body := make([]byte, discussionCursorSize)
	body[0], body[1] = discussionSchemaVersion, cursor.kind
	if _, err := hex.Decode(body[2:18], []byte(cursor.artifactID)); err != nil {
		return "", err
	}
	copy(body[18:34], cursor.scope[:])
	binary.BigEndian.PutUint64(body[34:42], cursor.snapshotVersion)
	binary.BigEndian.PutUint64(body[42:50], cursor.watermark)
	binary.BigEndian.PutUint64(body[50:58], cursor.lastSequence)
	encoded := base64.RawURLEncoding.EncodeToString(body)
	if len(encoded) > discussionCursorMax {
		return "", feedbackError(http.StatusInternalServerError, "invalid_feedback_cursor", "synchronization cursor exceeds its published bound")
	}
	return encoded, nil
}

func decodeDiscussionCursor(value string) (*discussionCursor, error) {
	if value == "" {
		return nil, nil
	}
	if err := validateDiscussionCursorText(value); err != nil {
		return nil, err
	}
	body, err := base64.RawURLEncoding.Strict().DecodeString(value)
	if err != nil || base64.RawURLEncoding.EncodeToString(body) != value || len(body) != discussionCursorSize ||
		body[0] != discussionSchemaVersion || (body[1] != discussionCursorSnapshot && body[1] != discussionCursorDelta && body[1] != discussionCursorCheckpoint) {
		return nil, feedbackError(http.StatusBadRequest, "invalid_cursor", "synchronization cursor is malformed or has an unsupported schema")
	}
	cursor := &discussionCursor{
		kind: body[1], artifactID: hex.EncodeToString(body[2:18]),
		snapshotVersion: binary.BigEndian.Uint64(body[34:42]),
		watermark:       binary.BigEndian.Uint64(body[42:50]),
		lastSequence:    binary.BigEndian.Uint64(body[50:58]),
	}
	copy(cursor.scope[:], body[18:34])
	if (cursor.kind == discussionCursorSnapshot && (cursor.snapshotVersion == 0 || cursor.watermark != 0 || cursor.lastSequence == 0 || cursor.lastSequence > cursor.snapshotVersion)) ||
		(cursor.kind == discussionCursorDelta && (cursor.snapshotVersion != 0 || cursor.watermark == 0 || cursor.lastSequence == 0 || cursor.lastSequence > cursor.watermark)) ||
		(cursor.kind == discussionCursorCheckpoint && (cursor.snapshotVersion != 0 || cursor.watermark != 0)) {
		return nil, feedbackError(http.StatusBadRequest, "invalid_cursor", "synchronization cursor fields do not match the published schema")
	}
	return cursor, nil
}

func (s *server) feedbackDiscussions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return
	}
	query, err := parseDiscussionQuery(r)
	if err != nil {
		writeFeedbackError(w, err, "")
		return
	}
	cursor, err := decodeDiscussionCursor(query.cursor)
	if err != nil {
		writeFeedbackError(w, err, "")
		return
	}
	project, artifact := r.PathValue("project"), r.PathValue("artifact")
	if err := validateFeedbackPath(project, artifact); err != nil {
		writeFeedbackError(w, err, "")
		return
	}
	output, err, completed := runFeedbackWork(w, r, "", false, func() (feedbackReadOutput, error) {
		readCtx, cancel := feedbackRequestReadContext(r)
		defer cancel()
		state, err := s.loadBoundedFeedbackReadState(readCtx, project, artifact)
		if err != nil {
			return feedbackReadOutput{}, err
		}
		scope := discussionScope(discussionCursorSnapshot, query.limit, query.targetBytes)
		after := uint64(0)
		if cursor != nil {
			if cursor.kind != discussionCursorSnapshot || cursor.scope != scope {
				return feedbackReadOutput{}, feedbackError(http.StatusBadRequest, "invalid_cursor", "cursor belongs to a different endpoint, schema or query")
			}
			if cursor.artifactID != state.identity.ArtifactID || cursor.snapshotVersion != state.view.Version() {
				return feedbackReadOutput{}, feedbackError(http.StatusConflict, "restart_required", "feedback changed or the artifact was recreated; restart discovery from the first page")
			}
			event, ok := state.view.Event(cursor.lastSequence)
			if !ok || event.Action != storage.FeedbackCreated {
				return feedbackReadOutput{}, feedbackError(http.StatusBadRequest, "invalid_cursor", "snapshot cursor does not end at a delivered thread")
			}
			after = cursor.lastSequence
		}
		_, body, err := buildDiscussionPage(readCtx, state.view, state.identity.ArtifactID, query, after, scope)
		if err != nil {
			return feedbackReadOutput{}, err
		}
		representation := fmt.Sprintf("discussions|schema=%d|limit=%d|target=%d|cursor=%s", discussionSchemaVersion, query.limit, query.targetBytes, query.cursor)
		return feedbackReadOutput{body: body, version: state.view.Version(), etag: feedbackETag("discussions", state.identity.ArtifactID, state.view.Version(), representation)}, nil
	})
	if !completed {
		return
	}
	if err != nil {
		writeFeedbackError(w, err, "")
		return
	}
	writeFeedbackReadOutput(w, output)
}

func buildDiscussionPage(ctx context.Context, view *storage.FeedbackView, artifactID string, query discussionQuery, after uint64, scope [16]byte) (discussionPageResponse, []byte, error) {
	page := discussionPageResponse{
		SchemaVersion: discussionSchemaVersion, ArtifactID: artifactID,
		SnapshotVersion: view.Version(), Watermark: view.Version(), TargetBytes: query.targetBytes,
		Threads: make([]discussionThreadResponse, 0, query.limit),
		Summary: feedbackSummaryResponse{ArtifactID: artifactID, Version: view.Version()},
	}
	builders := make(map[string]*discussionThreadBuilder, query.limit)
	order := make([]string, 0, query.limit)
	sequences := make([]uint64, 0, query.limit)
	more := false

	// Summary, page selection and selected-thread previews share one pass over
	// the already validated committed event snapshot. Response memory is bounded
	// by the page limit and two preview comments per selected thread.
	for sequence := uint64(1); sequence <= view.Version(); sequence++ {
		if sequence&255 == 1 {
			if err := feedbackReadContextError(ctx); err != nil {
				return discussionPageResponse{}, nil, err
			}
		}
		event, ok := view.Event(sequence)
		if !ok {
			continue
		}
		if event.Action == storage.FeedbackCreated {
			thread, found := view.Thread(event.ThreadID)
			if !found {
				return discussionPageResponse{}, nil, feedbackError(http.StatusInternalServerError, "internal_error", "committed discussion event has no thread")
			}
			page.Summary.ThreadCount++
			switch thread.State {
			case storage.FeedbackStateOpen:
				page.Summary.OpenThreadCount++
			case storage.FeedbackStateResolved:
				page.Summary.ResolvedThreadCount++
			}
			if sequence > after {
				if len(order) < query.limit {
					builders[event.ThreadID] = &discussionThreadBuilder{
						thread: thread, createdBy: event.FeedbackAttribution,
						preview: make([]feedbackCommentPreview, 0, discussionPreviewMax),
					}
					order = append(order, event.ThreadID)
					sequences = append(sequences, sequence)
				} else {
					more = true
				}
			}
		}
		if (event.Action == storage.FeedbackCreated || event.Action == storage.FeedbackReplied) && !event.Deleted {
			page.Summary.CommentCount++
		}
		builder := builders[event.ThreadID]
		if builder == nil {
			continue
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
		comment, found := view.Comment(event.CommentID)
		if !found || comment.Body == nil {
			continue
		}
		builder.preview = append(builder.preview, feedbackCommentPreview{
			ThreadID: event.ThreadID, CommentID: event.CommentID, RevisionID: event.RevisionID,
			Sequence: event.Sequence, Body: *comment.Body, Attribution: event.FeedbackAttribution,
		})
	}

	for _, threadID := range order {
		item, err := builders[threadID].response(artifactID, page.SnapshotVersion)
		if err != nil {
			return discussionPageResponse{}, nil, err
		}
		page.Threads = append(page.Threads, item)
	}

	return fitDiscussionPage(ctx, page, sequences, more, scope)
}

func fitDiscussionPage(ctx context.Context, page discussionPageResponse, sequences []uint64, more bool, scope [16]byte) (discussionPageResponse, []byte, error) {
	if err := feedbackReadContextError(ctx); err != nil {
		return discussionPageResponse{}, nil, err
	}
	if len(page.Threads) == 0 {
		return marshalDiscussionPage(page, 0, scope)
	}

	var delivered discussionPageResponse
	var body []byte
	for i := range page.Threads {
		if err := feedbackReadContextError(ctx); err != nil {
			return discussionPageResponse{}, nil, err
		}
		candidate := page
		candidate.Threads = page.Threads[:i+1]
		var nextAfter uint64
		if more || i+1 < len(page.Threads) {
			nextAfter = sequences[i]
		}
		candidate, encoded, err := marshalDiscussionPage(candidate, nextAfter, scope)
		if err != nil {
			return discussionPageResponse{}, nil, err
		}
		// Keep the previews already delivered on the fitting prefix. Only trim
		// when the first card alone would prevent this page from advancing.
		if i > 0 && len(encoded) > page.TargetBytes {
			break
		}
		for len(encoded) > discussionPageHardLimit {
			item := &candidate.Threads[i]
			if len(item.Preview) == 0 {
				return discussionPageResponse{}, nil, feedbackError(http.StatusRequestEntityTooLarge, "feedback_page_item_too_large", "one discussion record without previews exceeds the 16 KiB hard page limit")
			}
			if err := trimDiscussionPreview(item, page.ArtifactID, page.SnapshotVersion); err != nil {
				return discussionPageResponse{}, nil, err
			}
			encoded, err = json.Marshal(candidate)
			if err != nil {
				return discussionPageResponse{}, nil, err
			}
		}
		delivered, body = candidate, encoded
	}
	return delivered, body, nil
}

func marshalDiscussionPage(page discussionPageResponse, nextAfter uint64, scope [16]byte) (discussionPageResponse, []byte, error) {
	page.Partial, page.Complete = nextAfter != 0, nextAfter == 0
	var err error
	if page.Partial {
		page.NextCursor, err = encodeDiscussionCursor(discussionCursor{
			kind: discussionCursorSnapshot, artifactID: page.ArtifactID, scope: scope,
			snapshotVersion: page.SnapshotVersion, lastSequence: nextAfter,
		})
	} else {
		page.EventsCursor, err = encodeDiscussionCheckpoint(page.ArtifactID, page.SnapshotVersion)
	}
	if err != nil {
		return discussionPageResponse{}, nil, err
	}
	body, err := json.Marshal(page)
	return page, body, err
}

func (s *server) feedbackDeltas(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return
	}
	query, err := parseDeltaQuery(r)
	if err != nil {
		writeFeedbackError(w, err, "")
		return
	}
	cursor, err := decodeDiscussionCursor(query.cursor)
	if err != nil {
		writeFeedbackError(w, err, "")
		return
	}
	project, artifact := r.PathValue("project"), r.PathValue("artifact")
	if err := validateFeedbackPath(project, artifact); err != nil {
		writeFeedbackError(w, err, "")
		return
	}
	output, err, completed := runFeedbackWork(w, r, "", false, func() (feedbackReadOutput, error) {
		readCtx, cancel := feedbackRequestReadContext(r)
		defer cancel()
		state, err := s.loadBoundedFeedbackReadState(readCtx, project, artifact)
		if err != nil {
			return feedbackReadOutput{}, err
		}
		scope := discussionScope(discussionCursorDelta, query.limit, query.targetBytes)
		after, watermark := query.after, state.view.Version()
		if cursor != nil {
			if cursor.kind == discussionCursorCheckpoint {
				if cursor.scope != discussionCheckpointScope() {
					return feedbackReadOutput{}, feedbackError(http.StatusBadRequest, "invalid_cursor", "checkpoint cursor belongs to a different schema or endpoint")
				}
				if cursor.artifactID != state.identity.ArtifactID || cursor.lastSequence > state.view.Version() {
					return feedbackReadOutput{}, feedbackError(http.StatusConflict, "restart_required", "the artifact identity or committed sequence no longer reaches this checkpoint")
				}
				if cursor.lastSequence > 0 {
					if _, ok := state.view.Event(cursor.lastSequence); !ok {
						return feedbackReadOutput{}, feedbackError(http.StatusConflict, "restart_required", "the committed event sequence no longer reaches this checkpoint")
					}
				}
				after, watermark = cursor.lastSequence, state.view.Version()
			} else if cursor.kind == discussionCursorDelta {
				if cursor.scope != scope {
					return feedbackReadOutput{}, feedbackError(http.StatusBadRequest, "invalid_cursor", "cursor belongs to a different endpoint, schema or query")
				}
				if cursor.artifactID != state.identity.ArtifactID || cursor.watermark > state.view.Version() || cursor.lastSequence > state.view.Version() {
					return feedbackReadOutput{}, feedbackError(http.StatusConflict, "restart_required", "the artifact identity or committed sequence no longer reaches this delta cursor")
				}
				if _, ok := state.view.Event(cursor.lastSequence); !ok {
					return feedbackReadOutput{}, feedbackError(http.StatusConflict, "restart_required", "the committed event sequence no longer reaches this delta cursor")
				}
				after, watermark = cursor.lastSequence, cursor.watermark
			} else {
				return feedbackReadOutput{}, feedbackError(http.StatusBadRequest, "invalid_cursor", "cursor belongs to a different endpoint, schema or query")
			}
		}
		if after > state.view.Version() || after > watermark {
			return feedbackReadOutput{}, feedbackError(http.StatusBadRequest, "invalid_cursor", "after sequence exceeds the committed watermark")
		}
		_, body, err := buildFeedbackDeltaPage(readCtx, state.view, state.identity.ArtifactID, after, watermark, query, scope)
		if err != nil {
			return feedbackReadOutput{}, err
		}
		representation := fmt.Sprintf("deltas|schema=%d|limit=%d|target=%d|watermark=%d|after=%d|cursor=%s", discussionSchemaVersion, query.limit, query.targetBytes, watermark, after, query.cursor)
		return feedbackReadOutput{body: body, version: state.view.Version(), etag: feedbackETag("deltas", state.identity.ArtifactID, state.view.Version(), representation)}, nil
	})
	if !completed {
		return
	}
	if err != nil {
		writeFeedbackError(w, err, "")
		return
	}
	writeFeedbackReadOutput(w, output)
}

func buildFeedbackDeltaPage(ctx context.Context, view *storage.FeedbackView, artifactID string, after, watermark uint64, query deltaQuery, scope [16]byte) (feedbackDeltaPageResponse, []byte, error) {
	if err := feedbackReadContextError(ctx); err != nil {
		return feedbackDeltaPageResponse{}, nil, err
	}
	page := feedbackDeltaPageResponse{
		SchemaVersion: discussionSchemaVersion, ArtifactID: artifactID,
		AfterSequence: after, Watermark: watermark, CurrentVersion: view.Version(),
		LastSequence: after, TargetBytes: query.targetBytes,
		Events:               make([]storage.FeedbackEvent, 0, query.limit),
		NewerEventsAvailable: view.Version() > watermark,
	}
	for sequence := after + 1; sequence <= watermark; sequence++ {
		if (sequence-after)&255 == 0 {
			if err := feedbackReadContextError(ctx); err != nil {
				return feedbackDeltaPageResponse{}, nil, err
			}
		}
		event, ok := view.Event(sequence)
		if !ok {
			return feedbackDeltaPageResponse{}, nil, feedbackError(http.StatusConflict, "restart_required", "the committed event sequence has a gap; restart discovery")
		}
		// A later deletion retires a comment body in storage and marks its
		// original event. Deltas remain immutable by carrying the deletion only
		// in the later delete_comment event.
		event.Deleted = false
		event = publicFeedbackEvent(event)
		candidate := append(append([]storage.FeedbackEvent(nil), page.Events...), event)
		candidatePage := page
		candidatePage.Events = candidate
		candidatePage.LastSequence = sequence
		candidatePage.Partial = sequence < watermark
		candidatePage.Complete = !candidatePage.Partial
		candidatePage.NextCursor = ""
		if candidatePage.Partial {
			cursor, err := encodeDiscussionCursor(discussionCursor{
				kind: discussionCursorDelta, artifactID: artifactID, scope: scope,
				watermark: watermark, lastSequence: sequence,
			})
			if err != nil {
				return feedbackDeltaPageResponse{}, nil, err
			}
			candidatePage.NextCursor = cursor
		} else {
			cursor, err := encodeDiscussionCheckpoint(artifactID, watermark)
			if err != nil {
				return feedbackDeltaPageResponse{}, nil, err
			}
			candidatePage.CheckpointCursor = cursor
		}
		body, err := json.Marshal(candidatePage)
		if err != nil {
			return feedbackDeltaPageResponse{}, nil, err
		}
		if len(body) > query.targetBytes && len(page.Events) > 0 || len(page.Events) >= query.limit {
			page.Partial, page.Complete = true, false
			cursor, err := encodeDiscussionCursor(discussionCursor{
				kind: discussionCursorDelta, artifactID: artifactID, scope: scope,
				watermark: watermark, lastSequence: page.LastSequence,
			})
			if err != nil {
				return feedbackDeltaPageResponse{}, nil, err
			}
			page.NextCursor = cursor
			return marshalDeltaPage(page)
		}
		if len(body) > discussionPageHardLimit {
			return feedbackDeltaPageResponse{}, nil, feedbackError(http.StatusRequestEntityTooLarge, "feedback_page_item_too_large", "one whole event exceeds the 16 KiB hard page limit")
		}
		page.Events = candidate
		page.LastSequence = sequence
		if len(page.Events) >= query.limit && sequence < watermark {
			page.Partial, page.Complete = true, false
			cursor, err := encodeDiscussionCursor(discussionCursor{
				kind: discussionCursorDelta, artifactID: artifactID, scope: scope,
				watermark: watermark, lastSequence: sequence,
			})
			if err != nil {
				return feedbackDeltaPageResponse{}, nil, err
			}
			page.NextCursor = cursor
			return marshalDeltaPage(page)
		}
	}
	page.Complete, page.Partial = page.LastSequence == watermark, page.LastSequence != watermark
	if page.Partial {
		cursor, err := encodeDiscussionCursor(discussionCursor{
			kind: discussionCursorDelta, artifactID: artifactID, scope: scope,
			watermark: watermark, lastSequence: page.LastSequence,
		})
		if err != nil {
			return feedbackDeltaPageResponse{}, nil, err
		}
		page.NextCursor = cursor
	} else {
		cursor, err := encodeDiscussionCheckpoint(artifactID, watermark)
		if err != nil {
			return feedbackDeltaPageResponse{}, nil, err
		}
		page.CheckpointCursor = cursor
	}
	return marshalDeltaPage(page)
}

func marshalDeltaPage(page feedbackDeltaPageResponse) (feedbackDeltaPageResponse, []byte, error) {
	body, err := json.Marshal(page)
	if err != nil {
		return feedbackDeltaPageResponse{}, nil, err
	}
	if len(body) > discussionPageHardLimit {
		return feedbackDeltaPageResponse{}, nil, feedbackError(http.StatusRequestEntityTooLarge, "feedback_page_item_too_large", "a whole delta page exceeds the 16 KiB hard page limit")
	}
	return page, body, nil
}
