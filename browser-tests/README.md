# AI Drop browser qualification

This package runs a repeatable Chromium suite against the actual Go service binary built from `cmd/aidrop`. It creates isolated temporary storage, uses a test-only bearer token, publishes deterministic HTML, ZIP, and Markdown fixtures through the management API, and then exercises public, embedded, and authenticated serving routes.

The suite checks the documented active-content boundary:

- GET and HEAD MIME, `nosniff`, CSP sandbox, attachment, cache, CORS, and exact-byte behavior for SVG, XHTML, XML, unknown files, extracted files, and source downloads.
- Direct HTML navigation, the trusted viewer iframe, and opener navigation with opaque origins and protected trusted-shell DOM.
- Blocked document scripts, supported HTML and ZIP module execution, SVG images, nested and cross-artifact navigation, form and popup restrictions, and local Mermaid and PlantUML rendering.

## Run locally

From the repository root:

```sh
cd browser-tests
npm ci --offline
GOCACHE=/tmp/aidrop-go-build-cache CHROME_BIN=/opt/playwright-browsers/chromium-1247/chrome-linux64/chrome npm test
```

`CHROME_BIN` may point to another Chromium or Chrome executable. The default is the pinned browser path shown above. The test process creates and cleans up its own temporary service directory and binds the service to `127.0.0.1:17420`; override the port, data directory, or test token with `AIDROP_TEST_PORT`, `AIDROP_TEST_DATA_DIR`, or `AIDROP_TEST_TOKEN` when needed. A caller-supplied data directory is left in place.

The run prints the exact Chromium version and writes `test-results/browser-evidence.json`. This candidate exercises Chromium only. Firefox and WebKit are recorded as unavailable because no corresponding browser binaries are provisioned in the qualification environment. Playwright JSON output and traces are written below `test-results/` and are ignored by this package. When Chromium reports `location.origin` for a sandboxed document, the suite records the browser value and verifies the effective boundary through blocked parent/opener DOM and storage access; those enforcement checks are the browser-observable security invariant.

The suite stops the Go process before removing its own temporary directory. If `AIDROP_TEST_DATA_DIR` is supplied, the suite treats it as caller-owned and leaves it in place.

The suite is intentionally separate from the Go test suite. Run both from the repository root before handoff:

```sh
GOCACHE=/tmp/aidrop-go-build-cache go test ./...
GOCACHE=/tmp/aidrop-go-build-cache go test -race ./...
```
