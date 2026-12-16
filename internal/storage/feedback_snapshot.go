package storage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"aidrop/internal/htmlprojection"
)

const (
	feedbackSchema      = 1
	feedbackName        = "feedback-v1.json"
	feedbackStagePrefix = ".feedback-v1-"

	failFeedbackStageWrite = "feedback-stage-write"
	failFeedbackRename     = "feedback-rename"
	failFeedbackSync       = "feedback-directory-sync"
)

// UncertainFeedbackError identifies a write or replay whose durability could
// not be confirmed. Retry with the same operation ID and captured intent.
type UncertainFeedbackError struct {
	OperationID string
	Err         error
}

func (e *UncertainFeedbackError) Error() string {
	return fmt.Sprintf("feedback operation %s has an uncertain outcome: %v", e.OperationID, e.Err)
}

func (e *UncertainFeedbackError) Unwrap() error { return e.Err }

type storedFeedbackEvent struct {
	feedbackEvent
	Body *string `json:"body,omitempty"`
}

type feedbackOperation struct {
	Sequence uint64 `json:"sequence"`
	Digest   string `json:"intent_sha256,omitempty"`
}

type feedbackSnapshot struct {
	Schema     int                          `json:"schema"`
	ArtifactID string                       `json:"artifact_id"`
	Version    uint64                       `json:"version"`
	Threads    map[string]FeedbackThread    `json:"threads"`
	Events     []storedFeedbackEvent        `json:"events"`
	Operations map[string]feedbackOperation `json:"operations"`

	comments          map[string]uint64
	eventOperations   []string
	retainedRevisions map[string]struct{}
}

func emptyFeedback(artifactID string) *feedbackSnapshot {
	return &feedbackSnapshot{
		Schema: feedbackSchema, ArtifactID: artifactID,
		Threads: make(map[string]FeedbackThread), Operations: make(map[string]feedbackOperation),
	}
}

func readFeedbackSnapshot(dir, artifactID string, revisions []string) (*feedbackSnapshot, error) {
	snapshot, missing, err := readFeedbackSnapshotData(dir, artifactID)
	if err != nil {
		return nil, err
	}
	if missing {
		snapshot.setRetainedRevisions(revisions)
		return snapshot, nil
	}
	if err := snapshot.validate(artifactID, revisions); err != nil {
		return nil, err
	}
	return snapshot, nil
}

// readFeedbackSnapshotForReplay checks snapshot-internal consistency without
// requiring the retained index. Callers may use it only for no-op replay after
// the bounded index read fails, never to authorize a new operation.
func readFeedbackSnapshotForReplay(dir, artifactID string) (*feedbackSnapshot, error) {
	snapshot, missing, err := readFeedbackSnapshotData(dir, artifactID)
	if err != nil {
		return nil, err
	}
	if missing {
		return snapshot, nil
	}
	revisions := make([]string, 0, len(snapshot.Threads))
	seen := make(map[string]struct{}, len(snapshot.Threads))
	for _, thread := range snapshot.Threads {
		if !ValidRevisionID(thread.RevisionID) {
			return nil, corruptFeedback("invalid replay thread revision")
		}
		if _, ok := seen[thread.RevisionID]; !ok {
			seen[thread.RevisionID] = struct{}{}
			revisions = append(revisions, thread.RevisionID)
		}
	}
	if err := snapshot.validate(artifactID, revisions); err != nil {
		return nil, err
	}
	return snapshot, nil
}

func readFeedbackSnapshotData(dir, artifactID string) (*feedbackSnapshot, bool, error) {
	data, err := readRegularRevisionFile(filepath.Join(dir, feedbackName))
	if errors.Is(err, fs.ErrNotExist) {
		return emptyFeedback(artifactID), true, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !utf8.Valid(data) || !validFeedbackUnicodeEscapes(data) {
		return nil, false, corruptFeedback("malformed snapshot Unicode")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var snapshot feedbackSnapshot
	if err := decoder.Decode(&snapshot); err != nil {
		return nil, false, corruptFeedback("invalid snapshot JSON")
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, false, corruptFeedback("unexpected data after snapshot")
	}
	return &snapshot, false, nil
}

func corruptFeedback(reason string) error {
	return fmt.Errorf("%w: %s: %s", ErrCorrupt, feedbackName, reason)
}

func (s *feedbackSnapshot) validate(artifactID string, revisions []string) error {
	return s.validateWithContext(context.Background(), artifactID, revisions)
}

func (s *feedbackSnapshot) validateWithContext(ctx context.Context, artifactID string, revisions []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.Schema != feedbackSchema || s.ArtifactID != artifactID || s.Version == 0 ||
		s.Version != uint64(len(s.Events)) || len(s.Operations) != len(s.Events) || len(s.Threads) == 0 {
		return corruptFeedback("incompatible schema, artifact or record counts")
	}
	retained := make(map[string]bool, len(revisions))
	for i, id := range revisions {
		if i&255 == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		retained[id] = true
	}
	s.retainedRevisions = make(map[string]struct{}, len(retained))
	i := 0
	for id := range retained {
		if i&255 == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		s.retainedRevisions[id] = struct{}{}
		i++
	}
	i = 0
	for id, thread := range s.Threads {
		if i&255 == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		if !ValidRevisionID(id) || id != thread.ID || !retained[thread.RevisionID] ||
			!thread.Context.valid(artifactID, thread.RevisionID) {
			return corruptFeedback("invalid thread identity or context")
		}
		i++
	}

	s.eventOperations = make([]string, len(s.Events))
	i = 0
	for id, operation := range s.Operations {
		if i&255 == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		if !ValidRevisionID(id) || operation.Sequence == 0 || operation.Sequence > s.Version {
			return corruptFeedback("invalid operation identity or sequence")
		}
		i := operation.Sequence - 1
		event := s.Events[i]
		if s.eventOperations[i] != "" ||
			(event.Deleted && operation.Digest != "") ||
			(!event.Deleted && (!validSHA256(operation.Digest) || operation.Digest != strings.ToLower(operation.Digest))) {
			return corruptFeedback("invalid live or retired operation binding")
		}
		s.eventOperations[i] = id
		i++
	}

	type progress struct {
		state   FeedbackState
		version uint64
	}
	threads := make(map[string]progress, len(s.Threads))
	s.comments = make(map[string]uint64, len(s.Events))
	deletions := make(map[string]bool)
	for i, event := range s.Events {
		if i&255 == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		_, exists := s.Threads[event.ThreadID]
		current := threads[event.ThreadID]
		if !exists || event.Sequence != uint64(i+1) || event.ThreadVersion != current.version+1 ||
			!event.FeedbackAttribution.valid() || (current.version == 0) != (event.Action == FeedbackCreated) {
			return corruptFeedback("invalid event sequence, thread version or attribution")
		}
		switch event.Action {
		case FeedbackCreated, FeedbackReplied:
			if !ValidRevisionID(event.CommentID) || s.comments[event.CommentID] != 0 ||
				(event.Deleted && event.Body != nil) || (!event.Deleted && (event.Body == nil || !validFeedbackBody(*event.Body))) {
				return corruptFeedback("invalid comment record or tombstone")
			}
			s.comments[event.CommentID] = event.Sequence
			if event.Action == FeedbackCreated {
				current.state = FeedbackStateOpen
			}
		case FeedbackResolved, FeedbackReopened, FeedbackCommentDeleted:
			if event.Body != nil || event.Deleted || event.SubmissionChannel == FeedbackWeb {
				return corruptFeedback("invalid moderation event")
			}
			switch event.Action {
			case FeedbackResolved:
				if current.state != FeedbackStateOpen || event.CommentID != "" {
					return corruptFeedback("invalid resolve event")
				}
				current.state = FeedbackStateResolved
			case FeedbackReopened:
				if current.state != FeedbackStateResolved || event.CommentID != "" {
					return corruptFeedback("invalid reopen event")
				}
				current.state = FeedbackStateOpen
			case FeedbackCommentDeleted:
				sequence := s.comments[event.CommentID]
				if sequence == 0 || deletions[event.CommentID] {
					return corruptFeedback("invalid deletion target")
				}
				comment := s.Events[sequence-1]
				if !comment.Deleted || comment.ThreadID != event.ThreadID {
					return corruptFeedback("deletion target disagrees with tombstone")
				}
				deletions[event.CommentID] = true
			}
		default:
			return corruptFeedback("unknown event action")
		}
		if current.state != event.State {
			return corruptFeedback("event state disagrees with history")
		}
		current.version = event.ThreadVersion
		threads[event.ThreadID] = current
	}
	i = 0
	for id, thread := range s.Threads {
		if i&255 == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		if threads[id] != (progress{thread.State, thread.Version}) || thread.Version == 0 {
			return corruptFeedback("thread state disagrees with history")
		}
		i++
	}
	i = 0
	for comment, sequence := range s.comments {
		if i&255 == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		if s.Events[sequence-1].Deleted != deletions[comment] {
			return corruptFeedback("unmatched comment tombstone")
		}
		i++
	}
	return nil
}

func (r *Repository) commitFeedback(dir, operationID string, snapshot *feedbackSnapshot) error {
	stageID, err := newPayloadID()
	if err != nil {
		return err
	}
	stage := filepath.Join(dir, feedbackStagePrefix+stageID)
	if err := r.injectFailure(failFeedbackStageWrite); err != nil {
		return fmt.Errorf("stage feedback: %w", err)
	}
	if err := writeRevisionJSON(stage, snapshot); err != nil {
		if !errors.Is(err, fs.ErrExist) {
			_ = os.Remove(stage)
		}
		return fmt.Errorf("stage feedback: %w", err)
	}
	err = r.injectFailure(failFeedbackRename)
	if err == nil {
		err = os.Rename(stage, filepath.Join(dir, feedbackName))
	}
	if err != nil {
		return &UncertainFeedbackError{operationID, fmt.Errorf("replace feedback snapshot: %w", err)}
	}
	return r.confirmFeedback(dir, operationID)
}

func (s *feedbackSnapshot) setRetainedRevisions(revisions []string) {
	s.retainedRevisions = make(map[string]struct{}, len(revisions))
	for _, id := range revisions {
		s.retainedRevisions[id] = struct{}{}
	}
}

func (r *Repository) confirmFeedback(dir, operationID string) error {
	if err := r.syncRevisionDirectory(dir, failFeedbackSync); err != nil {
		return &UncertainFeedbackError{operationID, fmt.Errorf("sync feedback snapshot: %w", err)}
	}
	return nil
}

// FeedbackView reads one immutable snapshot for consistent iteration by
// sequence, even while later mutations commit. Version is its event watermark.
type FeedbackView struct {
	snapshot *feedbackSnapshot
}

func (r *Repository) ReadFeedback(ref FeedbackArtifact) (*FeedbackView, error) {
	if r.volume == nil {
		return nil, ErrRevisionStorageUnavailable
	}
	if !ValidRevisionID(ref.ArtifactID) {
		return nil, fmt.Errorf("%w: invalid artifact ID", ErrInvalidFeedback)
	}
	if err := validateRevisionSlugs(ref.Project, ref.Artifact); err != nil {
		return nil, err
	}
	unlock := r.lockArtifact(ref.Project, ref.Artifact, false)
	defer unlock()
	_, _, _, snapshot, err := r.loadFeedbackLocked(ref)
	if err != nil {
		return nil, err
	}
	return &FeedbackView{snapshot}, nil
}

func (v *FeedbackView) Version() uint64 { return v.snapshot.Version }

func (v *FeedbackView) ArtifactID() string { return v.snapshot.ArtifactID }

// HasRevision reports immutable revision membership from the same locked
// snapshot used for this feedback view.
func (v *FeedbackView) HasRevision(id string) bool {
	_, ok := v.snapshot.retainedRevisions[id]
	return ok
}

func (v *FeedbackView) Thread(id string) (FeedbackThread, bool) {
	thread, found := v.snapshot.Threads[id]
	thread.Context = thread.Context.copy()
	return thread, found
}

func (v *FeedbackView) Event(sequence uint64) (FeedbackEvent, bool) {
	if sequence == 0 || sequence > v.Version() {
		return FeedbackEvent{}, false
	}
	return v.snapshot.event(sequence), true
}

func (v *FeedbackView) Comment(id string) (FeedbackResult, bool) {
	sequence, found := v.snapshot.comments[id]
	if !found {
		return FeedbackResult{}, false
	}
	return v.snapshot.result(sequence), true
}

func (s *feedbackSnapshot) event(sequence uint64) FeedbackEvent {
	event := s.Events[sequence-1]
	thread := s.Threads[event.ThreadID]
	return FeedbackEvent{event.feedbackEvent, s.ArtifactID, thread.RevisionID, thread.Context.copy()}
}

func (s *feedbackSnapshot) result(sequence uint64) FeedbackResult {
	return FeedbackResult{s.event(sequence), copyFeedbackValue(s.Events[sequence-1].Body)}
}

// Recovery has already verified the retained payloads and manifests. Check
// the feedback attachment against those manifests without retaining any
// decoded snapshot in the catalog cleanup plan.
func validateRecoveredFeedback(dir, artifactID string, revisions []string, retained map[string]Revision) error {
	snapshot, err := readFeedbackSnapshot(dir, artifactID, revisions)
	if err != nil {
		return err
	}
	for _, thread := range snapshot.Threads {
		revision := retained[thread.RevisionID]
		switch anchor := thread.Context.Anchor; anchor.Type {
		case FeedbackLiveHint:
			if revision.Format != FormatHTML && revision.Format != FormatZIP {
				return corruptFeedback("live hint is attached to a non-HTML revision")
			}
		case FeedbackMarkdownSource:
			s := anchor.MarkdownSource
			if revision.Format != FormatMarkdown || s.Origin.SourceSHA256 != revision.SourceSHA256 ||
				int64(s.EndByte) > revision.Size || s.EndByte-s.StartByte != len(s.Quote) {
				return corruptFeedback("source range disagrees with its retained revision")
			}
		case FeedbackMarkdownRendered:
			s := anchor.MarkdownRendered
			spans := thread.Context.Contributions
			if revision.Format != FormatMarkdown || s.Origin.SourceSHA256 != revision.SourceSHA256 ||
				int64(spans[len(spans)-1].EndByte) > revision.Size {
				return corruptFeedback("rendered range disagrees with its retained revision")
			}
		case FeedbackStoredProjection:
			selection := anchor.StoredProjection
			var digest string
			var size int64
			switch revision.Format {
			case FormatHTML:
				if selection.FilePath != "" {
					return corruptFeedback("stored projection path disagrees with its HTML revision")
				}
				digest, size = revision.SourceSHA256, revision.Size
			case FormatZIP:
				file, ok := revision.Files[selection.FilePath]
				if !ok {
					return corruptFeedback("stored projection path is absent from its ZIP revision")
				}
				digest, size = file.SHA256, file.Size
			default:
				return corruptFeedback("stored projection is attached to an unsupported revision")
			}
			if selection.FileSHA256 != digest || selection.MappingVersion != htmlprojection.Version || selection.Units != htmlprojection.Units {
				return corruptFeedback("stored projection identity disagrees with its retained file")
			}
			for _, span := range thread.Context.Contributions {
				if int64(span.EndByte) > size {
					return corruptFeedback("stored projection range exceeds its retained file")
				}
			}
		}
	}
	return nil
}
