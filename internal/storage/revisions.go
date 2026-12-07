package storage

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

const (
	revisionHeadName     = "head.json"
	revisionStagePrefix  = ".head-"
	revisionManifestName = "revision.json"
	revisionsDirectory   = "revisions"
	revisionIndexesDir   = "indexes"
)

const (
	failBeforeRevisionStage    = "before-revision-stage"
	failRevisionSourceWrite    = "revision-source-write"
	failAfterRevisionStage     = "after-revision-stage"
	failBeforeRevisionIndex    = "before-revision-index"
	failRevisionIndexWrite     = "revision-index-write"
	failAfterRevisionIndex     = "after-revision-index"
	failRevisionHeadWrite      = "revision-head-write"
	failEarlyRevisionStageSync = "early-revision-stage-sync"
	failBeforeRevisionHead     = "before-revision-head"
	failRevisionHeadRename     = "revision-head-rename"
	failRevisionHeadSync       = "revision-head-sync"
)

var (
	ErrVolumeInUse                = errors.New("v2 volume already has a writer")
	ErrClosed                     = errors.New("repository is closed")
	ErrRevisionStorageUnavailable = errors.New("repository does not use v2 revision storage")
)

// Revision describes a committed publication. Files are keyed by normalized ZIP site path.
type Revision struct {
	Metadata
	ArtifactID   string                  `json:"artifact_id"`
	RevisionID   string                  `json:"revision_id"`
	SourceSHA256 string                  `json:"source_sha256"`
	Files        map[string]RevisionFile `json:"files,omitempty"`
}

type RevisionFile struct {
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// UncertainPublicationError identifies the candidate when head replacement or
// its durability could not be confirmed. OperationID is the proposed revision ID.
type UncertainPublicationError struct {
	Project, Artifact string
	OperationID       string
	Err               error
}

func (e *UncertainPublicationError) Error() string {
	return fmt.Sprintf("publication %s/%s operation %s has an uncertain outcome: %v", e.Project, e.Artifact, e.OperationID, e.Err)
}

func (e *UncertainPublicationError) Unwrap() error { return e.Err }

// The publication ID also names the index generation created by that publication.
type revisionHead struct {
	ArtifactID  string `json:"artifact_id"`
	Latest      string `json:"latest_revision_id"`
	IndexSHA256 string `json:"index_sha256"`
}

type revisionIndex struct {
	ArtifactID string   `json:"artifact_id"`
	IDs        []string `json:"revision_ids"`
}

// OpenV2 prepares v2 storage under an existing local volume directory. The
// service uses Open until migration qualifies this storage.
func OpenV2(dataDir string) (*Repository, error) {
	return openV2(dataDir, nil)
}

func openV2(dataDir string, failpoint func(string) error) (*Repository, error) {
	if dataDir == "" {
		return nil, errors.New("data directory must not be empty")
	}
	root := filepath.Join(dataDir, "v2")
	if err := makeRevisionDirectory(root); err != nil {
		return nil, fmt.Errorf("prepare v2 namespace: %w", err)
	}
	volume, err := os.Open(root)
	if err != nil {
		return nil, fmt.Errorf("open v2 namespace: %w", err)
	}
	if err := lockRevisionVolume(volume); err != nil {
		_ = volume.Close()
		return nil, fmt.Errorf("lock v2 namespace: %w", err)
	}

	r := &Repository{
		projectsDir: filepath.Join(root, "projects"),
		locks:       make(map[string]*artifactLock),
		failpoint:   failpoint,
		volume:      volume,
	}
	if err := r.openRevisionCatalog(dataDir); err != nil {
		_ = r.Close()
		return nil, fmt.Errorf("open v2 catalog: %w", err)
	}
	return r, nil
}

func (r *Repository) openRevisionCatalog(dataDir string) error {
	if err := makeRevisionDirectory(r.projectsDir); err != nil {
		return err
	}
	// The catalog and its parent must be durable before a publication can succeed.
	if err := syncDirectory(r.volume.Name()); err != nil {
		return err
	}
	if err := syncDirectory(dataDir); err != nil {
		return err
	}
	return r.recoverRevisions()
}

// Close waits for in-flight storage calls and releases v2 volume ownership.
func (r *Repository) Close() error {
	r.catalogMu.Lock()
	defer r.catalogMu.Unlock()
	if r.volume == nil || r.closed {
		return nil
	}
	r.closed = true
	return r.volume.Close()
}

// CreateRevision publishes a new artifact and returns the identity committed by this call.
func (r *Repository) CreateRevision(input NewArtifact) (Revision, error) {
	return r.publishRevision(input, false)
}

// ReplaceRevision appends a publication to an existing artifact.
func (r *Repository) ReplaceRevision(input NewArtifact) (Revision, error) {
	return r.publishRevision(input, true)
}

func (r *Repository) publishRevision(input NewArtifact, replace bool) (Revision, error) {
	if r.volume == nil {
		return Revision{}, ErrRevisionStorageUnavailable
	}
	if err := validateRevisionSlugs(input.Project, input.Artifact); err != nil {
		return Revision{}, err
	}
	if err := validateNewArtifact(input); err != nil {
		return Revision{}, err
	}
	unlock := r.lockArtifact(input.Project, input.Artifact, true)
	defer unlock()

	projectDir := filepath.Join(r.projectsDir, input.Project)
	artifactDir := filepath.Join(projectDir, input.Artifact)
	head, index, err := r.readRevisionIndex(input.Project, input.Artifact)
	if replace && err != nil {
		return Revision{}, err
	}
	if !replace {
		switch {
		case err == nil:
			return Revision{}, ErrConflict
		case !errors.Is(err, ErrNotFound):
			return Revision{}, err
		default:
			head.ArtifactID, err = newPayloadID()
			if err != nil {
				return Revision{}, err
			}
			index.ArtifactID = head.ArtifactID
		}
	}

	metadata := Metadata{Project: input.Project, Artifact: input.Artifact, PublicURL: publicURL(input.Project, input.Artifact)}
	now := time.Now().UTC()
	if replace {
		current, err := r.readRevisionManifest(input.Project, input.Artifact, head, head.Latest)
		if err != nil {
			return Revision{}, err
		}
		metadata = current.Metadata
		if !now.After(metadata.ModifiedAt) {
			now = metadata.ModifiedAt.Add(time.Nanosecond)
		}
	} else {
		metadata.CreatedAt = now
	}
	metadata.ModifiedAt = now
	metadata.Format = input.Format
	metadata.Size = int64(len(input.Source))
	metadata.EntryPoint = input.EntryPoint

	id, err := newPayloadID()
	if err != nil {
		return Revision{}, err
	}
	revision := Revision{
		Metadata: metadata, ArtifactID: head.ArtifactID, RevisionID: id, SourceSHA256: sha256Hex(input.Source),
	}
	if input.Format == FormatZIP {
		revision.Files = make(map[string]RevisionFile, len(input.SiteFiles))
		for path, contents := range input.SiteFiles {
			revision.Files[path] = RevisionFile{Size: int64(len(contents)), SHA256: sha256Hex(contents)}
		}
	}
	head.Latest = id
	index.IDs = append(index.IDs, id)
	if err := r.commitRevision(projectDir, artifactDir, head, index, revision, input); err != nil {
		return Revision{}, err
	}
	return revision, nil
}

func (r *Repository) commitRevision(projectDir, artifactDir string, head revisionHead, index revisionIndex, revision Revision, input NewArtifact) error {
	indexBody, err := json.Marshal(index)
	if err != nil {
		return fmt.Errorf("encode revision index: %w", err)
	}
	earlyStage := head.IndexSHA256 == ""
	head.IndexSHA256 = sha256Hex(indexBody)

	revisionsDir := filepath.Join(artifactDir, revisionsDirectory)
	indexesDir := filepath.Join(artifactDir, revisionIndexesDir)
	for _, dir := range []string{projectDir, artifactDir, revisionsDir, indexesDir} {
		if err := makeRevisionDirectory(dir); err != nil {
			return fmt.Errorf("prepare publication directory: %w", err)
		}
	}
	id := revision.RevisionID
	revisionDir := filepath.Join(revisionsDir, id)
	indexPath := filepath.Join(indexesDir, id+".json")
	headTemp := filepath.Join(artifactDir, revisionStagePrefix+id)
	for _, path := range []string{indexPath, headTemp} {
		if _, err := os.Lstat(path); err == nil {
			return fmt.Errorf("publication path already exists: %w", fs.ErrExist)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if err := r.injectFailure(failBeforeRevisionStage); err != nil {
		return err
	}
	if earlyStage {
		// A missing or unbound prior head cannot establish that a candidate
		// is uncommitted. Make the staging evidence durable before any payload.
		if err := r.stageRevisionHead(headTemp, head); err != nil {
			return err
		}
		if err := r.syncRevisionDirectory(artifactDir, failEarlyRevisionStageSync); err != nil {
			return fmt.Errorf("sync early publication stage: %w", err)
		}
	}
	if err := os.Mkdir(revisionDir, 0o750); err != nil {
		return fmt.Errorf("stage revision directory: %w", err)
	}
	headRenameAttempted := false
	defer func() {
		// Once the head rename is attempted, only reconciliation may decide what is unreachable.
		if !headRenameAttempted {
			// Recovery needs an early stage until candidate
			// removal is durable. Startup removes it after cleanup.
			if !earlyStage {
				_ = os.Remove(headTemp)
			}
			_ = os.Remove(indexPath)
			_ = os.RemoveAll(revisionDir)
		}
	}()
	if err := r.injectFailure(failRevisionSourceWrite); err != nil {
		return fmt.Errorf("stage revision source: %w", err)
	}
	if err := writeSyncedFile(filepath.Join(revisionDir, "source"), input.Source, 0o640); err != nil {
		return fmt.Errorf("stage revision source: %w", err)
	}
	if input.Format == FormatZIP {
		if err := writeSiteFiles(filepath.Join(revisionDir, "site"), input.SiteFiles); err != nil {
			return fmt.Errorf("stage revision site: %w", err)
		}
	}
	if err := writeRevisionJSON(filepath.Join(revisionDir, revisionManifestName), revision); err != nil {
		return fmt.Errorf("stage revision manifest: %w", err)
	}
	if err := syncDirectory(revisionDir); err != nil {
		return fmt.Errorf("sync revision directory: %w", err)
	}
	if err := r.injectFailure(failAfterRevisionStage); err != nil {
		return err
	}

	if err := r.injectFailure(failBeforeRevisionIndex); err != nil {
		return err
	}
	if err := r.injectFailure(failRevisionIndexWrite); err != nil {
		return fmt.Errorf("stage revision index: %w", err)
	}
	if err := writeSyncedFile(indexPath, indexBody, 0o640); err != nil {
		return fmt.Errorf("stage revision index: %w", err)
	}
	for _, dir := range []string{revisionsDir, indexesDir, artifactDir, projectDir, r.projectsDir} {
		if err := syncDirectory(dir); err != nil {
			return fmt.Errorf("sync publication directory %q: %w", filepath.Base(dir), err)
		}
	}
	if err := r.injectFailure(failAfterRevisionIndex); err != nil {
		return err
	}
	if !earlyStage {
		if err := r.stageRevisionHead(headTemp, head); err != nil {
			return err
		}
	}
	if err := r.injectFailure(failBeforeRevisionHead); err != nil {
		return err
	}

	headRenameAttempted = true
	err = r.injectFailure(failRevisionHeadRename)
	if err == nil {
		err = os.Rename(headTemp, filepath.Join(artifactDir, revisionHeadName))
	}
	if err != nil {
		return &UncertainPublicationError{
			Project: input.Project, Artifact: input.Artifact, OperationID: id, Err: fmt.Errorf("replace revision head: %w", err),
		}
	}
	err = r.syncRevisionDirectory(artifactDir, failRevisionHeadSync)
	if err != nil {
		return &UncertainPublicationError{
			Project: input.Project, Artifact: input.Artifact, OperationID: id, Err: fmt.Errorf("sync revision head: %w", err),
		}
	}
	return nil
}

func (r *Repository) stageRevisionHead(path string, head revisionHead) error {
	err := r.injectFailure(failRevisionHeadWrite)
	if err == nil {
		err = writeRevisionJSON(path, head)
	}
	if err != nil {
		return fmt.Errorf("stage revision head: %w", err)
	}
	return nil
}

func (r *Repository) syncRevisionDirectory(path, failpoint string) error {
	if err := r.injectFailure(failpoint); err != nil {
		return err
	}
	return syncDirectory(path)
}

func writeRevisionJSON(path string, value any) error {
	body, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return writeSyncedFile(path, body, 0o640)
}

func sha256Hex(body []byte) string {
	digest := sha256.Sum256(body)
	return hex.EncodeToString(digest[:])
}

func makeRevisionDirectory(path string) error {
	if err := os.Mkdir(path, 0o750); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return requireRevisionDirectory(path)
}
