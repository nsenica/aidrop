//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package storage

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

func TestV2RecoveryPreservesEvidenceAcrossCatalogOnCorruption(t *testing.T) {
	tests := []struct {
		name string
		path func(Revision, Revision) string
		edit func(*testing.T, string)
	}{
		{"missing head", func(_, _ Revision) string { return revisionHeadName }, removeFixture},
		{"malformed head", func(_, _ Revision) string { return revisionHeadName }, corruptFixture},
		{"missing selected index", func(_, latest Revision) string {
			return filepath.Join(revisionIndexesDir, latest.RevisionID+".json")
		}, removeFixture},
		{"malformed selected index", func(_, latest Revision) string {
			return filepath.Join(revisionIndexesDir, latest.RevisionID+".json")
		}, corruptFixture},
		{"missing historical manifest", func(first, _ Revision) string {
			return filepath.Join(revisionsDirectory, first.RevisionID, revisionManifestName)
		}, removeFixture},
		{"corrupt historical manifest", func(first, _ Revision) string {
			return filepath.Join(revisionsDirectory, first.RevisionID, revisionManifestName)
		}, corruptFixture},
		{"corrupt historical source", func(first, _ Revision) string {
			return filepath.Join(revisionsDirectory, first.RevisionID, "source")
		}, corruptFixture},
		{"missing historical source", func(first, _ Revision) string {
			return filepath.Join(revisionsDirectory, first.RevisionID, "source")
		}, removeFixture},
		{"corrupt non-entry ZIP asset", func(first, _ Revision) string {
			return filepath.Join(revisionsDirectory, first.RevisionID, "site", "assets", "app.js")
		}, corruptFixture},
		{"ZIP asset parent symlink", func(first, _ Revision) string {
			return filepath.Join(revisionsDirectory, first.RevisionID, "site", "assets")
		}, func(t *testing.T, path string) {
			t.Helper()
			moved := path + "-moved"
			if err := os.Rename(path, moved); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(moved, path); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			r := openTestV2(t, dir)
			earlier := zipPublication(t, "earlier", "healthy")
			earlier.Project = "a"
			firstEarlier := publishTestRevision(t, r, earlier, false)
			publishTestRevision(t, r, earlier, true)
			staged := stageTestRevision(t, r, earlier, true)
			tombstone := filepath.Join(r.projectsDir, deletionPrefix+staged)
			if err := os.Mkdir(tombstone, 0o750); err != nil {
				t.Fatal(err)
			}
			tombstoneState := filepath.Join(tombstone, "retired-review")
			writeRevisionFixture(t, tombstoneState, []byte("deletion evidence"))

			later := zipPublication(t, "later", "archive")
			later.Project = "z"
			first := publishTestRevision(t, r, later, false)
			latest := publishTestRevision(t, r, later, true)
			earlierDir := filepath.Join(r.projectsDir, "a", "earlier")
			laterDir := filepath.Join(r.projectsDir, "z", "later")
			closeTestV2(t, r)
			test.edit(t, filepath.Join(laterDir, test.path(first, latest)))
			if reopened, err := OpenV2(dir); !errors.Is(err, ErrCorrupt) {
				if reopened != nil {
					closeTestV2(t, reopened)
				}
				t.Fatalf("recovery returned %v, want corruption", err)
			}
			for _, path := range []string{
				filepath.Join(earlierDir, revisionsDirectory, staged, "source"),
				filepath.Join(earlierDir, revisionIndexesDir, staged+".json"),
				filepath.Join(earlierDir, revisionIndexesDir, firstEarlier.RevisionID+".json"),
				filepath.Join(earlierDir, ".head-"+staged),
				tombstoneState,
				filepath.Join(laterDir, revisionsDirectory, latest.RevisionID, "source"),
			} {
				if _, err := os.Stat(path); err != nil {
					t.Errorf("recovery discarded evidence at %s: %v", path, err)
				}
			}
		})
	}
}

func TestV2RecoveryReclaimsOnlyGeneratedUnreachablePaths(t *testing.T) {
	dir := t.TempDir()
	r := openTestV2(t, dir)
	older, newer := zipPublication(t, "site", "older"), zipPublication(t, "site", "newer")
	first := publishTestRevision(t, r, older, false)
	latest := publishTestRevision(t, r, newer, true)
	staged := stageTestRevision(t, r, newer, true)
	artifactDir := filepath.Join(r.projectsDir, "alpha", "site")
	uppercase := strings.Repeat("A", 32)
	opaque := []string{"review.json", ".head-manual", ".head-" + uppercase, "indexes/operator-note", "indexes/" + uppercase + ".json", "revisions/" + uppercase + "/note"}
	for _, name := range opaque {
		path := filepath.Join(artifactDir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		writeRevisionFixture(t, path, []byte(name))
	}
	closeTestV2(t, r)
	r = openTestV2(t, dir)
	checkStoredRevision(t, r, first, older)
	checkStoredRevision(t, r, latest, newer)
	assertRevisionIDs(t, r, "alpha", "site", first.RevisionID, latest.RevisionID)
	for _, name := range []string{
		".head-" + staged, filepath.Join(revisionsDirectory, staged),
		filepath.Join(revisionIndexesDir, staged+".json"),
		filepath.Join(revisionIndexesDir, first.RevisionID+".json"),
	} {
		assertRevisionPathAbsent(t, filepath.Join(artifactDir, name))
	}
	for _, name := range opaque {
		if body, err := os.ReadFile(filepath.Join(artifactDir, name)); err != nil || string(body) != name {
			t.Errorf("opaque state %s = %q, %v", name, body, err)
		}
	}
}

func TestV2HeadlessRecoveryKeepsStageUntilCandidateCleanupIsDurable(t *testing.T) {
	for _, point := range []string{failRecoveryAuthoritySync, failRevisionCleanupRemove, failRevisionCleanupSync} {
		t.Run(point, func(t *testing.T) {
			dir := t.TempDir()
			r := openTestV2(t, dir)
			input := zipPublication(t, "site", "uncommitted")
			stage := stageTestRevision(t, r, input, false)
			artifactDir := filepath.Join(r.projectsDir, "alpha", "site")
			closeTestV2(t, r)

			reopened, err := openV2(dir, failRevisionOperation(point, syscall.EIO))
			if point == failRecoveryAuthoritySync {
				if !errors.Is(err, syscall.EIO) {
					t.Fatalf("authority sync failure = %v", err)
				}
			} else if err != nil {
				t.Fatalf("cleanup failure blocked open: %v", err)
			}
			if reopened != nil {
				if _, _, err := reopened.GetRevision("alpha", "site", stage); !errors.Is(err, ErrNotFound) {
					t.Fatalf("staging became readable: %v", err)
				}
				closeTestV2(t, reopened)
			}
			stagePath := filepath.Join(artifactDir, ".head-"+stage)
			if _, err := os.Stat(stagePath); err != nil {
				t.Fatalf("stage evidence discarded too early: %v", err)
			}
			if point != failRevisionCleanupSync {
				if _, err := os.Stat(filepath.Join(artifactDir, "revisions", stage, "source")); err != nil {
					t.Fatalf("candidate removed before authorized cleanup: %v", err)
				}
			}

			r = openTestV2(t, dir)
			assertRevisionPathAbsent(t, stagePath)
			assertRevisionPathAbsent(t, filepath.Join(artifactDir, "indexes", stage+".json"))
			assertRevisionPathAbsent(t, filepath.Join(artifactDir, "revisions", stage))
			created := publishTestRevision(t, r, input, false)
			assertRevisionIDs(t, r, "alpha", "site", created.RevisionID)
			checkStoredRevision(t, r, created, input)
		})
	}
}

func TestV2InitialStageSyncFailureDoesNotWritePayloadOrIndex(t *testing.T) {
	dir := t.TempDir()
	r := openTestV2(t, dir)
	r.failpoint = failRevisionOperation(failInitialStageSync, syscall.ENOSPC)
	input := zipPublication(t, "site", "first")
	if _, err := r.CreateRevision(input); !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("create error = %v", err)
	}
	artifactDir := filepath.Join(r.projectsDir, "alpha", "site")
	assertPayloadCount(t, filepath.Join(artifactDir, "indexes"), 0)
	assertPayloadCount(t, filepath.Join(artifactDir, "revisions"), 0)
	closeTestV2(t, r)
	r = openTestV2(t, dir)
	created := publishTestRevision(t, r, input, false)
	checkStoredRevision(t, r, created, input)
}

func publishTestRevision(t *testing.T, r *Repository, input NewArtifact, replace bool) Revision {
	t.Helper()
	revision, err := publishOn(r, input, !replace)
	if err != nil {
		t.Fatal(err)
	}
	return revision
}

func stageTestRevision(t *testing.T, r *Repository, input NewArtifact, replace bool) string {
	t.Helper()
	r.failpoint = failRevisionOperation(failRevisionHeadRename, syscall.EIO)
	_, err := publishOn(r, input, !replace)
	r.failpoint = nil
	var uncertain *UncertainPublicationError
	if !errors.As(err, &uncertain) || !validPayloadID(uncertain.OperationID) {
		t.Fatalf("staging error = %v", err)
	}
	return uncertain.OperationID
}

func failRevisionOperation(point string, err error) func(string) error {
	return func(at string) error {
		if at == point {
			return err
		}
		return nil
	}
}

func assertRevisionIDs(t *testing.T, r *Repository, project, artifact string, want ...string) {
	t.Helper()
	if got, err := r.ListRevisionIDs(project, artifact); !slices.Equal(want, got) || err != nil {
		t.Fatalf("membership for %s/%s = %v, %v, want %v", project, artifact, got, err, want)
	}
}

func assertRevisionPathAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("expected %s to be absent: %v", path, err)
	}
}

func writeRevisionFixture(t *testing.T, path string, body []byte) {
	t.Helper()
	if err := os.WriteFile(path, body, 0o640); err != nil {
		t.Fatal(err)
	}
}

func removeFixture(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
}

func corruptFixture(t *testing.T, path string) {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	writeRevisionFixture(t, path, bytes.Repeat([]byte("!"), len(body)))
}
