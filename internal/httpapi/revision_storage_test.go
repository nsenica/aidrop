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
	"slices"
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
