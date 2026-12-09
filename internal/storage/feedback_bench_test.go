//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package storage

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func BenchmarkFeedbackSnapshot(b *testing.B) {
	for _, count := range []int{0, 100, 10000} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			r := benchmarkFeedbackRepository(b)
			revision := benchmarkFeedbackRevision(b, r, "feedback")
			dir := filepath.Join(r.projectsDir, revision.Project, revision.Artifact)
			size := seedBenchmarkFeedback(b, r, revision, count)
			b.Run("decode_validate", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if _, err := readFeedbackSnapshot(dir, revision.ArtifactID, []string{revision.RevisionID}); err != nil {
						b.Fatal(err)
					}
				}
				b.ReportMetric(float64(size), "snapshot_B")
			})
			b.Run("mutation_sync", func(b *testing.B) {
				b.ReportAllocs()
				path := filepath.Join(dir, feedbackName)
				var baseline []byte
				if count != 0 {
					var err error
					baseline, err = os.ReadFile(path)
					if err != nil {
						b.Fatal(err)
					}
				}
				input := feedbackCreate(revision, count+1)
				input.Body = benchmarkFeedbackBody
				for b.Loop() {
					if got, err := r.RESTFeedback().Create(revision.Project, revision.Artifact, input); err != nil || got.Sequence != uint64(count+1) {
						b.Fatalf("mutation = %+v, %v", got, err)
					}
					b.StopTimer()
					if count == 0 {
						if err := os.Remove(path); err != nil {
							b.Fatal(err)
						}
					} else if err := os.WriteFile(path, baseline, 0o640); err != nil {
						b.Fatal(err)
					}
					b.StartTimer()
				}
				b.ReportMetric(float64(size), "snapshot_B")
			})
		})
	}
}

func BenchmarkFeedbackDistinctArtifacts(b *testing.B) {
	const count = 10000
	r := benchmarkFeedbackRepository(b)
	var revisions [4]Revision
	for i := range revisions {
		revisions[i] = benchmarkFeedbackRevision(b, r, fmt.Sprintf("feedback-%d", i))
		seedBenchmarkFeedback(b, r, revisions[i], count)
	}
	b.ReportAllocs()
	iteration := 0
	for b.Loop() {
		iteration++
		var wg sync.WaitGroup
		for _, revision := range revisions {
			wg.Go(func() {
				input := feedbackCreate(revision, count+iteration)
				input.Body = benchmarkFeedbackBody
				if _, err := r.RESTFeedback().Create(revision.Project, revision.Artifact, input); err != nil {
					b.Error(err)
				}
			})
		}
		wg.Wait()
	}
	b.ReportMetric(float64(len(revisions)), "artifacts/op")
}

var benchmarkFeedbackBody = strings.Repeat("review text ", 20)

func benchmarkFeedbackRepository(b *testing.B) *Repository {
	b.Helper()
	r, err := OpenV2(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		if err := r.Close(); err != nil {
			b.Error(err)
		}
	})
	return r
}

func benchmarkFeedbackRevision(b *testing.B, r *Repository, artifact string) Revision {
	b.Helper()
	revision, err := r.CreateRevision(NewArtifact{Project: "alpha", Artifact: artifact,
		Format: FormatMarkdown, Source: []byte("example source")})
	if err != nil {
		b.Fatal(err)
	}
	return revision
}

// Use the actual committed schema with one thread per 20 comments and real
// intent digests. Seed it once to avoid quadratic fixture setup writes.
func seedBenchmarkFeedback(b *testing.B, r *Repository, revision Revision, count int) int {
	b.Helper()
	if count == 0 {
		return 0
	}
	snapshot := emptyFeedback(revision.ArtifactID)
	attribution := FeedbackAttribution{FeedbackAuthorInput{"configured-agent", "Example reviewer 🌍", "agent"}, "declared", FeedbackREST}
	anchor := FeedbackAnchor{Type: FeedbackRevisionOnly}
	var thread FeedbackThread
	for i := 1; i <= count; i++ {
		intent := feedbackIntent{
			ArtifactID: revision.ArtifactID, RevisionID: revision.RevisionID, Anchor: &anchor,
			Body: benchmarkFeedbackBody, FeedbackAuthorInput: attribution.FeedbackAuthorInput,
			Channel: attribution.SubmissionChannel, Action: FeedbackReplied, ThreadID: thread.ID,
		}
		if (i-1)%20 == 0 {
			thread = FeedbackThread{ID: fmt.Sprintf("%032x", i+2*count), RevisionID: revision.RevisionID,
				Context: FeedbackContext{Anchor: anchor, VerificationStatus: FeedbackUnverified}, State: FeedbackStateOpen}
			intent.Action, intent.ThreadID = FeedbackCreated, ""
		}
		thread.Version++
		snapshot.Threads[thread.ID] = thread
		snapshot.Events = append(snapshot.Events, storedFeedbackEvent{feedbackEvent: feedbackEvent{
			Sequence: uint64(i), ThreadID: thread.ID, CommentID: fmt.Sprintf("%032x", i+count),
			Action: intent.Action, State: thread.State, ThreadVersion: thread.Version, FeedbackAttribution: attribution,
		}, Body: &benchmarkFeedbackBody})
		digest, err := intent.digest()
		if err != nil {
			b.Fatal(err)
		}
		snapshot.Operations[fmt.Sprintf("%032x", i)] = feedbackOperation{uint64(i), digest}
	}
	snapshot.Version = uint64(count)
	if err := snapshot.validate(revision.ArtifactID, []string{revision.RevisionID}); err != nil {
		b.Fatal(err)
	}
	if err := r.commitFeedback(filepath.Join(r.projectsDir, revision.Project, revision.Artifact), fmt.Sprintf("%032x", count), snapshot); err != nil {
		b.Fatal(err)
	}
	body, err := json.Marshal(snapshot)
	if err != nil {
		b.Fatal(err)
	}
	return len(body)
}
