package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"aidrop/internal/config"
	"aidrop/internal/mdview"
	"aidrop/internal/storage"
)

const feedbackTestToken = "feedback-test-token"

func newFeedbackTestService(t *testing.T, origins ...string) (http.Handler, *storage.Repository) {
	t.Helper()
	repository, err := storage.OpenV2(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := repository.Close(); err != nil {
			t.Error(err)
		}
	})
	return NewHandler(config.Config{BearerToken: feedbackTestToken, AllowedOrigins: origins}, repository), repository
}

func uploadFeedbackTestArtifact(t *testing.T, handler http.Handler, method, project, artifact, mediaType string, source []byte) storage.Metadata {
	t.Helper()
	request := httptest.NewRequest(method, "/api/v1/projects/"+project+"/artifacts/"+artifact, bytes.NewReader(source))
	request.Header.Set("Authorization", "Bearer "+feedbackTestToken)
	request.Header.Set("Content-Type", mediaType)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusCreated && response.Code != http.StatusOK {
		t.Fatalf("%s artifact upload = %d, %s", method, response.Code, response.Body)
	}
	var metadata storage.Metadata
	if err := json.Unmarshal(response.Body.Bytes(), &metadata); err != nil {
		t.Fatal(err)
	}
	return metadata
}

func feedbackJSONRequest(handler http.Handler, method, path string, body []byte, headers map[string]string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, bytes.NewReader(body))
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func feedbackWriteHeaders() map[string]string {
	return map[string]string{"Content-Type": "application/json"}
}

func feedbackResultFrom(t *testing.T, response *httptest.ResponseRecorder) storage.FeedbackResult {
	t.Helper()
	var result storage.FeedbackResult
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode feedback result %q: %v", response.Body, err)
	}
	return result
}

func TestPublicFeedbackRESTAcrossRetainedRevisions(t *testing.T) {
	handler, repository := newFeedbackTestService(t)
	markdown := uploadFeedbackTestArtifact(t, handler, http.MethodPost, "demo", "notes", "text/markdown", []byte("# Notes\n\nOriginal text.\n"))
	updated := uploadFeedbackTestArtifact(t, handler, http.MethodPut, "demo", "notes", "text/markdown", []byte("# Notes v2\n\nUpdated text.\n"))
	archive := makeTestZIP(t, map[string][]byte{"index.html": []byte("<h1>Unique Selection</h1>")})
	zipRevision := uploadFeedbackTestArtifact(t, handler, http.MethodPost, "demo", "site", string(storage.FormatZIP), archive)
	updatedArchive := makeTestZIP(t, map[string][]byte{"index.html": []byte("<h1>Updated Selection</h1>")})
	updatedZIP := uploadFeedbackTestArtifact(t, handler, http.MethodPut, "demo", "site", string(storage.FormatZIP), updatedArchive)
	if updatedZIP.RevisionID == zipRevision.RevisionID {
		t.Fatal("ZIP update did not create a distinct retained revision")
	}

	markdownAnchor := storage.FeedbackAnchor{Type: storage.FeedbackMarkdownSource, MarkdownSource: &mdview.SourceSelection{
		Version: mdview.SourceVersion,
		Origin: mdview.Origin{
			RevisionRef:  mdview.RevisionRef{ArtifactID: markdown.ArtifactID, RevisionID: markdown.RevisionID},
			SourceSHA256: markdown.SourceSHA256,
		},
		ByteRange: mdview.ByteRange{StartByte: 2, EndByte: 7}, Quote: "Notes",
	}}
	markdownCreate := storage.CreateFeedbackInput{
		FeedbackWrite: storage.FeedbackWrite{
			ArtifactID: markdown.ArtifactID, RevisionID: markdown.RevisionID, OperationID: strings.Repeat("1", 32),
			FeedbackAuthorInput: storage.FeedbackAuthorInput{AuthorID: "reader-1", AuthorName: "Reader <One>", AuthorKind: "human"},
		},
		Anchor: markdownAnchor, Body: "<script>plain comment</script>",
	}
	markdownBody, err := json.Marshal(markdownCreate)
	if err != nil {
		t.Fatal(err)
	}
	restBase := "/api/v1/review/projects/demo/artifacts/"
	markdownPath := restBase + "notes"
	createdMarkdown := feedbackJSONRequest(handler, http.MethodPost, markdownPath+"/feedback", markdownBody, feedbackWriteHeaders())
	if createdMarkdown.Code != http.StatusCreated {
		t.Fatalf("POST Markdown feedback = %d, %s", createdMarkdown.Code, createdMarkdown.Body)
	}
	markdownResult := feedbackResultFrom(t, createdMarkdown)
	if markdownResult.SubmissionChannel != storage.FeedbackREST || markdownResult.IdentityStatus != "declared" ||
		markdownResult.AuthorID != "reader-1" || markdownResult.AuthorName != "Reader <One>" ||
		markdownResult.AuthorKind != "human" || markdownResult.Context.VerificationStatus != storage.FeedbackVerifiedSource {
		t.Fatalf("Markdown result attribution/context = %+v", markdownResult)
	}
	if strings.Contains(createdMarkdown.Body.String(), "Original text") || strings.Contains(createdMarkdown.Body.String(), "contributions") ||
		strings.Contains(createdMarkdown.Body.String(), "<script>") || strings.Contains(createdMarkdown.Body.String(), "Reader <One>") {
		t.Fatalf("feedback response leaked source, generated spans or executable-looking markup: %s", createdMarkdown.Body)
	}
	if createdMarkdown.Header().Get("Cache-Control") != "no-store" || createdMarkdown.Header().Get("X-AI-Drop-Feedback-Version") != "1" {
		t.Fatalf("write response headers = %v", createdMarkdown.Header())
	}

	projection, err := repository.LoadHTMLProjection(t.Context(), storage.HTMLRevision{
		Project: "demo", Artifact: "site", ArtifactID: zipRevision.ArtifactID, RevisionID: zipRevision.RevisionID,
	}, "index.html")
	if err != nil {
		t.Fatal(err)
	}
	storedCreate := storage.CreateFeedbackInput{
		FeedbackWrite: storage.FeedbackWrite{ArtifactID: zipRevision.ArtifactID, RevisionID: zipRevision.RevisionID, OperationID: strings.Repeat("2", 32)},
		Anchor: storage.FeedbackAnchor{Type: storage.FeedbackStoredProjection, StoredProjection: &storage.FeedbackStoredSelection{
			FilePath: projection.Path, FileSHA256: projection.SHA256,
			MappingVersion: projection.Version, Units: projection.Units,
			Start: 0, End: 6, Quote: "Unique",
		}},
		Body: "stored projection selection",
	}
	storedBody, _ := json.Marshal(storedCreate)
	zipPath := restBase + "site"
	createdStored := feedbackJSONRequest(handler, http.MethodPost, zipPath+"/feedback", storedBody, feedbackWriteHeaders())
	if createdStored.Code != http.StatusCreated {
		t.Fatalf("POST stored projection = %d, %s", createdStored.Code, createdStored.Body)
	}
	storedResult := feedbackResultFrom(t, createdStored)
	if storedResult.Context.VerificationStatus != storage.FeedbackVerifiedProjection || storedResult.SubmissionChannel != storage.FeedbackREST {
		t.Fatalf("stored projection was not verified through the route: %+v", storedResult)
	}

	webCreate := storage.CreateFeedbackInput{
		FeedbackWrite: storage.FeedbackWrite{ArtifactID: zipRevision.ArtifactID, RevisionID: zipRevision.RevisionID, OperationID: strings.Repeat("3", 32)},
		Anchor:        storage.FeedbackAnchor{Type: storage.FeedbackLiveHint, LiveHint: &storage.FeedbackLiveObservation{Quote: "Unique", Path: "index.html", DOMHint: "h1"}},
		Body:          "web route comment",
	}
	webBody, _ := json.Marshal(webCreate)
	webPath := "/_aidrop/review/projects/demo/artifacts/site"
	createdWeb := feedbackJSONRequest(handler, http.MethodPost, webPath+"/feedback", webBody, feedbackWriteHeaders())
	if createdWeb.Code != http.StatusCreated {
		t.Fatalf("POST viewer feedback = %d, %s", createdWeb.Code, createdWeb.Body)
	}
	webResult := feedbackResultFrom(t, createdWeb)
	if webResult.SubmissionChannel != storage.FeedbackWeb || webResult.Context.VerificationStatus != storage.FeedbackUnverified || webResult.Context.LivePageVerified {
		t.Fatalf("web route attribution/context = %+v", webResult)
	}

	var summary feedbackSummaryResponse
	summaryResponse := feedbackJSONRequest(handler, http.MethodGet, zipPath+"/summary", nil, nil)
	if summaryResponse.Code != http.StatusOK || summaryResponse.Header().Get("Cache-Control") != "no-store" || summaryResponse.Header().Get("ETag") == "" {
		t.Fatalf("GET summary = %d, %s, headers=%v", summaryResponse.Code, summaryResponse.Body, summaryResponse.Header())
	}
	if err := json.Unmarshal(summaryResponse.Body.Bytes(), &summary); err != nil {
		t.Fatal(err)
	}
	if summary.ThreadCount != 2 || summary.OpenThreadCount != 2 || summary.CommentCount != 2 || summary.Version != 2 {
		t.Fatalf("ZIP summary = %+v", summary)
	}
	filteredSummary := feedbackJSONRequest(handler, http.MethodGet, markdownPath+"/summary?revision_id="+markdown.RevisionID, nil, nil)
	if filteredSummary.Code != http.StatusOK {
		t.Fatalf("GET retained revision summary = %d, %s", filteredSummary.Code, filteredSummary.Body)
	}
	var oldSummary feedbackSummaryResponse
	if err := json.Unmarshal(filteredSummary.Body.Bytes(), &oldSummary); err != nil || oldSummary.ThreadCount != 1 || oldSummary.RevisionID != markdown.RevisionID {
		t.Fatalf("retained revision summary = %+v, %v", oldSummary, err)
	}
	if markdown.RevisionID == updated.RevisionID {
		t.Fatal("test update did not create a distinct retained revision")
	}
	if _, err := repository.GetRevisionMetadata("demo", "notes", markdown.RevisionID); err != nil {
		t.Fatalf("old Markdown revision was not retained: %v", err)
	}
	wrongOrigin := *markdownAnchor.MarkdownSource
	wrongOrigin.Origin.RevisionID = updated.RevisionID
	forgedSource := markdownCreate
	forgedSource.FeedbackWrite.OperationID = strings.Repeat("6", 32)
	forgedSource.Anchor = storage.FeedbackAnchor{Type: storage.FeedbackMarkdownSource, MarkdownSource: &wrongOrigin}
	forgedSourceBody, _ := json.Marshal(forgedSource)
	assertFeedbackError(t, feedbackJSONRequest(handler, http.MethodPost, markdownPath+"/feedback", forgedSourceBody, feedbackWriteHeaders()), http.StatusBadRequest, "invalid_feedback")

	wrongStored := storedCreate
	wrongStored.FeedbackWrite.OperationID = strings.Repeat("7", 32)
	wrongSelection := *storedCreate.Anchor.StoredProjection
	wrongSelection.FileSHA256 = strings.Repeat("d", 64)
	wrongStored.Anchor = storage.FeedbackAnchor{Type: storage.FeedbackStoredProjection, StoredProjection: &wrongSelection}
	wrongStoredBody, _ := json.Marshal(wrongStored)
	assertFeedbackError(t, feedbackJSONRequest(handler, http.MethodPost, zipPath+"/feedback", wrongStoredBody, feedbackWriteHeaders()), http.StatusBadRequest, "invalid_feedback")
	missingValidator := storedCreate
	missingValidator.FeedbackWrite.OperationID = strings.Repeat("8", 32)
	missingSelection := *storedCreate.Anchor.StoredProjection
	missingSelection.MappingVersion = ""
	missingValidator.Anchor = storage.FeedbackAnchor{Type: storage.FeedbackStoredProjection, StoredProjection: &missingSelection}
	missingValidatorBody, _ := json.Marshal(missingValidator)
	assertFeedbackError(t, feedbackJSONRequest(handler, http.MethodPost, zipPath+"/feedback", missingValidatorBody, feedbackWriteHeaders()), http.StatusBadRequest, "invalid_feedback")

	threadsResponse := feedbackJSONRequest(handler, http.MethodGet, restBase+"site/threads?limit=1", nil, nil)
	if threadsResponse.Code != http.StatusOK {
		t.Fatalf("GET threads page one = %d, %s", threadsResponse.Code, threadsResponse.Body)
	}
	var firstPage struct {
		Threads    []feedbackThreadResponse `json:"threads"`
		NextCursor string                   `json:"next_cursor"`
		Version    uint64                   `json:"version"`
	}
	if err := json.Unmarshal(threadsResponse.Body.Bytes(), &firstPage); err != nil || len(firstPage.Threads) != 1 || firstPage.NextCursor == "" {
		t.Fatalf("threads page one = %+v, %v", firstPage, err)
	}
	if firstPage.Threads[0].CreatedBy.SubmissionChannel != storage.FeedbackREST {
		t.Fatalf("thread creation attribution = %+v", firstPage.Threads[0])
	}
	secondPage := feedbackJSONRequest(handler, http.MethodGet, restBase+"site/threads?limit=1&cursor="+firstPage.NextCursor, nil, nil)
	if secondPage.Code != http.StatusOK {
		t.Fatalf("GET threads page two = %d, %s", secondPage.Code, secondPage.Body)
	}
	var nextPage struct {
		Threads []feedbackThreadResponse `json:"threads"`
	}
	if err := json.Unmarshal(secondPage.Body.Bytes(), &nextPage); err != nil || len(nextPage.Threads) != 1 || nextPage.Threads[0].Thread.ID == firstPage.Threads[0].Thread.ID {
		t.Fatalf("threads page two = %+v, %v", nextPage, err)
	}
	wrongScope := feedbackJSONRequest(handler, http.MethodGet, restBase+"site/threads?limit=2&cursor="+firstPage.NextCursor, nil, nil)
	if wrongScope.Code != http.StatusBadRequest {
		t.Fatalf("cursor with another limit = %d, %s", wrongScope.Code, wrongScope.Body)
	}
	webReplyInput := storage.PublicReplyFeedbackInput{
		FeedbackWrite: storage.FeedbackWrite{ArtifactID: zipRevision.ArtifactID, RevisionID: zipRevision.RevisionID, OperationID: strings.Repeat("5", 32)},
		Body:          "reply through viewer adapter",
	}
	webReplyBody, _ := json.Marshal(webReplyInput)
	webReply := feedbackJSONRequest(handler, http.MethodPost, webPath+"/threads/"+webResult.ThreadID+"/comments", webReplyBody, feedbackWriteHeaders())
	if webReply.Code != http.StatusCreated || feedbackResultFrom(t, webReply).SubmissionChannel != storage.FeedbackWeb {
		t.Fatalf("viewer reply = %d, %s", webReply.Code, webReply.Body)
	}

	replyInput := storage.PublicReplyFeedbackInput{
		FeedbackWrite: storage.FeedbackWrite{
			ArtifactID: markdown.ArtifactID, RevisionID: markdown.RevisionID, OperationID: strings.Repeat("4", 32),
			FeedbackAuthorInput: storage.FeedbackAuthorInput{AuthorID: "reader-1", AuthorName: "Reader <One>", AuthorKind: "human"},
		},
		Body: "second <plain> comment",
	}
	replyBody, _ := json.Marshal(replyInput)
	threadID := markdownResult.ThreadID
	replyPath := markdownPath + "/threads/" + threadID + "/comments"
	replyResponse := feedbackJSONRequest(handler, http.MethodPost, replyPath, replyBody, feedbackWriteHeaders())
	if replyResponse.Code != http.StatusCreated {
		t.Fatalf("POST reply = %d, %s", replyResponse.Code, replyResponse.Body)
	}
	replyResult := feedbackResultFrom(t, replyResponse)
	if replyResult.Action != storage.FeedbackReplied || replyResult.ThreadID != threadID || replyResult.SubmissionChannel != storage.FeedbackREST {
		t.Fatalf("reply result = %+v", replyResult)
	}
	replay := feedbackJSONRequest(handler, http.MethodPost, replyPath, replyBody, feedbackWriteHeaders())
	if replay.Code != http.StatusCreated || feedbackResultFrom(t, replay).CommentID != replyResult.CommentID {
		t.Fatalf("idempotent reply replay = %d, %s", replay.Code, replay.Body)
	}
	conflictingReply := replyInput
	conflictingReply.Body = "different intent with same operation ID"
	conflictingBody, _ := json.Marshal(conflictingReply)
	assertFeedbackError(t, feedbackJSONRequest(handler, http.MethodPost, replyPath, conflictingBody, feedbackWriteHeaders()), http.StatusConflict, "idempotency_conflict")

	comments := feedbackJSONRequest(handler, http.MethodGet, markdownPath+"/threads/"+threadID+"/comments", nil, nil)
	if comments.Code != http.StatusOK || comments.Header().Get("X-AI-Drop-Feedback-Version") != "2" {
		t.Fatalf("GET comments = %d, %s, headers=%v", comments.Code, comments.Body, comments.Header())
	}
	var commentPage struct {
		Comments []storage.FeedbackResult `json:"comments"`
	}
	if err := json.Unmarshal(comments.Body.Bytes(), &commentPage); err != nil || len(commentPage.Comments) != 2 {
		t.Fatalf("comment page = %+v, %v", commentPage, err)
	}
	if commentPage.Comments[0].Body == nil || *commentPage.Comments[0].Body != "<script>plain comment</script>" ||
		commentPage.Comments[1].AuthorName != "Reader <One>" || commentPage.Comments[1].IdentityStatus != "declared" {
		t.Fatalf("comment bodies/attribution = %+v", commentPage.Comments)
	}
	if strings.Contains(comments.Body.String(), "<script>") || strings.Contains(comments.Body.String(), "contributions") {
		t.Fatalf("comment JSON rendered markup or exposed generated spans: %s", comments.Body)
	}

	events := feedbackJSONRequest(handler, http.MethodGet, markdownPath+"/threads/"+threadID+"/events", nil, nil)
	if events.Code != http.StatusOK || strings.Contains(events.Body.String(), `"body"`) {
		t.Fatalf("GET body-free events = %d, %s", events.Code, events.Body)
	}
	staleCursor := feedbackJSONRequest(handler, http.MethodGet, restBase+"site/threads?limit=1&cursor="+firstPage.NextCursor, nil, nil)
	if staleCursor.Code != http.StatusConflict || !strings.Contains(staleCursor.Body.String(), "stale_cursor") {
		t.Fatalf("cursor after mutation = %d, %s", staleCursor.Code, staleCursor.Body)
	}
}

func TestFeedbackStrictSchemasQueriesAndBounds(t *testing.T) {
	handler, _ := newFeedbackTestService(t)
	metadata := uploadFeedbackTestArtifact(t, handler, http.MethodPost, "demo", "notes", "text/markdown", []byte("# Notes\n"))
	base := "/api/v1/review/projects/demo/artifacts/notes"
	valid := storage.CreateFeedbackInput{
		FeedbackWrite: storage.FeedbackWrite{ArtifactID: metadata.ArtifactID, RevisionID: metadata.RevisionID, OperationID: strings.Repeat("a", 32)},
		Anchor:        storage.FeedbackAnchor{Type: storage.FeedbackRevisionOnly}, Body: "valid",
	}
	validBody, _ := json.Marshal(valid)

	tests := []struct {
		name        string
		contentType string
		encoding    string
		body        []byte
		status      int
		code        string
	}{
		{name: "duplicate key", contentType: "application/json", body: []byte(`{"artifact_id":"` + metadata.ArtifactID + `","artifact_id":"` + metadata.ArtifactID + `"}`), status: http.StatusBadRequest, code: "invalid_feedback"},
		{name: "unknown field", contentType: "application/json", body: append(append([]byte(nil), validBody[:len(validBody)-1]...), []byte(`,"channel":"rest"}`)...), status: http.StatusBadRequest, code: "invalid_feedback"},
		{name: "trailing object", contentType: "application/json", body: append(append([]byte(nil), validBody...), []byte(` {}`)...), status: http.StatusBadRequest, code: "invalid_feedback"},
		{name: "unknown media type parameter", contentType: "application/json; profile=example", body: validBody, status: http.StatusUnsupportedMediaType, code: "unsupported_media_type"},
		{name: "form content type", contentType: "application/x-www-form-urlencoded", body: validBody, status: http.StatusUnsupportedMediaType, code: "unsupported_media_type"},
		{name: "encoded body", contentType: "application/json", encoding: "gzip", body: validBody, status: http.StatusUnsupportedMediaType, code: "unsupported_content_encoding"},
		{name: "raw body limit", contentType: "application/json", body: bytes.Repeat([]byte("x"), feedbackRawBodyLimit+1), status: http.StatusRequestEntityTooLarge, code: "payload_too_large"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			headers := map[string]string{"Content-Type": test.contentType}
			if test.encoding != "" {
				headers["Content-Encoding"] = test.encoding
			}
			response := feedbackJSONRequest(handler, http.MethodPost, base+"/feedback", test.body, headers)
			assertFeedbackError(t, response, test.status, test.code)
		})
	}
	acceptedJSON := feedbackJSONRequest(handler, http.MethodPost, base+"/feedback", validBody, map[string]string{
		"Content-Type": "application/json; charset=utf-8", "Content-Encoding": "identity",
	})
	if acceptedJSON.Code != http.StatusCreated {
		t.Fatalf("UTF-8 JSON parameters were rejected: %d %s", acceptedJSON.Code, acceptedJSON.Body)
	}
	oversizedComment := valid
	oversizedComment.OperationID = strings.Repeat("a", 31) + "b"
	oversizedComment.Body = strings.Repeat("x", 4097)
	oversizedCommentBody, _ := json.Marshal(oversizedComment)
	assertFeedbackError(t, feedbackJSONRequest(handler, http.MethodPost, base+"/feedback", oversizedCommentBody, feedbackWriteHeaders()), http.StatusBadRequest, "invalid_feedback")

	largeAnchor := []byte(`{"artifact_id":"` + metadata.ArtifactID + `","revision_id":"` + metadata.RevisionID + `","operation_id":"` + strings.Repeat("b", 32) + `","anchor":{"type":"live_hint","live_hint":{"quote":"` + strings.Repeat("x", feedbackAnchorLimit) + `"}},"body":"body"}`)
	anchorResponse := feedbackJSONRequest(handler, http.MethodPost, base+"/feedback", largeAnchor, feedbackWriteHeaders())
	assertFeedbackError(t, anchorResponse, http.StatusRequestEntityTooLarge, "anchor_too_large")

	malformedAnchor := []byte(`{"artifact_id":"` + metadata.ArtifactID + `","revision_id":"` + metadata.RevisionID + `","operation_id":"` + strings.Repeat("c", 32) + `","anchor":{"type":"revision_only","verification_status":"verified_source"},"body":"body"}`)
	assertFeedbackError(t, feedbackJSONRequest(handler, http.MethodPost, base+"/feedback", malformedAnchor, feedbackWriteHeaders()), http.StatusBadRequest, "invalid_feedback")
	forgedChannel := []byte(`{"artifact_id":"` + metadata.ArtifactID + `","revision_id":"` + metadata.RevisionID + `","operation_id":"` + strings.Repeat("d", 32) + `","anchor":{"type":"revision_only"},"body":"body","submission_channel":"management_mcp"}`)
	assertFeedbackError(t, feedbackJSONRequest(handler, http.MethodPost, base+"/feedback", forgedChannel, feedbackWriteHeaders()), http.StatusBadRequest, "invalid_feedback")
	queryCases := []struct {
		query string
		code  string
	}{
		{"?unknown=1", "invalid_query"},
		{"?revision_id=" + metadata.RevisionID + "&revision_id=" + metadata.RevisionID, "invalid_query"},
		{"?revision_id=%zz", "invalid_query"},
		{"?limit=01", "invalid_query"},
		{"?cursor=", "invalid_cursor"},
	}
	for _, test := range queryCases {
		response := feedbackJSONRequest(handler, http.MethodGet, base+"/threads"+test.query, nil, nil)
		assertFeedbackError(t, response, http.StatusBadRequest, test.code)
	}
	assertFeedbackError(t, feedbackJSONRequest(handler, http.MethodGet, base+"/schema?revision_id="+metadata.RevisionID, nil, nil), http.StatusBadRequest, "invalid_query")
	assertFeedbackError(t, feedbackJSONRequest(handler, http.MethodPost, base+"/feedback?ignored=1", validBody, feedbackWriteHeaders()), http.StatusBadRequest, "invalid_query")
	assertFeedbackError(t, feedbackJSONRequest(handler, http.MethodGet, base+"/summary?revision_id="+strings.Repeat("e", 32), nil, nil), http.StatusNotFound, "feedback_unavailable")
	wrongArtifact := valid
	wrongArtifact.ArtifactID = strings.Repeat("f", 32)
	wrongArtifact.OperationID = strings.Repeat("9", 32)
	wrongBody, _ := json.Marshal(wrongArtifact)
	assertFeedbackError(t, feedbackJSONRequest(handler, http.MethodPost, base+"/feedback", wrongBody, feedbackWriteHeaders()), http.StatusNotFound, "feedback_unavailable")

	schemaResponse := feedbackJSONRequest(handler, http.MethodGet, base+"/schema", nil, nil)
	if schemaResponse.Code != http.StatusOK {
		t.Fatalf("GET schema = %d, %s", schemaResponse.Code, schemaResponse.Body)
	}
	var schema map[string]any
	if err := json.Unmarshal(schemaResponse.Body.Bytes(), &schema); err != nil {
		t.Fatal(err)
	}
	cors, _ := schema["cors"].(map[string]any)
	managementMethods, _ := cors["management_methods"].(map[string]any)
	managementHeaders, _ := cors["management_request_headers"].([]any)
	if schema["schema_version"] != float64(1) || schema["$defs"] == nil || schema["operations"] == nil ||
		!strings.Contains(schemaResponse.Body.String(), "8192") || !strings.Contains(schemaResponse.Body.String(), "4096") ||
		!strings.Contains(schemaResponse.Body.String(), "stored_projection_unavailable") ||
		managementMethods["resolve_reopen"] != "PATCH" || managementMethods["delete_comment"] != "POST" ||
		len(managementHeaders) != 2 || strings.Contains(schemaResponse.Body.String(), feedbackTestToken) {
		t.Fatalf("published schema misses contract bounds/errors or leaks credentials: %s", schemaResponse.Body)
	}
}

func TestFeedbackOriginsModerationAndManagementBoundary(t *testing.T) {
	handler, _ := newFeedbackTestService(t, "https://review.example")
	metadata := uploadFeedbackTestArtifact(t, handler, http.MethodPost, "demo", "notes", "text/markdown", []byte("# Notes\n"))
	base := "/api/v1/review/projects/demo/artifacts/notes"
	input := storage.CreateFeedbackInput{
		FeedbackWrite: storage.FeedbackWrite{ArtifactID: metadata.ArtifactID, RevisionID: metadata.RevisionID, OperationID: strings.Repeat("1", 32)},
		Anchor:        storage.FeedbackAnchor{Type: storage.FeedbackRevisionOnly}, Body: "moderation target",
	}
	body, _ := json.Marshal(input)
	created := feedbackJSONRequest(handler, http.MethodPost, base+"/feedback", body, feedbackWriteHeaders())
	if created.Code != http.StatusCreated {
		t.Fatalf("public create = %d, %s", created.Code, created.Body)
	}
	result := feedbackResultFrom(t, created)
	threadPath := "/api/v1/projects/demo/artifacts/notes/feedback/threads/" + result.ThreadID
	moderationBody := []byte(`{"artifact_id":"` + metadata.ArtifactID + `","revision_id":"` + metadata.RevisionID + `","operation_id":"` + strings.Repeat("2", 32) + `","action":"resolve","expected_version":1}`)
	unauthorized := feedbackJSONRequest(handler, http.MethodPatch, threadPath, moderationBody, feedbackWriteHeaders())
	assertFeedbackError(t, unauthorized, http.StatusUnauthorized, "unauthorized")

	for _, origin := range []string{"null", "https://foreign.example", "http://review.example/path", ""} {
		request := httptest.NewRequest(http.MethodGet, "http://service"+base+"/summary", nil)
		if origin != "" {
			request.Header.Set("Origin", origin)
		} else {
			request.Header.Add("Origin", "https://review.example")
			request.Header.Add("Origin", "https://review.example")
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		assertFeedbackError(t, response, http.StatusForbidden, "invalid_origin")
		if response.Header().Get("Cache-Control") != "no-store" || !headerContainsToken(response.Header().Values("Vary"), "Origin") {
			t.Errorf("rejected Origin headers = %v", response.Header())
		}
	}

	preflight := httptest.NewRequest(http.MethodOptions, "http://service"+base+"/feedback", nil)
	preflight.Header.Set("Origin", "https://review.example")
	preflight.Header.Set("Access-Control-Request-Method", http.MethodPost)
	preflight.Header.Set("Access-Control-Request-Headers", "content-type")
	preflightResponse := httptest.NewRecorder()
	handler.ServeHTTP(preflightResponse, preflight)
	if preflightResponse.Code != http.StatusNoContent || preflightResponse.Header().Get("Access-Control-Allow-Origin") != "https://review.example" ||
		preflightResponse.Header().Get("Access-Control-Allow-Credentials") != "" ||
		!headerContainsToken(preflightResponse.Header().Values("Access-Control-Expose-Headers"), "Retry-After") {
		t.Fatalf("public CORS preflight = %d, headers=%v, %s", preflightResponse.Code, preflightResponse.Header(), preflightResponse.Body)
	}
	form := feedbackJSONRequest(handler, http.MethodPost, base+"/feedback", []byte("body=hi"), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded", "Origin": "https://review.example",
	})
	assertFeedbackError(t, form, http.StatusUnsupportedMediaType, "unsupported_media_type")

	patchPreflight := httptest.NewRequest(http.MethodOptions, "http://service"+threadPath, nil)
	patchPreflight.Header.Set("Origin", "https://review.example")
	patchPreflight.Header.Set("Access-Control-Request-Method", http.MethodPatch)
	patchPreflight.Header.Set("Access-Control-Request-Headers", "authorization, content-type")
	patchResponse := httptest.NewRecorder()
	handler.ServeHTTP(patchResponse, patchPreflight)
	if patchResponse.Code != http.StatusNoContent || patchResponse.Header().Get("Access-Control-Allow-Methods") != http.MethodPatch {
		t.Fatalf("exact PATCH preflight = %d, %v, %s", patchResponse.Code, patchResponse.Header(), patchResponse.Body)
	}
	wrongPatch := httptest.NewRequest(http.MethodOptions, "http://service/api/v1/projects/demo", nil)
	wrongPatch.Header.Set("Origin", "https://review.example")
	wrongPatch.Header.Set("Access-Control-Request-Method", http.MethodPatch)
	wrongPatch.Header.Set("Access-Control-Request-Headers", "authorization, content-type")
	wrongPatchResponse := httptest.NewRecorder()
	handler.ServeHTTP(wrongPatchResponse, wrongPatch)
	if wrongPatchResponse.Code != http.StatusForbidden {
		t.Fatalf("PATCH preflight outside moderation route = %d, %s", wrongPatchResponse.Code, wrongPatchResponse.Body)
	}

	moderationHeaders := map[string]string{"Authorization": "Bearer " + feedbackTestToken, "Content-Type": "application/json"}
	resolved := feedbackJSONRequest(handler, http.MethodPatch, threadPath, moderationBody, moderationHeaders)
	if resolved.Code != http.StatusOK {
		t.Fatalf("PATCH resolve = %d, %s", resolved.Code, resolved.Body)
	}
	resolvedResult := feedbackResultFrom(t, resolved)
	if resolvedResult.Action != storage.FeedbackResolved || resolvedResult.SubmissionChannel != storage.FeedbackREST {
		t.Fatalf("moderation result = %+v", resolvedResult)
	}
	staleBody := []byte(`{"artifact_id":"` + metadata.ArtifactID + `","revision_id":"` + metadata.RevisionID + `","operation_id":"` + strings.Repeat("3", 32) + `","action":"reopen","expected_version":1}`)
	assertFeedbackError(t, feedbackJSONRequest(handler, http.MethodPatch, threadPath, staleBody, moderationHeaders), http.StatusConflict, "stale_version")

	commentPath := threadPath + "/comments/" + result.CommentID + "/delete"
	deleteBody := []byte(`{"artifact_id":"` + metadata.ArtifactID + `","revision_id":"` + metadata.RevisionID + `","operation_id":"` + strings.Repeat("4", 32) + `","expected_version":2}`)
	deleted := feedbackJSONRequest(handler, http.MethodPost, commentPath, deleteBody, moderationHeaders)
	if deleted.Code != http.StatusOK || feedbackResultFrom(t, deleted).Action != storage.FeedbackCommentDeleted {
		t.Fatalf("POST comment deletion = %d, %s", deleted.Code, deleted.Body)
	}
	comments := feedbackJSONRequest(handler, http.MethodGet, base+"/threads/"+result.ThreadID+"/comments", nil, nil)
	var remaining struct {
		Comments []storage.FeedbackResult `json:"comments"`
	}
	if comments.Code != http.StatusOK || json.Unmarshal(comments.Body.Bytes(), &remaining) != nil || len(remaining.Comments) != 0 {
		t.Fatalf("comments after deletion = %d, %+v, %s", comments.Code, remaining, comments.Body)
	}
	events := feedbackJSONRequest(handler, http.MethodGet, base+"/threads/"+result.ThreadID+"/events", nil, nil)
	if events.Code != http.StatusOK || strings.Contains(events.Body.String(), `"body"`) || !strings.Contains(events.Body.String(), `"deleted":true`) {
		t.Fatalf("body-free tombstone events = %d, %s", events.Code, events.Body)
	}
	management := feedbackJSONRequest(handler, http.MethodDelete, "/api/v1/projects/demo/artifacts/notes", nil, nil)
	assertFeedbackError(t, management, http.StatusUnauthorized, "unauthorized")
	mcp := feedbackJSONRequest(handler, http.MethodPost, "/mcp", []byte(`{}`), map[string]string{"Content-Type": "application/json"})
	assertFeedbackError(t, mcp, http.StatusUnauthorized, "unauthorized")
}

func TestFeedbackCursorDetectsArtifactRecreation(t *testing.T) {
	handler, _ := newFeedbackTestService(t)
	metadata := uploadFeedbackTestArtifact(t, handler, http.MethodPost, "demo", "recreated", "text/markdown", []byte("# Original\n"))
	base := "/api/v1/review/projects/demo/artifacts/recreated"
	for i := 1; i <= 2; i++ {
		input := storage.CreateFeedbackInput{
			FeedbackWrite: storage.FeedbackWrite{ArtifactID: metadata.ArtifactID, RevisionID: metadata.RevisionID, OperationID: fmt.Sprintf("%032x", i)},
			Anchor:        storage.FeedbackAnchor{Type: storage.FeedbackRevisionOnly}, Body: "comment",
		}
		body, _ := json.Marshal(input)
		response := feedbackJSONRequest(handler, http.MethodPost, base+"/feedback", body, feedbackWriteHeaders())
		if response.Code != http.StatusCreated {
			t.Fatalf("create %d = %d, %s", i, response.Code, response.Body)
		}
	}
	page := feedbackJSONRequest(handler, http.MethodGet, base+"/threads?limit=1", nil, nil)
	var cursorPage struct {
		NextCursor string `json:"next_cursor"`
	}
	if err := json.Unmarshal(page.Body.Bytes(), &cursorPage); err != nil || cursorPage.NextCursor == "" {
		t.Fatalf("first page cursor = %+v, %v", cursorPage, err)
	}
	delete := httptest.NewRequest(http.MethodDelete, "/api/v1/projects/demo/artifacts/recreated", nil)
	delete.Header.Set("Authorization", "Bearer "+feedbackTestToken)
	deleteResponse := httptest.NewRecorder()
	handler.ServeHTTP(deleteResponse, delete)
	if deleteResponse.Code != http.StatusNoContent {
		t.Fatalf("delete artifact = %d, %s", deleteResponse.Code, deleteResponse.Body)
	}
	newMetadata := uploadFeedbackTestArtifact(t, handler, http.MethodPost, "demo", "recreated", "text/markdown", []byte("# Replacement\n"))
	if newMetadata.ArtifactID == metadata.ArtifactID {
		t.Fatal("recreated artifact reused the old identity")
	}
	stale := feedbackJSONRequest(handler, http.MethodGet, base+"/threads?limit=1&cursor="+cursorPage.NextCursor, nil, nil)
	assertFeedbackError(t, stale, http.StatusConflict, "stale_cursor")
}

func TestFeedbackRESTRetryPublicationAndDeleteRaces(t *testing.T) {
	handler, _ := newFeedbackTestService(t)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client := server.Client()

	type raceResponse struct {
		status int
		body   []byte
		err    error
	}
	newRequest := func(method, path string, body []byte, management bool) *http.Request {
		t.Helper()
		request, err := http.NewRequest(method, server.URL+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if len(body) != 0 {
			request.Header.Set("Content-Type", "application/json")
		}
		if management {
			request.Header.Set("Authorization", "Bearer "+feedbackTestToken)
		}
		return request
	}
	doPair := func(first, second *http.Request) [2]raceResponse {
		t.Helper()
		start := make(chan struct{})
		results := make(chan struct {
			index int
			value raceResponse
		}, 2)
		for i, request := range []*http.Request{first, second} {
			go func(index int, request *http.Request) {
				<-start
				response, err := client.Do(request)
				if err != nil {
					results <- struct {
						index int
						value raceResponse
					}{index, raceResponse{err: err}}
					return
				}
				defer response.Body.Close()
				body, err := io.ReadAll(response.Body)
				results <- struct {
					index int
					value raceResponse
				}{index, raceResponse{status: response.StatusCode, body: body, err: err}}
			}(i, request)
		}
		close(start)
		var responses [2]raceResponse
		for range responses {
			result := <-results
			responses[result.index] = result.value
		}
		return responses
	}
	createBody := func(metadata storage.Metadata, operation string) []byte {
		t.Helper()
		body, err := json.Marshal(storage.CreateFeedbackInput{
			FeedbackWrite: storage.FeedbackWrite{
				ArtifactID: metadata.ArtifactID, RevisionID: metadata.RevisionID, OperationID: operation,
			},
			Anchor: storage.FeedbackAnchor{Type: storage.FeedbackRevisionOnly}, Body: "race-safe feedback",
		})
		if err != nil {
			t.Fatal(err)
		}
		return body
	}

	retryMeta := uploadFeedbackTestArtifact(t, handler, http.MethodPost, "demo", "retry-race", "text/markdown", []byte("# Retry\n"))
	retryPath := "/api/v1/review/projects/demo/artifacts/retry-race/feedback"
	retryBody := createBody(retryMeta, strings.Repeat("1", 32))
	retry := doPair(newRequest(http.MethodPost, retryPath, retryBody, false), newRequest(http.MethodPost, retryPath, retryBody, false))
	var first, second storage.FeedbackResult
	if retry[0].err != nil || retry[1].err != nil || retry[0].status != http.StatusCreated || retry[1].status != http.StatusCreated ||
		json.Unmarshal(retry[0].body, &first) != nil || json.Unmarshal(retry[1].body, &second) != nil ||
		first.ThreadID != second.ThreadID || first.CommentID != second.CommentID {
		t.Fatalf("concurrent REST retry results = %+v, %+v; bodies %s / %s", retry[0], retry[1], retry[0].body, retry[1].body)
	}

	publishMeta := uploadFeedbackTestArtifact(t, handler, http.MethodPost, "demo", "publish-race", "text/markdown", []byte("# Original\n"))
	publishPath := "/api/v1/projects/demo/artifacts/publish-race"
	feedbackPath := "/api/v1/review/projects/demo/artifacts/publish-race/feedback"
	updateRequest := newRequest(http.MethodPut, publishPath, []byte("# Updated\n"), true)
	updateRequest.Header.Set("Content-Type", "text/markdown")
	publishRace := doPair(
		newRequest(http.MethodPost, feedbackPath, createBody(publishMeta, strings.Repeat("2", 32)), false),
		updateRequest,
	)
	if publishRace[0].err != nil || publishRace[1].err != nil || publishRace[0].status != http.StatusCreated || publishRace[1].status != http.StatusOK {
		t.Fatalf("feedback/publication race = %+v, %+v", publishRace[0], publishRace[1])
	}
	oldRevision := feedbackJSONRequest(handler, http.MethodGet,
		"/api/v1/review/projects/demo/artifacts/publish-race/summary?revision_id="+publishMeta.RevisionID, nil, nil)
	var summary feedbackSummaryResponse
	if oldRevision.Code != http.StatusOK || json.Unmarshal(oldRevision.Body.Bytes(), &summary) != nil || summary.ThreadCount != 1 {
		t.Fatalf("feedback on retained revision after publication race = %d, %s", oldRevision.Code, oldRevision.Body)
	}

	deleteMeta := uploadFeedbackTestArtifact(t, handler, http.MethodPost, "demo", "delete-race", "text/markdown", []byte("# Delete\n"))
	deletePath := "/api/v1/projects/demo/artifacts/delete-race"
	deleteFeedbackPath := "/api/v1/review/projects/demo/artifacts/delete-race/feedback"
	deleteRace := doPair(
		newRequest(http.MethodPost, deleteFeedbackPath, createBody(deleteMeta, strings.Repeat("3", 32)), false),
		newRequest(http.MethodDelete, deletePath, nil, true),
	)
	if deleteRace[0].err != nil || deleteRace[1].err != nil || deleteRace[1].status != http.StatusNoContent ||
		(deleteRace[0].status != http.StatusCreated && deleteRace[0].status != http.StatusNotFound) {
		t.Fatalf("feedback/delete race = %+v, %+v", deleteRace[0], deleteRace[1])
	}
	if deleteRace[0].status == http.StatusNotFound && !bytes.Contains(deleteRace[0].body, []byte("feedback_unavailable")) {
		t.Fatalf("feedback/delete race error = %s", deleteRace[0].body)
	}
	assertFeedbackError(t, feedbackJSONRequest(handler, http.MethodGet,
		"/api/v1/review/projects/demo/artifacts/delete-race/summary", nil, nil), http.StatusNotFound, "feedback_unavailable")
}

func TestFeedbackAdmissionBoundsAndUncertainTimeout(t *testing.T) {
	gate := newFeedbackGate()
	var releases []func()
	for i := 0; i < feedbackActiveLimit; i++ {
		release, ok := gate.acquire(time.Now().Add(5 * time.Second))
		if !ok {
			t.Fatalf("active admission %d failed", i)
		}
		releases = append(releases, release)
	}
	queued := make(chan func(), feedbackQueueLimit)
	for i := 0; i < feedbackQueueLimit; i++ {
		go func() {
			release, ok := gate.acquire(time.Now().Add(5 * time.Second))
			if ok {
				queued <- release
			}
		}()
	}
	deadline := time.Now().Add(time.Second)
	for {
		gate.mu.Lock()
		waiting := gate.waiting
		gate.mu.Unlock()
		if waiting == feedbackQueueLimit {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("queued admissions=%d, want %d", waiting, feedbackQueueLimit)
		}
		time.Sleep(time.Millisecond)
	}
	if _, ok := gate.acquire(time.Now().Add(5 * time.Second)); ok {
		t.Fatal("ninth queued admission succeeded")
	}
	for _, release := range releases {
		release()
	}
	for i := 0; i < feedbackQueueLimit; i++ {
		select {
		case release := <-queued:
			release()
		case <-time.After(time.Second):
			t.Fatal("queued request was not admitted after capacity opened")
		}
	}

	releaseCount := make(chan struct{})
	workerStarted := make(chan struct{})
	unblock := make(chan struct{})
	lease := newFeedbackLease(func() { close(releaseCount) })
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	state := feedbackRequestState{deadline: time.Now().Add(30 * time.Millisecond), lease: lease}
	r = r.WithContext(context.WithValue(r.Context(), feedbackRequestKey{}, state))
	response := httptest.NewRecorder()
	_, _, completed := runFeedbackWork(response, r, strings.Repeat("a", 32), true, func() (string, error) {
		close(workerStarted)
		<-unblock
		return "done", nil
	})
	<-workerStarted
	lease.done() // The handler returned, but storage still owns one admission reference.
	if completed || !strings.Contains(response.Body.String(), "feedback_outcome_uncertain") ||
		!strings.Contains(response.Body.String(), strings.Repeat("a", 32)) {
		t.Fatalf("started write timeout completed=%v response=%s", completed, response.Body)
	}
	select {
	case <-releaseCount:
		t.Fatal("active slot released while the started storage work was still running")
	default:
	}
	close(unblock)
	select {
	case <-releaseCount:
	case <-time.After(time.Second):
		t.Fatal("active slot was not released when storage work settled")
	}
}

func TestFeedbackSlowBodyHonorsServerReadDeadline(t *testing.T) {
	handler, _ := newFeedbackTestService(t)
	metadata := uploadFeedbackTestArtifact(t, handler, http.MethodPost, "demo", "slow", "text/markdown", []byte("# Slow\n"))
	base := "/api/v1/review/projects/demo/artifacts/slow/feedback"
	oldBudget := feedbackBudget
	feedbackBudget = 150 * time.Millisecond
	t.Cleanup(func() { feedbackBudget = oldBudget })
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	reader, writer := io.Pipe()
	request, err := http.NewRequest(http.MethodPost, server.URL+base, reader)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	done := make(chan struct {
		response *http.Response
		err      error
	}, 1)
	go func() {
		response, err := http.DefaultClient.Do(request)
		done <- struct {
			response *http.Response
			err      error
		}{response, err}
	}()
	partial := []byte(`{"artifact_id":"` + metadata.ArtifactID)
	if _, err := writer.Write(partial); err != nil {
		t.Fatal(err)
	}
	select {
	case outcome := <-done:
		_ = writer.CloseWithError(context.Canceled)
		if outcome.err != nil {
			t.Fatal(outcome.err)
		}
		defer outcome.response.Body.Close()
		body, _ := io.ReadAll(outcome.response.Body)
		if outcome.response.StatusCode != http.StatusServiceUnavailable || !bytes.Contains(body, []byte("feedback_timeout")) {
			t.Fatalf("slow body response = %d, %s", outcome.response.StatusCode, body)
		}
	case <-time.After(2 * time.Second):
		_ = writer.CloseWithError(context.Canceled)
		t.Fatal("slow request body was not bounded by the server read deadline")
	}
}

func assertFeedbackError(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	var value map[string]any
	if response.Code != status || json.Unmarshal(response.Body.Bytes(), &value) != nil || value["code"] != code {
		t.Fatalf("feedback response = %d %s, want %d %s", response.Code, response.Body, status, code)
	}
}

func TestFeedbackGateReturnsRetryAfterAtCapacity(t *testing.T) {
	handler, _ := newFeedbackTestService(t)
	var releases []func()
	for i := 0; i < feedbackActiveLimit; i++ {
		release, ok := processFeedbackGate.acquire(time.Now().Add(5 * time.Second))
		if !ok {
			t.Fatalf("active process gate admission %d failed", i)
		}
		releases = append(releases, release)
	}
	queued := make(chan func(), feedbackQueueLimit)
	for i := 0; i < feedbackQueueLimit; i++ {
		go func() {
			release, ok := processFeedbackGate.acquire(time.Now().Add(5 * time.Second))
			if ok {
				queued <- release
			}
		}()
	}
	deadline := time.Now().Add(time.Second)
	for {
		processFeedbackGate.mu.Lock()
		waiting := processFeedbackGate.waiting
		processFeedbackGate.mu.Unlock()
		if waiting == feedbackQueueLimit {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("process queue count=%d, want %d", waiting, feedbackQueueLimit)
		}
		time.Sleep(time.Millisecond)
	}
	request := httptest.NewRequest(http.MethodGet, "http://localhost/api/v1/review/projects/demo/artifacts/site/summary", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	assertFeedbackError(t, response, http.StatusTooManyRequests, "feedback_overloaded")
	if response.Header().Get("Retry-After") != "2" || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("overload headers = %v", response.Header())
	}
	for _, release := range releases {
		release()
	}
	for i := 0; i < feedbackQueueLimit; i++ {
		select {
		case release := <-queued:
			release()
		case <-time.After(time.Second):
			t.Fatal("queued process request did not settle")
		}
	}
}

func TestFeedbackPreStorageTimeoutIsDeterminate(t *testing.T) {
	lease := newFeedbackLease(func() {})
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r = r.WithContext(context.WithValue(r.Context(), feedbackRequestKey{}, feedbackRequestState{
		deadline: time.Now().Add(-time.Millisecond), lease: lease,
	}))
	called := false
	response := httptest.NewRecorder()
	_, _, completed := runFeedbackWork(response, r, strings.Repeat("a", 32), true, func() (string, error) {
		called = true
		return "", errors.New("must not run")
	})
	lease.done()
	if completed || called {
		t.Fatalf("pre-storage timeout completed=%v fn-called=%v", completed, called)
	}
	assertFeedbackError(t, response, http.StatusServiceUnavailable, "feedback_timeout")
	if strings.Contains(response.Body.String(), "feedback_outcome_uncertain") || !strings.Contains(response.Body.String(), strings.Repeat("a", 32)) {
		t.Fatalf("pre-storage timeout identity/result = %s", response.Body)
	}
}
