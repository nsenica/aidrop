package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestArtifactViewerEscapesLabelsAndFramesPublishedContent(t *testing.T) {
	page, err := renderArtifactViewer(artifactViewerData{
		Project: "demo&team", Artifact: "report<draft>", ArtifactID: "abc", RevisionID: "123",
		SourceSHA256: "digest", Format: "text/html", ContentURL: "/_aidrop/revisions/demo/report/123/content/",
		RevisionURL: "/_aidrop/revisions/demo/report/123/preview/",
	})
	if err != nil {
		t.Fatalf("renderArtifactViewer: %v", err)
	}
	contents := string(page)
	for _, want := range []string{
		"href=\"/\">Home</a>",
		"href=\"/p/demo&amp;team/\">demo&amp;team</a>",
		"report&lt;draft&gt;",
		"data-artifact-id=\"abc\" data-revision-id=\"123\" data-source-sha256=\"digest\"",
		"src=\"/_aidrop/revisions/demo/report/123/content/\"",
		"sandbox=\"allow-scripts\"",
		"id=\"comments-toggle\"",
		"id=\"stored-source\"",
		"src=\"/assets/review-shell.js?v=2\"",
		"id=\"viewed-revision\"",
		"id=\"latest-link\"",
	} {
		if !strings.Contains(contents, want) {
			t.Errorf("viewer does not contain %q: %s", want, contents)
		}
	}
	for _, unexpected := range []string{"<script>", `<script src="https://`, `src="https://`, `href="https://`, "Authorization", "Bearer ", "allow-same-origin", "allow-forms", "allow-popups"} {
		if strings.Contains(contents, unexpected) {
			t.Errorf("viewer unexpectedly contains %q", unexpected)
		}
	}
	response := httptest.NewRecorder()
	writeArtifactViewer(response, page, false)
	policy := response.Header().Get("Content-Security-Policy")
	if response.Code != http.StatusOK || !strings.Contains(policy, "script-src 'self'") ||
		!strings.Contains(policy, "connect-src 'self'") || !strings.Contains(policy, "frame-ancestors 'none'") {
		t.Fatalf("trusted shell policy/status = %q / %d", policy, response.Code)
	}
	if strings.Contains(contents, "report<draft>") || strings.Contains(contents, "demo&team") {
		t.Errorf("viewer did not escape service labels: %s", contents)
	}
}
