# Offline legacy volume upgrade and rollback

Use this procedure on disposable fixtures to qualify an upgrade. A real
installation rehearsal or live migration requires the separate AID-26.14
operator decision.

The import preserves each project's slug, including empty projects, and
each current artifact's slug, public URL, creation and modification times,
format, ZIP entry point, exact uploaded source and extracted file bytes. The
imported version is the first retained revision. Older overwritten or deleted
legacy versions are unavailable. Legacy standalone HTML and Markdown have
size metadata but no stored checksum before import. ZIP validation compares
the archive with the saved extracted tree, including file membership and bytes.
An already committed ZIP can contain filenames that today's upload policy
rejects. The offline import preserves those files after validating the archive
structure, resource limits and saved tree. The filename policy still applies
to new ZIP uploads and replacements.

## Prepare and back up

1. Record the pinned legacy binary or image, the complete legacy data volume,
   the service configuration and the intended public host. Keep the legacy
   binary available for rollback. Stop the service and keep every writer
   stopped through backup, import and volume switch. In Compose, use
   `docker compose stop aidrop` with the installation's usual files and
   project name. Use read-only mounts for the source and retained backup
   wherever possible.
2. Provision an empty destination on a local filesystem with directory fsync
   and advisory locks. Give the service user write access. Keep the legacy
   root, destination and backup on separate paths, with no nesting or aliases.
   Have a separate empty root available for a restore check.
3. Back up the entire stopped data root. Include hidden files and directories,
   catalog metadata, raw uploads and extracted files. Include the top-level
   `projects` schema marker when backing up v2. Save deployment settings and
   secrets through their existing protected backup paths.

   On a host with directory mounts, these commands assume `legacy` points to
   the stopped root, `backup` names a new archive outside all data roots, and
   `restore_dir` names an empty restore-test directory.

   ```sh
   tar -czf "$backup" -C "$legacy" .
   sha256sum "$backup" > "$backup.sha256"
   sha256sum -c "$backup.sha256"
   tar -xzf "$backup" -C "$restore_dir"
   diff -r "$legacy" "$restore_dir"
   ```

   For Docker named volumes, `legacy_image` is the pinned legacy image and
   `restore_volume` is a new, empty volume. Save the archive on the host.

   ```sh
   docker run --rm --network none --entrypoint tar \
     --mount "type=volume,source=$legacy_volume,target=/data,readonly" \
     "$legacy_image" -czf - -C /data . > "$backup"
   sha256sum "$backup" > "$backup.sha256"
   sha256sum -c "$backup.sha256"
   docker run --rm -i --network none --entrypoint tar \
     --mount "type=volume,source=$restore_volume,target=/data" \
     "$legacy_image" -xzf - -C /data < "$backup"
   ```

   Verify ownership and access on the restored root and perform a test start
   with the matching legacy image and an isolated listen address. Confirm
   the catalog, public preview and authenticated source downloads. Store
   the archive and checksum outside the deployment host.

4. Account for space and inodes before proceeding. Measure the legacy tree
   using `du -sh` and check destination and backup capacity with `df -h`
   and `df -i`. Keep room for the original, a complete backup, the complete
   v2 destination and the separate restore-test copy. Plan for the destination
   to hold every current source **plus** every extracted ZIP file and its
   metadata, with room for staging, filesystem overhead and subsequent
   publications. Budget for an uncompressed full copy when estimating backup
   space. Keeping the separate roots on one filesystem means their usage adds
   together.

## Import and switch

For directory mounts, run the new binary with the stopped legacy root and the
separate existing destination directory.

```sh
aidrop migrate -source "$legacy" -destination "$destination"
```

For Docker named volumes, set `candidate_image` to the pinned new image,
`legacy_volume` to the identified existing volume, and `destination_volume`
to a newly created volume with the image's writable `/data` ownership. Use
the whole legacy volume at `/legacy` and the whole destination at `/data`.

```sh
docker run --rm --network none \
  --mount "type=volume,source=$legacy_volume,target=/legacy,readonly" \
  --mount "type=volume,source=$destination_volume,target=/data" \
  "$candidate_image" migrate -source /legacy -destination /data
```

After a successful import, keep the same external host and route configuration
and change only the AI Drop binary/image and its attached data root. For a
native service, set `AIDROP_DATA_DIR` to the destination. For Compose, point the
`aidrop-data` volume definition at the destination using `name:` and
`external: true`, keep the mount at `/data`, and pin the candidate image.
Use the normal service command to start it. Check `/healthz`, confirm the
catalog including empty projects, compare representative metadata and raw
downloads with the recorded legacy results, and exercise a ZIP entry point
and nested asset. Keep the original and backup available until the upgrade
is accepted.

If the command fails or the process is interrupted, keep both writers stopped
and rerun the same migration with the same legacy snapshot and destination.
Resolve any space or inode shortage first. The destination stays unavailable
to the service until the migration commits its ready marker. A retry validates
and reuses already committed first revisions. If a replacement source is
necessary, preserve the failed destination for investigation and use a new
empty destination. Keep the version marker and the entire `v2` subtree
together at the configured data root.

## Roll back or restore

Stop the new service and retain its complete v2 root. To roll back, reattach
the original legacy root to the pinned legacy binary. Alternatively, verify
the checksum and extract the complete legacy backup into a new empty volume.
Check ownership, attach that restored root to the legacy binary, then verify
health, catalog, public URLs and source bytes before reopening access. The
contents available after rollback are those of the selected legacy root or
backup at its snapshot point. Any new v2 publications remain in the retained
v2 root.

Use the same stopped-writer, full-root backup and fresh-root restore procedure
for v2 volumes. Open a restored v2 backup with the v2 binary, which validates
the schema and committed revisions before serving. The legacy binary rejects
the whole v2 root at its top-level marker. AID-26.12 qualifies restoration of
later feedback state, including its artifact and revision associations.

## Repeat the disposable qualification

From the repository, run the storage interruption and ENOSPC tests, then build
the pre-policy fixture binary, the published legacy baseline and the candidate.
The integration probe uses Python 3, `tar` and a loopback listener. Set
`TMPDIR` to a disposable directory with enough free space for both builds
and fixtures if the system temp directory is small.

```sh
go test ./internal/storage -run 'Test(Migration|V2Schema)' -count=1 -v
fixture_dir=$(mktemp -d)
mkdir "$fixture_dir/pre-policy-source" "$fixture_dir/legacy-source"
git archive f7b694ccb4117e138e5f23029979bd23bba6981c > "$fixture_dir/pre-policy-source.tar"
tar -xf "$fixture_dir/pre-policy-source.tar" -C "$fixture_dir/pre-policy-source"
go -C "$fixture_dir/pre-policy-source" build -o "$fixture_dir/pre-policy-aidrop" ./cmd/aidrop
git archive 558cdd32fb4dd9a054b6cf36585153a0c8a392ac > "$fixture_dir/legacy-source.tar"
tar -xf "$fixture_dir/legacy-source.tar" -C "$fixture_dir/legacy-source"
go -C "$fixture_dir/legacy-source" build -o "$fixture_dir/legacy-aidrop" ./cmd/aidrop
go build -o "$fixture_dir/candidate-aidrop" ./cmd/aidrop
python3 scripts/qualify-migration.py "$fixture_dir/pre-policy-aidrop" \
  "$fixture_dir/legacy-aidrop" "$fixture_dir/candidate-aidrop"
```

The interruption test exits its child process mid-publication. The disk-full
test injects the filesystem's ENOSPC error at the second source write. The
binary probe switches data roots on the same local address and restores both
complete backups into independent directories. It imports a ZIP committed by
the pre-policy binary and checks that both the legacy baseline and the candidate
reject new uploads of that same ZIP.
