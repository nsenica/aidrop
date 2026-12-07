package mdview

import (
	"bufio"
	"bytes"
	"html"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/yuin/goldmark/ast"
	goldhtml "github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

type Projection struct {
	origin Origin
	reason CoordinateError
	blocks []mappedBlock
	fences []DiagramFence
}

// ProjectionManifest describes the renderer-side inputs of the browser
// adapter. Validation uses the private map built from trusted source.
type ProjectionManifest struct {
	Version       string           `json:"version"`
	SourceVersion string           `json:"source_version"`
	Origin        Origin           `json:"origin"`
	Reason        CoordinateError  `json:"reason,omitempty"`
	Blocks        []ProjectedBlock `json:"blocks"`
	DiagramFences []DiagramFence   `json:"diagram_fences"`
}

type ProjectedBlock struct {
	Tag    string          `json:"tag"`
	Text   string          `json:"text"`
	Source ByteRange       `json:"source"`
	Reason CoordinateError `json:"reason,omitempty"`
}

type DiagramFence struct {
	Kind  string    `json:"kind"`
	Range ByteRange `json:"range"` // Zero range when the full fence cannot be located.
}

type mappedBlock struct {
	ProjectedBlock
	tokens []mappedToken
}

type mappedToken struct {
	source      ByteRange
	endTextByte int
	endUTF16    int
}

// BuildProjection indexes a supported subset of safe Goldmark/GFM output.
// Large inputs retain the source validation path without building an AST map.
func BuildProjection(revision RevisionRef, source []byte) (*Projection, error) {
	if !revision.valid() {
		return nil, ErrOriginMismatch
	}
	if !utf8.Valid(source) {
		return nil, ErrInvalidSource
	}
	projection := &Projection{origin: sourceOrigin(revision, source)}
	if len(source) > MaxProjectionBytes {
		projection.reason = ErrProjectionLimit
		return projection, nil
	}
	root := markdown().Parser().Parse(text.NewReader(source))
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch node := node.(type) {
		case *ast.Paragraph:
			if node.Parent() == root {
				projection.blocks = append(projection.blocks, projectBlock(node, "p", source))
			}
		case *ast.Heading:
			if node.Parent() == root {
				tag := "h" + string("0123456"[node.Level])
				projection.blocks = append(projection.blocks, projectBlock(node, tag, source))
			}
		case *ast.FencedCodeBlock:
			if kind := diagramKind(node.Language(source)); kind != "" {
				projection.fences = append(projection.fences, DiagramFence{kind, fenceRange(node, source)})
			}
		}
		return ast.WalkContinue, nil
	})
	return projection, nil
}

func (p *Projection) Manifest() ProjectionManifest {
	manifest := ProjectionManifest{
		Version: RenderedVersion, SourceVersion: SourceVersion, Origin: p.origin, Reason: p.reason,
		Blocks: make([]ProjectedBlock, len(p.blocks)), DiagramFences: slices.Clone(p.fences),
	}
	for i, block := range p.blocks {
		manifest.Blocks[i] = block.ProjectedBlock
	}
	return manifest
}

func projectBlock(node ast.Node, tag string, source []byte) mappedBlock {
	block := ProjectedBlock{Tag: tag}
	if lines := node.Lines(); lines.Len() > 0 {
		block.Source = ByteRange{lines.At(0).Start, lines.At(lines.Len() - 1).Stop}
	}
	var mapping blockMapping
	err := ast.Walk(node, func(child ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering || child == node {
			return ast.WalkContinue, nil
		}
		switch child := child.(type) {
		case *ast.Link, *ast.Emphasis, *ast.CodeSpan:
			// The containers contribute text through their positioned leaves.
		case *ast.Text:
			if mapping.addText(child, source) {
				return ast.WalkContinue, nil
			}
			return ast.WalkStop, ErrUnsupportedInline
		default:
			return ast.WalkStop, ErrUnsupportedInline
		}
		return ast.WalkContinue, nil
	})
	if err != nil || len(mapping.tokens) == 0 {
		block.Reason = ErrUnsupportedInline
		return mappedBlock{ProjectedBlock: block}
	}
	block.Text = mapping.text.String()
	return mappedBlock{block, mapping.tokens}
}

type blockMapping struct {
	text   strings.Builder
	tokens []mappedToken
	utf16  int
}

func (m *blockMapping) append(value string, start, end int) {
	for _, scalar := range value {
		m.utf16++
		if scalar > 0xffff {
			m.utf16++
		}
	}
	m.text.WriteString(value)
	m.tokens = append(m.tokens, mappedToken{ByteRange{start, end}, m.text.Len(), m.utf16})
}

// Keep entity output atomic, including entities which
// expand to multiple scalars. Goldmark itself decides whether a candidate is
// an entity and how it decodes. The complete leaf is checked against its writer
// too, so boundary-sensitive parser or writer differences fail closed.
var entityCandidate = regexp.MustCompile(`^&(?:[a-zA-Z0-9]{1,32}|#[0-9]{1,7}|#[xX][0-9a-fA-F]{1,6});`)

func (m *blockMapping) addText(node *ast.Text, source []byte) bool {
	segment := node.Segment
	code := node.Parent().Kind() == ast.KindCodeSpan
	if segment.Padding != 0 || segment.ForceNewline || node.HardLineBreak() ||
		(len(m.tokens) != 0 && m.tokens[len(m.tokens)-1].source.EndByte > segment.Start) {
		return false
	}
	raw := source[segment.Start:segment.Stop]
	if bytes.ContainsAny(raw, "\r\n\x00") {
		return false
	}

	textStart := m.text.Len()
	for i := 0; i < len(raw); {
		size, value := leafToken(raw[i:], code || node.IsRaw())
		if value == "" || strings.ContainsAny(value, "\r\n\x00") {
			return false
		}
		m.append(value, segment.Start+i, segment.Start+i+size)
		i += size
	}
	if m.text.String()[textStart:] != writerText(raw, code || node.IsRaw()) {
		return false
	}
	if node.SoftLineBreak() {
		tail := source[segment.Stop:]
		afterSpace := bytes.TrimLeft(tail, " \t")
		start := segment.Stop + len(tail) - len(afterSpace)
		switch {
		case bytes.HasPrefix(afterSpace, []byte("\r\n")):
			m.append("\n", start, start+2)
		case bytes.HasPrefix(afterSpace, []byte("\n")):
			m.append("\n", start, start+1)
		default:
			return false
		}
	}
	return true
}

func leafToken(raw []byte, verbatim bool) (int, string) {
	if !verbatim {
		if len(raw) >= 2 && raw[0] == '\\' && util.IsPunct(raw[1]) {
			return 2, string(raw[1])
		}
		if raw[0] == '&' {
			if entity := entityCandidate.Find(raw); entity != nil {
				if decoded := writerText(entity, false); decoded != string(entity) {
					return len(entity), decoded
				}
			}
		}
	}
	_, size := utf8.DecodeRune(raw)
	return size, string(raw[:size])
}

func writerText(raw []byte, verbatim bool) string {
	var escaped bytes.Buffer
	writer := bufio.NewWriter(&escaped)
	if verbatim {
		goldhtml.DefaultWriter.RawWrite(writer, raw)
	} else {
		goldhtml.DefaultWriter.Write(writer, raw)
	}
	_ = writer.Flush()
	return html.UnescapeString(escaped.String())
}

func diagramKind(language []byte) string {
	if len(language) == 0 {
		return ""
	}
	// Goldmark prefixes the rendered language with "language-". The preview
	// and selection adapter query HTML class tokens, which split on ASCII
	// whitespace, including tabs that Goldmark leaves in the language string.
	classes := strings.FieldsFunc("language-"+writerText(language, false), func(r rune) bool {
		return strings.ContainsRune(" \t\n\r\f", r)
	})
	switch {
	case slices.Contains(classes, "language-mermaid"):
		return "mermaid"
	case slices.Contains(classes, "language-plantuml"), slices.Contains(classes, "language-puml"):
		return "plantuml"
	default:
		return ""
	}
}

func fenceRange(node *ast.FencedCodeBlock, source []byte) ByteRange {
	// Goldmark exposes the info string and body offsets, but does not store
	// either delimiter. For root fences, verify the adjacent physical lines.
	if node.Parent().Kind() != ast.KindDocument || node.Info == nil {
		return ByteRange{}
	}
	open := bytes.LastIndexByte(source[:node.Info.Segment.Start], '\n') + 1
	openEnd := lineEnd(source, open)
	delimiter := bytes.TrimLeft(source[open:node.Info.Segment.Start], " ")
	if len(delimiter) < 3 || (delimiter[0] != '`' && delimiter[0] != '~') {
		return ByteRange{}
	}
	marker := delimiter[0]
	width := 0
	for width < len(delimiter) && delimiter[width] == marker {
		width++
	}
	if width < 3 {
		return ByteRange{}
	}

	closeStart := openEnd
	if lines := node.Lines(); lines.Len() != 0 {
		closeStart = lines.At(lines.Len() - 1).Stop
	}
	closeEnd := lineEnd(source, closeStart)
	closeLine := bytes.TrimRight(source[closeStart:closeEnd], " \t\r\n")
	closeMarker := bytes.TrimLeft(closeLine, " ")
	if len(closeLine)-len(closeMarker) > 3 || len(closeMarker) < width ||
		len(bytes.Trim(closeMarker, string(marker))) != 0 {
		return ByteRange{}
	}
	return ByteRange{open, closeEnd}
}

func lineEnd(source []byte, start int) int {
	if offset := bytes.IndexByte(source[start:], '\n'); offset >= 0 {
		return start + offset + 1
	}
	return len(source)
}
