# AI Drop browser qualification

This package runs a repeatable Chromium suite against the actual Go service binary built from `cmd/aidrop`. It creates isolated temporary storage, uses a test-only bearer token, publishes deterministic HTML, ZIP, and Markdown fixtures through the management API, and then exercises public, embedded, and authenticated serving routes.

The suite checks the documented active-content boundary:

- GET and HEAD MIME, `nosniff`, CSP sandbox, attachment, cache, CORS, and exact-byte behavior for SVG, XHTML, XML, unknown files, extracted files, and source downloads.
- Direct HTML navigation, the trusted viewer iframe, and opener navigation with opaque origins and protected trusted-shell DOM.
- Blocked document scripts, supported HTML and ZIP module execution, SVG images, nested and cross-artifact navigation, form and popup restrictions, and local Mermaid and PlantUML rendering.
- Revision pinning across publication, including nested browser history, a ZIP module graph, exact source and extracted file digests, derived preview headers, conditional metadata, concurrent updates, and stale URLs after delete and recreate.

## Run locally

From the repository root:

```sh
cd browser-tests
npm ci
GOCACHE=/tmp/aidrop-go-build-cache CHROME_BIN=/opt/playwright-browsers/chromium-1247/chrome-linux64/chrome npm test
```

`npm ci` uses the npm registry and verifies the lockfile against downloaded package bytes. Use `npm ci --offline` only when the npm cache already contains every locked tarball; an offline install is not evidence of a clean dependency install.

`CHROME_BIN` may point to another Chromium or Chrome executable. The default is the pinned browser path shown above. The test process creates and cleans up its own temporary service directory and binds the service to `127.0.0.1:17420`; override the port, data directory, or test token with `AIDROP_TEST_PORT`, `AIDROP_TEST_DATA_DIR`, or `AIDROP_TEST_TOKEN` when needed. A caller-supplied data directory is left in place.

Run `npm test -- revisions.spec.js` to exercise just the revision routes against the built service. Use a disposable data directory for each run. The separate [volume upgrade qualification](../docs/VOLUME_UPGRADE.md#repeat-the-disposable-qualification) verifies revision reads after offline migration, restart and backup restore.

The run prints the exact Chromium version and writes `test-results/browser-evidence.json`. This candidate exercises Chromium only. Firefox and WebKit are recorded as unavailable because no corresponding browser binaries are provisioned in the qualification environment. Playwright JSON output and traces are written below `test-results/` and are ignored by this package. The evidence records each observed `location.origin` by fixture and browsing context; that string is informational and is not treated as proof of an opaque origin. The isolation assertions instead verify that unsandboxed trusted parents and openers cannot read sandboxed document DOM or access its storage. CSP-free controls prove that SVG and XHTML fixture scripts are executable when the response sandbox is removed. The XML fixture is generic XML whose script element is natively inert, so it is used only to demonstrate native inertness without CSP and sandbox origin isolation with CSP.

The suite stops the Go process before removing its own temporary directory. If `AIDROP_TEST_DATA_DIR` is supplied, the suite treats it as caller-owned and leaves it in place.

The suite is intentionally separate from the Go test suite. Run both from the repository root before handoff:

```sh
GOCACHE=/tmp/aidrop-go-build-cache go test ./...
GOCACHE=/tmp/aidrop-go-build-cache go test -race ./...
```
