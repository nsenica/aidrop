package storage

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
)

const (
	revisionProjectMarker     = ".project"
	deletionPrefix            = ".delete-"
	failProjectMarkerCreate   = "revision-project-marker-create"
	failProjectMarkerSync     = "revision-project-marker-sync"
	failRevisionDeleteRename  = "revision-delete-rename"
	failRevisionDeleteSync    = "revision-delete-sync"
	failRevisionCleanupRemove = "revision-cleanup-remove"
	failRevisionCleanupSync   = "revision-cleanup-sync"
)

// UncertainDeletionError identifies a deletion whose rename or durability
// could not be confirmed. Artifact and ArtifactID are empty for project deletion.
type UncertainDeletionError struct {
	Project, Artifact string
	ArtifactID        string
	OperationID       string
	Err               error
}

func (e *UncertainDeletionError) Error() string {
	target := e.Project
	if e.Artifact != "" {
		target += "/" + e.Artifact
	}
	return fmt.Sprintf("deletion of %s operation %s has an uncertain outcome: %v", target, e.OperationID, e.Err)
}

func (e *UncertainDeletionError) Unwrap() error { return e.Err }

// Record project presence while a committed artifact still witnesses it.
// Distinct artifact deletions can both create and sync the same empty marker.
func (r *Repository) preserveProjectBeforeArtifactDelete(projectDir string) error {
	err := r.injectFailure(failProjectMarkerCreate)
	if err == nil {
		err = makeRevisionDirectory(filepath.Join(projectDir, revisionProjectMarker))
	}
	if err != nil {
		return fmt.Errorf("record project presence: %w", err)
	}
	if err := r.syncRevisionDirectory(projectDir, failProjectMarkerSync); err != nil {
		return fmt.Errorf("sync project presence: %w", err)
	}
	return nil
}

// The caller holds the artifact write lock or exclusive catalog ownership.
func (r *Repository) deleteRevisionNamespace(path, project, artifact, artifactID string) error {
	id, err := newPayloadID()
	if err != nil {
		return fmt.Errorf("create deletion identifier: %w", err)
	}
	parent := filepath.Dir(path)
	tombstone := deletionPrefix + id
	uncertain := &UncertainDeletionError{Project: project, Artifact: artifact, ArtifactID: artifactID, OperationID: id}

	err = r.injectFailure(failRevisionDeleteRename)
	if err == nil {
		err = os.Rename(path, filepath.Join(parent, tombstone))
	}
	if err != nil {
		uncertain.Err = fmt.Errorf("rename into deletion tombstone: %w", err)
		return uncertain
	}
	// Both names are in one directory. Until this sync succeeds, recovery
	// may see the original name and must be able to read its complete state.
	if err := r.syncRevisionDirectory(parent, failRevisionDeleteSync); err != nil {
		uncertain.Err = fmt.Errorf("sync deletion parent: %w", err)
		return uncertain
	}
	if err := r.reclaimRevisionPaths(parent, []string{tombstone}); err != nil {
		slog.Warn("revision deletion cleanup incomplete", "operation_id", id, "error", err)
	}
	return nil
}

func (r *Repository) reclaimRevisionPaths(dir string, names []string) error {
	for _, name := range names {
		path := filepath.Join(dir, name)
		if err := r.injectFailure(failRevisionCleanupRemove); err != nil {
			return fmt.Errorf("remove %s: %w", path, err)
		}
		if err := os.RemoveAll(path); err != nil {
			return fmt.Errorf("remove %s: %w", path, err)
		}
	}
	if err := r.syncRevisionDirectory(dir, failRevisionCleanupSync); err != nil {
		return fmt.Errorf("sync reclaimed directory %s: %w", dir, err)
	}
	return nil
}
