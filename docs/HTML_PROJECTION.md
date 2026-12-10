# Stored HTML prose and source recovery

AID-26.15 provides an internal Go adapter for AID-26.9’s stored-text selection and AID-26.10’s source recovery. It accepts a committed project, artifact, artifact ID and revision ID, which downstream callers derive from the originating context. An empty path selects standalone HTML. ZIP paths are explicit, case-sensitive, normalized relative paths from the retained manifest. ZIP discovery includes `.html` and `.htm` case-insensitively. The stored ZIP and extracted file have separate digests.

The projection describes a chosen stored file. A native selection from an artifact frame remains a user-confirmed `live_hint`. Path hints, DOM observations, static dependency references and even a unique source candidate carry no active-page verification. Outside the supported subset, offer a different explicitly chosen stored file or an original-source excerpt, then revision-only feedback. Use the existing AID-26.1 sandbox and publisher policy for the live preview.

## Go interface

Use `internal/storage.Repository` entry points. They enforce committed revision membership and use the exact retained revision on every call.

| Operation | Input | Result |
| --- | --- | --- |
| `ListHTMLFiles` | `HTMLRevision` and optional last path from the previous page | Retained paths, expected file digests and sizes. A non-nil `After` continues in lexical path order. Discovery opens no HTML payload. |
| `LoadHTMLProjection` | `HTMLRevision` and chosen path | A `htmlprojection.Projection` with file binding, mapping version, offset units and ordered plain-text blocks. All eligible bytes of the chosen file are checked against its retained SHA-256 before building the projection. |
| `ValidateHTMLSelection` | `HTMLRevision` and `htmlprojection.Selection` | The submitted file binding, mapping version, units, range and quote validated against a fresh bounded index of the chosen file. The result includes byte contributions and an optional exact raw quote span. |
| `FindHTMLCandidates` | `HTMLRevision`, literal quote and an optional explicitly selected path | Bounded candidate result for all eligible files in the chosen revision or for one explicitly selected file. |
| `ContinueHTMLCandidates` | Opaque checkpoint from a candidate result | Continues the same query and scope. Checkpoints are immutable Go values tied to the originating repository instance. Downstream transports own cursor serialization or retention and must preserve the server’s evidence across pages. |
| `ReadHTMLSource` | `HTMLRevision`, chosen path, expected file digest, raw starting byte and byte limit | A bounded raw byte excerpt, manifest file binding and optional next raw byte. Use an original contribution’s byte offset to center a context read. |

The file binding contains `artifact_id`, `revision_id`, `file_path` and `file_sha256`. The mapping version is `html-prose-v1`. The offset unit label is `utf16-code-units`. Each block supplies a half-open range in a file-wide UTF-16 coordinate space, with one reserved unit between successive blocks. Preserve block text and whitespace when rendering in trusted text nodes. Convert a block-local DOM text offset by adding the block start. Use exact quote equality within one block, including whitespace. Offsets inside surrogate pairs, inside multi-scalar character references, in reserved gaps or across blocks are rejected. Repeated quotes can each be validated by their explicit coordinates.

A verified contribution is a half-open UTF-8 byte range over a retained file. Adjacent literal and transformed source atoms coalesce. Inline tags, comments and other gaps keep ranges separate. A complete entity contributes its original spelling and CRLF contributes both source bytes. `ExactRawQuote` is present only for a contiguous source slice that equals the quote byte for byte. It is absent for transformed or disjoint text. For the existing feedback input, the originating artifact and revision supply the selection binding and the existing file, mapping and offset fields supply the rest. The adapter returns evidence for consumers to use when integrating selection submission.

The excerpt API uses raw bytes and its digest is the expected digest from the committed manifest. It checks revision membership, the caller’s digest, the physical file type and its recorded size. Retrieving a range requires only that many payload bytes and does not attest that the entire file was rehashed. Full-file digest verification belongs to projection and selection validation. Raw byte slices can split UTF-8 and can contain HTML. A bounded text transport should handle partial scalars explicitly and escape content as text. It must keep its byte cursor distinct from selection coordinates.

## Supported grammar

The tokenizer processes valid UTF-8, with an optional UTF-8 BOM. UTF-16, malformed UTF-8, NUL, legacy charset declarations, and legacy `http-equiv=content-type` are rejected. A full document uses explicit `html` and `body` tags with an optional explicit `head`. A prose fragment uses the same flow grammar at its root. A simple HTML doctype and ordinary closed comments are accepted. Tags are case-insensitive, explicitly nested and closed except for the allowed void head elements. CSS rules, navigation targets and attribute semantics are outside projection.

| Content | Behavior |
| --- | --- |
| Paragraphs `p` and headings `h1`–`h6` | One block per element. Whitespace-only blocks are omitted. Block text preserves stored spaces and line feeds. CR and CRLF normalize to LF. |
| `article`, `aside`, `div`, `footer`, `header`, `main`, `nav`, `section` | Flow containers for prose blocks, other containers, comments and whitespace. Bare container text is unsupported. |
| `a`, `abbr`, `b`, `cite`, `code`, `em`, `i`, `kbd`, `mark`, `s`, `samp`, `small`, `span`, `strong`, `sub`, `sup`, `time`, `u`, `var` | Inline text participates in its parent prose block. Markup and attributes contribute no text. Nested links are rejected. |
| Named and numeric HTML references | Accepted with a terminating semicolon and a supported expansion. Preserve Unicode scalars and treat each expansion as one indivisible source atom. Invalid numeric scalars, ambiguous references, and unsupported control characters fail explicitly. |
| Head `title`, `meta` and `link`, plus `script` and `style` in head or flow | Omitted from the projection. Recognized charset declarations are checked. Publisher CSP metadata stays in the source and preview. Script, stylesheet and module URLs are excluded, and there is no remote loading. |
| Forms and inputs, template and foreign content, lists and tables, `br`, replaced elements, structural recovery, cross-block or runtime-generated selections | Unsupported for stored selection. Keep the chosen original or revision available for fallback. |

The adapter rejects a file when a token or structural form falls outside its grammar. It never uses a repaired browser tree to manufacture positions. Executable-looking prose such as the decoded text `<script>` is still text. Render the string as text, including when embedding a projection in trusted UI, and never feed it into an HTML parser. CSS visibility, generated content, script effects and the currently displayed DOM are outside the stored representation.

Implementation uses the Go team’s BSD-3-Clause `golang.org/x/net/html` tokenizer at v0.58.0, compatible with the repository’s Go 1.25 minimum. Its raw spans partition the UTF-8 source and it implements HTML5 tokenization, raw-text states and text reference decoding. The library can repair malformed tokens and discard duplicate attributes, so the adapter checks the raw tag subset, validates structural nesting and compares every normalized prose token to the tokenizer’s decoded text. It uses no browser tree repair or encoding sniffing. The deliberate grammar is smaller than HTML5 and must be retested with any tokenizer update. Changes to normalized text, offsets, supported grammar or source contribution semantics require explicitly managing the mapping version and qualifying persisted selections. Upgrades require rerunning the malformed-input, provenance, resource and live-upload tests. The module also advances the Go module graph’s `x/sys` dependency. [Package documentation](https://pkg.go.dev/golang.org/x/net/html), [pinned license](https://go.googlesource.com/net/+/refs/tags/v0.58.0/LICENSE).

## Candidate results

Candidate matching is literal, case-sensitive and block-local. The optional file restriction represents an explicit choice and changes the search scope. Keep untrusted path and DOM hints as display metadata. Matches are capped at two verified occurrences and carry only stored-file provenance.

| Status | Meaning |
| --- | --- |
| `unique` | The whole requested scope was searched and exactly one supported occurrence was found. `Complete` is true. |
| `missing` | The whole requested scope was searched and no supported occurrence was found. `Complete` is true. |
| `ambiguous` | Two distinct valid occurrences establish ambiguity and end the search early. `Complete` is false because further matches can remain. |
| `unavailable` | There is no searchable source in the requested scope, for example a missing revision, an absent chosen file or a file with unsupported encoding. `Complete` is false. |
| `incomplete` | A batch, deadline, busy slot, hard bound or source gap prevented a complete answer. A partial candidate never establishes uniqueness. `Complete` is false. |

`FilesExamined` and `FilesSearched` are cumulative checkpoint counts. `FirstGap` records the first skipped file and classified reason. Source gaps include missing originals, digest mismatches, unsupported content, malformed input, unsupported encoding and per-file hard limits. No global unique or missing result is emitted across a gap. A non-nil continuation indicates more work can be attempted within the same scope. Use it with a fresh context after a normal batch limit, deadline, cancellation or busy response. A terminal gap or oversized revision metadata has no checkpoint to retry. Checkpoints carry only the prior evaluated prefix and up to two matches. A continuing request always resolves the original committed membership again. Process restart drops checkpoints and a new scan starts from the original revision.

Invalid arguments and invalid checkpoint values return errors. `ErrHTMLBusy` is retryable backpressure for non-candidate calls. Context errors indicate expiration or cancellation. The parser reports `ErrUnsupported`, `ErrMalformed`, `ErrEncoding`, `ErrLimit` and `ErrDigest`. Invalid or forged selections use `ErrSelection`; invalid raw ranges or mismatched expected digests use `ErrHTMLRange`. Absent membership and missing or damaged source use storage errors or the candidate outcome and reason above.

## Resource limits and lifecycle

| Boundary | Limit and enforcement |
| --- | --- |
| Concurrent operations | Four in flight per process. A busy slot, publication or deletion lock returns immediately. No queue or background scanning. |
| Deadline | 750 ms maximum per call, shortened by an earlier caller deadline. Work checks cancellation across bounded reads, parse tokens, files, scan attempts and completion. Go regular-file syscalls are cooperative at call boundaries and can overrun when the filesystem stalls. |
| Revision authority | Check sizes before allocating or reading. At most 4 KiB head, 1 MiB selected index and 2 MiB revision manifest. This uses the same head, index and manifest validation as published revision reads. At most 1,000 manifest entries for this adapter. |
| Discovery | Sort at most 1,000 eligible paths. Return at most 50 entries and 8 KiB of path bytes per page. Transport encodings can impose smaller response limits. |
| Projection | The manifest and physical file must agree. Cap source at 256 KiB before opening and hashing it. Cap the tokenizer buffer at 32 KiB and the grammar at 8,192 tokens, 64 attributes per tag, 32 nesting levels, 1,024 blocks and 96 KiB of accumulated prose bytes. The coordinate index stores at most one entry per projected UTF-8 byte. |
| Candidate work | At most four eligible sources per call, giving a 1 MiB total payload-read cap. Per file, check at most 4,096 block-search attempts. Quotes are nonblank valid UTF-8 of at most 2 KiB. Candidate results contain up to two matches with contributions bounded by the quote size. |
| Source excerpts | At most 2 KiB of payload read with a section reader. Large stored HTML can have an excerpt even when it exceeds the projection cap. Revision metadata is still resolved within the independent caps above. |

The index is derived lazily in process for an operation and is never written to the revision or cached across requests. At most one file’s active index is needed at a time during candidate matching. The memory limits follow from the finite input, tokenizer, coordinate and candidate counts. Allocator overhead and garbage collection can keep earlier allocations live until the process reclaims them. Selection validation rebuilds from verified bytes. A new publication leaves prior projections reproducible by the older revision ID. Deletion or delete/recreate makes the old membership unavailable. Restart rebuilds the same version from retained bytes and introduces no index schema, migration or cleanup. Limits apply to the adapter’s work and do not limit publication history, trigger pruning or change the original source routes.

## Qualification boundary

`TestHTMLProjectionAgainstLiveZIPRevisions` starts the production Go HTTP handler on a loopback listener with a disposable v2 repository. It uploads a ZIP, runs the same internal adapter future consumers call, publishes a second revision, and verifies the first archive, file, projection, stored coordinates, source excerpt, policy headers and relative assets through pinned revision paths. `TestHTMLProjectionWorkLimitsAgainstUploadedZIP` covers an accepted multi-file ZIP with oversized HTML and excessive blocks, plus rejection of an upload above the ZIP entry limit. The regular Chromium suite builds the Go binary and tests the existing browser sandbox and a pinned ZIP’s relative assets and module imports after a second publish. Those browser checks exercise the serving policy. AID-26.9 and AID-26.10 own browser selection and rendering, accessibility, public retrieval, transport cursors and active preview integration.

Measure in-process parsing, loading and matching, plus a bounded excerpt from a large source, with `go test ./internal/htmlprojection ./internal/storage -p 1 -run '^$' -bench '^BenchmarkHTML' -benchmem`. The excerpt benchmark reads 2 KiB from an 8 MiB immutable file and includes the bounded revision-metadata lookup.
