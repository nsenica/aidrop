package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
)

var (
	ErrInvalidFeedback             = errors.New("invalid feedback")
	ErrFeedbackConflict            = errors.New("feedback operation conflicts with a committed operation")
	ErrFeedbackUnavailable         = errors.New("feedback is unavailable")
	ErrFeedbackVersion             = errors.New("feedback thread version does not match")
	ErrFeedbackState               = errors.New("feedback thread already has the requested state")
	ErrStoredProjectionUnavailable = errors.New("stored projection validation is unavailable")
)

// FeedbackArtifact identifies the immutable artifact expected at a slug.
type FeedbackArtifact struct {
	Project, Artifact string
	ArtifactID        string
}

// FeedbackWrite identifies the originating revision, even when it is no longer
// latest. OperationID must be 16 random bytes encoded as lowercase hex.
type FeedbackWrite struct {
	ArtifactID  string `json:"artifact_id"`
	RevisionID  string `json:"revision_id"`
	OperationID string `json:"operation_id"`
	FeedbackAuthorInput
}

type FeedbackAuthorInput struct {
	AuthorID   string `json:"author_id,omitempty"`
	AuthorName string `json:"author_name,omitempty"`
	AuthorKind string `json:"author_kind,omitempty"`
}

type CreateFeedbackInput struct {
	FeedbackWrite
	Anchor FeedbackAnchor `json:"anchor"`
	Body   string         `json:"body"`
}

type ReplyFeedbackInput struct {
	FeedbackWrite
	ThreadID string `json:"thread_id"`
	Body     string `json:"body"`
}

// PublicReplyFeedbackInput is the public REST/W wire shape. The handler adds
// the thread selected by the route after strict decoding.
type PublicReplyFeedbackInput struct {
	FeedbackWrite
	Body string `json:"body"`
}

// PublicThreadModerationInput contains only client-controlled thread state
// moderation fields. The route selects the thread.
type PublicThreadModerationInput struct {
	FeedbackWrite
	Action          FeedbackAction `json:"action"`
	ExpectedVersion uint64         `json:"expected_version"`
}

// PublicCommentDeletionInput contains only client-controlled deletion fields.
// The route selects the thread, comment and deletion action.
type PublicCommentDeletionInput struct {
	FeedbackWrite
	ExpectedVersion uint64 `json:"expected_version"`
}

type ModerateFeedbackInput struct {
	FeedbackWrite
	ThreadID        string         `json:"thread_id"`
	CommentID       string         `json:"comment_id,omitempty"`
	Action          FeedbackAction `json:"action"`
	ExpectedVersion uint64         `json:"expected_version"`
}

type FeedbackChannel string

const (
	FeedbackWeb           FeedbackChannel = "web"
	FeedbackREST          FeedbackChannel = "rest"
	FeedbackManagementMCP FeedbackChannel = "management_mcp"
)

type FeedbackAction string

const (
	FeedbackCreated        FeedbackAction = "create"
	FeedbackReplied        FeedbackAction = "reply"
	FeedbackResolved       FeedbackAction = "resolve"
	FeedbackReopened       FeedbackAction = "reopen"
	FeedbackCommentDeleted FeedbackAction = "delete_comment"
)

type FeedbackState string

const (
	FeedbackStateOpen     FeedbackState = "open"
	FeedbackStateResolved FeedbackState = "resolved"
)

type FeedbackAttribution struct {
	FeedbackAuthorInput
	IdentityStatus    string          `json:"identity_status"`
	SubmissionChannel FeedbackChannel `json:"submission_channel"`
}

type FeedbackThread struct {
	ID         string          `json:"thread_id"`
	RevisionID string          `json:"revision_id"`
	Context    FeedbackContext `json:"context"`
	State      FeedbackState   `json:"state"`
	Version    uint64          `json:"version"`
}

type feedbackEvent struct {
	Sequence      uint64         `json:"sequence"`
	ThreadID      string         `json:"thread_id"`
	CommentID     string         `json:"comment_id,omitempty"`
	Action        FeedbackAction `json:"action"`
	State         FeedbackState  `json:"state"`
	ThreadVersion uint64         `json:"thread_version"`
	FeedbackAttribution
	Deleted bool `json:"deleted,omitempty"`
}

// FeedbackEvent is the compact view of a committed action. For create/reply its
// attribution describes the comment author. For moderation it describes the actor.
type FeedbackEvent struct {
	feedbackEvent
	ArtifactID string          `json:"artifact_id"`
	RevisionID string          `json:"revision_id"`
	Context    FeedbackContext `json:"context"`
}

// FeedbackResult returns an action and, for create/reply, its plain-text body.
// Snapshot events carry comment IDs for a separate, attributed detail lookup.
type FeedbackResult struct {
	FeedbackEvent
	Body *string `json:"body,omitempty"`
}

// FeedbackWriter binds comment submission to a trusted server entry point.
type FeedbackWriter struct {
	repo    *Repository
	channel FeedbackChannel
}

// FeedbackModerator is for callers behind the existing management authorization.
type FeedbackModerator struct {
	writer FeedbackWriter
}

func (m FeedbackModerator) Comments() FeedbackWriter { return m.writer }

func (r *Repository) WebFeedback() FeedbackWriter  { return FeedbackWriter{r, FeedbackWeb} }
func (r *Repository) RESTFeedback() FeedbackWriter { return FeedbackWriter{r, FeedbackREST} }
func (r *Repository) ManagementRESTFeedback() FeedbackModerator {
	return FeedbackModerator{r.RESTFeedback()}
}
func (r *Repository) ManagementMCPFeedback() FeedbackModerator {
	return FeedbackModerator{FeedbackWriter{r, FeedbackManagementMCP}}
}

func (w FeedbackWriter) Create(project, artifact string, input CreateFeedbackInput) (FeedbackResult, error) {
	if err := input.Anchor.validate(); err != nil {
		return FeedbackResult{}, err
	}
	return w.write(project, artifact, input.FeedbackWrite, feedbackIntent{
		Action: FeedbackCreated, Anchor: &input.Anchor, Body: input.Body,
	})
}

func (w FeedbackWriter) Reply(project, artifact string, input ReplyFeedbackInput) (FeedbackResult, error) {
	return w.write(project, artifact, input.FeedbackWrite, feedbackIntent{
		Action: FeedbackReplied, ThreadID: input.ThreadID, Body: input.Body,
	})
}

// Moderate requires management authorization at the calling transport.
func (m FeedbackModerator) Moderate(project, artifact string, input ModerateFeedbackInput) (FeedbackResult, error) {
	if input.ExpectedVersion == 0 ||
		(input.Action != FeedbackResolved && input.Action != FeedbackReopened && input.Action != FeedbackCommentDeleted) ||
		(input.Action == FeedbackCommentDeleted && !ValidRevisionID(input.CommentID)) ||
		(input.Action != FeedbackCommentDeleted && input.CommentID != "") {
		return FeedbackResult{}, fmt.Errorf("%w: invalid moderation action, comment or expected version", ErrInvalidFeedback)
	}
	return m.writer.write(project, artifact, input.FeedbackWrite, feedbackIntent{
		Action: input.Action, ThreadID: input.ThreadID, CommentID: input.CommentID, ExpectedVersion: input.ExpectedVersion,
	})
}

// feedbackIntent binds one operation ID within an artifact. Its JSON field
// names, order and normalization are part of the v1 digest contract.
type feedbackIntent struct {
	ArtifactID      string          `json:"artifact_id"`
	RevisionID      string          `json:"revision_id"`
	Action          FeedbackAction  `json:"action"`
	ThreadID        string          `json:"thread_id"`
	CommentID       string          `json:"comment_id"`
	ExpectedVersion uint64          `json:"expected_version"`
	Anchor          *FeedbackAnchor `json:"anchor"`
	Body            string          `json:"body"`
	FeedbackAuthorInput
	Channel FeedbackChannel `json:"channel"`
}

func (intent feedbackIntent) digest() (string, error) {
	body, err := json.Marshal(intent)
	if err != nil {
		return "", fmt.Errorf("encode feedback intent: %w", err)
	}
	return sha256Hex(append([]byte("aidrop-feedback-intent-v1\x00"), body...)), nil
}

func (w FeedbackWriter) write(project, artifact string, input FeedbackWrite, intent feedbackIntent) (FeedbackResult, error) {
	r := w.repo
	if r == nil || r.volume == nil {
		return FeedbackResult{}, ErrRevisionStorageUnavailable
	}
	if !ValidRevisionID(input.ArtifactID) || !ValidRevisionID(input.RevisionID) || !ValidRevisionID(input.OperationID) {
		return FeedbackResult{}, fmt.Errorf("%w: expected artifact, revision and operation IDs in lowercase hex", ErrInvalidFeedback)
	}
	if intent.Action != FeedbackCreated && !ValidRevisionID(intent.ThreadID) {
		return FeedbackResult{}, fmt.Errorf("%w: invalid thread ID", ErrInvalidFeedback)
	}
	if intent.Action == FeedbackCreated || intent.Action == FeedbackReplied {
		if !validFeedbackBody(intent.Body) {
			return FeedbackResult{}, fmt.Errorf("%w: body must be nonblank UTF-8 of at most %d bytes", ErrInvalidFeedback, maxFeedbackBodyBytes)
		}
	}
	author, err := input.FeedbackAuthorInput.normalized()
	if err != nil {
		return FeedbackResult{}, err
	}
	if err := validateRevisionSlugs(project, artifact); err != nil {
		return FeedbackResult{}, err
	}
	unlock := r.lockArtifact(project, artifact, true)
	defer unlock()

	ref := FeedbackArtifact{project, artifact, input.ArtifactID}
	storedProjectionCreate := intent.Action == FeedbackCreated && intent.Anchor != nil && intent.Anchor.Type == FeedbackStoredProjection
	var dir string
	var head revisionHead
	var index revisionIndex
	var snapshot *feedbackSnapshot
	if storedProjectionCreate {
		dir, head, index, snapshot, err = r.loadFeedbackProjectionLocked(ref)
		if errors.Is(err, ErrHTMLMetadataLimit) {
			result, handled, replayErr := r.replayStoredProjectionOperationLocked(ref, input, intent, author, w.channel)
			if handled {
				return result, replayErr
			}
			if replayErr != nil {
				return FeedbackResult{}, replayErr
			}
			return FeedbackResult{}, ErrHTMLMetadataLimit
		}
	} else {
		dir, head, index, snapshot, err = r.loadFeedbackLocked(ref)
	}
	if err != nil {
		return FeedbackResult{}, err
	}
	thread, hasThread := snapshot.Threads[intent.ThreadID]
	operation, replay := snapshot.Operations[input.OperationID]
	if replay && operation.Digest == "" {
		if err := r.confirmFeedback(dir, input.OperationID); err != nil {
			return FeedbackResult{}, err
		}
		return FeedbackResult{}, ErrFeedbackUnavailable
	}

	intent.ArtifactID, intent.RevisionID = head.ArtifactID, input.RevisionID
	intent.FeedbackAuthorInput, intent.Channel = author, w.channel
	if hasThread {
		intent.Anchor = &thread.Context.Anchor
	}
	digest, err := intent.digest()
	if err != nil {
		return FeedbackResult{}, err
	}
	if replay && operation.Digest != digest {
		return FeedbackResult{}, ErrFeedbackConflict
	}
	if !slices.Contains(index.IDs, input.RevisionID) {
		return FeedbackResult{}, ErrFeedbackUnavailable
	}
	if replay {
		original := snapshot.Events[operation.Sequence-1]
		if snapshot.Threads[original.ThreadID].RevisionID != input.RevisionID || original.Action != intent.Action ||
			(intent.ThreadID != "" && original.ThreadID != intent.ThreadID) || original.SubmissionChannel != w.channel {
			return FeedbackResult{}, corruptFeedback("retry intent disagrees with its event")
		}
		if err := r.confirmFeedback(dir, input.OperationID); err != nil {
			return FeedbackResult{}, err
		}
		return snapshot.result(operation.Sequence), nil
	}

	var commentID string
	switch intent.Action {
	case FeedbackCreated:
		var record metadataRecord
		if storedProjectionCreate {
			record, err = r.readFeedbackProjectionManifestLocked(project, artifact, head, input.RevisionID)
		} else {
			record, err = r.readRevisionManifest(project, artifact, head, input.RevisionID)
		}
		if err != nil {
			return FeedbackResult{}, err
		}
		context, err := r.validateFeedbackAnchor(ref, record, *intent.Anchor)
		if err != nil {
			return FeedbackResult{}, err
		}
		threadID, err := newPayloadID()
		if err != nil {
			return FeedbackResult{}, err
		}
		if _, exists := snapshot.Threads[threadID]; exists {
			return FeedbackResult{}, errors.New("generated feedback thread ID already exists")
		}
		thread = FeedbackThread{ID: threadID, RevisionID: input.RevisionID, Context: context, State: FeedbackStateOpen}
	default:
		if !hasThread || thread.RevisionID != input.RevisionID {
			return FeedbackResult{}, ErrFeedbackUnavailable
		}
		if intent.Action != FeedbackReplied {
			if thread.Version != intent.ExpectedVersion {
				return FeedbackResult{}, ErrFeedbackVersion
			}
			if err := snapshot.moderate(&thread, intent); err != nil {
				return FeedbackResult{}, err
			}
			commentID = intent.CommentID
		}
	}

	attribution, err := author.attribution(w.channel)
	if err != nil {
		return FeedbackResult{}, err
	}
	var commentBody *string
	if intent.Action == FeedbackCreated || intent.Action == FeedbackReplied {
		commentID, err = newPayloadID()
		if err != nil {
			return FeedbackResult{}, err
		}
		if _, exists := snapshot.comments[commentID]; exists {
			return FeedbackResult{}, errors.New("generated feedback comment ID already exists")
		}
		commentBody = &intent.Body
	}
	thread.Version++
	snapshot.Version++
	snapshot.Threads[thread.ID] = thread
	snapshot.Events = append(snapshot.Events, storedFeedbackEvent{feedbackEvent: feedbackEvent{
		Sequence: snapshot.Version, ThreadID: thread.ID, CommentID: commentID,
		Action: intent.Action, State: thread.State, ThreadVersion: thread.Version,
		FeedbackAttribution: attribution,
	}, Body: commentBody})
	snapshot.Operations[input.OperationID] = feedbackOperation{snapshot.Version, digest}
	if err := r.commitFeedback(dir, input.OperationID, snapshot); err != nil {
		return FeedbackResult{}, err
	}
	return snapshot.result(snapshot.Version), nil
}

func (s *feedbackSnapshot) moderate(thread *FeedbackThread, intent feedbackIntent) error {
	switch intent.Action {
	case FeedbackResolved, FeedbackReopened:
		next := FeedbackStateOpen
		if intent.Action == FeedbackResolved {
			next = FeedbackStateResolved
		}
		if thread.State == next {
			return ErrFeedbackState
		}
		thread.State = next
	case FeedbackCommentDeleted:
		sequence, exists := s.comments[intent.CommentID]
		if !exists {
			return ErrFeedbackUnavailable
		}
		comment := &s.Events[sequence-1]
		if comment.Deleted || comment.ThreadID != thread.ID {
			return ErrFeedbackUnavailable
		}
		comment.Deleted = true
		comment.Body = nil
		opID := s.eventOperations[sequence-1]
		s.Operations[opID] = feedbackOperation{Sequence: sequence}
	}
	return nil
}

func (r *Repository) loadFeedbackLocked(ref FeedbackArtifact) (string, revisionHead, revisionIndex, *feedbackSnapshot, error) {
	head, index, err := r.readRevisionIndex(ref.Project, ref.Artifact)
	if err != nil {
		return "", head, index, nil, err
	}
	if head.ArtifactID != ref.ArtifactID {
		return "", head, index, nil, ErrFeedbackUnavailable
	}
	dir := filepath.Join(r.projectsDir, ref.Project, ref.Artifact)
	snapshot, err := readFeedbackSnapshot(dir, head.ArtifactID, index.IDs)
	return dir, head, index, snapshot, err
}

func (r *Repository) loadFeedbackProjectionLocked(ref FeedbackArtifact) (string, revisionHead, revisionIndex, *feedbackSnapshot, error) {
	head, index, err := r.readFeedbackProjectionIndexLocked(ref.Project, ref.Artifact)
	if err != nil {
		return "", head, index, nil, err
	}
	if head.ArtifactID != ref.ArtifactID {
		return "", head, index, nil, ErrFeedbackUnavailable
	}
	dir := filepath.Join(r.projectsDir, ref.Project, ref.Artifact)
	snapshot, err := readFeedbackSnapshot(dir, head.ArtifactID, index.IDs)
	return dir, head, index, snapshot, err
}

// replayStoredProjectionOperationLocked preserves retries for an already
// committed operation when the current projection metadata exceeds the
// adapter's read cap. It never accepts a new operation.
func (r *Repository) replayStoredProjectionOperationLocked(ref FeedbackArtifact, input FeedbackWrite, intent feedbackIntent, author FeedbackAuthorInput, channel FeedbackChannel) (FeedbackResult, bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), htmlWorkTimeout)
	defer cancel()
	head, err := r.readRevisionHeadWith(ref.Project, ref.Artifact, htmlProjectionMetadataReader(ctx))
	if errors.Is(err, context.DeadlineExceeded) {
		return FeedbackResult{}, false, ErrHTMLBusy
	}
	if err != nil {
		return FeedbackResult{}, false, err
	}
	if head.ArtifactID != ref.ArtifactID {
		return FeedbackResult{}, true, ErrFeedbackUnavailable
	}
	dir := filepath.Join(r.projectsDir, ref.Project, ref.Artifact)
	snapshot, err := readFeedbackSnapshotForReplay(dir, head.ArtifactID)
	if err != nil {
		return FeedbackResult{}, false, err
	}
	operation, exists := snapshot.Operations[input.OperationID]
	if !exists {
		return FeedbackResult{}, false, nil
	}
	if operation.Digest == "" {
		if err := r.confirmFeedback(dir, input.OperationID); err != nil {
			return FeedbackResult{}, true, err
		}
		return FeedbackResult{}, true, ErrFeedbackUnavailable
	}
	if operation.Sequence == 0 || operation.Sequence > uint64(len(snapshot.Events)) {
		return FeedbackResult{}, true, corruptFeedback("invalid replay operation sequence")
	}
	event := snapshot.Events[operation.Sequence-1]
	thread, exists := snapshot.Threads[event.ThreadID]
	if !exists {
		return FeedbackResult{}, true, corruptFeedback("replay operation has no thread")
	}
	intent.ArtifactID, intent.RevisionID = head.ArtifactID, input.RevisionID
	intent.FeedbackAuthorInput, intent.Channel = author, channel
	intent.Anchor = &thread.Context.Anchor
	digest, err := intent.digest()
	if err != nil {
		return FeedbackResult{}, true, err
	}
	if operation.Digest != digest {
		return FeedbackResult{}, true, ErrFeedbackConflict
	}
	if thread.RevisionID != input.RevisionID || event.Action != FeedbackCreated || event.SubmissionChannel != channel {
		return FeedbackResult{}, true, corruptFeedback("replay intent disagrees with its event")
	}
	if err := r.confirmFeedback(dir, input.OperationID); err != nil {
		return FeedbackResult{}, true, err
	}
	return snapshot.result(operation.Sequence), true, nil
}
