package mdview

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"unicode/utf16"
)

var fixtureRevision = RevisionRef{"fixture-artifact", "fixture-r1"}

func coordinateFixture(t *testing.T) ([]byte, *Projection) {
	t.Helper()
	var fixture struct {
		Source string
		Digest string `json:"source_sha256"`
	}
	raw, err := os.ReadFile("testdata/coordinates.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	source := []byte(fixture.Source)
	projection, err := BuildProjection(fixtureRevision, source)
	if err != nil {
		t.Fatal(err)
	}
	if got := projection.Manifest().Origin.SourceSHA256; got != fixture.Digest {
		t.Fatalf("fixture digest = %s, want %s", got, fixture.Digest)
	}
	return source, projection
}

func sourceRange(t *testing.T, source []byte, quote string, after int) ByteRange {
	t.Helper()
	start := bytes.Index(source[after:], []byte(quote))
	if start < 0 {
		t.Fatalf("fixture lacks %q after byte %d", quote, after)
	}
	start += after
	return ByteRange{start, start + len(quote)}
}

func utf16Length(s string) int { return len(utf16.Encode([]rune(s))) }

func TestProjectionMapsASTOffsetsAndRenderedSelections(t *testing.T) {
	source, projection := coordinateFixture(t)
	manifest := projection.Manifest()
	if manifest.Version != RenderedVersion || manifest.SourceVersion != SourceVersion {
		t.Fatalf("invalid versions: %+v", manifest)
	}
	if got, want := manifest.Blocks[0].Source, sourceRange(t, source, "Coordinate proof", 0); got != want {
		t.Errorf("heading AST span = %+v, want %+v", got, want)
	}
	first := sourceRange(t, source, "echo and echo", 0)
	second := sourceRange(t, source, "echo and echo", first.EndByte)
	if manifest.Blocks[1].Source.StartByte != first.StartByte || manifest.Blocks[2].Source.StartByte != second.StartByte {
		t.Fatalf("repeated blocks have wrong AST positions: %+v", manifest.Blocks)
	}

	tests := []struct {
		name       string
		block      int
		prefix     string
		quote      string
		contribute []ByteRange
	}{
		{"second occurrence in first block", 2, "echo and ", "echo", []ByteRange{{first.StartByte + 9, first.EndByte}}},
		{"first occurrence in second block", 3, "", "echo", []ByteRange{{second.StartByte, second.StartByte + 4}}},
		{"link, emphasis and destination gap", 4, "Before ", "linked strong & 🚀", []ByteRange{
			sourceRange(t, source, "linked ", 0),
			sourceRange(t, source, "strong", 0),
			sourceRange(t, source, " &amp; &#x1F680;", 0),
		}},
		{"escaped punctuation", 4, "Before linked strong & 🚀 ", "*", []ByteRange{sourceRange(t, source, "\\*", 0)}},
		{"inline code", 4, "Before linked strong & 🚀 * and ", "<&>", []ByteRange{sourceRange(t, source, "<&>", 0)}},
		{"CRLF, combining mark and astral scalar", 5, "Soft line with ", "é 😀\nnext", []ByteRange{sourceRange(t, source, "é 😀\r\nnext", 0)}},
		{"multi-scalar entity", 5, "Soft line with é 😀\nnext line ", "≂̸", []ByteRange{sourceRange(t, source, "&NotEqualTilde;", 0)}},
		{"sanitized link label", 7, "", "unsafe destination", []ByteRange{sourceRange(t, source, "unsafe destination", 0)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			start := utf16Length(tt.prefix)
			anchor, err := projection.ValidateRendered(RenderedSelection{
				RenderedVersion, manifest.Origin, tt.block, start, start + utf16Length(tt.quote), tt.quote,
			})
			if err != nil {
				t.Fatalf("validate: %v (block %+v)", err, manifest.Blocks[tt.block-1])
			}
			if anchor.Provenance != "rendered_projection" || !reflect.DeepEqual(anchor.Contributions, tt.contribute) {
				t.Errorf("got %+v, want rendered contributions %+v", anchor, tt.contribute)
			}
		})
	}
}

func TestRenderedValidationRejectsUnprovenSelections(t *testing.T) {
	_, projection := coordinateFixture(t)
	good := RenderedSelection{RenderedVersion, projection.Manifest().Origin, 2, 0, 4, "echo"}
	tests := []struct {
		name string
		edit func(*RenderedSelection)
		want CoordinateError
	}{
		{"ambiguous without block identity", func(s *RenderedSelection) { s.Block = 0 }, ErrAmbiguousMatch},
		{"outside block", func(s *RenderedSelection) { s.EndUTF16 = 99 }, ErrInvalidRange},
		{"wrong quote", func(s *RenderedSelection) { s.Quote = "Echo" }, ErrQuoteMismatch},
		{"wrong normalization version", func(s *RenderedSelection) { s.Version = "future" }, ErrVersionMismatch},
		{"other artifact", func(s *RenderedSelection) { s.Origin.ArtifactID = "elsewhere" }, ErrOriginMismatch},
		{"identical bytes in other revision", func(s *RenderedSelection) { s.Origin.RevisionID = "fixture-r2" }, ErrOriginMismatch},
		{"wrong digest", func(s *RenderedSelection) { s.Origin.SourceSHA256 = strings.Repeat("0", 64) }, ErrOriginMismatch},
		{"unsupported raw HTML", func(s *RenderedSelection) { s.Block = 6 }, ErrUnsupportedInline},
		{"splits a surrogate pair", func(s *RenderedSelection) {
			s.Block = 5
			s.StartUTF16 = utf16Length("Soft line with é ")
			s.EndUTF16 = s.StartUTF16 + 1
		}, ErrSplitToken},
		{"splits a multi-scalar entity", func(s *RenderedSelection) {
			s.Block = 5
			s.StartUTF16 = utf16Length("Soft line with é 😀\nnext line ")
			s.EndUTF16 = s.StartUTF16 + 1
		}, ErrSplitToken},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			candidate := good
			tt.edit(&candidate)
			if _, err := projection.ValidateRendered(candidate); err != tt.want {
				t.Errorf("got %v, want %v", err, tt.want)
			}
		})
	}
}

func TestValidateSourceRequiresPinnedExactBytes(t *testing.T) {
	source, projection := coordinateFixture(t)
	quote := "é 😀\r\nnext line &NotEqualTilde;"
	selection := SourceSelection{SourceVersion, projection.Manifest().Origin, sourceRange(t, source, quote, 0), quote}
	if anchor, err := ValidateSource(fixtureRevision, source, selection); err != nil ||
		anchor != (VerifiedSourceAnchor{selection, "verified_source"}) {
		t.Fatalf("exact anchor = %+v, %v", anchor, err)
	}

	tests := []struct {
		name string
		edit func(*SourceSelection)
		want CoordinateError
	}{
		{"normalized line ending", func(s *SourceSelection) { s.Quote = strings.ReplaceAll(s.Quote, "\r\n", "\n") }, ErrQuoteMismatch},
		{"normalized Unicode", func(s *SourceSelection) { s.Quote = strings.ReplaceAll(s.Quote, "é", "é") }, ErrQuoteMismatch},
		{"decoded entity", func(s *SourceSelection) { s.Quote = strings.ReplaceAll(s.Quote, "&NotEqualTilde;", "≂̸") }, ErrQuoteMismatch},
		{"mid-scalar start", func(s *SourceSelection) { s.StartByte += 2 }, ErrInvalidRange},
		{"mid-scalar end", func(s *SourceSelection) { s.EndByte = s.StartByte + 2 }, ErrInvalidRange},
		{"empty range", func(s *SourceSelection) { s.EndByte = s.StartByte }, ErrInvalidRange},
		{"wrong version", func(s *SourceSelection) { s.Version = RenderedVersion }, ErrVersionMismatch},
		{"wrong digest", func(s *SourceSelection) { s.Origin.SourceSHA256 = strings.Repeat("1", 64) }, ErrOriginMismatch},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			candidate := selection
			tt.edit(&candidate)
			if _, err := ValidateSource(fixtureRevision, source, candidate); err != tt.want {
				t.Errorf("got %v, want %v", err, tt.want)
			}
		})
	}

	next := RevisionRef{fixtureRevision.ArtifactID, "fixture-r2"}
	if _, err := ValidateSource(next, source, selection); err != ErrOriginMismatch {
		t.Errorf("old anchor accepted against identical bytes in another revision: %v", err)
	}
	updated := append(bytes.Clone(source), '\n')
	if _, err := ValidateSource(fixtureRevision, updated, selection); err != ErrOriginMismatch {
		t.Errorf("old anchor accepted against changed bytes with same quote: %v", err)
	}
}

func TestDiagramFenceHintsAndIndependentExactSource(t *testing.T) {
	source, projection := coordinateFixture(t)
	want := []DiagramFence{
		{"mermaid", sourceRange(t, source, "```mermaid\r\nflowchart LR\r\n  A[Upload] --> B[Preview]\r\n```\r\n", 0)},
		{"plantuml", sourceRange(t, source, "~~~puml\r\n@startuml\r\nAlice -> Bob: Review\r\n@enduml\r\n~~~\r\n", 0)},
	}
	manifest := projection.Manifest()
	if !reflect.DeepEqual(manifest.DiagramFences, want) {
		t.Fatalf("fence hints = %+v, want %+v", manifest.DiagramFences, want)
	}
	for _, fence := range want {
		quote := string(source[fence.Range.StartByte:fence.Range.EndByte])
		selection := SourceSelection{SourceVersion, manifest.Origin, fence.Range, quote}
		if _, err := ValidateSource(fixtureRevision, source, selection); err != nil {
			t.Errorf("exact %s fence: %v", fence.Kind, err)
		}
	}

	large := []byte(strings.Repeat("a", MaxProjectionBytes+1))
	limited, err := BuildProjection(fixtureRevision, large)
	if err != nil || limited.Manifest().Reason != ErrProjectionLimit {
		t.Fatalf("size limit = %+v, %v", limited, err)
	}
	origin := limited.Manifest().Origin
	if _, err := limited.ValidateRendered(RenderedSelection{RenderedVersion, origin, 1, 0, 1, "a"}); err != ErrProjectionLimit {
		t.Errorf("rendered size limit = %v", err)
	}
	if _, err := ValidateSource(fixtureRevision, large, SourceSelection{SourceVersion, origin, ByteRange{0, 1}, "a"}); err != nil {
		t.Errorf("rendered size limit blocked exact source: %v", err)
	}
}

func TestDiagramFenceHintsUseRenderedClassTokens(t *testing.T) {
	const plant = "```puml&Tab;metadata\n@startuml\nAlice -> Bob: Review\n@enduml\n```\n"
	const ordinary = "```mermaid\u00a0metadata\nnot a diagram class\n```\n"
	const mermaid = "```mermaid\tmetadata\nflowchart LR\n  A --> B\n```\n"
	source := []byte(plant + "\n" + ordinary + "\n" + mermaid)
	projection, err := BuildProjection(fixtureRevision, source)
	if err != nil {
		t.Fatal(err)
	}
	want := []DiagramFence{
		{"plantuml", sourceRange(t, source, plant, 0)},
		{"mermaid", sourceRange(t, source, mermaid, 0)},
	}
	if got := projection.Manifest().DiagramFences; !reflect.DeepEqual(got, want) {
		t.Errorf("fence hints = %+v, want %+v", got, want)
	}
}

func TestMissingFenceTerminatorHasNoHint(t *testing.T) {
	projection, err := BuildProjection(fixtureRevision, []byte("```mermaid\nflowchart LR\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := projection.Manifest().DiagramFences; !reflect.DeepEqual(got, []DiagramFence{{Kind: "mermaid"}}) {
		t.Errorf("unterminated diagram fence: %+v", got)
	}
}
