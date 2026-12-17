package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"aidrop/internal/config"
	"aidrop/internal/storage"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const mcpTestToken = "mcp-integration-secret"

func TestMCPHTTPToolsShareRESTOperations(t *testing.T) {
	repository, err := storage.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open repository: %v", err)
	}
	handler := NewHandler(config.Config{BearerToken: mcpTestToken}, repository)
	endpoint := "http://localhost/mcp"
	session := connectTestMCPClient(t, handler, endpoint, mcpTestToken, "http://localhost")
	defer session.Close()

	tools, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("list MCP tools: %v", err)
	}
	wantTools := []string{
		"delete_artifact", "delete_project", "feedback_create", "feedback_deltas", "feedback_discover",
		"feedback_get_thread", "feedback_moderate", "feedback_original_context", "feedback_reply", "feedback_revision_excerpt", "feedback_revision_files", "feedback_summary",
		"get_artifact", "list_artifacts", "list_projects", "publish_artifact", "read_artifact_file", "update_artifact",
	}
	gotTools := make([]string, 0, len(tools.Tools))
	for _, tool := range tools.Tools {
		gotTools = append(gotTools, tool.Name)
	}
	if !reflect.DeepEqual(gotTools, wantTools) {
		t.Errorf("tools=%v, want %v", gotTools, wantTools)
	}

	nativeSession := connectTestMCPClient(t, handler, endpoint, mcpTestToken, "")
	defer nativeSession.Close()
	if _, err := nativeSession.ListTools(context.Background(), nil); err != nil {
		t.Errorf("list tools without Origin header: %v", err)
	}

	created := callMCPTool(t, session, "publish_artifact", map[string]any{
		"project": "mcp-demo", "artifact": "report", "format": "text/html", "source": "<h1>first</h1>",
	})
	createdData := structuredMap(t, created)
	if created.IsError || createdData["ok"] != true {
		t.Fatalf("publish_artifact result=%+v structured=%v", created, createdData)
	}
	metadata := nestedMap(t, createdData["metadata"])
	if metadata["project"] != "mcp-demo" || metadata["artifact"] != "report" || metadata["format"] != "text/html" || metadata["url"] != "/p/mcp-demo/report/" {
		t.Fatalf("created metadata=%v", metadata)
	}

	restMetadataResponse := performRequest(handler, http.MethodGet, "/api/v1/projects/mcp-demo/artifacts/report", mcpTestToken, "", nil)
	if restMetadataResponse.Code != http.StatusOK {
		t.Fatalf("REST metadata response status=%d body=%s", restMetadataResponse.Code, restMetadataResponse.Body.String())
	}
	var restMetadata storage.Metadata
	if err := json.Unmarshal(restMetadataResponse.Body.Bytes(), &restMetadata); err != nil {
		t.Fatalf("decode REST metadata: %v", err)
	}
	if restMetadata.Format != storage.FormatHTML || restMetadata.PublicURL != metadata["url"] || restMetadata.Size != int64(len("<h1>first</h1>")) {
		t.Errorf("REST metadata=%+v does not match MCP output %v", restMetadata, metadata)
	}

	projectsResponse := performRequest(handler, http.MethodGet, "/api/v1/projects", mcpTestToken, "", nil)
	var restProjects []string
	if err := json.Unmarshal(projectsResponse.Body.Bytes(), &restProjects); err != nil {
		t.Fatalf("decode REST projects: %v", err)
	}
	projects := callMCPTool(t, session, "list_projects", map[string]any{})
	projectsData := structuredMap(t, projects)
	if projects.IsError || !reflect.DeepEqual(projectsData["projects"], []any{"mcp-demo"}) || !reflect.DeepEqual(projectsData["projects"], toAnySlice(restProjects)) {
		t.Errorf("MCP projects=%v REST projects=%v", projectsData["projects"], restProjects)
	}

	artifactList := callMCPTool(t, session, "list_artifacts", map[string]any{"project": "mcp-demo"})
	artifactListData := structuredMap(t, artifactList)
	if artifactList.IsError || artifactListData["project"] != "mcp-demo" {
		t.Fatalf("list_artifacts result=%+v structured=%v", artifactList, artifactListData)
	}
	restArtifactList := performRequest(handler, http.MethodGet, "/api/v1/projects/mcp-demo/artifacts", mcpTestToken, "", nil)
	var restArtifacts []storage.Metadata
	if err := json.Unmarshal(restArtifactList.Body.Bytes(), &restArtifacts); err != nil {
		t.Fatalf("decode REST artifact list: %v", err)
	}
	if len(restArtifacts) != 1 || nestedMap(t, artifactListData["artifacts"].([]any)[0])["artifact"] != restArtifacts[0].Artifact {
		t.Errorf("MCP artifact list=%v REST artifacts=%+v", artifactListData["artifacts"], restArtifacts)
	}

	getResult := callMCPTool(t, session, "get_artifact", map[string]any{"project": "mcp-demo", "artifact": "report"})
	getData := structuredMap(t, getResult)
	if getResult.IsError || getData["source_inline"] != true || getData["source_text"] != "<h1>first</h1>" {
		t.Errorf("get_artifact result=%+v structured=%v", getResult, getData)
	}
	getMetadata := nestedMap(t, getData["metadata"])
	if getMetadata["project"] != restMetadata.Project || getMetadata["artifact"] != restMetadata.Artifact || getMetadata["url"] != restMetadata.PublicURL {
		t.Errorf("MCP retrieval metadata=%v does not match REST metadata %+v", getMetadata, restMetadata)
	}

	updatedSource := "# Updated report\n"
	updated := callMCPTool(t, session, "update_artifact", map[string]any{
		"project": "mcp-demo", "artifact": "report", "format": "text/markdown", "source": updatedSource,
	})
	updatedData := structuredMap(t, updated)
	updatedMetadata := nestedMap(t, updatedData["metadata"])
	if updated.IsError || updatedData["url"] != restMetadata.PublicURL || updatedMetadata["format"] != "text/markdown" {
		t.Errorf("update_artifact result=%+v structured=%v", updated, updatedData)
	}
	restSource := performRequest(handler, http.MethodGet, "/api/v1/projects/mcp-demo/artifacts/report/source", mcpTestToken, "", nil)
	if restSource.Code != http.StatusOK || !bytes.Equal(restSource.Body.Bytes(), []byte(updatedSource)) {
		t.Errorf("REST source after MCP update status=%d body=%q", restSource.Code, restSource.Body.Bytes())
	}

	conflict := callMCPTool(t, session, "publish_artifact", map[string]any{
		"project": "mcp-demo", "artifact": "report", "format": "text/markdown", "source": "duplicate",
	})
	if !conflict.IsError || nestedMap(t, structuredMap(t, conflict)["error"])["code"] != "conflict" {
		t.Errorf("duplicate MCP publish result=%+v structured=%v", conflict, structuredMap(t, conflict))
	}
	restConflict := performRequest(handler, http.MethodPost, "/api/v1/projects/mcp-demo/artifacts/report", mcpTestToken, "text/markdown", []byte("duplicate"))
	if restConflict.Code != http.StatusConflict {
		t.Errorf("duplicate REST publish status=%d, want %d", restConflict.Code, http.StatusConflict)
	}

	invalidSlug := callMCPTool(t, session, "list_artifacts", map[string]any{"project": "BadProject"})
	if !invalidSlug.IsError || nestedMap(t, structuredMap(t, invalidSlug)["error"])["code"] != "invalid_slug" {
		t.Errorf("invalid slug MCP result=%+v", invalidSlug)
	}
	invalidSlugREST := performRequest(handler, http.MethodGet, "/api/v1/projects/BadProject/artifacts", mcpTestToken, "", nil)
	var invalidSlugRESTBody map[string]any
	if err := json.Unmarshal(invalidSlugREST.Body.Bytes(), &invalidSlugRESTBody); err != nil {
		t.Fatalf("decode REST invalid slug error: %v", err)
	}
	if invalidSlugREST.Code != http.StatusBadRequest || invalidSlugRESTBody["code"] != nestedMap(t, structuredMap(t, invalidSlug)["error"])["code"] {
		t.Errorf("MCP invalid slug result=%v REST status=%d result=%v", structuredMap(t, invalidSlug), invalidSlugREST.Code, invalidSlugRESTBody)
	}
	zipHandoff := callMCPTool(t, session, "publish_artifact", map[string]any{
		"project": "mcp-demo", "artifact": "zip-site", "format": "application/zip", "source": "base64-or-text-is-not-accepted",
	})
	zipData := structuredMap(t, zipHandoff)
	zipREST := nestedMap(t, zipData["rest_handoff"])
	if !zipHandoff.IsError || nestedMap(t, zipData["error"])["code"] != "rest_handoff_required" || zipREST["method"] != http.MethodPost || zipREST["url"] != "/api/v1/projects/mcp-demo/artifacts/zip-site" {
		t.Errorf("ZIP handoff=%+v structured=%v", zipHandoff, zipData)
	}

	archive := makeTestZIP(t, map[string][]byte{
		"index.html":      []byte("<h1>File site</h1>"),
		"css/site.css":    []byte("body { color: teal }"),
		"images/logo.png": []byte{0x89, 'P', 'N', 'G', 0x00},
	})
	zipCreated := performRequest(handler, http.MethodPost, "/api/v1/projects/file-demo/artifacts/site", mcpTestToken, "application/zip", archive)
	if zipCreated.Code != http.StatusCreated {
		t.Fatalf("create ZIP for MCP file reads status=%d body=%s", zipCreated.Code, zipCreated.Body.String())
	}
	fileRead := callMCPTool(t, session, "read_artifact_file", map[string]any{
		"project": "file-demo", "artifact": "site", "path": "css/site.css",
	})
	fileData := structuredMap(t, fileRead)
	if fileRead.IsError || fileData["inline"] != true || fileData["text"] != "body { color: teal }" {
		t.Errorf("read text file result=%+v structured=%v", fileRead, fileData)
	}
	binaryRead := callMCPTool(t, session, "read_artifact_file", map[string]any{
		"project": "file-demo", "artifact": "site", "path": "images/logo.png",
	})
	binaryData := structuredMap(t, binaryRead)
	binaryHandoff := nestedMap(t, binaryData["rest_handoff"])
	if binaryRead.IsError || binaryData["inline"] != false || binaryHandoff["url"] != "/api/v1/projects/file-demo/artifacts/site/files/images/logo.png" {
		t.Errorf("binary file REST handoff=%+v structured=%v", binaryRead, binaryData)
	}
	unsafeRead := callMCPTool(t, session, "read_artifact_file", map[string]any{
		"project": "file-demo", "artifact": "site", "path": "../source",
	})
	if !unsafeRead.IsError || nestedMap(t, structuredMap(t, unsafeRead)["error"])["code"] != "invalid_site_path" {
		t.Errorf("unsafe MCP file path result=%+v", unsafeRead)
	}

	largeSource := strings.Repeat("x", maxMCPInlineBytes+1)
	largeCreate := performRequest(handler, http.MethodPost, "/api/v1/projects/mcp-demo/artifacts/large", mcpTestToken, "text/html", []byte(largeSource))
	if largeCreate.Code != http.StatusCreated {
		t.Fatalf("create large artifact for handoff status=%d body=%s", largeCreate.Code, largeCreate.Body.String())
	}
	largeGet := callMCPTool(t, session, "get_artifact", map[string]any{"project": "mcp-demo", "artifact": "large"})
	largeData := structuredMap(t, largeGet)
	largeHandoff := nestedMap(t, largeData["source_rest_handoff"])
	if largeGet.IsError || largeData["source_inline"] != false || largeHandoff["url"] != "/api/v1/projects/mcp-demo/artifacts/large/source" {
		t.Errorf("large artifact handoff=%+v structured=%v", largeGet, largeData)
	}

	deleteArtifact := callMCPTool(t, session, "delete_artifact", map[string]any{"project": "mcp-demo", "artifact": "report"})
	if deleteArtifact.IsError || structuredMap(t, deleteArtifact)["deleted"] != true {
		t.Errorf("delete_artifact result=%+v", deleteArtifact)
	}
	if missing := performRequest(handler, http.MethodGet, "/api/v1/projects/mcp-demo/artifacts/report", mcpTestToken, "", nil); missing.Code != http.StatusNotFound {
		t.Errorf("REST lookup after MCP delete status=%d, want 404", missing.Code)
	}

	wrongConfirm := callMCPTool(t, session, "delete_project", map[string]any{"project": "file-demo", "confirm": "wrong"})
	if !wrongConfirm.IsError || nestedMap(t, structuredMap(t, wrongConfirm)["error"])["code"] != "confirmation_mismatch" {
		t.Errorf("mismatched MCP project confirmation result=%+v", wrongConfirm)
	}
	deleteProject := callMCPTool(t, session, "delete_project", map[string]any{"project": "file-demo", "confirm": "file-demo"})
	if deleteProject.IsError || structuredMap(t, deleteProject)["deleted"] != true {
		t.Errorf("delete_project result=%+v", deleteProject)
	}
	if missing := performRequest(handler, http.MethodGet, "/api/v1/projects/file-demo/artifacts", mcpTestToken, "", nil); missing.Code != http.StatusNotFound {
		t.Errorf("REST project lookup after MCP delete status=%d, want 404", missing.Code)
	}

	createdAt := restMetadata.CreatedAt
	if updatedMetadata["created_at"] != createdAt.Format(time.RFC3339Nano) {
		t.Errorf("updated artifact creation timestamp=%v, want %s", updatedMetadata["created_at"], createdAt.Format(time.RFC3339Nano))
	}
}

func TestMCPFeedbackToolsShareRESTAndBoundInputs(t *testing.T) {
	const project, artifact = "mcp-feedback", "release-notes"
	repository, err := storage.OpenV2(t.TempDir())
	if err != nil {
		t.Fatalf("open v2 repository: %v", err)
	}
	t.Cleanup(func() {
		if err := repository.Close(); err != nil {
			t.Errorf("close v2 repository: %v", err)
		}
	})
	handler := NewHandler(config.Config{BearerToken: mcpTestToken}, repository)
	var envelopes []mcpFeedbackEnvelope
	capture := func(requestBody, responseBody []byte) {
		var request struct {
			Method string `json:"method"`
			Params struct {
				Name string `json:"name"`
			} `json:"params"`
		}
		if json.Unmarshal(requestBody, &request) == nil && request.Method == "tools/call" {
			envelopes = append(envelopes, mcpFeedbackEnvelope{
				Tool: request.Params.Name, RequestBytes: len(requestBody), ResponseBytes: len(responseBody),
				Response: append([]byte(nil), responseBody...),
			})
		}
	}
	session := connectTestMCPClientWithCapture(t, handler, "http://localhost/mcp", mcpTestToken, "", capture)
	defer session.Close()

	tools, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("list MCP tools: %v", err)
	}
	for _, name := range []string{"feedback_create", "feedback_discover"} {
		found := false
		for _, tool := range tools.Tools {
			if tool.Name == name {
				schema := nestedMap(t, tool.InputSchema)
				if schema["additionalProperties"] != false {
					t.Errorf("%s input schema does not reject unknown fields: %v", name, schema)
				}
				if name == "feedback_discover" {
					properties := nestedMap(t, schema["properties"])
					if nestedMap(t, properties["limit"])["maximum"] != float64(50) ||
						nestedMap(t, properties["target_bytes"])["minimum"] != float64(1024) ||
						nestedMap(t, properties["target_bytes"])["maximum"] != float64(16384) {
						t.Errorf("feedback_discover input bounds are missing: %v", properties)
					}
				}
				found = true
			}
		}
		if !found {
			t.Fatalf("MCP tool %q was not registered", name)
		}
	}

	invalidDiscovery := callMCPTool(t, session, "feedback_discover", map[string]any{
		"project": project, "artifact": artifact, "unexpected": true,
	})
	if !invalidDiscovery.IsError {
		t.Errorf("feedback_discover accepted an unknown input field: %+v", invalidDiscovery)
	}
	invalidLimit := callMCPTool(t, session, "feedback_discover", map[string]any{"project": project, "artifact": artifact, "limit": 51})
	if !invalidLimit.IsError {
		t.Errorf("feedback_discover accepted a limit above its schema maximum: %+v", invalidLimit)
	}
	invalidTarget := callMCPTool(t, session, "feedback_deltas", map[string]any{"project": project, "artifact": artifact, "target_bytes": 1000})
	if !invalidTarget.IsError {
		t.Errorf("feedback_deltas accepted a target below its schema minimum: %+v", invalidTarget)
	}

	artifactPath := "/api/v1/projects/" + project + "/artifacts/" + artifact
	createdArtifact := performRequest(handler, http.MethodPost, artifactPath, mcpTestToken, "text/html", []byte("<h1>Private release source</h1>"))
	var metadata storage.Metadata
	if createdArtifact.Code != http.StatusCreated || json.Unmarshal(createdArtifact.Body.Bytes(), &metadata) != nil {
		t.Fatalf("publish feedback fixture: status=%d body=%s", createdArtifact.Code, createdArtifact.Body.String())
	}
	feedbackBase := "/api/v1/review/projects/" + project + "/artifacts/" + artifact
	missingREST := performRequest(handler, http.MethodGet,
		"/api/v1/review/projects/"+project+"/artifacts/not-published/summary", "", "", nil)
	var missingRESTBody map[string]any
	if missingREST.Code != http.StatusNotFound || json.Unmarshal(missingREST.Body.Bytes(), &missingRESTBody) != nil {
		t.Fatalf("missing public feedback status=%d body=%s", missingREST.Code, missingREST.Body.String())
	}
	missingMCP := callMCPTool(t, session, "feedback_summary", map[string]any{"project": project, "artifact": "not-published"})
	if !missingMCP.IsError || nestedMap(t, structuredMap(t, missingMCP)["error"])["code"] != missingRESTBody["code"] {
		t.Fatalf("missing feedback error is not aligned: REST=%v MCP=%v", missingRESTBody, structuredMap(t, missingMCP))
	}
	createInput := map[string]any{
		"project": project, "artifact": artifact,
		"artifact_id": metadata.ArtifactID, "revision_id": metadata.RevisionID,
		"operation_id": syncTestID(950), "anchor": map[string]any{"type": "revision_only", "unexpected": "reject"},
		"body": "Please document the release date.", "author_id": "agent:release", "author_name": "Release Agent", "author_kind": "agent",
	}
	invalidAnchor := callMCPTool(t, session, "feedback_create", createInput)
	if !invalidAnchor.IsError {
		t.Errorf("feedback_create accepted an unknown nested anchor field: %+v", invalidAnchor)
	}
	createInput["anchor"] = map[string]any{"type": "revision_only"}
	created := callMCPTool(t, session, "feedback_create", createInput)
	createdData := structuredMap(t, created)
	if created.IsError || createdData["ok"] != true {
		t.Fatalf("feedback_create result=%+v structured=%v", created, createdData)
	}
	var createdFeedback storage.FeedbackResult
	if err := json.Unmarshal(byteMustJSON(t, createdData["result"]), &createdFeedback); err != nil {
		t.Fatalf("decode MCP-created feedback: %v", err)
	}
	if createdFeedback.ThreadID == "" || createdFeedback.SubmissionChannel != storage.FeedbackManagementMCP || createdFeedback.Body == nil {
		t.Fatalf("MCP create attribution/result=%+v", createdFeedback)
	}

	reply := callMCPTool(t, session, "feedback_reply", map[string]any{
		"project": project, "artifact": artifact,
		"artifact_id": metadata.ArtifactID, "revision_id": metadata.RevisionID, "thread_id": createdFeedback.ThreadID,
		"operation_id": syncTestID(951), "body": "The release date is 2026-12-16.",
		"author_id": "human:reviewer", "author_name": "Release Agent", "author_kind": "human",
	})
	replyData := structuredMap(t, reply)
	if reply.IsError || replyData["ok"] != true {
		t.Fatalf("feedback_reply result=%+v structured=%v", reply, replyData)
	}
	var replyFeedback storage.FeedbackResult
	if err := json.Unmarshal(byteMustJSON(t, replyData["result"]), &replyFeedback); err != nil {
		t.Fatalf("decode MCP reply: %v", err)
	}
	if replyFeedback.SubmissionChannel != storage.FeedbackManagementMCP || replyFeedback.Action != storage.FeedbackReplied || replyFeedback.ThreadVersion != 2 {
		t.Fatalf("MCP reply attribution/result=%+v", replyFeedback)
	}

	publicSummary := performRequest(handler, http.MethodGet, feedbackBase+"/summary", "", "", nil)
	var restSummary feedbackSummaryResponse
	if publicSummary.Code != http.StatusOK || json.Unmarshal(publicSummary.Body.Bytes(), &restSummary) != nil {
		t.Fatalf("public summary status=%d body=%s", publicSummary.Code, publicSummary.Body.String())
	}
	mcpSummary := callMCPTool(t, session, "feedback_summary", map[string]any{"project": project, "artifact": artifact})
	if mcpSummary.IsError {
		t.Fatalf("feedback_summary failed: %+v", mcpSummary)
	}
	var summaryEnvelope struct {
		Summary feedbackSummaryResponse `json:"summary"`
	}
	if err := json.Unmarshal(byteMustJSON(t, structuredMap(t, mcpSummary)), &summaryEnvelope); err != nil || summaryEnvelope.Summary != restSummary {
		t.Fatalf("MCP summary=%+v REST summary=%+v err=%v", summaryEnvelope.Summary, restSummary, err)
	}
	filteredREST := performRequest(handler, http.MethodGet,
		feedbackBase+"/summary?revision_id="+metadata.RevisionID, "", "", nil)
	var filteredRESTSummary feedbackSummaryResponse
	if filteredREST.Code != http.StatusOK || json.Unmarshal(filteredREST.Body.Bytes(), &filteredRESTSummary) != nil {
		t.Fatalf("revision summary status=%d body=%s", filteredREST.Code, filteredREST.Body.String())
	}
	filteredMCP := callMCPTool(t, session, "feedback_summary", map[string]any{
		"project": project, "artifact": artifact, "revision_id": metadata.RevisionID,
	})
	var filteredMCPEnvelope struct {
		Summary feedbackSummaryResponse `json:"summary"`
	}
	if filteredMCP.IsError || json.Unmarshal(byteMustJSON(t, structuredMap(t, filteredMCP)), &filteredMCPEnvelope) != nil ||
		filteredMCPEnvelope.Summary != filteredRESTSummary {
		t.Fatalf("revision summary REST=%+v MCP=%+v", filteredRESTSummary, filteredMCPEnvelope.Summary)
	}

	publicDiscovery := performRequest(handler, http.MethodGet, feedbackBase+"/discussions", "", "", nil)
	var restPage discussionPageResponse
	if publicDiscovery.Code != http.StatusOK || json.Unmarshal(publicDiscovery.Body.Bytes(), &restPage) != nil {
		t.Fatalf("public discovery status=%d body=%s", publicDiscovery.Code, publicDiscovery.Body.String())
	}
	mcpDiscovery := callMCPTool(t, session, "feedback_discover", map[string]any{"project": project, "artifact": artifact})
	if mcpDiscovery.IsError {
		t.Fatalf("feedback_discover failed: %+v", mcpDiscovery)
	}
	var mcpPage discussionPageResponse
	if err := json.Unmarshal(byteMustJSON(t, structuredMap(t, mcpDiscovery)), &mcpPage); err != nil || !reflect.DeepEqual(mcpPage, restPage) {
		t.Fatalf("MCP discovery=%+v REST discovery=%+v err=%v", mcpPage, restPage, err)
	}
	if strings.Contains(string(byteMustJSON(t, structuredMap(t, mcpDiscovery))), "Private release source") {
		t.Fatal("MCP discovery disclosed artifact source")
	}

	// Raw '<' characters fit the public request limit but json.Marshal escapes
	// each one to six wire bytes in the discovery preview. The thread and its
	// attribution must remain discoverable while the complete comment moves to
	// the explicit comments continuation.
	escapedComment := strings.Repeat("<", 4096)
	escapedInput := []byte(`{"artifact_id":"` + metadata.ArtifactID + `","revision_id":"` + metadata.RevisionID +
		`","operation_id":"` + syncTestID(955) + `","anchor":{"type":"revision_only"},"body":"` + escapedComment +
		`","author_id":"agent:escaped","author_name":"Escaped Agent","author_kind":"agent"}`)
	if len(escapedInput) > feedbackRawBodyLimit {
		t.Fatalf("escaped fixture request is %d bytes; request limit is %d", len(escapedInput), feedbackRawBodyLimit)
	}
	escapedCreate := performRequest(handler, http.MethodPost, feedbackBase+"/feedback", "", "application/json", escapedInput)
	var escapedResult storage.FeedbackResult
	if escapedCreate.Code != http.StatusCreated || json.Unmarshal(escapedCreate.Body.Bytes(), &escapedResult) != nil {
		t.Fatalf("create escaped legal comment status=%d body=%s", escapedCreate.Code, escapedCreate.Body.String())
	}
	const discoveryQuery = "?target_bytes=16384"
	prefixREST := performRequest(handler, http.MethodGet, feedbackBase+"/discussions"+discoveryQuery, "", "", nil)
	var prefixPage discussionPageResponse
	if prefixREST.Code != http.StatusOK || json.Unmarshal(prefixREST.Body.Bytes(), &prefixPage) != nil ||
		len(prefixPage.Threads) != 1 || len(prefixPage.Threads[0].Preview) == 0 || prefixPage.NextCursor == "" || prefixPage.EventsCursor != "" {
		t.Fatalf("discovery did not preserve the first thread and previews before the oversized card: %s", prefixREST.Body.String())
	}
	escapedREST := performRequest(handler, http.MethodGet, feedbackBase+"/discussions"+discoveryQuery+"&cursor="+prefixPage.NextCursor, "", "", nil)
	var escapedRESTPage discussionPageResponse
	if escapedREST.Code != http.StatusOK || len(escapedREST.Body.Bytes()) > discussionPageHardLimit ||
		json.Unmarshal(escapedREST.Body.Bytes(), &escapedRESTPage) != nil {
		t.Fatalf("escaped discovery status=%d bytes=%d body=%s", escapedREST.Code, escapedREST.Body.Len(), escapedREST.Body.String())
	}
	var escapedThread *discussionThreadResponse
	for i := range escapedRESTPage.Threads {
		if escapedRESTPage.Threads[i].Thread.ID == escapedResult.ThreadID {
			escapedThread = &escapedRESTPage.Threads[i]
			break
		}
	}
	if escapedThread == nil || len(escapedThread.Preview) != 0 || !escapedThread.PreviewTruncated ||
		escapedThread.CommentsNextCursor == "" || escapedThread.CreatedBy.AuthorID != "agent:escaped" ||
		escapedThread.CreatedBy.SubmissionChannel != storage.FeedbackREST || escapedThread.RecentActivity.SubmissionChannel != storage.FeedbackREST {
		t.Fatalf("escaped comment lost its thread, attribution or continuation: %+v", escapedThread)
	}
	commentsCursor, err := decodeFeedbackCursor(escapedThread.CommentsNextCursor)
	if err != nil || commentsCursor == nil || commentsCursor.LastSequence != 0 {
		t.Fatalf("escaped comment cursor does not restart before the first comment: cursor=%+v err=%v", commentsCursor, err)
	}
	continuedComments := performRequest(handler, http.MethodGet,
		feedbackBase+"/threads/"+escapedResult.ThreadID+"/comments?limit=50&cursor="+escapedThread.CommentsNextCursor, "", "", nil)
	var escapedComments struct {
		Comments []storage.FeedbackResult `json:"comments"`
	}
	if continuedComments.Code != http.StatusOK || json.Unmarshal(continuedComments.Body.Bytes(), &escapedComments) != nil ||
		len(escapedComments.Comments) != 1 || escapedComments.Comments[0].Body == nil || *escapedComments.Comments[0].Body != escapedComment {
		t.Fatalf("escaped comment continuation status=%d body=%s", continuedComments.Code, continuedComments.Body.String())
	}
	escapedMCP := callMCPTool(t, session, "feedback_discover", map[string]any{
		"project": project, "artifact": artifact, "target_bytes": discussionPageHardLimit, "cursor": prefixPage.NextCursor,
	})
	var escapedMCPPage discussionPageResponse
	if escapedMCP.IsError || json.Unmarshal(byteMustJSON(t, structuredMap(t, escapedMCP)), &escapedMCPPage) != nil ||
		!reflect.DeepEqual(escapedMCPPage, escapedRESTPage) || len(byteMustJSON(t, structuredMap(t, escapedMCP))) > discussionPageHardLimit {
		t.Fatalf("escaped MCP discovery failed or diverged: MCP=%+v REST=%+v", escapedMCPPage, escapedRESTPage)
	}

	getThread := callMCPTool(t, session, "feedback_get_thread", map[string]any{
		"project": project, "artifact": artifact, "thread_id": createdFeedback.ThreadID, "revision_id": metadata.RevisionID,
	})
	var threadEnvelope struct {
		Thread discussionThreadResponse `json:"thread"`
	}
	if getThread.IsError || json.Unmarshal(byteMustJSON(t, structuredMap(t, getThread)), &threadEnvelope) != nil ||
		threadEnvelope.Thread.ReplyCount != 1 || len(threadEnvelope.Thread.Preview) != 2 {
		t.Fatalf("feedback_get_thread result=%+v thread=%+v", getThread, threadEnvelope.Thread)
	}
	wrongRevision := callMCPTool(t, session, "feedback_get_thread", map[string]any{
		"project": project, "artifact": artifact, "thread_id": createdFeedback.ThreadID, "revision_id": syncTestID(999),
	})
	if !wrongRevision.IsError || nestedMap(t, structuredMap(t, wrongRevision)["error"])["code"] != "feedback_unavailable" {
		t.Fatalf("feedback_get_thread accepted or misreported a mismatched revision: %+v", wrongRevision)
	}

	resolve := callMCPTool(t, session, "feedback_moderate", map[string]any{
		"project": project, "artifact": artifact, "artifact_id": metadata.ArtifactID, "revision_id": metadata.RevisionID,
		"thread_id": createdFeedback.ThreadID, "operation_id": syncTestID(952), "action": "resolve", "expected_version": uint64(2),
	})
	if resolve.IsError {
		t.Fatalf("resolve through MCP: %+v", resolve)
	}
	resolvedPull := callMCPTool(t, session, "feedback_deltas", map[string]any{"project": project, "artifact": artifact, "after": uint64(0), "limit": 2})
	resolvedPage := structuredMap(t, resolvedPull)
	if resolvedPull.IsError || resolvedPage["watermark"] != float64(4) || resolvedPage["next_cursor"] == "" {
		t.Fatalf("first MCP fixed-watermark page=%+v", resolvedPull)
	}

	reopen := callMCPTool(t, session, "feedback_moderate", map[string]any{
		"project": project, "artifact": artifact, "artifact_id": metadata.ArtifactID, "revision_id": metadata.RevisionID,
		"thread_id": createdFeedback.ThreadID, "operation_id": syncTestID(953), "action": "reopen", "expected_version": uint64(3),
	})
	if reopen.IsError {
		t.Fatalf("reopen through MCP: %+v", reopen)
	}
	cursor := resolvedPage["next_cursor"].(string)
	continued := callMCPTool(t, session, "feedback_deltas", map[string]any{"project": project, "artifact": artifact, "limit": 2, "cursor": cursor})
	continuedData := structuredMap(t, continued)
	if continued.IsError || continuedData["watermark"] != float64(4) || continuedData["complete"] != true ||
		continuedData["newer_events_available"] != true || continuedData["checkpoint_cursor"] == "" {
		t.Fatalf("MCP delta continuation changed fixed watermark: %+v", continued)
	}
	pageEvents := continuedData["events"].([]any)
	for _, value := range pageEvents {
		event := nestedMap(t, value)
		if _, present := event["body"]; present {
			t.Fatalf("MCP delta exposed comment body: %+v", event)
		}
		if event["action"] == string(storage.FeedbackReopened) {
			t.Fatalf("concurrent MCP append entered the fixed watermark: %+v", event)
		}
	}
	if len(pageEvents) != 2 || nestedMap(t, pageEvents[1])["action"] != string(storage.FeedbackResolved) {
		t.Fatalf("completed fixed-watermark page did not deliver the resolve event: %+v", pageEvents)
	}

	deleteComment := callMCPTool(t, session, "feedback_moderate", map[string]any{
		"project": project, "artifact": artifact, "artifact_id": metadata.ArtifactID, "revision_id": metadata.RevisionID,
		"thread_id": createdFeedback.ThreadID, "comment_id": createdFeedback.CommentID, "operation_id": syncTestID(954),
		"action": "delete_comment", "expected_version": uint64(4),
	})
	if deleteComment.IsError {
		t.Fatalf("delete comment through MCP: %+v", deleteComment)
	}
	nextDelta := callMCPTool(t, session, "feedback_deltas", map[string]any{
		"project": project, "artifact": artifact, "cursor": continuedData["checkpoint_cursor"],
	})
	nextData := structuredMap(t, nextDelta)
	if nextDelta.IsError || nextData["watermark"] != float64(6) {
		t.Fatalf("next MCP delta pull=%+v", nextDelta)
	}
	nextEvents := nextData["events"].([]any)
	if len(nextEvents) != 2 || nestedMap(t, nextEvents[0])["action"] != string(storage.FeedbackReopened) ||
		nestedMap(t, nextEvents[1])["action"] != string(storage.FeedbackCommentDeleted) {
		t.Fatalf("MCP next pull omitted reopen or deletion tombstone: %+v", nextEvents)
	}
	for _, value := range nextEvents {
		if _, present := nestedMap(t, value)["body"]; present {
			t.Fatalf("MCP delta exposed comment body: %+v", value)
		}
	}

	comments := performRequest(handler, http.MethodGet, feedbackBase+"/threads/"+createdFeedback.ThreadID+"/comments", "", "", nil)
	var commentPage struct {
		Comments []storage.FeedbackResult `json:"comments"`
	}
	if comments.Code != http.StatusOK || json.Unmarshal(comments.Body.Bytes(), &commentPage) != nil || len(commentPage.Comments) != 1 ||
		commentPage.Comments[0].Body == nil || *commentPage.Comments[0].Body != "The release date is 2026-12-16." ||
		commentPage.Comments[0].SubmissionChannel != storage.FeedbackManagementMCP {
		t.Fatalf("public comments after MCP deletion status=%d page=%+v body=%s", comments.Code, commentPage, comments.Body.String())
	}
	var envelopeBytes, maximumEnvelope, failures, continuations int
	for _, item := range envelopes {
		envelopeBytes += item.ResponseBytes
		if item.ResponseBytes > maximumEnvelope {
			maximumEnvelope = item.ResponseBytes
		}
		var response struct {
			Result struct {
				IsError           bool           `json:"isError"`
				StructuredContent map[string]any `json:"structuredContent"`
			} `json:"result"`
		}
		if err := json.Unmarshal(item.Response, &response); err != nil {
			t.Errorf("decode captured MCP %s response envelope: %v", item.Tool, err)
			continue
		}
		if response.Result.IsError || response.Result.StructuredContent["ok"] == false {
			failures++
		}
		for _, key := range []string{"next_cursor", "events_cursor", "checkpoint_cursor"} {
			if next, ok := response.Result.StructuredContent[key].(string); ok && next != "" {
				continuations++
			}
		}
	}
	if len(envelopes) == 0 || failures < 3 || continuations < 2 {
		t.Fatalf("MCP transcript did not capture expected envelopes/failures/continuations: calls=%d failures=%d continuations=%d", len(envelopes), failures, continuations)
	}
	t.Logf("MCP feedback transcript: calls=%d full_response_envelope_bytes=%d max_envelope_bytes=%d failures=%d cursor_continuations=%d model=none tokenizer=none token_claims=none",
		len(envelopes), envelopeBytes, maximumEnvelope, failures, continuations)
}

func TestMCPFeedbackRawArgumentsRejectAmbiguousAndOversizedJSON(t *testing.T) {
	duplicate := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Arguments: json.RawMessage(`{"project":"alpha","project":"beta","artifact":"notes"}`)}}
	if err := validateMCPRawFeedbackArguments(duplicate, false); err == nil {
		t.Fatal("MCP feedback accepted duplicate JSON object keys")
	}
	withNull := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Arguments: json.RawMessage(`{"project":"alpha","artifact":null}`)}}
	if err := validateMCPRawFeedbackArguments(withNull, false); err == nil {
		t.Fatal("MCP feedback accepted a null JSON value")
	}
	oversized := append([]byte(`{"project":"alpha","artifact":"notes"}`), bytes.Repeat([]byte(" "), feedbackRawBodyLimit)...)
	tooLarge := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Arguments: json.RawMessage(oversized)}}
	if err := validateMCPRawFeedbackArguments(tooLarge, false); err == nil {
		t.Fatal("MCP feedback accepted arguments larger than the published byte limit")
	}
	largeAnchorValue := `{"type":"revision_only","padding":"` + strings.Repeat("x", feedbackAnchorLimit) + `"}`
	largeAnchor := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Arguments: json.RawMessage(`{"anchor":` + largeAnchorValue + `}`)}}
	if err := validateMCPRawFeedbackArguments(largeAnchor, true); err == nil {
		t.Fatal("MCP feedback accepted an anchor above the published raw byte limit")
	}
}

func TestMCPHTTPRequiresBearerAndRejectsInvalidOrigin(t *testing.T) {
	handler, _ := newTestService(t, mcpTestToken)
	body := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
	request, err := http.NewRequest(http.MethodPost, "http://localhost/mcp", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("create unauthenticated request: %v", err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	response := serveMCPTestRequest(handler, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("missing bearer token status=%d, want %d", response.Code, http.StatusUnauthorized)
	}

	callBody := []byte(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"feedback_summary","arguments":{"project":"private","artifact":"artifact"}}}`)
	request, err = http.NewRequest(http.MethodPost, "http://localhost/mcp", bytes.NewReader(callBody))
	if err != nil {
		t.Fatalf("create unauthenticated tool-call request: %v", err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	if response := serveMCPTestRequest(handler, request); response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated tools/call status=%d, want %d", response.Code, http.StatusUnauthorized)
	}

	request, err = http.NewRequest(http.MethodPost, "http://localhost/mcp", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("create invalid-origin request: %v", err)
	}
	request.Header.Set("Authorization", "Bearer "+mcpTestToken)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	request.Header.Set("Origin", "https://attacker.example")
	response = serveMCPTestRequest(handler, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("invalid origin status=%d, want %d", response.Code, http.StatusForbidden)
	}

	request, err = http.NewRequest(http.MethodPost, "http://localhost/mcp", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("create invalid-token request: %v", err)
	}
	request.Header.Set("Authorization", "Bearer wrong-token")
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	request.Header.Set("Origin", "http://localhost")
	response = serveMCPTestRequest(handler, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("invalid token status=%d, want %d", response.Code, http.StatusUnauthorized)
	}
}

func TestMCPHTTPAllowsConfiguredOriginBehindTLSProxy(t *testing.T) {
	repository, err := storage.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open repository: %v", err)
	}
	handler := NewHandler(config.Config{
		BearerToken:    mcpTestToken,
		AllowedOrigins: []string{"https://aidrop.example"},
	}, repository)
	session := connectTestMCPClient(t, handler, "http://aidrop-internal/mcp", mcpTestToken, "https://aidrop.example")
	defer session.Close()
	if _, err := session.ListTools(context.Background(), nil); err != nil {
		t.Fatalf("connect from configured public Origin through internal HTTP: %v", err)
	}

	body := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
	unlisted := httptest.NewRequest(http.MethodPost, "http://aidrop-internal/mcp", bytes.NewReader(body))
	unlisted.Header.Set("Authorization", "Bearer "+mcpTestToken)
	unlisted.Header.Set("Content-Type", "application/json")
	unlisted.Header.Set("Accept", "application/json, text/event-stream")
	unlisted.Header.Set("Origin", "https://unlisted.example")
	if response := serveMCPTestRequest(handler, unlisted); response.Code != http.StatusForbidden {
		t.Errorf("unlisted Origin status=%d, want %d", response.Code, http.StatusForbidden)
	}

	duplicate := httptest.NewRequest(http.MethodPost, "http://aidrop-internal/mcp", bytes.NewReader(body))
	duplicate.Header.Set("Authorization", "Bearer "+mcpTestToken)
	duplicate.Header.Set("Content-Type", "application/json")
	duplicate.Header.Set("Accept", "application/json, text/event-stream")
	duplicate.Header.Add("Origin", "https://aidrop.example")
	duplicate.Header.Add("Origin", "https://unlisted.example")
	if response := serveMCPTestRequest(handler, duplicate); response.Code != http.StatusForbidden {
		t.Errorf("multiple Origin headers status=%d, want %d", response.Code, http.StatusForbidden)
	}
}

func TestCrossInterfaceReleaseWorkflowAcrossFormats(t *testing.T) {
	const project = "release-check"
	const token = "release-check-secret"
	repository, err := storage.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open repository: %v", err)
	}
	handler := NewHandler(config.Config{BearerToken: token}, repository)
	session := connectTestMCPClient(t, handler, "http://localhost/mcp", token, "")
	defer session.Close()

	// Create through REST, update through MCP, then read through the public and REST views.
	htmlPath := "/api/v1/projects/" + project + "/artifacts/guide"
	htmlCreate := performRequest(handler, http.MethodPost, htmlPath, token, "text/html", []byte("<h1>release guide v1</h1>"))
	var htmlCreated storage.Metadata
	if htmlCreate.Code != http.StatusCreated || json.Unmarshal(htmlCreate.Body.Bytes(), &htmlCreated) != nil {
		t.Fatalf("create HTML: status=%d body=%s", htmlCreate.Code, htmlCreate.Body.String())
	}
	htmlUpdatedSource := "<h1>release guide v2</h1>"
	htmlUpdate := callMCPTool(t, session, "update_artifact", map[string]any{
		"project": project, "artifact": "guide", "format": "text/html", "source": htmlUpdatedSource,
	})
	htmlUpdateData := structuredMap(t, htmlUpdate)
	if htmlUpdate.IsError || htmlUpdateData["url"] != htmlCreated.PublicURL {
		t.Fatalf("MCP HTML update=%+v structured=%v", htmlUpdate, htmlUpdateData)
	}
	var htmlUpdated storage.Metadata
	if err := json.Unmarshal(byteMustJSON(t, htmlUpdateData["metadata"]), &htmlUpdated); err != nil {
		t.Fatalf("decode updated HTML metadata: %v", err)
	}
	if htmlUpdated.PublicURL != htmlCreated.PublicURL || !htmlUpdated.CreatedAt.Equal(htmlCreated.CreatedAt) {
		t.Errorf("HTML update changed stable identity: before=%+v after=%+v", htmlCreated, htmlUpdated)
	}
	if viewed := performRequest(handler, http.MethodGet, htmlCreated.PublicURL, "", "", nil); viewed.Code != http.StatusOK || !strings.Contains(viewed.Body.String(), `href="/p/release-check/">release-check</a>`) {
		t.Errorf("updated HTML viewer status=%d body=%q", viewed.Code, viewed.Body.String())
	}
	if viewed := performRequest(handler, http.MethodGet, htmlCreated.PublicURL+"?_aidrop_content=1", "", "", nil); viewed.Code != http.StatusOK {
		t.Errorf("updated HTML frame content status=%d body=%q", viewed.Code, viewed.Body.String())
	} else {
		assertPublicHTMLContent(t, viewed, []byte(htmlUpdatedSource))
	}
	if source := performRequest(handler, http.MethodGet, htmlPath+"/source", token, "", nil); source.Code != http.StatusOK || source.Body.String() != htmlUpdatedSource {
		t.Errorf("updated HTML source status=%d body=%q", source.Code, source.Body.String())
	}

	// Publish and replace a ZIP site through REST; read its extracted file through MCP.
	zipPath := "/api/v1/projects/" + project + "/artifacts/site"
	zipV1 := makeTestZIP(t, map[string][]byte{"index.html": []byte("<h1>ZIP site v1</h1>")})
	zipCreate := performRequest(handler, http.MethodPost, zipPath, token, "application/zip", zipV1)
	var zipCreated storage.Metadata
	if zipCreate.Code != http.StatusCreated || json.Unmarshal(zipCreate.Body.Bytes(), &zipCreated) != nil {
		t.Fatalf("create ZIP: status=%d body=%s", zipCreate.Code, zipCreate.Body.String())
	}
	zipRead := callMCPTool(t, session, "read_artifact_file", map[string]any{
		"project": project, "artifact": "site", "path": "index.html",
	})
	zipReadData := structuredMap(t, zipRead)
	if zipRead.IsError || zipReadData["inline"] != true || zipReadData["text"] != "<h1>ZIP site v1</h1>" {
		t.Fatalf("read ZIP file through MCP=%+v structured=%v", zipRead, zipReadData)
	}
	zipV2 := makeTestZIP(t, map[string][]byte{"index.html": []byte("<h1>ZIP site v2</h1>")})
	zipUpdate := performRequest(handler, http.MethodPut, zipPath, token, "application/zip", zipV2)
	var zipUpdated storage.Metadata
	if zipUpdate.Code != http.StatusOK || json.Unmarshal(zipUpdate.Body.Bytes(), &zipUpdated) != nil {
		t.Fatalf("update ZIP: status=%d body=%s", zipUpdate.Code, zipUpdate.Body.String())
	}
	if zipUpdated.PublicURL != zipCreated.PublicURL || !zipUpdated.CreatedAt.Equal(zipCreated.CreatedAt) {
		t.Errorf("ZIP update changed stable identity: before=%+v after=%+v", zipCreated, zipUpdated)
	}
	if viewed := performRequest(handler, http.MethodGet, zipUpdated.PublicURL, "", "", nil); viewed.Code != http.StatusOK || !strings.Contains(viewed.Body.String(), `src="/_aidrop/content/release-check/site/"`) {
		t.Errorf("updated ZIP viewer status=%d body=%q", viewed.Code, viewed.Body.String())
	}
	if viewed := performRequest(handler, http.MethodGet, zipUpdated.PublicURL+"?_aidrop_content=1", "", "", nil); viewed.Code != http.StatusOK || !strings.Contains(viewed.Body.String(), "ZIP site v2") {
		t.Errorf("updated ZIP frame content status=%d body=%q", viewed.Code, viewed.Body.String())
	}
	zipRetrieved := callMCPTool(t, session, "get_artifact", map[string]any{"project": project, "artifact": "site"})
	zipRetrievedData := structuredMap(t, zipRetrieved)
	if zipRetrieved.IsError || zipRetrievedData["source_inline"] != false || nestedMap(t, zipRetrievedData["source_rest_handoff"])["url"] != zipPath+"/source" {
		t.Errorf("ZIP source REST handoff=%+v structured=%v", zipRetrieved, zipRetrievedData)
	}

	// Publish Markdown through MCP, replace through REST, and verify rendered and source views.
	markdownV1 := "# Release notes v1\n"
	markdownCreate := callMCPTool(t, session, "publish_artifact", map[string]any{
		"project": project, "artifact": "notes", "format": "text/markdown", "source": markdownV1,
	})
	markdownCreateData := structuredMap(t, markdownCreate)
	if markdownCreate.IsError {
		t.Fatalf("publish Markdown through MCP=%+v structured=%v", markdownCreate, markdownCreateData)
	}
	var markdownCreated storage.Metadata
	if err := json.Unmarshal(byteMustJSON(t, nestedMap(t, markdownCreateData["metadata"])), &markdownCreated); err != nil {
		t.Fatalf("decode created Markdown metadata: %v", err)
	}
	markdownPath := "/api/v1/projects/" + project + "/artifacts/notes"
	markdownV2 := []byte("# Release notes v2\n")
	markdownUpdate := performRequest(handler, http.MethodPut, markdownPath, token, "text/markdown", markdownV2)
	var markdownUpdated storage.Metadata
	if markdownUpdate.Code != http.StatusOK || json.Unmarshal(markdownUpdate.Body.Bytes(), &markdownUpdated) != nil {
		t.Fatalf("update Markdown: status=%d body=%s", markdownUpdate.Code, markdownUpdate.Body.String())
	}
	if markdownUpdated.PublicURL != markdownCreated.PublicURL || !markdownUpdated.CreatedAt.Equal(markdownCreated.CreatedAt) {
		t.Errorf("Markdown update changed stable identity: before=%+v after=%+v", markdownCreated, markdownUpdated)
	}
	viewed := performRequest(handler, http.MethodGet, markdownUpdated.PublicURL, "", "", nil)
	if viewed.Code != http.StatusOK || !strings.Contains(viewed.Body.String(), "Release notes v2") {
		t.Errorf("updated Markdown view status=%d body=%q", viewed.Code, viewed.Body.String())
	}
	if source := performRequest(handler, http.MethodGet, markdownPath+"/source", token, "", nil); source.Code != http.StatusOK || !bytes.Equal(source.Body.Bytes(), markdownV2) {
		t.Errorf("updated Markdown source status=%d body=%q", source.Code, source.Body.Bytes())
	}

	// Compare project listings across REST and MCP, then remove the project through MCP.
	restProjectsResponse := performRequest(handler, http.MethodGet, "/api/v1/projects", token, "", nil)
	var restProjects []string
	if err := json.Unmarshal(restProjectsResponse.Body.Bytes(), &restProjects); err != nil {
		t.Fatalf("decode REST project list: %v", err)
	}
	mcpProjects := callMCPTool(t, session, "list_projects", map[string]any{})
	if mcpProjects.IsError || !reflect.DeepEqual(structuredMap(t, mcpProjects)["projects"], toAnySlice(restProjects)) {
		t.Errorf("MCP projects=%v REST projects=%v", structuredMap(t, mcpProjects)["projects"], restProjects)
	}
	restArtifactsResponse := performRequest(handler, http.MethodGet, "/api/v1/projects/"+project+"/artifacts", token, "", nil)
	var restArtifacts []storage.Metadata
	if err := json.Unmarshal(restArtifactsResponse.Body.Bytes(), &restArtifacts); err != nil {
		t.Fatalf("decode REST artifact list: %v", err)
	}
	mcpArtifacts := callMCPTool(t, session, "list_artifacts", map[string]any{"project": project})
	mcpArtifactValues := structuredMap(t, mcpArtifacts)["artifacts"].([]any)
	if mcpArtifacts.IsError || len(restArtifacts) != len(mcpArtifactValues) || len(restArtifacts) != 3 {
		t.Fatalf("MCP artifact list=%v REST artifact list=%+v", mcpArtifactValues, restArtifacts)
	}
	for i, metadataValue := range mcpArtifactValues {
		metadata := nestedMap(t, metadataValue)
		if metadata["artifact"] != restArtifacts[i].Artifact || metadata["format"] != string(restArtifacts[i].Format) || metadata["url"] != restArtifacts[i].PublicURL {
			t.Errorf("MCP artifact %d=%v does not match REST metadata %+v", i, metadata, restArtifacts[i])
		}
	}
	deleted := callMCPTool(t, session, "delete_project", map[string]any{"project": project, "confirm": project})
	if deleted.IsError || structuredMap(t, deleted)["deleted"] != true {
		t.Fatalf("delete project through MCP=%+v structured=%v", deleted, structuredMap(t, deleted))
	}
	if missing := performRequest(handler, http.MethodGet, "/api/v1/projects/"+project+"/artifacts", token, "", nil); missing.Code != http.StatusNotFound {
		t.Errorf("REST project lookup after MCP delete status=%d, want 404", missing.Code)
	}
}

func byteMustJSON(t *testing.T, value any) []byte {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal JSON value: %v", err)
	}
	return encoded
}

func connectTestMCPClient(t *testing.T, handler http.Handler, endpoint, token, origin string) *mcp.ClientSession {
	return connectTestMCPClientWithCapture(t, handler, endpoint, token, origin, nil)
}

func connectTestMCPClientWithCapture(t *testing.T, handler http.Handler, endpoint, token, origin string, capture func(requestBody, responseBody []byte)) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "aidrop-test", Version: "1.0.0"}, nil)
	transport := &mcp.StreamableClientTransport{
		Endpoint:             endpoint,
		HTTPClient:           &http.Client{Transport: inProcessRoundTripper{handler: handler, token: token, origin: origin, capture: capture}},
		DisableStandaloneSSE: true,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		t.Fatalf("connect MCP client: %v", err)
	}
	return session
}

type inProcessRoundTripper struct {
	handler http.Handler
	token   string
	origin  string
	capture func(requestBody, responseBody []byte)
}

func (b inProcessRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	clone := request.Clone(request.Context())
	clone.Header = request.Header.Clone()
	clone.Header.Set("Authorization", "Bearer "+b.token)
	if b.origin != "" {
		clone.Header.Set("Origin", b.origin)
	}
	var requestBody []byte
	if b.capture != nil && clone.Body != nil {
		requestBody, _ = io.ReadAll(clone.Body)
		_ = clone.Body.Close()
		clone.Body = io.NopCloser(bytes.NewReader(requestBody))
	}
	response := httptest.NewRecorder()
	b.handler.ServeHTTP(response, clone)
	if b.capture != nil {
		b.capture(requestBody, response.Body.Bytes())
	}
	return response.Result(), nil
}

type mcpFeedbackEnvelope struct {
	Tool                        string
	RequestBytes, ResponseBytes int
	Response                    []byte
}

func serveMCPTestRequest(handler http.Handler, request *http.Request) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func callMCPTool(t *testing.T, session *mcp.ClientSession, name string, arguments map[string]any) *mcp.CallToolResult {
	t.Helper()
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: arguments})
	if err != nil {
		t.Fatalf("call MCP tool %s: %v", name, err)
	}
	return result
}

func structuredMap(t *testing.T, result *mcp.CallToolResult) map[string]any {
	t.Helper()
	encoded, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatalf("marshal MCP structured result: %v", err)
	}
	var structured map[string]any
	if err := json.Unmarshal(encoded, &structured); err != nil {
		t.Fatalf("decode MCP structured result: %v", err)
	}
	return structured
}

func nestedMap(t *testing.T, value any) map[string]any {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal nested MCP result: %v", err)
	}
	var nested map[string]any
	if err := json.Unmarshal(encoded, &nested); err != nil {
		t.Fatalf("decode nested MCP result: %v", err)
	}
	return nested
}

func toAnySlice(values []string) []any {
	result := make([]any, len(values))
	for i, value := range values {
		result[i] = value
	}
	return result
}
