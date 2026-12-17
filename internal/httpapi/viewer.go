package httpapi

import (
	"bytes"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"html/template"
	"net/http"
	"strconv"
)

//go:embed assets/review-shell.js
var reviewShellJavaScript []byte

type artifactViewerData struct {
	Project        string
	Artifact       string
	ArtifactID     string
	RevisionID     string
	SourceSHA256   string
	Format         string
	ContentURL     string
	FrameURL       string
	SelectionToken string
	RevisionURL    string
	ZIP            bool
	Legacy         bool
}

var artifactViewerTemplate = template.Must(template.New("artifact-viewer").Parse(`<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>{{.Artifact}} · {{.Project}} · AI Drop</title>
  <style>
    :root { color-scheme: light; font: 14px/1.45 Inter, ui-sans-serif, system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif; color: #172235; background: #f4f6fb; }
    * { box-sizing: border-box; }
    html, body { width: 100%; height: 100%; margin: 0; }
    body { display: flex; flex-direction: column; background: #f4f6fb; }
    #review-shell { display: flex; min-height: 0; flex: 1; flex-direction: column; }
    a { color: inherit; }
    a:focus-visible, button:focus-visible, input:focus-visible, select:focus-visible, textarea:focus-visible, summary:focus-visible { outline: 3px solid #8ba7ff; outline-offset: 3px; border-radius: 5px; }
    button, input, select, textarea { font: inherit; }
    button { min-height: 36px; padding: 7px 11px; border: 1px solid #d5deed; border-radius: 8px; background: #fff; color: #263751; cursor: pointer; }
    button:hover { background: #f1f5ff; border-color: #9eb2e8; }
    button.primary { border-color: #315ac1; background: #315ac1; color: #fff; }
    button.primary:hover { background: #2349a8; }
    button:disabled, button[aria-disabled="true"] { cursor: wait; opacity: .65; }
    .toolbar { z-index: 1; display: flex; min-height: 66px; align-items: center; justify-content: space-between; gap: 12px 20px; padding: 10px 20px; border-bottom: 1px solid #dfe5ef; background: #fff; box-shadow: 0 3px 14px #263c630c; }
    .brand { display: inline-flex; flex: none; align-items: center; gap: 9px; color: #1b2940; font-size: .95rem; font-weight: 760; letter-spacing: -.025em; text-decoration: none; }
    .brand-mark { display: grid; width: 32px; height: 32px; place-items: center; border-radius: 10px; background: linear-gradient(145deg, #3769e8, #2349b4); box-shadow: 0 4px 11px #345bc533; color: #fff; font-size: .84rem; font-weight: 800; }
    .breadcrumbs { display: flex; min-width: 0; align-items: center; justify-content: center; flex-wrap: wrap; gap: 9px; color: #8993a5; font-size: .83rem; }
    .breadcrumbs a { color: #53627b; text-decoration: none; }
    .breadcrumbs a:hover { color: #315ac1; }
    .breadcrumbs [aria-current="page"] { max-width: min(28vw, 280px); overflow: hidden; color: #27364d; font-weight: 700; text-overflow: ellipsis; white-space: nowrap; }
    .toolbar-actions { display: flex; flex: none; align-items: center; gap: 8px; }
    .revision-link { padding: 6px 9px; border: 1px solid #e1e8f5; border-radius: 999px; background: #f7f9fd; color: #53627b; font-size: .75rem; text-decoration: none; }
    .revision-notice { margin: 0; padding: 6px 20px; color: #53627b; font-size: .82rem; }
    .workspace { display: grid; min-height: 0; flex: 1; grid-template-columns: minmax(0, 1fr); gap: 10px; padding: 10px; }
    .workspace.panel-open { grid-template-columns: minmax(0, 1fr) 370px; }
    .preview { display: flex; min-width: 0; min-height: 0; }
    .preview iframe { display: block; width: 100%; min-height: 0; flex: 1; border: 1px solid #dce3ee; border-radius: 12px; background: #fff; box-shadow: 0 5px 20px #263c6310; }
    #comments-panel { display: flex; min-height: 0; flex-direction: column; gap: 12px; overflow: auto; padding: 14px; border: 1px solid #dce3ee; border-radius: 12px; background: #fff; }
    #comments-panel[hidden] { display: none; }
    .panel-heading { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
    .panel-heading h1 { margin: 0; font-size: 1.05rem; }
    .panel-section { padding-top: 10px; border-top: 1px solid #e7ebf2; }
    .panel-section h2 { margin: 0 0 8px; font-size: .9rem; }
    .muted, .status { color: #64728a; font-size: .82rem; overflow-wrap: anywhere; }
    .status { min-height: 1.2em; margin: 0; }
    .thread-list, .comments-list, .draft-list { display: grid; gap: 8px; }
    .thread-button, .draft-button { width: 100%; min-height: 0; text-align: left; overflow-wrap: anywhere; }
    .thread-button small, .draft-button small { display: block; margin-top: 3px; color: #64728a; }
    .comment-card { padding: 9px; border: 1px solid #e4e9f1; border-radius: 8px; background: #fafbfe; }
    .comment-card header { display: flex; justify-content: space-between; gap: 8px; margin-bottom: 4px; color: #5d6b82; font-size: .76rem; }
    .comment-card p { margin: 0; white-space: pre-wrap; overflow-wrap: anywhere; }
    .suggestion { padding: 10px; border: 1px solid #cbd8f2; border-radius: 9px; background: #f7f9ff; }
    .suggestion[hidden] { display: none; }
    .suggestion blockquote { max-height: 8rem; margin: 6px 0; overflow: auto; padding-left: 9px; border-left: 3px solid #8ca3df; white-space: pre-wrap; overflow-wrap: anywhere; }
    #thread-context { max-height: 8rem; margin: 8px 0; overflow: auto; white-space: pre-wrap; overflow-wrap: anywhere; }
    #draft-origin { white-space: pre-wrap; overflow-wrap: anywhere; }
    #quote-entry label { display: grid; gap: 4px; color: #4a5870; font-size: .78rem; font-weight: 650; }
    .form-grid { display: grid; gap: 8px; }
    .form-grid label, .source-controls label { display: grid; gap: 4px; color: #4a5870; font-size: .78rem; font-weight: 650; }
    input, select, textarea { width: 100%; padding: 8px; border: 1px solid #d9e0eb; border-radius: 7px; background: #fff; color: #19263b; }
    textarea { min-height: 7rem; resize: vertical; }
    .form-actions { display: flex; flex-wrap: wrap; gap: 7px; }
    details summary { cursor: pointer; color: #394a66; font-weight: 650; }
    #projection-text { max-height: 18rem; overflow: auto; }
    #projection-selection { min-height: 7rem; max-height: 16rem; overflow: auto; padding: 8px; border: 1px solid #e2e8f0; border-radius: 7px; background: #fafbfd; white-space: pre-wrap; overflow-wrap: anywhere; }
    #projection-selection:focus { outline: 2px solid #617dcc; outline-offset: 2px; }
    #projection-meta { color: #5c6b83; font-size: .73rem; overflow-wrap: anywhere; }
    .revision-controls { background: #fff; padding: 6px clamp(12px, 3vw, 24px); border-bottom: 1px solid #dfe5ef; overflow-wrap: anywhere; }
    .revision-controls p { margin: 4px 0; }
    .revision-controls .form-actions { align-items: center; }
    .revision-controls .form-actions[hidden] { display: none; }
    .revision-controls button { min-height: 32px; padding: 4px 8px; }
    .revision-controls .suggestion { margin-top: 6px; }
    @media (max-width: 900px) {
      .workspace { grid-template-columns: minmax(0, 1fr); grid-template-rows: minmax(22rem, 1fr) auto; }
      .workspace.panel-open { grid-template-columns: minmax(0, 1fr); }
      .preview { min-height: 22rem; }
      #comments-panel { max-height: 46vh; }
    }
    @media (max-width: 600px) {
      .toolbar { min-height: 0; flex-wrap: wrap; padding: 10px 12px; }
      .breadcrumbs { order: 3; width: 100%; justify-content: flex-start; }
      .breadcrumbs [aria-current="page"] { max-width: 45vw; }
      .toolbar-actions { margin-left: auto; }
      .revision-link { display: inline-flex; min-height: 36px; align-items: center; }
      .workspace { gap: 7px; padding: 7px; grid-template-rows: minmax(18rem, 1fr) auto; }
      .preview { min-height: 18rem; }
      #comments-panel { max-height: 55vh; padding: 11px; }
    }
    @media (prefers-reduced-motion: reduce) { *, *::before, *::after { scroll-behavior: auto !important; transition-duration: .01ms !important; } }
  </style>
</head>
<body>
  <main id="review-shell" data-project="{{.Project}}" data-artifact="{{.Artifact}}" data-artifact-id="{{.ArtifactID}}" data-revision-id="{{.RevisionID}}" data-source-sha256="{{.SourceSHA256}}" data-format="{{.Format}}" data-content-url="{{.ContentURL}}" data-revision-url="{{.RevisionURL}}" data-selection-token="{{.SelectionToken}}">
    <header class="toolbar">
      <a class="brand" href="/"><span class="brand-mark" aria-hidden="true">A</span>AI Drop</a>
      <nav class="breadcrumbs" aria-label="Breadcrumb">
        <a href="/">Home</a><span aria-hidden="true">/</span>
        <a id="project-link" href="/p/{{.Project}}/">{{.Project}}</a><span aria-hidden="true">/</span>
        <span id="artifact-label" aria-current="page">{{.Artifact}}</span>
      </nav>
      <div class="toolbar-actions">
        {{if .RevisionURL}}<a id="revision-link" class="revision-link" href="{{.RevisionURL}}" target="_blank" rel="noopener">This revision (new tab)</a>{{end}}
        <button id="comments-toggle" type="button" aria-controls="comments-panel" aria-expanded="false" {{if .Legacy}}disabled title="Comments require retained revisions"{{end}}>Comments</button>
      </div>
    </header>
    {{if .RevisionURL}}<section id="revision-controls" class="revision-controls" aria-label="Revision navigation">
      <div class="form-actions">
        <p id="viewed-revision" class="muted" tabindex="-1">Viewing revision {{.RevisionID}}</p>
        <p id="latest-revision" class="muted">Latest unknown</p>
        <a id="latest-link" class="revision-link" href="/p/{{.Project}}/{{.Artifact}}/" target="_blank" rel="noopener">Stable latest link (new tab)</a>
        <button id="open-latest" type="button" hidden>Open latest revision</button>
        <button id="return-discussion" type="button" hidden>Return to discussion</button>
      </div>
      <div id="revision-update" class="form-actions" hidden>
        <span>A newer revision is available. Switching opens its start page and may reset embedded form state.</span>
        <button id="dismiss-update" type="button">Dismiss update notice</button>
      </div>
      <p id="revision-announcement" class="muted" role="status"></p>
      <section id="revision-switch" class="suggestion" aria-labelledby="revision-switch-title" hidden>
        <strong id="revision-switch-title">Switch revision with work in progress</strong>
        <p id="revision-switch-details" class="muted"></p>
        <div class="form-actions">
          <button id="stay-revision" type="button">Stay here</button>
          <button id="finish-work" type="button">Finish here</button>
          <button id="copy-work" type="button">Copy unsent text</button>
          <button id="keep-work" type="button">Keep work and switch</button>
          <button id="discard-work" type="button">Discard unsent work and switch</button>
        </div>
      </section>
    </section>{{end}}
    <section id="navigation-suggestion" class="suggestion" role="status" aria-live="polite" aria-label="Linked artifact suggestion" hidden>
      <strong>Linked artifact suggestion</strong>
      <p id="navigation-label" class="muted"></p>
      <div class="form-actions"><button id="open-linked-artifact" type="button">Open linked artifact</button><button id="dismiss-navigation" type="button">Dismiss</button></div>
    </section>
    <p id="revision-notice" class="revision-notice" {{if or .Legacy (eq .Format "text/markdown")}}hidden{{end}}><span {{if not .ZIP}}hidden{{end}}>Relative site URLs stay in this revision. </span>root-relative or absolute URLs can leave this revision. HTML base URLs are disabled.</p>
    <div class="workspace">
      <section class="preview" aria-label="Published content">
        <iframe id="artifact-frame" name="artifact-frame" src="{{.FrameURL}}" data-content-url="{{.ContentURL}}" title="{{.Artifact}} published content" sandbox="{{if .Legacy}}allow-scripts allow-top-navigation-by-user-activation{{else}}allow-scripts{{end}}" referrerpolicy="no-referrer"></iframe>
      </section>
      <aside id="comments-panel" aria-label="Comments and review source" hidden>
        <header class="panel-heading"><h1>Review comments</h1><button id="close-panel" type="button">Close</button></header>
        <div>
          <p id="panel-status" class="status" role="status" aria-live="polite"></p>
          <p id="feedback-status" class="status" role="status"></p>
          <button id="sent-discussion" type="button" hidden>Open sent discussion</button>
        </div>
        <section class="panel-section" aria-labelledby="revision-summary-title">
          <h2 id="revision-summary-title">This published revision</h2>
          <p id="revision-summary" class="muted">Comments and drafts stay on the selected revision.</p>
          <button id="revision-comment" type="button">Comment on this revision</button>
        </section>
        <section id="quote-entry" class="panel-section" aria-labelledby="quote-title" {{if or .Legacy (eq .Format "text/markdown")}}hidden{{end}}>
          <h2 id="quote-title">Paste or type a quote</h2>
          <p class="muted">For wording you saw in an interactive page, paste or type it here. This is an unverified quote on the selected revision, not proof of the displayed page. Describe the screen or steps in your comment.</p>
          <label for="quote-input">Unverified quote<textarea id="quote-input" aria-describedby="quote-error" spellcheck="false"></textarea></label>
          <p id="quote-error" class="status" role="status" aria-live="polite"></p>
          <button id="review-quote" type="button">Review quote and destination</button>
        </section>
        <section id="selection-suggestion" class="suggestion" aria-label="Pending selection" hidden>
          <strong id="selection-label"></strong>
          <blockquote id="selection-quote"></blockquote>
          <p id="selection-details" class="muted"></p>
          <div class="form-actions"><button id="confirm-selection" class="primary" type="button">Confirm context</button><button id="dismiss-selection" type="button">Dismiss</button></div>
        </section>
        <section class="panel-section">
          <h2>Participant attribution</h2>
          <p class="muted">This local profile is a declared name and kind. It does not verify identity or grant access.</p>
          <div class="form-grid">
            <label for="author-name">Name for the next draft<input id="author-name" maxlength="128" autocomplete="name" placeholder="Anonymous"></label>
            <label for="author-kind">Kind for the next draft<select id="author-kind"><option value="unknown">Unknown</option><option value="human">Human</option><option value="agent">Agent</option></select></label>
            <label for="author-id">Local participant ID<input id="author-id" readonly aria-describedby="author-id-help"></label>
          </div>
          <p id="author-id-help" class="muted">A local ID groups only contributions that claim it.</p>
        </section>
        <section id="draft-section" class="panel-section" aria-labelledby="draft-title" hidden>
          <h2 id="draft-title">Comment draft</h2>
          <p id="draft-origin" class="muted"></p>
          <p id="public-feedback-notice" class="muted">Feedback is public.</p>
          <label for="comment-body">Comment<textarea id="comment-body" aria-describedby="public-feedback-notice comment-body-error"></textarea></label>
          <p id="comment-body-error" class="muted" role="status"></p>
          <div class="form-actions"><button id="send-comment" class="primary" type="button">Send</button><button id="open-draft-revision" type="button" hidden>Open draft revision</button><button id="close-draft" type="button">Close draft</button></div>
          <p id="retry-status" class="status" role="status" aria-live="polite"></p>
        </section>
        <section id="draft-list-section" class="panel-section" hidden><h2>Saved in this page</h2><div id="draft-list" class="draft-list"></div></section>
        <section id="thread-section" class="panel-section"><h2 id="thread-list-title">Comments on this revision</h2><button id="all-discussions" type="button" aria-pressed="false">Include other revisions</button><div id="thread-list" class="thread-list"></div><button id="more-threads" type="button" hidden>Load more threads</button></section>
        <section id="thread-detail" class="panel-section" hidden><h2 id="thread-title" tabindex="-1" aria-live="polite" aria-atomic="true">Thread</h2><p id="thread-provenance" class="muted"></p><blockquote id="thread-context" class="suggestion" hidden></blockquote><div id="comment-list" class="comments-list"></div><button id="more-comments" type="button" hidden>Load more replies</button><button id="reply-thread" type="button">Reply</button></section>
        <details id="stored-source" class="panel-section" {{if or .Legacy (eq .Format "text/markdown")}}hidden{{end}}>
          <summary>Choose saved text</summary>
          <p class="muted">Service-generated text from the independently chosen file and this pinned revision. It describes stored source, not the live page.</p>
      <div class="source-controls form-grid"><label for="source-file">HTML file<select id="source-file"><option value="">Loading available files…</option></select></label><div class="form-actions"><button id="load-source" type="button">Load stored text</button><button id="load-more-files" type="button" hidden>Load more files</button></div></div>
          <p id="projection-meta"></p>
      <div id="projection-text"></div>
          <p class="muted">Focus the read-only text area and use Shift+Arrow keys, or select with the mouse. Then confirm the candidate. The server validates the stored coordinates when you send.</p>
        </details>
      </aside>
    </div>
  </main>
  <script src="/assets/review-shell.js?v=2" defer></script>
</body>
</html>
`))

func renderArtifactViewer(viewer artifactViewerData) ([]byte, error) {
	viewer.FrameURL = viewer.ContentURL
	if viewer.Format == "text/markdown" {
		var token [16]byte
		if _, err := rand.Read(token[:]); err != nil {
			return nil, err
		}
		viewer.SelectionToken = hex.EncodeToString(token[:])
		viewer.FrameURL += "#aidrop-review-selection-" + viewer.SelectionToken
	}
	var page bytes.Buffer
	if err := artifactViewerTemplate.Execute(&page, viewer); err != nil {
		return nil, err
	}
	return page.Bytes(), nil
}

func writeArtifactViewer(w http.ResponseWriter, page []byte, head bool) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'unsafe-inline'; connect-src 'self'; frame-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Length", strconv.Itoa(len(page)))
	w.WriteHeader(http.StatusOK)
	if !head {
		_, _ = w.Write(page)
	}
}

func (s *server) reviewShellAsset(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Length", strconv.Itoa(len(reviewShellJavaScript)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(reviewShellJavaScript)
	}
}
