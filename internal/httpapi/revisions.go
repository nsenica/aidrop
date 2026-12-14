package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"aidrop/internal/htmlprojection"
	"aidrop/internal/mdview"
	"aidrop/internal/storage"
)

func revisionURL(metadata storage.Metadata) string {
	return "/_aidrop/revisions/" + metadata.Project + "/" + metadata.Artifact + "/" + metadata.RevisionID
}

func (s *server) revisionPreview(w http.ResponseWriter, r *http.Request) {
	setPublicArtifactHeaders(w)
	revision, body, err := s.repository.GetRevisionPublicRoot(r.PathValue("project"), r.PathValue("artifact"), r.PathValue("revision"))
	if err != nil {
		writeStorageError(w, err)
		return
	}
	s.servePreview(w, r, revision.Metadata, body)
}

func (s *server) servePreview(w http.ResponseWriter, r *http.Request, metadata storage.Metadata, body []byte) {
	setPublicArtifactHeaders(w)
	head := r.Method == http.MethodHead
	if metadata.Format != storage.FormatHTML && metadata.Format != storage.FormatZIP && metadata.Format != storage.FormatMarkdown {
		s.notFound(w, r)
		return
	}
	// Legacy volumes have no immutable revision identity or feedback store. Keep
	// their established standalone Markdown preview until they are upgraded.
	if metadata.Format == storage.FormatMarkdown && metadata.RevisionID == "" {
		page, hasPlantUML, err := mdview.RenderPage(metadata.Project, metadata.Artifact, body)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "render_failed", "could not render Markdown artifact")
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		policy := "default-src 'none'; style-src 'unsafe-inline'; script-src 'self' 'unsafe-inline'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
		if hasPlantUML {
			policy += "; frame-src 'self'; img-src blob:"
		}
		w.Header().Set("Content-Security-Policy", policy)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Length", strconv.Itoa(len(page)))
		w.WriteHeader(http.StatusOK)
		if !head {
			_, _ = w.Write(page)
		}
		return
	}
	viewer := artifactViewerData{
		Project: metadata.Project, Artifact: metadata.Artifact,
		ArtifactID: metadata.ArtifactID, RevisionID: metadata.RevisionID, SourceSHA256: metadata.SourceSHA256,
		Format: string(metadata.Format), Legacy: metadata.RevisionID == "",
		ContentURL: publicArtifactContentPath(metadata.Project, metadata.Artifact),
	}
	if metadata.RevisionID != "" {
		base := revisionURL(metadata)
		viewer.ContentURL = base + "/content/"
		viewer.RevisionURL = base + "/preview/"
		viewer.ZIP = metadata.Format == storage.FormatZIP
	}
	page, err := renderArtifactViewer(viewer)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "render_failed", "could not render artifact viewer")
		return
	}
	setRevisionHeaders(w, metadata, "viewer-v1")
	writeArtifactViewer(w, page, head)
}

func artifactEntryPoint(metadata storage.Metadata) string {
	if metadata.Format == storage.FormatHTML {
		return "index.html"
	}
	return metadata.EntryPoint
}

func (s *server) revisionContent(w http.ResponseWriter, r *http.Request) {
	setPublicArtifactHeaders(w)
	path := r.PathValue("path")
	if path != "" {
		if strings.HasSuffix(path, "/") {
			path += "index.html"
		}
		s.serveRevisionFile(w, r, path, true)
		return
	}
	revision, body, err := s.repository.GetRevisionPublicRoot(r.PathValue("project"), r.PathValue("artifact"), r.PathValue("revision"))
	if err != nil {
		writeStorageError(w, err)
		return
	}
	if revision.Format == storage.FormatMarkdown {
		page, hasPlantUML, err := mdview.RenderReviewPage(revision.Project, revision.Artifact, body, mdview.RevisionRef{
			ArtifactID: revision.ArtifactID, RevisionID: revision.RevisionID,
		})
		if err != nil {
			writeError(w, http.StatusInternalServerError, "render_failed", "could not render Markdown artifact")
			return
		}
		setRevisionHeaders(w, revision.Metadata, "markdown-preview-v1")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		policy := "default-src 'none'; style-src 'unsafe-inline'; script-src 'self' 'unsafe-inline'; base-uri 'none'; form-action 'none'; frame-ancestors 'self'; sandbox allow-scripts"
		if hasPlantUML {
			policy += "; frame-src 'self'; img-src blob:"
		}
		w.Header().Set("Content-Security-Policy", policy)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Length", strconv.Itoa(len(page)))
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(page)
		}
		return
	}
	if revision.Format != storage.FormatHTML && revision.Format != storage.FormatZIP {
		s.notFound(w, r)
		return
	}
	entryPoint := artifactEntryPoint(revision.Metadata)
	setPreviewFileHeaders(w, revision, entryPoint)
	serveRevisionPreviewFile(w, entryPoint, body, r.Method == http.MethodHead)
}

func (s *server) revisionSource(w http.ResponseWriter, r *http.Request) {
	setPublicArtifactHeaders(w)
	revision, body, err := s.repository.GetRevision(r.PathValue("project"), r.PathValue("artifact"), r.PathValue("revision"))
	if err != nil {
		writeStorageError(w, err)
		return
	}
	setRevisionHeaders(w, revision.Metadata, "source")
	serveSource(w, body, r.Method == http.MethodHead)
}

func (s *server) revisionFile(w http.ResponseWriter, r *http.Request) {
	setPublicArtifactHeaders(w)
	s.serveRevisionFile(w, r, r.PathValue("path"), false)
}

func (s *server) serveRevisionFile(w http.ResponseWriter, r *http.Request, path string, preview bool) {
	revision, body, err := s.repository.ReadRevisionSiteFile(r.PathValue("project"), r.PathValue("artifact"), r.PathValue("revision"), path)
	if errors.Is(err, storage.ErrInvalidSitePath) {
		s.notFound(w, r)
		return
	}
	if err != nil {
		writeStorageError(w, err)
		return
	}
	head := r.Method == http.MethodHead
	if preview {
		setPreviewFileHeaders(w, revision, path)
		serveRevisionPreviewFile(w, path, body, head)
		return
	}
	setRevisionHeaders(w, revision.Metadata, "file")
	setFileDigest(w, revision, path)
	serveSiteFileWithPolicy(w, path, body, head, false, true)
}

func setPreviewFileHeaders(w http.ResponseWriter, revision storage.Revision, path string) {
	representation := "file"
	if isHTMLPath(path) {
		representation = "html-preview-v1"
	}
	setRevisionHeaders(w, revision.Metadata, representation)
	setFileDigest(w, revision, path)
}

func setFileDigest(w http.ResponseWriter, revision storage.Revision, path string) {
	if file, ok := revision.Files[path]; ok {
		w.Header().Set("X-AI-Drop-File-SHA256", file.SHA256)
	}
}

func setRevisionHeaders(w http.ResponseWriter, metadata storage.Metadata, representation string) {
	if metadata.RevisionID == "" {
		return
	}
	w.Header().Set("X-AI-Drop-Artifact-ID", metadata.ArtifactID)
	w.Header().Set("X-AI-Drop-Revision-ID", metadata.RevisionID)
	w.Header().Set("X-AI-Drop-Source-SHA256", metadata.SourceSHA256)
	w.Header().Set("X-AI-Drop-Representation", representation)
}

func (s *server) revisionReview(w http.ResponseWriter, r *http.Request) {
	setPublicArtifactHeaders(w)
	const version = "stored-projection-v1"
	if r.PathValue("version") != version {
		s.notFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		methodNotAllowed(w, "GET, HEAD")
		return
	}
	query := r.URL.Query()
	for key, values := range query {
		if (key != "file_path" && key != "after") || len(values) != 1 {
			writeError(w, http.StatusBadRequest, "invalid_review_query", "stored projection accepts one file_path or after value")
			return
		}
	}
	if query.Has("file_path") && query.Has("after") {
		writeError(w, http.StatusBadRequest, "invalid_review_query", "file_path and after cannot be combined")
		return
	}
	revision, err := s.repository.GetRevisionMetadata(r.PathValue("project"), r.PathValue("artifact"), r.PathValue("revision"))
	if err != nil {
		writeStorageError(w, err)
		return
	}
	if revision.Format != storage.FormatHTML && revision.Format != storage.FormatZIP {
		writeError(w, http.StatusUnprocessableEntity, "stored_projection_unsupported", "stored HTML text is unavailable for this format")
		return
	}
	setRevisionHeaders(w, revision.Metadata, version)
	ref := storage.HTMLRevision{
		Project: revision.Project, Artifact: revision.Artifact,
		ArtifactID: revision.ArtifactID, RevisionID: revision.RevisionID,
	}
	if query.Has("file_path") {
		projection, err := s.repository.LoadHTMLProjection(r.Context(), ref, query.Get("file_path"))
		if err != nil {
			writeStoredProjectionError(w, err)
			return
		}
		writeReviewJSON(w, http.StatusOK, projection, r.Method == http.MethodHead)
		return
	}
	var after *string
	if query.Has("after") {
		value := query.Get("after")
		after = &value
	}
	page, err := s.repository.ListHTMLFiles(r.Context(), ref, after)
	if err != nil {
		writeStoredProjectionError(w, err)
		return
	}
	writeReviewJSON(w, http.StatusOK, page, r.Method == http.MethodHead)
}

func writeStoredProjectionError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, storage.ErrInvalidSitePath), errors.Is(err, storage.ErrNotFound):
		writeError(w, http.StatusNotFound, "stored_projection_unavailable", "the selected HTML file is unavailable in this revision")
	case errors.Is(err, storage.ErrHTMLBusy):
		w.Header().Set("Retry-After", "2")
		writeError(w, http.StatusServiceUnavailable, "stored_projection_busy", "stored text work is busy; retry this revision and file")
	case errors.Is(err, storage.ErrHTMLMetadataLimit), errors.Is(err, storage.ErrHTMLUnavailable):
		writeError(w, http.StatusServiceUnavailable, "stored_projection_unavailable", "retained source metadata or bytes are unavailable")
	case errors.Is(err, htmlprojection.ErrUnsupported), errors.Is(err, htmlprojection.ErrMalformed),
		errors.Is(err, htmlprojection.ErrEncoding), errors.Is(err, htmlprojection.ErrLimit):
		writeError(w, http.StatusUnprocessableEntity, "stored_projection_unsupported", "this file is outside the bounded stored-text subset")
	default:
		writeStorageError(w, err)
	}
}

func writeReviewJSON(w http.ResponseWriter, status int, value any, head bool) {
	body, err := json.Marshal(value)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "review_encoding_failed", "could not encode stored review text")
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	if !head {
		_, _ = w.Write(body)
	}
}

func (s *server) latestIdentity(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	identity, err := s.repository.GetLatestIdentity(r.PathValue("project"), r.PathValue("artifact"))
	if err != nil {
		writeStorageError(w, err)
		return
	}
	tag := revisionETag(identity.LatestRevisionID)
	w.Header().Set("ETag", tag)
	w.Header().Set("Cache-Control", "public, no-cache")
	if tags, ok := parseEntityTags(r.Header.Values("If-None-Match")); ok {
		for _, candidate := range tags {
			if candidate == "*" || strings.TrimPrefix(candidate, "W/") == tag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
		}
	}
	writeJSON(w, http.StatusOK, identity)
}

func writePublication(w http.ResponseWriter, status int, metadata storage.Metadata) {
	if metadata.RevisionID != "" {
		w.Header().Set("ETag", revisionETag(metadata.RevisionID))
	}
	writeJSON(w, status, metadata)
}

func revisionETag(revisionID string) string {
	return `"` + revisionID + `"`
}

func publicationPrecondition(w http.ResponseWriter, r *http.Request) ([]string, bool) {
	headers := r.Header.Values("If-Match")
	if len(headers) == 0 {
		return nil, true
	}
	tags, ok := parseEntityTags(headers)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_precondition", "If-Match must contain entity tags or *")
		return nil, false
	}
	expected := make([]string, 0, len(tags))
	for _, tag := range tags {
		if tag == "*" {
			return []string{"*"}, true
		}
		if tag[0] == '"' && storage.ValidRevisionID(tag[1:len(tag)-1]) {
			expected = append(expected, tag[1:len(tag)-1])
		}
	}
	return expected, true
}

// Entity tags can contain commas inside the quotes. Preserve weak tags for GET
// revalidation so PUT can distinguish them from strong preconditions.
func parseEntityTags(values []string) ([]string, bool) {
	remaining := strings.Trim(strings.Join(values, ","), " \t")
	if remaining == "*" {
		return []string{"*"}, true
	}
	var tags []string
	for remaining != "" {
		quoted := strings.TrimPrefix(remaining, "W/")
		if !strings.HasPrefix(quoted, `"`) {
			return nil, false
		}
		before, after, found := strings.Cut(quoted[1:], `"`)
		if !found {
			return nil, false
		}
		for i := 0; i < len(before); i++ {
			if before[i] <= ' ' || before[i] == 0x7f {
				return nil, false
			}
		}
		tags = append(tags, remaining[:len(remaining)-len(after)])
		after = strings.Trim(after, " \t")
		if after == "" {
			return tags, true
		}
		if after[0] != ',' {
			return nil, false
		}
		remaining = strings.Trim(after[1:], " \t")
	}
	return nil, false
}

type publicationUncertaintyResponse struct {
	Code        string `json:"code"`
	Message     string `json:"message"`
	OperationID string `json:"operation_id"`
}

func publicationUncertainty(err *storage.UncertainPublicationError) publicationUncertaintyResponse {
	return publicationUncertaintyResponse{
		Code:        "publication_uncertain",
		Message:     "Publication could not be confirmed. Verify the proposed revision before retrying.",
		OperationID: err.OperationID,
	}
}
