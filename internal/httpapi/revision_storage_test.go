//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"aidrop/internal/config"
	"aidrop/internal/storage"
)

func TestLegacyEmbeddedContentErrorsWithV2Storage(t *testing.T) {
	root := t.TempDir()
	repository, err := storage.OpenV2(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := repository.Close(); err != nil {
			t.Error(err)
		}
	})
	const token = "test-token"
	handler := NewHandler(config.Config{BearerToken: token}, repository)
	publish := func(artifact string, format storage.Format, body []byte) storage.Metadata {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/projects/demo/artifacts/"+artifact, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", string(format))
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		if response.Code != http.StatusCreated {
			t.Fatalf("POST %s = %d, %s", artifact, response.Code, response.Body)
		}
		var metadata storage.Metadata
		if err := json.Unmarshal(response.Body.Bytes(), &metadata); err != nil {
			t.Fatal(err)
		}
		return metadata
	}
	publish("html", storage.FormatHTML, []byte("<h1>HTML</h1>"))
	notes := publish("notes", storage.FormatMarkdown, []byte("# Notes\n"))
	publish("site", storage.FormatZIP, makeTestZIP(t, map[string][]byte{"index.html": []byte("<h1>ZIP</h1>")}))

	check := func(path, message string) {
		t.Helper()
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/_aidrop/content/demo/"+path, nil))
		var body map[string]string
		if response.Code != http.StatusNotFound || json.Unmarshal(response.Body.Bytes(), &body) != nil ||
			len(body) != 2 || body["code"] != "not_found" || body["message"] != message {
			t.Errorf("GET %s = %d, %s, want 404 not_found with message %q", path, response.Code, response.Body, message)
		}
	}
	check("html/style.css", "route not found")
	check("notes/style.css", "route not found")
	check("notes/", "route not found")
	check("missing/", "artifact not found")
	check("missing/style.css", "artifact not found")
	check("site/missing.css", "artifact not found")

	source := filepath.Join(root, "v2", "projects", "demo", "notes", "revisions", notes.RevisionID, "source")
	if err := os.Remove(source); err != nil {
		t.Fatal(err)
	}
	check("notes/", "route not found")
}

func TestSharedReviewShellPinsMarkdownAndServesStoredText(t *testing.T) {
	root := t.TempDir()
	repository, err := storage.OpenV2(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := repository.Close(); err != nil {
			t.Error(err)
		}
	})
	handler := NewHandler(config.Config{BearerToken: "review-test-token"}, repository)

	publish := func(path, contentType string, body []byte, method string) storage.Metadata {
		t.Helper()
		response := performRequest(handler, method, path, "review-test-token", contentType, body)
		wantStatus := http.StatusCreated
		if method == http.MethodPut {
			wantStatus = http.StatusOK
		}
		var metadata storage.Metadata
		if response.Code != wantStatus || json.Unmarshal(response.Body.Bytes(), &metadata) != nil || metadata.RevisionID == "" {
			t.Fatalf("%s %s = %d, %s", method, path, response.Code, response.Body)
		}
		return metadata
	}
	markdownPath := "/api/v1/projects/demo/artifacts/notes"
	markdownFirst := publish(markdownPath, string(storage.FormatMarkdown), []byte("# Revision one\n\nCafé is ready.\n"), http.MethodPost)
	markdownShell := performRequest(handler, http.MethodGet, markdownFirst.PublicURL, "", "", nil)
	selectionFrame := regexp.MustCompile(`src="` + regexp.QuoteMeta(revisionURL(markdownFirst)) + `/content/#aidrop-review-selection-([a-f0-9]{32})"`).FindStringSubmatch(markdownShell.Body.String())
	if markdownShell.Code != http.StatusOK || !strings.Contains(markdownShell.Body.String(), `data-revision-id="`+markdownFirst.RevisionID+`"`) ||
		len(selectionFrame) != 2 || !strings.Contains(markdownShell.Body.String(), `data-selection-token="`+selectionFrame[1]+`"`) ||
		!strings.Contains(markdownShell.Body.String(), `sandbox="allow-scripts"`) ||
		!strings.Contains(markdownShell.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Fatalf("Markdown review shell = %d, %v, %s", markdownShell.Code, markdownShell.Header(), markdownShell.Body)
	}
	markdownChild := performRequest(handler, http.MethodGet, revisionURL(markdownFirst)+"/content/", "", "", nil)
	markdownChildPolicy := markdownChild.Header().Get("Content-Security-Policy")
	markdownChildHead := performRequest(handler, http.MethodHead, revisionURL(markdownFirst)+"/content/", "", "", nil)
	if markdownChild.Code != http.StatusOK || !strings.Contains(markdownChildPolicy, "frame-ancestors 'self'") ||
		!strings.Contains(markdownChildPolicy, "sandbox allow-scripts") || strings.Contains(markdownChildPolicy, "allow-same-origin") ||
		!strings.Contains(markdownChild.Body.String(), `id="markdown-coordinate-manifest"`) ||
		!strings.Contains(markdownChild.Body.String(), "Revision one") {
		t.Fatalf("revision-bound Markdown child = %d, %v, %s", markdownChild.Code, markdownChild.Header(), markdownChild.Body)
	}
	if markdownChildHead.Code != http.StatusOK || markdownChildHead.Body.Len() != 0 ||
		markdownChildHead.Header().Get("Content-Security-Policy") != markdownChildPolicy {
		t.Fatalf("revision-bound Markdown HEAD = %d, %v, body length %d", markdownChildHead.Code, markdownChildHead.Header(), markdownChildHead.Body.Len())
	}
	markdownSecond := publish(markdownPath, string(storage.FormatMarkdown), []byte("# Revision two\n"), http.MethodPut)
	latestMarkdownShell := performRequest(handler, http.MethodGet, markdownFirst.PublicURL, "", "", nil)
	oldMarkdownChild := performRequest(handler, http.MethodGet, revisionURL(markdownFirst)+"/content/", "", "", nil)
	if latestMarkdownShell.Code != http.StatusOK || !strings.Contains(latestMarkdownShell.Body.String(), `data-revision-id="`+markdownSecond.RevisionID+`"`) ||
		oldMarkdownChild.Code != http.StatusOK || !strings.Contains(oldMarkdownChild.Body.String(), "Revision one") || strings.Contains(oldMarkdownChild.Body.String(), "Revision two") {
		t.Fatalf("Markdown shell did not select latest while preserving old revision: shell=%d old=%d", latestMarkdownShell.Code, oldMarkdownChild.Code)
	}

	const sitePath = "/api/v1/projects/demo/artifacts/site"
	firstHTML := []byte(`<!doctype html><html><head><meta http-equiv="Content-Security-Policy" content="default-src 'none'; script-src 'none'"></head><body><h1>Stored heading</h1><p>Stored café text.</p><script>do not import this</script></body></html>`)
	firstZIP := makeTestZIP(t, map[string][]byte{
		"index.html":         firstHTML,
		"nested/review.html": []byte(`<p>Another independently chosen file.</p>`),
	})
	first := publish(sitePath, string(storage.FormatZIP), firstZIP, http.MethodPost)
	firstShell := performRequest(handler, http.MethodGet, first.PublicURL, "", "", nil)
	if firstShell.Code != http.StatusOK || !strings.Contains(firstShell.Body.String(), `data-artifact-id="`+first.ArtifactID+`"`) ||
		!strings.Contains(firstShell.Body.String(), `data-revision-id="`+first.RevisionID+`"`) ||
		!strings.Contains(firstShell.Body.String(), `src="`+revisionURL(first)+`/content/"`) ||
		!strings.Contains(firstShell.Body.String(), `sandbox="allow-scripts"`) {
		t.Fatalf("ZIP review shell = %d, %v, %s", firstShell.Code, firstShell.Header(), firstShell.Body)
	}
	child := performRequest(handler, http.MethodGet, revisionURL(first)+"/content/", "", "", nil)
	if child.Code != http.StatusOK || child.Header().Get("Content-Security-Policy") != "sandbox allow-scripts; base-uri 'none'" ||
		!strings.Contains(child.Body.String(), `data-aidrop-review-bridge`) ||
		!strings.Contains(child.Body.String(), `content="default-src 'none'; script-src 'none'"`) {
		t.Fatalf("ZIP child policy or publisher CSP changed: %d, %v, %s", child.Code, child.Header(), child.Body)
	}
	list := performRequest(handler, http.MethodGet, revisionURL(first)+"/review/stored-projection-v1", "", "", nil)
	var files storage.HTMLFilePage
	if list.Code != http.StatusOK || json.Unmarshal(list.Body.Bytes(), &files) != nil || len(files.Files) != 2 || files.Files[0].Path != "index.html" ||
		list.Header().Get("X-AI-Drop-Revision-ID") != first.RevisionID || list.Header().Get("X-AI-Drop-Representation") != "stored-projection-v1" ||
		list.Header().Get("X-Content-Type-Options") != "nosniff" || list.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("stored file list = %d, %v, %s, %+v", list.Code, list.Header(), list.Body, files)
	}
	projectionPath := revisionURL(first) + "/review/stored-projection-v1?file_path=index.html"
	projection := performRequest(handler, http.MethodGet, projectionPath, "", "", nil)
	var stored struct {
		ArtifactID string `json:"artifact_id"`
		RevisionID string `json:"revision_id"`
		Path       string `json:"file_path"`
		SHA256     string `json:"file_sha256"`
		Version    string `json:"mapping_version"`
		Units      string `json:"units"`
		Blocks     []struct {
			Text string `json:"text"`
		} `json:"blocks"`
	}
	if projection.Code != http.StatusOK || json.Unmarshal(projection.Body.Bytes(), &stored) != nil ||
		stored.ArtifactID != first.ArtifactID || stored.RevisionID != first.RevisionID || stored.Path != "index.html" ||
		stored.SHA256 == "" || stored.Version == "" || stored.Units == "" || len(stored.Blocks) != 2 ||
		stored.Blocks[0].Text != "Stored heading" || stored.Blocks[1].Text != "Stored café text." ||
		strings.Contains(projection.Body.String(), "do not import this") || strings.Contains(projection.Body.String(), "<p>") {
		t.Fatalf("stored projection contains wrong provenance or source material: %d, %s, %+v", projection.Code, projection.Body, stored)
	}
	if response := performRequest(handler, http.MethodGet, revisionURL(first)+"/review/stored-projection-v1?file_path=missing.html", "", "", nil); response.Code != http.StatusNotFound {
		t.Errorf("missing stored file status = %d, %s", response.Code, response.Body)
	}
	if response := performRequest(handler, http.MethodGet, revisionURL(first)+"/review/stored-projection-v1?file_path=index.html&after=index.html", "", "", nil); response.Code != http.StatusBadRequest {
		t.Errorf("ambiguous stored file query status = %d, %s", response.Code, response.Body)
	}
	if response := performRequest(handler, http.MethodGet, revisionURL(markdownFirst)+"/review/stored-projection-v1", "", "", nil); response.Code != http.StatusUnprocessableEntity {
		t.Errorf("Markdown stored projection status = %d, %s", response.Code, response.Body)
	}

	secondZIP := makeTestZIP(t, map[string][]byte{"index.html": []byte(`<p>Second revision.</p>`)})
	second := publish(sitePath, string(storage.FormatZIP), secondZIP, http.MethodPut)
	latestShell := performRequest(handler, http.MethodGet, first.PublicURL, "", "", nil)
	oldProjection := performRequest(handler, http.MethodGet, projectionPath, "", "", nil)
	if latestShell.Code != http.StatusOK || !strings.Contains(latestShell.Body.String(), `data-revision-id="`+second.RevisionID+`"`) ||
		oldProjection.Code != http.StatusOK || !strings.Contains(oldProjection.Body.String(), "Stored café text.") ||
		strings.Contains(oldProjection.Body.String(), "Second revision.") {
		t.Fatalf("pinned shell or stored projection drifted after update: latest=%d old=%d", latestShell.Code, oldProjection.Code)
	}
	if err := os.Remove(filepath.Join(root, "v2", "projects", "demo", "site", "revisions", first.RevisionID, "site", "index.html")); err != nil {
		t.Fatal(err)
	}
	missingOriginal := performRequest(handler, http.MethodGet, projectionPath, "", "", nil)
	if missingOriginal.Code != http.StatusServiceUnavailable || !strings.Contains(missingOriginal.Body.String(), "stored_projection_unavailable") {
		t.Errorf("missing stored original returned %d, %s", missingOriginal.Code, missingOriginal.Body)
	}
}

func TestRESTAdaptersWithV2Storage(t *testing.T) {
	repository, err := storage.OpenV2(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := repository.Close(); err != nil {
			t.Error(err)
		}
	})
	const token = "test-token"
	const path = "/api/v1/projects/demo/artifacts/site"
	handler := NewHandler(config.Config{BearerToken: token}, repository)
	request := func(method, path, format string, body []byte) *http.Request {
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", format)
		return req
	}

	archive := makeTestZIP(t, map[string][]byte{
		"wrapped/index.html":    []byte("<h1>Original</h1>"),
		"wrapped/assets/app.js": []byte("/* asset */"),
	})
	created := httptest.NewRecorder()
	handler.ServeHTTP(created, request(http.MethodPost, path, string(storage.FormatZIP), archive))
	if created.Code != http.StatusCreated {
		t.Fatalf("ZIP POST = %d, %s", created.Code, created.Body)
	}
	ids, err := repository.ListRevisionIDs("demo", "site")
	if err != nil || len(ids) != 1 {
		t.Fatalf("first publication IDs = %v, %v", ids, err)
	}

	blocked := &blockedSourceResponse{
		ResponseRecorder: httptest.NewRecorder(),
		writing:          make(chan struct{}),
		release:          make(chan struct{}),
	}
	done := make(chan struct{})
	go func() {
		handler.ServeHTTP(blocked, request(http.MethodGet, path+"/source", "", nil))
		close(done)
	}()
	defer func() {
		close(blocked.release)
		<-done
		if blocked.Code != http.StatusOK || !bytes.Equal(blocked.Body.Bytes(), archive) {
			t.Errorf("in-flight GET returned %d and %d bytes, want the original ZIP", blocked.Code, blocked.Body.Len())
		}
	}()
	select {
	case <-blocked.writing:
	case <-time.After(5 * time.Second):
		t.Fatal("source request never reached response writing")
	}

	updated := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request(http.MethodPut, path, string(storage.FormatMarkdown), []byte("# Updated\n")))
		updated <- response
	}()
	select {
	case response := <-updated:
		if response.Code != http.StatusOK {
			t.Fatalf("concurrent PUT = %d, %s", response.Code, response.Body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("PUT blocked behind the source response")
	}
	currentIDs, err := repository.ListRevisionIDs("demo", "site")
	if err != nil || len(currentIDs) != 2 || !slices.Equal(currentIDs[:1], ids) {
		t.Fatalf("committed publication IDs = %v, %v", currentIDs, err)
	}
	file, err := repository.GetRevisionSiteFile("demo", "site", ids[0], "assets/app.js")
	if err != nil || string(file) != "/* asset */" {
		t.Fatalf("pinned ZIP file after Markdown PUT = %q, %v", file, err)
	}
	deletions := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request(http.MethodDelete, path, "", nil))
		deletions <- response
	}()
	select {
	case deleted := <-deletions:
		if deleted.Code != http.StatusNoContent {
			t.Fatalf("artifact DELETE = %d, %s", deleted.Code, deleted.Body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("artifact DELETE blocked behind the source response")
	}
	afterDeletion := httptest.NewRecorder()
	handler.ServeHTTP(afterDeletion, request(http.MethodGet, path+"/source", "", nil))
	if afterDeletion.Code != http.StatusNotFound {
		t.Fatalf("GET after artifact DELETE = %d, %s", afterDeletion.Code, afterDeletion.Body)
	}
	for _, id := range currentIDs {
		if _, _, err := repository.GetRevision("demo", "site", id); !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("direct read after deleting revision %s = %v", id, err)
		}
	}
	recreated := httptest.NewRecorder()
	handler.ServeHTTP(recreated, request(http.MethodPost, path, string(storage.FormatZIP), archive))
	if recreated.Code != http.StatusCreated {
		t.Fatalf("POST to recreate = %d, %s", recreated.Code, recreated.Body)
	}
	deleted := httptest.NewRecorder()
	handler.ServeHTTP(deleted, request(http.MethodDelete, "/api/v1/projects/demo?confirm=demo", "", nil))
	if deleted.Code != http.StatusNoContent {
		t.Fatalf("project DELETE = %d, %s", deleted.Code, deleted.Body)
	}
}

func TestRESTAdaptersWithV2StorageKeepEmptyProjectUntilProjectDelete(t *testing.T) {
	const token = "test-token"
	const artifacts = "/api/v1/projects/demo/artifacts"
	const projectPage = "/p/demo/"
	root := t.TempDir()
	open := func() (*storage.Repository, http.Handler) {
		t.Helper()
		repository, err := storage.OpenV2(root)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := repository.Close(); err != nil {
				t.Error(err)
			}
		})
		return repository, NewHandler(config.Config{BearerToken: token}, repository)
	}
	repository, handler := open()
	post := performRequest(handler, http.MethodPost, artifacts+"/site", token, "text/markdown", []byte("# Site\n"))
	if post.Code != http.StatusCreated {
		t.Fatalf("artifact POST = %d, %s", post.Code, post.Body)
	}
	deleted := performRequest(handler, http.MethodDelete, artifacts+"/site", token, "", nil)
	if deleted.Code != http.StatusNoContent {
		t.Fatalf("artifact DELETE = %d, %s", deleted.Code, deleted.Body)
	}
	assertEmptyProject := func(handler http.Handler) {
		t.Helper()
		projects := performRequest(handler, http.MethodGet, "/api/v1/projects", token, "", nil)
		var slugs []string
		if err := json.Unmarshal(projects.Body.Bytes(), &slugs); projects.Code != http.StatusOK || err != nil ||
			!slices.Equal(slugs, []string{"demo"}) {
			t.Errorf("project listing = %d, %s", projects.Code, projects.Body)
		}
		list := performRequest(handler, http.MethodGet, artifacts, token, "", nil)
		if list.Code != http.StatusOK || !bytes.Equal(bytes.TrimSpace(list.Body.Bytes()), []byte("[]")) {
			t.Errorf("empty artifact listing = %d, %s", list.Code, list.Body)
		}
		page := performRequest(handler, http.MethodGet, projectPage, "", "", nil)
		if page.Code != http.StatusOK || !bytes.Contains(page.Body.Bytes(), []byte("No artifacts")) {
			t.Errorf("empty project page = %d, %s", page.Code, page.Body)
		}
	}
	assertEmptyProject(handler)
	if err := repository.Close(); err != nil {
		t.Fatal(err)
	}
	repository, handler = open()
	assertEmptyProject(handler)
	deleted = performRequest(handler, http.MethodDelete, "/api/v1/projects/demo?confirm=demo", token, "", nil)
	if deleted.Code != http.StatusNoContent {
		t.Fatalf("empty project DELETE = %d, %s", deleted.Code, deleted.Body)
	}
	if err := repository.Close(); err != nil {
		t.Fatal(err)
	}
	_, handler = open()
	for _, path := range []string{artifacts, projectPage} {
		response := performRequest(handler, http.MethodGet, path, token, "", nil)
		if response.Code != http.StatusNotFound {
			t.Errorf("GET %s after explicit project DELETE = %d, %s", path, response.Code, response.Body)
		}
	}
}

func TestV2DeletionUncertaintyInManagementErrors(t *testing.T) {
	deletion := &storage.UncertainDeletionError{
		Project: "demo", Artifact: "site", ArtifactID: "original-artifact",
		OperationID: "example-operation", Err: errors.New("private filesystem context"),
	}
	check := func(body []byte) {
		t.Helper()
		expected := deletionUncertainty(deletion)
		var got deletionUncertaintyResponse
		if err := json.Unmarshal(body, &got); err != nil || got != expected ||
			got.Code != "deletion_uncertain" || got.OperationID != deletion.OperationID || got.ArtifactID != deletion.ArtifactID ||
			bytes.Contains(body, []byte(deletion.Err.Error())) {
			t.Fatalf("deletion error response = %s, %v", body, err)
		}
	}
	httpResponse := httptest.NewRecorder()
	writeStorageError(httpResponse, deletion)
	if httpResponse.Code != http.StatusInternalServerError {
		t.Fatalf("HTTP status = %d", httpResponse.Code)
	}
	check(httpResponse.Body.Bytes())
	toolResponse := toolStorageError(deletion)
	if !toolResponse.IsError {
		t.Fatal("MCP result did not indicate an error")
	}
	wrapped, err := json.Marshal(toolResponse.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Error json.RawMessage `json:"error"`
		OK    bool            `json:"ok"`
	}
	if err := json.Unmarshal(wrapped, &result); err != nil || result.OK {
		t.Fatalf("MCP structured response = %s, %v", wrapped, err)
	}
	check(result.Error)
}

type blockedSourceResponse struct {
	*httptest.ResponseRecorder
	writing chan struct{}
	release chan struct{}
}

func (response *blockedSourceResponse) Write(body []byte) (int, error) {
	close(response.writing)
	<-response.release
	return response.ResponseRecorder.Write(body)
}
