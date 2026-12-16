//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package storage

import (
	"context"
	"errors"
	"testing"
)

type cancelAtErrContext struct {
	context.Context
	calls    int
	cancelAt int
}

func (c *cancelAtErrContext) Err() error {
	c.calls++
	if c.calls >= c.cancelAt {
		return context.Canceled
	}
	return nil
}

func TestReadFeedbackBoundedEnforcesInputAndHistoryLimits(t *testing.T) {
	r := openTestV2(t, t.TempDir())
	revision := feedbackMarkdown(t, r, "bounded-read")
	ref := FeedbackArtifact{Project: revision.Project, Artifact: revision.Artifact}
	limits := FeedbackReadLimits{
		MaxMetadataBytes: 1 << 20,
		MaxSnapshotBytes: 8 << 20,
		MaxRevisions:     16,
		MaxThreads:       16,
		MaxEvents:        16,
	}

	empty, err := r.ReadFeedbackBounded(t.Context(), ref, limits)
	if err != nil || empty.ArtifactID() != revision.ArtifactID || empty.Version() != 0 {
		t.Fatalf("bounded empty view = (%v, %v)", empty, err)
	}
	created, err := r.RESTFeedback().Create(revision.Project, revision.Artifact, feedbackCreate(revision, 1))
	if err != nil {
		t.Fatal(err)
	}
	reply := ReplyFeedbackInput{
		FeedbackWrite: feedbackInput(revision, 2),
		ThreadID:      created.ThreadID,
		Body:          "second event",
	}
	if _, err := r.RESTFeedback().Reply(revision.Project, revision.Artifact, reply); err != nil {
		t.Fatal(err)
	}
	secondThread := feedbackCreate(revision, 3)
	secondThread.Body = "another thread"
	if _, err := r.RESTFeedback().Create(revision.Project, revision.Artifact, secondThread); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ReplaceRevision(NewArtifact{
		Project: revision.Project, Artifact: revision.Artifact, Format: FormatMarkdown, Source: []byte("second publication\n"),
	}); err != nil {
		t.Fatal(err)
	}

	tooSmall := limits
	tooSmall.MaxSnapshotBytes = 1
	if _, err := r.ReadFeedbackBounded(t.Context(), ref, tooSmall); !errors.Is(err, ErrFeedbackReadLimit) {
		t.Fatalf("oversized feedback snapshot error = %v, want bounded-read limit", err)
	}
	tooSmall = limits
	tooSmall.MaxMetadataBytes = 1
	if _, err := r.ReadFeedbackBounded(t.Context(), ref, tooSmall); !errors.Is(err, ErrFeedbackReadLimit) {
		t.Fatalf("oversized revision metadata error = %v, want bounded-read limit", err)
	}
	tooSmall = limits
	tooSmall.MaxEvents = 1
	if _, err := r.ReadFeedbackBounded(t.Context(), ref, tooSmall); !errors.Is(err, ErrFeedbackReadLimit) {
		t.Fatalf("event-count limit error = %v, want bounded-read limit", err)
	}
	tooSmall = limits
	tooSmall.MaxThreads = 1
	if _, err := r.ReadFeedbackBounded(t.Context(), ref, tooSmall); !errors.Is(err, ErrFeedbackReadLimit) {
		t.Fatalf("thread-count limit error = %v, want bounded-read limit", err)
	}
	tooSmall = limits
	tooSmall.MaxRevisions = 1
	if _, err := r.ReadFeedbackBounded(t.Context(), ref, tooSmall); !errors.Is(err, ErrFeedbackReadLimit) {
		t.Fatalf("revision-count limit error = %v, want bounded-read limit", err)
	}

	view, err := r.ReadFeedbackBounded(t.Context(), ref, limits)
	if err != nil {
		t.Fatal(err)
	}
	validationContext := &cancelAtErrContext{Context: context.Background(), cancelAt: 4}
	if err := view.snapshot.validateWithContext(validationContext, revision.ArtifactID, []string{revision.RevisionID}); !errors.Is(err, context.Canceled) {
		t.Fatalf("mid-validation cancellation error = %v, want context cancellation", err)
	}

	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := r.ReadFeedbackBounded(canceled, ref, limits); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled bounded read error = %v, want context cancellation", err)
	}
}
