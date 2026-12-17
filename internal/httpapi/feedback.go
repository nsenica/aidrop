package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"aidrop/internal/config"
	"aidrop/internal/htmlprojection"
	"aidrop/internal/mdview"
	"aidrop/internal/storage"
)

const (
	feedbackRawBodyLimit      = 8 << 10
	feedbackAnchorLimit       = 2 << 10
	feedbackQueryLimit        = 1 << 10
	feedbackCursorLimit       = 256
	feedbackPageLimit         = 64 << 10
	feedbackPageDefault       = 50
	feedbackPageMax           = 100
	feedbackActiveLimit       = 4
	feedbackQueueLimit        = 8
	feedbackQueueWait         = 2 * time.Second
	feedbackRetryAfter        = "2"
	feedbackCursorV2Size      = 68
	feedbackReadMetadataLimit = 1 << 20
	feedbackReadSnapshotLimit = 8 << 20
	feedbackReadRevisionLimit = 16384
	feedbackReadThreadLimit   = 20000
	feedbackReadEventLimit    = 20000
)

var feedbackBudget = 5 * time.Second

var feedbackReadLimits = storage.FeedbackReadLimits{
	MaxMetadataBytes: feedbackReadMetadataLimit,
	MaxSnapshotBytes: feedbackReadSnapshotLimit,
	MaxRevisions:     feedbackReadRevisionLimit,
	MaxThreads:       feedbackReadThreadLimit,
	MaxEvents:        feedbackReadEventLimit,
}

const (
	feedbackRESTBase       = "/api/v1/review/projects/{project}/artifacts/{artifact}"
	feedbackViewerBase     = "/_aidrop/review/projects/{project}/artifacts/{artifact}"
	feedbackManagementBase = "/api/v1/projects/{project}/artifacts/{artifact}/feedback/threads/{thread}"
)

var processFeedbackGate = newFeedbackGate()

type feedbackGate struct {
	slots   chan struct{}
	mu      sync.Mutex
	waiting int
}

func newFeedbackGate() *feedbackGate {
	return &feedbackGate{slots: make(chan struct{}, feedbackActiveLimit)}
}

func (g *feedbackGate) acquire(deadline time.Time) (func(), bool) {
	return g.acquireContext(context.Background(), deadline)
}

func (g *feedbackGate) acquireContext(ctx context.Context, deadline time.Time) (func(), bool) {
	if time.Until(deadline) <= 0 || ctx.Err() != nil {
		return nil, false
	}
	select {
	case g.slots <- struct{}{}:
		return func() { <-g.slots }, true
	default:
	}

	g.mu.Lock()
	if g.waiting >= feedbackQueueLimit {
		g.mu.Unlock()
		return nil, false
	}
	g.waiting++
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		g.waiting--
		g.mu.Unlock()
	}()

	wait := min(feedbackQueueWait, time.Until(deadline))
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case g.slots <- struct{}{}:
		return func() { <-g.slots }, true
	case <-timer.C:
		return nil, false
	case <-ctx.Done():
		return nil, false
	}
}

type feedbackLease struct {
	mu       sync.Mutex
	refs     int
	released bool
	release  func()
}

func newFeedbackLease(release func()) *feedbackLease {
	return &feedbackLease{refs: 1, release: release}
}

func (l *feedbackLease) retain() {
	l.mu.Lock()
	l.refs++
	l.mu.Unlock()
}

func (l *feedbackLease) done() {
	l.mu.Lock()
	l.refs--
	release := l.refs == 0 && !l.released
	if release {
		l.released = true
	}
	l.mu.Unlock()
	if release {
		l.release()
	}
}

type feedbackRequestKey struct{}

type feedbackRequestState struct {
	deadline time.Time
	lease    *feedbackLease
}

type feedbackRequestBody struct {
	io.ReadCloser
	complete bool
}

func (b *feedbackRequestBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if errors.Is(err, io.EOF) {
		b.complete = true
	}
	return n, err
}

func feedbackState(r *http.Request) (*feedbackRequestState, bool) {
	state, ok := r.Context().Value(feedbackRequestKey{}).(*feedbackRequestState)
	return state, ok
}

func (s *server) registerFeedbackRoutes(mux *http.ServeMux) {
	register := func(path, methods, headers string, handler http.HandlerFunc) {
		policy := corsPolicy{
			methods: methods, methodSet: tokenSet(strings.Split(methods, ", ")...),
			headers: headers, headerSet: tokenSet(strings.Split(strings.ToLower(headers), ", ")...),
			expose: "ETag, X-AI-Drop-Feedback-Version, Retry-After",
		}
		mux.Handle(path, s.feedbackResponseBudget(s.feedbackCORS(s.feedbackAdmission(handler), policy)))
	}

	register(feedbackRESTBase+"/schema", http.MethodGet, "Content-Type", s.feedbackSchema)
	for _, spec := range originalOperationSpecs {
		register(feedbackRESTBase+spec.path, http.MethodGet, "Content-Type", s.originalREST(spec.op))
	}
	register(feedbackRESTBase+"/summary", http.MethodGet, "Content-Type", s.feedbackSummary)
	register(feedbackRESTBase+"/discussions", http.MethodGet, "Content-Type", s.feedbackDiscussions)
	register(feedbackRESTBase+"/events", http.MethodGet, "Content-Type", s.feedbackDeltas)
	register(feedbackRESTBase+"/threads", http.MethodGet, "Content-Type", s.feedbackThreads)
	register(feedbackRESTBase+"/threads/{thread}", http.MethodGet, "Content-Type", s.feedbackThread)
	register(feedbackRESTBase+"/threads/{thread}/comments", "GET, POST", "Content-Type", s.feedbackComments)
	register(feedbackRESTBase+"/threads/{thread}/events", http.MethodGet, "Content-Type", s.feedbackEvents)
	register(feedbackRESTBase+"/feedback", http.MethodPost, "Content-Type", s.feedbackCreateREST)
	register(feedbackViewerBase+"/feedback", http.MethodPost, "Content-Type", s.feedbackCreateWeb)
	register(feedbackViewerBase+"/threads/{thread}/comments", http.MethodPost, "Content-Type", s.feedbackReplyWeb)

	threadPolicy := corsPolicy{
		methods: http.MethodPatch, methodSet: tokenSet(http.MethodPatch),
		headers: "Authorization, Content-Type", headerSet: tokenSet("authorization", "content-type"),
		expose: "ETag, X-AI-Drop-Feedback-Version, Retry-After",
	}
	commentPolicy := corsPolicy{
		methods: http.MethodPost, methodSet: tokenSet(http.MethodPost),
		headers: "Authorization, Content-Type", headerSet: tokenSet("authorization", "content-type"),
		expose: "ETag, X-AI-Drop-Feedback-Version, Retry-After",
	}
	threadPath := feedbackManagementBase
	deletePath := threadPath + "/comments/{comment}/delete"
	mux.Handle(threadPath, s.feedbackResponseBudget(s.feedbackCORS(s.authenticate(s.feedbackAdmission(http.HandlerFunc(s.feedbackModerateThread))), threadPolicy)))
	mux.Handle(deletePath, s.feedbackResponseBudget(s.feedbackCORS(s.authenticate(s.feedbackAdmission(http.HandlerFunc(s.feedbackDeleteComment))), commentPolicy)))
}

const feedbackResponseReserve = 100 * time.Millisecond

func (s *server) feedbackResponseBudget(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		responseDeadline := start.Add(feedbackBudget)
		reserve := min(feedbackResponseReserve, feedbackBudget/4)
		workDeadline := responseDeadline.Add(-reserve)
		state := &feedbackRequestState{deadline: workDeadline}
		controller := http.NewResponseController(w)
		_ = controller.SetReadDeadline(workDeadline)
		_ = controller.SetWriteDeadline(responseDeadline)
		noBody := r.Body == nil || (r.ContentLength == 0 && len(r.TransferEncoding) == 0)
		body := &feedbackRequestBody{
			ReadCloser: r.Body,
			complete:   noBody,
		}
		if !noBody {
			r.Body = body
		}
		r = r.WithContext(context.WithValue(r.Context(), feedbackRequestKey{}, state))
		defer func() {
			// No handler work can read the request body after this point. Expire its
			// deadline before flushing so net/http's HTTP/1 cleanup cannot hold the
			// response or admission lease while draining an unread body.
			if !body.complete {
				_ = controller.SetReadDeadline(time.Now())
			}
			_ = controller.Flush()
			if body.complete {
				_ = controller.SetReadDeadline(time.Time{})
			}
			if state.lease != nil {
				state.lease.done()
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func (s *server) feedbackCORS(next http.Handler, policy corsPolicy) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		addVary(w.Header(), "Origin")
		if r.Method == http.MethodOptions {
			addVary(w.Header(), "Access-Control-Request-Method")
			addVary(w.Header(), "Access-Control-Request-Headers")
		}

		origins := r.Header.Values("Origin")
		if len(origins) > 0 {
			if !validRequestOrigin(r, s.allowedOrigins) {
				writeError(w, http.StatusForbidden, "invalid_origin", "Origin must be same-origin on loopback or explicitly allowed")
				return
			}
			allowedOrigin, err := config.NormalizeOrigin(origins[0])
			if err != nil {
				writeError(w, http.StatusForbidden, "invalid_origin", "Origin must be a valid HTTP or HTTPS origin")
				return
			}
			w.Header().Set("Access-Control-Allow-Origin", allowedOrigin)
			w.Header().Set("Access-Control-Expose-Headers", policy.expose)
		}

		requestedMethods := r.Header.Values("Access-Control-Request-Method")
		if r.Method == http.MethodOptions && len(requestedMethods) > 0 {
			if len(origins) == 0 || len(requestedMethods) != 1 || !allowedCORSMethod(requestedMethods[0], policy.methodSet) ||
				!allowedCORSHeaders(r.Header.Values("Access-Control-Request-Headers"), policy.headerSet) {
				writeError(w, http.StatusForbidden, "invalid_preflight", "CORS preflight requested an unsupported method or header")
				return
			}
			w.Header().Set("Access-Control-Allow-Methods", policy.methods)
			w.Header().Set("Access-Control-Allow-Headers", policy.headers)
			w.Header().Set("Access-Control-Max-Age", "600")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *server) feedbackAdmission(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		state, ok := feedbackState(r)
		if !ok {
			writeError(w, http.StatusInternalServerError, "internal_error", "feedback response budget is missing")
			return
		}
		release, ok := processFeedbackGate.acquire(state.deadline)
		if !ok {
			w.Header().Set("Retry-After", feedbackRetryAfter)
			writeError(w, http.StatusTooManyRequests, "feedback_overloaded", "feedback capacity is busy; retry after the indicated delay")
			return
		}
		state.lease = newFeedbackLease(release)
		next.ServeHTTP(w, r)
	})
}

type feedbackWorkState uint8

const (
	feedbackWorkPending feedbackWorkState = iota
	feedbackWorkRunning
	feedbackWorkComplete
	feedbackWorkCanceled
)

type feedbackWork[T any] struct {
	mu    sync.Mutex
	state feedbackWorkState
	value T
	err   error
	done  chan struct{}
}

func runFeedbackWork[T any](w http.ResponseWriter, r *http.Request, operationID string, write bool, fn func() (T, error)) (T, error, bool) {
	var zero T
	request, ok := feedbackState(r)
	if !ok {
		return zero, errors.New("feedback admission context is missing"), true
	}
	if time.Until(request.deadline) <= 0 {
		writeFeedbackTimeout(w, operationID, write, false)
		return zero, nil, false
	}
	work := &feedbackWork[T]{done: make(chan struct{})}
	request.lease.retain()
	go func() {
		work.mu.Lock()
		if work.state == feedbackWorkCanceled {
			close(work.done)
			work.mu.Unlock()
			request.lease.done()
			return
		}
		work.state = feedbackWorkRunning
		work.mu.Unlock()

		value, err := fn()
		work.mu.Lock()
		work.value, work.err, work.state = value, err, feedbackWorkComplete
		close(work.done)
		work.mu.Unlock()
		request.lease.done()
	}()

	timer := time.NewTimer(time.Until(request.deadline))
	defer timer.Stop()
	select {
	case <-work.done:
		work.mu.Lock()
		value, err := work.value, work.err
		work.mu.Unlock()
		return value, err, true
	case <-timer.C:
		work.mu.Lock()
		state := work.state
		if state == feedbackWorkComplete {
			value, err := work.value, work.err
			work.mu.Unlock()
			return value, err, true
		}
		if state == feedbackWorkPending {
			work.state = feedbackWorkCanceled
		}
		work.mu.Unlock()
		writeFeedbackTimeout(w, operationID, write, state == feedbackWorkRunning)
		return zero, nil, false
	}
}

func feedbackRequestReadContext(r *http.Request) (context.Context, context.CancelFunc) {
	if request, ok := feedbackState(r); ok {
		return context.WithDeadline(r.Context(), request.deadline)
	}
	return context.WithTimeout(r.Context(), feedbackBudget)
}

func writeFeedbackTimeout(w http.ResponseWriter, operationID string, write, storageStarted bool) {
	if write && storageStarted {
		w.Header().Set("Retry-After", feedbackRetryAfter)
		writeJSON(w, http.StatusServiceUnavailable, struct {
			Code        string `json:"code"`
			Message     string `json:"message"`
			OperationID string `json:"operation_id"`
		}{"feedback_outcome_uncertain", "storage work exceeded the response budget; retry the identical intent with this operation_id", operationID})
		return
	}
	w.Header().Set("Retry-After", feedbackRetryAfter)
	response := struct {
		Code        string `json:"code"`
		Message     string `json:"message"`
		OperationID string `json:"operation_id,omitempty"`
	}{Code: "feedback_timeout", Message: "feedback work exceeded the response budget before an uncertain write began"}
	if write {
		response.OperationID = operationID
	}
	writeJSON(w, http.StatusServiceUnavailable, response)
}

type feedbackHTTPError struct {
	status  int
	code    string
	message string
}

func (e *feedbackHTTPError) Error() string { return e.code }

func feedbackError(status int, code, message string) error {
	return &feedbackHTTPError{status, code, message}
}

func feedbackProjectionServiceError(err error) *feedbackHTTPError {
	switch {
	case errors.Is(err, storage.ErrHTMLBusy):
		return &feedbackHTTPError{http.StatusServiceUnavailable, "feedback_validation_busy", "stored projection validation is busy; retry the same intent"}
	case errors.Is(err, storage.ErrHTMLMetadataLimit):
		return &feedbackHTTPError{http.StatusServiceUnavailable, "feedback_validation_unavailable", "retained revision metadata exceeds stored projection validation limits"}
	case errors.Is(err, storage.ErrHTMLUnavailable):
		return &feedbackHTTPError{http.StatusServiceUnavailable, "feedback_validation_unavailable", "retained source validation is unavailable"}
	default:
		return nil
	}
}

func writeFeedbackError(w http.ResponseWriter, err error, operationID string) {
	var api *feedbackHTTPError
	if errors.As(err, &api) {
		writeError(w, api.status, api.code, api.message)
		return
	}
	var uncertain *storage.UncertainFeedbackError
	if errors.As(err, &uncertain) {
		w.Header().Set("Retry-After", feedbackRetryAfter)
		writeJSON(w, http.StatusServiceUnavailable, struct {
			Code        string `json:"code"`
			Message     string `json:"message"`
			OperationID string `json:"operation_id"`
		}{"feedback_outcome_uncertain", "storage could not confirm the write; retry the identical intent with this operation_id", uncertain.OperationID})
		return
	}
	if projection := feedbackProjectionServiceError(err); projection != nil {
		if projection.code == "feedback_validation_busy" {
			w.Header().Set("Retry-After", feedbackRetryAfter)
		}
		writeError(w, projection.status, projection.code, projection.message)
		return
	}
	switch {
	case errors.Is(err, storage.ErrStoredProjectionUnavailable):
		writeError(w, http.StatusUnprocessableEntity, "stored_projection_unavailable", "stored projection validation is unavailable")
	case errors.Is(err, storage.ErrInvalidFeedback):
		writeError(w, http.StatusBadRequest, "invalid_feedback", "feedback request does not match the published schema or retained source")
	case errors.Is(err, storage.ErrFeedbackConflict):
		writeError(w, http.StatusConflict, "idempotency_conflict", "operation_id is already bound to another intent")
	case errors.Is(err, storage.ErrFeedbackVersion):
		writeError(w, http.StatusConflict, "stale_version", "expected_version does not match the current thread version")
	case errors.Is(err, storage.ErrFeedbackState):
		writeError(w, http.StatusConflict, "state_conflict", "thread already has the requested state")
	case errors.Is(err, storage.ErrFeedbackUnavailable), errors.Is(err, storage.ErrNotFound):
		writeError(w, http.StatusNotFound, "feedback_unavailable", "feedback, artifact or retained revision is unavailable")
	case errors.Is(err, storage.ErrInvalidSlug):
		writeError(w, http.StatusBadRequest, "invalid_slug", "project or artifact slug is invalid")
	case errors.Is(err, storage.ErrRevisionStorageUnavailable):
		w.Header().Set("Retry-After", feedbackRetryAfter)
		writeError(w, http.StatusServiceUnavailable, "feedback_storage_unavailable", "revision storage is unavailable")
	default:
		_ = operationID
		writeError(w, http.StatusInternalServerError, "internal_error", "feedback operation failed")
	}
}

func (s *server) feedbackSchema(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return
	}
	if err := requireNoFeedbackQuery(r); err != nil {
		writeFeedbackError(w, err, "")
		return
	}
	body, err := json.Marshal(buildFeedbackSchema())
	if err != nil {
		writeFeedbackError(w, err, "")
		return
	}
	w.Header().Set("ETag", feedbackETag("schema", "", 0))
	w.Header().Set("X-AI-Drop-Feedback-Version", "0")
	writeFeedbackBody(w, http.StatusOK, body)
}

func (s *server) feedbackCreateREST(w http.ResponseWriter, r *http.Request) {
	s.feedbackCreate(w, r, s.repository.RESTFeedback())
}

func (s *server) feedbackCreateWeb(w http.ResponseWriter, r *http.Request) {
	s.feedbackCreate(w, r, s.repository.WebFeedback())
}

func (s *server) feedbackCreate(w http.ResponseWriter, r *http.Request, writer storage.FeedbackWriter) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w, http.MethodPost)
		return
	}
	if err := requireNoFeedbackQuery(r); err != nil {
		writeFeedbackError(w, err, "")
		return
	}
	body, ok := readFeedbackJSON(w, r, true)
	if !ok {
		return
	}
	var input storage.CreateFeedbackInput
	if err := decodeFeedbackRequest(body, &input); err != nil {
		writeFeedbackError(w, err, "")
		return
	}
	project, artifact := r.PathValue("project"), r.PathValue("artifact")
	if err := validateFeedbackPath(project, artifact); err != nil {
		writeFeedbackError(w, err, input.OperationID)
		return
	}
	result, err, completed := runFeedbackWork(w, r, input.OperationID, true, func() (storage.FeedbackResult, error) {
		return writer.Create(project, artifact, input)
	})
	if !completed {
		return
	}
	if err != nil {
		writeFeedbackError(w, err, input.OperationID)
		return
	}
	if feedbackDeadlinePassed(r) {
		writeFeedbackTimeout(w, input.OperationID, true, true)
		return
	}
	setFeedbackWriteHeaders(w, result)
	writeFeedbackJSON(w, http.StatusCreated, publicFeedbackResult(result))
}

func (s *server) feedbackReplyWeb(w http.ResponseWriter, r *http.Request) {
	s.feedbackReply(w, r, s.repository.WebFeedback())
}

func (s *server) feedbackReplyREST(w http.ResponseWriter, r *http.Request) {
	s.feedbackReply(w, r, s.repository.RESTFeedback())
}

func (s *server) feedbackReply(w http.ResponseWriter, r *http.Request, writer storage.FeedbackWriter) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w, http.MethodPost)
		return
	}
	if err := requireNoFeedbackQuery(r); err != nil {
		writeFeedbackError(w, err, "")
		return
	}
	body, ok := readFeedbackJSON(w, r, false)
	if !ok {
		return
	}
	var input storage.PublicReplyFeedbackInput
	if err := decodeFeedbackRequest(body, &input); err != nil {
		writeFeedbackError(w, err, "")
		return
	}
	thread := r.PathValue("thread")
	if !storage.ValidRevisionID(thread) {
		writeError(w, http.StatusBadRequest, "invalid_feedback_path", "thread ID must be 32 lowercase hexadecimal characters")
		return
	}
	project, artifact := r.PathValue("project"), r.PathValue("artifact")
	if err := validateFeedbackPath(project, artifact); err != nil {
		writeFeedbackError(w, err, input.OperationID)
		return
	}
	reply := storage.ReplyFeedbackInput{FeedbackWrite: input.FeedbackWrite, ThreadID: thread, Body: input.Body}
	result, err, completed := runFeedbackWork(w, r, input.OperationID, true, func() (storage.FeedbackResult, error) {
		return writer.Reply(project, artifact, reply)
	})
	if !completed {
		return
	}
	if err != nil {
		writeFeedbackError(w, err, input.OperationID)
		return
	}
	if feedbackDeadlinePassed(r) {
		writeFeedbackTimeout(w, input.OperationID, true, true)
		return
	}
	setFeedbackWriteHeaders(w, result)
	writeFeedbackJSON(w, http.StatusCreated, publicFeedbackResult(result))
}

func (s *server) feedbackModerateThread(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPatch {
		methodNotAllowed(w, http.MethodPatch)
		return
	}
	if err := requireNoFeedbackQuery(r); err != nil {
		writeFeedbackError(w, err, "")
		return
	}
	body, ok := readFeedbackJSON(w, r, false)
	if !ok {
		return
	}
	var input storage.PublicThreadModerationInput
	if err := decodeFeedbackRequest(body, &input); err != nil {
		writeFeedbackError(w, err, "")
		return
	}
	thread := r.PathValue("thread")
	if !storage.ValidRevisionID(thread) {
		writeError(w, http.StatusBadRequest, "invalid_feedback_path", "thread ID must be 32 lowercase hexadecimal characters")
		return
	}
	var action storage.FeedbackAction
	switch input.Action {
	case storage.FeedbackResolved:
		action = storage.FeedbackResolved
	case storage.FeedbackReopened:
		action = storage.FeedbackReopened
	default:
		writeError(w, http.StatusBadRequest, "invalid_feedback", "action must be resolve or reopen")
		return
	}
	if input.ExpectedVersion == 0 {
		writeError(w, http.StatusBadRequest, "invalid_feedback", "expected_version must be a positive uint64")
		return
	}
	project, artifact := r.PathValue("project"), r.PathValue("artifact")
	if err := validateFeedbackPath(project, artifact); err != nil {
		writeFeedbackError(w, err, input.OperationID)
		return
	}
	moderation := storage.ModerateFeedbackInput{
		FeedbackWrite: input.FeedbackWrite, ThreadID: thread,
		Action: action, ExpectedVersion: input.ExpectedVersion,
	}
	result, err, completed := runFeedbackWork(w, r, input.OperationID, true, func() (storage.FeedbackResult, error) {
		return s.repository.ManagementRESTFeedback().Moderate(project, artifact, moderation)
	})
	if !completed {
		return
	}
	if err != nil {
		writeFeedbackError(w, err, input.OperationID)
		return
	}
	if feedbackDeadlinePassed(r) {
		writeFeedbackTimeout(w, input.OperationID, true, true)
		return
	}
	setFeedbackWriteHeaders(w, result)
	writeFeedbackJSON(w, http.StatusOK, publicFeedbackResult(result))
}

func (s *server) feedbackDeleteComment(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w, http.MethodPost)
		return
	}
	if err := requireNoFeedbackQuery(r); err != nil {
		writeFeedbackError(w, err, "")
		return
	}
	body, ok := readFeedbackJSON(w, r, false)
	if !ok {
		return
	}
	var input storage.PublicCommentDeletionInput
	if err := decodeFeedbackRequest(body, &input); err != nil {
		writeFeedbackError(w, err, "")
		return
	}
	thread, comment := r.PathValue("thread"), r.PathValue("comment")
	if !storage.ValidRevisionID(thread) || !storage.ValidRevisionID(comment) {
		writeError(w, http.StatusBadRequest, "invalid_feedback_path", "thread and comment IDs must be 32 lowercase hexadecimal characters")
		return
	}
	if input.ExpectedVersion == 0 {
		writeError(w, http.StatusBadRequest, "invalid_feedback", "expected_version must be a positive uint64")
		return
	}
	project, artifact := r.PathValue("project"), r.PathValue("artifact")
	if err := validateFeedbackPath(project, artifact); err != nil {
		writeFeedbackError(w, err, input.OperationID)
		return
	}
	moderation := storage.ModerateFeedbackInput{
		FeedbackWrite: input.FeedbackWrite, ThreadID: thread, CommentID: comment,
		Action: storage.FeedbackCommentDeleted, ExpectedVersion: input.ExpectedVersion,
	}
	result, err, completed := runFeedbackWork(w, r, input.OperationID, true, func() (storage.FeedbackResult, error) {
		return s.repository.ManagementRESTFeedback().Moderate(project, artifact, moderation)
	})
	if !completed {
		return
	}
	if err != nil {
		writeFeedbackError(w, err, input.OperationID)
		return
	}
	if feedbackDeadlinePassed(r) {
		writeFeedbackTimeout(w, input.OperationID, true, true)
		return
	}
	setFeedbackWriteHeaders(w, result)
	writeFeedbackJSON(w, http.StatusOK, publicFeedbackResult(result))
}

func feedbackDeadlinePassed(r *http.Request) bool {
	state, ok := feedbackState(r)
	return !ok || !time.Now().Before(state.deadline)
}

func setFeedbackWriteHeaders(w http.ResponseWriter, result storage.FeedbackResult) {
	w.Header().Set("X-AI-Drop-Feedback-Version", strconv.FormatUint(result.Sequence, 10))
}

func writeFeedbackJSON(w http.ResponseWriter, status int, value any) {
	body, err := json.Marshal(value)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "feedback response could not be encoded")
		return
	}
	writeFeedbackBody(w, status, body)
}

func writeFeedbackBody(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func readFeedbackJSON(w http.ResponseWriter, r *http.Request, anchor bool) ([]byte, bool) {
	contentTypes := r.Header.Values("Content-Type")
	if len(contentTypes) != 1 {
		writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "exactly one application/json Content-Type is required")
		return nil, false
	}
	mediaType, params, err := mime.ParseMediaType(contentTypes[0])
	if err != nil || mediaType != "application/json" || len(params) > 1 ||
		(len(params) == 1 && (params["charset"] == "" || !strings.EqualFold(params["charset"], "utf-8"))) {
		writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "writes require application/json with optional UTF-8 charset")
		return nil, false
	}
	encodings := r.Header.Values("Content-Encoding")
	if len(encodings) > 1 || (len(encodings) == 1 && !strings.EqualFold(strings.TrimSpace(encodings[0]), "identity")) {
		writeError(w, http.StatusUnsupportedMediaType, "unsupported_content_encoding", "request content encoding must be identity")
		return nil, false
	}
	if r.ContentLength > feedbackRawBodyLimit {
		writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "raw JSON body exceeds 8192 bytes")
		return nil, false
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, feedbackRawBodyLimit))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "raw JSON body exceeds 8192 bytes")
		} else if feedbackDeadlinePassed(r) {
			writeFeedbackTimeout(w, "", true, false)
		} else {
			writeError(w, http.StatusBadRequest, "invalid_body", "request body could not be read")
		}
		return nil, false
	}
	if len(body) == 0 {
		writeError(w, http.StatusBadRequest, "invalid_feedback", "request body must be one JSON object")
		return nil, false
	}
	if anchor {
		value, found, err := rawTopLevelJSONField(body, "anchor")
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_feedback", "request body must be one strict JSON object")
			return nil, false
		}
		if found && len(value) > feedbackAnchorLimit {
			writeError(w, http.StatusRequestEntityTooLarge, "anchor_too_large", "raw anchor value exceeds 2048 bytes")
			return nil, false
		}
	}
	return body, true
}

func decodeFeedbackRequest(body []byte, target any) error {
	if err := json.Unmarshal(body, target); err != nil {
		return fmt.Errorf("%w: request JSON is malformed or does not match the published schema", storage.ErrInvalidFeedback)
	}
	return nil
}

func rawTopLevelJSONField(body []byte, wanted string) ([]byte, bool, error) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return nil, false, errors.New("not an object")
	}
	for decoder.More() {
		keyToken, err := decoder.Token()
		if err != nil {
			return nil, false, err
		}
		key, ok := keyToken.(string)
		if !ok {
			return nil, false, errors.New("invalid object key")
		}
		start, err := jsonValueStart(body, int(decoder.InputOffset()))
		if err != nil {
			return nil, false, err
		}
		if err := skipJSONValue(decoder); err != nil {
			return nil, false, err
		}
		end := int(decoder.InputOffset())
		if key == wanted {
			return body[start:end], true, nil
		}
	}
	if _, err := decoder.Token(); err != nil {
		return nil, false, err
	}
	return nil, false, nil
}

func jsonValueStart(body []byte, offset int) (int, error) {
	for offset < len(body) && isJSONSpace(body[offset]) {
		offset++
	}
	if offset >= len(body) || body[offset] != ':' {
		return 0, errors.New("missing JSON colon")
	}
	offset++
	for offset < len(body) && isJSONSpace(body[offset]) {
		offset++
	}
	if offset >= len(body) {
		return 0, errors.New("missing JSON value")
	}
	return offset, nil
}

func isJSONSpace(value byte) bool {
	return value == ' ' || value == '\t' || value == '\r' || value == '\n'
}

func skipJSONValue(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		for decoder.More() {
			if _, err := decoder.Token(); err != nil {
				return err
			}
			if err := skipJSONValue(decoder); err != nil {
				return err
			}
		}
		_, err = decoder.Token()
		return err
	case '[':
		for decoder.More() {
			if err := skipJSONValue(decoder); err != nil {
				return err
			}
		}
		_, err = decoder.Token()
		return err
	default:
		return errors.New("unexpected JSON delimiter")
	}
}

func requireNoFeedbackQuery(r *http.Request) error {
	if len(r.URL.RawQuery) != 0 || r.URL.ForceQuery {
		return feedbackError(http.StatusBadRequest, "invalid_query", "this route does not accept query parameters")
	}
	return nil
}

type feedbackQuery struct {
	revisionID string
	limit      int
	cursor     string
}

func parseFeedbackQuery(r *http.Request, paginated bool) (feedbackQuery, error) {
	query := feedbackQuery{limit: feedbackPageDefault}
	if len(r.URL.RawQuery) > feedbackQueryLimit {
		return query, feedbackError(http.StatusBadRequest, "invalid_query", "raw query exceeds 1024 bytes")
	}
	if len(r.URL.RawQuery) == 0 {
		if r.URL.ForceQuery {
			return query, feedbackError(http.StatusBadRequest, "invalid_query", "empty query parameters are not allowed")
		}
		return query, nil
	}
	for _, component := range strings.Split(r.URL.RawQuery, "&") {
		if component == "" {
			return query, feedbackError(http.StatusBadRequest, "invalid_query", "query must not contain empty components")
		}
	}
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return query, feedbackError(http.StatusBadRequest, "invalid_query", "query encoding is malformed")
	}
	for key, entries := range values {
		if key != "revision_id" && (!paginated || (key != "limit" && key != "cursor")) {
			return query, feedbackError(http.StatusBadRequest, "invalid_query", "query contains an unknown parameter")
		}
		if len(entries) != 1 || entries[0] == "" {
			if key == "cursor" && len(entries) == 1 {
				return query, feedbackError(http.StatusBadRequest, "invalid_cursor", "cursor must be nonempty unpadded base64url")
			}
			return query, feedbackError(http.StatusBadRequest, "invalid_query", "query parameters must be present once and nonempty")
		}
		switch key {
		case "revision_id":
			if !storage.ValidRevisionID(entries[0]) {
				return query, feedbackError(http.StatusBadRequest, "invalid_query", "revision_id must be 32 lowercase hexadecimal characters")
			}
			query.revisionID = entries[0]
		case "limit":
			if !canonicalLimit(entries[0]) {
				return query, feedbackError(http.StatusBadRequest, "invalid_query", "limit must be canonical decimal 1 through 100")
			}
			query.limit, _ = strconv.Atoi(entries[0])
		case "cursor":
			if len(entries[0]) > feedbackCursorLimit {
				return query, feedbackError(http.StatusBadRequest, "invalid_cursor", "cursor exceeds 256 unpadded base64url characters")
			}
			query.cursor = entries[0]
		}
	}
	return query, nil
}

func canonicalLimit(value string) bool {
	if value == "0" || len(value) == 0 || (len(value) > 1 && value[0] == '0') {
		return false
	}
	for _, char := range value {
		if char < '0' || char > '9' {
			return false
		}
	}
	n, err := strconv.Atoi(value)
	return err == nil && n >= 1 && n <= feedbackPageMax
}

type feedbackReadState struct {
	identity storage.LatestIdentity
	view     *storage.FeedbackView
}

type feedbackReadOutput struct {
	body    []byte
	etag    string
	version uint64
}

type feedbackSummaryResponse struct {
	ArtifactID          string `json:"artifact_id"`
	RevisionID          string `json:"revision_id,omitempty"`
	Version             uint64 `json:"version"`
	ThreadCount         int    `json:"thread_count"`
	OpenThreadCount     int    `json:"open_thread_count"`
	ResolvedThreadCount int    `json:"resolved_thread_count"`
	CommentCount        int    `json:"comment_count"`
}

type feedbackThreadResponse struct {
	Thread       storage.FeedbackThread      `json:"thread"`
	CreatedBy    storage.FeedbackAttribution `json:"created_by"`
	CommentCount int                         `json:"comment_count"`
}

type feedbackStats struct {
	threads          int
	open             int
	resolved         int
	comments         int
	commentsByThread map[string]int
	createdBy        map[string]storage.FeedbackAttribution
}

func (s *server) feedbackSummary(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return
	}
	query, err := parseFeedbackQuery(r, false)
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
		if query.revisionID != "" && !state.view.HasRevision(query.revisionID) {
			return feedbackReadOutput{}, feedbackError(http.StatusNotFound, "feedback_unavailable", "retained revision is unavailable")
		}
		response, err := summarizeFeedbackViewContext(readCtx, state.view, state.identity.ArtifactID, query.revisionID)
		if err != nil {
			return feedbackReadOutput{}, err
		}
		body, err := json.Marshal(response)
		if err != nil {
			return feedbackReadOutput{}, err
		}
		representation := "summary|revision=" + query.revisionID
		return feedbackReadOutput{
			body: body, version: state.view.Version(),
			etag: feedbackETag("summary", state.identity.ArtifactID, state.view.Version(), representation),
		}, nil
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

func (s *server) feedbackThreads(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return
	}
	query, err := parseFeedbackQuery(r, true)
	if err != nil {
		writeFeedbackError(w, err, "")
		return
	}
	cursor, err := decodeFeedbackCursor(query.cursor)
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
		state, err := s.loadFeedbackReadState(project, artifact)
		if err != nil {
			return feedbackReadOutput{}, err
		}
		if err := validateFeedbackCursorSnapshot(cursor, state.identity.ArtifactID, state.view.Version()); err != nil {
			return feedbackReadOutput{}, err
		}
		if query.revisionID != "" && !state.view.HasRevision(query.revisionID) {
			return feedbackReadOutput{}, feedbackError(http.StatusNotFound, "feedback_unavailable", "retained revision is unavailable")
		}
		if err := validateFeedbackCursor(cursor, state.identity.ArtifactID, state.view.Version(), "threads", query.revisionID, "", query.limit); err != nil {
			return feedbackReadOutput{}, err
		}
		stats := collectFeedbackStats(state.view, query.revisionID)
		items, next, _, err := paginateFeedback(state.view, state.identity.ArtifactID, "threads", query.revisionID, "", query.limit, cursorLastSequence(cursor), "threads", func(sequence uint64, event storage.FeedbackEvent) (any, bool) {
			if event.Action != storage.FeedbackCreated || (query.revisionID != "" && event.RevisionID != query.revisionID) {
				return nil, false
			}
			thread, ok := state.view.Thread(event.ThreadID)
			if !ok {
				return nil, false
			}
			return feedbackThreadResponse{
				Thread: publicFeedbackThread(thread), CreatedBy: event.FeedbackAttribution,
				CommentCount: stats.commentsByThread[event.ThreadID],
			}, true
		})
		if err != nil {
			return feedbackReadOutput{}, err
		}
		body, err := feedbackPageBody(state.identity.ArtifactID, state.view.Version(), "threads", items, next)
		if err != nil {
			return feedbackReadOutput{}, err
		}
		representation := fmt.Sprintf("threads|revision=%s|limit=%d|cursor=%s", query.revisionID, query.limit, query.cursor)
		return feedbackReadOutput{body, feedbackETag("threads", state.identity.ArtifactID, state.view.Version(), representation), state.view.Version()}, nil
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

func (s *server) feedbackThread(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return
	}
	query, err := parseFeedbackQuery(r, false)
	if err != nil {
		writeFeedbackError(w, err, "")
		return
	}
	threadID := r.PathValue("thread")
	if !storage.ValidRevisionID(threadID) {
		writeError(w, http.StatusBadRequest, "invalid_feedback_path", "thread ID must be 32 lowercase hexadecimal characters")
		return
	}
	project, artifact := r.PathValue("project"), r.PathValue("artifact")
	if err := validateFeedbackPath(project, artifact); err != nil {
		writeFeedbackError(w, err, "")
		return
	}
	output, err, completed := runFeedbackWork(w, r, "", false, func() (feedbackReadOutput, error) {
		state, err := s.loadFeedbackReadState(project, artifact)
		if err != nil {
			return feedbackReadOutput{}, err
		}
		thread, found := state.view.Thread(threadID)
		if !found || (query.revisionID != "" && query.revisionID != thread.RevisionID) {
			return feedbackReadOutput{}, feedbackError(http.StatusNotFound, "feedback_unavailable", "thread or retained revision is unavailable")
		}
		stats := collectFeedbackStats(state.view, thread.RevisionID)
		response := feedbackThreadResponse{
			Thread: publicFeedbackThread(thread), CreatedBy: stats.createdBy[threadID],
			CommentCount: stats.commentsByThread[threadID],
		}
		body, err := json.Marshal(response)
		if err != nil {
			return feedbackReadOutput{}, err
		}
		representation := "thread|id=" + threadID + "|revision=" + thread.RevisionID
		return feedbackReadOutput{body, feedbackETag("thread", state.identity.ArtifactID, state.view.Version(), representation), state.view.Version()}, nil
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

func (s *server) feedbackComments(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		s.feedbackReplyREST(w, r)
		return
	}
	if r.Method != http.MethodGet {
		methodNotAllowed(w, "GET, POST")
		return
	}
	query, err := parseFeedbackQuery(r, true)
	if err != nil {
		writeFeedbackError(w, err, "")
		return
	}
	cursor, err := decodeFeedbackCursor(query.cursor)
	if err != nil {
		writeFeedbackError(w, err, "")
		return
	}
	threadID := r.PathValue("thread")
	if !storage.ValidRevisionID(threadID) {
		writeError(w, http.StatusBadRequest, "invalid_feedback_path", "thread ID must be 32 lowercase hexadecimal characters")
		return
	}
	project, artifact := r.PathValue("project"), r.PathValue("artifact")
	if err := validateFeedbackPath(project, artifact); err != nil {
		writeFeedbackError(w, err, "")
		return
	}
	output, err, completed := runFeedbackWork(w, r, "", false, func() (feedbackReadOutput, error) {
		state, err := s.loadFeedbackReadState(project, artifact)
		if err != nil {
			return feedbackReadOutput{}, err
		}
		if err := validateFeedbackCursorSnapshot(cursor, state.identity.ArtifactID, state.view.Version()); err != nil {
			return feedbackReadOutput{}, err
		}
		thread, found := state.view.Thread(threadID)
		if !found || (query.revisionID != "" && query.revisionID != thread.RevisionID) {
			return feedbackReadOutput{}, feedbackError(http.StatusNotFound, "feedback_unavailable", "thread or retained revision is unavailable")
		}
		revisionFilter := thread.RevisionID
		if err := validateFeedbackCursor(cursor, state.identity.ArtifactID, state.view.Version(), "comments", revisionFilter, threadID, query.limit); err != nil {
			return feedbackReadOutput{}, err
		}
		items, next, _, err := paginateFeedback(state.view, state.identity.ArtifactID, "comments", revisionFilter, threadID, query.limit, cursorLastSequence(cursor), "comments", func(_ uint64, event storage.FeedbackEvent) (any, bool) {
			if event.ThreadID != threadID || (event.Action != storage.FeedbackCreated && event.Action != storage.FeedbackReplied) || event.Deleted {
				return nil, false
			}
			comment, ok := state.view.Comment(event.CommentID)
			if !ok {
				return nil, false
			}
			return publicFeedbackResult(comment), true
		})
		if err != nil {
			return feedbackReadOutput{}, err
		}
		body, err := feedbackPageBody(state.identity.ArtifactID, state.view.Version(), "comments", items, next)
		if err != nil {
			return feedbackReadOutput{}, err
		}
		representation := fmt.Sprintf("comments|thread=%s|revision=%s|limit=%d|cursor=%s", threadID, revisionFilter, query.limit, query.cursor)
		return feedbackReadOutput{body, feedbackETag("comments", state.identity.ArtifactID, state.view.Version(), representation), state.view.Version()}, nil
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

func (s *server) feedbackEvents(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return
	}
	query, err := parseFeedbackQuery(r, true)
	if err != nil {
		writeFeedbackError(w, err, "")
		return
	}
	cursor, err := decodeFeedbackCursor(query.cursor)
	if err != nil {
		writeFeedbackError(w, err, "")
		return
	}
	threadID := r.PathValue("thread")
	if !storage.ValidRevisionID(threadID) {
		writeError(w, http.StatusBadRequest, "invalid_feedback_path", "thread ID must be 32 lowercase hexadecimal characters")
		return
	}
	project, artifact := r.PathValue("project"), r.PathValue("artifact")
	if err := validateFeedbackPath(project, artifact); err != nil {
		writeFeedbackError(w, err, "")
		return
	}
	output, err, completed := runFeedbackWork(w, r, "", false, func() (feedbackReadOutput, error) {
		state, err := s.loadFeedbackReadState(project, artifact)
		if err != nil {
			return feedbackReadOutput{}, err
		}
		if err := validateFeedbackCursorSnapshot(cursor, state.identity.ArtifactID, state.view.Version()); err != nil {
			return feedbackReadOutput{}, err
		}
		thread, found := state.view.Thread(threadID)
		if !found || (query.revisionID != "" && query.revisionID != thread.RevisionID) {
			return feedbackReadOutput{}, feedbackError(http.StatusNotFound, "feedback_unavailable", "thread or retained revision is unavailable")
		}
		revisionFilter := thread.RevisionID
		if err := validateFeedbackCursor(cursor, state.identity.ArtifactID, state.view.Version(), "events", revisionFilter, threadID, query.limit); err != nil {
			return feedbackReadOutput{}, err
		}
		items, next, _, err := paginateFeedback(state.view, state.identity.ArtifactID, "events", revisionFilter, threadID, query.limit, cursorLastSequence(cursor), "events", func(_ uint64, event storage.FeedbackEvent) (any, bool) {
			if event.ThreadID != threadID {
				return nil, false
			}
			return publicFeedbackEvent(event), true
		})
		if err != nil {
			return feedbackReadOutput{}, err
		}
		body, err := feedbackPageBody(state.identity.ArtifactID, state.view.Version(), "events", items, next)
		if err != nil {
			return feedbackReadOutput{}, err
		}
		representation := fmt.Sprintf("events|thread=%s|revision=%s|limit=%d|cursor=%s", threadID, revisionFilter, query.limit, query.cursor)
		return feedbackReadOutput{body, feedbackETag("events", state.identity.ArtifactID, state.view.Version(), representation), state.view.Version()}, nil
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

func (s *server) loadFeedbackReadState(project, artifact string) (feedbackReadState, error) {
	identity, err := s.repository.GetLatestIdentity(project, artifact)
	if err != nil {
		return feedbackReadState{}, err
	}
	view, err := s.repository.ReadFeedback(storage.FeedbackArtifact{
		Project: project, Artifact: artifact, ArtifactID: identity.ArtifactID,
	})
	if err != nil {
		return feedbackReadState{}, err
	}
	return feedbackReadState{identity: identity, view: view}, nil
}

func (s *server) loadBoundedFeedbackReadState(ctx context.Context, project, artifact string) (feedbackReadState, error) {
	view, err := s.repository.ReadFeedbackBounded(ctx, storage.FeedbackArtifact{Project: project, Artifact: artifact}, feedbackReadLimits)
	if errors.Is(err, storage.ErrFeedbackReadLimit) {
		return feedbackReadState{}, feedbackError(http.StatusServiceUnavailable, "feedback_read_unavailable", "retained feedback exceeds the bounded read limits; no partial result or cursor was returned")
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return feedbackReadState{}, feedbackError(http.StatusServiceUnavailable, "feedback_timeout", "bounded feedback read expired before a complete result was available")
	}
	if err != nil {
		return feedbackReadState{}, err
	}
	return feedbackReadState{
		identity: storage.LatestIdentity{ArtifactID: view.ArtifactID()},
		view:     view,
	}, nil
}

func collectFeedbackStats(view *storage.FeedbackView, revisionFilter string) feedbackStats {
	stats, _ := collectFeedbackStatsWithContext(context.Background(), view, revisionFilter)
	return stats
}

func collectFeedbackStatsWithContext(ctx context.Context, view *storage.FeedbackView, revisionFilter string) (feedbackStats, error) {
	stats := feedbackStats{
		commentsByThread: make(map[string]int), createdBy: make(map[string]storage.FeedbackAttribution),
	}
	for sequence := uint64(1); sequence <= view.Version(); sequence++ {
		if sequence&255 == 1 {
			if err := ctx.Err(); err != nil {
				return feedbackStats{}, err
			}
		}
		event, ok := view.Event(sequence)
		if !ok {
			continue
		}
		if event.Action == storage.FeedbackCreated {
			thread, found := view.Thread(event.ThreadID)
			if !found || (revisionFilter != "" && thread.RevisionID != revisionFilter) {
				continue
			}
			stats.threads++
			if thread.State == storage.FeedbackStateOpen {
				stats.open++
			} else if thread.State == storage.FeedbackStateResolved {
				stats.resolved++
			}
			stats.createdBy[event.ThreadID] = event.FeedbackAttribution
		}
		if (event.Action == storage.FeedbackCreated || event.Action == storage.FeedbackReplied) && !event.Deleted &&
			(revisionFilter == "" || event.RevisionID == revisionFilter) {
			stats.comments++
			stats.commentsByThread[event.ThreadID]++
		}
	}
	return stats, nil
}

func publicFeedbackContext(value storage.FeedbackContext) storage.FeedbackContext {
	value.Contributions = nil
	return value
}

func publicFeedbackThread(value storage.FeedbackThread) storage.FeedbackThread {
	value.Context = publicFeedbackContext(value.Context)
	return value
}

func publicFeedbackEvent(value storage.FeedbackEvent) storage.FeedbackEvent {
	value.Context = publicFeedbackContext(value.Context)
	return value
}

func publicFeedbackResult(value storage.FeedbackResult) storage.FeedbackResult {
	value.FeedbackEvent = publicFeedbackEvent(value.FeedbackEvent)
	return value
}

func writeFeedbackReadOutput(w http.ResponseWriter, output feedbackReadOutput) {
	w.Header().Set("ETag", output.etag)
	w.Header().Set("X-AI-Drop-Feedback-Version", strconv.FormatUint(output.version, 10))
	writeFeedbackBody(w, http.StatusOK, output.body)
}

type feedbackPageItem struct {
	sequence uint64
	value    any
}

func paginateFeedback(view *storage.FeedbackView, artifactID, viewName, revisionID, threadID string, limit int, after uint64, field string, selectItem func(uint64, storage.FeedbackEvent) (any, bool)) ([]any, string, uint64, error) {
	items := make([]any, 0, limit)
	last := after
	more := false
	for sequence := after + 1; sequence <= view.Version(); sequence++ {
		event, ok := view.Event(sequence)
		if !ok {
			continue
		}
		value, selected := selectItem(sequence, event)
		if !selected {
			continue
		}
		if len(items) == limit {
			more = true
			break
		}
		candidate := append(append([]any(nil), items...), value)
		body, err := feedbackPageBody(artifactID, view.Version(), field, candidate, strings.Repeat("A", feedbackCursorLimit))
		if err != nil {
			return nil, "", last, err
		}
		if len(body) > feedbackPageLimit {
			if len(items) == 0 {
				return nil, "", last, feedbackError(http.StatusInternalServerError, "feedback_page_item_too_large", "a stored feedback item exceeds the page response limit")
			}
			more = true
			break
		}
		items = append(items, value)
		last = sequence
	}
	if !more {
		return items, "", last, nil
	}
	cursor, err := encodeFeedbackCursor(feedbackCursor{
		CursorVersion: 1, View: viewName, ArtifactID: artifactID, RevisionID: revisionID,
		ThreadID: threadID, Limit: limit, SnapshotVersion: view.Version(), LastSequence: last,
	})
	if err != nil {
		return nil, "", last, err
	}
	return items, cursor, last, nil
}

func feedbackPageBody(artifactID string, version uint64, field string, items []any, next string) ([]byte, error) {
	envelope := map[string]any{
		"artifact_id": artifactID,
		"version":     version,
		field:         items,
	}
	if next != "" {
		envelope["next_cursor"] = next
	}
	return json.Marshal(envelope)
}

type feedbackCursor struct {
	CursorVersion   int    `json:"cursor_version"`
	View            string `json:"view"`
	ArtifactID      string `json:"artifact_id"`
	RevisionID      string `json:"revision_id"`
	ThreadID        string `json:"thread_id"`
	Limit           int    `json:"limit"`
	SnapshotVersion uint64 `json:"snapshot_version"`
	LastSequence    uint64 `json:"last_sequence"`
}

func encodeFeedbackCursor(cursor feedbackCursor) (string, error) {
	cursor.CursorVersion = 2
	if !validFeedbackCursor(cursor) {
		return "", feedbackError(http.StatusInternalServerError, "invalid_feedback_cursor", "feedback cursor fields are invalid")
	}
	body := make([]byte, feedbackCursorV2Size)
	body[0] = 2
	switch cursor.View {
	case "threads":
		body[1] = 1
	case "comments":
		body[1] = 2
	case "events":
		body[1] = 3
	}
	if _, err := hex.Decode(body[2:18], []byte(cursor.ArtifactID)); err != nil {
		return "", err
	}
	if cursor.RevisionID != "" {
		body[18] |= 1
		if _, err := hex.Decode(body[19:35], []byte(cursor.RevisionID)); err != nil {
			return "", err
		}
	}
	if cursor.ThreadID != "" {
		body[18] |= 2
		if _, err := hex.Decode(body[35:51], []byte(cursor.ThreadID)); err != nil {
			return "", err
		}
	}
	body[51] = byte(cursor.Limit)
	binary.BigEndian.PutUint64(body[52:60], cursor.SnapshotVersion)
	binary.BigEndian.PutUint64(body[60:68], cursor.LastSequence)
	encoded := base64.RawURLEncoding.EncodeToString(body)
	if len(encoded) > feedbackCursorLimit {
		return "", feedbackError(http.StatusInternalServerError, "feedback_cursor_too_large", "feedback cursor exceeds its published bound")
	}
	return encoded, nil
}

func decodeFeedbackCursor(value string) (*feedbackCursor, error) {
	if value == "" {
		return nil, nil
	}
	if len(value) > feedbackCursorLimit {
		return nil, feedbackError(http.StatusBadRequest, "invalid_cursor", "cursor exceeds 256 unpadded base64url characters")
	}
	body, err := base64.RawURLEncoding.Strict().DecodeString(value)
	if err != nil || base64.RawURLEncoding.EncodeToString(body) != value {
		return nil, feedbackError(http.StatusBadRequest, "invalid_cursor", "cursor is not canonical unpadded base64url")
	}
	if len(body) > 0 && body[0] == 2 {
		return decodeFeedbackCursorV2(body)
	}
	if len(body) == 0 || body[0] != '{' {
		return nil, feedbackError(http.StatusBadRequest, "invalid_cursor", "cursor version is unsupported")
	}
	return decodeFeedbackCursorV1(body)
}

func decodeFeedbackCursorV1(body []byte) (*feedbackCursor, error) {
	var cursor feedbackCursor
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&cursor); err != nil {
		return nil, feedbackError(http.StatusBadRequest, "invalid_cursor", "cursor payload is malformed")
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, feedbackError(http.StatusBadRequest, "invalid_cursor", "cursor must contain one JSON object")
	}
	if err := validateStrictJSONObject(body); err != nil {
		return nil, feedbackError(http.StatusBadRequest, "invalid_cursor", "cursor payload is ambiguous")
	}
	if cursor.CursorVersion != 1 || !validFeedbackCursor(cursor) {
		return nil, feedbackError(http.StatusBadRequest, "invalid_cursor", "cursor payload does not match the published cursor schema")
	}
	return &cursor, nil
}

func decodeFeedbackCursorV2(body []byte) (*feedbackCursor, error) {
	invalid := func() (*feedbackCursor, error) {
		return nil, feedbackError(http.StatusBadRequest, "invalid_cursor", "compact cursor payload does not match the published schema")
	}
	if len(body) != feedbackCursorV2Size || body[0] != 2 || body[18]&^byte(3) != 0 {
		return invalid()
	}
	var cursor feedbackCursor
	cursor.CursorVersion = 2
	switch body[1] {
	case 1:
		cursor.View = "threads"
	case 2:
		cursor.View = "comments"
	case 3:
		cursor.View = "events"
	default:
		return invalid()
	}
	cursor.ArtifactID = hex.EncodeToString(body[2:18])
	if body[18]&1 != 0 {
		cursor.RevisionID = hex.EncodeToString(body[19:35])
	} else if !allZero(body[19:35]) {
		return invalid()
	}
	if body[18]&2 != 0 {
		cursor.ThreadID = hex.EncodeToString(body[35:51])
	} else if !allZero(body[35:51]) {
		return invalid()
	}
	cursor.Limit = int(body[51])
	cursor.SnapshotVersion = binary.BigEndian.Uint64(body[52:60])
	cursor.LastSequence = binary.BigEndian.Uint64(body[60:68])
	if !validFeedbackCursor(cursor) {
		return invalid()
	}
	return &cursor, nil
}

func allZero(value []byte) bool {
	for _, b := range value {
		if b != 0 {
			return false
		}
	}
	return true
}

func validFeedbackCursor(cursor feedbackCursor) bool {
	return storage.ValidRevisionID(cursor.ArtifactID) &&
		(cursor.RevisionID == "" || storage.ValidRevisionID(cursor.RevisionID)) &&
		(cursor.ThreadID == "" || storage.ValidRevisionID(cursor.ThreadID)) &&
		(cursor.View == "threads" || cursor.View == "comments" || cursor.View == "events") &&
		cursor.Limit >= 1 && cursor.Limit <= feedbackPageMax && cursor.SnapshotVersion > 0 &&
		(cursor.LastSequence > 0 || cursor.View == "comments") && cursor.LastSequence <= cursor.SnapshotVersion
}

func validateStrictJSONObject(body []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(body))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return errors.New("JSON value is not an object")
	}
	if err := walkStrictJSONObject(decoder); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return errors.New("trailing JSON value")
	}
	return nil
}

func walkStrictJSON(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	if token == nil {
		return errors.New("null value")
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		return walkStrictJSONObject(decoder)
	case '[':
		for decoder.More() {
			if err := walkStrictJSON(decoder); err != nil {
				return err
			}
		}
		closing, err := decoder.Token()
		if err != nil || closing != json.Delim(']') {
			return errors.New("unterminated array")
		}
	default:
		return errors.New("unexpected JSON delimiter")
	}
	return nil
}

func walkStrictJSONObject(decoder *json.Decoder) error {
	seen := make(map[string]struct{})
	for decoder.More() {
		keyToken, err := decoder.Token()
		if err != nil {
			return err
		}
		key, ok := keyToken.(string)
		if !ok || strings.Trim(key, "abcdefghijklmnopqrstuvwxyz_0123456789") != "" {
			return errors.New("noncanonical object key")
		}
		if _, ok := seen[key]; ok {
			return errors.New("duplicate object key")
		}
		seen[key] = struct{}{}
		if err := walkStrictJSON(decoder); err != nil {
			return err
		}
	}
	closing, err := decoder.Token()
	if err != nil || closing != json.Delim('}') {
		return errors.New("unterminated object")
	}
	return nil
}

func validateFeedbackCursor(cursor *feedbackCursor, artifactID string, version uint64, viewName, revisionID, threadID string, limit int) error {
	if err := validateFeedbackCursorSnapshot(cursor, artifactID, version); err != nil {
		return err
	}
	if cursor == nil {
		return nil
	}
	if cursor.View != viewName || cursor.RevisionID != revisionID || cursor.ThreadID != threadID || cursor.Limit != limit {
		return feedbackError(http.StatusBadRequest, "invalid_cursor", "cursor belongs to a different view, filter, thread or limit")
	}
	return nil
}

func validateFeedbackCursorSnapshot(cursor *feedbackCursor, artifactID string, version uint64) error {
	if cursor != nil && (cursor.ArtifactID != artifactID || cursor.SnapshotVersion != version) {
		return feedbackError(http.StatusConflict, "stale_cursor", "feedback changed or the artifact was recreated; restart from the first page")
	}
	return nil
}

func cursorLastSequence(cursor *feedbackCursor) uint64 {
	if cursor == nil {
		return 0
	}
	return cursor.LastSequence
}

func validateFeedbackPath(project, artifact string) error {
	if err := storage.ValidateSlug(project); err != nil {
		return err
	}
	return storage.ValidateSlug(artifact)
}

func feedbackETag(view, artifactID string, version uint64, representation ...string) string {
	variant := ""
	if len(representation) > 0 {
		variant = representation[0]
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("feedback-etag-v1\x00%s\x00%s\x00%d\x00%s", view, artifactID, version, variant)))
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

func buildFeedbackSchema() map[string]any {
	id := map[string]any{"type": "string", "pattern": "^[0-9a-f]{32}$", "description": "32 lowercase hexadecimal characters"}
	sha := map[string]any{"type": "string", "pattern": "^[0-9a-f]{64}$", "description": "lowercase SHA-256 digest"}
	quote := map[string]any{"type": "string", "minLength": 1, "maxLength": feedbackAnchorLimit, "x-maxUtf8Bytes": feedbackAnchorLimit}
	authorFields := map[string]any{
		"author_id":   map[string]any{"type": "string", "maxLength": 128, "pattern": "^[A-Za-z0-9._:-]*$", "description": "optional declared participant ID; it grants no privilege"},
		"author_name": map[string]any{"type": "string", "maxLength": 128, "x-maxUtf8Bytes": 512, "description": "optional display name, at most 128 Unicode scalars and 512 UTF-8 bytes"},
		"author_kind": map[string]any{"type": "string", "enum": []string{"human", "agent", "unknown"}},
	}
	writeFields := func() map[string]any {
		fields := map[string]any{
			"artifact_id":  id,
			"revision_id":  id,
			"operation_id": id,
			"body":         map[string]any{"type": "string", "minLength": 1, "maxLength": 4096, "x-maxUtf8Bytes": 4096, "description": "plain text; nonblank after trimming and no NUL"},
		}
		for key, value := range authorFields {
			fields[key] = value
		}
		return fields
	}
	object := func(required []string, properties map[string]any) map[string]any {
		return map[string]any{"type": "object", "required": required, "properties": properties, "additionalProperties": false}
	}
	definitions := feedbackAnchorDefinitions(id, sha, quote)
	for name, definition := range feedbackSyncResponseDefinitions(id) {
		definitions[name] = definition
	}
	anchor := map[string]any{
		"type": "object",
		"oneOf": []any{
			map[string]any{"$ref": "#/$defs/revision_only_anchor"},
			map[string]any{"$ref": "#/$defs/live_hint_anchor"},
			map[string]any{"$ref": "#/$defs/stored_projection_anchor"},
			map[string]any{"$ref": "#/$defs/markdown_source_anchor"},
			map[string]any{"$ref": "#/$defs/markdown_rendered_anchor"},
		},
		"x-maxRawBytes": feedbackAnchorLimit,
		"description":   "client selects an anchor type; verification status and channel are server-owned",
	}
	createFields := writeFields()
	createFields["anchor"] = anchor
	replyFields := writeFields()
	threadModerationFields := map[string]any{
		"artifact_id": id, "revision_id": id, "operation_id": id,
		"action":           map[string]any{"type": "string", "enum": []string{"resolve", "reopen"}},
		"expected_version": map[string]any{"type": "integer", "minimum": json.Number("1"), "maximum": json.Number("18446744073709551615"), "description": "positive uint64 thread version"},
	}
	commentDeleteFields := map[string]any{
		"artifact_id": id, "revision_id": id, "operation_id": id,
		"expected_version": map[string]any{"type": "integer", "minimum": json.Number("1"), "maximum": json.Number("18446744073709551615"), "description": "positive uint64 thread version"},
	}
	for key, value := range authorFields {
		threadModerationFields[key] = value
		commentDeleteFields[key] = value
	}
	queryRevision := map[string]any{"type": "string", "pattern": "^[0-9a-f]{32}$"}
	queryLimit := map[string]any{"type": "string", "pattern": "^(?:[1-9]|[1-9][0-9]|100)$", "default": "50", "description": "canonical decimal count of whole items, 1–100"}
	queryDiscussionLimit := map[string]any{"type": "string", "pattern": "^(?:[1-9]|[1-4][0-9]|50)$", "default": "10", "description": "canonical decimal count of whole discussion records, 1–50"}
	queryDeltaLimit := map[string]any{"type": "string", "pattern": "^(?:[1-9]|[1-4][0-9]|50)$", "default": "50", "description": "canonical decimal count of whole events, 1–50"}
	queryTargetBytes := map[string]any{"type": "string", "pattern": "^(?:10(?:2[4-9]|[3-9][0-9])|1[1-9][0-9]{2}|[2-9][0-9]{3}|1[0-5][0-9]{3}|16(?:[0-2][0-9]{2}|3[0-7][0-9]|38[0-4]))$", "default": "8192", "description": "canonical decimal serialized-byte target, 1024–16384; a single whole item may exceed the target but never the hard page limit"}
	queryCursor := map[string]any{"type": "string", "minLength": 1, "maxLength": feedbackCursorLimit, "pattern": "^[A-Za-z0-9_-]+$", "description": "opaque unpadded base64url cursor; current v2 responses are 91 characters"}
	syncCursor := map[string]any{"type": "string", "minLength": 1, "maxLength": discussionCursorMax, "pattern": "^[A-Za-z0-9_-]+$", "description": "opaque unpadded base64url synchronization cursor; v2 responses are 78 characters"}
	schema := map[string]any{
		"$schema":        "https://json-schema.org/draft/2020-12/schema",
		"schema_version": 1,
		"service":        "AI Drop public feedback API",
		"bases": map[string]any{
			"rest":         feedbackRESTBase,
			"viewer_write": feedbackViewerBase,
			"management":   "/api/v1/projects/{project}/artifacts/{artifact}",
		},
		"path_parameters": map[string]any{
			"project":  map[string]any{"type": "string", "minLength": 1, "maxLength": 63, "pattern": "^[a-z0-9]+(?:-[a-z0-9]+)*$", "description": "lowercase ASCII kebab-case project slug"},
			"artifact": map[string]any{"type": "string", "minLength": 1, "maxLength": 63, "pattern": "^[a-z0-9]+(?:-[a-z0-9]+)*$", "description": "lowercase ASCII kebab-case artifact slug"},
			"thread":   id,
			"comment":  id,
		},
		"limits": map[string]any{
			"raw_json_bytes":                          feedbackRawBodyLimit,
			"comment_utf8_bytes":                      4096,
			"raw_anchor_value_bytes":                  feedbackAnchorLimit,
			"raw_query_bytes":                         feedbackQueryLimit,
			"cursor_unpadded_base64url_chars":         feedbackCursorLimit,
			"page_serialized_json_bytes":              feedbackPageLimit,
			"page_items_default":                      feedbackPageDefault,
			"page_items_max":                          feedbackPageMax,
			"active_feedback_operations_process_wide": feedbackActiveLimit,
			"queued_feedback_operations_process_wide": feedbackQueueLimit,
			"queue_wait_ms":                           feedbackQueueWait.Milliseconds(),
			"response_budget_ms":                      feedbackBudget.Milliseconds(),
			"retry_after_seconds":                     2,
			"discussion_items_default":                discussionPageDefault,
			"discussion_items_max":                    discussionPageMax,
			"discussion_preview_comments_max":         discussionPreviewMax,
			"sync_page_target_bytes_default":          discussionTargetBytes,
			"sync_page_hard_bytes":                    discussionPageHardLimit,
			"sync_cursor_unpadded_base64url_chars":    discussionCursorMax,
			"sync_metadata_bytes_max":                 feedbackReadMetadataLimit,
			"sync_snapshot_bytes_max":                 feedbackReadSnapshotLimit,
			"sync_retained_revisions_max":             feedbackReadRevisionLimit,
			"sync_threads_max":                        feedbackReadThreadLimit,
			"sync_events_max":                         feedbackReadEventLimit,
		},
		"queries": map[string]any{
			"summary":     map[string]any{"type": "object", "allowed": []string{"revision_id"}, "properties": map[string]any{"revision_id": queryRevision}, "additionalProperties": false},
			"threads":     map[string]any{"type": "object", "allowed": []string{"revision_id", "limit", "cursor"}, "properties": map[string]any{"revision_id": queryRevision, "limit": queryLimit, "cursor": queryCursor}, "additionalProperties": false},
			"discussions": map[string]any{"type": "object", "allowed": []string{"limit", "target_bytes", "cursor"}, "properties": map[string]any{"limit": queryDiscussionLimit, "target_bytes": queryTargetBytes, "cursor": syncCursor}, "additionalProperties": false},
			"deltas":      map[string]any{"type": "object", "allowed": []string{"after", "limit", "target_bytes", "cursor"}, "properties": map[string]any{"after": map[string]any{"type": "string", "pattern": "^0$", "description": "only 0 is accepted without an artifact-bound checkpoint cursor"}, "limit": queryDeltaLimit, "target_bytes": queryTargetBytes, "cursor": syncCursor}, "additionalProperties": false},
			"thread":      map[string]any{"type": "object", "allowed": []string{"revision_id"}, "properties": map[string]any{"revision_id": queryRevision}, "additionalProperties": false},
			"comments":    map[string]any{"type": "object", "allowed": []string{"revision_id", "limit", "cursor"}, "properties": map[string]any{"revision_id": queryRevision, "limit": queryLimit, "cursor": queryCursor}, "additionalProperties": false},
			"events":      map[string]any{"type": "object", "allowed": []string{"revision_id", "limit", "cursor"}, "properties": map[string]any{"revision_id": queryRevision, "limit": queryLimit, "cursor": queryCursor}, "additionalProperties": false},
			"rules": []string{
				"revision_id must identify a retained revision; omission selects artifact-wide summary/list and the scoped thread revision for comments/events",
				"only paginated routes accept limit and cursor; all writes and schema discovery reject every query parameter",
				"duplicate, unknown, blank and malformed parameters are rejected; limit is canonical decimal",
			},
		},
		"cursor": map[string]any{
			"encoding": "v2 responses are unpadded base64url of a fixed 68-byte tuple (91 characters); inputs also accept previously issued v1 JSON tuples up to 256 characters",
			"v2_layout": []string{
				"byte 0: version 2; byte 1: view code (1 threads, 2 comments, 3 events)",
				"bytes 2-17: artifact ID bytes; byte 18: revision/thread presence flags (bits 0/1)",
				"bytes 19-34: revision ID bytes or zero; bytes 35-50: thread ID bytes or zero",
				"byte 51: effective page limit; bytes 52-59: snapshot version uint64 big-endian",
				"bytes 60-67: last delivered sequence uint64 big-endian",
			},
			"tuple": object(
				[]string{"cursor_version", "view", "artifact_id", "revision_id", "thread_id", "limit", "snapshot_version", "last_sequence"},
				map[string]any{
					"cursor_version":   map[string]any{"const": 2},
					"view":             map[string]any{"type": "string", "enum": []string{"threads", "comments", "events"}},
					"artifact_id":      id,
					"revision_id":      map[string]any{"oneOf": []any{id, map[string]any{"const": ""}}},
					"thread_id":        map[string]any{"oneOf": []any{id, map[string]any{"const": ""}}},
					"limit":            map[string]any{"type": "integer", "minimum": 1, "maximum": feedbackPageMax},
					"snapshot_version": map[string]any{"type": "integer", "minimum": 1},
					"last_sequence":    map[string]any{"type": "integer", "minimum": 0, "description": "last delivered sequence; zero is allowed only for a comments continuation before its first item"},
				},
			),
			"binding": []string{"view", "artifact_id", "revision_id filter", "thread_id", "effective limit", "snapshot_version", "last_sequence"},
			"order":   "ascending create/comment/event sequence; a mutation or recreated artifact makes a cursor stale",
		},
		"synchronization_cursor": map[string]any{
			"encoding": "v2 fixed 58-byte tuple encoded as 78 unpadded base64url characters",
			"layout":   []string{"byte 0: cursor/schema version 2; byte 1: snapshot page, fixed-watermark delta page, or artifact-bound checkpoint kind", "bytes 2–17: artifact identity", "bytes 18–33: endpoint and query scope digest (checkpoints use a schema-bound checkpoint scope)", "bytes 34–41: snapshot version for discovery (zero for deltas/checkpoints)", "bytes 42–49: fixed event watermark for delta pages (zero for snapshots/checkpoints)", "bytes 50–57: last delivered thread/event sequence or checkpoint sequence"},
			"binding":  []string{"cursor/schema version", "artifact identity", "endpoint and normalized query for bounded page cursors", "fixed snapshot version or delta watermark", "last delivered item or completed checkpoint"},
			"handoff":  "a complete discovery page returns events_cursor at its exact snapshot watermark; a complete delta page returns checkpoint_cursor for the next pull; partial delta pages return next_cursor tied to the fixed watermark",
			"expiry":   "no time expiry; discovery page cursors require an unchanged snapshot; checkpoint and delta cursors require the same artifact identity and retained event sequence",
			"restart":  "409 restart_required for a changed discovery snapshot or an artifact/history identity that no longer reaches a checkpoint or delta watermark",
		},
		"operations": map[string]any{
			"schema":         map[string]any{"method": "GET", "path": feedbackRESTBase + "/schema", "query": "none"},
			"summary":        map[string]any{"method": "GET", "path": feedbackRESTBase + "/summary", "query": "queries.summary"},
			"threads":        map[string]any{"method": "GET", "path": feedbackRESTBase + "/threads", "query": "queries.threads", "response_items": "threads"},
			"discussions":    map[string]any{"method": "GET", "path": feedbackRESTBase + "/discussions", "query": "queries.discussions", "response_schema": map[string]any{"$ref": "#/$defs/discussion_page"}, "response_items": "threads", "includes": []string{"summary", "current state", "originating context", "reply_count", "recent_activity", "up to two surviving attributed previews"}, "snapshot_version": "fixed for every page; a mutation requires an explicit restart", "delta_handoff": "events_cursor is returned only with a complete snapshot", "source": "never included"},
			"deltas":         map[string]any{"method": "GET", "path": feedbackRESTBase + "/events", "query": "queries.deltas", "response_schema": map[string]any{"$ref": "#/$defs/delta_page"}, "response_items": "events", "watermark": "fixed on the first page; later appends wait for the next pull", "checkpoint": "checkpoint_cursor is returned only after a complete pull; nonzero raw after offsets are rejected", "comment_bodies": "never included; deletion is an ordered body-free delete_comment event"},
			"thread":         map[string]any{"method": "GET", "path": feedbackRESTBase + "/threads/{thread}", "query": "queries.thread"},
			"comments":       map[string]any{"method": "GET", "path": feedbackRESTBase + "/threads/{thread}/comments", "query": "queries.comments", "response_items": "comments", "deleted_comments": "omitted"},
			"events":         map[string]any{"method": "GET", "path": feedbackRESTBase + "/threads/{thread}/events", "query": "queries.events", "response_items": "events", "comment_bodies": "never included; deletion tombstones are body-free"},
			"create":         map[string]any{"method": "POST", "path": feedbackRESTBase + "/feedback", "content_type": "one application/json with optional charset=UTF-8", "content_encoding": "absent or identity", "request_schema": object([]string{"artifact_id", "revision_id", "operation_id", "anchor", "body"}, createFields)},
			"reply":          map[string]any{"method": "POST", "path": feedbackRESTBase + "/threads/{thread}/comments", "content_type": "one application/json with optional charset=UTF-8", "content_encoding": "absent or identity", "request_schema": object([]string{"artifact_id", "revision_id", "operation_id", "body"}, replyFields), "thread_id": "selected by path; request body thread_id is rejected"},
			"viewer_create":  map[string]any{"method": "POST", "path": feedbackViewerBase + "/feedback", "request_schema": "operations.create.request_schema", "channel": "web"},
			"viewer_reply":   map[string]any{"method": "POST", "path": feedbackViewerBase + "/threads/{thread}/comments", "request_schema": "operations.reply.request_schema", "channel": "web"},
			"resolve_reopen": map[string]any{"method": "PATCH", "path": feedbackManagementBase, "bearer_required": true, "content_type": "one application/json with optional charset=UTF-8", "content_encoding": "absent or identity", "request_schema": object([]string{"artifact_id", "revision_id", "operation_id", "action", "expected_version"}, threadModerationFields), "action": []string{"resolve", "reopen"}},
			"delete_comment": map[string]any{"method": "POST", "path": feedbackManagementBase + "/comments/{comment}/delete", "bearer_required": true, "content_type": "one application/json with optional charset=UTF-8", "content_encoding": "absent or identity", "request_schema": object([]string{"artifact_id", "revision_id", "operation_id", "expected_version"}, commentDeleteFields), "action": "selected by path"},
		},
		"$defs": definitions,
		"response_contract": map[string]any{
			"cache_control":      "no-store",
			"read_headers":       map[string]any{"ETag": "strong representation-specific entity tag", "X-AI-Drop-Feedback-Version": "decimal snapshot version", "Retry-After": "seconds when retry is indicated"},
			"comment_body":       "plain text in JSON; clients render it as escaped text, never executable HTML",
			"attribution":        []string{"author_id", "author_name", "author_kind", "identity_status", "submission_channel"},
			"channel":            "server-derived from the matched write route; web does not prove a browser or human identity",
			"context":            "selection metadata only; full artifact source and generated contribution spans are omitted",
			"discussion_preview": "up to two whole surviving comments with author_id, author_name, author_kind, identity_status and submission_channel; previews are removed only as whole comments when needed to satisfy the 16384-byte hard limit; preview_truncated and comments_next_cursor continue from the last preview delivered, including before the first comment when none fit",
			"synchronization":    "discussion pages target 8192 serialized JSON bytes and never exceed 16384; delta pages use the same bounds; complete and partial are explicit; UTF-8 comment bodies are not split",
			"bounded_read":       "new source-free summary/discovery/thread/delta reads reject metadata over 1048576 bytes, snapshots over 8388608 bytes, more than 16384 retained revisions, more than 20000 threads or more than 20000 events before unbounded work; cancellation ends validation/scanning and no partial result or cursor is returned",
			"delta_deletion":     "create/reply events omit the mutable deleted flag; a later body-free delete_comment event carries the tombstone so fixed-watermark pages remain stable",
		},
		"cors": map[string]any{
			"public_methods":             []string{"GET", "POST"},
			"public_request_headers":     []string{"Content-Type"},
			"management_methods":         map[string]string{"resolve_reopen": "PATCH", "delete_comment": "POST"},
			"management_request_headers": []string{"Authorization", "Content-Type"},
			"exposed_response_headers":   []string{"ETag", "X-AI-Drop-Feedback-Version", "Retry-After"},
			"origin":                     "configured exact origin or actual same-origin loopback; absent Origin is allowed for direct JSON agents",
			"rejected":                   []string{"null", "duplicate", "malformed", "foreign"},
			"credentials":                false,
		},
		"errors": map[string]any{
			"400 invalid_feedback_path":           "thread or comment path ID is not 32 lowercase hexadecimal characters",
			"400 invalid_feedback":                "malformed, duplicate, null, unknown or invalid JSON fields or anchor",
			"400 invalid_slug":                    "project or artifact path is invalid",
			"400 invalid_query":                   "unknown, duplicate, blank, malformed, unsupported or out-of-range query parameter",
			"400 invalid_cursor":                  "malformed cursor or cursor bound to another view/filter/thread/limit",
			"400 identity_cursor_required":        "nonzero delta offsets require an artifact-bound cursor returned by a complete snapshot or delta pull",
			"403 invalid_origin":                  "Origin is null, duplicate, malformed or not allowed",
			"403 invalid_preflight":               "CORS preflight requests an unsupported method or header",
			"401 unauthorized":                    "management moderation and every MCP operation require the existing bearer token",
			"405 method_not_allowed":              "method is not supported on this operation",
			"400 invalid_body":                    "request body could not be read before the response deadline",
			"404 feedback_unavailable":            "artifact, retained revision, thread or comment is unavailable",
			"409 idempotency_conflict":            "operation_id is bound to another intent",
			"409 stale_version":                   "expected_version does not match the thread version",
			"409 state_conflict":                  "thread already has the requested state",
			"409 stale_cursor":                    "snapshot changed or artifact identity was recreated; restart pagination",
			"409 restart_required":                "discovery snapshot changed or the delta artifact/history no longer reaches its watermark; restart discovery or take a new snapshot",
			"413 payload_too_large":               "raw JSON exceeds 8192 bytes",
			"413 anchor_too_large":                "raw anchor value exceeds 2048 bytes",
			"413 feedback_page_item_too_large":    "one whole discussion/event item or discussion record without previews exceeds the 16384-byte hard page limit",
			"415 unsupported_media_type":          "writes require exactly one application/json Content-Type with optional UTF-8 charset",
			"415 unsupported_content_encoding":    "writes allow absent Content-Encoding or identity only",
			"422 stored_projection_unavailable":   "trusted stored projection validation is not installed or available; this build has the AID-26.15 adapter",
			"429 feedback_overloaded":             "four active operations and eight queued; Retry-After is 2 seconds",
			"500 internal_error":                  "unexpected feedback operation failure",
			"503 feedback_storage_unavailable":    "revision storage is unavailable",
			"503 feedback_read_unavailable":       "retained feedback exceeds bounded metadata, snapshot or collection limits; no partial result was returned",
			"503 feedback_validation_busy":        "stored projection validation is busy; retry the same intent",
			"503 feedback_validation_unavailable": "retained source validation is unavailable or retained metadata exceeds stored projection validation limits",
			"503 feedback_timeout":                "response budget expired before storage work began; retrying the same operation ID is determinate",
			"503 feedback_outcome_uncertain":      "write began but outlived the response budget; retry the identical intent with the same operation_id",
		},
		"abuse_and_operations": []string{
			"Anonymous access permits spam, impersonation and disk growth; Origin and CORS are not authentication and do not stop direct agents.",
			"No source-IP limiter is applied because no trusted-proxy policy exists. Monitor host exposure, retained feedback volume, disk capacity and backups; use management moderation or explicit artifact deletion.",
			"/mcp remains bearer-authenticated. Publication, update, deletion and moderation remain management-authenticated.",
		},
	}
	extendOriginalSchema(schema)
	return schema
}

func feedbackSyncResponseDefinitions(id map[string]any) map[string]any {
	object := func(required []string, properties map[string]any) map[string]any {
		return map[string]any{"type": "object", "required": required, "properties": properties, "additionalProperties": false}
	}
	integer := func() map[string]any {
		return map[string]any{"type": "integer", "minimum": json.Number("0"), "maximum": json.Number("18446744073709551615")}
	}
	count := map[string]any{"type": "integer", "minimum": 0}
	anchor := map[string]any{
		"type": "object",
		"oneOf": []any{
			map[string]any{"$ref": "#/$defs/revision_only_anchor"},
			map[string]any{"$ref": "#/$defs/live_hint_anchor"},
			map[string]any{"$ref": "#/$defs/stored_projection_anchor"},
			map[string]any{"$ref": "#/$defs/markdown_source_anchor"},
			map[string]any{"$ref": "#/$defs/markdown_rendered_anchor"},
		},
	}
	context := object([]string{"anchor", "verification_status", "live_page_verified"}, map[string]any{
		"anchor": anchor,
		"verification_status": map[string]any{"type": "string", "enum": []string{
			string(storage.FeedbackUnverified), string(storage.FeedbackVerifiedSource), string(storage.FeedbackVerifiedProjection),
		}},
		"live_page_verified": map[string]any{"type": "boolean"},
	})
	attribution := map[string]any{
		"author_id":          map[string]any{"type": "string", "maxLength": 128, "pattern": "^[A-Za-z0-9._:-]*$"},
		"author_name":        map[string]any{"type": "string", "maxLength": 128, "x-maxUtf8Bytes": 512},
		"author_kind":        map[string]any{"type": "string", "enum": []string{"human", "agent", "unknown"}},
		"identity_status":    map[string]any{"type": "string", "const": "declared"},
		"submission_channel": map[string]any{"type": "string", "enum": []string{string(storage.FeedbackREST), string(storage.FeedbackWeb), string(storage.FeedbackManagementMCP)}},
	}
	attributionSchema := object([]string{"author_id", "author_name", "author_kind", "identity_status", "submission_channel"}, attribution)
	thread := object([]string{"thread_id", "revision_id", "context", "state", "version"}, map[string]any{
		"thread_id":   id,
		"revision_id": id,
		"context":     context,
		"state":       map[string]any{"type": "string", "enum": []string{string(storage.FeedbackStateOpen), string(storage.FeedbackStateResolved)}},
		"version":     integer(),
	})
	activityProperties := map[string]any{
		"sequence":       integer(),
		"thread_id":      id,
		"action":         map[string]any{"type": "string", "enum": []string{string(storage.FeedbackCreated), string(storage.FeedbackReplied), string(storage.FeedbackResolved), string(storage.FeedbackReopened), string(storage.FeedbackCommentDeleted)}},
		"state":          map[string]any{"type": "string", "enum": []string{string(storage.FeedbackStateOpen), string(storage.FeedbackStateResolved)}},
		"thread_version": integer(),
		"artifact_id":    id,
		"revision_id":    id,
		"comment_id":     id,
	}
	for key, value := range attribution {
		activityProperties[key] = value
	}
	activityRequired := []string{
		"sequence", "thread_id", "action", "state", "thread_version", "artifact_id", "revision_id",
		"author_id", "author_name", "author_kind", "identity_status", "submission_channel",
	}
	activity := object(activityRequired, activityProperties)
	eventProperties := maps.Clone(activityProperties)
	eventProperties["context"] = context
	event := object(append(activityRequired, "context"), eventProperties)
	preview := object([]string{"thread_id", "comment_id", "revision_id", "sequence", "body", "attribution"}, map[string]any{
		"thread_id": id, "comment_id": id, "revision_id": id, "sequence": integer(),
		"body":        map[string]any{"type": "string", "minLength": 1, "maxLength": 4096, "x-maxUtf8Bytes": 4096},
		"attribution": attributionSchema,
	})
	threadCardProperties := map[string]any{
		"thread": thread, "created_by": attributionSchema,
		"comment_count": count, "reply_count": count,
		"recent_activity":      map[string]any{"$ref": "#/$defs/discussion_activity"},
		"preview":              map[string]any{"type": "array", "items": preview, "maxItems": discussionPreviewMax},
		"preview_truncated":    map[string]any{"type": "boolean"},
		"comments_next_cursor": map[string]any{"type": "string", "maxLength": feedbackCursorLimit, "pattern": "^[A-Za-z0-9_-]+$"},
	}
	threadCard := object([]string{"thread", "created_by", "comment_count", "reply_count", "recent_activity", "preview", "preview_truncated"}, threadCardProperties)
	summary := object([]string{"artifact_id", "version", "thread_count", "open_thread_count", "resolved_thread_count", "comment_count"}, map[string]any{
		"artifact_id": id, "revision_id": id, "version": integer(),
		"thread_count": count, "open_thread_count": count, "resolved_thread_count": count, "comment_count": count,
	})
	pageCommon := map[string]any{
		"schema_version": map[string]any{"type": "integer", "const": discussionSchemaVersion},
		"artifact_id":    id,
		"target_bytes":   map[string]any{"type": "integer", "minimum": 1024, "maximum": discussionPageHardLimit},
		"complete":       map[string]any{"type": "boolean"},
		"partial":        map[string]any{"type": "boolean"},
		"next_cursor":    map[string]any{"type": "string", "maxLength": discussionCursorMax, "pattern": "^[A-Za-z0-9_-]+$"},
	}
	discussionProperties := make(map[string]any, len(pageCommon)+4)
	for key, value := range pageCommon {
		discussionProperties[key] = value
	}
	discussionProperties["snapshot_version"] = integer()
	discussionProperties["watermark"] = integer()
	discussionProperties["summary"] = summary
	discussionProperties["threads"] = map[string]any{"type": "array", "items": threadCard, "maxItems": discussionPageMax}
	discussionProperties["events_cursor"] = map[string]any{"type": "string", "maxLength": discussionCursorMax, "pattern": "^[A-Za-z0-9_-]+$", "description": "artifact-bound delta start cursor; present only after the complete snapshot"}
	discussionPage := object([]string{"schema_version", "artifact_id", "snapshot_version", "watermark", "target_bytes", "summary", "threads", "complete", "partial"}, discussionProperties)
	deltaProperties := make(map[string]any, len(pageCommon)+7)
	for key, value := range pageCommon {
		deltaProperties[key] = value
	}
	deltaProperties["after_sequence"] = integer()
	deltaProperties["watermark"] = integer()
	deltaProperties["current_version"] = integer()
	deltaProperties["last_sequence"] = integer()
	deltaProperties["events"] = map[string]any{"type": "array", "items": event, "maxItems": discussionPageMax}
	deltaProperties["newer_events_available"] = map[string]any{"type": "boolean"}
	deltaProperties["checkpoint_cursor"] = map[string]any{"type": "string", "maxLength": discussionCursorMax, "pattern": "^[A-Za-z0-9_-]+$", "description": "artifact-bound cursor for the next pull; present only after a complete fixed-watermark pull"}
	deltaPage := object([]string{"schema_version", "artifact_id", "after_sequence", "watermark", "current_version", "last_sequence", "target_bytes", "events", "complete", "partial", "newer_events_available"}, deltaProperties)

	return map[string]any{
		"feedback_context":         context,
		"feedback_thread":          thread,
		"feedback_event":           event,
		"feedback_comment_preview": preview,
		"discussion_activity":      activity,
		"discussion_thread":        threadCard,
		"feedback_summary":         summary,
		"discussion_page":          discussionPage,
		"delta_page":               deltaPage,
	}
}

func feedbackAnchorDefinitions(id, sha, quote map[string]any) map[string]any {
	object := func(required []string, properties map[string]any) map[string]any {
		return map[string]any{"type": "object", "required": required, "properties": properties, "additionalProperties": false}
	}
	origin := object([]string{"artifact_id", "revision_id", "source_sha256"}, map[string]any{
		"artifact_id": id, "revision_id": id, "source_sha256": sha,
	})
	return map[string]any{
		"revision_only_anchor": object([]string{"type"}, map[string]any{"type": map[string]any{"const": "revision_only"}}),
		"live_hint_anchor": object([]string{"type", "live_hint"}, map[string]any{
			"type": map[string]any{"const": "live_hint"},
			"live_hint": object([]string{"quote"}, map[string]any{
				"quote":    quote,
				"path":     map[string]any{"type": "string", "maxLength": feedbackAnchorLimit},
				"dom_hint": map[string]any{"type": "string", "maxLength": feedbackAnchorLimit},
			}),
		}),
		"stored_projection_anchor": object([]string{"type", "stored_projection"}, map[string]any{
			"type": map[string]any{"const": "stored_projection"},
			"stored_projection": object([]string{"file_path", "file_sha256", "mapping_version", "units", "start", "end", "quote"}, map[string]any{
				"file_path": map[string]any{"type": "string", "maxLength": feedbackAnchorLimit}, "file_sha256": sha,
				"mapping_version": map[string]any{"const": htmlprojection.Version}, "units": map[string]any{"const": htmlprojection.Units},
				"start": map[string]any{"type": "integer", "minimum": 0}, "end": map[string]any{"type": "integer", "minimum": 1}, "quote": quote,
			}),
		}),
		"markdown_source_anchor": object([]string{"type", "markdown_source"}, map[string]any{
			"type": map[string]any{"const": "markdown_source"},
			"markdown_source": object([]string{"version", "origin", "start_byte", "end_byte", "quote"}, map[string]any{
				"version": map[string]any{"const": mdview.SourceVersion}, "origin": origin,
				"start_byte": map[string]any{"type": "integer", "minimum": 0}, "end_byte": map[string]any{"type": "integer", "minimum": 1}, "quote": quote,
			}),
		}),
		"markdown_rendered_anchor": object([]string{"type", "markdown_rendered"}, map[string]any{
			"type": map[string]any{"const": "markdown_rendered"},
			"markdown_rendered": object([]string{"version", "origin", "block", "start_utf16", "end_utf16", "quote"}, map[string]any{
				"version": map[string]any{"const": mdview.RenderedVersion}, "origin": origin,
				"block": map[string]any{"type": "integer", "minimum": 1}, "start_utf16": map[string]any{"type": "integer", "minimum": 0},
				"end_utf16": map[string]any{"type": "integer", "minimum": 1}, "quote": quote,
			}),
		}),
	}
}
