//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"aidrop/internal/mdview"
	"aidrop/internal/storage"
)

type originalReviewFinding struct {
	request string
	context originalContextResponse
	stopped string
}

// This consumer receives only a review instruction and public reference. It
// resolves IDs from advertised responses; fixture setup and assertions live
// on the caller's side of the HTTP boundary.
func reviewPublicReference(t *testing.T, client *http.Client, instruction, reference string) originalReviewFinding {
	t.Helper()
	if instruction == "" {
		t.Fatal("review instruction is required")
	}
	link, err := url.Parse(reference)
	if err != nil {
		t.Fatal(err)
	}
	pieces := strings.Split(strings.Trim(link.Path, "/"), "/")
	var project, artifact, pinned string
	switch {
	case len(pieces) == 3 && pieces[0] == "p":
		project, artifact = pieces[1], pieces[2]
	case len(pieces) == 6 && pieces[0] == "_aidrop" && pieces[1] == "revisions" && pieces[5] == "preview":
		project, artifact, pinned = pieces[2], pieces[3], pieces[4]
	default:
		return originalReviewFinding{stopped: "unknown_public_reference"}
	}
	base := "/api/v1/review/projects/" + project + "/artifacts/" + artifact
	host := link.Scheme + "://" + link.Host
	status, body, _ := liveSyncRequest(t, client, host, http.MethodGet, base+"/schema", "", nil, "")
	var schema struct {
		Operations map[string]struct {
			Path   string `json:"path"`
			Method string `json:"method"`
		} `json:"operations"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &schema) != nil {
		return originalReviewFinding{stopped: "schema_unavailable"}
	}
	read := func(op string, query url.Values) (int, []byte) {
		spec := schema.Operations[op]
		if spec.Method != http.MethodGet || !strings.HasPrefix(spec.Path, "/api/v1/review/") {
			t.Fatalf("unexpected advertised read operation: %+v", spec)
		}
		path := strings.NewReplacer("{project}", project, "{artifact}", artifact).Replace(spec.Path)
		if len(query) != 0 {
			path += "?" + query.Encode()
		}
		code, wire, _ := liveSyncRequest(t, client, host, spec.Method, path, "", nil, "")
		return code, wire
	}

	discovery := url.Values{}
	var finding originalReviewFinding
	var candidate *discussionThreadResponse
	var originID string
	for {
		status, body := read("discussions", discovery)
		if status == http.StatusNotFound {
			return originalReviewFinding{stopped: "original_unavailable"}
		}
		var page discussionPageResponse
		if status != http.StatusOK || json.Unmarshal(body, &page) != nil {
			t.Fatalf("discovery failed: %d %s", status, body)
		}
		for _, thread := range page.Threads {
			if thread.Thread.State != storage.FeedbackStateOpen || (pinned != "" && pinned != thread.Thread.RevisionID) {
				continue
			}
			if candidate != nil {
				return originalReviewFinding{stopped: "multiple_review_requests"}
			}
			candidate, originID = &thread, page.ArtifactID
		}
		if page.NextCursor == "" {
			break
		}
		discovery.Set("cursor", page.NextCursor)
	}
	if candidate == nil || len(candidate.Preview) == 0 {
		return originalReviewFinding{stopped: "request_unavailable"}
	}
	finding.request = candidate.Preview[0].Body
	contextQuery := url.Values{
		"artifact_id": {originID}, "revision_id": {candidate.Thread.RevisionID}, "thread_id": {candidate.Thread.ID},
	}
	for {
		status, body := read("original_context", contextQuery)
		if status == http.StatusNotFound {
			finding.stopped = "original_unavailable"
			return finding
		}
		finding.context = originalContextResponse{}
		if status != http.StatusOK || json.Unmarshal(body, &finding.context) != nil {
			t.Fatalf("context failed: %d %s", status, body)
		}
		if finding.context.Next == "" {
			break
		}
		contextQuery.Set("cursor", finding.context.Next)
	}
	switch finding.context.Outcome {
	case "recovered":
		// The saved bytes or projection are usable as evidence in a review.
	default:
		// A browser behavior or requested change needs different evidence.
		finding.stopped = finding.context.Outcome
	}
	return finding
}

func TestOriginalContextBlindReadOnlyFromPublicReference(t *testing.T) {
	handler, _ := newFeedbackTestService(t)
	listener := httptest.NewServer(handler)
	defer listener.Close()
	var records []feedbackHTTPEnvelope
	client := &http.Client{Timeout: 5 * time.Second, Transport: feedbackRecordingRoundTripper{
		next: listener.Client().Transport, capture: func(envelope feedbackHTTPEnvelope) { records = append(records, envelope) },
	}}
	fixtureHandler := feedbackListenerProxy{baseURL: listener.URL, client: listener.Client()}
	const instruction = "Review the open request for this artifact."
	for i, fixture := range []struct {
		artifact, format, request, outcome string
		source                             []byte
		pinned                             bool
		anchor                             func(storage.Metadata) storage.FeedbackAnchor
	}{
		{"notes", "text/markdown", "Review the release word café.", "recovered", []byte("Old café"), false, func(meta storage.Metadata) storage.FeedbackAnchor {
			return storage.FeedbackAnchor{Type: storage.FeedbackMarkdownSource, MarkdownSource: &mdview.SourceSelection{
				Version:   mdview.SourceVersion,
				Origin:    mdview.Origin{RevisionRef: mdview.RevisionRef{ArtifactID: meta.ArtifactID, RevisionID: meta.RevisionID}, SourceSHA256: meta.SourceSHA256},
				ByteRange: mdview.ByteRange{StartByte: 4, EndByte: 9}, Quote: "café",
			}}
		}},
		{"nested", "application/zip", "Check which ‘same label’ needs editing.", "ambiguous",
			makeHTMLTestStoreZIP(t, map[string][]byte{"index.html": []byte("<p>same label</p>"), "nested/next.html": []byte("<p>same label</p>")}),
			true, func(storage.Metadata) storage.FeedbackAnchor {
				return storage.FeedbackAnchor{Type: storage.FeedbackLiveHint, LiveHint: &storage.FeedbackLiveObservation{Quote: "same label"}}
			}},
		{"interactive", "text/html", "Review the status after pressing the button.", "missing",
			[]byte("<p>Ready</p><script>window.message='button pressed';</script>"), true, func(storage.Metadata) storage.FeedbackAnchor {
				return storage.FeedbackAnchor{Type: storage.FeedbackLiveHint, LiveHint: &storage.FeedbackLiveObservation{Quote: "button pressed"}}
			}},
		{"behavior", "text/html", "Review whether cancellation preserves answers.", "revision_only",
			[]byte("<p>Cancel fixture</p>"), true, func(storage.Metadata) storage.FeedbackAnchor {
				return storage.FeedbackAnchor{Type: storage.FeedbackRevisionOnly}
			}},
	} {
		meta := uploadFeedbackTestArtifact(t, fixtureHandler, http.MethodPost, originalTestProject, fixture.artifact, fixture.format, fixture.source)
		posted := originalTestCreate(t, fixtureHandler, fixture.artifact, meta, i+100, fixture.anchor(meta), fixture.request)
		public := meta.PublicURL
		if fixture.pinned {
			public = revisionURL(meta) + "/preview/"
		}
		uploadFeedbackTestArtifact(t, fixtureHandler, http.MethodPut, originalTestProject, fixture.artifact, "text/markdown", []byte("Unrelated later publication"))
		prior := len(records)
		got := reviewPublicReference(t, client, instruction, listener.URL+public)
		if got.request != fixture.request || got.context.ThreadID != posted.ThreadID || got.context.RevisionID != meta.RevisionID ||
			got.context.Outcome != fixture.outcome || (got.stopped == "") != (fixture.outcome == "recovered") || len(records)-prior != 3 {
			t.Fatalf("blind %s found wrong target, decision or call count: %+v, calls=%d", fixture.artifact, got, len(records)-prior)
		}
	}
	missing := reviewPublicReference(t, client, instruction, listener.URL+"/p/context-test/absent/")
	if missing.stopped != "original_unavailable" || missing.context.RevisionID != "" {
		t.Fatalf("blind consumer guessed at an inaccessible instance: %+v", missing)
	}
	responseBytes, failures := 0, 0
	for _, record := range records {
		responseBytes += len(record.Body)
		if record.Status >= 400 {
			failures++
		}
	}
	if failures != 1 {
		t.Fatalf("wire transcript missed inaccessible fixture: %+v", records)
	}
	t.Logf("blind HTTP response transcript: response_envelopes=%d response_body_bytes=%d failures=%d continuations=0 retries=0 model=none tokenizer=none", len(records), responseBytes, failures)
}

type workflowRoundTrip func(*http.Request) (*http.Response, error)

func (f workflowRoundTrip) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestOriginalWorkflowAuthorizedUpdateAndReplyReconciliation(t *testing.T) {
	handler, repository := newFeedbackTestService(t)
	listener := httptest.NewServer(handler)
	defer listener.Close()
	var records []feedbackHTTPEnvelope
	transport := feedbackRecordingRoundTripper{
		next: listener.Client().Transport, capture: func(envelope feedbackHTTPEnvelope) { records = append(records, envelope) },
	}
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	fixture := feedbackListenerProxy{baseURL: listener.URL, client: listener.Client()}
	const artifact = "authorized-notes"
	base := originalTestBase(artifact)
	r1 := uploadFeedbackTestArtifact(t, fixture, http.MethodPost, originalTestProject, artifact, "text/markdown", []byte("Original draft"))
	request := originalTestCreate(t, fixture, artifact, r1, 200, storage.FeedbackAnchor{Type: storage.FeedbackRevisionOnly}, "Clarify the release flag.")
	review := reviewPublicReference(t, client, "Review the request, without publishing or replying.", listener.URL+r1.PublicURL)
	if review.context.ThreadID != request.ThreadID || review.stopped != "revision_only" {
		t.Fatalf("unexpected review-only finding: %+v", review)
	}
	r2 := uploadFeedbackTestArtifact(t, fixture, http.MethodPut, originalTestProject, artifact, "text/markdown", []byte("Other editor's change\n"))
	for _, envelope := range records {
		if envelope.Method != http.MethodGet {
			t.Fatal("review acquired write authority from its reference")
		}
	}

	// The fixture operator separately authorizes one conditional publication
	// and a reply. This client receives only the disposable management token.
	put := func(expected, body string) *httptest.ResponseRecorder {
		path := "/api/v1/projects/" + originalTestProject + "/artifacts/" + artifact
		wireHandler := feedbackListenerProxy{baseURL: listener.URL, client: client}
		return feedbackJSONRequest(wireHandler, http.MethodPut, path, []byte(body), map[string]string{
			"Authorization": "Bearer " + feedbackTestToken, "Content-Type": "text/markdown", "If-Match": revisionETag(expected),
		})
	}
	if stale := put(r1.RevisionID, "Stale edit"); stale.Code != http.StatusPreconditionFailed {
		t.Fatalf("conditional stale candidate was not rejected: %d %s", stale.Code, stale.Body)
	}
	status, latestBody, _ := liveSyncRequest(t, client, listener.URL, http.MethodGet, "/_aidrop/meta/"+originalTestProject+"/"+artifact, "", nil, "")
	var latest storage.LatestIdentity
	if status != http.StatusOK || json.Unmarshal(latestBody, &latest) != nil || latest.LatestRevisionID != r2.RevisionID {
		t.Fatalf("stale reconciliation did not find R2: %d %s", status, latestBody)
	}
	query := url.Values{"artifact_id": {r2.ArtifactID}}
	prefix := base + "/revisions/" + latest.LatestRevisionID
	wireHandler := feedbackListenerProxy{baseURL: listener.URL, client: client}
	list := originalTestJSON[originalFilesResponse](t, originalTestGET(wireHandler, prefix+"/files", query), contextFileLimit)
	query.Set("file_sha256", list.Files[0].SHA256)
	newBase := originalTestJSON[originalExcerptResponse](t, originalTestGET(wireHandler, prefix+"/excerpt", query), contextEnvelopeLimit)
	if !newBase.Complete || newBase.Text != "Other editor's change\n" {
		t.Fatalf("read a wrong current base: %+v", newBase)
	}
	r3 := originalTestJSON[storage.Metadata](t, put(r2.RevisionID, newBase.Text+"Release flag is required.\n"), contextEnvelopeLimit)
	if r3.RevisionID == r2.RevisionID {
		t.Fatal("conditional update did not publish an immutable revision")
	}

	replyURL := base + "/threads/" + request.ThreadID + "/comments"
	for _, committed := range []bool{false, true} {
		body := "Clarified the release flag. Verify the last line at " + revisionURL(r3) + "/preview/."
		op := 201
		if committed {
			op++
			body = "Follow-up verification: the release flag is required. Verify at " + revisionURL(r3) + "/preview/."
		}
		intent, err := json.Marshal(map[string]any{
			"artifact_id": r1.ArtifactID, "revision_id": r1.RevisionID, "operation_id": syncTestID(op),
			"body": body, "author_id": "release-agent", "author_name": "Release agent", "author_kind": "agent",
		})
		if err != nil {
			t.Fatal(err)
		}
		interrupted := &http.Client{Timeout: 5 * time.Second, Transport: workflowRoundTrip(func(req *http.Request) (*http.Response, error) {
			if committed {
				res, err := transport.RoundTrip(req)
				if err != nil {
					return nil, err
				}
				_ = res.Body.Close()
				if res.StatusCode != http.StatusCreated {
					return nil, fmt.Errorf("fixture failed to commit: %d", res.StatusCode)
				}
			}
			return nil, io.ErrUnexpectedEOF
		})}
		if _, _, _, err := liveSyncRequestRaw(interrupted, listener.URL, http.MethodPost, replyURL, "", intent, "application/json"); err == nil {
			t.Fatal("reply interruption was not injected")
		}
		wire := originalTestGET(wireHandler, replyURL, url.Values{"revision_id": {r1.RevisionID}})
		if wire.Code != http.StatusOK || bytes.Contains(wire.Body.Bytes(), []byte(body)) != committed {
			t.Fatalf("thread did not reconcile uncertain reply: %d %s", wire.Code, wire.Body)
		}
		if !committed {
			retry := feedbackJSONRequest(wireHandler, http.MethodPost, replyURL, intent, feedbackWriteHeaders())
			if retry.Code != http.StatusCreated || feedbackResultFrom(t, retry).RevisionID != r1.RevisionID {
				t.Fatalf("identical retry failed on the originating revision: %d %s", retry.Code, retry.Body)
			}
		}
	}
	read := originalTestGET(wireHandler, replyURL, url.Values{"revision_id": {r1.RevisionID}})
	if read.Code != http.StatusOK || bytes.Count(read.Body.Bytes(), []byte(`"submission_channel":"rest"`)) != 3 ||
		bytes.Count(read.Body.Bytes(), []byte(r3.RevisionID+"/preview/")) != 2 {
		t.Fatalf("wrong reply count, channel or pinned destination: %d %s", read.Code, read.Body)
	}
	ids, err := repository.ListRevisionIDs(originalTestProject, artifact)
	if err != nil || len(ids) != 3 || ids[2] != r3.RevisionID {
		t.Fatalf("reply reconciliation republished or changed revision history: %v %v", ids, err)
	}
	responseBytes := 0
	for _, record := range records {
		responseBytes += len(record.Body)
	}
	t.Logf("authorized fixture HTTP transcript: server_response_envelopes=%d body_bytes=%d stale_responses=1 uncertain_replies=2 identical_retries=1", len(records), responseBytes)
}
