#!/usr/bin/env python3
"""Exercise offline migration and rollback on disposable roots."""

import contextlib
import hashlib
import http.client
import io
import json
import os
from pathlib import Path
import socket
import subprocess
import sys
import tempfile
import time
import zipfile


TOKEN = "migration-fixture-token"
API = "/api/v1/projects"
ARTIFACTS = f"{API}/fixture/artifacts"
ENTRY = b'<!doctype html><link rel="stylesheet" href="assets/nested/site.css">'
CSS = b"body { color: red; }\r\n"
ASSET = b"\x00\x01\xff\0"
HISTORICAL_PATH = "assets/map.key"
HISTORICAL_ASSET = b"fictional lookup table\r\n"
IMPORT = ["migrate", "-source"]
PRE_POLICY = "f7b694ccb4117e138e5f23029979bd23bba6981c"
LEGACY = "558cdd32fb4dd9a054b6cf36585153a0c8a392ac"


def request(port, method, path, status, body=None, content_type=None):
    connection = http.client.HTTPConnection("127.0.0.1", port, timeout=2)
    headers = {"Authorization": f"Bearer {TOKEN}"} if path.startswith(API) else {}
    if content_type:
        headers["Content-Type"] = content_type
    try:
        connection.request(method, path, body=body, headers=headers)
        response = connection.getresponse()
        data = response.read()
        assert response.status == status, (method, path, response.status, data[:400])
        return data
    finally:
        connection.close()


def service_env(root, port):
    return {
        "AIDROP_DATA_DIR": str(root),
        "AIDROP_LISTEN_ADDR": f"127.0.0.1:{port}",
        "AIDROP_BEARER_TOKEN": TOKEN,
    }


@contextlib.contextmanager
def serve(binary, root, port):
    with subprocess.Popen([binary], env=service_env(root, port),
                          stdout=subprocess.PIPE, stderr=subprocess.STDOUT) as process:
        try:
            deadline = time.monotonic() + 10
            while time.monotonic() < deadline and process.poll() is None:
                try:
                    request(port, "GET", "/healthz", 200)
                except OSError:
                    time.sleep(0.05)
                    continue
                break
            else:
                raise RuntimeError(f"server failed to become ready on {root}")
            yield
        finally:
            if process.poll() is None:
                process.terminate()
            try:
                output, _ = process.communicate(timeout=10)
            except subprocess.TimeoutExpired:
                process.kill()
                process.communicate()
                raise
            assert process.returncode == 0, output.decode()


def command(args, expected_error=None, env=None):
    result = subprocess.run(args, env=env, stdout=subprocess.PIPE,
                            stderr=subprocess.STDOUT, timeout=20)
    output = result.stdout.decode()
    if expected_error is None:
        assert result.returncode == 0, output
    else:
        assert result.returncode != 0 and expected_error in output, output


def archive(destination, source):
    command(["tar", "-czf", destination, "-C", source, "."])


def restore(archive_path, destination):
    command(["tar", "-xzf", archive_path, "-C", destination])


def snapshot(root):
    return {
        str(path.relative_to(root)): (
            path.stat().st_mode,
            hashlib.sha256(path.read_bytes()).hexdigest() if path.is_file() else None,
        )
        for path in root.rglob("*")
    }


def package_site(files):
    stream = io.BytesIO()
    with zipfile.ZipFile(stream, "w", zipfile.ZIP_DEFLATED) as archive_file:
        # Exercise removal of an enclosing ZIP directory and exact binary bytes.
        for path, body in files.items():
            archive_file.writestr(f"package/{path}", body)
        archive_file.comment = b"archive metadata that must survive unchanged"
    return stream.getvalue()


def run(root, pre_policy, old, new, port):
    legacy, upgraded, rolled_back, restored_v2 = [
        root / name for name in ("legacy", "v2", "rolled-back", "restored-v2")
    ]
    for directory in (legacy, upgraded, rolled_back, restored_v2):
        directory.mkdir()
    historical_entry = b"<!doctype html><h1>Historical ZIP</h1>\r\n"
    historical = package_site({"index.html": historical_entry, HISTORICAL_PATH: HISTORICAL_ASSET})
    publications = {
        "page": ("text/html", b"<!doctype html><h1>current page</h1>\r\n"),
        "notes": ("text/markdown", "# Café\r\n\r\nCurrent notes.\r\n".encode()),
        "site": ("application/zip", package_site({
            "index.html": ENTRY,
            "assets/nested/site.css": CSS,
            "assets/nested/data.bin": ASSET,
        })),
        "historical": ("application/zip", historical),
    }
    with serve(pre_policy, legacy, port):
        created = json.loads(request(port, "POST", f"{ARTIFACTS}/historical", 201,
                                     historical, "application/zip"))

    def verify_upload_policy():
        for method, slug in (("POST", "rejected"), ("PUT", "historical")):
            response = request(port, method, f"{ARTIFACTS}/{slug}", 400, historical, "application/zip")
            assert json.loads(response)["code"] == "invalid_archive"
        request(port, "GET", f"{ARTIFACTS}/rejected", 404)

    with serve(old, legacy, port):
        request(port, "POST", f"{API}/empty/artifacts/removed", 201, b"temporary", "text/html")
        request(port, "DELETE", f"{API}/empty/artifacts/removed", 204)
        request(port, "POST", f"{ARTIFACTS}/page", 201, b"old page", "text/html")
        for slug, (media, body) in publications.items():
            if slug == "historical":
                continue
            method, status = ("PUT", 200) if slug == "page" else ("POST", 201)
            request(port, method, f"{ARTIFACTS}/{slug}", status, body, media)
        verify_upload_policy()
        metadata = {slug: json.loads(request(port, "GET", f"{ARTIFACTS}/{slug}", 200))
                    for slug in publications}
        assert metadata["historical"] == created
        public_entry = request(port, "GET", "/_aidrop/content/fixture/site/", 200)
        assert metadata["page"]["modified_at"] != metadata["page"]["created_at"]

    def verify_service(revision_storage=False):
        assert json.loads(request(port, "GET", API, 200)) == ["empty", "fixture"]
        assert json.loads(request(port, "GET", f"{API}/empty/artifacts", 200)) == []
        for slug, (_, body) in publications.items():
            actual = json.loads(request(port, "GET", f"{ARTIFACTS}/{slug}", 200))
            if revision_storage:
                artifact_id = actual.pop("artifact_id")
                revision_id = actual.pop("revision_id")
                assert actual.pop("source_sha256") == hashlib.sha256(body).hexdigest()
                identity = json.loads(request(port, "GET", f"/_aidrop/meta/fixture/{slug}", 200))
                assert identity == {"artifact_id": artifact_id, "latest_revision_id": revision_id}
                pinned = f"/_aidrop/revisions/fixture/{slug}/{revision_id}"
                assert request(port, "GET", f"{pinned}/source", 200) == body
                request(port, "GET", f"{pinned}/preview/", 200)
            assert actual == metadata[slug]
            assert request(port, "GET", f"{ARTIFACTS}/{slug}/source", 200) == body
            request(port, "GET", metadata[slug]["url"], 200)
        assert metadata["site"]["entry_point"] == "index.html"
        assert request(port, "GET", "/_aidrop/content/fixture/site/", 200) == public_entry
        assert request(port, "GET", f"{ARTIFACTS}/site/files/index.html", 200) == ENTRY
        assert request(port, "GET", "/p/fixture/site/assets/nested/site.css", 200) == CSS
        assert request(port, "GET", f"{ARTIFACTS}/site/files/assets/nested/data.bin", 200) == ASSET
        assert b"Caf" in request(port, "GET", "/p/fixture/notes/", 200)
        assert metadata["historical"]["entry_point"] == "index.html"
        assert request(port, "GET", f"{ARTIFACTS}/historical/files/index.html", 200) == historical_entry
        assert request(port, "GET", f"/p/fixture/historical/{HISTORICAL_PATH}", 200) == HISTORICAL_ASSET

    with serve(old, legacy, port):
        verify_service()

    # Legacy recovery would remove this unreachable payload. Migration must leave it untouched.
    stale = legacy / "projects/fixture/page/payloads/.stage-fixture"
    stale.mkdir()
    (stale / "source").write_bytes(b"uncommitted")
    original_tree = snapshot(legacy)
    legacy_backup = root / "legacy.tar.gz"
    archive(legacy_backup, legacy)
    backup_digest = hashlib.sha256(legacy_backup.read_bytes()).digest()

    command([new], "Migrate legacy volumes", service_env(legacy, port))
    assert snapshot(legacy) == original_tree

    migrate = [new, *IMPORT, legacy, "-destination", upgraded]
    command(migrate)

    # Corrupt copies so that neither the input nor backup used for cutover is changed.
    for name in ("missing-source", "bad-zip", "bad-historical-asset"):
        corrupt, target = root / name, root / (name + "-target")
        corrupt.mkdir()
        target.mkdir()
        restore(legacy_backup, corrupt)
        slug = "historical" if name == "bad-historical-asset" else "site"
        artifact = corrupt / "projects/fixture" / slug
        payload_id = json.loads((artifact / "metadata.json").read_bytes())["payload_id"]
        payload = artifact / "payloads" / payload_id
        expected_error = "corrupt"
        if name == "missing-source":
            (payload / "source").unlink()
        elif name == "bad-zip":
            (payload / "source").write_bytes(b"\0" * len(publications["site"][1]))
        else:
            (payload / "site" / HISTORICAL_PATH).write_bytes(b"x" * len(HISTORICAL_ASSET))
            expected_error = f"verify site file {HISTORICAL_PATH}:"
        broken_tree = snapshot(corrupt)
        command([new, *IMPORT, corrupt, "-destination", target], expected_error)
        assert snapshot(corrupt) == broken_tree and not snapshot(target)
    print("PASS: corrupt source and ZIP fixtures rejected without changing either root")

    upgraded_tree = snapshot(upgraded)
    command(migrate)
    assert snapshot(upgraded) == upgraded_tree
    revision_dirs = upgraded / "v2/projects/fixture"
    for slug in publications:
        directory = revision_dirs / slug
        head = json.loads((directory / "head.json").read_bytes())
        revision_id = head["latest_revision_id"]
        index = json.loads((directory / "indexes" / (revision_id + ".json")).read_bytes())
        assert index["revision_ids"] == [revision_id]
    assert snapshot(legacy) == original_tree

    command([old], "create projects directory", service_env(upgraded, port))
    assert snapshot(upgraded) == upgraded_tree
    with serve(new, upgraded, port):
        verify_upload_policy()
        verify_service(revision_storage=True)
        command(migrate, "already has a writer")
    assert snapshot(upgraded) == upgraded_tree
    print("PASS: old binary isolated, same-address cutover preserves all formats, URLs, metadata and empty project")
    print("PASS: committed pre-policy ZIP preserved byte-for-byte, new uploads still rejected")

    v2_backup = root / "upgraded.tar.gz"
    archive(v2_backup, upgraded)
    restore(v2_backup, restored_v2)
    assert snapshot(restored_v2) == snapshot(upgraded)
    with serve(new, restored_v2, port):
        verify_service(revision_storage=True)

    restore(legacy_backup, rolled_back)
    assert snapshot(rolled_back) == original_tree
    with serve(old, rolled_back, port):
        verify_service()
    assert snapshot(legacy) == original_tree
    assert hashlib.sha256(legacy_backup.read_bytes()).digest() == backup_digest
    print("PASS: complete v2 backup and restore, legacy rollback from untouched backup")


if __name__ == "__main__":
    if len(sys.argv) != 4:
        sys.exit(f"Usage: {sys.argv[0]} PRE_POLICY_BINARY LEGACY_BINARY CANDIDATE_BINARY\n"
                 f"Fixture sources: pre-policy {PRE_POLICY}, legacy baseline {LEGACY}")
    with socket.socket() as reservation:
        reservation.bind(("127.0.0.1", 0))
        port = reservation.getsockname()[1]
    with tempfile.TemporaryDirectory(prefix="aidrop-migration-") as directory:
        binaries = [Path(argument).resolve() for argument in sys.argv[1:]]
        run(Path(directory), *binaries, port)
