package httpapi

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"aidrop/internal/config"
	"aidrop/internal/mdview"
	"aidrop/internal/storage"
	"aidrop/internal/zipsite"
)

const maxHTMLBody = 5 << 20

type server struct {
	bearerToken    string
	allowedOrigins []string
	repository     *storage.Repository
	mermaidGzip    []byte
	plantUMLGzip   map[string][]byte
}

// NewHandler builds the public and management routes for the service.
func NewHandler(cfg config.Config, repository *storage.Repository) http.Handler {
	s := &server{
		bearerToken:    cfg.BearerToken,
		allowedOrigins: cfg.AllowedOrigins,
		repository:     repository,
		mermaidGzip:    gzipAsset(mdview.MermaidJavaScript()),
		plantUMLGzip:   make(map[string][]byte),
	}
	for _, name := range []string{"plantuml.js", "viz-global.js", "themes.js", "emoji.js", "openiconic.js"} {
		if asset, ok := mdview.PlantUMLAsset(name); ok {
			s.plantUMLGzip[name] = gzipAsset(asset)
		}
	}
	management := http.NewServeMux()
	management.HandleFunc("/projects", s.projects)
	management.HandleFunc("/projects/{project}/artifacts", s.projectArtifacts)
	management.HandleFunc("/projects/{project}", s.project)
	management.HandleFunc("/projects/{project}/artifacts/{artifact}/source", s.source)
	management.HandleFunc("/projects/{project}/artifacts/{artifact}/files/{path...}", s.siteFile)
	management.HandleFunc("/projects/{project}/artifacts/{artifact}", s.manageArtifact)
	management.HandleFunc("/", s.managementNotFound)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.health)
	mux.Handle("/api/v1", s.managementCORS(s.authenticate(http.HandlerFunc(s.managementNotFound))))
	mux.Handle("/api/v1/", s.managementCORS(s.authenticate(http.StripPrefix("/api/v1", management))))
	mux.Handle("/mcp", s.mcpCORS(s.authenticate(newMCPHTTPHandler(s))))
	mux.HandleFunc("GET /assets/mermaid.tiny.min.js", s.mermaidJavaScript)
	mux.HandleFunc("GET /assets/markdown-selection.mjs", s.markdownSelectionJavaScript)
	mux.HandleFunc("GET /assets/review-shell.js", s.reviewShellAsset)
	mux.HandleFunc("GET /assets/plantuml-frame.html", s.plantUMLRenderer)
	mux.HandleFunc("GET /assets/plantuml/{version}/{asset}", s.plantUMLAsset)
	mux.HandleFunc("GET /_aidrop/meta/{project}/{artifact}", s.latestIdentity)
	const revision = "/_aidrop/revisions/{project}/{artifact}/{revision}"
	mux.HandleFunc("GET "+revision+"/preview/{$}", s.revisionPreview)
	mux.HandleFunc("GET "+revision+"/source", s.revisionSource)
	mux.HandleFunc("GET "+revision+"/files/{path...}", s.revisionFile)
	mux.HandleFunc("GET "+revision+"/content/{path...}", s.revisionContent)
	mux.HandleFunc("GET "+revision+"/review/{version}", s.revisionReview)
	// Keep relative links inside the preview's internal path so ../ returns to site content.
	mux.HandleFunc("/_aidrop/content/{project}/{artifact}/", s.publicArtifactContent)
	mux.HandleFunc("/p/{project}/", s.publicProject)
	mux.HandleFunc("/p/{project}/{artifact}/", s.publicArtifact)
	mux.HandleFunc("/", s.home)
	s.registerFeedbackRoutes(mux)
	return mux
}

func (s *server) health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *server) mermaidJavaScript(w http.ResponseWriter, r *http.Request) {
	script := mdview.MermaidJavaScript()
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	writeJavaScriptAsset(w, r, script, s.mermaidGzip)
}

func (s *server) markdownSelectionJavaScript(w http.ResponseWriter, r *http.Request) {
	script := mdview.SelectionJavaScript()
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Length", strconv.Itoa(len(script)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(script)
	}
}

func (s *server) plantUMLRenderer(w http.ResponseWriter, r *http.Request) {
	page := mdview.PlantUMLRendererPage()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(page)))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", mdview.PlantUMLRendererCSP())
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(page)
}

func (s *server) plantUMLAsset(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("version") != mdview.PlantUMLAssetVersion {
		s.notFound(w, r)
		return
	}
	asset, ok := mdview.PlantUMLAsset(r.PathValue("asset"))
	if !ok {
		s.notFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	writeJavaScriptAsset(w, r, asset, s.plantUMLGzip[r.PathValue("asset")])
}

func writeJavaScriptAsset(w http.ResponseWriter, r *http.Request, identity, compressed []byte) {
	body := identity
	if acceptsGzip(r.Header.Get("Accept-Encoding")) && len(compressed) > 0 {
		body = compressed
		w.Header().Set("Content-Encoding", "gzip")
	}
	w.Header().Set("Vary", "Accept-Encoding")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(body)
}

func acceptsGzip(header string) bool {
	var gzipQuality, wildcardQuality float64
	var hasGzip, hasWildcard bool
	for _, value := range strings.Split(header, ",") {
		parts := strings.Split(value, ";")
		encoding := strings.ToLower(strings.TrimSpace(parts[0]))
		if encoding == "" {
			continue
		}
		quality := 1.0
		for _, parameter := range parts[1:] {
			keyValue := strings.SplitN(parameter, "=", 2)
			if len(keyValue) != 2 || !strings.EqualFold(strings.TrimSpace(keyValue[0]), "q") {
				continue
			}
			parsed, err := strconv.ParseFloat(strings.TrimSpace(keyValue[1]), 64)
			if err != nil || parsed < 0 || parsed > 1 {
				quality = 0
			} else {
				quality = parsed
			}
		}
		switch encoding {
		case "gzip":
			gzipQuality, hasGzip = quality, true
		case "*":
			wildcardQuality, hasWildcard = quality, true
		}
	}
	if hasGzip {
		return gzipQuality > 0
	}
	return hasWildcard && wildcardQuality > 0
}

func gzipAsset(identity []byte) []byte {
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	if _, err := writer.Write(identity); err != nil {
		return nil
	}
	if err := writer.Close(); err != nil {
		return nil
	}
	return compressed.Bytes()
}

func (s *server) notFound(w http.ResponseWriter, _ *http.Request) {
	writeError(w, http.StatusNotFound, "not_found", "route not found")
}

func (s *server) managementNotFound(w http.ResponseWriter, _ *http.Request) {
	writeError(w, http.StatusNotFound, "not_found", "management route not found")
}

func (s *server) projects(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w, "GET")
		return
	}
	projects, err := s.repository.ListProjects()
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, projects)
}

func (s *server) projectArtifacts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w, "GET")
		return
	}
	artifacts, err := s.repository.ListArtifacts(r.PathValue("project"))
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, artifacts)
}

func (s *server) project(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		methodNotAllowed(w, "DELETE")
		return
	}
	project := r.PathValue("project")
	if err := storage.ValidateSlug(project); err != nil {
		writeStorageError(w, err)
		return
	}
	query := r.URL.Query()
	confirmations, exists := query["confirm"]
	if !exists || len(confirmations) == 0 || confirmations[0] == "" {
		writeStorageError(w, storage.ErrConfirmationRequired)
		return
	}
	if len(query) != 1 || len(confirmations) != 1 {
		writeStorageError(w, storage.ErrConfirmationMismatch)
		return
	}
	if err := s.repository.DeleteProject(project, confirmations[0]); err != nil {
		writeStorageError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !hasValidBearerToken(r.Header.Get("Authorization"), s.bearerToken) {
			writeError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid bearer token")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *server) manageArtifact(w http.ResponseWriter, r *http.Request) {
	project := r.PathValue("project")
	artifact := r.PathValue("artifact")
	if r.Method == http.MethodPost || r.Method == http.MethodPut {
		if err := storage.ValidateSlug(project); err != nil {
			writeStorageError(w, err)
			return
		}
		if err := storage.ValidateSlug(artifact); err != nil {
			writeStorageError(w, err)
			return
		}
	}

	switch r.Method {
	case http.MethodPost:
		s.createArtifact(w, r, project, artifact)
	case http.MethodPut:
		s.replaceArtifact(w, r, project, artifact)
	case http.MethodGet:
		metadata, err := s.repository.GetMetadata(project, artifact)
		if err != nil {
			writeStorageError(w, err)
			return
		}
		writePublication(w, http.StatusOK, metadata)
	case http.MethodDelete:
		if err := s.repository.DeleteArtifact(project, artifact); err != nil {
			writeStorageError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		methodNotAllowed(w, "GET, POST, PUT, DELETE")
	}
}

func (s *server) createArtifact(w http.ResponseWriter, r *http.Request, project, artifact string) {
	if len(r.Header.Values("If-Match")) != 0 {
		writeError(w, http.StatusBadRequest, "invalid_precondition", "If-Match is supported on PUT")
		return
	}
	input, ok := readArtifactBody(w, r, project, artifact)
	if !ok {
		return
	}
	metadata, err := s.repository.Create(input)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writePublication(w, http.StatusCreated, metadata)
}

func (s *server) replaceArtifact(w http.ResponseWriter, r *http.Request, project, artifact string) {
	expected, ok := publicationPrecondition(w, r)
	if !ok {
		return
	}
	input, ok := readArtifactBody(w, r, project, artifact)
	if !ok {
		return
	}
	metadata, err := s.repository.ReplaceIfMatch(input, expected)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writePublication(w, http.StatusOK, metadata)
}

func (s *server) source(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		methodNotAllowed(w, "GET, HEAD")
		return
	}
	metadata, source, err := s.repository.Get(r.PathValue("project"), r.PathValue("artifact"))
	if err != nil {
		writeStorageError(w, err)
		return
	}
	setRevisionHeaders(w, metadata, "source")
	serveSource(w, source, r.Method == http.MethodHead)
}

func serveSource(w http.ResponseWriter, source []byte, head bool) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", "attachment")
	w.Header().Set("Content-Security-Policy", "sandbox")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Length", strconv.Itoa(len(source)))
	w.WriteHeader(http.StatusOK)
	if head {
		return
	}
	_, _ = w.Write(source)
}

func (s *server) siteFile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		methodNotAllowed(w, "GET, HEAD")
		return
	}
	sitePath := r.PathValue("path")
	contents, err := s.repository.GetSiteFile(r.PathValue("project"), r.PathValue("artifact"), sitePath)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	serveSiteFile(w, sitePath, contents, r.Method == http.MethodHead)
}

func (s *server) publicArtifact(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		methodNotAllowed(w, "GET, HEAD")
		return
	}
	project := r.PathValue("project")
	artifact := r.PathValue("artifact")
	if err := storage.ValidateSlug(project); err != nil {
		writeStorageError(w, err)
		return
	}
	if err := storage.ValidateSlug(artifact); err != nil {
		writeStorageError(w, err)
		return
	}
	basePath := "/p/" + project + "/" + artifact + "/"
	if !strings.HasPrefix(r.URL.Path, basePath) {
		s.notFound(w, r)
		return
	}
	if r.URL.Path == basePath {
		revision, body, err := s.repository.GetLatestRevisionPublicRoot(project, artifact)
		if err != nil {
			writeStorageError(w, err)
			return
		}
		if r.URL.Query().Get("_aidrop_content") == "1" && revision.Format != storage.FormatMarkdown {
			servePublicSiteFile(w, artifactEntryPoint(revision.Metadata), body, r.Method == http.MethodHead)
		} else {
			s.servePreview(w, r, revision.Metadata, body)
		}
		return
	}
	sitePath := strings.TrimPrefix(r.URL.Path, basePath)
	if strings.HasSuffix(sitePath, "/") {
		sitePath = strings.TrimSuffix(sitePath, "/") + "/index.html"
	}
	contents, err := s.repository.GetSiteFile(project, artifact, sitePath)
	if err != nil {
		if errors.Is(err, storage.ErrInvalidSitePath) {
			s.notFound(w, r)
			return
		}
		writeStorageError(w, err)
		return
	}
	servePublicSiteFile(w, sitePath, contents, r.Method == http.MethodHead)
}

func (s *server) publicArtifactContent(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		methodNotAllowed(w, "GET, HEAD")
		return
	}
	project := r.PathValue("project")
	artifact := r.PathValue("artifact")
	if err := storage.ValidateSlug(project); err != nil {
		writeStorageError(w, err)
		return
	}
	if err := storage.ValidateSlug(artifact); err != nil {
		writeStorageError(w, err)
		return
	}
	basePath := publicArtifactContentPath(project, artifact)
	if !strings.HasPrefix(r.URL.Path, basePath) {
		s.notFound(w, r)
		return
	}
	sitePath := strings.TrimPrefix(r.URL.Path, basePath)
	if strings.HasSuffix(sitePath, "/") {
		sitePath = strings.TrimSuffix(sitePath, "/") + "/index.html"
	}
	metadata, contents, err := s.repository.GetEmbeddedContent(project, artifact, sitePath)
	if err != nil {
		if errors.Is(err, storage.ErrInvalidSitePath) || errors.Is(err, storage.ErrNoEmbeddedContent) {
			s.notFound(w, r)
			return
		}
		writeStorageError(w, err)
		return
	}
	if sitePath == "" {
		sitePath = artifactEntryPoint(metadata)
	}
	servePublicSiteFile(w, sitePath, contents, r.Method == http.MethodHead)
}

func publicArtifactContentPath(project, artifact string) string {
	return "/_aidrop/content/" + project + "/" + artifact + "/"
}

func readArtifactBody(w http.ResponseWriter, r *http.Request, project, artifact string) (storage.NewArtifact, bool) {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be text/html, text/markdown, or application/zip")
		return storage.NewArtifact{}, false
	}
	var format storage.Format
	var limit int64
	var label string
	switch mediaType {
	case string(storage.FormatHTML):
		format, limit, label = storage.FormatHTML, maxHTMLBody, "HTML"
	case string(storage.FormatMarkdown):
		format, limit, label = storage.FormatMarkdown, maxHTMLBody, "Markdown"
	case string(storage.FormatZIP):
		format, limit, label = storage.FormatZIP, zipsite.MaxCompressedSize, "ZIP"
	default:
		writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be text/html, text/markdown, or application/zip")
		return storage.NewArtifact{}, false
	}
	source, ok := readBoundedBody(w, r, limit, label)
	if !ok {
		return storage.NewArtifact{}, false
	}
	input := storage.NewArtifact{Project: project, Artifact: artifact, Format: format, Source: source}
	if format == storage.FormatMarkdown && !utf8.Valid(source) {
		writeError(w, http.StatusBadRequest, "invalid_markdown", "Markdown body must be valid UTF-8")
		return storage.NewArtifact{}, false
	}
	if format == storage.FormatZIP {
		site, err := zipsite.Extract(source)
		if errors.Is(err, zipsite.ErrLimitExceeded) {
			writeError(w, http.StatusRequestEntityTooLarge, "archive_limit_exceeded", "ZIP archive exceeds extraction safety limits")
			return storage.NewArtifact{}, false
		}
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_archive", "ZIP archive is invalid or does not contain a safe website")
			return storage.NewArtifact{}, false
		}
		input.EntryPoint = site.EntryPoint
		input.SiteFiles = site.Files
	}
	return input, true
}

func readBoundedBody(w http.ResponseWriter, r *http.Request, limit int64, label string) ([]byte, bool) {
	if r.ContentLength > limit {
		writePayloadTooLarge(w, label)
		return nil, false
	}
	source, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		var maxBytesError *http.MaxBytesError
		if errors.As(err, &maxBytesError) {
			writePayloadTooLarge(w, label)
		} else {
			writeError(w, http.StatusBadRequest, "invalid_body", "could not read request body")
		}
		return nil, false
	}
	if len(source) == 0 {
		writeError(w, http.StatusBadRequest, "empty_payload", "artifact body must not be empty")
		return nil, false
	}
	return source, true
}

func writePayloadTooLarge(w http.ResponseWriter, label string) {
	limit := "5 MiB"
	if label == "ZIP" {
		limit = "25 MiB"
	}
	writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", label+" body exceeds "+limit)
}

func serveSiteFile(w http.ResponseWriter, sitePath string, contents []byte, head bool) {
	w.Header().Set("Cache-Control", "no-store")
	serveSiteFileWithPolicy(w, sitePath, contents, head, false, false)
}

func servePublicSiteFile(w http.ResponseWriter, sitePath string, contents []byte, head bool) {
	servePreviewFile(w, sitePath, contents, head, false)
}

func servePreviewFile(w http.ResponseWriter, sitePath string, contents []byte, head, pinned bool) {
	setPublicArtifactHeaders(w)
	w.Header().Set("Access-Control-Allow-Origin", "*")
	allowTopNavigation := false
	if isHTMLPath(sitePath) {
		contents = injectPublicArtifactNavigation(contents)
		allowTopNavigation = true
	}
	serveSiteFileWithPolicy(w, sitePath, contents, head, allowTopNavigation, pinned)
}

// Pinned review frames keep the trusted shell in the top-level browsing
// context. Same-origin artifact links and text selections cross only as
// pending, untrusted suggestions.
func serveRevisionPreviewFile(w http.ResponseWriter, sitePath string, contents []byte, head bool) {
	setPublicArtifactHeaders(w)
	w.Header().Set("Access-Control-Allow-Origin", "*")
	if isHTMLPath(sitePath) {
		contents = injectRevisionReviewBridge(contents)
	}
	serveSiteFileWithPolicy(w, sitePath, contents, head, false, true)
}

// Keep MIME handling and document isolation shared by public, embedded, and
// extracted files; revision routes should use this policy as well.
func serveSiteFileWithPolicy(w http.ResponseWriter, sitePath string, contents []byte, head, allowTopNavigation, pinned bool) {
	contentType := contentTypeForSitePath(sitePath)
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if policy := sandboxPolicyForContentType(contentType, allowTopNavigation); policy != "" {
		if pinned && isHTMLPath(sitePath) {
			policy += "; base-uri 'none'"
		}
		w.Header().Set("Content-Security-Policy", policy)
	}
	if contentType == "application/octet-stream" {
		w.Header().Set("Content-Disposition", "attachment")
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(contents)))
	w.WriteHeader(http.StatusOK)
	if !head {
		_, _ = w.Write(contents)
	}
}

func sandboxPolicyForContentType(contentType string, allowTopNavigation bool) string {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return ""
	}
	switch mediaType {
	case "text/html":
		policy := "sandbox allow-scripts"
		if allowTopNavigation {
			policy += " allow-top-navigation-by-user-activation"
		}
		return policy
	case "image/svg+xml", "application/xhtml+xml", "text/xml", "application/xml":
		return "sandbox"
	default:
		if strings.HasSuffix(mediaType, "+xml") {
			return "sandbox"
		}
	}
	return ""
}

// Keep links to frame-protected public artifact pages usable from sandboxed previews.
const publicArtifactNavigationBridge = `<script data-aidrop-artifact-navigation>
document.addEventListener("click", function (event) {
  if (!event.isTrusted || event.defaultPrevented || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
  const target = event.target instanceof Element ? event.target.closest("a[href]") : null;
  if (!target || target.hasAttribute("download")) return;
  const browsingTarget = target.getAttribute("target");
  if (browsingTarget && browsingTarget.toLowerCase() !== "_self") return;
  try {
    const current = new URL(document.location.href);
    const destination = new URL(target.href, current);
    if (destination.origin !== current.origin || !destination.pathname.startsWith("/p/")) return;
    event.preventDefault();
    window.top.location.href = destination.href;
  } catch (_) {}
});
</script>`

const revisionReviewBridge = `<script data-aidrop-review-bridge>
(() => {
"use strict";
let reviewGesture = "";
let reviewTimer;
let lastReviewQuote = "";
let reviewInterrupted = false;
let reviewCompletionPending = false;
function reviewSelection() {
  reviewCompletionPending = false;
  const selection = window.getSelection();
  const quote = selection && selection.rangeCount === 1 ? selection.toString() : "";
  lastReviewQuote = quote;
  if (!quote.trim()) {
    window.parent.postMessage({type:"aidrop-review-selection-unavailable", reason:"empty_selection"}, "*");
    return;
  }
  if (new TextEncoder().encode(quote).length > 1500) {
    window.parent.postMessage({type:"aidrop-review-selection-unavailable", reason:"selection_too_large"}, "*");
    return;
  }
  window.parent.postMessage({type:"aidrop-review-selection", terminal:true, anchor:{type:"live_hint", live_hint:{quote:quote}}}, "*");
}
function beginReviewSelection(kind) {
  clearTimeout(reviewTimer);
  reviewCompletionPending = false;
  reviewInterrupted = false;
  reviewGesture = kind;
  window.parent.postMessage({type:"aidrop-review-selection-begin"}, "*");
}
function beginPointerSelection(event, kind) {
  if (event.target instanceof Element && event.target.closest("a,button,input,select,textarea,summary")) return;
  beginReviewSelection(kind);
}
function completeReviewSelection(kind) {
  if (reviewGesture !== kind) return;
  reviewGesture = "";
  clearTimeout(reviewTimer);
  reviewCompletionPending = true;
  reviewTimer = setTimeout(reviewSelection, 0);
}
document.addEventListener("mousedown", function (event) { beginPointerSelection(event, "mouse"); }, true);
document.addEventListener("touchstart", function (event) { beginPointerSelection(event, "touch"); }, {capture:true, passive:true});
document.addEventListener("mouseup", function () { completeReviewSelection("mouse"); }, true);
document.addEventListener("touchend", function () { completeReviewSelection("touch"); }, true);
document.addEventListener("touchcancel", function () {
  if (reviewGesture) {
    reviewGesture = "";
    reviewInterrupted = true;
    clearTimeout(reviewTimer);
    window.parent.postMessage({type:"aidrop-review-selection-unavailable", reason:"interrupted_selection"}, "*");
  }
}, true);
document.addEventListener("keydown", function (event) {
  const rangeKey = ["ArrowLeft", "ArrowRight", "ArrowUp", "ArrowDown", "Home", "End", "PageUp", "PageDown"].includes(event.key);
  if ((event.shiftKey && rangeKey) || ((event.ctrlKey || event.metaKey) && event.key.toLowerCase() === "a")) beginReviewSelection("keyboard");
}, true);
document.addEventListener("keyup", function () { completeReviewSelection("keyboard"); }, true);
window.addEventListener("blur", function () {
  if (reviewGesture) {
    reviewGesture = "";
    reviewInterrupted = true;
    clearTimeout(reviewTimer);
    window.parent.postMessage({type:"aidrop-review-selection-unavailable", reason:"interrupted_selection"}, "*");
  }
});
document.addEventListener("selectionchange", function () {
  if (reviewGesture || reviewInterrupted || reviewCompletionPending) return;
  clearTimeout(reviewTimer);
  const selection = window.getSelection();
  const quote = selection && selection.rangeCount === 1 ? selection.toString() : "";
  if (quote === lastReviewQuote) return;
  window.parent.postMessage({type:"aidrop-review-selection-begin"}, "*");
  reviewTimer = setTimeout(reviewSelection, 80);
});
})();
// Navigation remains independent of selection capture and its terminal outcome.
(() => {
"use strict";
document.addEventListener("click", function (event) {
  if (!event.isTrusted || event.defaultPrevented || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
  const target = event.target instanceof Element ? event.target.closest("a[href]") : null;
  if (!target || target.hasAttribute("download")) return;
  const browsingTarget = target.getAttribute("target");
  if (browsingTarget && browsingTarget.toLowerCase() !== "_self") return;
  try {
    const current = new URL(document.location.href);
    const destination = new URL(target.href, current);
    if (destination.origin !== current.origin || !destination.pathname.startsWith("/p/")) return;
    event.preventDefault();
    window.parent.postMessage({type:"aidrop-review-navigation", href:destination.href}, "*");
  } catch (_) {}
});
})();
</script>`

func injectPublicArtifactNavigation(contents []byte) []byte {
	bridge := []byte(publicArtifactNavigationBridge)
	result := make([]byte, 0, len(contents)+len(bridge))
	result = append(result, contents...)
	result = append(result, bridge...)
	return result
}

func injectRevisionReviewBridge(contents []byte) []byte {
	bridge := []byte(revisionReviewBridge)
	result := make([]byte, 0, len(contents)+len(bridge))
	result = append(result, contents...)
	result = append(result, bridge...)
	return result
}

func setPublicArtifactHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	w.Header().Set("Referrer-Policy", "no-referrer")
}

func contentTypeForSitePath(sitePath string) string {
	extension := strings.ToLower(filepath.Ext(sitePath))
	switch extension {
	case ".html", ".htm":
		return "text/html; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".js", ".mjs":
		return "text/javascript; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	case ".xht", ".xhtml":
		return "application/xhtml+xml"
	case ".xml":
		return "application/xml"
	case ".json", ".map":
		return "application/json; charset=utf-8"
	case ".wasm":
		return "application/wasm"
	case ".woff":
		return "font/woff"
	case ".woff2":
		return "font/woff2"
	case ".ttf":
		return "font/ttf"
	case ".otf":
		return "font/otf"
	}
	if contentType := mime.TypeByExtension(extension); contentType != "" {
		return contentType
	}
	return "application/octet-stream"
}

func isHTMLPath(sitePath string) bool {
	mediaType, _, err := mime.ParseMediaType(contentTypeForSitePath(sitePath))
	return err == nil && mediaType == "text/html"
}

func writeStorageError(w http.ResponseWriter, err error) {
	var deletion *storage.UncertainDeletionError
	var publication *storage.UncertainPublicationError
	switch {
	case errors.As(err, &publication):
		writeJSON(w, http.StatusInternalServerError, publicationUncertainty(publication))
	case errors.As(err, &deletion):
		writeJSON(w, http.StatusInternalServerError, deletionUncertainty(deletion))
	case errors.Is(err, storage.ErrInvalidSlug):
		writeError(w, http.StatusBadRequest, "invalid_slug", "project and artifact slugs must be lowercase kebab-case")
	case errors.Is(err, storage.ErrInvalidFormat):
		writeError(w, http.StatusBadRequest, "invalid_format", "artifact format is not supported")
	case errors.Is(err, storage.ErrInvalidSitePath):
		writeError(w, http.StatusBadRequest, "invalid_site_path", "site file path is invalid")
	case errors.Is(err, storage.ErrConfirmationRequired):
		writeError(w, http.StatusBadRequest, "confirmation_required", "confirm must exactly match the project slug")
	case errors.Is(err, storage.ErrConfirmationMismatch):
		writeError(w, http.StatusBadRequest, "confirmation_mismatch", "confirm must exactly match the project slug")
	case errors.Is(err, storage.ErrConflict):
		writeError(w, http.StatusConflict, "conflict", "artifact already exists")
	case errors.Is(err, storage.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "artifact not found")
	case errors.Is(err, storage.ErrRevisionPrecondition):
		writeError(w, http.StatusPreconditionFailed, "revision_precondition_failed", "latest revision does not match the publication precondition")
	case errors.Is(err, storage.ErrRevisionStorageUnavailable):
		writeError(w, http.StatusNotImplemented, "revision_storage_unavailable", "revision storage is unavailable")
	default:
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
	}
}

type deletionUncertaintyResponse struct {
	Code        string `json:"code"`
	Message     string `json:"message"`
	OperationID string `json:"operation_id"`
	ArtifactID  string `json:"artifact_id,omitempty"`
}

func deletionUncertainty(err *storage.UncertainDeletionError) deletionUncertaintyResponse {
	return deletionUncertaintyResponse{
		Code:        "deletion_uncertain",
		Message:     "Deletion could not be confirmed. Verify the target before retrying.",
		OperationID: err.OperationID,
		ArtifactID:  err.ArtifactID,
	}
}

func methodNotAllowed(w http.ResponseWriter, allowed string) {
	w.Header().Set("Allow", allowed)
	writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
}

func hasValidBearerToken(header, expected string) bool {
	parts := strings.Fields(header)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return false
	}
	providedHash := sha256.Sum256([]byte(parts[1]))
	expectedHash := sha256.Sum256([]byte(expected))
	return subtle.ConstantTimeCompare(providedHash[:], expectedHash[:]) == 1
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}{Code: code, Message: message})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
