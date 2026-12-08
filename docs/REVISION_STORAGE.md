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
    review.json                           (reserved for AID-26.6)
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
generated staged heads, unreferenced revision directories, obsolete generated
indexes and deletion tombstones. An artifact with no head qualifies for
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

All feedback state for an artifact, including snapshots, caches, event
streams and retry records, must live beneath its artifact directory. Future
feedback operations must check the expected artifact identity and committed
revision membership while holding the existing catalog and artifact locks,
before reading or mutating state. Replies, retries, cursors and cached
results referring to old identities must become unavailable after deletion,
even when the slugs are reused. AID-26.6 and AID-26.7 own those live
contracts and comment-level moderation.

Deletion covers active serving storage. Backups, external caches, downloaded
files and other copies follow their own retention policies. Restoring a
pre-delete backup can restore the deleted bytes. Directory removal also
provides no physical erasure guarantee.

## Growth and measured costs

Storage grows with every source, every extracted ZIP tree, and their manifests.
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
| Projected review snapshot | 100 comments | 64,029 B | 0.30–0.34 ms | 0.22–0.24 ms |
| Projected review snapshot | 1,000 comments | 640,930 B | 3.0–6.1 ms | 3.4–5.6 ms |
| Projected review snapshot | 10,000 comments | 6,418,931 B | 38.6–55.3 ms | 29.0–38.6 ms |

The projected snapshot fixture includes 240 bytes of comment text, declared
author and revision fields, one event and one retry record per comment. Its
costs describe the synthetic accumulated state. Production schema, validation,
atomic replacement and disk performance remain for the feedback work.

```sh
go test ./internal/storage -run '^$' \
  -bench 'Benchmark(RevisionIndex|ProjectedReviewSnapshot)$' -benchtime=250ms -count=3
```
