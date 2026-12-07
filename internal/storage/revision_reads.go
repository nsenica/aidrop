package storage

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
)

// ListRevisionIDs returns committed revision IDs in publication order.
func (r *Repository) ListRevisionIDs(project, artifact string) ([]string, error) {
	if r.volume == nil {
		return nil, ErrRevisionStorageUnavailable
	}
	if err := validateRevisionSlugs(project, artifact); err != nil {
		return nil, err
	}
	unlock := r.lockArtifact(project, artifact, false)
	defer unlock()

	_, index, err := r.readRevisionIndex(project, artifact)
	return index.IDs, err
}

// GetRevision returns the manifest and original uploaded bytes for one committed revision.
func (r *Repository) GetRevision(project, artifact, revisionID string) (Revision, []byte, error) {
	unlock, err := r.lockPinnedRevision(project, artifact, revisionID)
	if err != nil {
		return Revision{}, nil, err
	}
	defer unlock()
	record, err := r.readRevisionRecord(project, artifact, revisionID)
	if err != nil {
		return Revision{}, nil, err
	}
	source, err := r.readSourceLocked(project, artifact, record)
	if err != nil {
		return Revision{}, nil, err
	}
	return *record.revision, source, nil
}

// GetRevisionMetadata returns one committed manifest without reading payload files.
func (r *Repository) GetRevisionMetadata(project, artifact, revisionID string) (Revision, error) {
	unlock, err := r.lockPinnedRevision(project, artifact, revisionID)
	if err != nil {
		return Revision{}, err
	}
	defer unlock()
	record, err := r.readRevisionRecord(project, artifact, revisionID)
	if err != nil {
		return Revision{}, err
	}
	return *record.revision, nil
}

// GetRevisionPublicRoot returns the standalone source or the extracted ZIP entry point.
func (r *Repository) GetRevisionPublicRoot(project, artifact, revisionID string) (Revision, []byte, error) {
	unlock, err := r.lockPinnedRevision(project, artifact, revisionID)
	if err != nil {
		return Revision{}, nil, err
	}
	defer unlock()
	record, err := r.readRevisionRecord(project, artifact, revisionID)
	if err != nil {
		return Revision{}, nil, err
	}
	body, err := r.readPublicRootLocked(project, artifact, record)
	if err != nil {
		return Revision{}, nil, err
	}
	return *record.revision, body, nil
}

// GetRevisionSiteFile returns an extracted file from one committed ZIP revision.
func (r *Repository) GetRevisionSiteFile(project, artifact, revisionID, sitePath string) ([]byte, error) {
	if err := ValidateSitePath(sitePath); err != nil {
		return nil, err
	}
	unlock, err := r.lockPinnedRevision(project, artifact, revisionID)
	if err != nil {
		return nil, err
	}
	defer unlock()
	record, err := r.readRevisionRecord(project, artifact, revisionID)
	if err != nil {
		return nil, err
	}
	if record.Format != FormatZIP {
		return nil, fmt.Errorf("%w: revision is not a ZIP site", ErrNotFound)
	}
	return r.readSiteFileLocked(project, artifact, record, sitePath)
}

func (r *Repository) lockPinnedRevision(project, artifact, revisionID string) (func(), error) {
	if r.volume == nil {
		return nil, ErrRevisionStorageUnavailable
	}
	if err := validateRevisionSlugs(project, artifact); err != nil {
		return nil, err
	}
	if !validPayloadID(revisionID) {
		return nil, ErrNotFound
	}
	return r.lockArtifact(project, artifact, false), nil
}

func validateRevisionSlugs(project, artifact string) error {
	if err := ValidateSlug(project); err != nil {
		return fmt.Errorf("project: %w", err)
	}
	if err := ValidateSlug(artifact); err != nil {
		return fmt.Errorf("artifact: %w", err)
	}
	return nil
}

// readRevisionRecord requires the catalog lock plus the artifact lock, or
// exclusive catalog ownership. An empty revision ID selects the current head.
func (r *Repository) readRevisionRecord(project, artifact, revisionID string) (metadataRecord, error) {
	head, index, err := r.readRevisionIndex(project, artifact)
	if err != nil {
		return metadataRecord{}, err
	}
	if revisionID == "" {
		revisionID = head.Latest
	} else if !slices.Contains(index.IDs, revisionID) {
		return metadataRecord{}, fmt.Errorf("%w: revision %q", ErrNotFound, revisionID)
	}
	return r.readRevisionManifest(project, artifact, head, revisionID)
}

func (r *Repository) readRevisionIndex(project, artifact string) (revisionHead, revisionIndex, error) {
	if r.closed {
		return revisionHead{}, revisionIndex{}, ErrClosed
	}
	projectDir := filepath.Join(r.projectsDir, project)
	artifactDir := filepath.Join(projectDir, artifact)
	for _, dir := range []string{projectDir, artifactDir} {
		if err := inspectRevisionDirectory(dir); err != nil {
			return revisionHead{}, revisionIndex{}, err
		}
	}
	var head revisionHead
	if err := readRevisionJSON(filepath.Join(artifactDir, revisionHeadName), &head); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			err = fmt.Errorf("%w: %s/%s", ErrNotFound, project, artifact)
		}
		return revisionHead{}, revisionIndex{}, err
	}
	if !validPayloadID(head.ArtifactID) || !validPayloadID(head.Latest) {
		return revisionHead{}, revisionIndex{}, fmt.Errorf("%w: invalid revision head", ErrCorrupt)
	}
	indexDir := filepath.Join(artifactDir, revisionIndexesDir)
	if err := requireRevisionDirectory(indexDir); err != nil {
		return revisionHead{}, revisionIndex{}, err
	}
	var index revisionIndex
	if err := readRevisionJSON(filepath.Join(indexDir, head.Latest+".json"), &index); err != nil {
		return revisionHead{}, revisionIndex{}, requireRevisionPath(err)
	}
	if err := validateRevisionIndex(head, index); err != nil {
		return revisionHead{}, revisionIndex{}, err
	}
	return head, index, nil
}

func validateRevisionIndex(head revisionHead, index revisionIndex) error {
	if index.ArtifactID != head.ArtifactID || len(index.IDs) == 0 || index.IDs[len(index.IDs)-1] != head.Latest {
		return fmt.Errorf("%w: index does not match revision head", ErrCorrupt)
	}
	seen := make(map[string]struct{}, len(index.IDs))
	for _, id := range index.IDs {
		if !validPayloadID(id) {
			return fmt.Errorf("%w: invalid revision ID in index", ErrCorrupt)
		}
		if _, exists := seen[id]; exists {
			return fmt.Errorf("%w: duplicate revision ID in index", ErrCorrupt)
		}
		seen[id] = struct{}{}
	}
	return nil
}

// readRevisionManifest is called only after the caller has established membership.
func (r *Repository) readRevisionManifest(project, artifact string, head revisionHead, id string) (metadataRecord, error) {
	dir := r.payloadDir(project, artifact, id)
	for _, path := range []string{filepath.Dir(dir), dir} {
		if err := requireRevisionDirectory(path); err != nil {
			return metadataRecord{}, err
		}
	}
	var revision Revision
	if err := readRevisionJSON(filepath.Join(dir, revisionManifestName), &revision); err != nil {
		return metadataRecord{}, requireRevisionPath(err)
	}
	record := metadataRecord{Metadata: revision.Metadata, PayloadID: id, revision: &revision}
	if err := validateRecord(project, artifact, record); err != nil {
		return metadataRecord{}, err
	}
	if revision.ArtifactID != head.ArtifactID || revision.RevisionID != id || !validSHA256(revision.SourceSHA256) {
		return metadataRecord{}, fmt.Errorf("%w: invalid revision manifest identity or digest", ErrCorrupt)
	}
	if revision.Format == FormatZIP {
		if _, exists := revision.Files[revision.EntryPoint]; !exists {
			return metadataRecord{}, fmt.Errorf("%w: ZIP entry point is absent from the manifest", ErrCorrupt)
		}
		for path, file := range revision.Files {
			if ValidateSitePath(path) != nil || file.Size < 0 || !validSHA256(file.SHA256) {
				return metadataRecord{}, fmt.Errorf("%w: invalid ZIP file manifest entry", ErrCorrupt)
			}
		}
	} else if len(revision.Files) != 0 {
		return metadataRecord{}, fmt.Errorf("%w: unexpected ZIP file manifest entries", ErrCorrupt)
	}
	return record, nil
}

// Startup checks the active authority without reclaiming any bytes. P03 extends
// this pass to validate every revision and identify what can be safely reclaimed.
func (r *Repository) validateRevisionCatalog() error {
	projects, err := os.ReadDir(r.projectsDir)
	if err != nil {
		return err
	}
	for _, project := range projects {
		if ValidateSlug(project.Name()) != nil {
			continue
		}
		dir := filepath.Join(r.projectsDir, project.Name())
		if err := requireRevisionDirectory(dir); err != nil {
			return err
		}
		artifacts, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, artifact := range artifacts {
			if ValidateSlug(artifact.Name()) != nil {
				continue
			}
			if _, _, err := r.readRevisionIndex(project.Name(), artifact.Name()); err != nil && !errors.Is(err, ErrNotFound) {
				return fmt.Errorf("validate %s/%s: %w", project.Name(), artifact.Name(), err)
			}
		}
	}
	return nil
}

func requireRevisionPath(err error) error {
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, ErrNotFound) {
		return fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	return err
}

func inspectRevisionDirectory(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: directory %s is missing", ErrNotFound, filepath.Base(path))
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%w: %s is not a directory", ErrCorrupt, filepath.Base(path))
	}
	return nil
}

func requireRevisionDirectory(path string) error {
	return requireRevisionPath(inspectRevisionDirectory(path))
}

func readRevisionJSON(path string, value any) error {
	body, err := readRegularRevisionFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, value); err != nil {
		return fmt.Errorf("%w: decode %s: %v", ErrCorrupt, filepath.Base(path), err)
	}
	return nil
}

func readRegularRevisionFile(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s is not a regular file", ErrCorrupt, filepath.Base(path))
	}
	return os.ReadFile(path)
}

func readRevisionFile(path string, expected RevisionFile) ([]byte, error) {
	body, err := readRegularRevisionFile(path)
	if err != nil {
		return nil, requireRevisionPath(err)
	}
	if int64(len(body)) != expected.Size || sha256Hex(body) != expected.SHA256 {
		return nil, fmt.Errorf("%w: stored file size or digest does not match revision manifest", ErrCorrupt)
	}
	return body, nil
}

func validSHA256(value string) bool {
	if len(value) != 64 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}
