package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"
	"unicode/utf8"

	"aidrop/internal/htmlprojection"
	"aidrop/internal/mdview"
	"aidrop/internal/storage"
)

const (
	contextEnvelopeLimit   = 12 << 10
	contextFileLimit       = 8 << 10
	contextEnvelopeReserve = 512
	contextCursorEntries   = 64
	contextCursorTTL       = 2 * time.Minute
	contextRangesPerPage   = 16
	contextCursorBytes     = 16
	contextCursorChars     = 2 * contextCursorBytes
	excerptQueryWireLimit  = feedbackRawBodyLimit + len("&cursor=") + contextCursorChars
	excerptMCPWireLimit    = feedbackRawBodyLimit + len(`,"cursor":""`) + contextCursorChars
)

type contextOperation string

const (
	originalContext contextOperation = "original_context"
	originalFiles   contextOperation = "revision_files"
	originalExcerpt contextOperation = "revision_excerpt"
)

// The entire validated query is compared before accepting a continuation.
// Artifact and revision IDs pin a publication through slug reuse and updates.
type originalQuery struct {
	ref             storage.RetainedRevision
	op              contextOperation
	thread, comment string
	path, digest    string
	start           int64
	limit           int
}

type originalCursor struct {
	query       originalQuery
	expires     time.Time
	candidate   *storage.HTMLCandidateContinuation
	evidence    []storage.OriginalTextEvidence
	rangeOffset int
	fileOffset  int
	nextByte    int64
}

type originalCursors struct {
	mu      sync.Mutex
	entries map[string]originalCursor
}

func (c *originalCursors) load(token string, query originalQuery, now time.Time) (originalCursor, error) {
	if token == "" {
		return originalCursor{query: query, expires: now.Add(contextCursorTTL), nextByte: query.start}, nil
	}
	if !storage.ValidRevisionID(token) {
		return originalCursor{}, invalidOriginalCursor()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, found := c.entries[token]
	if !found || !now.Before(entry.expires) {
		delete(c.entries, token)
		return originalCursor{}, feedbackError(http.StatusConflict, "context_restart_required", "continuation expired or is unavailable; repeat the original request without a cursor")
	}
	if entry.query != query {
		return originalCursor{}, invalidOriginalCursor()
	}
	return entry, nil
}

func invalidOriginalCursor() error {
	return feedbackError(http.StatusBadRequest, "invalid_context_cursor", "continuation is malformed or belongs to a different operation, origin or query")
}

func (c *originalCursors) save(entry originalCursor, now time.Time) (string, error) {
	if !now.Before(entry.expires) {
		return "", feedbackError(http.StatusConflict, "context_restart_required", "continuation expired; repeat the original request without a cursor")
	}
	var raw [contextCursorBytes]byte
	rand.Read(raw[:])
	token := hex.EncodeToString(raw[:])
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]originalCursor)
	}
	var oldest string
	for key, saved := range c.entries {
		if !now.Before(saved.expires) {
			delete(c.entries, key)
		} else if oldest == "" || saved.expires.Before(c.entries[oldest].expires) {
			oldest = key
		}
	}
	if len(c.entries) >= contextCursorEntries {
		delete(c.entries, oldest)
	}
	c.entries[token] = entry
	return token, nil
}

type originalContextResponse struct {
	ArtifactID    string                         `json:"artifact_id"`
	ThreadID      string                         `json:"thread_id"`
	RevisionID    string                         `json:"revision_id"`
	Origin        originalContextOrigin          `json:"origin"`
	Comment       *originalComment               `json:"comment,omitempty"`
	Outcome       string                         `json:"outcome"`
	Complete      bool                           `json:"complete"`
	Reason        string                         `json:"reason,omitempty"`
	FilesExamined int                            `json:"files_examined,omitempty"`
	FilesSearched int                            `json:"files_searched,omitempty"`
	FirstGap      *storage.HTMLCandidateGap      `json:"first_gap,omitempty"`
	Evidence      []storage.OriginalTextEvidence `json:"evidence,omitempty"`
	RangeOffset   int                            `json:"contribution_offset,omitempty"`
	Next          string                         `json:"next_cursor,omitempty"`
	EvidenceNext  string                         `json:"evidence_cursor,omitempty"`
}

type originalContextOrigin struct {
	Anchor             *storage.FeedbackAnchor      `json:"anchor,omitempty"`
	AnchorType         storage.FeedbackAnchorType   `json:"anchor_type"`
	VerificationStatus storage.FeedbackVerification `json:"verification_status"`
	LivePageVerified   bool                         `json:"live_page_verified"`
	AnchorOmitted      bool                         `json:"anchor_omitted,omitempty"`
}

type originalComment struct {
	ID string `json:"comment_id"`
	storage.FeedbackAttribution
}

type originalFilesResponse struct {
	ArtifactID string                     `json:"artifact_id"`
	RevisionID string                     `json:"revision_id"`
	Format     storage.Format             `json:"format"`
	EntryPoint string                     `json:"entry_point,omitempty"`
	Files      []storage.RetainedTextFile `json:"files"`
	Complete   bool                       `json:"complete"`
	Next       string                     `json:"next_cursor,omitempty"`
}

type originalExcerptResponse struct {
	ArtifactID string `json:"artifact_id"`
	RevisionID string `json:"revision_id"`
	Units      string `json:"units"`
	storage.RetainedTextExcerpt
	Complete bool   `json:"complete"`
	Next     string `json:"next_cursor,omitempty"`
}

func (q originalQuery) validate() error {
	if err := validateFeedbackPath(q.ref.Project, q.ref.Artifact); err != nil {
		return err
	}
	if !storage.ValidRevisionID(q.ref.ArtifactID) || !storage.ValidRevisionID(q.ref.RevisionID) {
		return invalidOriginalQuery("artifact_id and revision_id must be 32 lowercase hexadecimal characters")
	}
	switch q.op {
	case originalContext:
		if (q.thread == "" && q.comment == "") || (q.thread != "" && !storage.ValidRevisionID(q.thread)) ||
			(q.comment != "" && !storage.ValidRevisionID(q.comment)) {
			return invalidOriginalQuery("supply a thread_id or comment_id (32 lowercase hexadecimal characters)")
		}
	case originalExcerpt:
		if q.path != "" && storage.ValidateSitePath(q.path) != nil {
			return invalidOriginalQuery("file_path must be a retained relative path")
		}
		if len(q.digest) != 64 || !storage.ValidRevisionID(q.digest[:32]) || !storage.ValidRevisionID(q.digest[32:]) ||
			q.start < 0 || q.start > 1<<53-1 || q.limit < utf8.UTFMax || q.limit > storage.RetainedTextExcerptBytes {
			return invalidOriginalQuery("supply a lowercase SHA-256 digest, a nonnegative start_byte and an optional limit_bytes from 4 to 2048")
		}
	}
	return nil
}

func invalidOriginalQuery(message string) error {
	return feedbackError(http.StatusBadRequest, "invalid_query", message)
}

func originalOptionalInt(values url.Values, field string, minimum, maximum, fallback int64) (int64, error) {
	value, exists := values[field]
	if !exists {
		return fallback, nil
	}
	number, err := strconv.ParseInt(value[0], 10, 64)
	if err != nil || number < minimum || number > maximum || strconv.FormatInt(number, 10) != value[0] {
		return 0, invalidOriginalQuery(field + " must be a canonical decimal within the documented range")
	}
	return number, nil
}

func parseOriginalQuery(r *http.Request, op contextOperation) (originalQuery, string, error) {
	q := originalQuery{op: op, ref: storage.RetainedRevision{Project: r.PathValue("project"), Artifact: r.PathValue("artifact")}}
	if r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
		return q, "", invalidOriginalQuery("original context reads do not accept a request body")
	}
	raw := r.URL.RawQuery
	limit := feedbackRawBodyLimit
	if op == originalExcerpt {
		limit = excerptQueryWireLimit
	}
	if len(raw) > limit {
		return q, "", invalidOriginalQuery("raw query exceeds " + strconv.Itoa(limit) + " bytes")
	}
	values, err := url.ParseQuery(raw)
	if err != nil {
		return q, "", invalidOriginalQuery("query string is malformed")
	}
	keys := []string{"artifact_id", "cursor"}
	switch op {
	case originalContext:
		keys = append(keys, "revision_id", "thread_id", "comment_id")
	case originalExcerpt:
		keys = append(keys, "file_path", "file_sha256", "start_byte", "limit_bytes")
	}
	if err := validateQueryNames(values, keys...); err != nil {
		return q, "", err
	}
	token := values.Get("cursor")
	if len(raw) > feedbackRawBodyLimit {
		if token == "" {
			return q, "", invalidOriginalQuery("raw query without a cursor exceeds 8192 bytes")
		}
		if !storage.ValidRevisionID(token) {
			return q, "", invalidOriginalCursor()
		}
	}
	q.ref.ArtifactID = values.Get("artifact_id")
	q.ref.RevisionID = r.PathValue("revision")
	if op == originalContext {
		q.ref.RevisionID = values.Get("revision_id")
		q.thread, q.comment = values.Get("thread_id"), values.Get("comment_id")
	}
	if op == originalExcerpt {
		q.path, q.digest = values.Get("file_path"), values.Get("file_sha256")
		q.start, err = originalOptionalInt(values, "start_byte", 0, 1<<53-1, 0)
		if err != nil {
			return q, "", err
		}
		limit, err := originalOptionalInt(values, "limit_bytes", utf8.UTFMax, storage.RetainedTextExcerptBytes, storage.RetainedTextExcerptBytes)
		if err != nil {
			return q, "", err
		}
		q.limit = int(limit)
	}
	return q, token, nil
}

func (s *server) originalREST(op contextOperation) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q, token, err := parseOriginalQuery(r, op)
		if err != nil {
			writeFeedbackError(w, err, "")
			return
		}
		ctx, cancel := feedbackRequestReadContext(r)
		defer cancel()
		body, err, completed := runFeedbackWork(w, r, "", false, func() (json.RawMessage, error) {
			return s.readOriginal(ctx, q, token)
		})
		if !completed {
			return
		}
		if err != nil {
			var api *feedbackHTTPError
			if errors.As(err, &api) && api.status == http.StatusTooManyRequests {
				w.Header().Set("Retry-After", feedbackRetryAfter)
			}
			writeFeedbackError(w, err, "")
			return
		}
		writeFeedbackBody(w, http.StatusOK, body)
	}
}

func (s *server) readOriginal(ctx context.Context, q originalQuery, token string) (json.RawMessage, error) {
	if err := q.validate(); err != nil {
		return nil, err
	}
	cursor, err := s.originalCursors.load(token, q, time.Now())
	if err != nil {
		return nil, err
	}
	switch q.op {
	case originalContext:
		return s.readOriginalContext(ctx, cursor)
	case originalFiles:
		return s.readOriginalFiles(ctx, cursor)
	case originalExcerpt:
		return s.readOriginalExcerpt(ctx, cursor)
	default:
		return nil, invalidOriginalQuery("unsupported original context operation")
	}
}

func (s *server) readOriginalContext(ctx context.Context, cursor originalCursor) (json.RawMessage, error) {
	q := cursor.query
	view, err := s.repository.TryReadFeedbackBounded(ctx, storage.FeedbackArtifact{
		Project: q.ref.Project, Artifact: q.ref.Artifact, ArtifactID: q.ref.ArtifactID,
	}, feedbackReadLimits)
	if err != nil {
		return nil, originalReadError(err)
	}
	if view.ArtifactID() != q.ref.ArtifactID || !view.HasRevision(q.ref.RevisionID) {
		return nil, originalReadError(storage.ErrNotFound)
	}
	threadID := q.thread
	var comment *originalComment
	if q.comment != "" {
		saved, ok := view.Comment(q.comment)
		if !ok || saved.Deleted || saved.Body == nil || (threadID != "" && threadID != saved.ThreadID) {
			return nil, originalReadError(storage.ErrNotFound)
		}
		threadID = saved.ThreadID
		comment = &originalComment{saved.CommentID, saved.FeedbackAttribution}
	}
	thread, ok := view.Thread(threadID)
	if !ok || thread.RevisionID != q.ref.RevisionID {
		return nil, originalReadError(storage.ErrNotFound)
	}
	anchor := thread.Context.Anchor
	result := originalContextResponse{
		ArtifactID: q.ref.ArtifactID, RevisionID: thread.RevisionID, ThreadID: threadID, Comment: comment,
		Origin: originalContextOrigin{
			Anchor: &anchor, AnchorType: anchor.Type, VerificationStatus: thread.Context.VerificationStatus,
			LivePageVerified: thread.Context.LivePageVerified,
		},
	}

	var evidence []storage.OriginalTextEvidence
	if cursor.evidence != nil {
		// Recheck the retained files before disclosing a cached span page.
		result.Outcome = "evidence_page"
		for _, match := range cursor.evidence {
			_, err := s.repository.ReadRetainedText(ctx, q.ref, match.FilePath, match.FileSHA256, 0, 4)
			if err != nil && !errors.Is(err, storage.ErrRetainedTextEncoding) {
				return nil, originalReadError(err)
			}
		}
		evidence = cursor.evidence
	} else if anchor.Type == storage.FeedbackLiveHint {
		var report storage.HTMLCandidateResult
		if cursor.candidate != nil {
			report, err = s.repository.ContinueHTMLCandidates(ctx, cursor.candidate)
		} else {
			report, err = s.repository.FindHTMLCandidates(ctx, q.ref, storage.HTMLCandidateQuery{Quote: anchor.LiveHint.Quote})
		}
		if err != nil {
			return nil, originalReadError(err)
		}
		result.Outcome, result.Complete, result.Reason = string(report.Status), report.Complete, report.Reason
		result.FilesExamined, result.FilesSearched, result.FirstGap = report.FilesExamined, report.FilesSearched, report.FirstGap
		if report.Status != storage.HTMLCandidateUnavailable {
			for _, match := range report.Matches {
				evidence = append(evidence, storage.HTMLOriginalTextEvidence(match))
			}
		}
		if report.Continuation != nil {
			cursor.candidate = report.Continuation
			result.Next, err = s.originalCursors.save(cursor, time.Now())
			if err != nil {
				return nil, err
			}
		}
	} else {
		match, err := s.repository.RecoverRetainedAnchor(ctx, q.ref, anchor)
		switch {
		case err != nil:
			result.Outcome, result.Reason = originalRecoveryFailure(err)
		case anchor.Type == storage.FeedbackRevisionOnly:
			result.Outcome, result.Complete = "revision_only", true
		default:
			result.Outcome, result.Complete = "recovered", true
			evidence = []storage.OriginalTextEvidence{match}
		}
	}
	return s.originalEvidencePage(result, cursor, evidence)
}

func originalRecoveryFailure(err error) (string, string) {
	switch {
	case errors.Is(err, htmlprojection.ErrLimit), errors.Is(err, mdview.ErrProjectionLimit), errors.Is(err, storage.ErrHTMLMetadataLimit):
		return "incomplete", "work_limit"
	case errors.Is(err, storage.ErrHTMLBusy), errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return "incomplete", "work_interrupted"
	default:
		return "unavailable", "saved_origin_unavailable"
	}
}

func (s *server) originalEvidencePage(result originalContextResponse, cursor originalCursor, evidence []storage.OriginalTextEvidence) (json.RawMessage, error) {
	result.RangeOffset = cursor.rangeOffset
	result.Evidence = make([]storage.OriginalTextEvidence, 0, len(evidence))
	end := cursor.rangeOffset + contextRangesPerPage
	more := false
	for _, match := range evidence {
		ranges := match.Contributions
		offset := min(cursor.rangeOffset, len(ranges))
		last := min(end, len(ranges))
		match.Contributions = ranges[offset:last]
		more = more || last < len(ranges)
		result.Evidence = append(result.Evidence, match)
	}
	if more {
		cursor.candidate = nil
		cursor.evidence, cursor.rangeOffset = evidence, end
		next, err := s.originalCursors.save(cursor, time.Now())
		if err != nil {
			return nil, err
		}
		result.EvidenceNext = next
	}
	body, err := marshalOriginal(result, contextEnvelopeLimit)
	if err != nil {
		// The discussion detail carries the original full anchor. An escaped
		// quote can exceed this envelope on its own, so keep its type and
		// state here and leave the saved anchor untouched.
		result.Origin.Anchor = nil
		result.Origin.AnchorOmitted = true
		return marshalOriginal(result, contextEnvelopeLimit)
	}
	return body, nil
}

func (s *server) readOriginalFiles(ctx context.Context, cursor originalCursor) (json.RawMessage, error) {
	ref := cursor.query.ref
	page, err := s.repository.ListRetainedText(ctx, ref, cursor.fileOffset)
	if err != nil {
		return nil, originalReadError(err)
	}
	result := originalFilesResponse{
		ArtifactID: ref.ArtifactID, RevisionID: ref.RevisionID, Format: page.Format, EntryPoint: page.EntryPoint,
		Files: page.Files[:0], Next: "00000000000000000000000000000000",
	}
	empty, err := marshalOriginal(result, contextFileLimit)
	if err != nil {
		return nil, err
	}
	size := len(empty)
	for _, file := range page.Files {
		item, err := json.Marshal(file)
		if err != nil {
			return nil, err
		}
		// Reserve a separator per item, including the first.
		size += len(item) + 1
		if size > contextFileLimit-contextEnvelopeReserve {
			break
		}
		result.Files = append(result.Files, file)
	}
	count := len(result.Files)
	if count == 0 && len(page.Files) != 0 {
		return nil, originalItemTooLarge()
	}
	result.Complete = count == len(page.Files) && !page.More
	if result.Complete {
		result.Next = ""
	} else {
		cursor.fileOffset += count
		result.Next, err = s.originalCursors.save(cursor, time.Now())
		if err != nil {
			return nil, err
		}
	}
	return marshalOriginal(result, contextFileLimit)
}

func (s *server) readOriginalExcerpt(ctx context.Context, cursor originalCursor) (json.RawMessage, error) {
	q := cursor.query
	snippet, err := s.repository.ReadRetainedText(ctx, q.ref, q.path, q.digest, cursor.nextByte, q.limit)
	if err != nil {
		return nil, originalReadError(err)
	}
	result := originalExcerptResponse{ArtifactID: q.ref.ArtifactID, RevisionID: q.ref.RevisionID,
		Units: "bytes", RetainedTextExcerpt: snippet}
	for {
		result.Complete = result.End == result.File.Size
		if result.Complete {
			result.Next = ""
		} else {
			result.Next = "00000000000000000000000000000000"
		}
		body, err := marshalOriginal(result, contextEnvelopeLimit)
		encoded, encodeErr := json.Marshal(result.Text)
		if err == nil && encodeErr == nil && len(encoded) <= contextFileLimit {
			if result.Complete {
				return body, nil
			}
			cursor.nextByte = result.End
			result.Next, err = s.originalCursors.save(cursor, time.Now())
			if err != nil {
				return nil, err
			}
			return marshalOriginal(result, contextEnvelopeLimit)
		}
		split := len(result.Text) / 2
		for split > 0 && !utf8.RuneStart(result.Text[split]) {
			split--
		}
		if split == 0 {
			return nil, originalItemTooLarge()
		}
		result.Text = result.Text[:split]
		result.End = result.Start + int64(split)
	}
}

func marshalOriginal(value any, limit int) (json.RawMessage, error) {
	body, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	if len(body) > limit-contextEnvelopeReserve {
		return nil, originalItemTooLarge()
	}
	return body, nil
}

func originalItemTooLarge() error {
	return feedbackError(http.StatusRequestEntityTooLarge, "context_item_too_large", "a whole retained context or file record exceeds the response limit")
}

func originalReadError(err error) error {
	switch {
	case errors.Is(err, storage.ErrNotFound), errors.Is(err, storage.ErrFeedbackUnavailable), errors.Is(err, storage.ErrHTMLUnavailable):
		return feedbackError(http.StatusNotFound, "original_unavailable", "the pinned artifact, revision, discussion or original file is unavailable")
	case errors.Is(err, storage.ErrHTMLRange):
		return invalidOriginalQuery("the file digest or byte range does not match the retained file")
	case errors.Is(err, storage.ErrRetainedTextEncoding):
		return feedbackError(http.StatusUnprocessableEntity, "unsupported_text_encoding", "requested source range is not valid UTF-8")
	case errors.Is(err, storage.ErrHTMLBusy), errors.Is(err, storage.ErrFeedbackReadBusy):
		return feedbackError(http.StatusTooManyRequests, "feedback_overloaded", "retained source capacity is busy; retry after two seconds")
	case errors.Is(err, htmlprojection.ErrLimit), errors.Is(err, storage.ErrHTMLMetadataLimit), errors.Is(err, storage.ErrFeedbackReadLimit):
		return feedbackError(http.StatusServiceUnavailable, "original_work_limit", "retained revision metadata exceeds the work limit")
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return feedbackError(http.StatusServiceUnavailable, "feedback_timeout", "original context work exceeded its response budget")
	default:
		return err
	}
}
