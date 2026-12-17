package mdview

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"unicode/utf8"
)

const (
	// RenderedVersion covers both the coordinate shape and the Goldmark/GFM
	// DOM-text normalization. Changes to either require a new version.
	RenderedVersion = "markdown-rendered-v1"
	SourceVersion   = "markdown-source-v1"

	MaxProjectionBytes = 64 << 10
)

type CoordinateError string

func (e CoordinateError) Error() string { return string(e) }

const (
	ErrOriginMismatch    CoordinateError = "origin_mismatch"
	ErrVersionMismatch   CoordinateError = "version_mismatch"
	ErrInvalidSource     CoordinateError = "invalid_source"
	ErrInvalidRange      CoordinateError = "invalid_range"
	ErrQuoteMismatch     CoordinateError = "quote_mismatch"
	ErrAmbiguousMatch    CoordinateError = "ambiguous_match"
	ErrUnsupportedInline CoordinateError = "unsupported_inline"
	ErrProjectionLimit   CoordinateError = "projection_limit"
	ErrSplitToken        CoordinateError = "split_token"
)

// RevisionRef is supplied by the caller from the pinned revision, independently
// of the selection. Artifact IDs distinguish an artifact from a recreated slug.
type RevisionRef struct {
	ArtifactID string `json:"artifact_id"`
	RevisionID string `json:"revision_id"`
}

type Origin struct {
	RevisionRef
	SourceSHA256 string `json:"source_sha256"`
}

type ByteRange struct {
	StartByte int `json:"start_byte"`
	EndByte   int `json:"end_byte"`
}

type RenderedSelection struct {
	Version string `json:"version"`
	Origin  Origin `json:"origin"`
	// Block is the one-based ordinal among top-level paragraphs and headings.
	Block      int    `json:"block"`
	StartUTF16 int    `json:"start_utf16"`
	EndUTF16   int    `json:"end_utf16"`
	Quote      string `json:"quote"`
}

type SourceSelection struct {
	Version string `json:"version"`
	Origin  Origin `json:"origin"`
	ByteRange
	Quote string `json:"quote"`
}

// RenderedAnchor describes a range in the service's rendered projection.
// Contributions can skip Markdown syntax. They are neither an exact source
// quote nor evidence of which DOM a client actually observed.
type RenderedAnchor struct {
	RenderedSelection
	Provenance    string      `json:"provenance"`
	Contributions []ByteRange `json:"contributions"`
}

// VerifiedSourceAnchor contains one exact contiguous quote of original bytes.
type VerifiedSourceAnchor struct {
	SourceSelection
	Provenance string `json:"provenance"`
}

func sourceOrigin(revision RevisionRef, source []byte) Origin {
	digest := sha256.Sum256(source)
	return Origin{revision, hex.EncodeToString(digest[:])}
}

func (r RevisionRef) valid() bool {
	return r.ArtifactID != "" && r.RevisionID != ""
}

// ValidateSource checks exact bytes independently of renderer/projection support.
// The caller must supply the original bytes of the requested retained revision.
func ValidateSource(revision RevisionRef, source []byte, selection SourceSelection) (VerifiedSourceAnchor, error) {
	if selection.Version != SourceVersion {
		return VerifiedSourceAnchor{}, ErrVersionMismatch
	}
	if !revision.valid() || selection.Origin.RevisionRef != revision {
		return VerifiedSourceAnchor{}, ErrOriginMismatch
	}
	if !utf8.Valid(source) {
		return VerifiedSourceAnchor{}, ErrInvalidSource
	}
	if selection.Origin != sourceOrigin(revision, source) {
		return VerifiedSourceAnchor{}, ErrOriginMismatch
	}
	start, end := selection.StartByte, selection.EndByte
	if start < 0 || start >= end || end > len(source) {
		return VerifiedSourceAnchor{}, ErrInvalidRange
	}
	if err := ValidateRetainedSourceRange(revision, source[start:min(end+1, len(source))], selection); err != nil {
		return VerifiedSourceAnchor{}, err
	}
	return VerifiedSourceAnchor{selection, "verified_source"}, nil
}

// ValidateRetainedSourceRange checks the saved selection against an already
// identity- and digest-bound range, plus one lookahead byte unless at EOF.
func ValidateRetainedSourceRange(revision RevisionRef, part []byte, selection SourceSelection) error {
	if selection.Version != SourceVersion {
		return ErrVersionMismatch
	}
	if !revision.valid() || selection.Origin.RevisionRef != revision {
		return ErrOriginMismatch
	}
	length := selection.EndByte - selection.StartByte
	if selection.StartByte < 0 || length < 1 || length > len(part) ||
		!utf8.Valid(part[:length]) || (length < len(part) && !utf8.RuneStart(part[length])) {
		return ErrInvalidRange
	}
	if string(part[:length]) != selection.Quote {
		return ErrQuoteMismatch
	}
	return nil
}

// ValidateRendered rebuilds no source coordinates from browser claims. Callers
// build the projection from trusted retained bytes, then validate the candidate
// against the identified block and offsets.
func (p *Projection) ValidateRendered(selection RenderedSelection) (RenderedAnchor, error) {
	if selection.Version != RenderedVersion {
		return RenderedAnchor{}, ErrVersionMismatch
	}
	if selection.Origin != p.origin {
		return RenderedAnchor{}, ErrOriginMismatch
	}
	if p.reason != "" {
		return RenderedAnchor{}, p.reason
	}
	if selection.Block == 0 {
		return RenderedAnchor{}, ErrAmbiguousMatch
	}
	if selection.Block < 0 || selection.Block > len(p.blocks) || selection.StartUTF16 < 0 ||
		selection.StartUTF16 >= selection.EndUTF16 {
		return RenderedAnchor{}, ErrInvalidRange
	}
	block := &p.blocks[selection.Block-1]
	if block.Reason != "" {
		return RenderedAnchor{}, block.Reason
	}
	if selection.EndUTF16 > block.tokens[len(block.tokens)-1].endUTF16 {
		return RenderedAnchor{}, ErrInvalidRange
	}
	start, startByte, startOK := tokenBoundary(block.tokens, selection.StartUTF16)
	end, endByte, endOK := tokenBoundary(block.tokens, selection.EndUTF16)
	if !startOK || !endOK {
		return RenderedAnchor{}, ErrSplitToken
	}
	if block.Text[startByte:endByte] != selection.Quote {
		return RenderedAnchor{}, ErrQuoteMismatch
	}
	var ranges []ByteRange
	for _, token := range block.tokens[start:end] {
		if last := len(ranges) - 1; last >= 0 && ranges[last].EndByte == token.source.StartByte {
			ranges[last].EndByte = token.source.EndByte
		} else {
			ranges = append(ranges, token.source)
		}
	}
	return RenderedAnchor{selection, "rendered_projection", ranges}, nil
}

func tokenBoundary(tokens []mappedToken, offset int) (index, textByte int, ok bool) {
	if offset == 0 {
		return 0, 0, true
	}
	index = sort.Search(len(tokens), func(i int) bool { return tokens[i].endUTF16 >= offset })
	token := tokens[index]
	return index + 1, token.endTextByte, token.endUTF16 == offset
}
