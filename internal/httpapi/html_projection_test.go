//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package httpapi

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"aidrop/internal/config"
	"aidrop/internal/htmlprojection"
	"aidrop/internal/storage"
	"aidrop/internal/zipsite"
)

func TestHTMLProjectionAgainstLiveZIPRevisions(t *testing.T) {
	r, server := startHTMLProjectionService(t)
	const entry = "nested/page.html"
	const rawModule = "import version from './version.mjs'; document.querySelector('p').textContent = version;"
	const csp = "default-src 'none'; script-src 'none'"
	makeSite := func(label string) ([]byte, []byte, []byte) {
		root := []byte(fmt.Sprintf(`<!doctype html><html><head><meta charset="utf-8"></head>
<body><p><a href="nested/page.html">Read %s</a></p><script type="module" src="js/app.mjs"></script></body></html>`, label))
		prose := []byte(fmt.Sprintf(`<!doctype html><html><head><meta http-equiv="Content-Security-Policy" content="%s">
<link rel="stylesheet" href="../styles/main.css"></head><body><p>%s café <em>😀</em> &amp; source.</p>
<script type="module" src="../js/app.mjs"></script></body></html>`, csp, label))
		version := []byte(fmt.Sprintf("export default '%s';", label))
		return makeTestZIP(t, map[string][]byte{
			"wrapped/index.html": root, "wrapped/" + entry: prose,
			"wrapped/styles/main.css": []byte("p { color: black; }"),
			"wrapped/js/app.mjs":      []byte(rawModule), "wrapped/js/version.mjs": version,
		}), prose, version
	}

	firstZIP, firstRaw, firstModule := makeSite("Original")
	first := publishHTMLTestZIP(t, server, http.MethodPost, firstZIP, http.StatusCreated)
	ref := htmlTestRef(first)
	p, err := r.LoadHTMLProjection(t.Context(), ref, entry)
	if err != nil {
		t.Fatal(err)
	}
	const quote = "Original café \U0001f600 & source."
	if p.ArtifactID != first.ArtifactID || p.RevisionID != first.RevisionID || p.Path != entry ||
		p.SHA256 != fmt.Sprintf("%x", sha256.Sum256(firstRaw)) || len(p.Blocks) != 1 || p.Blocks[0].Text != quote {
		t.Fatalf("incorrect projection provenance or contents: %+v", p)
	}
	pick := htmlprojection.Selection{File: p.File, Version: p.Version, Units: p.Units, Start: p.Blocks[0].Start, End: p.Blocks[0].End, Quote: quote}
	verified, err := r.ValidateHTMLSelection(t.Context(), ref, pick)
	if err != nil || len(verified.Contributions) != 3 || verified.ExactRawQuote != nil {
		t.Fatalf("first validation = %+v, %v", verified, err)
	}

	secondZIP, secondRaw, _ := makeSite("New")
	second := publishHTMLTestZIP(t, server, http.MethodPut, secondZIP, http.StatusOK)
	if second.ArtifactID != first.ArtifactID || second.RevisionID == first.RevisionID {
		t.Fatalf("replacement identities: first %+v, second %+v", first, second)
	}
	updated, err := r.LoadHTMLProjection(t.Context(), htmlTestRef(second), entry)
	if err != nil || updated.SHA256 != fmt.Sprintf("%x", sha256.Sum256(secondRaw)) || updated.RevisionID != second.RevisionID ||
		len(updated.Blocks) != 1 || updated.Blocks[0].Text != "New café \U0001f600 & source." {
		t.Fatalf("updated projection = %+v, %v", updated, err)
	}
	old, err := r.ValidateHTMLSelection(t.Context(), ref, pick)
	if err != nil || !reflect.DeepEqual(old, verified) {
		t.Fatalf("original validation after publication = %+v, %v", old, err)
	}
	if _, err := r.ValidateHTMLSelection(t.Context(), htmlTestRef(second), pick); !errors.Is(err, htmlprojection.ErrSelection) {
		t.Fatalf("wrong-revision selection returned %v", err)
	}
	match, err := r.FindHTMLCandidates(t.Context(), ref, storage.HTMLCandidateQuery{Quote: quote})
	if err != nil || match.Status != storage.HTMLCandidateUnique || !match.Complete ||
		len(match.Matches) != 1 || !reflect.DeepEqual(match.Matches[0], verified) {
		t.Fatalf("original candidate recovery = %+v, %v", match, err)
	}
	span := verified.Contributions[0]
	excerpt, err := r.ReadHTMLSource(t.Context(), ref, entry, p.SHA256, int64(span.Start), span.End-span.Start)
	if err != nil || !bytes.Equal(excerpt.Bytes, firstRaw[span.Start:span.End]) {
		t.Fatalf("original excerpt = %+v, %v", excerpt, err)
	}

	prefix := revisionURL(first)
	source, headers := htmlTestHTTP(t, server, http.MethodGet, prefix+"/source", nil, http.StatusOK)
	if !bytes.Equal(source, firstZIP) || headers.Get("X-AI-Drop-Source-SHA256") != fmt.Sprintf("%x", sha256.Sum256(firstZIP)) ||
		headers.Get("Content-Security-Policy") != "sandbox" || headers.Get("Content-Disposition") != "attachment" {
		t.Fatalf("source changed or lost download policy: %v", headers)
	}
	file, headers := htmlTestHTTP(t, server, http.MethodGet, prefix+"/files/"+entry, nil, http.StatusOK)
	if !bytes.Equal(file, firstRaw) || headers.Get("X-AI-Drop-File-SHA256") != p.SHA256 {
		t.Fatalf("raw file changed or lost digest: %s %v", file, headers)
	}
	preview, headers := htmlTestHTTP(t, server, http.MethodGet, prefix+"/content/"+entry, nil, http.StatusOK)
	if !bytes.Contains(preview, []byte(csp)) || headers.Get("Content-Security-Policy") !=
		"sandbox allow-scripts; base-uri 'none'" || !bytes.Contains(preview, []byte(`data-aidrop-review-bridge`)) ||
		headers.Get("X-AI-Drop-Revision-ID") != first.RevisionID {
		t.Fatalf("preview policy or revision changed: %s %v", preview, headers)
	}
	module, headers := htmlTestHTTP(t, server, http.MethodGet, prefix+"/content/js/app.mjs", nil, http.StatusOK)
	if string(module) != rawModule || headers.Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("relative module = %s %v", module, headers)
	}
	relativeImport, _ := htmlTestHTTP(t, server, http.MethodGet, prefix+"/content/js/version.mjs", nil, http.StatusOK)
	asset, _ := htmlTestHTTP(t, server, http.MethodGet, prefix+"/content/styles/main.css", nil, http.StatusOK)
	if !bytes.Equal(relativeImport, firstModule) || string(asset) != "p { color: black; }" {
		t.Fatalf("pinned module or CSS changed: %s / %s", relativeImport, asset)
	}
}

func TestHTMLProjectionWorkLimitsAgainstUploadedZIP(t *testing.T) {
	r, server := startHTMLProjectionService(t)
	files := map[string][]byte{
		"index.html":  []byte("<p>needle</p>"),
		"large.html":  []byte("<p>" + strings.Repeat("x", htmlprojection.MaxFileBytes) + "</p>"),
		"blocks.html": []byte(strings.Repeat("<p>block</p>", 1200)),
	}
	for i := range 60 {
		files[fmt.Sprintf("page-%02d.html", i)] = []byte("<p>other</p>")
	}
	archive := makeHTMLTestStoreZIP(t, files)
	identity := publishHTMLTestZIP(t, server, http.MethodPost, archive, http.StatusCreated)
	ref := htmlTestRef(identity)
	page, err := r.ListHTMLFiles(t.Context(), ref, nil)
	if err != nil || len(page.Files) != 50 || page.After == nil {
		t.Fatalf("uploaded discovery = %d, %v, %v", len(page.Files), page.After, err)
	}
	for _, path := range []string{"large.html", "blocks.html"} {
		if _, err := r.LoadHTMLProjection(t.Context(), ref, path); !errors.Is(err, htmlprojection.ErrLimit) {
			t.Fatalf("uploaded %s limit = %v", path, err)
		}
	}
	found, err := r.FindHTMLCandidates(t.Context(), ref, storage.HTMLCandidateQuery{Quote: "needle"})
	if err != nil || found.Status != storage.HTMLCandidateIncomplete || found.Complete || len(found.Matches) != 1 ||
		found.Continuation == nil || found.FirstGap == nil || found.FirstGap.Reason != "file_work_limit" {
		t.Fatalf("work-limited uploaded candidate = %+v, %v", found, err)
	}
	for i := range zipsite.MaxEntries {
		files[fmt.Sprintf("over/%04d.txt", i)] = []byte("small")
	}
	publishHTMLTestZIP(t, server, http.MethodPut, makeHTMLTestStoreZIP(t, files), http.StatusRequestEntityTooLarge)
	latest, err := r.GetLatestIdentity(ref.Project, ref.Artifact)
	if err != nil || latest.LatestRevisionID != ref.RevisionID {
		t.Fatalf("invalid oversized ZIP altered latest: %+v, %v", latest, err)
	}
}

func startHTMLProjectionService(t *testing.T) (*storage.Repository, *httptest.Server) {
	t.Helper()
	r, err := storage.OpenV2(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	server := httptest.NewServer(NewHandler(config.Config{BearerToken: "fixture-token"}, r))
	server.Client().Timeout = 2 * time.Minute
	t.Cleanup(server.Close)
	return r, server
}

func publishHTMLTestZIP(t *testing.T, server *httptest.Server, method string, zip []byte, status int) storage.Metadata {
	t.Helper()
	body, _ := htmlTestHTTP(t, server, method, "/api/v1/projects/demo/artifacts/site", zip, status)
	var identity storage.Metadata
	if status < 300 {
		if err := json.Unmarshal(body, &identity); err != nil {
			t.Fatalf("decode publication metadata: %v", err)
		}
	}
	return identity
}

func htmlTestHTTP(t *testing.T, server *httptest.Server, method, path string, body []byte, status int) ([]byte, http.Header) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, server.URL+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if method != http.MethodGet {
		req.Header.Set("Authorization", "Bearer fixture-token")
		req.Header.Set("Content-Type", "application/zip")
	}
	response, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	contents, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != status {
		t.Fatalf("%s %s: %d %v %s", method, path, response.StatusCode, err, contents)
	}
	return contents, response.Header
}

func htmlTestRef(m storage.Metadata) storage.HTMLRevision {
	return storage.HTMLRevision{Project: m.Project, Artifact: m.Artifact, ArtifactID: m.ArtifactID, RevisionID: m.RevisionID}
}

func makeHTMLTestStoreZIP(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var archive bytes.Buffer
	zw := zip.NewWriter(&archive)
	for path, contents := range files {
		entry, err := zw.CreateHeader(&zip.FileHeader{Name: path, Method: zip.Store})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write(contents); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return archive.Bytes()
}
