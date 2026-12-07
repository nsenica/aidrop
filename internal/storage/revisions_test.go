//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package storage

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"syscall"
	"testing"
)

func openTestV2(t *testing.T, dir string) *Repository {
	t.Helper()
	r, err := OpenV2(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := r.Close(); err != nil {
			t.Error(err)
		}
	})
	return r
}

func closeTestV2(t *testing.T, r *Repository) {
	t.Helper()
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
}

func zipPublication(t *testing.T, artifact, contents string) NewArtifact {
	t.Helper()
	files := map[string][]byte{
		"index.html":    []byte("<h1>" + contents + "</h1>"),
		"assets/app.js": []byte("/* " + contents + " */"),
	}
	var body bytes.Buffer
	archive := zip.NewWriter(&body)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		entry, err := archive.Create("wrapped/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write(files[name]); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return NewArtifact{Project: "alpha", Artifact: artifact, Format: FormatZIP, Source: body.Bytes(), EntryPoint: "index.html", SiteFiles: files}
}

func TestV2PublicationHistoryAcrossReopen(t *testing.T) {
	dir := t.TempDir()
	r := openTestV2(t, dir)
	sequences := [][]NewArtifact{
		{
			{Project: "alpha", Artifact: "html", Format: FormatHTML, Source: []byte("<p>one</p>\r\n")},
			{Project: "alpha", Artifact: "html", Format: FormatHTML, Source: []byte("<p>two</p>\r\n")},
		},
		{
			{Project: "alpha", Artifact: "markdown", Format: FormatMarkdown, Source: []byte("# one\n\nπ\n")},
			{Project: "alpha", Artifact: "markdown", Format: FormatMarkdown, Source: []byte("# two\n\nπ\n")},
		},
		{zipPublication(t, "site", "one"), zipPublication(t, "site", "two")},
	}
	histories := make(map[string][]Revision)
	for i, inputs := range sequences {
		first, err := r.CreateRevision(inputs[0])
		if err != nil {
			t.Fatal(err)
		}
		firstIndex := filepath.Join(r.projectsDir, "alpha", first.Artifact, "indexes", first.RevisionID+".json")
		originalIndex, err := os.ReadFile(firstIndex)
		if err != nil {
			t.Fatal(err)
		}
		second, err := r.ReplaceRevision(inputs[1])
		if err != nil {
			t.Fatal(err)
		}
		// Exercise the latest adapter with a byte-identical third publication.
		legacyMetadata, err := r.Replace(inputs[1])
		if err != nil {
			t.Fatal(err)
		}
		ids, err := r.ListRevisionIDs("alpha", first.Artifact)
		if err != nil || len(ids) != 3 || ids[0] != first.RevisionID || ids[1] != second.RevisionID {
			t.Fatalf("unexpected publication order: %v, %v", ids, err)
		}
		third, err := r.GetRevisionMetadata("alpha", first.Artifact, ids[2])
		if err != nil {
			t.Fatal(err)
		}
		if first.ArtifactID == "" || first.ArtifactID != second.ArtifactID || first.ArtifactID != third.ArtifactID ||
			first.CreatedAt != second.CreatedAt || first.CreatedAt != third.CreatedAt ||
			!second.ModifiedAt.After(first.ModifiedAt) || !third.ModifiedAt.After(second.ModifiedAt) ||
			third.RevisionID == second.RevisionID || third.SourceSHA256 != second.SourceSHA256 || legacyMetadata != third.Metadata {
			t.Fatalf("identity, timestamps or metadata changed unexpectedly: %+v %+v %+v", first, second, third)
		}
		if retainedIndex, err := os.ReadFile(firstIndex); err != nil || !bytes.Equal(retainedIndex, originalIndex) {
			t.Fatalf("first index generation changed after replacement: %s, %v", retainedIndex, err)
		}
		histories[first.Artifact] = []Revision{first, second, third}
		sequences[i] = append(inputs, inputs[1])
	}
	if _, err := r.Create(sequences[0][0]); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate Create error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "projects")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("v2 published into legacy namespace: %v", err)
	}
	closeTestV2(t, r)
	legacy, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if projects, err := legacy.ListProjects(); err != nil || len(projects) != 0 {
		t.Fatalf("legacy catalog sees v2 state: %v, %v", projects, err)
	}
	r = openTestV2(t, dir)
	if projects, err := r.ListProjects(); err != nil || !slices.Equal(projects, []string{"alpha"}) {
		t.Fatalf("v2 projects = %v, %v", projects, err)
	}
	if artifacts, err := r.ListArtifacts("alpha"); err != nil || len(artifacts) != 3 {
		t.Fatalf("v2 artifacts = %v, %v", artifacts, err)
	}
	for _, inputs := range sequences {
		artifact := inputs[0].Artifact
		for i, want := range histories[artifact] {
			checkStoredRevision(t, r, want, inputs[i])
		}
		want := histories[artifact][2]
		latest, source, err := r.Get("alpha", artifact)
		if err != nil || latest != want.Metadata || !bytes.Equal(source, inputs[2].Source) {
			t.Fatalf("latest adapter = %+v, %q, %v", latest, source, err)
		}
		latestMetadata, err := r.GetMetadata("alpha", artifact)
		if err != nil || latestMetadata != latest {
			t.Fatalf("latest metadata adapter = %+v, %v", latestMetadata, err)
		}
		_, root, err := r.GetPublicRoot("alpha", artifact)
		expectedRoot := inputs[2].Source
		if want.Format == FormatZIP {
			expectedRoot = inputs[2].SiteFiles[want.EntryPoint]
			file, err := r.GetSiteFile("alpha", artifact, "assets/app.js")
			if err != nil || !bytes.Equal(file, inputs[2].SiteFiles["assets/app.js"]) {
				t.Fatalf("latest site file adapter = %q, %v", file, err)
			}
		}
		if err != nil || !bytes.Equal(root, expectedRoot) {
			t.Fatalf("latest public root adapter = %q, %v", root, err)
		}
		assertPayloadCount(t, filepath.Join(r.projectsDir, "alpha", artifact, "indexes"), 1)
	}
}

func checkStoredRevision(t *testing.T, r *Repository, want Revision, input NewArtifact) {
	t.Helper()
	got, source, err := r.GetRevision(want.Project, want.Artifact, want.RevisionID)
	if err != nil || !reflect.DeepEqual(got, want) || !bytes.Equal(source, input.Source) {
		t.Fatalf("revision read for %s/%s = %+v, %d bytes, %v", want.Artifact, want.RevisionID, got, len(source), err)
	}
	if got.SourceSHA256 != fmt.Sprintf("%x", sha256.Sum256(input.Source)) {
		t.Fatalf("revision source digest = %s", got.SourceSHA256)
	}
	if len(got.Files) != len(input.SiteFiles) {
		t.Fatalf("manifest has %d files, want %d", len(got.Files), len(input.SiteFiles))
	}
	for path, wantBody := range input.SiteFiles {
		wantFile := RevisionFile{Size: int64(len(wantBody)), SHA256: fmt.Sprintf("%x", sha256.Sum256(wantBody))}
		if got.Files[path] != wantFile {
			t.Fatalf("file manifest for %s = %+v, want %+v", path, got.Files[path], wantFile)
		}
		body, err := r.GetRevisionSiteFile(want.Project, want.Artifact, want.RevisionID, path)
		if err != nil || !bytes.Equal(body, wantBody) {
			t.Fatalf("pinned file %s = %q, %v", path, body, err)
		}
	}
	wantRoot := input.Source
	if input.Format == FormatZIP {
		wantRoot = input.SiteFiles[input.EntryPoint]
	}
	rootRevision, body, err := r.GetRevisionPublicRoot(want.Project, want.Artifact, want.RevisionID)
	if err != nil || rootRevision.RevisionID != want.RevisionID || !bytes.Equal(body, wantRoot) {
		t.Fatalf("pinned root %s = %q, %v", want.RevisionID, body, err)
	}
}

func TestV2ReadsRequireCommittedMembershipAndManifest(t *testing.T) {
	r := openTestV2(t, t.TempDir())
	input := zipPublication(t, "site", "first")
	first, err := r.CreateRevision(input)
	if err != nil {
		t.Fatal(err)
	}
	other := input
	other.Artifact = "other"
	otherRevision, err := r.CreateRevision(other)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.GetRevisionMetadata("alpha", "site", otherRevision.RevisionID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("wrong artifact revision read = %v", err)
	}
	for _, id := range []string{"", "../head.json"} {
		if _, _, err := r.GetRevision("alpha", "site", id); !errors.Is(err, ErrNotFound) {
			t.Fatalf("invalid pinned ID %q read = %v", id, err)
		}
	}
	if _, err := r.GetRevisionSiteFile("alpha", "site", first.RevisionID, "../revision.json"); !errors.Is(err, ErrInvalidSitePath) {
		t.Fatalf("traversal read = %v", err)
	}
	site := filepath.Join(r.payloadDir("alpha", "site", first.RevisionID), "site")
	if err := os.WriteFile(filepath.Join(site, "unlisted.html"), []byte("unlisted"), 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := r.GetRevisionSiteFile("alpha", "site", first.RevisionID, "unlisted.html"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unlisted file read = %v", err)
	}
	source := filepath.Join(r.payloadDir("alpha", "site", first.RevisionID), "source")
	if err := os.WriteFile(source, bytes.Repeat([]byte{0}, len(input.Source)), 0o640); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.GetRevision("alpha", "site", first.RevisionID); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("same-size damaged payload read = %v", err)
	}
	if err := os.Remove(filepath.Join(site, "assets", "app.js")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../index.html", filepath.Join(site, "assets", "app.js")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.GetRevisionSiteFile("alpha", "site", first.RevisionID, "assets/app.js"); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("listed symlink read = %v", err)
	}
}

func TestV2DefinitePublicationFailures(t *testing.T) {
	for _, point := range []string{
		failBeforeRevisionStage, failRevisionSourceWrite, failAfterRevisionStage, failBeforeRevisionIndex,
		failRevisionIndexWrite, failAfterRevisionIndex, failRevisionHeadWrite, failBeforeRevisionHead,
	} {
		t.Run(point, func(t *testing.T) {
			dir := t.TempDir()
			r := openTestV2(t, dir)
			older := zipPublication(t, "site", "older")
			first, err := r.CreateRevision(older)
			if err != nil {
				t.Fatal(err)
			}
			current := zipPublication(t, "site", "current")
			second, err := r.ReplaceRevision(current)
			if err != nil {
				t.Fatal(err)
			}
			artifactDir := filepath.Join(r.projectsDir, "alpha", "site")
			headPath := filepath.Join(artifactDir, "head.json")
			oldHead, err := os.ReadFile(headPath)
			if err != nil {
				t.Fatal(err)
			}
			failed := zipPublication(t, "site", "candidate")
			r.failpoint = func(at string) error {
				if at == point {
					return syscall.ENOSPC
				}
				return nil
			}
			var uncertain *UncertainPublicationError
			if _, err := r.ReplaceRevision(failed); !errors.Is(err, syscall.ENOSPC) || errors.As(err, &uncertain) {
				t.Fatalf("precommit error = %v", err)
			}
			head, err := os.ReadFile(headPath)
			if err != nil || !bytes.Equal(head, oldHead) {
				t.Fatalf("precommit error changed head: %s, %v", head, err)
			}
			assertPayloadCount(t, filepath.Join(artifactDir, "revisions"), 2)
			assertPayloadCount(t, filepath.Join(artifactDir, "indexes"), 2)
			if staged, err := filepath.Glob(filepath.Join(artifactDir, ".head-*")); err != nil || len(staged) != 0 {
				t.Fatalf("staged heads after definite failure = %v, %v", staged, err)
			}

			failed.Project = "unpublished"
			if _, err := r.Create(failed); !errors.Is(err, syscall.ENOSPC) {
				t.Fatalf("precommit create error = %v", err)
			}
			closeTestV2(t, r)
			r = openTestV2(t, dir)
			checkStoredRevision(t, r, first, older)
			checkStoredRevision(t, r, second, current)
			if projects, err := r.ListProjects(); err != nil || !slices.Equal(projects, []string{"alpha"}) {
				t.Fatalf("projects after failed create = %v, %v", projects, err)
			}
			if _, err := r.ListArtifacts("unpublished"); !errors.Is(err, ErrNotFound) {
				t.Fatalf("failed create project read = %v", err)
			}
			if _, err := r.ReplaceRevision(failed); !errors.Is(err, ErrNotFound) {
				t.Fatalf("replace on uncommitted slug = %v", err)
			}
			if _, err := r.CreateRevision(failed); err != nil {
				t.Fatalf("retry create with headless scaffold: %v", err)
			}
		})
	}
}

func TestV2UncertainPublicationReconcilesThroughHead(t *testing.T) {
	for _, point := range []string{failRevisionHeadRename, failRevisionHeadSync} {
		for _, create := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/create=%t", point, create), func(t *testing.T) {
				dir := t.TempDir()
				r := openTestV2(t, dir)
				older := zipPublication(t, "site", "older")
				input := zipPublication(t, "site", "candidate")
				var first Revision
				publish := r.CreateRevision
				if !create {
					var err error
					first, err = r.CreateRevision(older)
					if err != nil {
						t.Fatal(err)
					}
					publish = r.ReplaceRevision
				}
				r.failpoint = func(at string) error {
					if at == point {
						return syscall.EIO
					}
					return nil
				}
				_, err := publish(input)
				var uncertain *UncertainPublicationError
				if !errors.As(err, &uncertain) || !errors.Is(err, syscall.EIO) || uncertain.Project != "alpha" ||
					uncertain.Artifact != "site" || !validPayloadID(uncertain.OperationID) {
					t.Fatalf("uncertain publication = %+v, %v", uncertain, err)
				}
				id := uncertain.OperationID
				artifactDir := filepath.Join(r.projectsDir, "alpha", "site")
				body, err := os.ReadFile(filepath.Join(artifactDir, "revisions", id, "source"))
				if err != nil || !bytes.Equal(body, input.Source) {
					t.Fatalf("uncertain candidate lost before reconciliation: %v", err)
				}
				if _, err := os.Stat(filepath.Join(artifactDir, "indexes", id+".json")); err != nil {
					t.Fatalf("uncertain index lost before reconciliation: %v", err)
				}
				closeTestV2(t, r)
				r = openTestV2(t, dir)
				if !create {
					checkStoredRevision(t, r, first, older)
				}
				record, _, err := r.GetRevision("alpha", "site", id)
				if point == failRevisionHeadSync {
					if err != nil || record.RevisionID != id {
						t.Fatalf("renamed head did not authorize candidate: %+v, %v", record, err)
					}
					checkStoredRevision(t, r, record, input)
				} else {
					if !errors.Is(err, ErrNotFound) {
						t.Fatalf("unreferenced candidate is readable: %v", err)
					}
					assertRevisionPathAbsent(t, filepath.Join(artifactDir, ".head-"+id))
					assertRevisionPathAbsent(t, filepath.Join(artifactDir, "revisions", id))
					assertRevisionPathAbsent(t, filepath.Join(artifactDir, "indexes", id+".json"))
					// A later successful publication must never adopt this candidate.
					if _, err := publishOn(r, input, create); err != nil {
						t.Fatal(err)
					}
					if ids, err := r.ListRevisionIDs("alpha", "site"); err != nil || slices.Contains(ids, id) {
						t.Fatalf("a later publication adopted an unreferenced candidate: %v, %v", ids, err)
					}
				}
			})
		}
	}
}

func publishOn(r *Repository, input NewArtifact, create bool) (Revision, error) {
	if create {
		return r.CreateRevision(input)
	}
	return r.ReplaceRevision(input)
}

func TestV2ConcurrentPublicationsAndReads(t *testing.T) {
	r := openTestV2(t, t.TempDir())
	input := NewArtifact{Project: "alpha", Artifact: "report", Format: FormatHTML, Source: []byte("first")}
	first, err := r.Create(input)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := r.ListRevisionIDs("alpha", "report")
	if err != nil || len(ids) != 1 {
		t.Fatalf("first publication IDs = %v, %v", ids, err)
	}
	pinnedID := ids[0]
	const writers, writes = 4, 8
	start := make(chan struct{})
	var group sync.WaitGroup
	for writer := range writers {
		group.Go(func() {
			<-start
			for i := range writes {
				next := input
				next.Source = []byte(fmt.Sprintf("publication %d/%d", writer, i))
				got, err := r.ReplaceRevision(next)
				if err != nil {
					t.Error(err)
					return
				}
				_, body, err := r.GetRevision("alpha", "report", got.RevisionID)
				if err != nil || !bytes.Equal(body, next.Source) {
					t.Errorf("returned ID %s points to %q, %v", got.RevisionID, body, err)
					return
				}
			}
		})
	}
	for range writers {
		group.Go(func() {
			<-start
			for range writes * 2 {
				metadata, body, err := r.Get("alpha", "report")
				if err != nil || metadata.CreatedAt != first.CreatedAt || int64(len(body)) != metadata.Size {
					t.Errorf("latest read returned inconsistent data: %+v, %q, %v", metadata, body, err)
					return
				}
				_, pinned, err := r.GetRevision("alpha", "report", pinnedID)
				if err != nil || !bytes.Equal(pinned, input.Source) {
					t.Errorf("pinned read during updates = %q, %v", pinned, err)
					return
				}
				if listed, err := r.ListArtifacts("alpha"); err != nil || len(listed) != 1 {
					t.Errorf("catalog read during updates = %v, %v", listed, err)
					return
				}
			}
		})
	}
	close(start)
	group.Wait()
	ids, err = r.ListRevisionIDs("alpha", "report")
	if err != nil || len(ids) != 1+writers*writes || ids[0] != pinnedID {
		t.Fatalf("concurrent publishes lost history: %v, %v", ids, err)
	}
}

func TestV2WriterOwnership(t *testing.T) {
	dir := t.TempDir()
	r := openTestV2(t, dir)
	input := NewArtifact{Project: "alpha", Artifact: "report", Format: FormatHTML, Source: []byte("published")}
	if _, err := r.CreateRevision(input); err != nil {
		t.Fatal(err)
	}
	head := filepath.Join(r.projectsDir, "alpha", "report", "head.json")
	valid, err := os.ReadFile(head)
	if err != nil {
		t.Fatal(err)
	}
	// A probe that reached recovery would report ErrCorrupt rather than ErrVolumeInUse.
	if err := os.WriteFile(head, []byte("corrupt head"), 0o640); err != nil {
		t.Fatal(err)
	}
	runProbe := func(expect string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestV2WriterProbe$")
		cmd.Env = append(os.Environ(), "AIDROP_TEST_V2_VOLUME="+dir, "AIDROP_TEST_V2_EXPECT="+expect)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("ownership probe expecting %s: %v\n%s", expect, err, output)
		}
	}
	runProbe("locked")
	closeTestV2(t, r)
	closeTestV2(t, r)
	if _, err := r.CreateRevision(input); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed writer can publish: %v", err)
	}
	if _, _, err := r.Get("alpha", "report"); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed writer can read: %v", err)
	}
	runProbe("corrupt")
	if _, err := OpenV2(dir); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("failed open in current process = %v", err)
	}
	if err := os.WriteFile(head, valid, 0o640); err != nil {
		t.Fatal(err)
	}
	// Even a failed open in this process released its descriptor and lock.
	r = openTestV2(t, dir)
	if _, body, err := r.Get("alpha", "report"); err != nil || !bytes.Equal(body, input.Source) {
		t.Fatalf("read after reopening = %q, %v", body, err)
	}
	closeTestV2(t, r)
	runProbe("open")
}

func TestV2WriterProbe(t *testing.T) {
	dir := os.Getenv("AIDROP_TEST_V2_VOLUME")
	if dir == "" {
		t.Skip("subprocess only")
	}
	r, err := OpenV2(dir)
	if r != nil {
		defer closeTestV2(t, r)
	}
	var want error
	switch os.Getenv("AIDROP_TEST_V2_EXPECT") {
	case "locked":
		want = ErrVolumeInUse
	case "corrupt":
		want = ErrCorrupt
	case "open":
	default:
		t.Fatal("invalid probe expectation")
	}
	if !errors.Is(err, want) {
		t.Fatalf("OpenV2 = %v, want %v", err, want)
	}
}

func TestV2InterruptedPublicationBeforeHead(t *testing.T) {
	dir := t.TempDir()
	r := openTestV2(t, dir)
	input := NewArtifact{Project: "alpha", Artifact: "report", Format: FormatHTML, Source: []byte("old source")}
	first, err := r.CreateRevision(input)
	if err != nil {
		t.Fatal(err)
	}
	closeTestV2(t, r)

	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestV2InterruptedPublicationProbe$")
	cmd.Env = append(os.Environ(), "AIDROP_TEST_V2_INTERRUPTED_VOLUME="+dir)
	output, err := cmd.CombinedOutput()
	var exited *exec.ExitError
	if !errors.As(err, &exited) || exited.ExitCode() != 77 {
		t.Fatalf("publisher did not exit before switching head: %v\n%s", err, output)
	}

	r = openTestV2(t, dir)
	checkStoredRevision(t, r, first, input)
	ids, err := r.ListRevisionIDs("alpha", "report")
	if err != nil || !slices.Equal(ids, []string{first.RevisionID}) {
		t.Fatalf("interrupted publication changed committed membership: %v, %v", ids, err)
	}
	artifactDir := filepath.Join(r.projectsDir, "alpha", "report")
	staged, err := filepath.Glob(filepath.Join(artifactDir, ".head-*"))
	if err != nil || len(staged) != 0 {
		t.Fatalf("interrupted head staging = %v, %v", staged, err)
	}
	assertPayloadCount(t, filepath.Join(artifactDir, "revisions"), 1)
	assertPayloadCount(t, filepath.Join(artifactDir, "indexes"), 1)
}

func TestV2InterruptedPublicationProbe(t *testing.T) {
	dir := os.Getenv("AIDROP_TEST_V2_INTERRUPTED_VOLUME")
	if dir == "" {
		t.Skip("subprocess only")
	}
	r := openTestV2(t, dir)
	point := failBeforeRevisionHead
	publish := r.ReplaceRevision
	if os.Getenv("AIDROP_TEST_V2_INTERRUPTED_CREATE") == "1" {
		point = failAfterRevisionIndex
		publish = r.CreateRevision
	}
	r.failpoint = func(at string) error {
		if at == point {
			os.Exit(77)
		}
		return nil
	}
	_, err := publish(NewArtifact{Project: "alpha", Artifact: "report", Format: FormatHTML, Source: []byte("staged source")})
	t.Fatalf("interrupted publisher returned: %v", err)
}

func TestV2InterruptedFirstPublicationAfterIndex(t *testing.T) {
	dir := t.TempDir()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestV2InterruptedPublicationProbe$")
	cmd.Env = append(os.Environ(), "AIDROP_TEST_V2_INTERRUPTED_VOLUME="+dir, "AIDROP_TEST_V2_INTERRUPTED_CREATE=1")
	output, err := cmd.CombinedOutput()
	var exited *exec.ExitError
	if !errors.As(err, &exited) || exited.ExitCode() != 77 {
		t.Fatalf("first publication did not exit after staging the index: %v\n%s", err, output)
	}
	r := openTestV2(t, dir)
	artifactDir := filepath.Join(r.projectsDir, "alpha", "report")
	assertPayloadCount(t, filepath.Join(artifactDir, "revisions"), 0)
	assertPayloadCount(t, filepath.Join(artifactDir, "indexes"), 0)
	assertPayloadCount(t, artifactDir, 2) // Empty revision and index directories.
	input := NewArtifact{Project: "alpha", Artifact: "report", Format: FormatHTML, Source: []byte("first committed source")}
	created := publishTestRevision(t, r, input, false)
	checkStoredRevision(t, r, created, input)
}

func TestV2CloseWaitsForPublication(t *testing.T) {
	dir := t.TempDir()
	r := openTestV2(t, dir)
	atHead, proceed := make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-proceed:
		default:
			close(proceed)
		}
	}()
	r.failpoint = func(point string) error {
		if point == failBeforeRevisionHead {
			close(atHead)
			<-proceed
		}
		return nil
	}
	published := make(chan error, 1)
	go func() {
		_, err := r.CreateRevision(NewArtifact{Project: "alpha", Artifact: "report", Format: FormatHTML, Source: []byte("source")})
		published <- err
	}()
	select {
	case <-atHead:
	case err := <-published:
		t.Fatalf("did not reach commit: %v", err)
	}
	closing, closed := make(chan struct{}), make(chan error, 1)
	go func() {
		close(closing)
		closed <- r.Close()
	}()
	<-closing
	if other, err := OpenV2(dir); !errors.Is(err, ErrVolumeInUse) {
		if other != nil {
			_ = other.Close()
		}
		t.Fatalf("ownership released during publication: %v", err)
	}
	close(proceed)
	if err := <-published; err != nil {
		t.Fatal(err)
	}
	if err := <-closed; err != nil {
		t.Fatal(err)
	}
	r = openTestV2(t, dir)
	if _, body, err := r.Get("alpha", "report"); err != nil || string(body) != "source" {
		t.Fatalf("publication after Close = %q, %v", body, err)
	}
}
