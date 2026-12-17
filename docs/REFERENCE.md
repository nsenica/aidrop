# AI Drop Technical Reference

[Back to the project overview](../README.md).

AI Drop is a single Go HTTP service for publishing project artifacts. The server starts with a public health endpoint and a bearer-token-protected management API namespace.

## Run the empty server

Install Go 1.25 or newer, set the required management token, then start the service:

```sh
export AIDROP_BEARER_TOKEN='choose-a-secret-value'
go run ./cmd/aidrop
```

The server listens on `127.0.0.1:6420` by default and stores data under `./data`.
`GET /healthz` is public. Management routes under `/api/v1` require the token in
the `Authorization: Bearer …` header.

## Configuration

| Environment variable | Required | Default | Purpose |
| --- | --- | --- | --- |
| `AIDROP_BEARER_TOKEN` | Yes | — | Bearer token for management requests |
| `AIDROP_LISTEN_ADDR` | No | `127.0.0.1:6420` | HTTP listen address |
| `AIDROP_DATA_DIR` | No | `./data` | Persistent data directory |
| `AIDROP_ALLOWED_ORIGINS` | No | — | Comma-separated exact browser Origins allowed for MCP and REST CORS |

## Standalone HTML API

Management requests use `Authorization: Bearer $AIDROP_BEARER_TOKEN` and raw
`text/html` bodies. HTML bodies must be non-empty and no larger than 5 MiB.

| Request | Success | Behavior |
| --- | --- | --- |
| `POST /api/v1/projects/{project}/artifacts/{artifact}` | `201 Created` | Create an artifact and return metadata with its stable public URL |
| `PUT /api/v1/projects/{project}/artifacts/{artifact}` | `200 OK` | Replace an existing artifact at the same public URL |
| `GET /api/v1/projects/{project}/artifacts/{artifact}` | `200 OK` | Return artifact metadata |
| `GET /api/v1/projects/{project}/artifacts/{artifact}/source` | `200 OK` | Return the exact stored source bytes |
| `DELETE /api/v1/projects/{project}/artifacts/{artifact}` | `204 No Content` | Delete the artifact |

Open the returned URL at `/p/{project}/{artifact}/` without authentication.
The preview includes navigation back to the project and home pages, while the
uploaded document runs inside a sandboxed frame. The frame response uses
`Content-Security-Policy: sandbox allow-scripts` without `allow-same-origin`;
the authenticated source endpoint continues to return the exact uploaded bytes
as an `application/octet-stream` attachment. Source and extracted-file
endpoints accept GET and HEAD; HEAD returns the same headers without a body.
Public artifact previews and files served from ZIP sites send
`Cache-Control: no-store`, `X-Robots-Tag: noindex, nofollow`, and
`Referrer-Policy: no-referrer` on successful GET and HEAD responses. The cache
policy helps avoid stale previews after updates. The other headers discourage
indexing and referrer disclosure; artifact URLs remain public and the headers
do not provide access control.

Errors use a JSON object with `code` and `message` fields. Duplicate POSTs
return `409 conflict`; a missing PUT, GET, or DELETE returns `404 not_found`.
Other common codes are `400 invalid_slug`, `400 empty_payload`,
`401 unauthorized`, `413 payload_too_large`, and `415 unsupported_media_type`.

### REST agent workflow

With the service running, an agent can publish, update, list, retrieve, and
delete an HTML artifact with these authenticated requests:

```sh
export AIDROP_BEARER_TOKEN='choose-a-secret-value'
base_url='http://127.0.0.1:6420'
printf '%s\n' '<h1>First version</h1>' > page.html

curl -fsS -H "Authorization: Bearer $AIDROP_BEARER_TOKEN" \
  -H 'Content-Type: text/html' --data-binary @page.html \
  "$base_url/api/v1/projects/demo/artifacts/homepage"
curl -fsS -X PUT -H "Authorization: Bearer $AIDROP_BEARER_TOKEN" \
  -H 'Content-Type: text/html' --data-binary @page.html \
  "$base_url/api/v1/projects/demo/artifacts/homepage"
curl -fsS -H "Authorization: Bearer $AIDROP_BEARER_TOKEN" \
  "$base_url/api/v1/projects/demo/artifacts"
curl -fsS "$base_url/p/demo/homepage/"
curl -fsS -H "Authorization: Bearer $AIDROP_BEARER_TOKEN" \
  -X DELETE "$base_url/api/v1/projects/demo/artifacts/homepage"
```

Replace `demo` and `homepage` with lowercase kebab-case slugs. The public view
is unauthenticated. Management routes, including the latest source route under
`/api/v1`, require the bearer token.

### Sharing published artifact URLs

The REST metadata `url` field and MCP publishing tools' `url` field contain a
path such as `/p/demo/homepage/`, relative to the configured AIDrop server
address. A receiving agent should use the AIDrop base URL configured for its
integration and resolve the path into an absolute URL; it should not infer the
server address from the artifact.

```js
const aidropBaseURL = "https://aidrop.example"; // configured for this integration
const shareURL = new URL(result.url, aidropBaseURL).toString();
```

For `result.url === "/p/demo/homepage/"`, this produces
`https://aidrop.example/p/demo/homepage/`.

## Public revisions and update checks

`/p/{project}/{artifact}/` remains the latest preview. An HTML or ZIP viewer
opened at that URL selects one retained revision for its preview frame.
Markdown, HTML and ZIP revisions use the shared review shell when retained
revision metadata is available. Publishing again does not switch an open
shell. **This revision (new tab)** opens the selected revision's shareable
URL in a separate tab and keeps unsent quotes and drafts in the original
viewer. **Stable latest link (new tab)** resolves the artifact again when
opened. You can also construct the exact URL from the publication's
`revision_id`.

The revision bar shows the revision selected in this tab separately from the
latest successful metadata observation. When a different latest revision is
observed, **Open latest revision** opens that exact version in the same shell.
Publishing again during a switch leaves the explicitly chosen destination intact.
The notice can be dismissed for this artifact and revision in the current tab.
The open action remains available after dismissal. A failed check shows latest
as unknown, and a previous observation may be offered as a last known revision.
After artifact deletion or replacement, the stable latest link can start a new
view when a publication is available again. The older tab keeps its original
identity and cannot redirect a draft to the new artifact.
Unqualified direct file and embedded URLs remain latest aliases for existing
clients. The embedded alias accepts standalone HTML at its root and ZIP at
its root or an extracted path. It returns `404 route not found` for Markdown
or a subpath of standalone HTML.

All retained revisions are public without accounts until explicit artifact
or project deletion. Publishing new content leaves the existing history
reachable. `noindex` and opaque IDs do not make a publication private.
Deleting and creating a new artifact at the same slugs issues a new artifact
ID and revision ID. The old pinned URLs return 404, including after slug
reuse. Previously downloaded bytes and backups have their own retention.

For the following public GET and HEAD routes, let `R` be
`/_aidrop/revisions/{project}/{artifact}/{revision_id}`.

| Route | Result |
| --- | --- |
| `R/preview/` | Shared revision review shell for retained HTML, ZIP and Markdown |
| `R/source` | Exact upload as a sandboxed attachment, including the original ZIP archive |
| `R/files/{path}` | Exact extracted ZIP file with the same MIME and sandbox-or-download policy as management file reads |
| `R/content/` and `R/content/{path}` | Pinned HTML/ZIP document and ZIP assets, or the rendered Markdown child page. A path ending in `/` selects that directory's `index.html` |
| `R/review/stored-projection-v1` | Revision-bound HTML file listing, or inert plain-text projection for an explicitly selected `file_path`. A listing can continue with `after`. [Stored HTML projection contract](HTML_PROJECTION.md) |

The stored projection route returns `200` for supported files, `404` when a
selected retained file is unavailable, `422` outside the bounded HTML subset,
and `503` when source work is busy or retained bytes are unavailable. Markdown
does not use this route. Responses identify the selected revision and never
fall through to latest content.

### Shared review shell and comments

For retained revisions, the shell owns the artifact and revision context,
comment panel, participant profile, drafts, and retries. The shell's published
content stays in an opaque `sandbox allow-scripts` frame. It has no management
bearer token, moderation, or deletion control. Public feedback reads and
explicit web writes use the existing revision-bound feedback routes.

Selecting or copying content does not create a draft or send a request. For
HTML and ZIP, Comments offers **Paste or type a quote**, **Choose saved text**,
and **Comment on this revision**. The first is a deliberate, unverified quote
bound to the selected artifact and revision. The shell shows the full text,
basis and pinned destination before confirmation; **Send** is separate. A
quote entered in Comments survives panel collapse and preview navigation and
stays at its origin when the shell switches artifacts. Changing an unsent
quote requires confirmation again. Blank or oversized quotes remain editable
with an error. Returning to a retained invalid quote restores its reason. The
browser reads no clipboard automatically. Native HTML/ZIP
selection capture is deferred. Cross-artifact `/p/` links can be opened from the
shell only after confirmation and resolve to the destination's latest
supported preview. When pinned HTML, ZIP or Markdown content is opened
directly, ordinary links follow their normal browser destinations.
Supported relative links inside a ZIP remain pinned to its
selected revision. Browser-enforced root, external, base-URL, or unsupported
navigation behavior can leave the revision or remain unavailable.
Each in-shell history entry retains the immutable artifact and revision context
shown when it was created, so Back and Forward restore that selection even if a
latest alias has advanced since then. Status messages from the departing view
clear when the shell opens another context.

**Include other revisions** deliberately broadens the thread list to
retained revisions of this artifact. Open a thread to load its original
revision. **Return to discussion** reopens the most recently viewed discussion
for this artifact and checks its current state by thread ID. The detail and any
visible row use the newest thread version the shell has read, even when a list
page arrives late.
**Open sent discussion** can take you to the thread confirmed by a completed
send. Availability of a new version says nothing about whether a particular
comment was addressed. Sending a reply leaves the thread's resolution state
as it was.

An in-shell revision switch with work on the departing revision offers stay,
finish, copy, keep while switching, or discard after a successful switch.
Editing a quote during loading cancels the switch and keeps the editor on its
originating revision. If a latest check observes deletion or replacement during
loading, the shell keeps the current view and work and offers the stable link
for rediscovery. Pending and uncertain sends must be kept. The composer shows
the originating revision and captured attribution at Send and can reopen the
draft's revision. Kept drafts, manually supplied quotes, and selected saved passages
remain in memory in this viewer tab. A pending native Markdown selection
requires confirmation before departure to become a draft. Switches open the
target revision's start page. When an in-shell link, revision switch, or browser
history entry changes the viewed revision, the shell removes the departing
preview while the destination loads. A nested site path or embedded form state
may be unavailable there. The shell uses the revision's own start page and does
not carry the publisher frame's reported location forward.

The shell can also list retained HTML files and display the selected file's
service-generated stored text. Its UI shows that file path, digest, mapping
version, coordinate units, and pinned revision separately from the live page.
The text appears in a read-only text pane that supports mouse and keyboard
selection within one supported text block.
Keyboard focus navigation preserves a pending source selection so the reviewer
can reach trusted confirmation without reselecting it. Returning to a revision
restores its pending saved passage while keeping the file chooser usable,
including when Return to discussion reopens Comments.
Changing or reloading the stored file, or completing an unsupported replacement
selection even when the pointer leaves the text pane, clears an unconfirmed
stored-text suggestion. An unsupported Markdown replacement likewise retires
the earlier pending range and offers the original source or revision fallback.
Confirmed drafts keep their captured source and revision.
For a stored-source draft, the server validates coordinates against the exact
retained source on send.
The projection contains text nodes only; it is not a reconstruction of page
markup, CSS, scripts, runtime changes, or the active page. Unsupported or
ambiguous selections can use another supported stored file or a revision-only
comment.

The local participant name, kind, and grouping ID are claims, not verified
identity. The shell remembers this profile in local storage when available and
falls back to memory when storage is disabled. Draft attribution, revision,
anchor, body, and operation ID are captured for an explicit draft and retained
through panel collapse and supported linked-artifact navigation. Drafts are
held in the current page only: reloading or closing the top-level page loses
them. Navigating the embedded document can reset its native form state.
The preview uses the full desktop width while Comments is closed. Thread and
reply lists offer later pages on the pinned revision; when feedback changes
during paging, the shell reloads the affected list from its first page.
An obsolete paging response cannot release a newer request or append to its list.
The comment and reply composer identifies feedback as public. A successful send
leaves confirmation in the Comments panel. When it closes the focused composer,
focus returns to the revision comment control or to Reply in the matching open
thread. That thread displays the saved reply immediately, including when it
falls beyond the currently loaded page.
Network failures, request timeouts, 5xx responses, and feedback-overloaded 429
responses keep the original intent and operation ID available for retry; a
definite rejection is shown and leaves the draft available for correction.
Supplied quotes have a 1,500 UTF-8 byte limit. Their serialized anchor has a
2,048 byte limit, the comment body a 4,096 UTF-8 byte limit, and the complete
request an 8,192 byte limit. An oversized body stays fully editable, shows
the limit beside the comment field, and must be shortened before a new send.
A pending trusted stored-text selection remains
available for confirmation while child-frame traffic arrives. Oversized
Markdown rendered or original-source selections likewise retire an older
suggestion and show the length limit with shorter-selection, original-source,
and revision-comment options.
The shell accepts Markdown selection notices only from the active rendered
document for its pinned revision. Leaving that document clears its pending
selection even while the next page is still loading. Back or Forward to the
pinned Markdown document lets the reviewer make a new selection. Confirmed
drafts keep their captured context.
The Chromium checks include ordinary publisher widgets, repeated selections,
generated module text and native selection or copy with no shell mutation.
The injected bridge only suggests eligible cross-artifact navigation. A
publisher that blocks it with CSP still has deliberate quote, saved-text and
revision feedback through the trusted shell.

The declared stored-text support is the bounded subset in
[`HTML_PROJECTION.md`](HTML_PROJECTION.md). The browser tests exercise the Go
service in Chromium, including narrow viewport and keyboard panel behavior;
they do not constitute a dedicated screen-reader assessment. Firefox and
WebKit are unavailable in the qualification environment. Root-relative or
absolute ZIP URLs, `<base>`-dependent standalone HTML, SPA behavior,
subframes, shadow DOM, unsupported encodings, and other untested browsers do
not have a claim of pinned navigation support. The Markdown
selection validators are documented in
[`MARKDOWN_COORDINATES.md`](MARKDOWN_COORDINATES.md); unsupported rendered
ranges show a reason and offer the original source pane, with a revision
comment available in the shell.

Unknown revisions, files and transformation versions return 404. Supported
relative ZIP URLs, including nested links, module imports and assets, resolve
inside the selected revision. Root-relative, origin-absolute, and remote URLs
are outside revision pinning and can leave the revision. Use relative URLs
that stay within the extracted site to keep a ZIP self-contained.

Both standalone HTML and ZIP viewers display the URL limits on the latest
preview and on a revision-qualified preview. For either format, a publisher's
`<base href>` cannot set the pinned document's effective base URL. A standalone
page can lose relative assets or links that depend on it. Browsers may still
try speculative fetches using the publisher's base URL. The direct latest
embedded route `/_aidrop/content/{project}/{artifact}/` and the existing
`?_aidrop_content=1` alias still honor publisher base URLs under the
existing sandbox policy.

Pinned responses send `Cache-Control: no-store`. Successful responses identify
the artifact and revision in `X-AI-Drop-Artifact-ID` and
`X-AI-Drop-Revision-ID`. `X-AI-Drop-Source-SHA256` hashes the upload.
`X-AI-Drop-Representation` distinguishes the exact `source` and `file` from
`viewer-v1`, `html-preview-v1` and `markdown-preview-v1`. ZIP file and document
responses carry `X-AI-Drop-File-SHA256` for the stored entry. HTML preview
responses include the existing navigation bridge, so their body differs
from the bytes identified by the digest. The stored projection route
identifies its version and source
revision on an unavailable response and never substitutes raw or latest bytes.

`GET /_aidrop/meta/{project}/{artifact}` returns just `artifact_id` and
`latest_revision_id`. The service reads only the committed head. The
response has `Cache-Control: public, no-cache` and a strong ETag containing
the quoted revision ID. Revalidate with `If-None-Match` to receive an empty
`304 Not Modified` when the revision still matches. A missing artifact
returns 404. Preview and source requests still use `no-store`.

The viewer checks on entry and every 60 seconds with ±10% jitter while visible.
Window focus and tab visibility can bring a check forward once at least
15 seconds have elapsed since the last attempt. Hidden tabs schedule no new
checks. One request at a time has a five-second timeout. Consecutive failures
wait 2, 4, 8 and then 15 minutes, or longer when indicated by a valid
`Retry-After` delay or HTTP date. Focus and visibility honor that deadline.
These are viewer timings. Each check transfers only the two identities on a
changed response or an empty conditional 304. Publication content, diagram
assets and feedback are requested by their own deliberate actions.

### Conditional publication and uncertain outcomes

The REST metadata, publication and list results and the corresponding MCP
results add `artifact_id`, `revision_id`, and `source_sha256` to the existing
fields. Management REST GET, POST and PUT return the revision ETag. Pass that
tag or the public metadata tag in `If-Match` on PUT to require the same
latest revision. Multiple tags match any listed strong tag. `If-Match: *`
requires an existing artifact. A mismatch returns
`412 revision_precondition_failed` without appending a revision. The MCP
`update_artifact` tool accepts the unquoted `expected_revision_id` and
reports the same error code. If a ZIP or large text update requires REST,
the handoff carries the matching `if_match_header` to send on PUT.
Clients that omit the precondition continue to update serially, and the last
committed update becomes latest. A successful publication always allocates a
new revision ID, even when the bytes are identical.

A storage error during the head switch can return HTTP 500 or an MCP tool
error with code `publication_uncertain` and an `operation_id` containing the
proposed revision ID. Before retrying, pause mutations to the target and
reconcile after recovery if durability was uncertain. Compare the artifact ID
with the identity you intended to update. Read the operation ID at
`R/source` and verify its digest against the input. This checks committed
membership even if a different publication is already latest. If the ID is
absent after recovery, account for any deletion or slug reuse before deciding
whether to retry. A lost HTTP response may leave no operation ID and an equal
digest alone cannot identify a particular attempt. A retry is a new
publication with a new revision ID.

## Markdown API

Send `text/markdown` to the authenticated POST or PUT artifact endpoint to
publish a Markdown document. Bodies must be non-empty and no larger than 5 MiB.
Bodies must be valid UTF-8; otherwise the API returns `400 invalid_markdown`.
The stable public URL renders a GitHub-Flavored Markdown-style page with the
same Home/project navigation used by HTML previews, a responsive reading layout,
and a Rendered/Source disclosure. The source view is selectable and copyable;
the authenticated source endpoint preserves the exact original Markdown bytes.

Fenced Mermaid blocks render common flowchart, sequence, and class diagrams. Use
the `mermaid` language identifier:

````markdown
```mermaid
sequenceDiagram
    Agent->>AI Drop: Publish a document
    AI Drop-->>Agent: Return the public URL
```
````

AI Drop bundles Mermaid Tiny 12.2.0 locally, so diagram previews need no remote
scripts or assets. The vendored JavaScript is already minified; responses use
gzip when the client supports it (the bundle transfers at about 755 KB / 738
KiB), with an uncompressed identity response for clients that do not.
The renderer uses strict security settings for uploaded diagram text; malformed
or unsupported diagrams remain readable as source.
The vendored bundle's MIT license is in
[`internal/mdview/assets/MERMAID-LICENSE.txt`](../internal/mdview/assets/MERMAID-LICENSE.txt).

PlantUML class and sequence diagrams use `plantuml` or `puml` fenced blocks:

````markdown
```plantuml
@startuml
Alice -> Bob: Publish a document
Bob --> Alice: Return the public URL
@enduml
```
````

PlantUML is rendered in the browser with the official TeaVM engine from the
version-pinned MIT package `@plantuml/core@1.2026.9`. AIDrop bundles and serves
the renderer and its package assets locally, so PlantUML previews need no
third-party CDN or internet connection. The vendored TeaVM and Graphviz files
are already minified/precompiled; gzip transfer for the two largest runtime
files is about 1.12 MB for `plantuml.js` and 601 KB for `viz-global.js` (about
1.64 MiB together). The earlier 6.8 MiB figure covered the full uncompressed
PlantUML JavaScript package, including theme and sprite files; a normal page
loads the two main runtime files once. Diagram source is never sent to a
remote rendering service. Each Markdown page uses one sandboxed `allow-scripts`
renderer frame and initializes the runtime once; diagrams are sent to it one
at a time.
The restrictive policy permits local package scripts and inline SVG rendering
inside the isolated frame while denying network connections for diagram
content. Remote `!includeurl` resources are therefore unavailable. If the
parser or renderer fails, the original PlantUML source remains visible in the
Markdown preview. The source disclosure and authenticated source endpoint
continue to preserve the exact uploaded Markdown bytes. The bundled MIT
license and package version are recorded under
[`internal/mdview/assets/plantuml`](../internal/mdview/assets/plantuml/).
The public renderer response does not set `X-Frame-Options`, allowing this
isolated renderer to load inside the opaque Markdown preview. Its restrictive
Content Security Policy still denies network connections and remote includes.

Rendering sanitizes raw HTML and keeps dangerous links inert, so uploaded
markup is displayed as content rather than executed or navigated as active
content.

## ZIP website API

Send `application/zip` to the same authenticated POST and PUT artifact
endpoints to publish a static website. The archive must contain either a root
`index.html` or one common wrapper directory containing `index.html`; the
wrapper is removed when the site is published. The stable public URL opens the
entry point in a sandboxed preview with links back to the project and home
pages. Relative CSS, JavaScript, image, font, and nested paths continue to load
within the preview. The original archive remains available byte-for-byte through
the authenticated `GET /api/v1/projects/{project}/artifacts/{artifact}/source`
endpoint.

Extracted files can be fetched directly with the authenticated
`GET /api/v1/projects/{project}/artifacts/{artifact}/files/{path}` endpoint,
where `{path}` is the slash-separated path inside the published site. ZIP
archives are limited to 25 MiB compressed, 100 MiB extracted, and 1,000
entries. Paths may be at most 16 components deep, and both each file and the
archive as a whole may expand by no more than 100:1. Unsafe paths, symlinks,
non-regular entries, duplicate or case-conflicting paths, and file/directory
conflicts are rejected before publication. Limit failures return
`413 archive_limit_exceeded`; malformed or unsafe archives return
`400 invalid_archive`.

ZIP validation also rejects paths containing a `.git` component, `.env` files,
and `.env.*` files except the common `.env.example`, `.env.sample`,
`.env.template`, and `.env.dist` templates. It rejects recognizable private-key
filenames such as `id_rsa`, `id_ed25519`, `id_ecdsa`, `id_dsa`, `*.key`,
`*.pkey`, `*.priv`, and names containing `private` with a `.pem` extension;
public `.pub` keys and certificate `.pem` files remain allowed. This is a
filename-based safeguard, not a content scanner: it does not detect credentials
or other secrets embedded in HTML, Markdown, or arbitrary files, and custom
private-key filenames may not match these patterns.

HTML files served from a ZIP use an opaque sandbox without
`allow-same-origin`; assets receive a matching MIME type and
`X-Content-Type-Options: nosniff`. The retained revision preview adds the
`sandbox allow-scripts` policy and keeps the trusted shell at the top level.
Relative links stay within the pinned site when their resolved path remains
inside it, including links from nested pages back to its root. When publisher
CSP allows the service navigation bridge, a same-origin `/p/` link from the
preview is a shell suggestion and opens after confirmation.
The legacy direct embedded route retains
`allow-top-navigation-by-user-activation`. A leading `/` still refers to the
service origin root; use relative URLs for ZIP-internal links.
SVG, XHTML, and XML files receive a script-disabled CSP sandbox when served as
documents, including on public preview, embedded-content, and authenticated
extracted-file routes. Files without a recognized MIME type use
`application/octet-stream` and `Content-Disposition: attachment`, so direct
navigation downloads them instead of treating them as documents. Original ZIP
and source bytes are preserved. Revision-serving handlers should use the same
file-serving policy so the active-content boundary stays consistent.

## Project discovery and deletion

These authenticated endpoints expose the project namespace:

| Request | Success | Response or behavior |
| --- | --- | --- |
| `GET /api/v1/projects` | `200 OK` | JSON array of project slugs in stable sorted order |
| `GET /api/v1/projects/{project}/artifacts` | `200 OK` | JSON array of that project's artifact metadata, including project and artifact slugs, format, timestamps, size, and stable public URL |
| `DELETE /api/v1/projects/{project}?confirm={project}` | `204 No Content` | Delete the complete project namespace and all of its artifacts |

Project deletion is deliberately confirmed in the query string. The `confirm`
value must exactly equal the project slug, including case and punctuation;
missing or mismatched values make no change and return `400
confirmation_required` or `400 confirmation_mismatch`. Invalid slugs return
`400 invalid_slug`, an unknown project returns `404 not_found`, and all three
routes require the bearer token (`401 unauthorized` when it is missing or
invalid).

## Public browsing

The read-only public pages make published work discoverable without
authentication:

- `/` is a project index with links to each `/p/{project}/` page.
- `/p/{project}/` lists that project's artifacts with their format, modification
  time, and direct view links such as `/p/{project}/{artifact}/`. The default
  order is newest modification first; artifacts with the same modification time
  are ordered alphabetically by artifact slug.

Public catalog pages send `Cache-Control: no-store` so a cached index does not
hide newly published, updated, or deleted projects and artifacts.

When no projects exist, `/` shows a clear empty state. A project with no
artifacts shows an empty state on its project page; a missing project returns a
clear `404 not_found` page. The index, project listings, and Markdown views use
a consistent responsive reading layout with local styling. They remain
server-rendered and read-only, with no frontend framework or remote assets.
HTML and ZIP previews also include Home and project navigation around the
sandboxed content. Catalog values are escaped before rendering.

## Public feedback API

The public feedback API supports anonymous feedback reads, creation and replies
for current or retained artifact revisions. See the [feedback API guide](FEEDBACK_API.md)
for routes, schemas, limits, attribution, CORS, error handling and monitoring.
Feedback is public, comments are untrusted plain text, and anonymous writes can
cause spam, impersonation and disk growth. Publication, update, deletion,
moderation and all `/mcp` operations remain bearer-authenticated.

## MCP API

AI Drop exposes an authenticated Streamable HTTP MCP endpoint at `/mcp`. Use
the same `Authorization: Bearer $AIDROP_BEARER_TOKEN` header as the REST API.
Requests with an `Origin` header must either use a same-origin loopback address
or match an exact Origin in `AIDROP_ALLOWED_ORIGINS`. Native clients may omit
`Origin`. The same allowlist controls browser access to MCP and the REST
management API; public feedback routes use their route-specific policy in the
[feedback API guide](FEEDBACK_API.md). Management REST preflights allow `GET`,
`POST`, `PUT`, and `DELETE` with `Authorization`, `Content-Type` and `If-Match`.
Management REST exposes the `ETag` response header to allowed Origins. MCP
preflights allow Streamable HTTP `GET` and `POST` with the protocol version
header. Management REST requests still require the bearer token; CORS does not
provide authentication.

For browser clients using the public site `https://aidrop.example` through a
TLS-terminating reverse proxy, set the browser's public Origin before starting
or recreating the Compose service:

```sh
export AIDROP_ALLOWED_ORIGINS='https://aidrop.example'
docker compose up --build -d
```

Enter only Origins in the comma-separated list: scheme and host with an
optional port, without a path, query, or fragment. Unlisted external Origins
are rejected. Do not use `*`; allowed Origins do not replace bearer
authentication.

The endpoint provides these tools over the same repository operations as REST:

| Tool | Purpose |
| --- | --- |
| `publish_artifact` | Create an HTML or Markdown artifact inline and return metadata and its stable URL |
| `update_artifact` | Replace an existing inline HTML or Markdown artifact |
| `list_projects` | List project slugs |
| `list_artifacts` | List metadata for one project |
| `get_artifact` | Return artifact metadata and bounded inline text content |
| `read_artifact_file` | Read a bounded textual file from a ZIP site |
| `delete_artifact` | Delete one artifact |
| `delete_project` | Delete a project after exact slug confirmation |
| `feedback_summary` | Read source-free feedback counts for an artifact |
| `feedback_discover` | List compact attributed discussions with bounded previews, snapshot continuation and a completed-snapshot delta handoff cursor |
| `feedback_get_thread` | Read one source-free discussion with exact saved origin, bounded previews and REST comments continuation |
| `feedback_deltas` | Pull attributed body-free events through a fixed watermark and return an artifact-bound checkpoint after completion |
| `feedback_create` | Create public feedback through the authenticated management MCP channel |
| `feedback_reply` | Reply to public feedback through the authenticated management MCP channel |
| `feedback_moderate` | Resolve, reopen or delete a comment using the existing management authorization |

Feedback MCP results use the same storage and validation as REST, and their
input schemas reject unknown fields. Completed discovery results include an
artifact-bound cursor for the initial delta pull; completed delta pulls include
the checkpoint for the next pull. The bearer authorizes the MCP transport; it
does not verify the declared author identity. See the
[feedback API guide](FEEDBACK_API.md) for the discovery/delta contract,
bounded-read limits, continuation rules and error handling.

Projects are created implicitly: publishing the first artifact for a project
slug creates the project. Publish another artifact with the same project slug
and a different artifact slug to add a page. There is no separate
`create_project` tool.

The `url` returned by publishing and listing tools is the same path-relative
value described in [Sharing published artifact URLs](#sharing-published-artifact-urls).
Combine it with the MCP client's configured AIDrop base address before sending
the link to another agent or user.

Inline HTML and Markdown bodies, textual artifact sources, and textual ZIP file
reads are capped at 1 MiB. Use the authenticated REST endpoints when uploading
ZIP archives, transferring larger content, retrieving binary data, or fetching
the exact original source bytes: publish/update via the artifact routes,
`GET /api/v1/projects/{project}/artifacts/{artifact}/source` for source
downloads, and `GET /api/v1/projects/{project}/artifacts/{artifact}/files/{path}`
for extracted ZIP files.

Configure an MCP client's Streamable HTTP transport with the endpoint and
bearer header below (use the environment variable interpolation supported by
that client):

```json
{
  "url": "http://127.0.0.1:6420/mcp",
  "headers": {
    "Authorization": "Bearer $AIDROP_BEARER_TOKEN"
  }
}
```

### Codex CLI

Register the endpoint with Codex's bearer-token environment-variable support:

```sh
codex mcp add aidrop \
  --url http://127.0.0.1:6420/mcp \
  --bearer-token-env-var AIDROP_BEARER_TOKEN
```

Use the address reachable from Codex; replace `127.0.0.1` when Codex runs on
another machine. The token must be exported in the environment of the Codex
process that connects to MCP. A shell startup file only helps when that shell
launches Codex, and changing it does not update an already-running process.
Restart Codex after changing its environment or MCP configuration.

If Codex cannot inherit the token, `http_headers_helper` can run a local
command for a locally connected HTTP MCP server. The command prints a JSON
object of HTTP headers. Have it read the token from a protected file and emit
an `Authorization` header; keep the token itself out of `config.toml`. See the
[Codex configuration reference](https://developers.openai.com/codex/config-reference).

An agent can call the tools with JSON arguments such as these:

```json
{"project":"demo","artifact":"notes","format":"text/markdown","source":"# First draft\n"}
{"project":"demo","artifact":"notes"}
{"project":"demo"}
{"project":"demo","confirm":"demo"}
```

Use these with `publish_artifact`, `get_artifact`, `list_artifacts`, and
`delete_project` respectively. `delete_project.confirm` must exactly match the
project slug. Browser clients can use the same `AIDROP_ALLOWED_ORIGINS`
configuration for MCP and REST through a TLS-terminating reverse proxy. CORS
preflights allow MCP `GET` and `POST` with `Authorization`, `Content-Type`, and
`MCP-Protocol-Version` headers. Native clients may omit `Origin`.

## Container deployment

After a GitHub release is published and its GHCR package is public, start the prebuilt image with its named persistent volume:

```sh
export AIDROP_BEARER_TOKEN="$(openssl rand -hex 32)"
docker compose --file compose.ghcr.yaml up -d
```

Compose publishes the service on host loopback port `6420` by default. Set
`AIDROP_PORT` to change the host port or `AIDROP_BIND_ADDRESS` to change the
host interface. The container listens on `0.0.0.0:6420` and stores artifacts
in the `aidrop-data` volume. Keep this volume attached to one service writer;
do not run multiple replicas against the same data directory. The image runs
as UID/GID `10001`; a new named volume inherits the writable `/data` ownership.

The Compose file defaults to `latest`. Pin a specific release by setting
`AIDROP_VERSION=1.2.3` (without the `v` prefix). Pull again after a release to
update a running installation on the same storage schema. For legacy data,
follow the [offline upgrade and rollback runbook](VOLUME_UPGRADE.md) before
starting a v2 image.

```sh
AIDROP_VERSION=1.2.3 docker compose --file compose.ghcr.yaml pull
AIDROP_VERSION=1.2.3 docker compose --file compose.ghcr.yaml up -d
```

### Release and package access

The release workflow publishes a multi-platform image to
`ghcr.io/nsenica/aidrop`. Release tag `v1.2.3` produces image tags `1.2.3`,
`1.2`, `1`, and `latest` for stable releases.

To publish an image, create a GitHub Release from a semantic version tag such
as `v1.2.3`. The release workflow runs `go test ./...` and `go test -race
./...` before building `linux/amd64` and `linux/arm64` images and pushing the
version tags. No registry secret is needed; the workflow uses its repository-
scoped `GITHUB_TOKEN` with package write permission.

The first published package may be private by default. After it appears under
the repository’s Packages, set its visibility to Public in the package
settings so users can pull without logging in. GitHub does not allow changing
a public package back to private.

### Build from source

For development, build from this checkout instead of pulling an image:

```sh
export AIDROP_BEARER_TOKEN='choose-a-secret-value'
docker compose up --build -d
```

Place any external reverse proxy in front of AI Drop and terminate TLS there.
The service does not configure TLS, DNS, or proxy rules. Run
`sh scripts/container-smoke.sh` to build the image, recreate a temporary
service, verify persistence across container recreation, and check that failed
uploads and replacements leave the service ready for valid operations. The
smoke check requires Docker, `curl`, and `AIDROP_BEARER_TOKEN`; it removes its
temporary Compose project and volume when it exits.

### Reverse proxy and TLS boundary

Terminate TLS at an external reverse proxy and keep the AIDrop container port
private to that proxy or a trusted local network. Preserve the `Host` and
`Authorization` headers so same-origin checks and bearer authentication work.
For browser clients, set `AIDROP_ALLOWED_ORIGINS` to the exact public browser
Origins as described above; the proxy does not need to pass forwarded scheme
headers for Origin validation. Pass `OPTIONS` requests through to AI Drop and
avoid adding wildcard CORS headers at the proxy.
AI Drop does not configure TLS, certificates, DNS, forwarded-header trust, or
proxy access controls. Keep HTTPS enabled for public traffic and do not expose
the unauthenticated artifact source or management API through a proxy rule that
removes authentication.

### Backup and restore

The named `aidrop-data` volume contains the complete storage catalog, schema
and artifact payloads. Stop the writer before taking a full-volume backup.
Follow the [backup and restore procedure](VOLUME_UPGRADE.md) to verify the
archive and restore into a separate volume. Use a binary that matches the
backup's storage schema.

### Limits, browser behavior, and versioning

REST HTML and Markdown bodies are limited to 5 MiB. ZIP uploads are limited to
25 MiB compressed, 100 MiB extracted, 1,000 entries, 16 path components, and a
100:1 expansion ratio per file and for the archive. MCP inline text is limited
to 1 MiB; larger and binary transfers use the REST routes. These bounds limit
individual uploads and inline responses, not total volume size.

HTML and ZIP content displayed in the retained review shell runs with
`Content-Security-Policy: sandbox allow-scripts` and without
`allow-same-origin`. The legacy direct embedded route retains
`allow-top-navigation-by-user-activation`. AIDrop cross-artifact links shown
by the review shell require confirmation before changing the displayed
artifact. Fragment and ordinary relative links stay within the pinned preview
when they resolve inside it.
Markdown is rendered with raw HTML sanitized and dangerous links disabled.
The revision-bound Markdown child response also carries `sandbox allow-scripts`
and `frame-ancestors 'self'`, so a direct request has the same opaque origin as
the embedded child while the trusted shell can still frame it. Local Mermaid
and PlantUML rendering and server-validated Markdown coordinates remain
available under that policy.
This keeps published content isolated from the AI Drop management origin;
pages that require same-origin browser APIs will not work as ordinary
unrestricted sites.

An artifact slug names one current publication. PUT advances latest and keeps
the stable public URL and creation time. See [Public revisions and update
checks](#public-revisions-and-update-checks) for retained history and opt-in
publication preconditions.
