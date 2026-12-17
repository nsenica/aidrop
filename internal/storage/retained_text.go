package storage

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"aidrop/internal/htmlprojection"
	"aidrop/internal/mdview"
)

const RetainedTextExcerptBytes = 2 << 10
const RetainedTextPageFiles = 50

var ErrRetainedTextEncoding = errors.New("retained text is not UTF-8 in the requested range")

type RetainedTextFile struct {
	Path   string `json:"file_path"`
	SHA256 string `json:"file_sha256"`
	Size   int64  `json:"size_bytes"`
	Kind   string `json:"kind"`
}

type RetainedTextPage struct {
	Format     Format
	EntryPoint string
	Files      []RetainedTextFile
	More       bool
}

// ListRetainedText inventories the manifest without opening source files.
func (r *Repository) ListRetainedText(ctx context.Context, ref RetainedRevision, start int) (RetainedTextPage, error) {
	work, err := r.openRetainedTextRevision(ctx, ref)
	if err != nil {
		return RetainedTextPage{}, err
	}
	defer work.close()
	page := RetainedTextPage{Format: work.record.Format, EntryPoint: work.record.EntryPoint, Files: []RetainedTextFile{}}
	var paths []string
	if page.Format == FormatZIP {
		for path := range work.record.revision.Files {
			if retainedTextKind(path) != "" {
				paths = append(paths, path)
			}
		}
		slices.Sort(paths)
	} else {
		paths = []string{""}
	}
	if start < 0 || start > len(paths) {
		return RetainedTextPage{}, ErrHTMLRange
	}
	end := min(start+RetainedTextPageFiles, len(paths))
	for _, path := range paths[start:end] {
		file, err := work.textFile(path)
		if err != nil {
			return RetainedTextPage{}, err
		}
		page.Files = append(page.Files, file)
	}
	page.More = end < len(paths)
	return page, work.ctx.Err()
}

func retainedTextKind(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".htm", ".html":
		return "html"
	case ".md", ".markdown":
		return "markdown"
	case ".js", ".mjs", ".cjs":
		return "javascript"
	case ".css":
		return "stylesheet"
	case ".json", ".txt":
		return "text"
	default:
		return ""
	}
}

func (w *htmlRevisionWork) textFile(path string) (RetainedTextFile, error) {
	if w.record.Format != FormatZIP && path == "" {
		kind := "html"
		if w.record.Format == FormatMarkdown {
			kind = "markdown"
		}
		return RetainedTextFile{path, w.record.SourceSHA256, w.record.Size, kind}, nil
	}
	kind := retainedTextKind(path)
	if entry, ok := w.record.revision.Files[path]; ok && kind != "" {
		return RetainedTextFile{path, entry.SHA256, entry.Size, kind}, nil
	}
	return RetainedTextFile{}, ErrNotFound
}

func (w *htmlRevisionWork) readTextFile(file RetainedTextFile, start int64, length int) ([]byte, error) {
	return w.read(HTMLFile{File: htmlprojection.File{Path: file.Path}, Size: file.Size}, start, length)
}

type RetainedTextExcerpt struct {
	File  RetainedTextFile `json:"file"`
	Start int64            `json:"start_byte"`
	End   int64            `json:"end_byte"`
	Text  string           `json:"text"`
}

// ReadRetainedText returns a raw UTF-8 byte interval with a scalar-aligned end.
// A tiny lookahead distinguishes a truncated scalar from an invalid encoding;
// it neither opens dependencies nor hashes the whole file.
func (r *Repository) ReadRetainedText(ctx context.Context, ref RetainedRevision, path, digest string, start int64, limit int) (RetainedTextExcerpt, error) {
	if (path != "" && ValidateSitePath(path) != nil) || !validSHA256(digest) || start < 0 || limit < utf8.UTFMax || limit > RetainedTextExcerptBytes {
		return RetainedTextExcerpt{}, ErrHTMLRange
	}
	work, err := r.openRetainedTextRevision(ctx, ref)
	if err != nil {
		return RetainedTextExcerpt{}, err
	}
	defer work.close()
	file, err := work.textFile(path)
	if err != nil {
		return RetainedTextExcerpt{}, err
	}
	if digest != file.SHA256 || start > file.Size {
		return RetainedTextExcerpt{}, ErrHTMLRange
	}
	length := min(int64(limit+utf8.UTFMax-1), file.Size-start)
	body, err := work.readTextFile(file, start, int(length))
	if err != nil {
		return RetainedTextExcerpt{}, err
	}
	if len(body) != 0 && !utf8.RuneStart(body[0]) {
		return RetainedTextExcerpt{}, ErrHTMLRange
	}
	end := 0
	for end < min(limit, len(body)) {
		scalar, size := utf8.DecodeRune(body[end:])
		if scalar == utf8.RuneError && size == 1 {
			return RetainedTextExcerpt{}, ErrRetainedTextEncoding
		}
		if end+size > limit {
			break
		}
		end += size
	}
	return RetainedTextExcerpt{file, start, start + int64(end), string(body[:end])}, work.ctx.Err()
}

type OriginalTextEvidence struct {
	FilePath      string                  `json:"file_path"`
	FileSHA256    string                  `json:"file_sha256"`
	ExactRawQuote *mdview.ByteRange       `json:"exact_raw_quote,omitempty"`
	Contributions []mdview.ByteRange      `json:"contributions,omitempty"`
	Projection    *OriginalTextProjection `json:"projection,omitempty"`
}

type OriginalTextProjection struct {
	MappingVersion string `json:"mapping_version"`
	Units          string `json:"units"`
	Start          int    `json:"start"`
	End            int    `json:"end"`
	Block          int    `json:"block,omitempty"`
}

func HTMLOriginalTextEvidence(match htmlprojection.VerifiedSelection) OriginalTextEvidence {
	evidence := OriginalTextEvidence{
		FilePath: match.Path, FileSHA256: match.SHA256,
		Projection:    &OriginalTextProjection{MappingVersion: match.Version, Units: match.Units, Start: match.Start, End: match.End},
		Contributions: make([]mdview.ByteRange, len(match.Contributions)),
	}
	for i, span := range match.Contributions {
		evidence.Contributions[i] = mdview.ByteRange{StartByte: span.Start, EndByte: span.End}
	}
	if span := match.ExactRawQuote; span != nil {
		evidence.ExactRawQuote = &mdview.ByteRange{StartByte: span.Start, EndByte: span.End}
	}
	return evidence
}

// RecoverRetainedAnchor consumes a server-owned saved anchor. The range proof
// remains separate from the historical verification stored with the comment.
func (r *Repository) RecoverRetainedAnchor(ctx context.Context, ref RetainedRevision, anchor FeedbackAnchor) (OriginalTextEvidence, error) {
	work, err := r.openRetainedTextRevision(ctx, ref)
	if err != nil {
		return OriginalTextEvidence{}, err
	}
	defer work.close()
	if anchor.Type == FeedbackStoredProjection {
		saved := anchor.StoredProjection
		proof, err := r.validateHTMLSelectionWork(work, htmlprojection.Selection{
			File:    htmlprojection.File{ArtifactID: ref.ArtifactID, RevisionID: ref.RevisionID, Path: saved.FilePath, SHA256: saved.FileSHA256},
			Version: saved.MappingVersion, Units: saved.Units, Start: saved.Start, End: saved.End, Quote: saved.Quote,
		})
		if err != nil {
			return OriginalTextEvidence{}, err
		}
		return HTMLOriginalTextEvidence(proof), nil
	}

	// For revision-only context verify the original payload exists, opening no content.
	original := RetainedTextFile{SHA256: work.record.SourceSHA256, Size: work.record.Size}
	if anchor.Type == FeedbackRevisionOnly {
		_, err := work.readTextFile(original, 0, 0)
		return OriginalTextEvidence{}, err
	}
	if work.record.Format != FormatMarkdown {
		return OriginalTextEvidence{}, htmlprojection.ErrUnsupported
	}
	revision := mdview.RevisionRef{ArtifactID: ref.ArtifactID, RevisionID: ref.RevisionID}
	evidence := OriginalTextEvidence{FileSHA256: original.SHA256}
	if anchor.Type == FeedbackMarkdownSource {
		saved := *anchor.MarkdownSource
		if saved.Origin.SourceSHA256 != original.SHA256 || int64(saved.EndByte) > original.Size {
			return OriginalTextEvidence{}, mdview.ErrOriginMismatch
		}
		length := saved.EndByte - saved.StartByte
		if length != len(saved.Quote) || length < 1 || length > maxFeedbackAnchorTextBytes {
			return OriginalTextEvidence{}, mdview.ErrInvalidRange
		}
		lookahead := min(int64(1), original.Size-int64(saved.EndByte))
		part, err := work.readTextFile(original, int64(saved.StartByte), length+int(lookahead))
		if err != nil {
			return OriginalTextEvidence{}, err
		}
		if err := mdview.ValidateRetainedSourceRange(revision, part, saved); err != nil {
			return OriginalTextEvidence{}, err
		}
		evidence.ExactRawQuote = &saved.ByteRange
		return evidence, work.ctx.Err()
	}
	if original.Size > mdview.MaxProjectionBytes {
		return OriginalTextEvidence{}, mdview.ErrProjectionLimit
	}
	body, err := work.readTextFile(original, 0, int(original.Size))
	if err != nil {
		return OriginalTextEvidence{}, err
	}
	projection, err := mdview.BuildProjection(revision, body)
	if err != nil {
		return OriginalTextEvidence{}, err
	}
	saved := *anchor.MarkdownRendered
	if saved.Origin.SourceSHA256 != original.SHA256 {
		return OriginalTextEvidence{}, mdview.ErrOriginMismatch
	}
	proof, err := projection.ValidateRendered(saved)
	if err != nil {
		return OriginalTextEvidence{}, err
	}
	evidence.Contributions = proof.Contributions
	evidence.Projection = &OriginalTextProjection{MappingVersion: saved.Version, Units: htmlprojection.Units, Start: saved.StartUTF16, End: saved.EndUTF16, Block: saved.Block}
	return evidence, work.ctx.Err()
}
