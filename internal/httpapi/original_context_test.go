//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package httpapi

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"aidrop/internal/config"
	"aidrop/internal/htmlprojection"
	"aidrop/internal/mdview"
	"aidrop/internal/storage"
)

const originalTestProject = "context-test"

func originalTestBase(artifact string) string {
	return "/api/v1/review/projects/" + originalTestProject + "/artifacts/" + artifact
}

func originalTestCreate(t *testing.T, handler http.Handler, artifact string, meta storage.Metadata, operation int, anchor any, body string) storage.FeedbackResult {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"artifact_id": meta.ArtifactID, "revision_id": meta.RevisionID, "operation_id": syncTestID(operation),
		"anchor": anchor, "body": body, "author_id": "operator:retained", "author_name": "Reviewer", "author_kind": "human",
	})
	if err != nil {
		t.Fatal(err)
	}
	res := feedbackJSONRequest(handler, http.MethodPost, originalTestBase(artifact)+"/feedback", raw, feedbackWriteHeaders())
	if res.Code != http.StatusCreated {
		t.Fatalf("create feedback = %d %s", res.Code, res.Body)
	}
	return feedbackResultFrom(t, res)
}

func originalTestGET(handler http.Handler, path string, values url.Values) *httptest.ResponseRecorder {
	if len(values) != 0 {
		path += "?" + values.Encode()
	}
	return feedbackJSONRequest(handler, http.MethodGet, path, nil, nil)
}

func originalTestContextValues(meta storage.Metadata, thread, comment string) url.Values {
	query := url.Values{"artifact_id": {meta.ArtifactID}, "revision_id": {meta.RevisionID}}
	if thread != "" {
		query.Set("thread_id", thread)
	}
	if comment != "" {
		query.Set("comment_id", comment)
	}
	return query
}

func originalTestJSON[T any](t *testing.T, response *httptest.ResponseRecorder, max int) T {
	t.Helper()
	var value T
	if response.Code != http.StatusOK || response.Body.Len() > max || json.Unmarshal(response.Body.Bytes(), &value) != nil {
		t.Fatalf("read = %d (%d bytes) %.1600s", response.Code, response.Body.Len(), response.Body)
	}
	return value
}

type originalTestMCPResult struct {
	IsError           bool              `json:"isError"`
	Content           []json.RawMessage `json:"content"`
	StructuredContent json.RawMessage   `json:"structuredContent"`
}

func originalTestMCP(handler http.Handler, token, name, args string) *httptest.ResponseRecorder {
	body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, name, args)
	headers := feedbackWriteHeaders()
	headers["Accept"] = "application/json, text/event-stream"
	if token != "" {
		headers["Authorization"] = "Bearer " + token
	}
	return feedbackJSONRequest(handler, http.MethodPost, "http://localhost/mcp", []byte(body), headers)
}

func originalTestMCPPayload[T any](t *testing.T, response *httptest.ResponseRecorder, max int) T {
	t.Helper()
	envelope := originalTestJSON[struct {
		Result originalTestMCPResult `json:"result"`
	}](t, response, max).Result
	var value T
	if envelope.IsError || len(envelope.Content) != 1 || json.Unmarshal(envelope.StructuredContent, &value) != nil {
		t.Fatalf("expected one structured MCP payload and summary: %s", response.Body)
	}
	return value
}

func TestOriginalContextKnownMarkdownAfterUpdate(t *testing.T) {
	handler, _ := newFeedbackTestServiceOverListener(t)
	const artifact = "markdown"
	raw := []byte("# Release\n\nCafé **😀** &amp; tea.\n")
	meta := uploadFeedbackTestArtifact(t, handler, http.MethodPost, originalTestProject, artifact, "text/markdown", raw)
	revision := mdview.RevisionRef{ArtifactID: meta.ArtifactID, RevisionID: meta.RevisionID}
	origin := mdview.Origin{RevisionRef: revision, SourceSHA256: meta.SourceSHA256}
	start := bytes.Index(raw, []byte("Café"))
	span := mdview.ByteRange{StartByte: start, EndByte: start + len("Café")}
	source := storage.FeedbackAnchor{Type: storage.FeedbackMarkdownSource, MarkdownSource: &mdview.SourceSelection{
		Version: mdview.SourceVersion, Origin: origin, ByteRange: span, Quote: "Café",
	}}
	rendered := storage.FeedbackAnchor{Type: storage.FeedbackMarkdownRendered, MarkdownRendered: &mdview.RenderedSelection{
		Version: mdview.RenderedVersion, Origin: origin, Block: 2, StartUTF16: 0, EndUTF16: 9, Quote: "Café 😀 &",
	}}
	first := originalTestCreate(t, handler, artifact, meta, 1, source, "Review the accented text.")
	second := originalTestCreate(t, handler, artifact, meta, 2, rendered, "Review the rendered wording.")
	latest := uploadFeedbackTestArtifact(t, handler, http.MethodPut, originalTestProject, artifact, "text/markdown", []byte("# Replacement\n"))
	for _, fixture := range []struct {
		posted       storage.FeedbackResult
		exact        *mdview.ByteRange
		verification storage.FeedbackVerification
	}{{first, &span, storage.FeedbackVerifiedSource}, {second, nil, storage.FeedbackVerifiedProjection}} {
		values := originalTestContextValues(meta, "", fixture.posted.CommentID)
		res := originalTestGET(handler, originalTestBase(artifact)+"/context", values)
		rest := originalTestJSON[originalContextResponse](t, res, contextEnvelopeLimit)
		if rest.RevisionID != revision.RevisionID || rest.RevisionID == latest.RevisionID || rest.Outcome != "recovered" || !rest.Complete ||
			rest.Origin.VerificationStatus != fixture.verification || rest.Origin.LivePageVerified ||
			rest.Comment == nil || !reflect.DeepEqual(rest.Comment.FeedbackAttribution, fixture.posted.FeedbackAttribution) ||
			rest.ThreadID != fixture.posted.ThreadID || len(rest.Evidence) != 1 || !reflect.DeepEqual(rest.Evidence[0].ExactRawQuote, fixture.exact) ||
			rest.Evidence[0].FileSHA256 != origin.SourceSHA256 {
			t.Fatalf("wrong saved context: %+v", rest)
		}
		if fixture.exact == nil {
			evidence := rest.Evidence[0]
			if len(evidence.Contributions) < 3 || evidence.Projection == nil || evidence.Projection.Block != 2 || evidence.Projection.End != 9 {
				t.Fatalf("expected disjoint source contributions: %+v", evidence)
			}
			var contributed strings.Builder
			for _, span := range evidence.Contributions {
				contributed.Write(raw[span.StartByte:span.EndByte])
			}
			if got := contributed.String(); got != "Café 😀 &amp;" {
				t.Fatalf("contribution bytes = %q", got)
			}
		}
		args := fmt.Sprintf(`{"project":%q,"artifact":%q,"artifact_id":%q,"revision_id":%q,"comment_id":%q}`,
			originalTestProject, artifact, meta.ArtifactID, meta.RevisionID, fixture.posted.CommentID)
		mcpResponse := originalTestMCP(handler, feedbackTestToken, "feedback_original_context", args)
		mcp := originalTestMCPPayload[originalContextResponse](t, mcpResponse, contextEnvelopeLimit)
		if !reflect.DeepEqual(rest, mcp) || !bytes.Equal(restJSON(t, res.Body.Bytes()), restJSON(t, originalTestJSON[struct{ Result originalTestMCPResult }](t, mcpResponse, contextEnvelopeLimit).Result.StructuredContent)) {
			t.Fatalf("REST/MCP mismatch: REST %+v MCP %+v", rest, mcp)
		}
		t.Logf("known-comment wire body bytes: REST=%d MCP JSON-RPC=%d", res.Body.Len(), mcpResponse.Body.Len())
		for _, token := range []string{"", "wrong"} {
			if response := originalTestMCP(handler, token, "feedback_original_context", args); response.Code != http.StatusUnauthorized {
				t.Fatalf("unauthorized original tool = %d", response.Code)
			}
		}
		for _, addition := range []string{`"verification_status":"verified_source"`, `"comment_id":"00000000000000000000000000000000"`, `"origin":{"channel":"web"}`} {
			response := originalTestMCP(handler, feedbackTestToken, "feedback_original_context", strings.TrimSuffix(args, "}")+","+addition+"}")
			body := response.Body.String()
			if !strings.Contains(body, `"isError":true`) && !strings.Contains(body, `"error":{`) {
				t.Fatalf("invalid MCP input accepted: %s", body)
			}
		}
		values.Set("revision_id", latest.RevisionID)
		assertFeedbackError(t, originalTestGET(handler, originalTestBase(artifact)+"/context", values), http.StatusNotFound, "original_unavailable")
	}
}

func restJSON(t *testing.T, value []byte) []byte {
	t.Helper()
	var compact bytes.Buffer
	if err := json.Compact(&compact, value); err != nil {
		t.Fatal(err)
	}
	return compact.Bytes()
}

func TestOriginalContextZIPContinuationAndPinnedModules(t *testing.T) {
	handler, repo := newFeedbackTestServiceOverListener(t)
	const artifact = "zip-site"
	const modulePath = "nested/js/main.mjs"
	module := []byte("abc😀é export const text = 'runtime only';")
	other := []byte("<p>other</p>")
	files := map[string][]byte{
		"wrapped/index.html":      other,
		"wrapped/00-partial.html": []byte("<p>≂ " + strings.Repeat("<span>"+strings.Repeat("&NotEqualTilde;", 1050)+"</span>", 4) + "</p>"),
		"wrapped/01-empty.html":   other, "wrapped/02-empty.html": other, "wrapped/03-empty.html": other,
		"wrapped/04-empty.html": other, "wrapped/nested/99-match.html": []byte("<p>≂</p>"),
		"wrapped/" + modulePath: module, "wrapped/nested/invalid.txt": {0xFF, 0xFE},
		"wrapped/nested/huge.html": []byte("<p>" + strings.Repeat("x", htmlprojection.MaxFileBytes) + "</p>"),
		"wrapped/nested/raw.css":   []byte("p{color:inherit}"),
	}
	for i := range 52 {
		files[fmt.Sprintf("wrapped/extra/modules/library-%03d.mjs", i)] = []byte("export default 1")
	}
	meta := uploadFeedbackTestArtifact(t, handler, http.MethodPost, originalTestProject, artifact, "application/zip", makeHTMLTestStoreZIP(t, files))
	live := storage.FeedbackAnchor{Type: storage.FeedbackLiveHint, LiveHint: &storage.FeedbackLiveObservation{
		Quote: "≂", Path: "../../../../outside.html", DOMHint: "forged selected node",
	}}
	posted := originalTestCreate(t, handler, artifact, meta, 1, live, "Find the repeated quote.")
	files["wrapped/"+modulePath] = []byte("export default 'R2';")
	uploadFeedbackTestArtifact(t, handler, http.MethodPut, originalTestProject, artifact, "application/zip", makeHTMLTestStoreZIP(t, files))

	contextPath := originalTestBase(artifact) + "/context"
	query := originalTestContextValues(meta, posted.ThreadID, "")
	response := originalTestGET(handler, contextPath, query)
	first := originalTestJSON[originalContextResponse](t, response, contextEnvelopeLimit)
	if first.Outcome != "incomplete" || first.Complete || first.Next == "" || len(first.Evidence) != 1 ||
		first.Origin.VerificationStatus != storage.FeedbackUnverified || first.Origin.LivePageVerified || first.Evidence[0].FilePath != "00-partial.html" {
		t.Fatalf("lost incomplete evidence or promoted forged provenance: %+v", first)
	}
	query.Set("cursor", first.Next)
	restarted := NewHandler(config.Config{BearerToken: feedbackTestToken}, repo)
	assertFeedbackError(t, originalTestGET(restarted, contextPath, query), http.StatusConflict, "context_restart_required")
	fork := originalTestContextValues(meta, posted.ThreadID, posted.CommentID)
	fork.Set("cursor", first.Next)
	assertFeedbackError(t, originalTestGET(handler, contextPath, fork), http.StatusBadRequest, "invalid_context_cursor")
	secondResponse := originalTestGET(handler, contextPath, query)
	second := originalTestJSON[originalContextResponse](t, secondResponse, contextEnvelopeLimit)
	candidateArgs := fmt.Sprintf(`{"project":%q,"artifact":%q,"artifact_id":%q,"revision_id":%q,"thread_id":%q,"cursor":%q}`,
		originalTestProject, artifact, meta.ArtifactID, meta.RevisionID, posted.ThreadID, first.Next)
	candidateMCP := originalTestMCP(handler, feedbackTestToken, "feedback_original_context", candidateArgs)
	candidateFromMCP := originalTestMCPPayload[originalContextResponse](t, candidateMCP, contextEnvelopeLimit)
	if !reflect.DeepEqual(second, candidateFromMCP) {
		t.Fatalf("cross-transport continuation changed evidence: REST %+v MCP %+v", second, candidateFromMCP)
	}
	if second.Outcome != "ambiguous" || second.Complete || len(second.Evidence) != 2 ||
		second.Evidence[0].FilePath != "00-partial.html" || second.Evidence[1].FilePath != "nested/99-match.html" ||
		second.FirstGap == nil || second.FirstGap.Reason != "file_work_limit" {
		t.Fatalf("candidate did not retain both matches and the work gap: %+v", second)
	}

	prefix := originalTestBase(artifact) + "/revisions/" + meta.RevisionID
	fileQuery := url.Values{"artifact_id": {meta.ArtifactID}}
	count, wireBytes, fileCalls := 0, response.Body.Len()+secondResponse.Body.Len(), 0
	var moduleInfo, invalidInfo storage.RetainedTextFile
	for {
		res := originalTestGET(handler, prefix+"/files", fileQuery)
		page := originalTestJSON[originalFilesResponse](t, res, contextFileLimit)
		fileCalls++
		wireBytes += res.Body.Len()
		count += len(page.Files)
		if len(page.Files) > 50 || page.ArtifactID != meta.ArtifactID || page.RevisionID != meta.RevisionID {
			t.Fatalf("wrong list bounds or identity: %+v", page)
		}
		for _, file := range page.Files {
			switch file.Path {
			case modulePath:
				moduleInfo = file
			case "nested/invalid.txt":
				invalidInfo = file
			}
		}
		if page.Complete {
			break
		}
		if page.Next == "" || fileCalls > 5 {
			t.Fatalf("list failed to advance: %+v", page)
		}
		fileQuery.Set("cursor", page.Next)
	}
	if count != len(files) || moduleInfo.Kind != "javascript" || moduleInfo.SHA256 != fmt.Sprintf("%x", sha256.Sum256(module)) {
		t.Fatalf("inventory did not find original module: count=%d file=%+v", count, moduleInfo)
	}
	listArgs := fmt.Sprintf(`{"project":%q,"artifact":%q,"artifact_id":%q,"revision_id":%q}`, originalTestProject, artifact, meta.ArtifactID, meta.RevisionID)
	listMCP := originalTestMCP(handler, feedbackTestToken, "feedback_revision_files", listArgs)
	listPage := originalTestMCPPayload[originalFilesResponse](t, listMCP, contextFileLimit)
	if len(listPage.Files) == 0 || listPage.Next == "" {
		t.Fatalf("MCP inventory = %+v", listPage)
	}

	byteQuery := url.Values{"artifact_id": {meta.ArtifactID}, "file_path": {moduleInfo.Path}, "file_sha256": {moduleInfo.SHA256}, "limit_bytes": {"4"}}
	var recovered bytes.Buffer
	byteCalls := 0
	for {
		res := originalTestGET(handler, prefix+"/excerpt", byteQuery)
		page := originalTestJSON[originalExcerptResponse](t, res, contextEnvelopeLimit)
		if !utf8.ValidString(page.Text) || int64(recovered.Len()) != page.Start || page.End-page.Start != int64(len(page.Text)) ||
			(page.Start == 0 && page.Text != "abc") {
			t.Fatalf("split or skipped UTF-8 bytes: %+v", page)
		}
		recovered.WriteString(page.Text)
		byteCalls++
		wireBytes += res.Body.Len()
		if page.Complete {
			break
		}
		if page.Next == "" || byteCalls > len(module) {
			t.Fatalf("excerpt failed to advance: %+v", page)
		}
		byteQuery.Set("cursor", page.Next)
	}
	if !bytes.Equal(recovered.Bytes(), module) {
		t.Fatalf("recovered original module = %q, want %q", recovered.Bytes(), module)
	}
	args := strings.TrimSuffix(listArgs, "}") + fmt.Sprintf(`,"file_path":%q,"file_sha256":%q,"limit_bytes":4}`, moduleInfo.Path, moduleInfo.SHA256)
	excerptMCP := originalTestMCP(handler, feedbackTestToken, "feedback_revision_excerpt", args)
	excerpt := originalTestMCPPayload[originalExcerptResponse](t, excerptMCP, contextEnvelopeLimit)
	if excerpt.Text != "abc" || excerpt.End != 3 || excerpt.Next == "" {
		t.Fatalf("MCP scalar boundary = %+v", excerpt)
	}
	for _, spec := range []struct{ name, args string }{
		{"feedback_revision_files", listArgs}, {"feedback_revision_excerpt", args},
	} {
		for _, token := range []string{"", "wrong"} {
			if res := originalTestMCP(handler, token, spec.name, spec.args); res.Code != http.StatusUnauthorized {
				t.Fatalf("unauthorized %s = %d", spec.name, res.Code)
			}
		}
	}
	byteQuery.Del("cursor")
	byteQuery.Set("file_path", invalidInfo.Path)
	byteQuery.Set("file_sha256", invalidInfo.SHA256)
	assertFeedbackError(t, originalTestGET(handler, prefix+"/excerpt", byteQuery), http.StatusUnprocessableEntity, "unsupported_text_encoding")
	byteQuery.Set("file_path", "../"+invalidInfo.Path)
	assertFeedbackError(t, originalTestGET(handler, prefix+"/excerpt", byteQuery), http.StatusBadRequest, "invalid_query")
	t.Logf("ZIP read transcript: candidate_calls=2 inventory_calls=%d excerpt_calls=%d REST_success_body_bytes=%d MCP_candidates_envelope=%d MCP_file_envelope=%d MCP_excerpt_envelope=%d",
		fileCalls, byteCalls, wireBytes, candidateMCP.Body.Len(), listMCP.Body.Len(), excerptMCP.Body.Len())

	if err := repo.DeleteArtifact(originalTestProject, artifact); err != nil {
		t.Fatal(err)
	}
	uploadFeedbackTestArtifact(t, handler, http.MethodPost, originalTestProject, artifact, "text/html", other)
	assertFeedbackError(t, originalTestGET(handler, contextPath, query), http.StatusNotFound, "original_unavailable")
	assertFeedbackError(t, originalTestGET(handler, prefix+"/files", fileQuery), http.StatusNotFound, "original_unavailable")
}

func TestOriginalCursorExpiryUsesInitialDeadline(t *testing.T) {
	now := time.Now()
	q := originalQuery{op: originalContext}
	var cursors originalCursors
	start, err := cursors.load("", q, now)
	if err != nil {
		t.Fatal(err)
	}
	token, err := cursors.save(start, now)
	if err != nil {
		t.Fatal(err)
	}
	nearExpiry := now.Add(contextCursorTTL - time.Second)
	next, err := cursors.load(token, q, nearExpiry)
	if err != nil {
		t.Fatal(err)
	}
	continued, err := cursors.save(next, nearExpiry)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cursors.load(continued, q, now.Add(contextCursorTTL)); err == nil || err.Error() != "context_restart_required" {
		t.Fatalf("expired cursor did not require a restart: %v", err)
	}
}

func TestOriginalContextStandaloneOutcomes(t *testing.T) {
	root := t.TempDir()
	repo, err := storage.OpenV2(root)
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	server := httptest.NewServer(NewHandler(config.Config{BearerToken: feedbackTestToken}, repo))
	defer server.Close()
	handler := feedbackListenerProxy{baseURL: server.URL, client: server.Client()}
	const artifact = "standalone"
	raw := []byte(`<!doctype html><html><head><meta http-equiv="Content-Security-Policy" content="default-src 'none'; script-src 'none'"></head><body><p>Visible <em>café</em>.</p><script>document.body.textContent='runtime only';</script></body></html>`)
	meta := uploadFeedbackTestArtifact(t, handler, http.MethodPost, originalTestProject, artifact, "text/html", raw)
	ref := storage.HTMLRevision{Project: originalTestProject, Artifact: artifact, ArtifactID: meta.ArtifactID, RevisionID: meta.RevisionID}
	p, err := repo.LoadHTMLProjection(t.Context(), ref, "")
	if err != nil {
		t.Fatal(err)
	}
	block := p.Blocks[0]
	for _, test := range []struct {
		anchor  storage.FeedbackAnchor
		outcome string
	}{
		{storage.FeedbackAnchor{Type: storage.FeedbackLiveHint, LiveHint: &storage.FeedbackLiveObservation{Quote: "runtime only"}}, "missing"},
		{storage.FeedbackAnchor{Type: storage.FeedbackLiveHint, LiveHint: &storage.FeedbackLiveObservation{Quote: "Visible café.", Path: "../../privileged", DOMHint: "body"}}, "unique"},
		{storage.FeedbackAnchor{Type: storage.FeedbackRevisionOnly}, "revision_only"},
		{storage.FeedbackAnchor{Type: storage.FeedbackStoredProjection, StoredProjection: &storage.FeedbackStoredSelection{
			FileSHA256: p.SHA256, MappingVersion: p.Version, Units: p.Units, Start: block.Start, End: block.End, Quote: block.Text,
		}}, "recovered"},
	} {
		t.Run(test.outcome, func(t *testing.T) {
			posted := originalTestCreate(t, handler, artifact, meta, len(test.outcome), test.anchor, "Review behavior.")
			query := originalTestContextValues(meta, posted.ThreadID, "")
			res := originalTestGET(handler, originalTestBase(artifact)+"/context", query)
			got := originalTestJSON[originalContextResponse](t, res, contextEnvelopeLimit)
			if got.Outcome != test.outcome || !got.Complete || got.Origin.LivePageVerified ||
				(got.Origin.VerificationStatus == storage.FeedbackVerifiedProjection) != (test.outcome == "recovered") ||
				(got.Origin.Anchor == nil || !reflect.DeepEqual(*got.Origin.Anchor, test.anchor)) {
				t.Fatalf("origin was changed or wrong outcome: %+v", got)
			}
			if test.outcome == "recovered" && (len(got.Evidence) != 1 || got.Evidence[0].ExactRawQuote != nil || len(got.Evidence[0].Contributions) < 2) {
				t.Fatalf("stored source contributions lost: %+v", got.Evidence)
			}
		})
	}
	missing := originalTestCreate(t, handler, artifact, meta, 77, storage.FeedbackAnchor{Type: storage.FeedbackRevisionOnly}, "Find the unavailable original.")
	uploadFeedbackTestArtifact(t, handler, http.MethodPut, originalTestProject, artifact, "text/html", []byte("<p>Different replacement</p>"))
	found := false
	if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && entry.Name() == "source" && filepath.Base(filepath.Dir(path)) == meta.RevisionID {
			found = true
			return os.Remove(path)
		}
		return err
	}); err != nil || !found {
		t.Fatalf("remove only disposable R1 source: found=%v err=%v", found, err)
	}
	res := originalTestGET(handler, originalTestBase(artifact)+"/context", originalTestContextValues(meta, missing.ThreadID, ""))
	got := originalTestJSON[originalContextResponse](t, res, contextEnvelopeLimit)
	if got.Outcome != "unavailable" || got.Complete || got.RevisionID != meta.RevisionID {
		t.Fatalf("missing original fell through to replacement: %+v", got)
	}
}

func TestOriginalContextContributionContinuation(t *testing.T) {
	handler, _ := newFeedbackTestServiceOverListener(t)
	const artifact = "many-contributions"
	source := []byte("<p>" + strings.Repeat("<em>é</em>", 45) + "</p>")
	meta := uploadFeedbackTestArtifact(t, handler, http.MethodPost, originalTestProject, artifact, "text/html", source)
	posted := originalTestCreate(t, handler, artifact, meta, 1, storage.FeedbackAnchor{
		Type: storage.FeedbackStoredProjection,
		StoredProjection: &storage.FeedbackStoredSelection{
			FileSHA256: meta.SourceSHA256, MappingVersion: htmlprojection.Version, Units: htmlprojection.Units,
			End: 45, Quote: strings.Repeat("é", 45),
		},
	}, "Review this wording.")
	uploadFeedbackTestArtifact(t, handler, http.MethodPut, originalTestProject, artifact, "text/html", []byte("<p>Replacement</p>"))
	query := originalTestContextValues(meta, posted.ThreadID, "")
	var all []mdview.ByteRange
	for page := 0; ; page++ {
		res := originalTestGET(handler, originalTestBase(artifact)+"/context", query)
		got := originalTestJSON[originalContextResponse](t, res, contextEnvelopeLimit)
		if got.RangeOffset != len(all) || len(got.Evidence) != 1 || got.Evidence[0].ExactRawQuote != nil ||
			got.Origin.VerificationStatus != storage.FeedbackVerifiedProjection || got.Origin.LivePageVerified ||
			(page == 0 && got.Outcome != "recovered") || (page > 0 && got.Outcome != "evidence_page") {
			t.Fatalf("contribution page %d = %+v", page, got)
		}
		all = append(all, got.Evidence[0].Contributions...)
		if got.EvidenceNext == "" {
			break
		}
		if page >= 3 || got.Next != "" {
			t.Fatalf("contribution page failed to advance: %+v", got)
		}
		query.Set("cursor", got.EvidenceNext)
	}
	if len(all) != 45 {
		t.Fatalf("got %d contributing spans", len(all))
	}
	for i, span := range all {
		if span.StartByte != 7+i*11 || string(source[span.StartByte:span.EndByte]) != "é" {
			t.Fatalf("misaligned contributing span %d = %+v", i, span)
		}
	}
}

func TestOriginalExcerptBoundsEscapedTextAndLargeFile(t *testing.T) {
	handler, _ := newFeedbackTestServiceOverListener(t)
	const artifact = "large-text"
	const escaped = "\x01"
	raw := []byte(strings.Repeat(escaped, 1024*1024))
	meta := uploadFeedbackTestArtifact(t, handler, http.MethodPost, originalTestProject, artifact, "text/markdown", raw)
	wire := func(cursor string) *httptest.ResponseRecorder {
		args := fmt.Sprintf(`{"project":%q,"artifact":%q,"artifact_id":%q,"revision_id":%q,"file_sha256":%q,"start_byte":2048`,
			originalTestProject, artifact, meta.ArtifactID, meta.RevisionID, meta.SourceSHA256)
		if cursor != "" {
			args += fmt.Sprintf(`,"cursor":%q`, cursor)
		}
		return originalTestMCP(handler, feedbackTestToken, "feedback_revision_excerpt", args+"}")
	}
	first := originalTestMCPPayload[originalExcerptResponse](t, wire(""), contextEnvelopeLimit)
	second := originalTestMCPPayload[originalExcerptResponse](t, wire(first.Next), contextEnvelopeLimit)
	if first.Start != 2048 || first.Complete || first.Next == "" || first.End != second.Start || second.Next == "" ||
		first.End-first.Start > 2048 || first.Text+second.Text != string(raw[first.Start:second.End]) {
		t.Fatalf("bounded escaping disrupted byte continuation: [%d,%d) [%d,%d)", first.Start, first.End, second.Start, second.End)
	}
}

func TestOriginalExcerptContinuationAtRequestLimits(t *testing.T) {
	handler, _ := newFeedbackTestServiceOverListener(t)
	const artifact = "excerpt-budget"
	const baseLimit = 8192
	const tail = "🦊tail"
	module := strings.Repeat("é", 1023) + tail
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(module)))
	pathPrefix := strings.Repeat(strings.Repeat("%", 220)+"/", 12)
	query := url.Values{
		"artifact_id": {strings.Repeat("0", 32)}, "file_sha256": {digest},
		"start_byte": {"0"}, "limit_bytes": {"2048"}, "file_path": {pathPrefix + ".mjs"},
	}
	modulePath := pathPrefix + strings.Repeat("x", baseLimit-len(query.Encode())) + ".mjs"
	meta := uploadFeedbackTestArtifact(t, handler, http.MethodPost, originalTestProject, artifact, "application/zip",
		makeHTMLTestStoreZIP(t, map[string][]byte{"index.html": []byte("<p>R1</p>"), modulePath: []byte(module)}))
	uploadFeedbackTestArtifact(t, handler, http.MethodPut, originalTestProject, artifact, "text/html", []byte("<p>R2</p>"))
	prefix := originalTestBase(artifact) + "/revisions/" + meta.RevisionID
	inventory := originalTestJSON[originalFilesResponse](t,
		originalTestGET(handler, prefix+"/files", url.Values{"artifact_id": {meta.ArtifactID}}), contextFileLimit)
	var file storage.RetainedTextFile
	for _, entry := range inventory.Files {
		if entry.Path == modulePath {
			file = entry
		}
	}
	if file.SHA256 != digest {
		t.Fatal("inventory did not return the pinned module path and digest")
	}
	query.Set("artifact_id", meta.ArtifactID)
	query.Set("file_path", file.Path)
	query.Set("file_sha256", file.SHA256)

	assertFirst := func(t *testing.T, page originalExcerptResponse) {
		t.Helper()
		if page.ArtifactID != meta.ArtifactID || page.RevisionID != meta.RevisionID || page.File != file || page.Units != "bytes" ||
			page.Start != 0 || page.End != 2046 || page.Text != module[:2046] || page.Complete || len(page.Next) != 32 {
			t.Fatalf("first page did not stop at the pinned UTF-8 boundary: [%d,%d), complete=%t", page.Start, page.End, page.Complete)
		}
	}
	assertTail := func(t *testing.T, page originalExcerptResponse) {
		t.Helper()
		if page.ArtifactID != meta.ArtifactID || page.RevisionID != meta.RevisionID || page.File != file || page.Units != "bytes" ||
			page.Start != 2046 || page.End != int64(len(module)) || page.Text != tail || !page.Complete || page.Next != "" {
			t.Fatalf("continuation did not return the pinned UTF-8 tail: [%d,%d) %q, complete=%t", page.Start, page.End, page.Text, page.Complete)
		}
	}
	t.Run("REST", func(t *testing.T) {
		base := query.Encode()
		get := func(raw string) *httptest.ResponseRecorder {
			return feedbackJSONRequest(handler, http.MethodGet, prefix+"/excerpt?"+raw, nil, nil)
		}
		if len(base) != baseLimit {
			t.Fatalf("base query has %d bytes, want %d", len(base), baseLimit)
		}
		first := originalTestJSON[originalExcerptResponse](t, get(base), contextEnvelopeLimit)
		assertFirst(t, first)
		continued := base + "&cursor=" + first.Next
		assertTail(t, originalTestJSON[originalExcerptResponse](t, get(continued), contextEnvelopeLimit))
		assertFeedbackError(t, get(base+"&"), http.StatusBadRequest, "invalid_query")
		assertFeedbackError(t, get(continued+"&"), http.StatusBadRequest, "invalid_query")
		assertFeedbackError(t, get(base+"&cursor="+strings.Repeat("g", 32)), http.StatusBadRequest, "invalid_context_cursor")
		duplicate := strings.Replace(continued, "&start_byte=0", "", 1) + "&cursor="
		assertFeedbackError(t, get(duplicate), http.StatusBadRequest, "invalid_query")
		for _, change := range [][2]string{
			{"x.mjs", "y.mjs"}, {digest, strings.Repeat("0", 64)}, {"start_byte=0", "start_byte=1"}, {"limit_bytes=2048", "limit_bytes=2047"},
		} {
			assertFeedbackError(t, get(strings.Replace(continued, change[0], change[1], 1)), http.StatusBadRequest, "invalid_context_cursor")
		}
	})
	t.Run("MCP", func(t *testing.T) {
		// Pad inside the object to reach the JSON byte cap without changing the scope.
		fields := fmt.Sprintf(`{"project":%q,"artifact":%q,"artifact_id":%q,"revision_id":%q,"file_path":%q,"file_sha256":%q,"start_byte":0,"limit_bytes":2048`,
			originalTestProject, artifact, meta.ArtifactID, meta.RevisionID, file.Path, file.SHA256)
		base := fields + strings.Repeat(" ", baseLimit-len(fields)-1)
		call := func(args string) *httptest.ResponseRecorder {
			return originalTestMCP(handler, feedbackTestToken, "feedback_revision_excerpt", args)
		}
		assertError := func(args string, status int, code string) {
			t.Helper()
			res := originalTestJSON[struct {
				Result originalTestMCPResult `json:"result"`
			}](t, call(args), contextEnvelopeLimit).Result
			var content struct {
				Error struct {
					Code   string `json:"code"`
					Status int    `json:"http_status"`
				} `json:"error"`
			}
			if !res.IsError || json.Unmarshal(res.StructuredContent, &content) != nil || content.Error.Code != code || content.Error.Status != status {
				t.Fatalf("MCP error = %s, want %d %s", res.StructuredContent, status, code)
			}
		}
		first := originalTestMCPPayload[originalExcerptResponse](t, call(base+"}"), contextEnvelopeLimit)
		assertFirst(t, first)
		cursorField := fmt.Sprintf(`,"cursor":%q}`, first.Next)
		assertTail(t, originalTestMCPPayload[originalExcerptResponse](t, call(base+cursorField), contextEnvelopeLimit))
		assertError(base+" }", http.StatusRequestEntityTooLarge, "payload_too_large")
		assertError(base+" "+cursorField, http.StatusRequestEntityTooLarge, "payload_too_large")
		assertError(base+fmt.Sprintf(`,"cursor":%q}`, strings.Repeat("g", 32)), http.StatusBadRequest, "invalid_context_cursor")
		duplicate := base[:len(base)-(len(cursorField)-1)] + strings.TrimSuffix(cursorField, "}") + cursorField
		assertError(duplicate, http.StatusBadRequest, "invalid_feedback")
		for _, change := range [][2]string{
			{"x.mjs", "y.mjs"}, {digest, strings.Repeat("0", 64)}, {`"start_byte":0`, `"start_byte":1`}, {`"limit_bytes":2048`, `"limit_bytes":2047`},
		} {
			assertError(strings.Replace(base+cursorField, change[0], change[1], 1), http.StatusBadRequest, "invalid_context_cursor")
		}
	})
}

func TestOriginalContextConcurrentCursorReplay(t *testing.T) {
	handler, _ := newFeedbackTestServiceOverListener(t)
	const artifact = "concurrent"
	files := map[string][]byte{"index.html": []byte("<p>fixture</p>")}
	for i := range 60 {
		files[fmt.Sprintf("nested/%03d.mjs", i)] = []byte("export default 1")
	}
	meta := uploadFeedbackTestArtifact(t, handler, http.MethodPost, originalTestProject, artifact, "application/zip", makeHTMLTestStoreZIP(t, files))
	path := originalTestBase(artifact) + "/revisions/" + meta.RevisionID + "/files"
	values := url.Values{"artifact_id": {meta.ArtifactID}}
	first := originalTestJSON[originalFilesResponse](t, originalTestGET(handler, path, values), contextFileLimit)
	if first.Next == "" {
		t.Fatal("fixture did not produce a cursor")
	}
	values.Set("cursor", first.Next)
	args := fmt.Sprintf(`{"project":%q,"artifact":%q,"artifact_id":%q,"revision_id":%q,"cursor":%q}`,
		originalTestProject, artifact, meta.ArtifactID, meta.RevisionID, first.Next)
	sequential := originalTestJSON[originalFilesResponse](t, originalTestGET(handler, path, values), contextFileLimit)
	const calls = 8
	type replay struct {
		mcp      bool
		response *httptest.ResponseRecorder
	}
	results := make(chan replay, calls)
	for i := range calls {
		go func() {
			if i%2 == 0 {
				results <- replay{mcp: true, response: originalTestMCP(handler, feedbackTestToken, "feedback_revision_files", args)}
			} else {
				results <- replay{response: originalTestGET(handler, path, values)}
			}
		}()
	}
	for range calls {
		result := <-results
		var page originalFilesResponse
		if result.mcp {
			page = originalTestMCPPayload[originalFilesResponse](t, result.response, contextFileLimit)
		} else {
			page = originalTestJSON[originalFilesResponse](t, result.response, contextFileLimit)
		}
		if !reflect.DeepEqual(page, sequential) || !page.Complete || len(page.Files)+len(first.Files) != len(files) {
			t.Fatalf("concurrent cursor replay changed page: %+v", page)
		}
	}
}

func TestOriginalContextLargeEscapedAnchorRetainsOutcome(t *testing.T) {
	handler, _ := newFeedbackTestServiceOverListener(t)
	const artifact = "escaped-origin"
	meta := uploadFeedbackTestArtifact(t, handler, http.MethodPost, originalTestProject, artifact, "text/html", []byte("<p>other</p>"))
	quote := strings.Repeat("&", 2003)
	raw := fmt.Sprintf(`{"artifact_id":%q,"revision_id":%q,"operation_id":%q,"anchor":{"type":"live_hint","live_hint":{"quote":%q}},"body":"Review this quote."}`,
		meta.ArtifactID, meta.RevisionID, syncTestID(1), quote)
	base := originalTestBase(artifact)
	write := feedbackJSONRequest(handler, http.MethodPost, base+"/feedback", []byte(raw), feedbackWriteHeaders())
	if write.Code != http.StatusCreated {
		t.Fatalf("escaped input was not accepted: %d %s", write.Code, write.Body)
	}
	posted := feedbackResultFrom(t, write)
	values := originalTestContextValues(meta, posted.ThreadID, "")
	response := originalTestGET(handler, base+"/context", values)
	got := originalTestJSON[originalContextResponse](t, response, contextEnvelopeLimit)
	if !got.Complete || got.Outcome != "missing" || got.Origin.Anchor != nil || !got.Origin.AnchorOmitted ||
		got.Origin.AnchorType != storage.FeedbackLiveHint || got.Origin.VerificationStatus != storage.FeedbackUnverified {
		t.Fatalf("large saved anchor lost its outcome: %+v", got)
	}
	detail := originalTestJSON[feedbackThreadResponse](t, originalTestGET(handler, base+"/threads/"+posted.ThreadID, nil), feedbackPageLimit)
	if detail.Thread.Context.Anchor.LiveHint == nil || detail.Thread.Context.Anchor.LiveHint.Quote != quote {
		t.Fatal("omitting the anchor from the context envelope changed its saved quote")
	}
}
