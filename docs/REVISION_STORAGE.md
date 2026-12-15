# Revision storage development contract

The service opens v2 storage with `storage.OpenV2`. Upgrade a legacy volume
using the [offline upgrade and rollback runbook](VOLUME_UPGRADE.md). AID-26.5
owns public revision URLs and revision identity in REST and MCP.

## Namespace and ownership

The top-level `projects` file stores the v2 schema version and readiness. It
also blocks the old service opener, which requires a directory there. Before
recovery, startup verifies the marker and requires a complete catalog. The
migration records the stopped legacy catalog digest in the marker and
publishes the ready state only after the imported catalog is durable and
verified. Keep the schema file and the separate v2 namespace together in all
backups and mounts.

```text
v2/projects/<project>/<artifact>/
    head.json
    indexes/<revision-id>.json
    revisions/<revision-id>/
        revision.json
        source
        site/<normalized-file-path>       (ZIP only)
    feedback-v1.json                      (committed feedback, when present)
    .feedback-v1-<stage-id>               (staged feedback, if present)
    .head-<revision-id>                    (staged head, if present)
v2/projects/<project>/.project/           (empty directory recording project presence)
```

Deleted namespaces move to a sibling `.delete-<operation-id>` directory
inside `projects/` for a project or inside the project for an artifact.

The repository takes a nonblocking exclusive advisory lock on the stable
data directory before reading the schema or validating the catalog. A second
v2 opener or migration gets `ErrVolumeInUse`. Keep the mounted data
directory and its inode in place while it is open. The lock is for cooperating processes on a local filesystem.
`Close` waits for in-flight calls before releasing ownership. The catalog
lock is always taken before an artifact lock. Artifact operations use shared
catalog ownership, and catalog scans take exclusive ownership. A holder can
publish to distinct artifacts concurrently.

## Publication and reads

1. Under the artifact write lock, read the current head and its index. An
   absent head permits creation. Replacement keeps the artifact ID and
   creation time and advances the modification time. Each attempt allocates
   a fresh revision ID, even when the source bytes are identical.
2. For the first publication or a replacement of an older P02 head, write
   and sync the staged head and sync its containing directory before writing
   the candidate payload or index. The staged name identifies the candidate
   if a process exits before switching the head.
3. Write and sync the exact upload, the extracted ZIP files and directories,
   and an immutable manifest. The manifest contains the publication metadata,
   artifact and revision IDs, source SHA-256, and the normalized served ZIP
   file paths with size and SHA-256. The original archive preserves its
   central-directory metadata and is returned byte for byte as the source.
4. Write and sync a new immutable index with the full ordered membership.
   The new revision ID also names this index generation. Sync the revision
   and index directory entries and the ancestor links into the catalog.
5. If the head has yet to be staged, write and sync it now. Rename the staged
   head to `head.json`, then sync the containing directory before returning
   success.

The small head identifies the artifact and latest revision, which selects the
sole authoritative index. Newly written heads include `index_sha256`, the
SHA-256 of the exact selected index bytes. Storage reads validate the selected
index and its recorded digest before selecting a manifest. The pinned APIs
require a revision ID and return an error for an unknown revision. ZIP file
reads require manifest membership, and source and file reads check the size
and SHA-256 of returned bytes. Metadata reads can inspect the manifest without
opening those files.
Latest storage adapters retain the legacy byte return types and add publication
identity to v2 metadata.
`CreateRevision` and `ReplaceRevision` return the transaction's own identity
at success so a concurrent write cannot change the result being reported.

Reads copy the bytes before releasing their locks and returning to the caller.
REST/MCP serialize their results after storage returns. An optional write
precondition compares the expected revision with the committed head while the
artifact write lock is held, before the transaction stages any files.
The [public metadata route](REFERENCE.md#public-revisions-and-update-checks)
validates the head fields without reading the revision index, manifest or
payload. Pinned reads still verify index membership and manifest identity.
The public revision routes expose retained history until explicit deletion.
Anyone with a revision URL can read it regardless of `noindex`.

## Failure and recovery boundaries

Before the head rename is attempted, the old head remains authoritative.
Cleanup is best-effort and targets only this attempt's new files. A failed
create can leave staging evidence or empty directories with no catalog visibility.
A head rename error or a directory sync error after rename returns
`UncertainPublicationError`. Its operation ID is the proposed revision ID.
The transaction keeps the candidate revision, index and any remaining staged head for
reconciliation. Check that ID against the authoritative index, including after
reopen when durability was uncertain. A visible head can select the complete
candidate after a rename even if the caller received an error at the final sync.
Retrying publication is a new attempt with a new ID.

Under the volume lock, startup validates the entire active catalog before
reclaiming any files. It checks each head and selected index, each retained
manifest and the size and SHA-256 of each retained source. For each ZIP
revision, the extracted tree and manifest must agree on every file path,
and the files must be regular files with the recorded sizes and digests.
Standalone revisions must have no extracted site. This check also applies
to existing P02 volumes and requires no change to the stored format. A
broken committed reference or disagreement aborts the open and preserves
recovery evidence throughout the catalog. Recover from a verified backup
when authority or committed bytes are lost. The active head alone selects
the index, including after an uncertain publication.

Once validation passes, startup syncs the directories that hold the observed
heads and deletion renames before removing unreachable files. It reclaims
generated staged heads and feedback files, unreferenced revision directories,
obsolete generated indexes and deletion tombstones. An artifact with no head qualifies for
reclamation only if its candidate state can be accounted for by matching
staged-head names. Candidate directories are synced before their staging
evidence is removed. An older interrupted P02 create that left a payload or
index without this evidence is ambiguous. Startup reports corruption and
preserves the files for operator inspection.

A P02 head can lack `index_sha256`. For these heads, recovery checks that
surviving older index generations agree with the corresponding ordered
prefixes of the selected index. It keeps those generations as evidence and
requires matching staging evidence for generated state outside the selected
index. Contradictions or unexplained generated state abort startup before
cleanup. If both an older revision and its index evidence are already gone,
the P02 head has no checksum that can independently attest to its original
membership. The next successful replacement writes a head with the digest.

## Explicit deletion and reconciliation

Artifact deletion takes the artifact write lock. Project deletion requires
exact slug confirmation and takes the catalog lock exclusively. The
operation renames the entire directory within its parent, removing all
revision, review and ancillary files inside it from the active namespace at
once. It confirms deletion after syncing the parent. Physical removal and its
follow-up sync are best-effort. If cleanup fails, the app logs the failure and
startup can retry from the hidden namespace. Confirmed deletes stay outside
the catalog throughout cleanup. A request that had already copied its bytes
can still finish after a delete.

Before renaming an artifact for deletion, the repository creates the empty
`.project` marker if needed and syncs the project directory. A failure at this
step leaves the artifact active and the deletion can be retried. The marker
keeps an empty project visible until explicit project deletion. A project
directory left by an interrupted first publication stays hidden until a
publication commits.

A rename or commit sync error returns `UncertainDeletionError` with the
requested scope, operation ID and, for an artifact, its original artifact ID.
The v2 REST adapter reports HTTP 500 with code `deletion_uncertain`. MCP
returns the same code in a tool error. Both include `operation_id` and `artifact_id`
for artifact deletion. The renamed bytes, if visible, are left intact until a
successful durability sync. The operation ID identifies a possible tombstone
in the target's parent while it exists.

Reconcile after a successful reopen with mutations to the target paused.
Use `ListRevisionIDs` and `GetRevisionMetadata` to check active membership
and identity. If the original identity is still active, the deletion can
be retried while the target remains quiescent. If the original is absent
or the slug points at a new artifact ID, the original is unavailable. A
project has no persistent ID. When a project slug may already have been
reused, check the original artifact IDs against the current catalog before
choosing whether to issue another project deletion. This process establishes
present storage state. Operation IDs serve as diagnostic identifiers until
the corresponding tombstones are reclaimed.

Feedback lives inside the artifact directory and shares namespace deletion.
Every new feedback access checks the expected artifact identity. Recreating a
slug creates an empty feedback history under a fresh artifact ID. Copies
already read by an in-flight caller reflect the snapshot that caller opened.

Deletion covers active serving storage. Backups, external caches, downloaded
files and other copies follow their own retention policies. Restoring a
pre-delete backup can restore the deleted bytes. Directory removal also
provides no physical erasure guarantee.

## Feedback records and writes

`feedback-v1.json` is the authoritative snapshot for an artifact. Its absence
means empty feedback on a pre-P07 artifact. Recovery leaves an existing
`review.json` opaque. A feedback mutation takes the catalog read lock and the
artifact write lock in that order. Publication and artifact deletion take the
same locks, and project deletion takes the catalog write lock. Storage
releases those locks before adapters encode a response.

Create checks the expected artifact and retained revision. Replies inherit the
thread's originating revision and context, even after republishing. A
successful mutation appends one event, advances the snapshot watermark and
increments that thread's version. Events record the state and version at the
time of the action. A resolved thread still accepts replies and retains its
state until reopened. `ReadFeedback` gives adapters a consistent view by
sequence. Events carry attribution and context even with the body omitted,
and the comment ID looks up the attributed detail. Public routes, browser
profile persistence and cursor encoding are downstream work.

Adapters generate 16 cryptographically random bytes for each new operation
and encode them as 32 lowercase hex characters. Retry using the same operation
ID and input. Storage binds each ID once per artifact to a versioned digest of
the originating revision, action and target, original anchor, body,
moderation precondition, supplied attribution and server channel. Omitted
and blank identity fields have the same retry meaning. Explicit values such
as `Anonymous` and `unknown` remain distinct from omitted values. On replay,
storage compares the original intent before applying current preconditions
or filling identity defaults. A changed intent gets a generic conflict. A
match returns the original comment ID, participant ID and event, including
the original state and version.

Names, kinds and IDs are declared public labels and confer no privilege or
verified authorship. Participants can reuse a returned ID with an editable
name and kind in a browser profile or agent configuration. Each comment
captures its own values, including comments from authenticated MCP. Names
allow 128 Unicode scalars and 512 UTF-8 bytes. IDs allow up to 128 ASCII
letters, digits or `._:-` characters. Kinds are `human`, `agent` or
`unknown`. Blank fields independently use `Anonymous`, `unknown` and a
generated 128-bit participant ID. Whitespace-only names and ASCII
space/tab/CR/LF-only IDs and kinds count as blank. Adapters escape names,
comments and hints as text. Storage limits comment bodies to 4 KiB and
combined anchor text fields to 2 KiB. Strict input structs reject client
verification and channel fields. The trusted adapter chooses `web`, `rest`
or `management_mcp`.

### Context and verification

- `revision_only` attaches to the retained revision and makes no selection
  claim.
- `live_hint` carries a quote and optional path or DOM hint for HTML or ZIP.
  The Comments shell sends only a deliberately entered quote. It is explicitly
  unverified and `live_page_verified` is false. Storage
  neither searches for matches nor resolves child paths to establish
  provenance.
- `markdown_source` checks the pinned SHA-256, UTF-8 byte boundaries and exact
  original quote using [the Markdown coordinate validator](MARKDOWN_COORDINATES.md).
  `markdown_rendered` validates against the stored Markdown's rendered
  projection and returns contributing byte ranges. Contributions may skip
  syntax and are separate from exact source quote spans.
- `stored_projection` returns `ErrStoredProjectionUnavailable` without a
  write until the trusted AID-26.15 validator is available. That validator
  must check the retained revision and file, digest, mapping version, offset
  units, coordinates and quote. Verified stored-file provenance describes
  the stored file. The active nested page stays unverified.

### Moderation, durability and recovery

Resolve, reopen and comment deletion require the existing management
authorization at the adapter and the expected thread version in storage. The
declared author fields never authorize moderation. Comment deletion preserves
the original comment ID, attribution, context and event sequence as a
tombstone. It removes the body and its retry digest from the authoritative
snapshot and appends a deletion event so consumers beyond the original
sequence still see the change. Surviving replies stay attached to their
original thread. A retry of the retired operation returns unavailable.
Redaction applies to the committed snapshot. Backup copies and abandoned
stages may retain prior bytes until their own cleanup.

Storage writes and syncs a unique stage beside the snapshot, renames it over
the snapshot and syncs the artifact directory. A stage-write error leaves
the prior snapshot authoritative. A rename-attempt or directory sync error
returns `UncertainFeedbackError` with that operation ID. A matching replay
confirms directory durability before acknowledging either a live result or
a retired outcome. Startup validates the snapshot schema, artifact identity,
retained revision references, context relationships, thread and event
sequences, and operation links before reclaiming anything in the catalog.
It syncs all observed authority directories before removing generated
stages. Stages are never promoted to committed feedback.

## Growth and measured costs

Storage grows with every source, extracted ZIP tree, manifest and feedback
record.
There is no cumulative quota, retention limit, deduplication, or automatic
pruning. The next publication needs free space for its complete payload and
index before it can commit. Disk pressure leaves existing history in place.

Each index read or rewrite processes the full list of retained revisions.
The serialized index uses 67 bytes of fixed overhead plus 35 bytes per
revision. Index generations accumulate between successful recovery runs.
Ten thousand generations for a single artifact contain about 1.75 GB of
index JSON before filesystem overhead. Startup reclaims obsolete generations
after validation while preserving every committed payload.

Measured on Linux/amd64, Go 1.27.1, Intel i5-8500T on a tmpfs test directory.
Times are ranges from three runs. Decode uses an in-memory JSON buffer and
validates index membership structure. The write measurement marshals one
record, writes and syncs the file, syncs its directory, and removes the test
file. This measures metadata work, with deployment-volume latency and
end-to-end publication outside the measurement.

| Record | Count | JSON size | Decode or decode and validate | Encode, write and sync |
| --- | ---: | ---: | ---: | ---: |
| Revision index | 100 revisions | 3,567 B | 24–32 µs | 43–45 µs |
| Revision index | 1,000 revisions | 35,067 B | 253–295 µs | 127–141 µs |
| Revision index | 10,000 revisions | 350,067 B | 2.58–2.70 ms | 0.93–1.02 ms |

The feedback benchmark uses the committed schema with one thread per 20
comments, 240-byte comment bodies, one event and one retry digest per
comment. Decode reads and validates the on-disk snapshot. Mutation measures
a complete new write, including the existing snapshot read, rename, and
file and directory sync. The distinct-artifact benchmark runs four
mutations concurrently against four separate 10,000-comment artifacts.
Runtime allocations are per operation, with one four-mutation batch counting
as one operation in the distinct-artifact case. Startup processes one
decoded feedback snapshot at a time. Mutations can overlap across distinct
artifacts, so their working memory adds up. These measurements use tmpfs,
and deployment-volume latency depends on its filesystem and storage.

| Existing comments | Snapshot bytes | Read and validate | Full mutation | Read allocation | Mutation allocation |
| ---: | ---: | ---: | ---: | ---: | ---: |
| 0 | 0 | 4.5–5.9 µs | 181–199 µs | 688–689 B, 7 allocs | 14.9–19.0 kB, 107–165 allocs |
| 100 | 70,902 | 0.72–0.80 ms | 1.18–1.21 ms | 418–419 kB, 678–681 allocs | 565–595 kB, 886–897 allocs |
| 10,000 | 7,118,403 | 72–79 ms | 112–116 ms | 37.1 MB, 64,720–64,721 allocs | 78.1–86.4 MB, 75,379–75,393 allocs |

Four concurrent mutations averaged 160–182 ms per batch across the three
runs and allocated about 346 MB per batch. The isolated benchmark process
peaked at 223,988 KiB RSS, including fixture setup and the Go runtime.

```sh
go test ./internal/storage -run '^$' -bench '^BenchmarkFeedback' -benchtime=10x -benchmem -count=3
```
