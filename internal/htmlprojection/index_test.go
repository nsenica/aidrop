package htmlprojection

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func sourceFile(source []byte) File {
	return File{ArtifactID: "artifact", RevisionID: "revision", Path: "index.html", SHA256: fmt.Sprintf("%x", sha256.Sum256(source))}
}

func TestStoredHTMLCoordinates(t *testing.T) {
	source := []byte("\xef\xbb\xbf<!doctype html><html><head><meta charset=UTF-8><title>heading</title></head><body>" +
		"<p>same <em>\U0001f600</em>&amp; café\r\nnext\rline</p><p>same</p></body></html>")
	file := sourceFile(source)
	index, err := Build(t.Context(), file, source)
	if err != nil {
		t.Fatal(err)
	}
	projection := index.Projection()
	if projection.File != file || projection.Version != Version || projection.Units != Units || len(projection.Blocks) != 2 {
		t.Fatalf("unexpected projection metadata: %+v", projection)
	}
	first, second := projection.Blocks[0], projection.Blocks[1]
	if first.Text != "same \U0001f600& café\nnext\nline" || first.Start != 0 || first.End != 23 ||
		second.Text != "same" || second.Start != 24 || second.End != 28 {
		t.Fatalf("unexpected blocks: %+v", projection.Blocks)
	}

	for _, test := range []struct {
		name, quote string
		start, end  int
		original    []string
		exact       bool
	}{
		{"literal", "café", 9, 13, []string{"café"}, true},
		{"surrogate_pair", "\U0001f600", 5, 7, []string{"\U0001f600"}, true},
		{"inclusive_inline_and_entity", "e \U0001f600& ca", 3, 11, []string{"e ", "\U0001f600", "&amp; ca"}, false},
		{"line_endings", "é\nnext\nl", 12, 20, []string{"é\r\nnext\rl"}, false},
		{"repeated_later_block", "same", 24, 28, []string{"same"}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			selection := Selection{File: file, Version: Version, Units: Units, Start: test.start, End: test.end, Quote: test.quote}
			got, err := index.Validate(selection)
			if err != nil || len(got.Contributions) != len(test.original) || (got.ExactRawQuote != nil) != test.exact {
				t.Fatalf("Validate = %+v, %v", got, err)
			}
			for i, span := range got.Contributions {
				if string(source[span.Start:span.End]) != test.original[i] {
					t.Fatalf("raw contribution %d = %q", i, source[span.Start:span.End])
				}
			}
			if got.ExactRawQuote != nil && string(source[got.ExactRawQuote.Start:got.ExactRawQuote.End]) != test.quote {
				t.Fatalf("raw quote = %+v", got.ExactRawQuote)
			}
		})
	}
	good := Selection{File: file, Version: Version, Units: Units, Start: 5, End: 7, Quote: "\U0001f600"}
	for _, mutate := range []func(*Selection){
		func(s *Selection) { s.Start++ },
		func(s *Selection) { s.End-- },
		func(s *Selection) { s.End = 24 },
		func(s *Selection) { s.RevisionID = "another" },
		func(s *Selection) { s.SHA256 = strings.Repeat("0", 64) },
		func(s *Selection) { s.Version = "v2" },
		func(s *Selection) { s.Units = "utf8" },
		func(s *Selection) { s.Quote = "wrong" },
	} {
		forged := good
		mutate(&forged)
		if _, err := index.Validate(forged); !errors.Is(err, ErrSelection) {
			t.Fatalf("forged selection %+v returned %v", forged, err)
		}
	}
	matches, err := index.Match(t.Context(), "same")
	if err != nil || len(matches) != 2 || matches[0].Start != 0 || matches[1].Start != second.Start {
		t.Fatalf("repeated quote = %+v, %v", matches, err)
	}
}

func TestHTMLProjectionIsInertAndEntitySplitsFail(t *testing.T) {
	source := []byte(`<html><head><meta http-equiv="Content-Security-Policy" content="default-src 'none'">
<link rel="stylesheet" href="https://invalid.example/style"><style>p{display:none}</style></head>
<body><p><a href='javascript:void(0)'>literal</a> &lt;script&gt; &NotEqualTilde; &#x1F600;</p>
<script type="module" src="./app.mjs">discardedScriptText</script></body></html>`)
	index, err := Build(t.Context(), sourceFile(source), source)
	if err != nil {
		t.Fatal(err)
	}
	p := index.Projection()
	got := p.Blocks[0].Text
	if got != "literal <script> ≂̸ \U0001f600" {
		t.Fatalf("stored prose = %q", got)
	}
	output, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, rejected := range []string{"<script>", "javascript:", "invalid.example", "./app.mjs", "display:none", "discardedScriptText"} {
		if strings.Contains(string(output), rejected) {
			t.Fatalf("projection JSON imported %q: %s", rejected, output)
		}
	}
	if matches, err := index.Match(t.Context(), "≂"); err != nil || len(matches) != 0 {
		t.Fatalf("partial expansion matched: %+v, %v", matches, err)
	}
	matches, err := index.Match(t.Context(), "≂̸")
	if err != nil || len(matches) != 1 || matches[0].ExactRawQuote != nil {
		t.Fatalf("complete expansion: %+v, %v", matches, err)
	}
	raw := matches[0].Contributions[0]
	if string(source[raw.Start:raw.End]) != "&NotEqualTilde;" {
		t.Fatalf("wrong reference bytes: %q", source[raw.Start:raw.End])
	}
}

func TestHTMLNumericReferencesAreScalarExactAndKeepSourceContributions(t *testing.T) {
	source := []byte("<p>&#65; &#x1F600; &#X42;</p>")
	index, err := Build(t.Context(), sourceFile(source), source)
	if err != nil {
		t.Fatal(err)
	}
	if got := index.Projection().Blocks[0].Text; got != "A \U0001f600 B" {
		t.Fatalf("numeric projection = %q", got)
	}
	for _, test := range []struct {
		quote, raw string
	}{
		{"A", "&#65;"},
		{"\U0001f600", "&#x1F600;"},
		{"B", "&#X42;"},
	} {
		matches, err := index.Match(t.Context(), test.quote)
		if err != nil || len(matches) != 1 || matches[0].ExactRawQuote != nil || len(matches[0].Contributions) != 1 {
			t.Fatalf("numeric match %q = %+v, %v", test.quote, matches, err)
		}
		span := matches[0].Contributions[0]
		if string(source[span.Start:span.End]) != test.raw {
			t.Fatalf("numeric source contribution = %q, want %q", source[span.Start:span.End], test.raw)
		}
	}
}

func TestHTMLProjectionRejectsUnsupportedAndBoundedInputs(t *testing.T) {
	for _, test := range []struct {
		name, source string
		want         error
	}{
		{"unclosed", "<p>text", ErrMalformed},
		{"unfinished_tag", "<p>text</p><span", ErrMalformed},
		{"attribute_syntax", "<p class=>text</p>", ErrMalformed},
		{"duplicate_attr", "<p id=a ID=b>text</p>", ErrMalformed},
		{"implied_p_close", "<p>a<p>b</p>", ErrMalformed},
		{"nested_link", "<p><a><a>nest</a></a></p>", ErrMalformed},
		{"bare_less_than", "<p>1 < 2</p>", ErrMalformed},
		{"bogus_comment", "<!bad><p>text</p>", ErrMalformed},
		{"self_closing_script", "<script/><p>after</p>", ErrMalformed},
		{"forms", "<form><input value=secret></form><p>static</p>", ErrUnsupported},
		{"foreign_content", "<svg><text>foreign</text></svg><p>static</p>", ErrUnsupported},
		{"direct_div_text", "<div>text</div>", ErrUnsupported},
		{"ambiguous_entity", "<p>&copy no semicolon</p>", ErrUnsupported},
		{"unknown_entity", "<p>&notx;</p>", ErrUnsupported},
		{"control", "<p>\x00</p>", ErrEncoding},
		{"non_utf8", "<p>\xff</p>", ErrEncoding},
		{"utf16_bom", "\xff\xfep\x00", ErrEncoding},
		{"declared_legacy_encoding", "<html><head><meta charset=windows-1252></head><body><p>ascii</p></body></html>", ErrEncoding},
		{"legacy_http_equiv", "<html><head><meta http-equiv=content-type content='text/html; charset=shift_jis'></head><body><p>ascii</p></body></html>", ErrEncoding},
		{"invalid_numeric_entity", "<p>&#xD800;</p>", ErrEncoding},
		{"numeric_zero", "<p>&#0;</p>", ErrEncoding},
		{"numeric_above_unicode", "<p>&#x110000;</p>", ErrEncoding},
		{"numeric_c1_hex_recovery", "<p>&#x80;</p>", ErrEncoding},
		{"numeric_c1_decimal_recovery", "<p>&#128;</p>", ErrEncoding},
		{"numeric_c1_control", "<p>&#x81;</p>", ErrEncoding},
		{"numeric_bad_hex", "<p>&#xG;</p>", ErrUnsupported},
		{"numeric_decimal_sign", "<p>&#+65;</p>", ErrUnsupported},
		{"numeric_hex_sign", "<p>&#x+41;</p>", ErrUnsupported},
		{"numeric_missing_semicolon", "<p>&#65</p>", ErrUnsupported},
		{"source_size", strings.Repeat(" ", MaxFileBytes+1), ErrLimit},
		{"token_size", "<p>" + strings.Repeat("x", maxTokenBytes+1) + "</p>", ErrLimit},
		{"text_size", strings.Repeat("<p>"+strings.Repeat("x", maxTextBytes/4)+"</p>", 5), ErrLimit},
		{"depth", strings.Repeat("<div>", maxDepth+1) + "<p>text</p>" + strings.Repeat("</div>", maxDepth+1), ErrLimit},
		{"block_count", strings.Repeat("<p>more</p>", maxBlocks+1), ErrLimit},
		{"token_count", "<p>" + strings.Repeat("<!--a-->", maxTokens) + "text</p>", ErrLimit},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := []byte(test.source)
			if index, err := Build(t.Context(), sourceFile(source), source); !errors.Is(err, test.want) || index != nil {
				t.Fatalf("Build = %v, %v, want %v", index != nil, err, test.want)
			}
		})
	}

	source := []byte("<p>cancel or verify digest</p>")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Build(ctx, sourceFile(source), source); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled Build = %v", err)
	}
	file := sourceFile(source)
	file.SHA256 = strings.Repeat("a", 64)
	if _, err := Build(t.Context(), file, source); !errors.Is(err, ErrDigest) {
		t.Fatalf("forged digest = %v", err)
	}
}

func TestHTMLMatchWorkLimitDoesNotAuthenticatePrefix(t *testing.T) {
	source := []byte("<p>≂ " + strings.Repeat("<span>"+strings.Repeat("&NotEqualTilde;", 1050)+"</span>", 4) + "</p>")
	index, err := Build(t.Context(), sourceFile(source), source)
	if err != nil {
		t.Fatal(err)
	}
	matches, err := index.Match(t.Context(), "≂")
	if !errors.Is(err, ErrLimit) || len(matches) != 1 {
		t.Fatalf("match bound = %d, %v", len(matches), err)
	}
}

func BenchmarkHTMLProjection(b *testing.B) {
	const block = "<p>Unicode café 😀 &amp; inline <em>prose</em>, with an additional static sentence for the measured document.</p>\n"
	for _, size := range []int{1024, 64 << 10} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			source := []byte(strings.Repeat(block, size/len(block)))
			file := sourceFile(source)
			b.SetBytes(int64(len(source)))
			b.ReportAllocs()
			for b.Loop() {
				if _, err := Build(b.Context(), file, source); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func FuzzStoredHTMLRanges(f *testing.F) {
	for _, source := range []string{
		"<p>literals <em>across</em> markup &amp; a 😀\r\nline</p>",
		"<p>&NotEqualTilde; &#x1F600;</p><p>same</p>",
		"<p class=broken<><p>",
		"<script>var greeting = 'hello';</script><p>content</p>",
	} {
		f.Add(source)
	}
	f.Fuzz(func(t *testing.T, data string) {
		if len(data) > MaxFileBytes {
			return
		}
		raw := []byte(data)
		index, err := Build(t.Context(), sourceFile(raw), raw)
		if err != nil {
			return
		}
		projection := index.Projection()
		for _, block := range projection.Blocks {
			if !ValidQuote(block.Text) {
				continue
			}
			selection := Selection{File: projection.File, Version: projection.Version, Units: projection.Units,
				Start: block.Start, End: block.End, Quote: block.Text}
			result, err := index.Validate(selection)
			if err != nil || len(result.Contributions) == 0 {
				t.Fatalf("generated block failed verification: %+v, %v", selection, err)
			}
			end := 0
			for _, span := range result.Contributions {
				if span.Start < end || span.Start >= span.End || span.End > len(raw) {
					t.Fatalf("invalid source spans %+v for %d bytes", result.Contributions, len(raw))
				}
				end = span.End
			}
			if span := result.ExactRawQuote; span != nil && string(raw[span.Start:span.End]) != selection.Quote {
				t.Fatalf("reported exact quote differs from original bytes")
			}
		}
	})
}
