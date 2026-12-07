# Markdown coordinate proof

AID-26.8 provides a Go validator in `internal/mdview` and a browser adapter in
`internal/mdview/selection.mjs`. The Playwright proof publishes immutable fixture
bytes to an isolated Go service, captures selections in its existing preview and
source pane, and sends candidates to a fixture-only command that calls the Go
validator. AID-26.9 and AID-26.10 own the retained-revision lookup, feedback UI and
REST/MCP integration.

## Coordinate forms

Both forms carry the artifact ID, revision ID and lower-case SHA-256 of the entire
original UTF-8 upload. The caller supplies the pinned revision identity and its
bytes independently of the candidate. A re-publication with identical bytes
still has a different revision ID. Both validators operate on the supplied bytes
and keep each anchor tied to its originating revision.

| Version | Candidate coordinates | Successful result |
| --- | --- | --- |
| `markdown-rendered-v1` | One-based ordinal among the preview's top-level Goldmark paragraphs and headings, a half-open range in block-local DOM UTF-16 code units, and the DOM Range's quote. | `rendered_projection` provenance and ordered, half-open UTF-8 byte ranges for the contributing source tokens. Gaps can contain syntax such as emphasis markers and link destinations. |
| `markdown-source-v1` | A nonempty half-open UTF-8 byte range and its exact original quote. | `verified_source` provenance after checking origin, valid UTF-8, scalar boundaries, and exact byte equality. |

`BuildProjection` derives a manifest from the same safe Goldmark/GFM setup as
the preview. Bind the browser adapter to the initial service-owned preview and
the original byte payload for that manifest. Pass `captureRendered` a native
`Range`, then pass the candidate to `Projection.ValidateRendered` on a
projection built from trusted bytes. The browser checks the full projected
block text and tracks subsequent DOM changes. The Go validator independently
checks the version, origin, block identity, offsets and quote. It establishes
membership in the service's projection. A client can construct a valid
candidate without ever viewing the DOM, so the result carries rendered
provenance even when all its contributing bytes are contiguous.

`captureSource` reads the readonly textarea's selection and reconstructs its
byte-range candidate from the original payload. `ValidateSource` independently
checks that range and raw quote against the original. It can be called directly
without building a projection. Artifact/revision-only feedback needs only its
explicit pinned identity. These independent paths can be used by AID-26.7.

## Support and normalization

| Selection | Version 1 behavior |
| --- | --- |
| Top-level paragraph or heading | Map positioned Goldmark text leaves. Repeated quotes are disambiguated by block and offsets, including repetition within a block. An absent block or an inconsistent DOM block list produces `ambiguous_match`. |
| Links, nested emphasis/strong, escapes and single-line inline code | Map contributing text across supported inline elements. Link syntax and destination bytes contribute no text. Inline code retains literal content of the AST leaves after Goldmark's code-span trimming. |
| HTML entities | Use Goldmark's decoded text. An entity that emits several scalars is indivisible for rendered mapping because each scalar shares the same original token. |
| Soft line breaks | A Goldmark DOM LF can map to an original LF or CRLF. Hard breaks and multiline inline code fall back to source. |
| Unicode | No Unicode composition, case folding, whitespace collapse or grapheme normalization. UTF-16 offsets cannot split a surrogate pair. Combining scalars have individual boundaries unless produced by one indivisible entity. Byte offsets must land on UTF-8 scalar boundaries. |
| Source pane | The textarea represents CRLF and lone CR as LF. Its selection offsets are translated through the original decoded string, and the candidate quote contains the original line endings and any selected UTF-8 BOM. Native keyboard copy follows the textarea's line endings. The existing Copy source action uses the decoded original string through the Clipboard API where available. |
| Tables, list items, code blocks, block quotes and other containers | Use the source pane. |
| Images, raw HTML, unpositioned or unsupported inline nodes, hard breaks | Use the source pane for that block. The ordinary safe GFM renderer still renders or omits content as before. |
| A range crossing blocks, outside the preview, or inside a changed block | Use the source pane. Only a selection within its identified block can produce rendered coordinates. |
| Mermaid and PlantUML, including `puml` | Offer the whole corresponding source fence if its top-level opening and closing lines can be verified. For nested or unclosed fences offer the source pane without preselection. |
| Original source larger than 64 KiB | Report `projection_limit` and use the exact source or revision path. The limit is specific to this proof's AST projection. |

Diagram hints use the preview's HTML class tokens, including separators such as
tabs in the fence info string. The adapter checks that the count and order of
diagram kinds match the manifest before offering byte ranges.

## Fallback and evidence

Show the reported reason and offer the original source pane first. For example,
`unsupported_table`, `multi_block`, `dynamic_selection`, `rendered_diagram`,
`split_token` and `ambiguous_match` identify different failures. A diagram hint
can navigate to and highlight its source fence. A source range still requires an
explicit selection and exact validation. If precise source is unavailable or
the user skips it, offer an explicit artifact/revision-only choice.
`revisionFallback()` constructs that choice when called. The user chooses each
fallback and confirms any feedback in the future shell.

The adapter captures native DOM ranges and textarea offsets. Attach it after the
initial trusted render and after diagram replacements settle if fence navigation
is needed. Browser capture does not authenticate preexisting DOM or client
claims. The proof does not qualify complex DOM, selections spanning blocks,
other browsers, touchscreen selection, screen readers or the future review shell.

Run `go test ./internal/mdview` for coordinate and provenance cases. The
Markdown fixture in `internal/mdview/testdata/coordinates.json` pins a SHA-256
and preserves CRLF independently of checkout line-ending settings. Run
`npm test -- markdown-coordinates.spec.js` from `browser-tests` using the browser
setup described there. The Chromium tests check real ranges, repeated text,
keyboard select-all and copy, precise source fence hints for neighboring plain
and tab-separated Mermaid fences, and fallbacks. They attach observed coordinates
and reasons to the Playwright report.
