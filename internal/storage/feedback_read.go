package storage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"unicode/utf8"
)

// FeedbackReadLimits bound the metadata and snapshot cost of source-free
// feedback reads. Limits are applied to file sizes before those files are
// allocated or decoded, and to collection counts before validation maps are
// allocated.
type FeedbackReadLimits struct {
	MaxMetadataBytes int64
	MaxSnapshotBytes int64
	MaxRevisions     int
	MaxThreads       int
	MaxEvents        int
}

var (
	ErrFeedbackReadLimit = errors.New("feedback read exceeds bounded-work limits")
	ErrFeedbackReadBusy  = errors.New("feedback is busy with a concurrent mutation")
)

// ReadFeedbackBounded reads the current artifact identity, retained revision
// index and feedback snapshot under one artifact lock. An empty ArtifactID
// selects the current identity; a nonempty one also asserts the expected
// identity.
func (r *Repository) ReadFeedbackBounded(ctx context.Context, ref FeedbackArtifact, limits FeedbackReadLimits) (*FeedbackView, error) {
	return r.readFeedbackBounded(ctx, ref, limits, false)
}

// TryReadFeedbackBounded applies the same snapshot validation without waiting
// behind a mutation. An original-context request can retry under contention.
func (r *Repository) TryReadFeedbackBounded(ctx context.Context, ref FeedbackArtifact, limits FeedbackReadLimits) (*FeedbackView, error) {
	return r.readFeedbackBounded(ctx, ref, limits, true)
}

func (r *Repository) readFeedbackBounded(ctx context.Context, ref FeedbackArtifact, limits FeedbackReadLimits, tryLock bool) (*FeedbackView, error) {
	if r.volume == nil {
		return nil, ErrRevisionStorageUnavailable
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validateRevisionSlugs(ref.Project, ref.Artifact); err != nil {
		return nil, err
	}
	if ref.ArtifactID != "" && !ValidRevisionID(ref.ArtifactID) {
		return nil, fmt.Errorf("%w: invalid artifact ID", ErrInvalidFeedback)
	}
	if limits.MaxMetadataBytes <= 0 || limits.MaxSnapshotBytes <= 0 || limits.MaxRevisions <= 0 || limits.MaxThreads <= 0 || limits.MaxEvents <= 0 {
		return nil, fmt.Errorf("%w: invalid feedback read limits", ErrInvalidFeedback)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var unlock func()
	if tryLock {
		var acquired bool
		unlock, acquired = r.tryLockArtifactRead(ref.Project, ref.Artifact)
		if !acquired {
			return nil, ErrFeedbackReadBusy
		}
	} else {
		unlock = r.lockArtifact(ref.Project, ref.Artifact, false)
	}
	defer unlock()

	readMetadata := func(path string) ([]byte, error) {
		return readBoundedRegularRevisionFile(ctx, path, limits.MaxMetadataBytes)
	}
	head, index, err := r.readRevisionIndexBounded(ctx, ref.Project, ref.Artifact, limits, readMetadata)
	if err != nil {
		return nil, err
	}
	if ref.ArtifactID != "" && head.ArtifactID != ref.ArtifactID {
		return nil, ErrFeedbackUnavailable
	}
	dir := filepath.Join(r.projectsDir, ref.Project, ref.Artifact)
	snapshot, err := readFeedbackSnapshotBounded(ctx, dir, head.ArtifactID, index.IDs, limits)
	if err != nil {
		return nil, err
	}
	return &FeedbackView{snapshot}, nil
}

func (r *Repository) readRevisionIndexBounded(ctx context.Context, project, artifact string, limits FeedbackReadLimits, read func(string) ([]byte, error)) (revisionHead, revisionIndex, error) {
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
	if err := ctx.Err(); err != nil {
		return revisionHead{}, revisionIndex{}, err
	}
	if head.IndexSHA256 != "" && sha256Hex(body) != head.IndexSHA256 {
		return revisionHead{}, revisionIndex{}, fmt.Errorf("%w: selected index digest does not match revision head", ErrCorrupt)
	}
	var index revisionIndex
	if err := json.Unmarshal(body, &index); err != nil {
		return revisionHead{}, revisionIndex{}, fmt.Errorf("%w: decode selected index: %v", ErrCorrupt, err)
	}
	if len(index.IDs) > limits.MaxRevisions {
		return revisionHead{}, revisionIndex{}, fmt.Errorf("%w: retained revision count exceeds %d", ErrFeedbackReadLimit, limits.MaxRevisions)
	}
	if err := validateRevisionIndexWithContext(ctx, head, index); err != nil {
		return revisionHead{}, revisionIndex{}, err
	}
	return head, index, nil
}

func readFeedbackSnapshotBounded(ctx context.Context, dir, artifactID string, revisions []string, limits FeedbackReadLimits) (*feedbackSnapshot, error) {
	data, err := readBoundedRegularRevisionFile(ctx, filepath.Join(dir, feedbackName), limits.MaxSnapshotBytes)
	if errors.Is(err, fs.ErrNotExist) {
		snapshot := emptyFeedback(artifactID)
		snapshot.setRetainedRevisions(revisions)
		return snapshot, nil
	}
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !utf8.Valid(data) {
		return nil, corruptFeedback("malformed snapshot Unicode")
	}
	validEscapes, err := validFeedbackUnicodeEscapesWithContext(ctx, data)
	if err != nil {
		return nil, err
	}
	if !validEscapes {
		return nil, corruptFeedback("malformed snapshot Unicode")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var snapshot feedbackSnapshot
	if err := decoder.Decode(&snapshot); err != nil {
		return nil, corruptFeedback("invalid snapshot JSON")
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, corruptFeedback("unexpected data after snapshot")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(snapshot.Threads) > limits.MaxThreads || len(snapshot.Events) > limits.MaxEvents || len(snapshot.Operations) > limits.MaxEvents {
		return nil, fmt.Errorf("%w: feedback thread or event count exceeds configured limits", ErrFeedbackReadLimit)
	}
	if err := snapshot.validateWithContext(ctx, artifactID, revisions); err != nil {
		return nil, err
	}
	return &snapshot, nil
}

func readBoundedRegularRevisionFile(ctx context.Context, path string, maxBytes int64) ([]byte, error) {
	info, err := inspectRegularRevisionFile(path)
	if err != nil {
		return nil, err
	}
	if maxBytes <= 0 || info.Size() > maxBytes {
		return nil, ErrFeedbackReadLimit
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !opened.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s is not a regular file", ErrCorrupt, filepath.Base(path))
	}
	if opened.Size() > maxBytes {
		return nil, ErrFeedbackReadLimit
	}
	capacity := 0
	if opened.Size() < int64(32<<10) {
		capacity = int(opened.Size())
	} else {
		capacity = 32 << 10
	}
	data := make([]byte, 0, capacity)
	buffer := make([]byte, 32<<10)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		count, readErr := file.Read(buffer)
		if count > 0 {
			if int64(len(data))+int64(count) > maxBytes {
				return nil, ErrFeedbackReadLimit
			}
			data = append(data, buffer[:count]...)
		}
		if errors.Is(readErr, io.EOF) {
			return data, nil
		}
		if readErr != nil {
			return nil, readErr
		}
	}
}
