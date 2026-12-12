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

func TestHTMLCandidateWorkLimitPreservesVerifiedMatches(t *testing.T) {
	partial := []byte("<p>≂ " + strings.Repeat("<span>"+strings.Repeat("&NotEqualTilde;", 1050)+"</span>", 4) + "</p>")
	for _, test := range []struct {
		name         string
		files        map[string][]byte
		wantStatus   HTMLCandidateStatus
		wantCount    int
		wantExamined int
		wantSearched int
	}{
		{
			name: "one verified match remains incomplete",
			files: map[string][]byte{
				"00-partial.html": partial,
				"index.html":      []byte("<p>other</p>"),
			},
			wantStatus:   HTMLCandidateIncomplete,
			wantCount:    1,
			wantExamined: 2,
			wantSearched: 1,
		},
		{
			name: "two verified matches establish ambiguity",
			files: map[string][]byte{
				"00-partial.html": partial,
				"index.html":      []byte("<p>other</p>"),
				"99-match.html":   []byte("<p>≂</p>"),
			},
			wantStatus:   HTMLCandidateAmbiguous,
			wantCount:    2,
			wantExamined: 2,
			wantSearched: 1,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			r, _ := newHTMLRepository(t)
			ref := createHTMLSite(t, r, test.files)
			result, err := r.FindHTMLCandidates(t.Context(), ref, HTMLCandidateQuery{Quote: "≂"})
			if err != nil || result.Status != test.wantStatus || result.Complete || len(result.Matches) != test.wantCount {
				t.Fatalf("candidate result = %+v, %v", result, err)
			}
			if result.FirstGap == nil || result.FirstGap.Path != "00-partial.html" || result.FirstGap.Reason != "file_work_limit" {
				t.Fatalf("first gap = %+v", result.FirstGap)
			}
			if result.Matches[0].Path != "00-partial.html" || len(result.Matches[0].Contributions) != 1 {
				t.Fatalf("partial verified match = %+v", result.Matches[0])
			}
			span := result.Matches[0].Contributions[0]
			if string(partial[span.Start:span.End]) != "≂" || result.Matches[0].ExactRawQuote == nil {
				t.Fatalf("partial match contribution = %+v", result.Matches[0])
			}
			if test.wantStatus == HTMLCandidateIncomplete && (result.Reason != "file_work_limit" || result.Continuation != nil) {
				t.Fatalf("terminal work limit result = %+v", result)
			}
			if test.wantStatus == HTMLCandidateAmbiguous && (result.Reason != "multiple_matches" || result.Continuation != nil || result.Matches[1].Path != "99-match.html") {
				t.Fatalf("partial ambiguity result = %+v", result)
			}
			if result.FilesExamined != test.wantExamined || result.FilesSearched != test.wantSearched {
				t.Fatalf("files examined/searched = %d/%d, want %d/%d", result.FilesExamined, result.FilesSearched, test.wantExamined, test.wantSearched)
			}
		})
	}
}

func TestHTMLCandidateContinuationRetainsPartialMatches(t *testing.T) {
	partial := []byte("<p>≂ " + strings.Repeat("<span>"+strings.Repeat("&NotEqualTilde;", 1050)+"</span>", 4) + "</p>")
	other := []byte("<p>other</p>")
	r, _ := newHTMLRepository(t)
	ref := createHTMLSite(t, r, map[string][]byte{
		"00-partial.html": partial,
		"01-empty.html":   other,
		"02-empty.html":   other,
		"03-empty.html":   other,
		"04-empty.html":   other,
		"99-match.html":   []byte("<p>≂</p>"),
		"index.html":      other,
	})
	first, err := r.FindHTMLCandidates(t.Context(), ref, HTMLCandidateQuery{Quote: "≂"})
	if err != nil || first.Status != HTMLCandidateIncomplete || first.Complete || first.Reason != "file_batch_limit" ||
		first.Continuation == nil || len(first.Matches) != 1 || first.FilesExamined != maxHTMLCandidateFiles || first.FilesSearched != maxHTMLCandidateFiles-1 {
		t.Fatalf("first candidate page = %+v, %v", first, err)
	}
	if first.FirstGap == nil || first.FirstGap.Path != "00-partial.html" || first.FirstGap.Reason != "file_work_limit" {
		t.Fatalf("first page gap = %+v", first.FirstGap)
	}

	second, err := r.ContinueHTMLCandidates(t.Context(), first.Continuation)
	if err != nil || second.Status != HTMLCandidateAmbiguous || second.Complete || second.Reason != "multiple_matches" ||
		second.Continuation != nil || len(second.Matches) != 2 || second.Matches[0].Path != "00-partial.html" || second.Matches[1].Path != "99-match.html" {
		t.Fatalf("continued candidate result = %+v, %v", second, err)
	}
	if second.FirstGap == nil || second.FirstGap.Path != "00-partial.html" || second.FilesExamined != 6 || second.FilesSearched != 5 {
		t.Fatalf("continued gap/counts = %+v", second)
	}
	if err := r.DeleteArtifact(ref.Project, ref.Artifact); err != nil {
		t.Fatal(err)
	}
	unavailable, err := r.ContinueHTMLCandidates(t.Context(), first.Continuation)
	if err != nil || unavailable.Status != HTMLCandidateUnavailable || unavailable.Complete || unavailable.Continuation != nil ||
		unavailable.Reason != "source_unavailable" || len(unavailable.Matches) != 1 || unavailable.Matches[0].Path != "00-partial.html" ||
		unavailable.FilesExamined != maxHTMLCandidateFiles || unavailable.FirstGap == nil || unavailable.FirstGap.Reason != "file_work_limit" {
		t.Fatalf("unavailable continuation lost its verified prefix: %+v, %v", unavailable, err)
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
	projection, err := r.LoadHTMLProjection(t.Context(), ref, "index.html")
	if err != nil {
		t.Fatal(err)
	}
	selection := htmlprojection.Selection{
		File: projection.File, Version: projection.Version, Units: projection.Units,
		Start: 0, End: 4, Quote: "read",
	}
	unlock := r.lockArtifact(ref.Project, ref.Artifact, true)
	_, err = r.ValidateHTMLSelection(t.Context(), ref, selection)
	unlock()
	if !errors.Is(err, ErrHTMLBusy) {
		t.Fatalf("validator under feedback write lock = %v", err)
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
