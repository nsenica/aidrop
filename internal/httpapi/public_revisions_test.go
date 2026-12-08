//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package httpapi

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aidrop/internal/config"
	"aidrop/internal/storage"
)

func TestLatestIdentityNeedsOnlyTheCommittedHead(t *testing.T) {
	root := t.TempDir()
	repository, err := storage.OpenV2(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = repository.Close() })
	handler := NewHandler(config.Config{BearerToken: "test-token"}, repository)

	const asset = "/api/v1/projects/demo/artifacts/site"
	archive := makeTestZIP(t, map[string][]byte{"index.html": []byte("<h1>Original</h1>")})
	created := performRequest(handler, http.MethodPost, asset, "test-token", "application/zip", archive)
	var metadata storage.Metadata
	if err := json.Unmarshal(created.Body.Bytes(), &metadata); created.Code != http.StatusCreated || err != nil ||
		metadata.SourceSHA256 != fmt.Sprintf("%x", sha256.Sum256(archive)) {
		t.Fatalf("POST = %d, %s, %v", created.Code, created.Body, err)
	}

	dir := filepath.Join(root, "v2", "projects", "demo", "site")
	// Deliberately leave only the head readable in this disposable fixture.
	for _, name := range []string{"indexes", "revisions"} {
		if err := os.Rename(filepath.Join(dir, name), filepath.Join(dir, name+"-offline")); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "review.json"), []byte("invalid review JSON"), 0o600); err != nil {
		t.Fatal(err)
	}
	const meta = "/_aidrop/meta/demo/site"
	latest := performRequest(handler, http.MethodGet, meta, "", "", nil)
	want := fmt.Sprintf(`{"artifact_id":"%s","latest_revision_id":"%s"}`+"\n", metadata.ArtifactID, metadata.RevisionID)
	tag := latest.Header().Get("ETag")
	if latest.Code != http.StatusOK || latest.Body.String() != want || tag != created.Header().Get("ETag") ||
		tag != `"`+metadata.RevisionID+`"` || latest.Header().Get("Cache-Control") != "public, no-cache" {
		t.Fatalf("meta = %d, %v, %s", latest.Code, latest.Header(), latest.Body)
	}

	conditional := httptest.NewRequest(http.MethodGet, meta, nil)
	conditional.Header.Add("If-None-Match", `"old,tag"`)
	conditional.Header.Add("If-None-Match", "W/"+tag)
	result := serveMCPTestRequest(handler, conditional)
	if result.Code != http.StatusNotModified || result.Body.Len() != 0 ||
		result.Header().Get("ETag") != tag || result.Header().Get("Cache-Control") != "public, no-cache" {
		t.Fatalf("conditional meta = %d, %v, %s", result.Code, result.Header(), result.Body)
	}
	content := performRequest(handler, http.MethodGet, revisionURL(metadata)+"/content/", "", "", nil)
	if content.Code != http.StatusInternalServerError || content.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("the payload must still be validated on a content read: %d, %v", content.Code, content.Header())
	}
}

func TestPublicationIfMatchAndMCPExpectedRevision(t *testing.T) {
	root := t.TempDir()
	repository, err := storage.OpenV2(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = repository.Close() })
	handler := NewHandler(config.Config{BearerToken: mcpTestToken}, repository)
	const path = "/api/v1/projects/demo/artifacts/page"
	session := connectTestMCPClient(t, handler, "http://localhost/mcp", mcpTestToken, "")
	defer session.Close()

	body := map[string]any{"project": "demo", "artifact": "page", "format": "text/html", "source": "first"}
	created := callMCPTool(t, session, "publish_artifact", body)
	first := nestedMap(t, structuredMap(t, created)["metadata"])
	firstID, ok := first["revision_id"].(string)
	if created.IsError || !ok || !storage.ValidRevisionID(firstID) ||
		first["source_sha256"] != fmt.Sprintf("%x", sha256.Sum256([]byte("first"))) {
		t.Fatalf("MCP publish = %+v, %v", created, first)
	}
	put := func(path, condition string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPut, path, strings.NewReader("later"))
		req.Header.Set("Authorization", "Bearer "+mcpTestToken)
		req.Header.Set("Content-Type", "text/html")
		req.Header.Set("If-Match", condition)
		return serveMCPTestRequest(handler, req)
	}
	for _, test := range []struct {
		path, condition string
		status          int
	}{
		{path, firstID, http.StatusBadRequest},
		{path, "W/" + revisionETag(firstID), http.StatusPreconditionFailed},
		{path, `"*"`, http.StatusPreconditionFailed},
		{path + "-missing", "*", http.StatusPreconditionFailed},
	} {
		response := put(test.path, test.condition)
		if response.Code != test.status {
			t.Fatalf("PUT %s with %q = %d, %s", test.path, test.condition, response.Code, response.Body)
		}
	}

	body["expected_revision_id"] = firstID
	body["format"] = "application/zip"
	handoff := callMCPTool(t, session, "update_artifact", body)
	handoffData := structuredMap(t, handoff)
	if !handoff.IsError || nestedMap(t, handoffData["rest_handoff"])["if_match_header"] != "If-Match: "+revisionETag(firstID) {
		t.Fatalf("conditional ZIP handoff = %+v, %v", handoff, handoffData)
	}
	body["format"] = "text/html"
	body["source"] = "later"
	body["expected_revision_id"] = ""
	invalid := callMCPTool(t, session, "update_artifact", body)
	if !invalid.IsError || nestedMap(t, structuredMap(t, invalid)["error"])["code"] != "invalid_precondition" {
		t.Fatalf("empty expected_revision_id = %+v", invalid)
	}
	body["expected_revision_id"] = firstID
	updated := callMCPTool(t, session, "update_artifact", body)
	second := nestedMap(t, structuredMap(t, updated)["metadata"])
	if updated.IsError || second["revision_id"] == firstID || second["artifact_id"] != first["artifact_id"] {
		t.Fatalf("conditional MCP update = %+v, %v", updated, second)
	}
	stale := callMCPTool(t, session, "update_artifact", body)
	staleData := structuredMap(t, stale)
	if !stale.IsError || nestedMap(t, staleData["error"])["code"] != "revision_precondition_failed" {
		t.Fatalf("stale MCP update = %+v, %v", stale, staleData)
	}
	if got := put(path, revisionETag(firstID)); got.Code != http.StatusPreconditionFailed {
		t.Fatalf("stale REST update = %d, %s", got.Code, got.Body)
	}
	response := put(path, `"other,tag", `+revisionETag(second["revision_id"].(string)))
	if response.Code != http.StatusOK {
		t.Fatalf("REST update using an entity-tag list = %d, %s", response.Code, response.Body)
	}
	if ids, err := repository.ListRevisionIDs("demo", "page"); err != nil || len(ids) != 3 {
		t.Fatalf("committed revision IDs = %v, %v", ids, err)
	}
	if err := repository.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := storage.OpenV2(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	restarted := NewHandler(config.Config{BearerToken: mcpTestToken}, reopened)
	history := performRequest(restarted, http.MethodGet, "/_aidrop/revisions/demo/page/"+firstID+"/source", "", "", nil)
	if history.Code != http.StatusOK || history.Body.String() != "first" || history.Header().Get("X-AI-Drop-Revision-ID") != firstID {
		t.Fatalf("first revision after restart = %d, %v, %s", history.Code, history.Header(), history.Body)
	}
	latest := performRequest(restarted, http.MethodGet, "/_aidrop/meta/demo/page", "", "", nil)
	if latest.Code != http.StatusOK || latest.Header().Get("ETag") != response.Header().Get("ETag") ||
		latest.Header().Get("ETag") == revisionETag(second["revision_id"].(string)) {
		t.Fatalf("equal-byte publication after restart = %d, %v, %s", latest.Code, latest.Header(), latest.Body)
	}
}

func TestPublicationUncertaintyIncludesProposedRevision(t *testing.T) {
	failure := &storage.UncertainPublicationError{OperationID: "proposed-id", Err: fmt.Errorf("private filesystem context")}
	rest := httptest.NewRecorder()
	writeStorageError(rest, failure)
	mcp := toolStorageError(failure)
	if rest.Code != http.StatusInternalServerError || !mcp.IsError || bytes.Contains(rest.Body.Bytes(), []byte("private")) {
		t.Fatalf("uncertain publication = %d, %s, %+v", rest.Code, rest.Body, mcp)
	}
	var response publicationUncertaintyResponse
	if err := json.Unmarshal(rest.Body.Bytes(), &response); err != nil ||
		response.Code != "publication_uncertain" || response.OperationID != failure.OperationID {
		t.Fatalf("REST uncertain publication = %s, %v", rest.Body, err)
	}
	if got := nestedMap(t, structuredMap(t, mcp)["error"]); got["code"] != response.Code || got["operation_id"] != response.OperationID {
		t.Fatalf("MCP uncertain publication = %v", got)
	}
}
