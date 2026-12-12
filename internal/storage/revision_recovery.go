package storage

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const failRecoveryAuthoritySync = "revision-recovery-authority-sync"

type revisionCleanupBatch struct {
	dir   string
	names []string
}

type revisionRecovery struct {
	authority string
	cleanup   []revisionCleanupBatch
}

// Startup holds exclusive volume ownership. Validate the entire active
// catalog before making any change to staged, obsolete, or deleted state.
func (r *Repository) recoverRevisions() error {
	plan, err := r.planCatalogRecovery()
	if err != nil {
		return err
	}

	// A process restart can observe a rename whose directory sync failed.
	// Settle the observed name before deleting anything the prior name needed.
	for _, recovery := range plan {
		if err := r.syncRevisionDirectory(recovery.authority, failRecoveryAuthoritySync); err != nil {
			return fmt.Errorf("sync recovered authority %s: %w", recovery.authority, err)
		}
	}
	for _, recovery := range plan {
		for _, batch := range recovery.cleanup {
			if err := r.reclaimRevisionPaths(batch.dir, batch.names); err != nil {
				slog.Warn("revision recovery cleanup incomplete", "error", err)
				break // Keep any staging evidence needed by the next recovery.
			}
		}
	}
	return nil
}

func (r *Repository) planCatalogRecovery() ([]revisionRecovery, error) {
	projects, err := os.ReadDir(r.projectsDir)
	if err != nil {
		return nil, err
	}
	var plan []revisionRecovery
	plan = appendDeletionRecovery(plan, r.projectsDir, projects)
	for _, project := range projects {
		if ValidateSlug(project.Name()) != nil {
			continue
		}
		projectDir := filepath.Join(r.projectsDir, project.Name())
		if err := requireRevisionDirectory(projectDir); err != nil {
			return nil, err
		}
		artifacts, err := os.ReadDir(projectDir)
		if err != nil {
			return nil, err
		}
		plan = appendDeletionRecovery(plan, projectDir, artifacts)
		for _, artifact := range artifacts {
			if artifact.Name() == revisionProjectMarker && !artifact.IsDir() {
				return nil, fmt.Errorf("%w: invalid project presence marker in %s", ErrCorrupt, project.Name())
			}
			if ValidateSlug(artifact.Name()) != nil {
				continue
			}
			recovery, err := r.planRevisionRecovery(project.Name(), artifact.Name())
			if err != nil {
				return nil, fmt.Errorf("validate %s/%s: %w", project.Name(), artifact.Name(), err)
			}
			plan = append(plan, recovery)
		}
	}
	return plan, nil
}

func appendDeletionRecovery(plan []revisionRecovery, dir string, entries []os.DirEntry) []revisionRecovery {
	batch := revisionCleanupBatch{dir: dir}
	for _, entry := range entries {
		if id, ok := strings.CutPrefix(entry.Name(), deletionPrefix); ok && ValidRevisionID(id) && entry.IsDir() {
			batch.names = append(batch.names, entry.Name())
		}
	}
	if len(batch.names) != 0 {
		plan = append(plan, revisionRecovery{authority: dir, cleanup: []revisionCleanupBatch{batch}})
	}
	return plan
}

func (r *Repository) planRevisionRecovery(project, artifact string) (revisionRecovery, error) {
	dir := filepath.Join(r.projectsDir, project, artifact)
	recovery := revisionRecovery{authority: dir}
	if err := requireRevisionDirectory(dir); err != nil {
		return recovery, err
	}
	head, index, err := r.readRevisionIndex(project, artifact)
	headless := errors.Is(err, ErrNotFound)
	if err != nil && !headless {
		return recovery, err
	}
	unbound := !headless && head.IndexSHA256 == ""
	retained := make(map[string]int, len(index.IDs))
	anchorRevisions := make(map[string]Revision, len(index.IDs))
	for position, id := range index.IDs {
		record, err := r.readRevisionManifest(project, artifact, head, id)
		if err == nil {
			err = verifyRevisionPayload(r.payloadDir(project, artifact, id), record)
		}
		if err != nil {
			return recovery, fmt.Errorf("validate revision %s: %w", id, err)
		}
		retained[id] = position
		anchorRevisions[id] = *record.revision
	}

	staged := make(map[string]bool)
	stagedHeads := revisionCleanupBatch{dir: dir}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return recovery, err
	}
	feedbackStages := revisionCleanupBatch{dir: dir}
	for _, entry := range entries {
		name := entry.Name()
		if name == feedbackName && !headless {
			if err := validateRecoveredFeedback(dir, head.ArtifactID, index.IDs, anchorRevisions); err != nil {
				return recovery, err
			}
		} else if id, ok := strings.CutPrefix(name, feedbackStagePrefix); ok && ValidRevisionID(id) && entry.Type().IsRegular() {
			feedbackStages.names = append(feedbackStages.names, name)
		} else if id, ok := strings.CutPrefix(name, revisionStagePrefix); ok && ValidRevisionID(id) && entry.Type().IsRegular() {
			if _, committed := retained[id]; unbound && committed {
				return recovery, fmt.Errorf("%w: unbound index selects staged revision %s", ErrCorrupt, id)
			}
			staged[id] = true
			stagedHeads.names = append(stagedHeads.names, name)
		} else if headless && !(entry.IsDir() && (name == revisionsDirectory || name == revisionIndexesDir)) {
			return recovery, fmt.Errorf("%w: unexpected %s without a committed head", ErrCorrupt, name)
		}
	}
	for _, name := range []string{revisionsDirectory, revisionIndexesDir} {
		child := filepath.Join(dir, name)
		if err := inspectRevisionDirectory(child); err != nil {
			if headless && errors.Is(err, ErrNotFound) {
				continue
			}
			return recovery, requireRevisionPath(err)
		}
		entries, err := os.ReadDir(child)
		if err != nil {
			return recovery, err
		}
		batch := revisionCleanupBatch{dir: child}
		for _, entry := range entries {
			id, generated := recoveryCandidateID(name, entry)
			position, committed := retained[id]
			if headless && (!generated || !staged[id]) {
				return recovery, fmt.Errorf("%w: %s/%s has no head or matching stage", ErrCorrupt, name, entry.Name())
			}
			if unbound && id != "" && !generated {
				return recovery, fmt.Errorf("%w: unexpected entry type for %s/%s under an unbound index", ErrCorrupt, name, entry.Name())
			}
			if !generated || (name == revisionsDirectory && committed) || id == head.Latest {
				continue
			}
			if unbound {
				if committed {
					// Surviving P02 generations witness older membership.
					// Keep them until a publication supplies a bound head.
					var prior revisionIndex
					if err := readRevisionJSON(filepath.Join(child, entry.Name()), &prior); err != nil {
						return recovery, requireRevisionPath(err)
					}
					if prior.ArtifactID != head.ArtifactID || !slices.Equal(prior.IDs, index.IDs[:position+1]) {
						return recovery, fmt.Errorf("%w: selected index disagrees with prior generation %s", ErrCorrupt, id)
					}
					continue
				}
				if !staged[id] {
					return recovery, fmt.Errorf("%w: %s/%s is not accounted for by the unbound index or staging", ErrCorrupt, name, entry.Name())
				}
			}
			// A complete index for a headless first publication cannot refer
			// to prior revisions. An interrupted write may leave partial JSON.
			if headless && name == revisionIndexesDir {
				var candidate revisionIndex
				err := readRevisionJSON(filepath.Join(child, entry.Name()), &candidate)
				if err != nil && !errors.Is(err, ErrCorrupt) {
					return recovery, err
				}
				if err == nil && (len(candidate.IDs) != 1 || candidate.IDs[0] != id) {
					return recovery, fmt.Errorf("%w: staged index %s refers to unexpected membership", ErrCorrupt, id)
				}
			}
			batch.names = append(batch.names, entry.Name())
		}
		if len(batch.names) != 0 || ((headless || unbound) && len(stagedHeads.names) != 0) {
			// Sync even empty directories before removing the evidence. A
			// previous cleanup may have removed files without syncing them.
			recovery.cleanup = append(recovery.cleanup, batch)
		}
	}
	if len(stagedHeads.names) != 0 {
		recovery.cleanup = append(recovery.cleanup, stagedHeads)
	}
	if len(feedbackStages.names) != 0 {
		recovery.cleanup = append(recovery.cleanup, feedbackStages)
	}
	return recovery, nil
}

func recoveryCandidateID(directory string, entry os.DirEntry) (string, bool) {
	if directory == revisionsDirectory {
		if ValidRevisionID(entry.Name()) {
			return entry.Name(), entry.IsDir()
		}
		return "", false
	}
	id, ok := strings.CutSuffix(entry.Name(), ".json")
	if ok && ValidRevisionID(id) {
		return id, entry.Type().IsRegular()
	}
	return "", false
}

func verifyRevisionPayload(dir string, record metadataRecord) error {
	if err := verifyRevisionFile(filepath.Join(dir, "source"), RevisionFile{Size: record.Size, SHA256: record.revision.SourceSHA256}); err != nil {
		return err
	}
	siteDir := filepath.Join(dir, "site")
	if record.Format == FormatZIP {
		return verifyRevisionSite(siteDir, record.revision.Files)
	}
	if _, err := os.Lstat(siteDir); err == nil {
		return fmt.Errorf("%w: unexpected extracted site for %s revision", ErrCorrupt, record.Format)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func verifyRevisionSite(siteDir string, files map[string]RevisionFile) error {
	if err := requireRevisionDirectory(siteDir); err != nil {
		return err
	}
	// Walk the extracted tree so a valid-looking manifest cannot hide a file.
	fileCount := 0
	err := filepath.WalkDir(siteDir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return requireRevisionPath(err)
		}
		if entry.IsDir() {
			return nil
		}
		relative, err := filepath.Rel(siteDir, path)
		if err != nil {
			return err
		}
		sitePath := filepath.ToSlash(relative)
		expected, listed := files[sitePath]
		if !listed {
			return fmt.Errorf("%w: extracted site entry %q is absent from the revision manifest", ErrCorrupt, sitePath)
		}
		if err := verifyRevisionFile(path, expected); err != nil {
			return fmt.Errorf("verify site file %s: %w", sitePath, err)
		}
		fileCount++
		return nil
	})
	if err != nil {
		return err
	}
	if fileCount != len(files) {
		return fmt.Errorf("%w: extracted site has %d files, revision manifest lists %d", ErrCorrupt, fileCount, len(files))
	}
	return nil
}

func verifyRevisionFile(path string, expected RevisionFile) error {
	info, err := inspectRegularRevisionFile(path)
	if err != nil {
		return requireRevisionPath(err)
	}
	if info.Size() != expected.Size {
		return fmt.Errorf("%w: %s size does not match revision manifest", ErrCorrupt, filepath.Base(path))
	}
	file, err := os.Open(path)
	if err != nil {
		return requireRevisionPath(err)
	}
	defer file.Close()
	digest := sha256.New()
	n, err := io.Copy(digest, file)
	if err != nil {
		return err
	}
	if n != expected.Size || hex.EncodeToString(digest.Sum(nil)) != expected.SHA256 {
		return fmt.Errorf("%w: %s does not match revision manifest", ErrCorrupt, filepath.Base(path))
	}
	return nil
}
