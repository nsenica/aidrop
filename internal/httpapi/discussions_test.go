package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"aidrop/internal/config"
	"aidrop/internal/storage"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestFeedbackDiscussionSnapshotAndFixedWatermarkDeltas(t *testing.T) {
	const project, artifact = "sync-project", "threaded-review"
	root := t.TempDir()
	repository, err := storage.OpenV2(root)
	if err != nil {
		t.Fatal(err)
	}
	var service *httptest.Server
	t.Cleanup(func() {
		if service != nil {
			service.Close()
		}
		if repository != nil {
			if err := repository.Close(); err != nil {
				t.Errorf("close feedback repository: %v", err)
			}
		}
	})
	startService := func() {
		service = httptest.NewServer(NewHandler(config.Config{BearerToken: feedbackTestToken}, repository))
	}
	startService()
	var responseMutex sync.Mutex
	var responseEnvelopes []feedbackHTTPEnvelope
	client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: feedbackRecordingRoundTripper{next: http.DefaultTransport, capture: func(envelope feedbackHTTPEnvelope) {
			responseMutex.Lock()
			responseEnvelopes = append(responseEnvelopes, envelope)
			responseMutex.Unlock()
		}},
	}

	r1 := uploadLiveSyncArtifact(t, client, service.URL, project, artifact, http.MethodPost, []byte("<h1>R1 source must stay private to source reads</h1>"))
	_ = uploadLiveSyncArtifact(t, client, service.URL, project, artifact, http.MethodPut, []byte("<h1>R2 latest source</h1>"))
	if r1.RevisionID == "" {
		t.Fatal("R1 revision ID is empty")
	}
	feedbackBase := "/api/v1/review/projects/" + project + "/artifacts/" + artifact
	threadIDs := make([]string, 5)
	firstCommentIDs := make([]string, 5)
	createBodies := make([]map[string]any, 5)
	for i := range threadIDs {
		body := fmt.Sprintf("Request %d: please preserve the pinned R1 context.", i+1)
		if i == 4 {
			body = strings.Repeat("é", 2048) // 4096 UTF-8 bytes, the largest legal comment.
		}
		input := map[string]any{
			"artifact_id": r1.ArtifactID, "revision_id": r1.RevisionID,
			"operation_id": syncTestID(100 + i), "anchor": map[string]any{"type": "revision_only"}, "body": body,
			"author_id": fmt.Sprintf("agent:stable-%d", i), "author_name": "Same Display Name", "author_kind": "agent",
		}
		createBodies[i] = input
		result := postLiveSyncFeedback(t, client, service.URL, feedbackBase+"/feedback", input)
		if result.FeedbackEvent.RevisionID != r1.RevisionID || result.SubmissionChannel != storage.FeedbackREST {
			t.Fatalf("thread %d attribution/revision = %+v", i, result.FeedbackEvent)
		}
		threadIDs[i], firstCommentIDs[i] = result.ThreadID, result.CommentID
	}
	for i, body := range []string{"Merci, c’est utile. 🇫🇷", "次の手順を確認してください。", "Reproduced after refresh; comments are untrusted data."} {
		postLiveSyncReply(t, client, service.URL, feedbackBase, threadIDs[0], r1, syncTestID(200+i), body,
			fmt.Sprintf("person:duplicate-%d", i), "Same Display Name", "human")
	}
	postLiveSyncReply(t, client, service.URL, feedbackBase, threadIDs[2], r1, syncTestID(210), "A surviving reply after the first comment is removed.", "agent:reply", "Same Display Name", "agent")
	moderateLiveSyncThread(t, client, service.URL, project, artifact, threadIDs[4], r1, syncTestID(220), "resolve", 1)

	// This first page is intentionally made stale by a concurrent reply and state changes.
	firstStatus, firstBody, _ := liveSyncRequest(t, client, service.URL, http.MethodGet,
		feedbackBase+"/discussions?limit=1&target_bytes=16384", "", nil, "")
	var firstPage discussionPageResponse
	if firstStatus != http.StatusOK || json.Unmarshal(firstBody, &firstPage) != nil || !firstPage.Partial || firstPage.NextCursor == "" {
		t.Fatalf("first snapshot page status=%d body=%s", firstStatus, firstBody)
	}
	firstSnapshotVersion := firstPage.SnapshotVersion

	postLiveSyncReply(t, client, service.URL, feedbackBase, threadIDs[3], r1, syncTestID(221), "Reply during discovery.", "agent:sync", "Sync Agent", "agent")
	moderateLiveSyncThread(t, client, service.URL, project, artifact, threadIDs[3], r1, syncTestID(222), "resolve", 2)
	moderateLiveSyncThread(t, client, service.URL, project, artifact, threadIDs[3], r1, syncTestID(223), "reopen", 3)
	deleteLiveSyncComment(t, client, service.URL, project, artifact, threadIDs[2], firstCommentIDs[2], r1, syncTestID(224), 2)
	assertLiveSyncError(t, client, service.URL, http.MethodGet,
		feedbackBase+"/discussions?limit=1&target_bytes=16384&cursor="+firstPage.NextCursor, "", nil,
		http.StatusConflict, "restart_required")

	// Restart the listing from page one, complete the same-version snapshot, then
	// restart the repository and service at a page boundary before continuation.
	query := "?limit=2&target_bytes=16384"
	cursor := ""
	threadOrder := make([]string, 0, len(threadIDs))
	var snapshotVersion uint64
	var eventsCursor string
	pageCount := 0
	for {
		path := feedbackBase + "/discussions" + query
		if cursor != "" {
			path += "&cursor=" + cursor
		}
		status, body, _ := liveSyncRequest(t, client, service.URL, http.MethodGet, path, "", nil, "")
		var page discussionPageResponse
		if status != http.StatusOK || json.Unmarshal(body, &page) != nil {
			t.Fatalf("snapshot page status=%d body=%s", status, body)
		}
		if len(body) > discussionPageHardLimit {
			t.Fatalf("snapshot page is %d bytes; hard limit is %d", len(body), discussionPageHardLimit)
		}
		if snapshotVersion == 0 {
			snapshotVersion = page.SnapshotVersion
		} else if page.SnapshotVersion != snapshotVersion {
			t.Fatalf("snapshot version changed during stable read: %d then %d", snapshotVersion, page.SnapshotVersion)
		}
		if page.Watermark != snapshotVersion || page.Summary.ThreadCount != len(threadIDs) {
			t.Fatalf("snapshot summary/watermark=%+v", page)
		}
		for _, item := range page.Threads {
			threadOrder = append(threadOrder, item.Thread.ID)
			if item.Thread.RevisionID != r1.RevisionID || len(item.Thread.Context.Contributions) != 0 {
				t.Errorf("thread contains wrong revision or generated source contributions: %+v", item.Thread)
			}
			if item.CreatedBy.IdentityStatus != "declared" || item.CreatedBy.SubmissionChannel != storage.FeedbackREST ||
				item.CreatedBy.AuthorName != "Same Display Name" || item.CreatedBy.AuthorKind != "agent" {
				t.Errorf("creator attribution is incomplete: %+v", item.CreatedBy)
			}
			if item.RecentActivity.Sequence == 0 || item.RecentActivity.ThreadID != item.Thread.ID || item.RecentActivity.SubmissionChannel == "" {
				t.Errorf("recent activity is incomplete: %+v", item.RecentActivity)
			}
			for _, preview := range item.Preview {
				if preview.Attribution.AuthorID == "" || preview.Attribution.AuthorName == "" || preview.Attribution.AuthorKind == "" ||
					preview.Attribution.IdentityStatus != "declared" || preview.Attribution.SubmissionChannel != storage.FeedbackREST {
					t.Errorf("preview attribution is incomplete: %+v", preview)
				}
			}
			if item.Thread.ID == threadIDs[0] && (!item.PreviewTruncated || item.ReplyCount != 3 || item.CommentsNextCursor == "") {
				t.Errorf("thread preview did not expose explicit continuation: %+v", item)
			}
			if item.Thread.ID == threadIDs[2] {
				if item.CommentCount != 1 || item.ReplyCount != 1 || len(item.Preview) != 1 ||
					strings.Contains(item.Preview[0].Body, "Request 3") {
					t.Errorf("deleted first comment remained in snapshot: %+v", item)
				}
			}
			if item.Thread.ID == threadIDs[4] && item.Thread.State != storage.FeedbackStateResolved {
				t.Errorf("resolved fixture thread state=%q", item.Thread.State)
			}
		}
		pageCount++
		cursor = page.NextCursor
		if cursor == "" {
			if !page.Complete || page.Partial {
				t.Fatalf("final snapshot page flags complete=%v partial=%v", page.Complete, page.Partial)
			}
			eventsCursor = page.EventsCursor
			if eventsCursor == "" {
				t.Fatal("complete snapshot omitted its artifact-bound delta handoff cursor")
			}
			break
		}
		if pageCount == 1 {
			if len(body) > discussionPageHardLimit {
				t.Fatalf("snapshot page is %d bytes; hard limit is %d", len(body), discussionPageHardLimit)
			}
			service.Close()
			service = nil
			if err := repository.Close(); err != nil {
				t.Fatalf("close repository at snapshot page boundary: %v", err)
			}
			repository = nil
			repository, err = storage.OpenV2(root)
			if err != nil {
				t.Fatalf("reopen repository at snapshot page boundary: %v", err)
			}
			startService()
		}
	}
	if firstSnapshotVersion >= snapshotVersion || pageCount < 2 || !reflect.DeepEqual(threadOrder, threadIDs) {
		t.Fatalf("restart/order evidence first=%d final=%d pages=%d order=%v want=%v", firstSnapshotVersion, snapshotVersion, pageCount, threadOrder, threadIDs)
	}
	if firstPageBytes := len(firstBody); firstPageBytes > discussionPageHardLimit {
		t.Fatalf("first snapshot page is %d bytes", firstPageBytes)
	}

	// The preview continuation uses the existing comment route and remains tied
	// to the snapshot version; the full artifact source is never requested.
	thread0, _ := findDiscussionThread(t, client, service.URL, feedbackBase, threadIDs[0])
	commentsPath := feedbackBase + "/threads/" + threadIDs[0] + "/comments?limit=50&cursor=" + thread0.CommentsNextCursor
	status, commentBody, _ := liveSyncRequest(t, client, service.URL, http.MethodGet, commentsPath, "", nil, "")
	var commentsPage struct {
		Comments []storage.FeedbackResult `json:"comments"`
	}
	if status != http.StatusOK || json.Unmarshal(commentBody, &commentsPage) != nil || len(commentsPage.Comments) != 2 {
		t.Fatalf("comment continuation status=%d body=%s", status, commentBody)
	}

	// Start a fixed-watermark pull, then append and delete concurrently. The
	// delete retires the body of the first delivered reply, but cannot rewrite
	// the event already represented by the cursor page.
	deltaBaseReply := postLiveSyncReply(t, client, service.URL, feedbackBase, threadIDs[0], r1, syncTestID(230), "Delta reply to deliver before deletion.", "agent:delta", "Delta Agent", "agent")
	moderateLiveSyncThread(t, client, service.URL, project, artifact, threadIDs[3], r1, syncTestID(231), "resolve", 4)
	moderateLiveSyncThread(t, client, service.URL, project, artifact, threadIDs[4], r1, syncTestID(232), "reopen", 2)
	versionBeforePull := feedbackVersion(t, repository, project, artifact)
	if versionBeforePull != snapshotVersion+3 {
		t.Fatalf("expected three post-snapshot events, got snapshot=%d current=%d", snapshotVersion, versionBeforePull)
	}
	firstDeltaPath := fmt.Sprintf("%s/events?cursor=%s&limit=1&target_bytes=16384", feedbackBase, eventsCursor)
	status, firstDeltaBody, _ := liveSyncRequest(t, client, service.URL, http.MethodGet, firstDeltaPath, "", nil, "")
	var firstDelta feedbackDeltaPageResponse
	if status != http.StatusOK || json.Unmarshal(firstDeltaBody, &firstDelta) != nil || len(firstDelta.Events) != 1 ||
		firstDelta.Watermark != versionBeforePull || firstDelta.NextCursor == "" || firstDelta.Events[0].CommentID != deltaBaseReply.CommentID {
		t.Fatalf("first delta page status=%d body=%s", status, firstDeltaBody)
	}
	if firstDelta.Events[0].Deleted || firstDelta.Events[0].SubmissionChannel != storage.FeedbackREST || firstDelta.Events[0].IdentityStatus != "declared" {
		t.Fatalf("delta event attribution/deletion state=%+v", firstDelta.Events[0])
	}

	thread0Version := liveSyncThreadVersion(t, client, service.URL, feedbackBase, threadIDs[0])
	startWrites := make(chan struct{})
	writeResults := make(chan error, 2)
	var writes sync.WaitGroup
	writes.Add(2)
	go func() {
		defer writes.Done()
		<-startWrites
		status, body, _, err := liveSyncRequestRaw(client, service.URL, http.MethodPost,
			"/api/v1/projects/"+project+"/artifacts/"+artifact+"/feedback/threads/"+threadIDs[0]+"/comments/"+deltaBaseReply.CommentID+"/delete",
			feedbackTestToken, map[string]any{"artifact_id": r1.ArtifactID, "revision_id": r1.RevisionID,
				"operation_id": syncTestID(233), "expected_version": thread0Version})
		if err != nil || status != http.StatusOK {
			writeResults <- fmt.Errorf("delete during delta pull: status=%d body=%s err=%v", status, body, err)
			return
		}
		writeResults <- nil
	}()
	go func() {
		defer writes.Done()
		<-startWrites
		_, err := postLiveSyncReplyResult(client, service.URL, feedbackBase, threadIDs[1], r1, syncTestID(234),
			"Concurrent writer append after the fixed watermark.", "agent:concurrent", "Concurrent Agent", "agent")
		writeResults <- err
	}()
	close(startWrites)
	writes.Wait()
	close(writeResults)
	for err := range writeResults {
		if err != nil {
			t.Fatal(err)
		}
	}

	// Service and storage restart do not invalidate the admitted delta cursor.
	service.Close()
	service = nil
	if err := repository.Close(); err != nil {
		t.Fatalf("close repository at delta page boundary: %v", err)
	}
	repository = nil
	repository, err = storage.OpenV2(root)
	if err != nil {
		t.Fatalf("reopen repository at delta page boundary: %v", err)
	}
	startService()
	allDeltaEvents := append([]storage.FeedbackEvent(nil), firstDelta.Events...)
	deltaCursor := firstDelta.NextCursor
	var checkpointCursor string
	newerObserved := false
	for deltaCursor != "" {
		path := fmt.Sprintf("%s/events?limit=1&target_bytes=16384&cursor=%s", feedbackBase, deltaCursor)
		status, body, _ := liveSyncRequest(t, client, service.URL, http.MethodGet, path, "", nil, "")
		var page feedbackDeltaPageResponse
		if status != http.StatusOK || json.Unmarshal(body, &page) != nil {
			t.Fatalf("continued delta page status=%d body=%s", status, body)
		}
		if len(body) > discussionPageHardLimit {
			t.Fatalf("delta page is %d bytes; hard limit is %d", len(body), discussionPageHardLimit)
		}
		if page.Watermark != versionBeforePull || page.CurrentVersion <= page.Watermark || page.LastSequence > page.Watermark {
			t.Fatalf("delta continuation lost fixed watermark: %+v", page)
		}
		newerObserved = newerObserved || page.NewerEventsAvailable
		allDeltaEvents = append(allDeltaEvents, page.Events...)
		deltaCursor = page.NextCursor
		if page.Complete {
			checkpointCursor = page.CheckpointCursor
		}
	}
	if !newerObserved || len(allDeltaEvents) != 3 || checkpointCursor == "" {
		t.Fatalf("fixed delta pull did not expose exactly its original window: newer=%v events=%d", newerObserved, len(allDeltaEvents))
	}
	committed := readSyncFeedbackView(t, repository, project, artifact)
	assertSyncEventsMatchCommitted(t, committed, snapshotVersion+1, versionBeforePull, allDeltaEvents)
	if allDeltaEvents[0].Deleted {
		t.Errorf("first delivered delta changed after later deletion: %+v", allDeltaEvents[0])
	}
	encodedDeltas, _ := json.Marshal(allDeltaEvents)
	if strings.Contains(string(encodedDeltas), "\"body\"") || strings.Contains(string(encodedDeltas), "\"deleted\":true") {
		t.Errorf("delta events disclosed a body or mutable deletion flag: %s", encodedDeltas)
	}

	// The next pull begins at the completed watermark and sees both the body-free
	// deletion tombstone and concurrent reply, in committed order.
	nextPath := fmt.Sprintf("%s/events?cursor=%s&limit=50&target_bytes=16384", feedbackBase, checkpointCursor)
	status, nextBody, _ := liveSyncRequest(t, client, service.URL, http.MethodGet, nextPath, "", nil, "")
	var nextPage feedbackDeltaPageResponse
	if status != http.StatusOK || json.Unmarshal(nextBody, &nextPage) != nil || !nextPage.Complete || nextPage.Watermark != committed.Version() || len(nextPage.Events) != 2 {
		t.Fatalf("next delta pull status=%d body=%s", status, nextBody)
	}
	assertSyncEventsMatchCommitted(t, committed, versionBeforePull+1, committed.Version(), nextPage.Events)
	var foundDelete, foundAppend bool
	for _, event := range nextPage.Events {
		if event.Action == storage.FeedbackCommentDeleted && event.CommentID == deltaBaseReply.CommentID {
			foundDelete = true
		}
		if event.Action == storage.FeedbackReplied && event.ThreadID == threadIDs[1] && event.SubmissionChannel == storage.FeedbackREST {
			foundAppend = true
		}
	}
	if !foundDelete || !foundAppend {
		t.Fatalf("next pull omitted deletion tombstone or concurrent append: %+v", nextPage.Events)
	}

	// The deleted operation remains retired when the same request is retried.
	retryInput := map[string]any{
		"artifact_id": r1.ArtifactID, "revision_id": r1.RevisionID, "operation_id": syncTestID(230),
		"body": "Delta reply to deliver before deletion.", "author_id": "agent:delta", "author_name": "Delta Agent", "author_kind": "agent",
	}
	assertLiveSyncError(t, client, service.URL, http.MethodPost,
		feedbackBase+"/threads/"+threadIDs[0]+"/comments", "application/json", retryInput,
		http.StatusNotFound, "feedback_unavailable")
	_, comments := readLiveSyncComments(t, client, service.URL, feedbackBase, threadIDs[0])
	for _, comment := range comments {
		if comment.CommentID == deltaBaseReply.CommentID || comment.Body != nil && *comment.Body == "Delta reply to deliver before deletion." {
			t.Errorf("deleted reply was resurrected in comments: %+v", comment)
		}
	}
	responseMutex.Lock()
	envelopes := append([]feedbackHTTPEnvelope(nil), responseEnvelopes...)
	responseMutex.Unlock()
	var responseBytes, maxResponseBytes, failures, continuations, feedbackCalls int
	for _, envelope := range envelopes {
		if !strings.HasPrefix(envelope.Path, "/api/v1/review/") {
			continue
		}
		feedbackCalls++
		responseBytes += envelope.Bytes
		if envelope.Bytes > maxResponseBytes {
			maxResponseBytes = envelope.Bytes
		}
		if envelope.Status >= http.StatusBadRequest {
			failures++
		}
		var payload map[string]any
		if json.Unmarshal(envelope.Body, &payload) == nil {
			if next, ok := payload["next_cursor"].(string); ok && next != "" {
				continuations++
			}
			if threads, ok := payload["threads"].([]any); ok {
				for _, value := range threads {
					item := nestedMap(t, value)
					if next, ok := item["comments_next_cursor"].(string); ok && next != "" {
						continuations++
					}
				}
			}
		}
	}
	if feedbackCalls == 0 || failures < 2 || continuations < 3 {
		t.Fatalf("REST matrix transcript missed envelopes/failures/continuations: calls=%d failures=%d continuations=%d", feedbackCalls, failures, continuations)
	}
	t.Logf("REST synchronization transcript: feedback_response_envelopes=%d response_body_bytes=%d max_envelope_bytes=%d failures=%d cursor_continuations=%d retries=1 model=none tokenizer=none token_claims=none",
		feedbackCalls, responseBytes, maxResponseBytes, failures, continuations)
}

func TestFeedbackDiscoveryBlindSingleCallIsSourceFreeAndBounded(t *testing.T) {
	const project, artifact = "blind-project", "release-notes"
	repository, err := storage.OpenV2(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := repository.Close(); err != nil {
			t.Errorf("close repository: %v", err)
		}
	})
	handler := NewHandler(config.Config{BearerToken: feedbackTestToken}, repository)
	service := httptest.NewServer(handler)
	defer service.Close()
	client := &http.Client{Timeout: 5 * time.Second}
	metadata := uploadLiveSyncArtifact(t, client, service.URL, project, artifact, http.MethodPost, []byte("<h1>Withheld truth</h1>"))
	base := "/api/v1/review/projects/" + project + "/artifacts/" + artifact
	created := postLiveSyncFeedback(t, client, service.URL, base+"/feedback", map[string]any{
		"artifact_id": metadata.ArtifactID, "revision_id": metadata.RevisionID, "operation_id": syncTestID(900),
		"anchor": map[string]any{"type": "revision_only"}, "body": "Please show when this release was published.",
		"author_id": "agent:stable", "author_name": "Release Agent", "author_kind": "agent",
	})
	if created.ThreadID == "" {
		t.Fatal("feedback fixture was not created")
	}
	publicLink := "/p/" + project + "/" + artifact + "/"
	if publicLink != metadata.PublicURL {
		t.Fatalf("public fixture link=%q metadata=%q", publicLink, metadata.PublicURL)
	}
	// A blind consumer first reads the approved schema, derives the review route
	// from the public link's slugs, and makes exactly one discovery call.
	schemaStatus, schemaBody, _ := liveSyncRequest(t, client, service.URL, http.MethodGet, base+"/schema", "", nil, "")
	if schemaStatus != http.StatusOK {
		t.Fatalf("schema did not advertise discovery: status=%d body=%s", schemaStatus, schemaBody)
	}
	var advertisedSchema map[string]any
	if err := json.Unmarshal(schemaBody, &advertisedSchema); err != nil {
		t.Fatalf("decode feedback schema: %v", err)
	}
	operations := nestedMap(t, advertisedSchema["operations"])
	queries := nestedMap(t, advertisedSchema["queries"])
	discussionOperation := nestedMap(t, operations["discussions"])
	deltaOperation := nestedMap(t, operations["deltas"])
	if discussionOperation["path"] != feedbackRESTBase+"/discussions" || deltaOperation["path"] != feedbackRESTBase+"/events" {
		t.Fatalf("schema does not advertise synchronization routes: discussions=%v deltas=%v", discussionOperation, deltaOperation)
	}
	if nestedMap(t, discussionOperation["response_schema"])["$ref"] != "#/$defs/discussion_page" ||
		nestedMap(t, deltaOperation["response_schema"])["$ref"] != "#/$defs/delta_page" {
		t.Fatalf("schema does not publish typed synchronization responses: discussions=%v deltas=%v", discussionOperation, deltaOperation)
	}
	definitions := nestedMap(t, advertisedSchema["$defs"])
	activity := nestedMap(t, definitions["discussion_activity"])
	activityProperties := nestedMap(t, activity["properties"])
	cardProperties := nestedMap(t, nestedMap(t, definitions["discussion_thread"])["properties"])
	if nestedMap(t, cardProperties["recent_activity"])["$ref"] != "#/$defs/discussion_activity" ||
		activity["additionalProperties"] != false || activityProperties["context"] != nil || activityProperties["submission_channel"] == nil {
		t.Fatalf("typed discussion activity should expose attribution and share its card's context: %v", activity)
	}
	deltaResponse := nestedMap(t, definitions["delta_page"])
	deltaProperties := nestedMap(t, deltaResponse["properties"])
	eventArray := nestedMap(t, deltaProperties["events"])
	eventProperties := nestedMap(t, nestedMap(t, definitions["feedback_event"])["properties"])
	if _, hasBody := eventProperties["body"]; hasBody {
		t.Fatal("typed delta event schema includes a comment body")
	}
	if _, hasDeleted := eventProperties["deleted"]; hasDeleted {
		t.Fatal("typed delta event schema includes the mutable deleted flag")
	}
	if nestedMap(t, deltaResponse["properties"])["next_cursor"] == nil || eventArray["maxItems"] != float64(discussionPageMax) {
		t.Fatalf("typed delta response omits bounded events or continuation: %v", deltaResponse)
	}
	discussionQuery := nestedMap(t, queries["discussions"])
	discussionProperties := nestedMap(t, discussionQuery["properties"])
	targetPattern := nestedMap(t, discussionProperties["target_bytes"])["pattern"].(string)
	targetRegex, err := regexp.Compile(strings.ReplaceAll(targetPattern, "(?:", "("))
	if err != nil {
		t.Fatalf("compile published target_bytes pattern: %v", err)
	}
	for _, value := range []struct {
		text string
		want bool
	}{{"1000", false}, {"1023", false}, {"1024", true}, {"8192", true}, {"16384", true}, {"16385", false}} {
		if got := targetRegex.MatchString(value.text); got != value.want {
			t.Errorf("published target_bytes pattern accepts %s=%v, want %v", value.text, got, value.want)
		}
	}
	syncCursor := nestedMap(t, advertisedSchema["synchronization_cursor"])
	if !strings.Contains(syncCursor["encoding"].(string), "58-byte") || !strings.Contains(syncCursor["restart"].(string), "restart_required") {
		t.Fatalf("schema synchronization cursor contract=%v", syncCursor)
	}
	started := time.Now()
	status, body, _ := liveSyncRequest(t, client, service.URL, http.MethodGet, base+"/discussions", "", nil, "")
	var page discussionPageResponse
	if status != http.StatusOK || json.Unmarshal(body, &page) != nil || !page.Complete || len(page.Threads) != 1 {
		t.Fatalf("blind discovery status=%d body=%s", status, body)
	}
	if page.Threads[0].Thread.ID != created.ThreadID || page.Threads[0].Thread.RevisionID != metadata.RevisionID ||
		page.Threads[0].Thread.State != storage.FeedbackStateOpen || page.Threads[0].Preview[0].Body != "Please show when this release was published." {
		t.Fatalf("blind result did not recover expected surviving request: %+v", page.Threads[0])
	}
	if strings.Contains(string(body), "Withheld truth") || strings.Contains(string(body), "source_text") || len(body) > discussionTargetBytes {
		t.Fatalf("discovery leaked source or exceeded the ordinary short-pull target: %d bytes %s", len(body), body)
	}
	t.Logf("blind discovery transcript: model=none tokenizer=none token_claims=none schema_response_bytes=%d discovery_calls=1 discovery_response_bytes=%d elapsed_ms=%d", len(schemaBody), len(body), time.Since(started).Milliseconds())
}

func TestFeedbackDiscoveryTraversesMaximalEscapedOrigin(t *testing.T) {
	const project, artifact = "escaped-origin", "review"
	for _, tc := range []struct {
		name, quote, body string
		wantPreview       bool
	}{
		{"escaped-short", strings.Repeat("&", 2003), "revise heading — 日本語 🧪", true},
		{"escaped-max-body", strings.Repeat("&", 2003), strings.Repeat(">", 4096), false},
		{"plain-control", strings.Repeat("x", 2003), strings.Repeat(">", 4096), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, _ := newFeedbackTestService(t)
			service := httptest.NewServer(handler)
			defer service.Close()
			client := service.Client()
			var lastMCPResponseBytes atomic.Int64
			mcpClient := mcp.NewClient(&mcp.Implementation{Name: "aidrop-discovery-test", Version: "1.0.0"}, nil)
			mcpHTTP := &http.Client{Timeout: 5 * time.Second, Transport: feedbackRecordingRoundTripper{
				next: feedbackTestBearerTransport{http.DefaultTransport},
				capture: func(envelope feedbackHTTPEnvelope) {
					if bytes.Contains(envelope.Body, []byte(`"structuredContent":`)) {
						lastMCPResponseBytes.Store(int64(envelope.Bytes))
					}
				},
			}}
			session, err := mcpClient.Connect(context.Background(), &mcp.StreamableClientTransport{
				Endpoint: service.URL + "/mcp", HTTPClient: mcpHTTP, DisableStandaloneSSE: true,
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()
			revision := uploadLiveSyncArtifact(t, client, service.URL, project, artifact, http.MethodPost, []byte("<h1>Review fixture</h1>"))
			base := "/api/v1/review/projects/" + project + "/artifacts/" + artifact
			authorID, authorName := strings.Repeat("a", 128), strings.Repeat("<", 123)+"日本語🧪é"
			create := func(operation int, anchor, body string) storage.FeedbackResult {
				t.Helper()
				// Send raw HTML-sensitive characters within the accepted input
				// limits. Output JSON expands them to six bytes apiece.
				input := fmt.Appendf(nil, `{"artifact_id":"%s","revision_id":"%s","operation_id":"%s","anchor":%s,"body":"%s","author_id":"%s","author_name":"%s","author_kind":"agent"}`,
					revision.ArtifactID, revision.RevisionID, syncTestID(operation), anchor, body, authorID, authorName)
				status, data, _ := liveSyncRequest(t, client, service.URL, http.MethodPost, base+"/feedback", "application/json", input, "")
				var result storage.FeedbackResult
				if status != http.StatusCreated || json.Unmarshal(data, &result) != nil {
					t.Fatalf("create thread status=%d body=%s", status, data)
				}
				return result
			}
			const revisionOnly = `{"type":"revision_only"}`
			first := create(1, revisionOnly, "First request")
			readREST := func(path string, value any) []byte {
				t.Helper()
				status, data, _ := liveSyncRequest(t, client, service.URL, http.MethodGet, base+path, "", nil, "")
				if status != http.StatusOK || json.Unmarshal(data, value) != nil {
					t.Fatalf("GET %s status=%d body=%s", path, status, data)
				}
				return data
			}
			var initial discussionPageResponse
			readREST("/discussions", &initial)
			anchor := fmt.Sprintf(`{"type":"live_hint","live_hint":{"quote":"%s"}}`, tc.quote)
			if len(anchor) != feedbackAnchorLimit {
				t.Fatalf("fixture anchor bytes=%d, want %d", len(anchor), feedbackAnchorLimit)
			}
			middle := create(2, anchor, tc.body)
			last := create(3, revisionOnly, "Following request")

			cursor := ""
			var page discussionPageResponse
			for i, want := range []storage.FeedbackResult{first, middle, last} {
				path := "/discussions?limit=1&target_bytes=16384"
				args := map[string]any{"project": project, "artifact": artifact, "limit": 1, "target_bytes": 16384}
				if cursor != "" {
					path += "&cursor=" + cursor
					args["cursor"] = cursor
				}
				page = discussionPageResponse{}
				restBody := readREST(path, &page)
				lastMCPResponseBytes.Store(0)
				mcpResult := callMCPTool(t, session, "feedback_discover", args)
				mcpResponseBytes := int(lastMCPResponseBytes.Load())
				mcpBody := byteMustJSON(t, structuredMap(t, mcpResult))
				var mcpPage discussionPageResponse
				if mcpResult.IsError || json.Unmarshal(mcpBody, &mcpPage) != nil || !reflect.DeepEqual(page, mcpPage) ||
					len(restBody) > discussionPageHardLimit || len(mcpBody) > discussionPageHardLimit ||
					mcpResponseBytes == 0 || i != 1 && mcpResponseBytes > discussionTargetBytes {
					t.Fatalf("page %d parity/bounds failed: REST=%d MCP payload=%d MCP envelope=%d error=%v", i+1, len(restBody), len(mcpBody), mcpResponseBytes, mcpResult.IsError)
				}
				t.Logf("page %d: REST response=%d bytes MCP envelope=%d bytes", i+1, len(restBody), mcpResponseBytes)
				complete := i == 2
				if page.Watermark != 3 || page.Complete != complete || page.Partial == complete ||
					(page.NextCursor == "") != complete || (page.EventsCursor != "") != complete ||
					len(page.Threads) != 1 || page.Threads[0].Thread.ID != want.ThreadID {
					t.Fatalf("page %d did not deliver exactly its expected thread and cursor", i+1)
				}
				cursor = page.NextCursor
				if i != 1 {
					continue
				}
				item := page.Threads[0]
				activity := item.RecentActivity
				if !reflect.DeepEqual(item.Thread.Context, want.Context) || item.Thread.RevisionID != revision.RevisionID ||
					item.CreatedBy != want.FeedbackAttribution || activity.FeedbackAttribution != want.FeedbackAttribution ||
					activity.CommentID != want.CommentID || activity.ThreadID != want.ThreadID || activity.RevisionID != want.RevisionID ||
					activity.ArtifactID != want.ArtifactID || activity.Sequence != want.Sequence || activity.Action != want.Action ||
					activity.State != want.State || activity.ThreadVersion != want.ThreadVersion || item.CommentCount != 1 ||
					strings.Count(string(restBody), `"context":`) != 1 {
					t.Fatal("middle card lost origin, activity or attribution")
				}
				var restDetail struct{ Thread storage.FeedbackThread }
				readREST("/threads/"+item.Thread.ID, &restDetail)
				if !reflect.DeepEqual(restDetail.Thread, item.Thread) {
					t.Fatal("legacy REST thread detail lost the exact saved origin")
				}
				if tc.wantPreview {
					if len(item.Preview) != 1 || item.Preview[0].Body != tc.body || item.Preview[0].Attribution != want.FeedbackAttribution ||
						item.PreviewTruncated || item.CommentsNextCursor != "" {
						t.Fatal("middle card lost its short attributed request")
					}
				} else {
					if len(item.Preview) != 0 || !item.PreviewTruncated || item.CommentsNextCursor == "" {
						t.Fatal("middle card omitted explicit zero-preview continuation")
					}
					var comments struct{ Comments []storage.FeedbackResult }
					commentsBody := readREST("/threads/"+item.Thread.ID+"/comments?cursor="+item.CommentsNextCursor, &comments)
					if !reflect.DeepEqual(comments.Comments, []storage.FeedbackResult{want}) {
						t.Fatal("comments continuation lost the exact attributed comment")
					}
					t.Logf("exact comments continuation: REST response=%d bytes", len(commentsBody))
				}
				detail := callMCPTool(t, session, "feedback_get_thread", map[string]any{
					"project": project, "artifact": artifact, "thread_id": item.Thread.ID,
				})
				var detailEnvelope struct{ Thread discussionThreadResponse }
				detailBody := byteMustJSON(t, structuredMap(t, detail))
				if detail.IsError || json.Unmarshal(detailBody, &detailEnvelope) != nil ||
					len(detailBody) > discussionPageHardLimit || !reflect.DeepEqual(detailEnvelope.Thread, item) {
					t.Fatalf("MCP thread detail diverged from bounded discovery, envelope=%d", lastMCPResponseBytes.Load())
				}
				t.Logf("MCP thread detail envelope=%d bytes", lastMCPResponseBytes.Load())
			}

			eventArgs := map[string]any{"project": project, "artifact": artifact, "limit": 1, "target_bytes": 16384, "cursor": initial.EventsCursor}
			delta := callMCPTool(t, session, "feedback_deltas", eventArgs)
			var pulled feedbackDeltaPageResponse
			if delta.IsError || json.Unmarshal(byteMustJSON(t, structuredMap(t, delta)), &pulled) != nil ||
				pulled.Watermark != 3 || pulled.NextCursor == "" || pulled.CheckpointCursor != "" || !reflect.DeepEqual(pulled.Events, []storage.FeedbackEvent{middle.FeedbackEvent}) {
				t.Fatal("MCP delta did not deliver the exact escaped-origin event at fixed watermark 3")
			}
			t.Logf("MCP escaped-origin delta envelope=%d bytes", lastMCPResponseBytes.Load())
			appended := postLiveSyncReply(t, client, service.URL, base, last.ThreadID, revision, syncTestID(4), "Appended while paging", "agent:reply", "Reply agent", "agent")
			var resumed feedbackDeltaPageResponse
			readREST("/events?limit=1&target_bytes=16384&cursor="+pulled.NextCursor, &resumed)
			if !resumed.Complete || resumed.Watermark != 3 || resumed.CheckpointCursor != page.EventsCursor || !resumed.NewerEventsAvailable ||
				!reflect.DeepEqual(resumed.Events, []storage.FeedbackEvent{last.FeedbackEvent}) {
				t.Fatal("resumed REST delta did not stop at the snapshot watermark")
			}
			var next feedbackDeltaPageResponse
			readREST("/events?cursor="+page.EventsCursor, &next)
			if !next.Complete || next.Watermark != 4 || !reflect.DeepEqual(next.Events, []storage.FeedbackEvent{appended.FeedbackEvent}) {
				t.Fatal("completed snapshot cursor did not deliver the later append exactly once")
			}
		})
	}
}

func TestFeedbackSynchronizationRejectsInvalidScopeAndArtifactReuse(t *testing.T) {
	const project, artifact = "cursor-project", "same-slug"
	repository, err := storage.OpenV2(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := repository.Close(); err != nil {
			t.Errorf("close repository: %v", err)
		}
	})
	handler := NewHandler(config.Config{BearerToken: feedbackTestToken}, repository)
	service := httptest.NewServer(handler)
	defer service.Close()
	client := &http.Client{Timeout: 5 * time.Second}
	metadata := uploadLiveSyncArtifact(t, client, service.URL, project, artifact, http.MethodPost, []byte("<h1>Cursor fixture</h1>"))
	feedbackBase := "/api/v1/review/projects/" + project + "/artifacts/" + artifact
	for i := 0; i < 2; i++ {
		postLiveSyncFeedback(t, client, service.URL, feedbackBase+"/feedback", map[string]any{
			"artifact_id": metadata.ArtifactID, "revision_id": metadata.RevisionID, "operation_id": syncTestID(970 + i),
			"anchor": map[string]any{"type": "revision_only"}, "body": fmt.Sprintf("Thread %d", i),
		})
	}

	for _, query := range []string{
		"?limit=01", "?limit=1&limit=2", "?unknown=value", "?target_bytes=8192&target_bytes=8192",
		"?target_bytes=1000", "?target_bytes=16385",
	} {
		assertLiveSyncError(t, client, service.URL, http.MethodGet, feedbackBase+"/discussions"+query, "", nil, http.StatusBadRequest, "invalid_query")
	}
	for _, target := range []string{"1024", "16384"} {
		status, body, _ := liveSyncRequest(t, client, service.URL, http.MethodGet, feedbackBase+"/discussions?target_bytes="+target, "", nil, "")
		if status != http.StatusOK {
			t.Fatalf("valid target_bytes=%s status=%d body=%s", target, status, body)
		}
	}
	assertLiveSyncError(t, client, service.URL, http.MethodGet, feedbackBase+"/events?after=+1", "", nil, http.StatusBadRequest, "invalid_query")
	assertLiveSyncError(t, client, service.URL, http.MethodGet, feedbackBase+"/events?after=999", "", nil, http.StatusBadRequest, "identity_cursor_required")

	status, snapshotBody, _ := liveSyncRequest(t, client, service.URL, http.MethodGet, feedbackBase+"/discussions?limit=1", "", nil, "")
	var snapshot discussionPageResponse
	if status != http.StatusOK || json.Unmarshal(snapshotBody, &snapshot) != nil || snapshot.NextCursor == "" {
		t.Fatalf("snapshot cursor fixture status=%d body=%s", status, snapshotBody)
	}
	assertLiveSyncError(t, client, service.URL, http.MethodGet,
		feedbackBase+"/discussions?limit=2&cursor="+snapshot.NextCursor, "", nil, http.StatusBadRequest, "invalid_cursor")
	assertLiveSyncError(t, client, service.URL, http.MethodGet,
		feedbackBase+"/events?cursor="+snapshot.NextCursor, "", nil, http.StatusBadRequest, "invalid_cursor")

	status, deltaBody, _ := liveSyncRequest(t, client, service.URL, http.MethodGet, feedbackBase+"/events?after=0&limit=1", "", nil, "")
	var delta feedbackDeltaPageResponse
	if status != http.StatusOK || json.Unmarshal(deltaBody, &delta) != nil || delta.NextCursor == "" {
		t.Fatalf("delta cursor fixture status=%d body=%s", status, deltaBody)
	}
	assertLiveSyncError(t, client, service.URL, http.MethodGet,
		feedbackBase+"/events?limit=2&cursor="+delta.NextCursor, "", nil, http.StatusBadRequest, "invalid_cursor")

	status, completeSnapshotBody, _ := liveSyncRequest(t, client, service.URL, http.MethodGet, feedbackBase+"/discussions?limit=50", "", nil, "")
	var completeSnapshot discussionPageResponse
	if status != http.StatusOK || json.Unmarshal(completeSnapshotBody, &completeSnapshot) != nil || !completeSnapshot.Complete || completeSnapshot.EventsCursor == "" {
		t.Fatalf("complete snapshot handoff status=%d body=%s", status, completeSnapshotBody)
	}
	status, checkpointBody, _ := liveSyncRequest(t, client, service.URL, http.MethodGet,
		feedbackBase+"/events?cursor="+completeSnapshot.EventsCursor, "", nil, "")
	var oldCheckpoint feedbackDeltaPageResponse
	if status != http.StatusOK || json.Unmarshal(checkpointBody, &oldCheckpoint) != nil || !oldCheckpoint.Complete || oldCheckpoint.CheckpointCursor == "" {
		t.Fatalf("completed delta checkpoint status=%d body=%s", status, checkpointBody)
	}

	delete := performRequest(handler, http.MethodDelete,
		"/api/v1/projects/"+project+"/artifacts/"+artifact, feedbackTestToken, "", nil)
	if delete.Code != http.StatusNoContent {
		t.Fatalf("delete cursor fixture status=%d body=%s", delete.Code, delete.Body.String())
	}
	recreated := uploadLiveSyncArtifact(t, client, service.URL, project, artifact, http.MethodPost, []byte("<h1>Replacement artifact</h1>"))
	if recreated.ArtifactID == metadata.ArtifactID {
		t.Fatal("artifact slug reuse preserved the old artifact identity")
	}
	for i := 0; i < 3; i++ {
		postLiveSyncFeedback(t, client, service.URL, feedbackBase+"/feedback", map[string]any{
			"artifact_id": recreated.ArtifactID, "revision_id": recreated.RevisionID, "operation_id": syncTestID(980 + i),
			"anchor": map[string]any{"type": "revision_only"}, "body": fmt.Sprintf("Replacement thread %d", i),
		})
	}
	if got := feedbackVersion(t, repository, project, artifact); got <= completeSnapshot.Watermark {
		t.Fatalf("replacement version %d did not advance beyond old checkpoint %d", got, completeSnapshot.Watermark)
	}
	assertLiveSyncError(t, client, service.URL, http.MethodGet,
		feedbackBase+"/discussions?limit=1&cursor="+snapshot.NextCursor, "", nil, http.StatusConflict, "restart_required")
	assertLiveSyncError(t, client, service.URL, http.MethodGet,
		feedbackBase+"/events?limit=1&cursor="+delta.NextCursor, "", nil, http.StatusConflict, "restart_required")
	assertLiveSyncError(t, client, service.URL, http.MethodGet,
		feedbackBase+"/events?cursor="+completeSnapshot.EventsCursor, "", nil, http.StatusConflict, "restart_required")
	assertLiveSyncError(t, client, service.URL, http.MethodGet,
		feedbackBase+"/events?cursor="+oldCheckpoint.CheckpointCursor, "", nil, http.StatusConflict, "restart_required")
	assertLiveSyncError(t, client, service.URL, http.MethodGet,
		feedbackBase+"/events?after=2", "", nil, http.StatusBadRequest, "identity_cursor_required")
}

func uploadLiveSyncArtifact(t *testing.T, client *http.Client, baseURL, project, artifact, method string, source []byte) storage.Metadata {
	t.Helper()
	status, body, _, err := liveSyncRequestRaw(client, baseURL, method,
		"/api/v1/projects/"+project+"/artifacts/"+artifact, feedbackTestToken, source, "text/html")
	if err != nil {
		t.Fatalf("upload %s artifact request: %v", method, err)
	}
	if status != http.StatusCreated && status != http.StatusOK {
		t.Fatalf("upload %s artifact status=%d body=%s", method, status, body)
	}
	var metadata storage.Metadata
	if err := json.Unmarshal(body, &metadata); err != nil {
		t.Fatalf("decode uploaded artifact metadata %s: %v", body, err)
	}
	return metadata
}

func postLiveSyncFeedback(t *testing.T, client *http.Client, baseURL, path string, input map[string]any) storage.FeedbackResult {
	t.Helper()
	status, body, _ := liveSyncRequest(t, client, baseURL, http.MethodPost, path, "application/json", input, "")
	if status != http.StatusCreated {
		t.Fatalf("create public feedback status=%d body=%s", status, body)
	}
	var result storage.FeedbackResult
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatalf("decode created feedback %s: %v", body, err)
	}
	return result
}

func postLiveSyncReply(t *testing.T, client *http.Client, baseURL, feedbackBase, threadID string, revision storage.Metadata, operationID, body, authorID, authorName, authorKind string) storage.FeedbackResult {
	t.Helper()
	result, err := postLiveSyncReplyResult(client, baseURL, feedbackBase, threadID, revision, operationID, body, authorID, authorName, authorKind)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func postLiveSyncReplyResult(client *http.Client, baseURL, feedbackBase, threadID string, revision storage.Metadata, operationID, body, authorID, authorName, authorKind string) (storage.FeedbackResult, error) {
	input := map[string]any{
		"artifact_id": revision.ArtifactID, "revision_id": revision.RevisionID, "operation_id": operationID,
		"body": body, "author_id": authorID, "author_name": authorName, "author_kind": authorKind,
	}
	status, response, _, err := liveSyncRequestRaw(client, baseURL, http.MethodPost,
		feedbackBase+"/threads/"+threadID+"/comments", "", input)
	if err != nil {
		return storage.FeedbackResult{}, err
	}
	if status != http.StatusCreated {
		return storage.FeedbackResult{}, fmt.Errorf("create reply status=%d body=%s", status, response)
	}
	var result storage.FeedbackResult
	if err := json.Unmarshal(response, &result); err != nil {
		return storage.FeedbackResult{}, err
	}
	return result, nil
}

func moderateLiveSyncThread(t *testing.T, client *http.Client, baseURL, project, artifact, threadID string, revision storage.Metadata, operationID, action string, expectedVersion uint64) {
	t.Helper()
	path := fmt.Sprintf("/api/v1/projects/%s/artifacts/%s/feedback/threads/%s", project, artifact, threadID)
	status, body, _ := liveSyncRequest(t, client, baseURL, http.MethodPatch, path, "application/json", map[string]any{
		"artifact_id": revision.ArtifactID, "revision_id": revision.RevisionID, "operation_id": operationID,
		"action": action, "expected_version": expectedVersion,
	}, feedbackTestToken)
	if status != http.StatusOK {
		t.Fatalf("moderate thread %s action=%s status=%d body=%s", threadID, action, status, body)
	}
}

func deleteLiveSyncComment(t *testing.T, client *http.Client, baseURL, project, artifact, threadID, commentID string, revision storage.Metadata, operationID string, expectedVersion uint64) {
	t.Helper()
	path := fmt.Sprintf("/api/v1/projects/%s/artifacts/%s/feedback/threads/%s/comments/%s/delete", project, artifact, threadID, commentID)
	status, body, _ := liveSyncRequest(t, client, baseURL, http.MethodPost, path, "application/json", map[string]any{
		"artifact_id": revision.ArtifactID, "revision_id": revision.RevisionID, "operation_id": operationID,
		"expected_version": expectedVersion,
	}, feedbackTestToken)
	if status != http.StatusOK {
		t.Fatalf("delete feedback comment status=%d body=%s", status, body)
	}
}

func assertLiveSyncError(t *testing.T, client *http.Client, baseURL, method, path, contentType string, input any, status int, code string) {
	t.Helper()
	gotStatus, body, _ := liveSyncRequest(t, client, baseURL, method, path, contentType, input, "")
	if gotStatus != status {
		t.Fatalf("error request status=%d body=%s, want %d %s", gotStatus, body, status, code)
	}
	var response struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(body, &response); err != nil || response.Code != code {
		t.Fatalf("error response=%s code=%q want %q", body, response.Code, code)
	}
}

func findDiscussionThread(t *testing.T, client *http.Client, baseURL, feedbackBase, threadID string) (discussionThreadResponse, discussionPageResponse) {
	t.Helper()
	status, body, _ := liveSyncRequest(t, client, baseURL, http.MethodGet, feedbackBase+"/discussions?limit=50&target_bytes=16384", "", nil, "")
	var page discussionPageResponse
	if status != http.StatusOK || json.Unmarshal(body, &page) != nil {
		t.Fatalf("find thread snapshot status=%d body=%s", status, body)
	}
	for _, item := range page.Threads {
		if item.Thread.ID == threadID {
			return item, page
		}
	}
	t.Fatalf("thread %s missing from discovery page", threadID)
	return discussionThreadResponse{}, discussionPageResponse{}
}

func readLiveSyncComments(t *testing.T, client *http.Client, baseURL, feedbackBase, threadID string) (int, []storage.FeedbackResult) {
	t.Helper()
	status, body, _ := liveSyncRequest(t, client, baseURL, http.MethodGet, feedbackBase+"/threads/"+threadID+"/comments?limit=50", "", nil, "")
	var page struct {
		Comments []storage.FeedbackResult `json:"comments"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &page) != nil {
		t.Fatalf("read comments status=%d body=%s", status, body)
	}
	return status, page.Comments
}

func liveSyncThreadVersion(t *testing.T, client *http.Client, baseURL, feedbackBase, threadID string) uint64 {
	t.Helper()
	status, body, _ := liveSyncRequest(t, client, baseURL, http.MethodGet, feedbackBase+"/threads/"+threadID, "", nil, "")
	var response feedbackThreadResponse
	if status != http.StatusOK || json.Unmarshal(body, &response) != nil {
		t.Fatalf("read thread version status=%d body=%s", status, body)
	}
	return response.Thread.Version
}

func feedbackVersion(t *testing.T, repository *storage.Repository, project, artifact string) uint64 {
	t.Helper()
	view := readSyncFeedbackView(t, repository, project, artifact)
	return view.Version()
}

func readSyncFeedbackView(t *testing.T, repository *storage.Repository, project, artifact string) *storage.FeedbackView {
	t.Helper()
	identity, err := repository.GetLatestIdentity(project, artifact)
	if err != nil {
		t.Fatalf("read latest artifact identity: %v", err)
	}
	view, err := repository.ReadFeedback(storage.FeedbackArtifact{Project: project, Artifact: artifact, ArtifactID: identity.ArtifactID})
	if err != nil {
		t.Fatalf("read committed feedback history: %v", err)
	}
	return view
}

func assertSyncEventsMatchCommitted(t *testing.T, committed *storage.FeedbackView, first, last uint64, got []storage.FeedbackEvent) {
	t.Helper()
	want := make([]storage.FeedbackEvent, 0, last-first+1)
	for sequence := first; sequence <= last; sequence++ {
		event, ok := committed.Event(sequence)
		if !ok {
			t.Fatalf("committed feedback history missing sequence %d", sequence)
		}
		event.Deleted = false
		want = append(want, publicFeedbackEvent(event))
	}
	if !reflect.DeepEqual(got, want) {
		wantJSON, _ := json.Marshal(want)
		gotJSON, _ := json.Marshal(got)
		t.Fatalf("delta events differ from committed history through watermark: got=%s want=%s", gotJSON, wantJSON)
	}
}

func syncTestID(value int) string { return fmt.Sprintf("%032x", value) }

type feedbackHTTPEnvelope struct {
	Method string
	Path   string
	Status int
	Bytes  int
	Body   []byte
}

type feedbackRecordingRoundTripper struct {
	next    http.RoundTripper
	capture func(feedbackHTTPEnvelope)
}

type feedbackTestBearerTransport struct {
	http.RoundTripper
}

func (r feedbackTestBearerTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	request = request.Clone(request.Context())
	request.Header.Set("Authorization", "Bearer "+feedbackTestToken)
	return r.RoundTripper.RoundTrip(request)
}

func (r feedbackRecordingRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := r.next.RoundTrip(request)
	if err != nil || response == nil || r.capture == nil {
		return response, err
	}
	body, readErr := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if readErr != nil {
		return nil, readErr
	}
	response.Body = io.NopCloser(bytes.NewReader(body))
	r.capture(feedbackHTTPEnvelope{
		Method: request.Method, Path: request.URL.RequestURI(), Status: response.StatusCode,
		Bytes: len(body), Body: append([]byte(nil), body...),
	})
	return response, nil
}

func liveSyncRequest(t *testing.T, client *http.Client, baseURL, method, path, contentType string, input any, token string) (int, []byte, http.Header) {
	t.Helper()
	status, body, headers, err := liveSyncRequestRaw(client, baseURL, method, path, token, input, contentType)
	if err != nil {
		t.Fatalf("request %s %s: %v", method, path, err)
	}
	return status, body, headers
}

func liveSyncRequestRaw(client *http.Client, baseURL, method, path, token string, input any, contentType ...string) (int, []byte, http.Header, error) {
	var reader io.Reader
	if data, ok := input.([]byte); ok {
		reader = strings.NewReader(string(data))
	} else if input != nil {
		encoded, err := json.Marshal(input)
		if err != nil {
			return 0, nil, nil, err
		}
		reader = strings.NewReader(string(encoded))
	}
	request, err := http.NewRequest(method, baseURL+path, reader)
	if err != nil {
		return 0, nil, nil, err
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	if len(contentType) > 0 && contentType[0] != "" {
		request.Header.Set("Content-Type", contentType[0])
	} else if input != nil {
		if _, ok := input.([]byte); !ok {
			request.Header.Set("Content-Type", "application/json")
		}
	}
	response, err := client.Do(request)
	if err != nil {
		return 0, nil, nil, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return response.StatusCode, nil, response.Header.Clone(), err
	}
	return response.StatusCode, body, response.Header.Clone(), nil
}
