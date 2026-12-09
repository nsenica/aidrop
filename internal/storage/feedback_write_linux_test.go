//go:build linux

package storage

import (
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
)

func TestFeedbackKernelShortWritePreservesSnapshot(t *testing.T) {
	dir := t.TempDir()
	r := openTestV2(t, dir)
	revision := feedbackMarkdown(t, r, "markdown")
	first, err := r.WebFeedback().Create(revision.Project, revision.Artifact, feedbackCreate(revision, 1))
	if err != nil {
		t.Fatal(err)
	}
	closeTestV2(t, r)
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestFeedbackKernelShortWriteProbe$")
	cmd.Env = append(os.Environ(), "AIDROP_FEEDBACK_SHORT_WRITE_VOLUME="+dir)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("short write probe: %v\n%s", err, output)
	}
	r = openTestV2(t, dir)
	view := requireFeedbackView(t, r, revision, 1)
	comment, found := view.Comment(first.CommentID)
	if !found || comment.Body == nil || *comment.Body != *first.Body {
		t.Fatalf("stage failure changed committed comment: %+v", comment)
	}
}

func TestFeedbackKernelShortWriteProbe(t *testing.T) {
	dir := os.Getenv("AIDROP_FEEDBACK_SHORT_WRITE_VOLUME")
	if dir == "" {
		t.Skip("subprocess only")
	}
	r := openTestV2(t, dir)
	revision, err := r.GetLatestIdentity("alpha", "markdown")
	if err != nil {
		t.Fatal(err)
	}
	input := feedbackCreate(Revision{Metadata: Metadata{ArtifactID: revision.ArtifactID, RevisionID: revision.LatestRevisionID}}, 2)
	signal.Ignore(syscall.SIGXFSZ)
	var original syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &original); err != nil {
		t.Fatal(err)
	}
	r.failpoint = func(point string) error {
		if point == failFeedbackStageWrite {
			limited := original
			limited.Cur = 1
			return syscall.Setrlimit(syscall.RLIMIT_FSIZE, &limited)
		}
		return nil
	}
	_, err = r.WebFeedback().Create("alpha", "markdown", input)
	if restoreErr := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &original); restoreErr != nil {
		t.Fatal(restoreErr)
	}
	var uncertain *UncertainFeedbackError
	if !errors.Is(err, syscall.EFBIG) || errors.As(err, &uncertain) {
		t.Fatalf("short write result = %v", err)
	}
	stages, err := filepath.Glob(filepath.Join(r.projectsDir, "alpha", "markdown", feedbackStagePrefix+"*"))
	if err != nil || len(stages) != 0 {
		t.Fatalf("failed stage remained: %v, %v", stages, err)
	}
}
