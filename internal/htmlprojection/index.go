package htmlprojection

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

const (
	Version       = "html-prose-v1"
	Units         = "utf16-code-units"
	MaxFileBytes  = 256 << 10
	MaxQuoteBytes = 2 << 10

	maxTextBytes     = 96 << 10
	maxTokenBytes    = 32 << 10
	maxTokens        = 8192
	maxBlocks        = 1024
	maxDepth         = 32
	maxMatchAttempts = 4096
)

var (
	ErrLimit       = errors.New("HTML projection work limit exceeded")
	ErrUnsupported = errors.New("HTML outside the supported stored-prose subset")
	ErrMalformed   = errors.New("malformed HTML for the stored-prose subset")
	ErrEncoding    = errors.New("unsupported HTML encoding or character")
	ErrDigest      = errors.New("retained HTML digest mismatch")
	ErrSelection   = errors.New("invalid stored HTML selection")
)

// File binds the chosen source. The empty Path identifies standalone HTML.
type File struct {
	ArtifactID string `json:"artifact_id"`
	RevisionID string `json:"revision_id"`
	Path       string `json:"file_path"`
	SHA256     string `json:"file_sha256"`
}

type Projection struct {
	File
	Version string  `json:"mapping_version"`
	Units   string  `json:"units"`
	Blocks  []Block `json:"blocks"`
}

// Block coordinates use a shared UTF-16 space with a one-unit gap between blocks.
type Block struct {
	Start int    `json:"start"`
	End   int    `json:"end"`
	Text  string `json:"text"`
}

type Selection struct {
	File
	Version string `json:"mapping_version"`
	Units   string `json:"units"`
	Start   int    `json:"start"`
	End     int    `json:"end"`
	Quote   string `json:"quote"`
}

type ByteRange struct {
	Start int `json:"start_byte"`
	End   int `json:"end_byte"`
}

// VerifiedSelection attests to stored bytes. Only ExactRawQuote, when present,
// identifies a contiguous raw slice byte-for-byte equal to the quote.
type VerifiedSelection struct {
	Selection
	Contributions []ByteRange `json:"contributions"`
	ExactRawQuote *ByteRange  `json:"exact_raw_quote,omitempty"`
}

type textUnit struct {
	byteEnd  int
	utf16End int
	raw      ByteRange
	exact    bool
}

type indexedBlock struct {
	Block
	text  strings.Builder
	units []textUnit
}

type Index struct {
	file   File
	blocks []*indexedBlock
}

// Build checks the raw digest and indexes the supported prose in one stored file.
func Build(ctx context.Context, file File, source []byte) (*Index, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(source) > MaxFileBytes {
		return nil, ErrLimit
	}
	if fmt.Sprintf("%x", sha256.Sum256(source)) != file.SHA256 {
		return nil, ErrDigest
	}
	blocks, err := parse(ctx, source)
	if err != nil {
		return nil, err
	}
	return &Index{file: file, blocks: blocks}, nil
}

func (i *Index) Projection() Projection {
	p := Projection{File: i.file, Version: Version, Units: Units, Blocks: make([]Block, 0, len(i.blocks))}
	for _, block := range i.blocks {
		p.Blocks = append(p.Blocks, block.Block)
	}
	return p
}

func ValidQuote(quote string) bool {
	return len(quote) <= MaxQuoteBytes && utf8.ValidString(quote) &&
		!strings.ContainsRune(quote, 0) && strings.TrimSpace(quote) != ""
}

func (i *Index) Validate(selection Selection) (VerifiedSelection, error) {
	if selection.File != i.file || selection.Version != Version || selection.Units != Units ||
		selection.Start < 0 || selection.End <= selection.Start || !ValidQuote(selection.Quote) {
		return VerifiedSelection{}, ErrSelection
	}
	at := sort.Search(len(i.blocks), func(at int) bool { return i.blocks[at].End > selection.Start })
	if at == len(i.blocks) {
		return VerifiedSelection{}, ErrSelection
	}
	b := i.blocks[at]
	from, startByte, startOK := b.utf16Boundary(selection.Start)
	to, endByte, endOK := b.utf16Boundary(selection.End)
	if !startOK || !endOK || b.Text[startByte:endByte] != selection.Quote {
		return VerifiedSelection{}, ErrSelection
	}
	return b.verify(selection, from, to), nil
}

func (b *indexedBlock) utf16Boundary(offset int) (unit, byteOffset int, valid bool) {
	if offset == b.Start {
		return 0, 0, true
	}
	at := sort.Search(len(b.units), func(at int) bool { return b.units[at].utf16End >= offset })
	if at < len(b.units) && b.units[at].utf16End == offset {
		return at + 1, b.units[at].byteEnd, true
	}
	return 0, 0, false
}

func (b *indexedBlock) byteBoundary(offset int) (unit, utf16Offset int, valid bool) {
	if offset == 0 {
		return 0, b.Start, true
	}
	at := sort.Search(len(b.units), func(at int) bool { return b.units[at].byteEnd >= offset })
	if at < len(b.units) && b.units[at].byteEnd == offset {
		return at + 1, b.units[at].utf16End, true
	}
	return 0, 0, false
}

func (b *indexedBlock) verify(selection Selection, from, to int) VerifiedSelection {
	verified := VerifiedSelection{Selection: selection}
	exact := true
	for _, unit := range b.units[from:to] {
		exact = exact && unit.exact
		last := len(verified.Contributions) - 1
		if last >= 0 && verified.Contributions[last].End == unit.raw.Start {
			verified.Contributions[last].End = unit.raw.End
		} else {
			verified.Contributions = append(verified.Contributions, unit.raw)
		}
	}
	if exact && len(verified.Contributions) == 1 {
		span := verified.Contributions[0]
		verified.ExactRawQuote = &span
	}
	return verified
}

// Match returns up to two independently valid occurrences. A second occurrence
// settles ambiguity. Work exhaustion can return a prefix with an error.
func (i *Index) Match(ctx context.Context, quote string) ([]VerifiedSelection, error) {
	if !ValidQuote(quote) {
		return nil, ErrSelection
	}
	var matches []VerifiedSelection
	attempts := 0
	for _, b := range i.blocks {
		for offset := 0; offset < len(b.Text); {
			if err := ctx.Err(); err != nil {
				return matches, err
			}
			attempts++
			if attempts > maxMatchAttempts {
				return matches, ErrLimit
			}
			found := strings.Index(b.Text[offset:], quote)
			if found < 0 {
				break
			}
			start := offset + found
			from, startUTF16, startOK := b.byteBoundary(start)
			to, endUTF16, endOK := b.byteBoundary(start + len(quote))
			if startOK && endOK {
				selection := Selection{File: i.file, Version: Version, Units: Units, Start: startUTF16, End: endUTF16, Quote: quote}
				matches = append(matches, b.verify(selection, from, to))
				if len(matches) == 2 {
					return matches, nil
				}
			}
			_, size := utf8.DecodeRuneInString(b.Text[start:])
			offset = start + size
		}
	}
	return matches, ctx.Err()
}
