//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package storage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aidrop/internal/htmlprojection"
)

func newHTMLRepository(t testing.TB) (*Repository, string) {
	t.Helper()
	root := t.TempDir()
	r, err := OpenV2(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	return r, root
}

func htmlReference(revision Revision) HTMLRevision {
	return HTMLRevision{Project: revision.Project, Artifact: revision.Artifact, ArtifactID: revision.ArtifactID, RevisionID: revision.RevisionID}
}

func createHTMLSite(t testing.TB, r *Repository, files map[string][]byte) HTMLRevision {
	t.Helper()
	// HTTP integration separately exercises the real upload and ZIP extractor.
	revision, err := r.CreateRevision(NewArtifact{
		Project: "demo", Artifact: "site", Format: FormatZIP, Source: []byte("fixture"),
		EntryPoint: "index.html", SiteFiles: files,
	})
	if err != nil {
		t.Fatal(err)
	}
	return htmlReference(revision)
}

func TestHTMLCandidateContinuationAndIncompleteCoverage(t *testing.T) {
	r, _ := newHTMLRepository(t)
	files := map[string][]byte{
		"index.html":         []byte("<p>static prose</p>"),
		"00-match.HTM":       []byte("<p>Needle</p>"),
		"final.html":         []byte("<p>Needle</p>"),
		"no-need-to-open.js": []byte("Needle"),
	}
	for i := range 12 {
		files[fmt.Sprintf("a%02d.html", i)] = []byte("<p>other</p>")
	}
	ref := createHTMLSite(t, r, files)
	initial, err := r.FindHTMLCandidates(t.Context(), ref, HTMLCandidateQuery{Quote: "Needle"})
	if err != nil || initial.Status != HTMLCandidateIncomplete || initial.Complete || initial.Continuation == nil ||
		len(initial.Matches) != 1 || initial.FilesExamined != maxHTMLCandidateFiles {
		t.Fatalf("initial candidate result = %+v, %v", initial, err)
	}

	// A consumer can mutate a response and replay its checkpoint without
	// changing the stored evidence carried by that checkpoint.
	state := initial.Continuation
	initial.Matches[0].Path = "forged"
	initial.Matches[0].Contributions[0].Start = -1
	initial.Matches[0].ExactRawQuote.Start = -1

	expired, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	failed, err := r.ContinueHTMLCandidates(expired, state)
	if err != nil || failed.Status != HTMLCandidateIncomplete || failed.Complete || failed.Reason != "work_deadline" ||
		failed.Continuation == nil || failed.FilesExamined != initial.FilesExamined {
		t.Fatalf("deadline result = %+v, %v", failed, err)
	}
	now := initial
	for c := failed.Continuation; c != nil; c = now.Continuation {
		now, err = r.ContinueHTMLCandidates(t.Context(), c)
		if err != nil {
			t.Fatal(err)
		}
		if now.Continuation != nil && (now.Status != HTMLCandidateIncomplete || now.Complete) {
			t.Fatalf("partial scan looked complete: %+v", now)
		}
	}
	if now.Status != HTMLCandidateAmbiguous || now.Complete || len(now.Matches) != 2 ||
		now.Matches[0].Path != "00-match.HTM" || now.Matches[1].Path != "final.html" ||
		now.Matches[0].Contributions[0].Start != 3 || now.Matches[0].ExactRawQuote.Start != 3 {
		t.Fatalf("settled candidate result = %+v", now)
	}

	unique, err := r.FindHTMLCandidates(t.Context(), ref, HTMLCandidateQuery{Quote: "static prose"})
	for err == nil && unique.Continuation != nil {
		if unique.Status != HTMLCandidateIncomplete || unique.Complete {
			t.Fatalf("continued scan claimed completeness early: %+v", unique)
		}
		unique, err = r.ContinueHTMLCandidates(t.Context(), unique.Continuation)
	}
	if err != nil || unique.Status != HTMLCandidateUnique || !unique.Complete || len(unique.Matches) != 1 ||
		unique.Matches[0].Path != "index.html" || unique.FilesSearched != len(files)-1 {
		t.Fatalf("continued scan did not settle exact scope: %+v, %v", unique, err)
	}

	for _, test := range []struct {
		quote, path string
		want        HTMLCandidateStatus
	}{
		{"Needle", "00-match.HTM", HTMLCandidateUnique},
		{"absent", "00-match.HTM", HTMLCandidateMissing},
		{"Needle", "missing.html", HTMLCandidateUnavailable},
	} {
		got, err := r.FindHTMLCandidates(t.Context(), ref, HTMLCandidateQuery{Quote: test.quote, FilePath: &test.path})
		if err != nil || got.Status != test.want || got.Complete != (test.want != HTMLCandidateUnavailable) {
			t.Fatalf("chosen file %s: %+v, %v", test.path, got, err)
		}
	}
}

func TestHTMLDiscoveryAndRawRangeStayLazy(t *testing.T) {
	r, _ := newHTMLRepository(t)
	raw := []byte("<p>" + strings.Repeat("x", 2<<20) + "</p>")
	files := map[string][]byte{"index.html": raw}
	for i := range 60 {
		files[fmt.Sprintf("pages/%04d.html", i)] = []byte("<p>retained words</p>")
		files[fmt.Sprintf("assets/%04d.mjs", i)] = []byte("export default 1")
	}
	ref := createHTMLSite(t, r, files)
	page, err := r.ListHTMLFiles(t.Context(), ref, nil)
	if err != nil || len(page.Files) != maxHTMLListFiles || page.After == nil || page.Files[0].Path != "index.html" {
		t.Fatalf("list = %+v, %v", page, err)
	}
	var listed int
	for {
		listed += len(page.Files)
		if page.After == nil {
			break
		}
		page, err = r.ListHTMLFiles(t.Context(), ref, page.After)
		if err != nil {
			t.Fatal(err)
		}
	}
	if listed != 61 {
		t.Fatalf("discovered %d HTML files, want 61", listed)
	}
	candidates, err := r.FindHTMLCandidates(t.Context(), ref, HTMLCandidateQuery{Quote: "absent"})
	if err != nil || candidates.Complete || candidates.Status != HTMLCandidateIncomplete ||
		candidates.FilesExamined != maxHTMLCandidateFiles || candidates.FirstGap == nil || candidates.FirstGap.Reason != "file_work_limit" {
		t.Fatalf("oversized file scan = %+v, %v", candidates, err)
	}
	if _, err := r.LoadHTMLProjection(t.Context(), ref, "index.html"); !errors.Is(err, htmlprojection.ErrLimit) {
		t.Fatalf("oversized projection = %v", err)
	}
	fileDigest := sha256Hex(raw)
	start := int64(len(raw) - 7)
	excerpt, err := r.ReadHTMLSource(t.Context(), ref, "index.html", fileDigest, start, 3)
	if err != nil || !bytes.Equal(excerpt.Bytes, raw[start:start+3]) || excerpt.NextByte == nil || *excerpt.NextByte != start+3 {
		t.Fatalf("raw range = %+v, %v", excerpt, err)
	}
	if _, err := r.ReadHTMLSource(t.Context(), ref, "index.html", strings.Repeat("0", 64), 0, 3); !errors.Is(err, ErrHTMLRange) {
		t.Fatalf("forged range digest = %v", err)
	}
	if _, err := r.ReadHTMLSource(t.Context(), ref, "index.html", fileDigest, 0, maxHTMLExcerptBytes+1); !errors.Is(err, ErrHTMLRange) {
		t.Fatalf("oversized range read = %v", err)
	}
}

func TestHTMLUnavailableOriginalAndStaleArtifact(t *testing.T) {
	r, root := newHTMLRepository(t)
	files := map[string][]byte{"index.html": []byte("<p>original</p>"), "lost.html": []byte("<p>original</p>")}
	ref := createHTMLSite(t, r, files)
	p, err := r.LoadHTMLProjection(t.Context(), ref, "index.html")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(r.payloadDir(ref.Project, ref.Artifact, ref.RevisionID), "site", "lost.html")); err != nil {
		t.Fatal(err)
	}
	result, err := r.FindHTMLCandidates(t.Context(), ref, HTMLCandidateQuery{Quote: "original"})
	if err != nil || result.Status != HTMLCandidateIncomplete || result.Complete || result.Continuation != nil ||
		len(result.Matches) != 1 || result.FirstGap == nil || result.FirstGap.Reason != "source_unavailable" {
		t.Fatalf("unavailable original = %+v, %v", result, err)
	}
	pick := htmlprojection.Selection{File: p.File, Version: p.Version, Units: p.Units, Start: 0, End: 8, Quote: "original"}
	if err := os.WriteFile(filepath.Join(r.payloadDir(ref.Project, ref.Artifact, ref.RevisionID), "site", "index.html"), []byte("<p>tampered</p>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ValidateHTMLSelection(t.Context(), ref, pick); !errors.Is(err, htmlprojection.ErrDigest) {
		t.Fatalf("validation with same-size corrupt file = %v", err)
	}
	if err := r.DeleteArtifact(ref.Project, ref.Artifact); err != nil {
		t.Fatal(err)
	}
	fresh := createHTMLSite(t, r, files)
	if ref.ArtifactID == fresh.ArtifactID {
		t.Fatal("artifact identity reused")
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenV2(root)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if _, err := reopened.LoadHTMLProjection(t.Context(), ref, "index.html"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted identity recovered after restart = %v", err)
	}
	p, err = reopened.LoadHTMLProjection(t.Context(), fresh, "index.html")
	if err != nil || p.ArtifactID != fresh.ArtifactID || len(p.Blocks) != 1 || p.Blocks[0].Text != "original" {
		t.Fatalf("fresh identity after restart = %+v, %v", p, err)
	}
}

func TestHTMLMetadataAndConcurrencyLimits(t *testing.T) {
	r, _ := newHTMLRepository(t)
	ref := createHTMLSite(t, r, map[string][]byte{"index.html": []byte("<p>read</p>")})
	unlock := r.lockArtifact(ref.Project, ref.Artifact, true)
	_, err := r.LoadHTMLProjection(t.Context(), ref, "index.html")
	unlock()
	if !errors.Is(err, ErrHTMLBusy) {
		t.Fatalf("write lock contention = %v", err)
	}

	for range maxHTMLWork {
		htmlWorkSlots <- struct{}{}
	}
	_, err = r.ListHTMLFiles(t.Context(), ref, nil)
	for range maxHTMLWork {
		<-htmlWorkSlots
	}
	if !errors.Is(err, ErrHTMLBusy) {
		t.Fatalf("shared backpressure = %v", err)
	}
	indexPath := filepath.Join(r.projectsDir, ref.Project, ref.Artifact, revisionIndexesDir, ref.RevisionID+".json")
	if err := os.Truncate(indexPath, maxHTMLIndexBytes+1); err != nil {
		t.Fatal(err)
	}
	result, err := r.FindHTMLCandidates(t.Context(), ref, HTMLCandidateQuery{Quote: "read"})
	if err != nil || result.Status != HTMLCandidateIncomplete || result.Complete || result.Continuation != nil || result.Reason != "metadata_limit" {
		t.Fatalf("oversized metadata result = %+v, %v", result, err)
	}
}

func BenchmarkHTMLRetainedRead(b *testing.B) {
	r, _ := newHTMLRepository(b)
	small := []byte(strings.Repeat("<p>Unicode café \U0001f600 &amp; inline <em>prose</em></p>\n", 500))
	large := []byte("<p>" + strings.Repeat("x", 8<<20) + "</p>")
	ref := createHTMLSite(b, r, map[string][]byte{"index.html": small, "large.html": large})
	b.Run("projection", func(b *testing.B) {
		b.SetBytes(int64(len(small)))
		b.ReportAllocs()
		for b.Loop() {
			if _, err := r.LoadHTMLProjection(b.Context(), ref, "index.html"); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("excerpt_of_8MiB", func(b *testing.B) {
		digest := sha256Hex(large)
		b.SetBytes(maxHTMLExcerptBytes)
		b.ReportAllocs()
		for b.Loop() {
			if _, err := r.ReadHTMLSource(b.Context(), ref, "large.html", digest, 1<<20, maxHTMLExcerptBytes); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("match", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if result, err := r.FindHTMLCandidates(b.Context(), ref, HTMLCandidateQuery{Quote: "prose"}); err != nil || result.Status != HTMLCandidateAmbiguous {
				b.Fatalf("match = %+v, %v", result, err)
			}
		}
	})
}
