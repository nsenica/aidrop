package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"aidrop/internal/storage"
)

func TestFeedbackWriteWireValidationParity(t *testing.T) {
	for _, transport := range []string{"rest", "mcp"} {
		t.Run(transport, func(t *testing.T) {
			const project, artifact = "wire-validation", "site"
			handler, repo := newFeedbackTestServiceOverListener(t)
			metadata := uploadFeedbackTestArtifact(t, handler, http.MethodPost, project, artifact, "text/html", []byte("<p>Feedback fixture</p>"))
			ref := storage.FeedbackArtifact{Project: project, Artifact: artifact, ArtifactID: metadata.ArtifactID}
			base := "/api/v1/review/projects/" + project + "/artifacts/" + artifact
			var threadID string
			var operation int
			submit := func(t *testing.T, action, fields string, status int, code string) storage.FeedbackResult {
				t.Helper()
				operation++
				common := fmt.Sprintf(`"artifact_id":%q,"revision_id":%q,"operation_id":"%032x"`, metadata.ArtifactID, metadata.RevisionID, operation)
				if transport == "mcp" {
					common += fmt.Sprintf(`,"project":%q,"artifact":%q`, project, artifact)
					if action != "create" {
						common += fmt.Sprintf(`,"thread_id":%q`, threadID)
					}
					wire := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"feedback_%s","arguments":{%s,%s}}}`, action, common, fields)
					headers := feedbackWriteHeaders()
					headers["Authorization"] = "Bearer " + feedbackTestToken
					headers["Accept"] = "application/json, text/event-stream"
					response := feedbackJSONRequest(handler, http.MethodPost, "http://localhost/mcp", []byte(wire), headers)
					var envelope struct {
						Result struct {
							IsError           bool `json:"isError"`
							StructuredContent struct {
								Result storage.FeedbackResult `json:"result"`
								Error  struct {
									Code string `json:"code"`
								} `json:"error"`
							} `json:"structuredContent"`
						} `json:"result"`
					}
					if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil || response.Code != http.StatusOK ||
						envelope.Result.IsError != (code != "") || envelope.Result.StructuredContent.Error.Code != code {
						t.Fatalf("MCP %s response = %d %.500s, want tool code %q", action, response.Code, response.Body.Bytes(), code)
					}
					return envelope.Result.StructuredContent.Result
				}

				method, path := http.MethodPost, base+"/feedback"
				headers := feedbackWriteHeaders()
				switch action {
				case "reply":
					path = base + "/threads/" + threadID + "/comments"
				case "moderate":
					method = http.MethodPatch
					path = "/api/v1/projects/" + project + "/artifacts/" + artifact + "/feedback/threads/" + threadID
					headers["Authorization"] = "Bearer " + feedbackTestToken
				}
				response := feedbackJSONRequest(handler, method, path, []byte("{"+common+","+fields+"}"), headers)
				if code != "" {
					assertFeedbackError(t, response, status, code)
					return storage.FeedbackResult{}
				}
				if response.Code != status {
					t.Fatalf("REST %s status = %d %.500s, want %d", action, response.Code, response.Body.Bytes(), status)
				}
				return feedbackResultFrom(t, response)
			}

			quote := strings.Repeat("&", 2003)
			body := strings.Repeat(">", 4096)
			anchor := `"anchor":{"type":"live_hint","live_hint":{"quote":"` + quote + `"}}`
			created := submit(t, "create", anchor+`,"body":"`+body+`"`, http.StatusCreated, "")
			threadID = created.ThreadID
			if created.Body == nil || *created.Body != body || created.Context.Anchor.LiveHint == nil || created.Context.Anchor.LiveHint.Quote != quote {
				t.Fatal("create did not preserve the maximum wire anchor and body")
			}
			reply := submit(t, "reply", `"body":"`+body+`"`, http.StatusCreated, "")
			if reply.Body == nil || *reply.Body != body {
				t.Fatal("reply did not preserve the maximum body")
			}
			valid := submit(t, "reply", `"body":"Literal � and escaped \uFFFD and paired \uD83D\uDE00"`, http.StatusCreated, "")
			if valid.Body == nil || *valid.Body != "Literal � and escaped � and paired 😀" {
				t.Fatalf("valid Unicode changed: %+v", valid)
			}

			for _, test := range []struct {
				name, action, fields string
				status               int
				code                 string
			}{
				{"surrogate body", "create", anchor + `,"body":"bad \uD800"`, 400, "invalid_feedback"},
				{"invalid UTF-8", "create", anchor + `,"body":"bad ` + string([]byte{0xff}) + `"`, 400, "invalid_feedback"},
				{"nested surrogate", "create", strings.Replace(anchor, quote, `bad \uD800`, 1) + `,"body":"comment"`, 400, "invalid_feedback"},
				{"reply author surrogate", "reply", `"body":"reply","author_name":"bad \uDC00"`, 400, "invalid_feedback"},
				{"moderation author surrogate", "moderate", `"action":"resolve","expected_version":3,"author_name":"bad \uD800"`, 400, "invalid_feedback"},
				{"encoded anchor limit", "create", strings.Replace(anchor, quote, quote+"&", 1) + `,"body":"comment"`, 413, "anchor_too_large"},
				{"encoded create limit", "create", anchor + `,"body":"` + strings.Repeat(`\u003e`, 1500) + `"`, 413, "payload_too_large"},
				{"encoded reply limit", "reply", `"body":"` + strings.Repeat(`\u003e`, 1500) + `"`, 413, "payload_too_large"},
				{"decoded create limit", "create", `"anchor":{"type":"revision_only"},"body":"` + strings.Repeat("界", 1366) + `"`, 400, "invalid_feedback"},
				{"decoded reply limit", "reply", `"body":"` + strings.Repeat("界", 1366) + `"`, 400, "invalid_feedback"},
			} {
				t.Run(test.name, func(t *testing.T) {
					submit(t, test.action, test.fields, test.status, test.code)
					view, err := repo.ReadFeedback(ref)
					if err != nil || view.Version() != 3 {
						t.Fatalf("rejected write changed the feedback snapshot: view=%+v err=%v", view, err)
					}
				})
			}
		})
	}
}

func TestMCPFeedbackWriteCancellation(t *testing.T) {
	for _, queued := range []bool{true, false} {
		name := "running"
		if queued {
			name = "queued"
		}
		t.Run(name, func(t *testing.T) {
			handler, repo := newFeedbackTestService(t)
			metadata := uploadFeedbackTestArtifact(t, handler, http.MethodPost, "cancel", "artifact", "text/html", []byte("<p>fixture</p>"))
			ref := storage.FeedbackArtifact{Project: metadata.Project, Artifact: metadata.Artifact, ArtifactID: metadata.ArtifactID}
			input := storage.CreateFeedbackInput{
				FeedbackWrite: storage.FeedbackWrite{ArtifactID: ref.ArtifactID, RevisionID: metadata.RevisionID, OperationID: strings.Repeat("1", 32)},
				Anchor:        storage.FeedbackAnchor{Type: storage.FeedbackRevisionOnly},
				Body:          "One committed write",
			}
			create := func() (storage.FeedbackResult, error) {
				return repo.ManagementMCPFeedback().Comments().Create(ref.Project, ref.Artifact, input)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if queued {
				for i := 0; i < feedbackActiveLimit; i++ {
					release, ok := processFeedbackGate.acquire(time.Now().Add(time.Second))
					if !ok {
						t.Fatal("fill feedback admission gate")
					}
					defer release()
				}
			}
			started := make(chan struct{})
			allowCommit := make(chan struct{})
			unblock := sync.OnceFunc(func() { close(allowCommit) })
			defer unblock()
			committed := make(chan storage.FeedbackResult, 1)
			errs := make(chan error, 1)
			go func() {
				_, err := runMCPFeedback(ctx, input.OperationID, true, func() (storage.FeedbackResult, error) {
					close(started)
					<-allowCommit
					result, err := create()
					committed <- result
					return result, err
				})
				errs <- err
			}()

			if queued {
				deadline := time.Now().Add(time.Second)
				for {
					processFeedbackGate.mu.Lock()
					waiting := processFeedbackGate.waiting
					processFeedbackGate.mu.Unlock()
					if waiting == 1 {
						break
					}
					if time.Now().After(deadline) {
						t.Fatal("write did not enter the admission queue")
					}
					time.Sleep(time.Millisecond)
				}
			} else {
				select {
				case <-started:
				case <-time.After(time.Second):
					t.Fatal("admitted write did not start")
				}
			}
			cancel()
			var err error
			select {
			case err = <-errs:
			case <-time.After(time.Second):
				t.Fatal("canceled write did not return promptly")
			}
			mapped := nestedMap(t, structuredMap(t, feedbackMCPError(err, input.OperationID))["error"])
			if queued {
				view, err := repo.ReadFeedback(ref)
				if mapped["code"] != "feedback_timeout" || err != nil || view.Version() != 0 || len(processFeedbackGate.slots) != feedbackActiveLimit {
					t.Fatalf("queued cancellation = %v, view=%+v err=%v", mapped, view, err)
				}
				processFeedbackGate.mu.Lock()
				waiting := processFeedbackGate.waiting
				processFeedbackGate.mu.Unlock()
				if waiting != 0 {
					t.Fatalf("canceled operation left %d queued admissions", waiting)
				}
				return
			}
			if mapped["code"] != "feedback_outcome_uncertain" || mapped["operation_id"] != input.OperationID || len(processFeedbackGate.slots) != 1 {
				t.Fatalf("running cancellation = %v, used slots=%d", mapped, len(processFeedbackGate.slots))
			}
			unblock()
			var first storage.FeedbackResult
			select {
			case first = <-committed:
			case <-time.After(time.Second):
				t.Fatal("started write did not settle")
			}
			// Acquire the full gate to ensure the canceled request released its slot.
			var releases []func()
			for i := 0; i < feedbackActiveLimit; i++ {
				release, ok := processFeedbackGate.acquire(time.Now().Add(time.Second))
				if !ok {
					t.Fatal("settled write leaked a slot")
				}
				release = sync.OnceFunc(release)
				defer release()
				releases = append(releases, release)
			}
			for _, release := range releases {
				release()
			}
			replay, err := runMCPFeedback(t.Context(), input.OperationID, true, create)
			if err != nil || first.Sequence != 1 || replay.Sequence != 1 || replay.CommentID != first.CommentID {
				t.Fatalf("identical retry did not return the original result: first=%+v replay=%+v err=%v", first, replay, err)
			}
			view, err := repo.ReadFeedback(ref)
			if err != nil || view.Version() != 1 {
				t.Fatalf("identical retry advanced committed feedback: view=%+v err=%v", view, err)
			}
		})
	}
}

func TestMCPFeedbackProjectionServiceErrorsMatchREST(t *testing.T) {
	for _, test := range []struct {
		err   error
		code  string
		retry string
	}{
		{storage.ErrHTMLBusy, "feedback_validation_busy", "2"},
		{storage.ErrHTMLMetadataLimit, "feedback_validation_unavailable", ""},
		{storage.ErrHTMLUnavailable, "feedback_validation_unavailable", ""},
	} {
		t.Run(test.err.Error(), func(t *testing.T) {
			err := fmt.Errorf("stored projection: %w", test.err)
			rest := httptest.NewRecorder()
			writeFeedbackError(rest, err, "")
			assertFeedbackError(t, rest, http.StatusServiceUnavailable, test.code)
			result := feedbackMCPError(err, "")
			mapped := nestedMap(t, structuredMap(t, result)["error"])
			if !result.IsError || mapped["code"] != test.code || mapped["http_status"] != float64(http.StatusServiceUnavailable) || rest.Header().Get("Retry-After") != test.retry {
				t.Fatalf("REST %s and MCP %v did not both report %s", rest.Body, mapped, test.code)
			}
			retry, ok := mapped["retry_after_seconds"]
			if test.retry == "2" && retry != float64(2) || test.retry == "" && ok {
				t.Fatalf("unexpected MCP retry guidance: %v", mapped)
			}
		})
	}
}
