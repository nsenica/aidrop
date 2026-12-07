# Revision storage development contract

AID-26.2 implements the publication transaction on fresh v2 volumes via
`storage.OpenV2`. The service still opens legacy storage under
`<data-dir>/projects`. AID-26.3 owns complete recovery and deletion,
AID-26.4 owns offline migration, and AID-26.5 owns public revision URLs
and revision identity in REST and MCP. The storage API reports v2 deletion
as unavailable until that transaction is implemented.

## Namespace and ownership

An existing local data directory contains the separate v2 namespace.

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
```

The repository takes a nonblocking exclusive advisory lock on the stable
`v2` directory before opening and validating the catalog. A second opener
gets `ErrVolumeInUse`. Keep the namespace and its directory inode in place
while it is open. The lock is for cooperating processes on a local filesystem.
`Close` waits for in-flight calls before releasing ownership. The catalog
lock is always taken before an artifact lock. Artifact operations use shared
catalog ownership, and catalog scans take exclusive ownership. A holder can
publish to distinct artifacts concurrently.

## Publication and reads

1. Under the artifact write lock, read the current head and its index. An
   absent head permits creation. Replacement keeps the artifact ID and
   creation time and advances the modification time. Each attempt allocates
   a fresh revision ID, even when the source bytes are identical.
2. Write and sync the exact upload, the extracted ZIP files and directories,
   and an immutable manifest. The manifest contains the publication metadata,
   artifact and revision IDs, source SHA-256, and the normalized served ZIP
   file paths with size and SHA-256. The original archive preserves its
   central-directory metadata and is returned byte for byte as the source.
3. Write and sync a new immutable index with the full ordered membership.
   The new revision ID also names this index generation. Sync the revision
   and index directory entries and the ancestor links into the catalog.
4. Write and sync a temporary head. Rename it over `head.json`, then sync
   the containing directory before returning success.

The small head identifies the artifact and latest revision, which selects the
sole authoritative index. An ID in an old index, a directory name, or a staged
head confers no membership. All storage reads resolve a head and validate its
index before selecting a manifest. The pinned APIs require a revision ID and
return an error for an unknown revision. ZIP file reads require manifest
membership, and source and file reads check the size and SHA-256 of returned
bytes. Metadata reads can inspect the manifest without opening those files.
Latest storage adapters retain the legacy metadata and byte return types.
`CreateRevision` and `ReplaceRevision` return the transaction's own identity
at success so a concurrent write cannot change the result being reported.

Reads copy the bytes before releasing their locks and returning to the caller.
REST/MCP serialize their results after storage returns. Public history is the
intended contract for later serving, and every committed revision remains
readable until explicit artifact deletion. Revision URLs and `noindex` do not
provide privacy. Decide whether an upload can remain publicly readable before
publishing it.

## Failure and recovery boundaries

Before the head rename is attempted, the old head remains authoritative.
Cleanup is best-effort and targets only this attempt's new files. A failed
create can leave empty scaffold directories, which have no catalog visibility.
A head rename error or a directory sync error after rename returns
`UncertainPublicationError`. Its operation ID is the proposed revision ID.
Keep the candidate revision, index and any remaining staged head for
reconciliation. Check that ID against the authoritative index, including after
reopen when durability was uncertain. A visible head can select the complete
candidate after a rename even if the caller received an error at the final sync.
Retrying publication is a new attempt with a new ID.

P02 startup validates heads and their selected indexes without reclaiming
files. P03 must validate every referenced manifest and payload before
classifying any staged files or indexes as reclaimable. Preserve evidence
when references are missing or corrupt. Every revision reachable from the
current index is committed, including revisions older than the latest.
AID-26.3 also owns tombstones, durable deletion and removal of the review
snapshot with the rest of the artifact.

## Growth and measured costs

Storage grows with every source, every extracted ZIP tree, and their manifests.
There is no cumulative quota, retention limit, deduplication, or automatic
pruning. The next publication needs free space for its complete payload and
index before it can commit. Disk pressure leaves existing history in place.

Each index read or rewrite processes the full list of retained revisions.
The serialized index uses 67 bytes of fixed overhead plus 35 bytes per
revision. Keeping every generation during P02 adds quadratic temporary
metadata growth. Ten thousand generations for a single artifact contain
about 1.75 GB of index JSON before filesystem overhead. AID-26.3 can reclaim
obsolete index generations after validating the live authority, while
preserving every committed payload.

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
