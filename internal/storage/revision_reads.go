package storage

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// GetLatestIdentity reads only the authoritative head under the artifact lock.
func (r *Repository) GetLatestIdentity(project, artifact string) (LatestIdentity, error) {
	if r.volume == nil {
		return LatestIdentity{}, ErrRevisionStorageUnavailable
	}
	if err := validateRevisionSlugs(project, artifact); err != nil {
		return LatestIdentity{}, err
	}
	unlock := r.lockArtifact(project, artifact, false)
	defer unlock()
	head, err := r.readRevisionHead(project, artifact)
	return LatestIdentity{ArtifactID: head.ArtifactID, LatestRevisionID: head.Latest}, err
}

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

// GetLatestRevisionPublicRoot returns the exact immutable revision selected by
// one committed head read together with its public root bytes.
func (r *Repository) GetLatestRevisionPublicRoot(project, artifact string) (Revision, []byte, error) {
	if r.volume == nil {
		metadata, body, err := r.GetPublicRoot(project, artifact)
		return Revision{Metadata: metadata}, body, err
	}
	if err := validateRevisionSlugs(project, artifact); err != nil {
		return Revision{}, nil, err
	}
	unlock := r.lockArtifact(project, artifact, false)
	defer unlock()
	head, err := r.readRevisionHead(project, artifact)
	if err != nil {
		return Revision{}, nil, err
	}
	record, err := r.readRevisionRecord(project, artifact, head.Latest)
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
	_, contents, err := r.ReadRevisionSiteFile(project, artifact, revisionID, sitePath)
	return contents, err
}

// ReadRevisionSiteFile returns the verified file and its owning revision.
func (r *Repository) ReadRevisionSiteFile(project, artifact, revisionID, sitePath string) (Revision, []byte, error) {
	if err := ValidateSitePath(sitePath); err != nil {
		return Revision{}, nil, err
	}
	unlock, err := r.lockPinnedRevision(project, artifact, revisionID)
	if err != nil {
		return Revision{}, nil, err
	}
	defer unlock()
	record, err := r.readRevisionRecord(project, artifact, revisionID)
	if err != nil {
		return Revision{}, nil, err
	}
	if record.Format != FormatZIP {
		return Revision{}, nil, fmt.Errorf("%w: revision is not a ZIP site", ErrNotFound)
	}
	contents, err := r.readSiteFileLocked(project, artifact, record, sitePath)
	return *record.revision, contents, err
}

func (r *Repository) lockPinnedRevision(project, artifact, revisionID string) (func(), error) {
	if r.volume == nil {
		return nil, ErrRevisionStorageUnavailable
	}
	if err := validateRevisionSlugs(project, artifact); err != nil {
		return nil, err
	}
	if !ValidRevisionID(revisionID) {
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
	return r.readRevisionRecordWith(project, artifact, revisionID, readRegularRevisionFile)
}

func (r *Repository) readRevisionRecordWith(project, artifact, revisionID string, read func(string) ([]byte, error)) (metadataRecord, error) {
	head, index, err := r.readRevisionIndexWith(project, artifact, read)
	if err != nil {
		return metadataRecord{}, err
	}
	if revisionID == "" {
		revisionID = head.Latest
	} else if !slices.Contains(index.IDs, revisionID) {
		return metadataRecord{}, fmt.Errorf("%w: revision %q", ErrNotFound, revisionID)
	}
	return r.readRevisionManifestWith(project, artifact, head, revisionID, read)
}

func (r *Repository) readRevisionHead(project, artifact string) (revisionHead, error) {
	return r.readRevisionHeadWith(project, artifact, readRegularRevisionFile)
}

func (r *Repository) readRevisionHeadWith(project, artifact string, read func(string) ([]byte, error)) (revisionHead, error) {
	if r.closed {
		return revisionHead{}, ErrClosed
	}
	projectDir := filepath.Join(r.projectsDir, project)
	artifactDir := filepath.Join(projectDir, artifact)
	for _, dir := range []string{projectDir, artifactDir} {
		if err := inspectRevisionDirectory(dir); err != nil {
			return revisionHead{}, err
		}
	}
	var storedHead struct {
		revisionHead
		IndexDigest json.RawMessage `json:"index_sha256"`
	}
	if err := readRevisionJSONWith(filepath.Join(artifactDir, revisionHeadName), &storedHead, read); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			err = fmt.Errorf("%w: %s/%s", ErrNotFound, project, artifact)
		}
		return revisionHead{}, err
	}
	head := storedHead.revisionHead
	if !ValidRevisionID(head.ArtifactID) || !ValidRevisionID(head.Latest) {
		return revisionHead{}, fmt.Errorf("%w: invalid revision head", ErrCorrupt)
	}
	// Only an absent digest denotes a P02 head. A present field must be valid.
	if storedHead.IndexDigest != nil {
		if err := json.Unmarshal(storedHead.IndexDigest, &head.IndexSHA256); err != nil || !validSHA256(head.IndexSHA256) {
			return revisionHead{}, fmt.Errorf("%w: invalid selected index digest in revision head", ErrCorrupt)
		}
	}
	return head, nil
}

func (r *Repository) readRevisionIndex(project, artifact string) (revisionHead, revisionIndex, error) {
	return r.readRevisionIndexWith(project, artifact, readRegularRevisionFile)
}

func (r *Repository) readRevisionIndexWith(project, artifact string, read func(string) ([]byte, error)) (revisionHead, revisionIndex, error) {
	head, err := r.readRevisionHeadWith(project, artifact, read)
	if err != nil {
		return revisionHead{}, revisionIndex{}, err
	}
	indexDir := filepath.Join(r.projectsDir, project, artifact, revisionIndexesDir)
	if err := requireRevisionDirectory(indexDir); err != nil {
		return revisionHead{}, revisionIndex{}, err
	}
	body, err := read(filepath.Join(indexDir, head.Latest+".json"))
	if err != nil {
		return revisionHead{}, revisionIndex{}, requireRevisionPath(err)
	}
	if head.IndexSHA256 != "" && sha256Hex(body) != head.IndexSHA256 {
		return revisionHead{}, revisionIndex{}, fmt.Errorf("%w: selected index digest does not match revision head", ErrCorrupt)
	}
	var index revisionIndex
	if err := json.Unmarshal(body, &index); err != nil {
		return revisionHead{}, revisionIndex{}, fmt.Errorf("%w: decode selected index: %v", ErrCorrupt, err)
	}
	if err := validateRevisionIndex(head, index); err != nil {
		return revisionHead{}, revisionIndex{}, err
	}
	return head, index, nil
}

func validateRevisionIndex(head revisionHead, index revisionIndex) error {
	return validateRevisionIndexWithContext(context.Background(), head, index)
}

func validateRevisionIndexWithContext(ctx context.Context, head revisionHead, index revisionIndex) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if index.ArtifactID != head.ArtifactID || len(index.IDs) == 0 || index.IDs[len(index.IDs)-1] != head.Latest {
		return fmt.Errorf("%w: index does not match revision head", ErrCorrupt)
	}
	seen := make(map[string]struct{}, len(index.IDs))
	for i, id := range index.IDs {
		if i&255 == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		if !ValidRevisionID(id) {
			return fmt.Errorf("%w: invalid revision ID in index", ErrCorrupt)
		}
		if _, exists := seen[id]; exists {
			return fmt.Errorf("%w: duplicate revision ID in index", ErrCorrupt)
		}
		seen[id] = struct{}{}
	}
	return nil
}

// ValidRevisionID reports whether id has the canonical revision ID syntax.
func ValidRevisionID(id string) bool {
	return validPayloadID(id) && id == strings.ToLower(id)
}

// readRevisionManifest is called only after the caller has established membership.
func (r *Repository) readRevisionManifest(project, artifact string, head revisionHead, id string) (metadataRecord, error) {
	return r.readRevisionManifestWith(project, artifact, head, id, readRegularRevisionFile)
}

func (r *Repository) readRevisionManifestWith(project, artifact string, head revisionHead, id string, read func(string) ([]byte, error)) (metadataRecord, error) {
	dir := r.payloadDir(project, artifact, id)
	for _, path := range []string{filepath.Dir(dir), dir} {
		if err := requireRevisionDirectory(path); err != nil {
			return metadataRecord{}, err
		}
	}
	var revision Revision
	if err := readRevisionJSONWith(filepath.Join(dir, revisionManifestName), &revision, read); err != nil {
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

func revisionSiteFilePath(siteDir, sitePath string) (string, error) {
	for _, part := range strings.Split(sitePath, "/") {
		if err := requireRevisionDirectory(siteDir); err != nil {
			return "", err
		}
		siteDir = filepath.Join(siteDir, part)
	}
	return siteDir, nil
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
	return readRevisionJSONWith(path, value, readRegularRevisionFile)
}

func readRevisionJSONWith(path string, value any, read func(string) ([]byte, error)) error {
	body, err := read(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, value); err != nil {
		return fmt.Errorf("%w: decode %s: %v", ErrCorrupt, filepath.Base(path), err)
	}
	return nil
}

func readRegularRevisionFile(path string) ([]byte, error) {
	if _, err := inspectRegularRevisionFile(path); err != nil {
		return nil, err
	}
	return os.ReadFile(path)
}

func inspectRegularRevisionFile(path string) (fs.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s is not a regular file", ErrCorrupt, filepath.Base(path))
	}
	return info, nil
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
