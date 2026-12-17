package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"aidrop/internal/htmlprojection"
)

const (
	htmlWorkTimeout      = 750 * time.Millisecond
	maxHTMLWork          = 4
	maxHTMLHeadBytes     = 4 << 10
	maxHTMLIndexBytes    = 1 << 20
	maxHTMLManifestBytes = 2 << 20
	maxHTMLManifestFiles = 1000
	maxHTMLListFiles     = 50
	maxHTMLListPathBytes = 8 << 10
	maxHTMLExcerptBytes  = 2 << 10
)

var (
	ErrHTMLBusy          = errors.New("retained HTML work is busy; retry")
	ErrHTMLMetadataLimit = errors.New("retained HTML metadata exceeds projection limits")
	ErrHTMLUnavailable   = errors.New("retained HTML source unavailable")
	ErrHTMLRange         = errors.New("invalid retained HTML source range")
	htmlWorkSlots        = make(chan struct{}, maxHTMLWork)
)

// RetainedRevision identifies a committed artifact and revision independently of latest.
type RetainedRevision struct {
	Project, Artifact      string
	ArtifactID, RevisionID string
}

// HTMLRevision is the retained identity used by the HTML projection adapter.
type HTMLRevision = RetainedRevision

type HTMLFile struct {
	htmlprojection.File
	Size int64 `json:"size"`
}

type HTMLFilePage struct {
	Files []HTMLFile `json:"files"`
	After *string    `json:"after,omitempty"`
}

// ListHTMLFiles discovers eligible extensions in path order without reading any
// source. Individual files can still fail projection when explicitly chosen.
func (r *Repository) ListHTMLFiles(ctx context.Context, ref HTMLRevision, after *string) (HTMLFilePage, error) {
	if after != nil && !validHTMLPath(*after) {
		return HTMLFilePage{}, ErrInvalidSitePath
	}
	work, err := r.openHTMLRevision(ctx, ref)
	if err != nil {
		return HTMLFilePage{}, err
	}
	defer work.close()
	paths := work.paths()
	if after != nil {
		at, exists := slices.BinarySearch(paths, *after)
		if !exists {
			return HTMLFilePage{}, ErrInvalidSitePath
		}
		paths = paths[at+1:]
	}

	page := HTMLFilePage{Files: []HTMLFile{}}
	pathBytes := 0
	for _, path := range paths {
		if len(page.Files) == maxHTMLListFiles || pathBytes+len(path) > maxHTMLListPathBytes {
			lastPath := page.Files[len(page.Files)-1].Path
			page.After = &lastPath
			break
		}
		info, err := work.file(path)
		if err != nil {
			return HTMLFilePage{}, err
		}
		page.Files = append(page.Files, info)
		pathBytes += len(path)
	}
	return page, work.ctx.Err()
}

func (r *Repository) LoadHTMLProjection(ctx context.Context, ref HTMLRevision, path string) (htmlprojection.Projection, error) {
	if !validHTMLPath(path) {
		return htmlprojection.Projection{}, ErrInvalidSitePath
	}
	work, err := r.openHTMLRevision(ctx, ref)
	if err != nil {
		return htmlprojection.Projection{}, err
	}
	defer work.close()
	index, err := work.build(path)
	if err != nil {
		return htmlprojection.Projection{}, err
	}
	return index.Projection(), work.ctx.Err()
}

// ValidateHTMLSelection rebuilds and checks a stored selection under its own
// bounded artifact read lock. A concurrent artifact or feedback write can make
// the nonblocking lock unavailable, reported as ErrHTMLBusy.
func (r *Repository) ValidateHTMLSelection(ctx context.Context, ref HTMLRevision, selection htmlprojection.Selection) (htmlprojection.VerifiedSelection, error) {
	work, err := r.openHTMLRevision(ctx, ref)
	if err != nil {
		return htmlprojection.VerifiedSelection{}, err
	}
	defer work.close()
	return r.validateHTMLSelectionWork(work, selection)
}

// validateFeedbackHTMLSelectionLocked validates a stored selection while the
// feedback writer already holds the artifact's exclusive lock. It reuses the
// immutable revision record loaded by that transaction instead of attempting
// to acquire a nested read lock.
func (r *Repository) validateFeedbackHTMLSelectionLocked(ctx context.Context, ref HTMLRevision, record metadataRecord, selection htmlprojection.Selection) (htmlprojection.VerifiedSelection, error) {
	if record.ArtifactID != ref.ArtifactID || record.RevisionID != ref.RevisionID ||
		(record.Format != FormatHTML && record.Format != FormatZIP) {
		return htmlprojection.VerifiedSelection{}, htmlprojection.ErrSelection
	}
	select {
	case htmlWorkSlots <- struct{}{}:
	default:
		return htmlprojection.VerifiedSelection{}, ErrHTMLBusy
	}
	bounded, cancel := context.WithTimeout(ctx, htmlWorkTimeout)
	work := &htmlRevisionWork{
		ctx: bounded,
		close: func() {
			cancel()
			<-htmlWorkSlots
		},
		dir: r.payloadDir(ref.Project, ref.Artifact, ref.RevisionID),
	}
	defer work.close()
	boundedRecord, err := r.readRevisionRecordWith(ref.Project, ref.Artifact, ref.RevisionID, htmlProjectionMetadataReader(bounded))
	if err != nil {
		return htmlprojection.VerifiedSelection{}, err
	}
	if len(boundedRecord.revision.Files) > maxHTMLManifestFiles {
		return htmlprojection.VerifiedSelection{}, ErrHTMLMetadataLimit
	}
	if boundedRecord.ArtifactID != record.ArtifactID || boundedRecord.RevisionID != record.RevisionID ||
		boundedRecord.Metadata != record.Metadata || boundedRecord.PayloadID != record.PayloadID {
		return htmlprojection.VerifiedSelection{}, ErrCorrupt
	}
	work.record = boundedRecord
	return r.validateHTMLSelectionWork(work, selection)
}

func (r *Repository) validateHTMLSelectionWork(work *htmlRevisionWork, selection htmlprojection.Selection) (htmlprojection.VerifiedSelection, error) {
	if !validHTMLPath(selection.Path) || selection.ArtifactID != work.record.ArtifactID || selection.RevisionID != work.record.RevisionID ||
		!validSHA256(selection.SHA256) || selection.Version != htmlprojection.Version || selection.Units != htmlprojection.Units ||
		selection.Start < 0 || selection.End <= selection.Start || !htmlprojection.ValidQuote(selection.Quote) {
		return htmlprojection.VerifiedSelection{}, htmlprojection.ErrSelection
	}
	info, err := work.file(selection.Path)
	if err != nil {
		return htmlprojection.VerifiedSelection{}, err
	}
	if info.File != selection.File {
		return htmlprojection.VerifiedSelection{}, htmlprojection.ErrSelection
	}
	index, err := work.build(selection.Path)
	if err != nil {
		return htmlprojection.VerifiedSelection{}, err
	}
	result, err := index.Validate(selection)
	if err != nil {
		return htmlprojection.VerifiedSelection{}, err
	}
	return result, work.ctx.Err()
}

// HTMLSourceExcerpt carries raw bytes and the digest expected by the immutable
// manifest. A range read does not rehash the full source.
type HTMLSourceExcerpt struct {
	File      htmlprojection.File `json:"file"`
	StartByte int64               `json:"start_byte"`
	Bytes     []byte              `json:"bytes"`
	NextByte  *int64              `json:"next_byte,omitempty"`
}

// ReadHTMLSource reads a bounded byte range, which can include partial UTF-8
// sequences. It resolves membership through this adapter's metadata caps, which
// are separate from the existing pinned original-source read path. Callers must
// decode or display the result as untrusted raw data.
func (r *Repository) ReadHTMLSource(ctx context.Context, ref HTMLRevision, path, digest string, start int64, limit int) (HTMLSourceExcerpt, error) {
	if !validHTMLPath(path) || !validSHA256(digest) || start < 0 || limit < 1 || limit > maxHTMLExcerptBytes {
		return HTMLSourceExcerpt{}, ErrHTMLRange
	}
	work, err := r.openHTMLRevision(ctx, ref)
	if err != nil {
		return HTMLSourceExcerpt{}, err
	}
	defer work.close()
	info, err := work.file(path)
	if err != nil {
		return HTMLSourceExcerpt{}, err
	}
	if info.SHA256 != digest || start > info.Size {
		return HTMLSourceExcerpt{}, ErrHTMLRange
	}
	length := min(int64(limit), info.Size-start)
	body, err := work.read(info, start, int(length))
	if err != nil {
		return HTMLSourceExcerpt{}, err
	}
	result := HTMLSourceExcerpt{File: info.File, StartByte: start, Bytes: body}
	end := start + length
	if end < info.Size {
		result.NextByte = &end
	}
	return result, work.ctx.Err()
}

type htmlRevisionWork struct {
	ctx    context.Context
	close  func()
	record metadataRecord
	dir    string
}

func (r *Repository) openHTMLRevision(ctx context.Context, ref HTMLRevision) (*htmlRevisionWork, error) {
	work, err := r.openRetainedTextRevision(ctx, ref)
	if err != nil {
		return nil, err
	}
	if work.record.Format != FormatHTML && work.record.Format != FormatZIP {
		work.close()
		return nil, htmlprojection.ErrUnsupported
	}
	return work, nil
}

func (r *Repository) openRetainedTextRevision(ctx context.Context, ref HTMLRevision) (*htmlRevisionWork, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if r.volume == nil {
		return nil, ErrRevisionStorageUnavailable
	}
	if err := validateRevisionSlugs(ref.Project, ref.Artifact); err != nil {
		return nil, err
	}
	if !ValidRevisionID(ref.ArtifactID) || !ValidRevisionID(ref.RevisionID) {
		return nil, ErrNotFound
	}
	select {
	case htmlWorkSlots <- struct{}{}:
	default:
		return nil, ErrHTMLBusy
	}
	unlock, ok := r.tryLockArtifactRead(ref.Project, ref.Artifact)
	if !ok {
		<-htmlWorkSlots
		return nil, ErrHTMLBusy
	}
	ctx, cancel := context.WithTimeout(ctx, htmlWorkTimeout)
	closeWork := func() {
		cancel()
		unlock()
		<-htmlWorkSlots
	}
	record, err := r.readRevisionRecordWith(ref.Project, ref.Artifact, ref.RevisionID, func(path string) ([]byte, error) {
		limit := int64(maxHTMLIndexBytes)
		switch filepath.Base(path) {
		case revisionHeadName:
			limit = maxHTMLHeadBytes
		case revisionManifestName:
			limit = maxHTMLManifestBytes
		}
		return readHTMLMetadata(ctx, path, limit)
	})
	if err == nil {
		switch {
		case record.ArtifactID != ref.ArtifactID:
			err = ErrNotFound
		case len(record.revision.Files) > maxHTMLManifestFiles:
			err = htmlprojection.ErrLimit
		default:
			err = ctx.Err()
		}
	}
	if err != nil {
		closeWork()
		return nil, err
	}
	return &htmlRevisionWork{
		ctx: ctx, close: closeWork, record: record,
		dir: r.payloadDir(ref.Project, ref.Artifact, ref.RevisionID),
	}, nil
}

func htmlExtension(path string) bool {
	ext := filepath.Ext(path)
	return strings.EqualFold(ext, ".html") || strings.EqualFold(ext, ".htm")
}

func validHTMLPath(path string) bool {
	const maxSitePathBytes = 16*255 + 15
	return path == "" || len(path) <= maxSitePathBytes && htmlExtension(path) && ValidateSitePath(path) == nil
}

func (w *htmlRevisionWork) paths() []string {
	if w.record.Format == FormatHTML {
		return []string{""}
	}
	paths := make([]string, 0, len(w.record.revision.Files))
	for path := range w.record.revision.Files {
		if htmlExtension(path) {
			paths = append(paths, path)
		}
	}
	slices.Sort(paths)
	return paths
}

func (w *htmlRevisionWork) file(path string) (HTMLFile, error) {
	var file RevisionFile
	if w.record.Format == FormatHTML && path == "" {
		file = RevisionFile{Size: w.record.Size, SHA256: w.record.SourceSHA256}
	} else if entry, ok := w.record.revision.Files[path]; ok && htmlExtension(path) {
		file = entry
	} else {
		return HTMLFile{}, ErrNotFound
	}
	return HTMLFile{
		File: htmlprojection.File{ArtifactID: w.record.ArtifactID, RevisionID: w.record.RevisionID, Path: path, SHA256: file.SHA256},
		Size: file.Size,
	}, nil
}

func (w *htmlRevisionWork) build(path string) (*htmlprojection.Index, error) {
	info, err := w.file(path)
	if err != nil {
		return nil, err
	}
	if info.Size > htmlprojection.MaxFileBytes {
		return nil, htmlprojection.ErrLimit
	}
	source, err := w.read(info, 0, int(info.Size))
	if err != nil {
		return nil, err
	}
	return htmlprojection.Build(w.ctx, info.File, source)
}

func (w *htmlRevisionWork) read(info HTMLFile, start int64, length int) ([]byte, error) {
	if err := w.ctx.Err(); err != nil {
		return nil, err
	}
	path := filepath.Join(w.dir, "source")
	if info.Path != "" {
		var err error
		path, err = revisionSiteFilePath(filepath.Join(w.dir, "site"), info.Path)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrHTMLUnavailable, err)
		}
	}
	stat, err := inspectRegularRevisionFile(path)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrHTMLUnavailable, err)
	}
	if stat.Size() != info.Size {
		return nil, fmt.Errorf("%w: retained file size mismatch", ErrHTMLUnavailable)
	}
	body, err := readHTMLFileRange(w.ctx, path, stat, start, length)
	if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		return nil, fmt.Errorf("%w: %w", ErrHTMLUnavailable, err)
	}
	return body, err
}

func readHTMLMetadata(ctx context.Context, path string, limit int64) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	stat, err := inspectRegularRevisionFile(path)
	if err != nil {
		return nil, err
	}
	if stat.Size() > limit {
		return nil, htmlprojection.ErrLimit
	}
	return readHTMLFileRange(ctx, path, stat, 0, int(stat.Size()))
}

func htmlProjectionMetadataReader(ctx context.Context) func(string) ([]byte, error) {
	return func(path string) ([]byte, error) {
		limit := int64(maxHTMLIndexBytes)
		switch filepath.Base(path) {
		case revisionHeadName:
			limit = maxHTMLHeadBytes
		case revisionManifestName:
			limit = maxHTMLManifestBytes
		}
		body, err := readHTMLMetadata(ctx, path, limit)
		if errors.Is(err, htmlprojection.ErrLimit) {
			return nil, ErrHTMLMetadataLimit
		}
		return body, err
	}
}

// readFeedbackProjectionIndexLocked applies the adapter's head and index caps
// before the feedback writer allocates or decodes either metadata file.
func (r *Repository) readFeedbackProjectionIndexLocked(project, artifact string) (revisionHead, revisionIndex, error) {
	ctx, cancel := context.WithTimeout(context.Background(), htmlWorkTimeout)
	defer cancel()
	head, index, err := r.readRevisionIndexWith(project, artifact, htmlProjectionMetadataReader(ctx))
	if errors.Is(err, context.DeadlineExceeded) {
		return revisionHead{}, revisionIndex{}, ErrHTMLBusy
	}
	return head, index, err
}

// readFeedbackProjectionManifestLocked applies the same adapter caps to the
// selected retained revision before decoding its manifest.
func (r *Repository) readFeedbackProjectionManifestLocked(project, artifact string, head revisionHead, revisionID string) (metadataRecord, error) {
	ctx, cancel := context.WithTimeout(context.Background(), htmlWorkTimeout)
	defer cancel()
	record, err := r.readRevisionManifestWith(project, artifact, head, revisionID, htmlProjectionMetadataReader(ctx))
	if errors.Is(err, context.DeadlineExceeded) {
		return metadataRecord{}, ErrHTMLBusy
	}
	if err != nil {
		return metadataRecord{}, err
	}
	if len(record.revision.Files) > maxHTMLManifestFiles {
		return metadataRecord{}, ErrHTMLMetadataLimit
	}
	return record, nil
}

func readHTMLFileRange(ctx context.Context, path string, before os.FileInfo, start int64, length int) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	after, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(before, after) || before.Size() != after.Size() {
		return nil, ErrCorrupt
	}
	body := make([]byte, length)
	if _, err := io.ReadFull(io.NewSectionReader(file, start, int64(length)), body); err != nil {
		return nil, err
	}
	return body, ctx.Err()
}
