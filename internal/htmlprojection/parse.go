package htmlprojection

import (
	"bytes"
	"context"
	stdhtml "html"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
)

// Tokenization is HTML5. This grammar rejects recovery-dependent tag syntax
// and structure before coordinates can be issued.
var (
	tagStart     = regexp.MustCompile(`^<[A-Za-z][A-Za-z0-9]*`)
	tagAttribute = regexp.MustCompile(`^[ \t\r\n\f]+([A-Za-z_:][A-Za-z0-9_.:-]*)(?:[ \t\r\n\f]*=[ \t\r\n\f]*(?:"[^"]*"|'[^']*'|[^ \t\r\n\f"'=<>\x60]+))?`)
	endTag       = regexp.MustCompile(`^</[A-Za-z][A-Za-z0-9]*[ \t\r\n\f]*>$`)
	doctype      = regexp.MustCompile(`(?i)^<!doctype[ \t\r\n\f]+html[ \t\r\n\f]*>$`)
)

type parser struct {
	stack       []string
	blocks      []*indexedBlock
	block       *indexedBlock
	nextOffset  int
	textBytes   int
	seenDoctype bool
	seenElement bool
	seenHTML    bool
	seenHead    bool
	seenBody    bool
}

func parse(ctx context.Context, source []byte) ([]*indexedBlock, error) {
	if !utf8.Valid(source) || bytes.IndexByte(source, 0) >= 0 {
		return nil, ErrEncoding
	}
	offset := 0
	if bytes.HasPrefix(source, []byte("\xef\xbb\xbf")) {
		offset = 3
	}
	z := html.NewTokenizer(bytes.NewReader(source[offset:]))
	z.SetMaxBuf(maxTokenBytes)
	var p parser
	for n := 0; ; n++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		token := z.Next()
		if token == html.ErrorToken {
			switch {
			case z.Err() == html.ErrBufferExceeded:
				return nil, ErrLimit
			case z.Err() != io.EOF || offset != len(source) || len(p.stack) != 0 || p.seenHTML && !p.seenBody:
				return nil, ErrMalformed
			case len(p.blocks) == 0:
				return nil, ErrUnsupported
			default:
				return p.blocks, ctx.Err()
			}
		}
		if n >= maxTokens {
			return nil, ErrLimit
		}
		end := offset + len(z.Raw())
		raw := source[offset:end]
		switch token {
		case html.DoctypeToken:
			if p.seenDoctype || p.seenElement || !doctype.Match(raw) {
				return nil, ErrMalformed
			}
			p.seenDoctype = true
		case html.CommentToken:
			if !bytes.HasPrefix(raw, []byte("<!--")) || !bytes.HasSuffix(raw, []byte("-->")) ||
				len(raw) < 7 || bytes.Contains(raw[4:len(raw)-3], []byte("--")) {
				return nil, ErrMalformed
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			if err := checkStartTag(raw); err != nil {
				return nil, err
			}
			name, more := z.TagName()
			if err := p.open(string(name), more, token == html.SelfClosingTagToken, z); err != nil {
				return nil, err
			}
		case html.EndTagToken:
			if !endTag.Match(raw) {
				return nil, ErrMalformed
			}
			name, _ := z.TagName()
			if err := p.close(string(name)); err != nil {
				return nil, err
			}
		case html.TextToken:
			if err := p.addText(raw, offset, z); err != nil {
				return nil, err
			}
		}
		offset = end
	}
}

// The tokenizer can repair syntax and discard duplicate attributes. Check
// the raw spelling before using its tag name and decoded meta attributes.
func checkStartTag(raw []byte) error {
	tag := tagStart.FindIndex(raw)
	if tag == nil {
		return ErrMalformed
	}
	raw = raw[tag[1]:]
	attrs := make(map[string]struct{})
	for {
		tail := bytes.TrimLeft(raw, " \t\r\n\f")
		if bytes.Equal(tail, []byte(">")) || bytes.Equal(tail, []byte("/>")) {
			return nil
		}
		if len(attrs) == 64 {
			return ErrLimit
		}
		attr := tagAttribute.FindSubmatchIndex(raw)
		if attr == nil {
			return ErrMalformed
		}
		key := strings.ToLower(string(raw[attr[2]:attr[3]]))
		if _, exists := attrs[key]; exists {
			return ErrMalformed
		}
		attrs[key] = struct{}{}
		raw = raw[attr[1]:]
	}
}

func (p *parser) parent() string {
	if len(p.stack) == 0 {
		return ""
	}
	return p.stack[len(p.stack)-1]
}

func (p *parser) open(name string, more, selfClosing bool, z *html.Tokenizer) error {
	parent := p.parent()
	valid := false
	void := false
	switch {
	case name == "html":
		valid = parent == "" && !p.seenElement
		p.seenHTML = true
	case name == "head":
		valid = parent == "html" && !p.seenHead && !p.seenBody
		p.seenHead = true
	case name == "body":
		valid = parent == "html" && !p.seenBody
		p.seenBody = true
	case name == "meta" || name == "link" || name == "title":
		valid = parent == "head"
		void = name != "title"
	case name == "script" || name == "style":
		valid = parent == "head" || p.inFlow(parent)
	case isWrapper(name) || isProse(name):
		valid = p.inFlow(parent)
	case isInline(name):
		valid = p.block != nil && (name != "a" || !slices.Contains(p.stack, "a"))
	default:
		return ErrUnsupported
	}
	if !valid || selfClosing && !void {
		return ErrMalformed
	}
	p.seenElement = true
	for name == "meta" && more {
		var key, value []byte
		key, value, more = z.TagAttr()
		switch string(key) {
		case "charset":
			if !strings.EqualFold(string(value), "utf-8") {
				return ErrEncoding
			}
		case "http-equiv":
			switch strings.ToLower(strings.TrimSpace(string(value))) {
			case "content-type":
				return ErrEncoding // The supported declaration is meta charset="utf-8".
			case "content-security-policy", "x-ua-compatible", "default-style":
			default:
				return ErrUnsupported
			}
		}
	}
	if void {
		return nil
	}
	if len(p.stack) >= maxDepth {
		return ErrLimit
	}
	p.stack = append(p.stack, name)
	if isProse(name) {
		p.block = &indexedBlock{Block: Block{Start: p.nextOffset, End: p.nextOffset}}
	}
	return nil
}

func (p *parser) inFlow(parent string) bool {
	return parent == "" && !p.seenHTML || parent == "body" || isWrapper(parent)
}

func isWrapper(name string) bool {
	switch name {
	case "article", "aside", "div", "footer", "header", "main", "nav", "section":
		return true
	}
	return false
}

func isProse(name string) bool {
	switch name {
	case "p", "h1", "h2", "h3", "h4", "h5", "h6":
		return true
	}
	return false
}

func isInline(name string) bool {
	switch name {
	case "a", "abbr", "b", "cite", "code", "em", "i", "kbd", "mark", "s", "samp",
		"small", "span", "strong", "sub", "sup", "time", "u", "var":
		return true
	}
	return false
}

func (p *parser) close(name string) error {
	if name == "" || name != p.parent() {
		return ErrMalformed
	}
	p.stack = p.stack[:len(p.stack)-1]
	if isProse(name) {
		b := p.block
		p.block = nil
		b.Text = b.text.String()
		if strings.TrimSpace(b.Text) == "" {
			return nil
		}
		if len(p.blocks) >= maxBlocks {
			return ErrLimit
		}
		p.blocks = append(p.blocks, b)
		p.nextOffset = b.End + 1
	}
	return nil
}

func (p *parser) addText(raw []byte, offset int, z *html.Tokenizer) error {
	switch p.parent() {
	case "script", "style", "title":
		return nil
	}
	if p.block == nil {
		if len(bytes.Trim(raw, " \t\r\n\f")) != 0 {
			return ErrUnsupported
		}
		return nil
	}
	b := p.block
	initial := b.text.Len()
	reserve := min(len(raw), maxTextBytes-p.textBytes)
	b.text.Grow(reserve)
	b.units = slices.Grow(b.units, reserve)
	remaining := string(raw)
	for len(remaining) != 0 {
		size, normalized, err := textAtom(remaining)
		if err != nil {
			return err
		}
		p.textBytes += len(normalized)
		if p.textBytes > maxTextBytes {
			return ErrLimit
		}
		for _, r := range normalized {
			if unicode.IsControl(r) && r != '\t' && r != '\n' && r != '\f' {
				return ErrEncoding
			}
			b.End++
			if r > 0xffff {
				b.End++
			}
		}
		b.text.WriteString(normalized)
		b.units = append(b.units, textUnit{
			byteEnd: b.text.Len(), utf16End: b.End, raw: ByteRange{Start: offset, End: offset + size},
			exact: normalized == remaining[:size],
		})
		offset += size
		remaining = remaining[size:]
	}
	if b.text.String()[initial:] != string(z.Text()) {
		return ErrUnsupported
	}
	return nil
}

// An atom is one literal Unicode scalar, a normalized source line ending, or
// one complete HTML character reference (possibly expanding to two scalars).
func textAtom(raw string) (int, string, error) {
	switch raw[0] {
	case '<':
		return 0, "", ErrMalformed
	case '\r':
		if len(raw) > 1 && raw[1] == '\n' {
			return 2, "\n", nil
		}
		return 1, "\n", nil
	case '&':
		if len(raw) > 1 && (raw[1] == '#' || isASCIILetterOrDigit(raw[1])) {
			return characterReference(raw)
		}
	}
	_, size := utf8.DecodeRuneInString(raw)
	return size, raw[:size], nil
}

func characterReference(raw string) (int, string, error) {
	const maxReferenceBytes = 34 // &, up to 32 name bytes, ;
	end := strings.IndexByte(raw[:min(len(raw), maxReferenceBytes)], ';')
	if end < 0 {
		return 0, "", ErrUnsupported
	}
	reference := raw[:end+1]
	var numeric rune
	if reference[1] == '#' {
		value, err := parseNumericReference(reference)
		if err != nil {
			return 0, "", err
		}
		numeric = value
	}
	decoded := stdhtml.UnescapeString(reference)
	if decoded == reference || utf8.RuneCountInString(decoded) > 2 {
		return 0, "", ErrUnsupported
	}
	if numeric != 0 && decoded != string(numeric) {
		// HTML numeric-reference recovery maps some values (for example 0x80)
		// through Windows-1252. Keep the supported subset scalar-exact.
		return 0, "", ErrEncoding
	}
	return end + 1, decoded, nil
}

func parseNumericReference(reference string) (rune, error) {
	digits, base := reference[2:len(reference)-1], 10
	if len(digits) > 0 && (digits[0] == 'x' || digits[0] == 'X') {
		digits, base = digits[1:], 16
	}
	if digits == "" {
		return 0, ErrUnsupported
	}
	for i := 0; i < len(digits); i++ {
		b := digits[i]
		valid := b >= '0' && b <= '9'
		if base == 16 {
			valid = valid || b >= 'a' && b <= 'f' || b >= 'A' && b <= 'F'
		}
		if !valid {
			return 0, ErrUnsupported
		}
	}
	value, err := strconv.ParseUint(digits, base, 32)
	if err != nil || value == 0 || value > utf8.MaxRune || value >= 0xd800 && value <= 0xdfff {
		return 0, ErrEncoding
	}
	return rune(value), nil
}

func isASCIILetterOrDigit(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9'
}
