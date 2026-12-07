//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package storage

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"testing"
)

func TestV2DeletionDurabilityAndReopen(t *testing.T) {
	tests := []struct {
		name        string
		point       string
		active      bool
		uncertain   bool
		tombstoned  bool
		restoreName bool
	}{
		{name: "success"},
		{name: "rename ENOSPC", point: failRevisionDeleteRename, active: true, uncertain: true},
		{name: "unconfirmed rename survives", point: failRevisionDeleteSync, uncertain: true, tombstoned: true},
		{name: "unconfirmed rename rolls back", point: failRevisionDeleteSync, active: true, uncertain: true, tombstoned: true, restoreName: true},
		{name: "remove fails after commit", point: failRevisionCleanupRemove, tombstoned: true},
		{name: "cleanup sync fails after commit", point: failRevisionCleanupSync},
	}
	for _, scope := range []string{"artifact", "project"} {
		for _, test := range tests {
			t.Run(scope+"/"+test.name, func(t *testing.T) {
				dir := t.TempDir()
				r := openTestV2(t, dir)
				older, newer := zipPublication(t, "site", "older"), zipPublication(t, "site", "newer")
				first := publishTestRevision(t, r, older, false)
				latest := publishTestRevision(t, r, newer, true)
				sibling := zipPublication(t, "sibling", "other")
				other := publishTestRevision(t, r, sibling, false)
				var recreated Revision

				target := filepath.Join(r.projectsDir, "alpha", "site")
				deleteTarget := func() error { return r.DeleteArtifact("alpha", "site") }
				if scope == "project" {
					target = filepath.Join(r.projectsDir, "alpha")
					deleteTarget = func() error { return r.DeleteProject("alpha", "alpha") }
				}
				fixtures := writeReviewFixtures(t, filepath.Join(r.projectsDir, "alpha", "site"))
				if scope == "project" {
					fixtures = append(fixtures, writeReviewFixtures(t, filepath.Join(r.projectsDir, "alpha", ".review-fixtures"))...)
				}

				r.failpoint = failRevisionOperation(test.point, syscall.ENOSPC)
				err := deleteTarget()
				var uncertain *UncertainDeletionError
				if test.uncertain {
					if !errors.As(err, &uncertain) || !errors.Is(err, syscall.ENOSPC) || uncertain.Project != "alpha" ||
						!validPayloadID(uncertain.OperationID) {
						t.Fatalf("delete outcome = %v", err)
					}
					if scope == "artifact" && (uncertain.Artifact != "site" || uncertain.ArtifactID != first.ArtifactID) {
						t.Fatalf("uncertain artifact identity = %+v", uncertain)
					}
					if scope == "project" && (uncertain.Artifact != "" || uncertain.ArtifactID != "") {
						t.Fatalf("unexpected artifact identity in project error: %+v", uncertain)
					}
				} else if err != nil {
					t.Fatalf("confirmed deletion returned %v", err)
				}

				if test.active && !test.restoreName {
					assertRevisionIDs(t, r, "alpha", "site", first.RevisionID, latest.RevisionID)
				} else {
					assertDeletedRevision(t, r, first)
					assertDeletedRevision(t, r, latest)
					for _, path := range fixtures {
						assertRevisionPathAbsent(t, path)
					}
				}
				parent := filepath.Dir(target)
				tombstones, err := filepath.Glob(filepath.Join(parent, deletionPrefix+"*"))
				if err != nil || (len(tombstones) == 1) != test.tombstoned || len(tombstones) > 1 {
					t.Fatalf("deletion tombstones = %v, %v", tombstones, err)
				}
				if test.tombstoned {
					tombstone := tombstones[0]
					if uncertain != nil && filepath.Base(tombstone) != deletionPrefix+uncertain.OperationID {
						t.Fatalf("operation %s did not name %s", uncertain.OperationID, tombstone)
					}
					for _, fixture := range fixtures {
						rel, err := filepath.Rel(target, fixture)
						if err != nil {
							t.Fatal(err)
						}
						assertReviewFixture(t, filepath.Join(tombstone, rel))
					}
					rel, err := filepath.Rel(target, r.payloadDir("alpha", "site", first.RevisionID))
					if err != nil {
						t.Fatal(err)
					}
					oldSource, err := os.ReadFile(filepath.Join(tombstone, rel, "source"))
					if err != nil || !bytes.Equal(oldSource, older.Source) {
						t.Fatalf("tombstoned archive lost before cleanup: %v", err)
					}
				}
				if test.point == failRevisionCleanupRemove {
					recreated = publishTestRevision(t, r, newer, false)
				}
				closeTestV2(t, r)

				if test.restoreName {
					// Model the prior namespace surviving an unconfirmed directory sync.
					if err := os.Rename(tombstones[0], target); err != nil {
						t.Fatal(err)
					}
				} else if test.tombstoned {
					faulted, err := openV2(dir, failRevisionOperation(failRecoveryAuthoritySync, syscall.EIO))
					if !errors.Is(err, syscall.EIO) {
						if faulted != nil {
							closeTestV2(t, faulted)
						}
						t.Fatalf("recovery confirmed authority without a sync: %v", err)
					}
					if _, err := os.Stat(tombstones[0]); err != nil {
						t.Fatalf("recovery removed bytes before authority sync: %v", err)
					}
					if test.point == failRevisionCleanupRemove {
						// A successful deletion may leave a partially removed
						// tree. Recovery must not interpret it as active state.
						relativeArtifact := ""
						if scope == "project" {
							relativeArtifact = "site"
						}
						removeFixture(t, filepath.Join(tombstones[0], relativeArtifact, revisionHeadName))
					}
					faulted, err = openV2(dir, failRevisionOperation(failRevisionCleanupRemove, syscall.EIO))
					if err != nil {
						t.Fatalf("cleanup retry blocked open: %v", err)
					}
					assertDeletedRevision(t, faulted, first)
					if recreated.RevisionID != "" {
						checkStoredRevision(t, faulted, recreated, newer)
					}
					closeTestV2(t, faulted)
				}

				r = openTestV2(t, dir)
				for _, path := range tombstones {
					assertRevisionPathAbsent(t, path)
				}
				if scope == "artifact" || test.active {
					checkStoredRevision(t, r, other, sibling)
				} else {
					var want []string
					if recreated.RevisionID != "" {
						want = []string{"alpha"}
					}
					if projects, err := r.ListProjects(); !slices.Equal(projects, want) || err != nil {
						t.Fatalf("projects after deletion = %v, %v, want %v", projects, err, want)
					}
					assertDeletedRevision(t, r, other)
				}
				if test.active {
					assertRevisionIDs(t, r, "alpha", "site", first.RevisionID, latest.RevisionID)
					checkStoredRevision(t, r, first, older)
					checkStoredRevision(t, r, latest, newer)
					for _, path := range fixtures {
						assertReviewFixture(t, path)
					}
					if err := deleteTarget(); err != nil {
						t.Fatalf("retry after reconciling prior namespace: %v", err)
					}
				}
				if recreated.RevisionID == "" {
					recreated = publishTestRevision(t, r, newer, false)
				}
				if recreated.ArtifactID == first.ArtifactID || slices.Contains([]string{first.RevisionID, latest.RevisionID}, recreated.RevisionID) {
					t.Fatalf("recreated slug reused a deleted identity: %+v", recreated)
				}
				closeTestV2(t, r)
				r = openTestV2(t, dir)
				assertDeletedRevision(t, r, first)
				assertDeletedRevision(t, r, latest)
				assertRevisionIDs(t, r, "alpha", "site", recreated.RevisionID)
				checkStoredRevision(t, r, recreated, newer)
				for _, path := range fixtures {
					assertRevisionPathAbsent(t, path)
				}
			})
		}
	}
}

func TestV2ProjectPresenceFailuresPreserveLastArtifact(t *testing.T) {
	for _, point := range []string{failProjectMarkerCreate, failProjectMarkerSync} {
		t.Run(point, func(t *testing.T) {
			dir := t.TempDir()
			r := openTestV2(t, dir)
			firstInput, latestInput := zipPublication(t, "site", "first"), zipPublication(t, "site", "latest")
			first := publishTestRevision(t, r, firstInput, false)
			latest := publishTestRevision(t, r, latestInput, true)
			projectDir := filepath.Join(r.projectsDir, "alpha")
			r.failpoint = failRevisionOperation(point, syscall.ENOSPC)
			var uncertain *UncertainDeletionError
			if err := r.DeleteArtifact("alpha", "site"); !errors.Is(err, syscall.ENOSPC) || errors.As(err, &uncertain) {
				t.Fatalf("delete before recording project presence = %v", err)
			}
			if tombstones, err := filepath.Glob(filepath.Join(projectDir, deletionPrefix+"*")); err != nil || len(tombstones) != 0 {
				t.Fatalf("pre-delete failure left tombstones %v: %v", tombstones, err)
			}
			closeTestV2(t, r)
			r = openTestV2(t, dir)
			assertRevisionIDs(t, r, "alpha", "site", first.RevisionID, latest.RevisionID)
			checkStoredRevision(t, r, first, firstInput)
			checkStoredRevision(t, r, latest, latestInput)
			if err := r.DeleteArtifact("alpha", "site"); err != nil {
				t.Fatal(err)
			}
			closeTestV2(t, r)
			r = openTestV2(t, dir)
			if artifacts, err := r.ListArtifacts("alpha"); err != nil || len(artifacts) != 0 {
				t.Fatalf("project after retry = %v, %v", artifacts, err)
			}
			if projects, err := r.ListProjects(); err != nil || !slices.Equal(projects, []string{"alpha"}) {
				t.Fatalf("projects after retry = %v, %v", projects, err)
			}
			assertDeletedRevision(t, r, first)
			assertDeletedRevision(t, r, latest)
		})
	}
}

func TestV2InterruptedDeletionBeforeDirectorySync(t *testing.T) {
	dir := t.TempDir()
	r := openTestV2(t, dir)
	input := zipPublication(t, "site", "before delete")
	first := publishTestRevision(t, r, input, false)
	latest := publishTestRevision(t, r, input, true)
	closeTestV2(t, r)
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestV2InterruptedDeletionProbe$")
	cmd.Env = append(os.Environ(), "AIDROP_TEST_V2_DELETE_VOLUME="+dir)
	output, err := cmd.CombinedOutput()
	var exited *exec.ExitError
	if !errors.As(err, &exited) || exited.ExitCode() != 77 {
		t.Fatalf("deleter did not exit before directory sync: %v\n%s", err, output)
	}
	r = openTestV2(t, dir)
	assertDeletedRevision(t, r, first)
	assertDeletedRevision(t, r, latest)
	entries, err := os.ReadDir(filepath.Join(r.projectsDir, "alpha"))
	if err != nil || len(entries) != 1 || entries[0].Name() != revisionProjectMarker {
		t.Fatalf("recovered project entries = %v, %v", entries, err)
	}
	if artifacts, err := r.ListArtifacts("alpha"); err != nil || len(artifacts) != 0 {
		t.Fatalf("recovered project = %v, %v", artifacts, err)
	}
}

func TestV2InterruptedDeletionProbe(t *testing.T) {
	dir := os.Getenv("AIDROP_TEST_V2_DELETE_VOLUME")
	if dir == "" {
		t.Skip("subprocess only")
	}
	r := openTestV2(t, dir)
	r.failpoint = func(point string) error {
		if point == failRevisionDeleteSync {
			os.Exit(77)
		}
		return nil
	}
	t.Fatalf("interrupted deletion returned: %v", r.DeleteArtifact("alpha", "site"))
}

func TestV2ConcurrentDeleteReadPublishAndRecreate(t *testing.T) {
	for _, projectDelete := range []bool{false, true} {
		t.Run(fmt.Sprintf("project=%t", projectDelete), func(t *testing.T) {
			dir := t.TempDir()
			r := openTestV2(t, dir)
			old := zipPublication(t, "site", "old")
			next := zipPublication(t, "site", "new")
			first := publishTestRevision(t, r, old, false)
			start := make(chan struct{})
			var workers sync.WaitGroup
			workers.Go(func() {
				<-start
				for range 24 {
					got, body, err := r.GetRevision("alpha", "site", first.RevisionID)
					if !errors.Is(err, ErrNotFound) && (err != nil || got.ArtifactID != first.ArtifactID || !bytes.Equal(body, old.Source)) {
						t.Errorf("racing old pinned read = %s, %d bytes, %v", got.ArtifactID, len(body), err)
						return
					}
				}
			})
			var published []Revision
			workers.Go(func() {
				<-start
				for range 8 {
					revision, err := r.ReplaceRevision(next)
					if err == nil {
						published = append(published, revision)
					} else if !errors.Is(err, ErrNotFound) {
						t.Errorf("racing publication: %v", err)
						return
					}
				}
			})
			close(start)
			var err error
			if projectDelete {
				err = r.DeleteProject("alpha", "alpha")
			} else {
				err = r.DeleteArtifact("alpha", "site")
			}
			var recreated Revision
			if err == nil {
				recreated, err = r.CreateRevision(next)
			}
			workers.Wait()
			if err != nil || first.ArtifactID == recreated.ArtifactID {
				t.Fatalf("delete and recreate = %s, %v", recreated.ArtifactID, err)
			}
			closeTestV2(t, r)
			r = openTestV2(t, dir)
			assertDeletedRevision(t, r, first)
			checkStoredRevision(t, r, recreated, next)
			want := []string{recreated.RevisionID}
			for _, revision := range published {
				if revision.ArtifactID == first.ArtifactID {
					assertDeletedRevision(t, r, revision)
				} else {
					checkStoredRevision(t, r, revision, next)
					want = append(want, revision.RevisionID)
				}
			}
			assertRevisionIDs(t, r, "alpha", "site", want...)
		})
	}
}

func assertDeletedRevision(t *testing.T, r *Repository, revision Revision) {
	t.Helper()
	if _, _, err := r.GetRevision(revision.Project, revision.Artifact, revision.RevisionID); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleted revision %s is available: %v", revision.RevisionID, err)
	}
}

func writeReviewFixtures(t *testing.T, dir string) []string {
	t.Helper()
	names := []string{"review.json", "review/events.json", "review/retry.json", "cache/counts.json"}
	var paths []string
	for _, name := range names {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		writeRevisionFixture(t, path, []byte(filepath.Base(path)))
		paths = append(paths, path)
	}
	return paths
}

func assertReviewFixture(t *testing.T, path string) {
	t.Helper()
	if body, err := os.ReadFile(path); err != nil || string(body) != filepath.Base(path) {
		t.Errorf("review fixture %s = %q, %v", path, body, err)
	}
}
