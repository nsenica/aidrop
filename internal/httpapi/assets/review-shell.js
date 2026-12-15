(() => {
  "use strict";

  const shell = document.getElementById("review-shell");
  if (!shell) return;

  const frame = document.getElementById("artifact-frame");
  const panel = document.getElementById("comments-panel");
  const workspace = panel.parentElement;
  const toggle = document.getElementById("comments-toggle");
  const status = document.getElementById("panel-status");
  const feedbackStatus = document.getElementById("feedback-status");
  const suggestion = document.getElementById("selection-suggestion");
  const suggestionLabel = document.getElementById("selection-label");
  const suggestionQuote = document.getElementById("selection-quote");
  const suggestionDetails = document.getElementById("selection-details");
  const confirmSelection = document.getElementById("confirm-selection");
  const threadList = document.getElementById("thread-list");
  const threadDetail = document.getElementById("thread-detail");
  const commentList = document.getElementById("comment-list");
  const moreThreads = document.getElementById("more-threads");
  const moreComments = document.getElementById("more-comments");
  const revisionComment = document.getElementById("revision-comment");
  const replyButton = document.getElementById("reply-thread");
  const draftSection = document.getElementById("draft-section");
  const draftBody = document.getElementById("comment-body");
  const draftBodyError = document.getElementById("comment-body-error");
  const draftOrigin = document.getElementById("draft-origin");
  const sendButton = document.getElementById("send-comment");
  const retryStatus = document.getElementById("retry-status");
  const draftListSection = document.getElementById("draft-list-section");
  const draftList = document.getElementById("draft-list");
  const navigationSuggestion = document.getElementById("navigation-suggestion");
  const navigationLabel = document.getElementById("navigation-label");
  const sourceDetails = document.getElementById("stored-source");
  const sourceFile = document.getElementById("source-file");
  const projectionText = document.getElementById("projection-text");
  const projectionMeta = document.getElementById("projection-meta");
  const quoteEntry = document.getElementById("quote-entry");
  const quoteInput = document.getElementById("quote-input");
  const quoteError = document.getElementById("quote-error");

  const state = {
    context: readContext(shell),
    drafts: [],
    activeDraftId: "",
    pendingSelection: {status: "idle"},
    pendingNavigation: "",
    projection: null,
    projectionDisplayBlocks: [],
    selectedThread: null,
    projectionFilesLoaded: false,
    projectionAfter: null,
    projectionGeneration: 0,
    feedbackGeneration: 0,
    commentGeneration: 0,
    threadCursor: null,
    commentCursor: null,
    threadRequest: null,
    commentRequest: null,
    projectionGesture: null,
    quoteInputs: new Map(),
    markdownSelectionToken: shell.dataset.format === "text/markdown" ? shell.dataset.selectionToken : "",
    markdownSelectionPort: null,
    markdownConfirmation: null,
  };

  history.replaceState({reviewShell: true, context: {...state.context}}, "", location.href);

  function readContext(element) {
    return {
      project: element.dataset.project || "",
      artifact: element.dataset.artifact || "",
      artifactId: element.dataset.artifactId || "",
      revisionId: element.dataset.revisionId || "",
      sourceSha256: element.dataset.sourceSha256 || "",
      format: element.dataset.format || "",
      contentURL: element.dataset.contentUrl || "",
      revisionURL: element.dataset.revisionUrl || "",
    };
  }

  function contextFromHistory(value) {
    if (!value || value.reviewShell !== true || !value.context || typeof value.context !== "object") return null;
    const context = value.context;
    const next = {
      project: typeof context.project === "string" ? context.project : "",
      artifact: typeof context.artifact === "string" ? context.artifact : "",
      artifactId: typeof context.artifactId === "string" ? context.artifactId : "",
      revisionId: typeof context.revisionId === "string" ? context.revisionId : "",
      sourceSha256: typeof context.sourceSha256 === "string" ? context.sourceSha256 : "",
      format: typeof context.format === "string" ? context.format : "",
      contentURL: typeof context.contentURL === "string" ? context.contentURL : "",
      revisionURL: typeof context.revisionURL === "string" ? context.revisionURL : "",
    };
    return next.project && next.artifact && next.artifactId && next.revisionId && next.contentURL && next.revisionURL ? next : null;
  }

  function operationId() {
    const bytes = new Uint8Array(16);
    crypto.getRandomValues(bytes);
    return [...bytes].map(value => value.toString(16).padStart(2, "0")).join("");
  }

  function randomParticipantId() {
    try { return operationId(); } catch (_) { return ""; }
  }

  function readProfile() {
    const fallback = {authorName: "", authorKind: "unknown", authorId: randomParticipantId()};
    try {
      const saved = JSON.parse(localStorage.getItem("aidrop.review.profile.v1") || "null");
      if (!saved || typeof saved !== "object") return fallback;
      return {
        authorName: typeof saved.authorName === "string" && saved.authorName.length <= 128 ? saved.authorName : "",
        authorKind: ["human", "agent", "unknown"].includes(saved.authorKind) ? saved.authorKind : "unknown",
        authorId: typeof saved.authorId === "string" && /^[A-Za-z0-9._:-]{1,128}$/.test(saved.authorId) ? saved.authorId : fallback.authorId,
      };
    } catch (_) {
      return fallback;
    }
  }

  let profile = readProfile();
  const authorName = document.getElementById("author-name");
  const authorKind = document.getElementById("author-kind");
  const authorId = document.getElementById("author-id");
  authorName.value = profile.authorName;
  authorKind.value = profile.authorKind;
  authorId.value = profile.authorId || "Not available";

  function saveProfile() {
    profile = {authorName: authorName.value, authorKind: authorKind.value, authorId: authorId.value === "Not available" ? "" : authorId.value};
    try { localStorage.setItem("aidrop.review.profile.v1", JSON.stringify(profile)); } catch (_) {}
  }

  authorName.addEventListener("change", saveProfile);
  authorKind.addEventListener("change", saveProfile);

  function setStatus(message) {
    if (status.textContent !== message) status.textContent = message;
  }

  function apiBase(context = state.context) {
    return `/_aidrop/review/projects/${encodeURIComponent(context.project)}/artifacts/${encodeURIComponent(context.artifact)}`;
  }

  function restBase(context = state.context) {
    return `/api/v1/review/projects/${encodeURIComponent(context.project)}/artifacts/${encodeURIComponent(context.artifact)}`;
  }

  async function readJSON(url, options = {}) {
    const response = await fetch(url, {credentials: "omit", cache: "no-store", ...options});
    let payload = null;
    try { payload = await response.json(); } catch (_) {}
    if (!response.ok) {
      const error = new Error(payload && payload.message ? payload.message : `Request failed (${response.status})`);
      error.code = payload && payload.code ? payload.code : "http_error";
      error.status = response.status;
      throw error;
    }
    return payload;
  }

  function openPanel() {
    panel.hidden = false;
    workspace.classList.add("panel-open");
    toggle.setAttribute("aria-expanded", "true");
    document.getElementById("close-panel").focus();
    refreshFeedback();
    if (sourceDetails && state.context.format !== "text/markdown") loadProjectionFiles();
  }

  function closePanel() {
    panel.hidden = true;
    workspace.classList.remove("panel-open");
    toggle.setAttribute("aria-expanded", "false");
    toggle.focus();
  }

  toggle.addEventListener("click", () => panel.hidden ? openPanel() : closePanel());
  document.getElementById("close-panel").addEventListener("click", closePanel);
  document.addEventListener("keydown", event => {
    if (event.key === "Escape" && !panel.hidden) closePanel();
  });

  function threadLabel(thread) {
    const anchor = thread.context && thread.context.anchor ? thread.context.anchor : {type: "revision_only"};
    if (anchor.type === "stored_projection") return `Stored source · ${anchor.stored_projection.file_path || "standalone HTML"}`;
    if (anchor.type === "live_hint") return "Unverified quote";
    if (anchor.type === "markdown_source") return "Markdown source selection";
    if (anchor.type === "markdown_rendered") return "Rendered Markdown selection";
    return "Revision comment";
  }

  function formatRevision(context) {
    return `${context.project}/${context.artifact} · ${context.revisionId}`;
  }

  function sameRevision(left, right) {
    return left && right && left.artifactId === right.artifactId && left.revisionId === right.revisionId;
  }

  const utf8Bytes = value => new TextEncoder().encode(value).length;
  const quoteKey = context => `${context.artifactId}:${context.revisionId}`;

  function quoteProblem(value) {
    if (!value.trim()) return "Enter a quote before reviewing it.";
    if (utf8Bytes(value) > 1500) return "The quote exceeds 1,500 UTF-8 bytes. Shorten it before confirming.";
    if (utf8Bytes(JSON.stringify({type: "live_hint", live_hint: {quote: value}})) > 2048) return "The serialized context exceeds 2,048 bytes. Shorten the quote.";
    return "";
  }

  function showQuoteForContext() {
    quoteEntry.hidden = state.context.format === "text/markdown" || !state.context.revisionId;
    quoteInput.value = state.quoteInputs.get(quoteKey(state.context)) || "";
    quoteError.textContent = quoteInput.value ? quoteProblem(quoteInput.value) : "";
  }

  quoteInput.addEventListener("input", () => {
    state.quoteInputs.set(quoteKey(state.context), quoteInput.value);
    quoteError.textContent = quoteInput.value ? quoteProblem(quoteInput.value) : "";
    if (state.pendingSelection.anchor?.type === "live_hint") setPendingSelection({status: "idle"});
    const draft = state.drafts.find(item => item.id === state.activeDraftId);
    if (draft?.anchor?.type === "live_hint" && sameRevision(draft.context, state.context) &&
        draft.anchor.live_hint.quote !== quoteInput.value) {
      draft.needsReconfirmation = true;
      renderDraft();
    }
  });

  document.getElementById("review-quote").addEventListener("click", () => {
    const reason = quoteProblem(quoteInput.value);
    quoteError.textContent = reason;
    if (reason) { quoteInput.focus(); return; }
    showSuggestion({type: "live_hint", live_hint: {quote: quoteInput.value}}, "Unverified quote", "Text supplied in Comments. It does not verify the active page or authorship. Confirm this full quote and pinned destination before writing and sending feedback.");
    confirmSelection.focus();
  });

  async function refreshFeedback(context = state.context, keepThreads = false) {
    if (panel.hidden) return;
    const generation = ++state.feedbackGeneration;
    state.threadRequest = null;
    moreThreads.setAttribute("aria-disabled", "true");
    const selected = {...context};
    state.threadCursor = null;
    if (!keepThreads) {
      threadList.replaceChildren();
      moreThreads.hidden = true;
      document.getElementById("revision-summary").textContent = `Comments and drafts stay on ${formatRevision(selected)}.`;
      setStatus("Loading comments…");
    }
    try {
      const summary = await readJSON(`${restBase(selected)}/summary?revision_id=${encodeURIComponent(selected.revisionId)}`);
      if (generation !== state.feedbackGeneration || !sameRevision(selected, state.context)) return;
      document.getElementById("revision-summary").textContent = `${summary.thread_count} threads · ${summary.comment_count} comments on ${formatRevision(state.context)}.`;
      await loadThreadsPage(selected, generation);
    } catch (error) {
      if (generation !== state.feedbackGeneration || !sameRevision(selected, state.context)) return;
      moreThreads.removeAttribute("aria-disabled");
      setStatus(`Comments could not be loaded: ${error.message}`);
    }
  }

  async function loadThreadsPage(selected, generation) {
    if (state.threadRequest || generation !== state.feedbackGeneration || !sameRevision(selected, state.context)) return;
    const cursor = state.threadCursor;
    const request = {generation, cursor};
    state.threadRequest = request;
    moreThreads.setAttribute("aria-disabled", "true");
    try {
      const url = `${restBase(selected)}/threads?revision_id=${encodeURIComponent(selected.revisionId)}&limit=50${cursor ? `&cursor=${encodeURIComponent(cursor)}` : ""}`;
      const page = await readJSON(url);
      if (state.threadRequest !== request || generation !== state.feedbackGeneration || !sameRevision(selected, state.context)) return;
      for (const item of page.threads || []) updateThreadButton(item);
      state.threadCursor = page.next_cursor || null;
      moreThreads.hidden = !state.threadCursor;
      setStatus(threadList.children.length ? "Comments are shown as plain text." : "No comments on this revision yet.");
    } catch (error) {
      if (state.threadRequest !== request || generation !== state.feedbackGeneration || !sameRevision(selected, state.context)) return;
      if (cursor && error.code === "stale_cursor") {
        setStatus("Comments changed. Reloading this revision from the first page.");
        refreshFeedback(selected);
      } else {
        setStatus(`Comments could not be loaded: ${error.message}`);
      }
    } finally {
      if (state.threadRequest === request) {
        state.threadRequest = null;
        moreThreads.removeAttribute("aria-disabled");
      }
    }
  }

  moreThreads.addEventListener("click", () => {
    if (state.threadCursor) loadThreadsPage({...state.context}, state.feedbackGeneration);
  });

  function updateThreadButton(item) {
    const thread = item.thread;
    let button = threadList.querySelector(`[data-thread-id="${CSS.escape(thread.thread_id)}"]`);
    if (!button) {
      button = document.createElement("button");
      button.type = "button";
      button.className = "thread-button";
      button.dataset.threadId = thread.thread_id;
      button.append(document.createElement("span"), document.createElement("small"));
      threadList.append(button);
    }
    button.firstElementChild.textContent = threadLabel(thread);
    button.lastElementChild.textContent = `${thread.state} · ${item.comment_count} comments`;
    button.onclick = () => openThread(thread);
  }

  async function openThread(thread, keepSentReplies = false) {
    state.selectedThread = thread;
    const selected = {...state.context};
    const generation = ++state.commentGeneration;
    state.commentRequest = null;
    moreComments.disabled = false;
    document.getElementById("thread-title").textContent = `${threadLabel(thread)} · ${thread.state}`;
    const anchor = thread.context?.anchor;
    const quote = anchor?.live_hint?.quote ?? anchor?.stored_projection?.quote ?? anchor?.markdown_source?.quote ?? anchor?.markdown_rendered?.quote ?? "";
    const contextText = document.getElementById("thread-context");
    contextText.hidden = !quote;
    contextText.textContent = quote;
    document.getElementById("thread-provenance").textContent = `${threadLabel(thread)} · ${thread.revision_id || state.context.revisionId} · ${anchor?.type === "stored_projection" ? "Validated retained source; active page unverified" : anchor?.type === "live_hint" ? "Unverified quote; active page unverified" : "Pinned revision"}`;
    threadDetail.hidden = false;
    if (keepSentReplies) {
      for (const item of commentList.querySelectorAll(":scope > :not([data-just-sent])")) item.remove();
    } else {
      commentList.replaceChildren();
    }
    state.commentCursor = null;
    moreComments.hidden = true;
    await loadCommentsPage(thread, selected, generation);
  }

  async function loadCommentsPage(thread, selected, generation) {
    if (state.commentRequest || generation !== state.commentGeneration || !sameRevision(selected, state.context) || state.selectedThread?.thread_id !== thread.thread_id) return;
    const cursor = state.commentCursor;
    const request = {generation, cursor, threadId: thread.thread_id};
    state.commentRequest = request;
    moreComments.disabled = true;
    try {
      const url = `${restBase(selected)}/threads/${encodeURIComponent(thread.thread_id)}/comments?revision_id=${encodeURIComponent(thread.revision_id)}&limit=50${cursor ? `&cursor=${encodeURIComponent(cursor)}` : ""}`;
      const page = await readJSON(url);
      if (state.commentRequest !== request || generation !== state.commentGeneration || !sameRevision(selected, state.context) || state.selectedThread?.thread_id !== thread.thread_id) return;
      commentList.querySelector(".comments-load-error")?.remove();
      for (const item of page.comments || []) addComment(item);
      state.commentCursor = page.next_cursor || null;
      moreComments.hidden = !state.commentCursor;
    } catch (error) {
      if (state.commentRequest !== request || generation !== state.commentGeneration || !sameRevision(selected, state.context) || state.selectedThread?.thread_id !== thread.thread_id) return;
      if (cursor && error.code === "stale_cursor") {
        openThread(thread, true);
        return;
      }
      const message = document.createElement("p");
      message.className = "comments-load-error";
      message.textContent = `Comments could not be loaded: ${error.message}`;
      commentList.append(message);
    } finally {
      if (state.commentRequest === request) {
        state.commentRequest = null;
        moreComments.disabled = false;
      }
    }
  }

  moreComments.addEventListener("click", () => {
    if (state.selectedThread && state.commentCursor && !moreComments.disabled) {
      loadCommentsPage(state.selectedThread, {...state.context}, state.commentGeneration);
    }
  });

  function addComment(item, justSent = false) {
    const existing = commentList.querySelector(`[data-comment-id="${CSS.escape(item.comment_id)}"]`);
    if (existing) {
      if (!justSent) delete existing.dataset.justSent;
      return;
    }
    const card = document.createElement("article");
    card.className = "comment-card";
    card.dataset.commentId = item.comment_id;
    card.dataset.sequence = item.sequence;
    if (justSent) card.dataset.justSent = "";
    const header = document.createElement("header");
    const name = document.createElement("span");
    name.textContent = `${item.author_name || "Anonymous"} · ${item.author_kind || "unknown"}`;
    const channel = document.createElement("span");
    channel.textContent = item.submission_channel || "";
    const body = document.createElement("p");
    body.textContent = item.body || "";
    header.append(name, channel);
    card.append(header, body);
    const next = Array.from(commentList.children).find(child => Number(child.dataset.sequence) > item.sequence);
    commentList.insertBefore(card, next || null);
  }

  function captureAuthor() {
    saveProfile();
    return {author_id: profile.authorId, author_name: profile.authorName, author_kind: profile.authorKind};
  }

  function startDraft(anchor, mode = "create", thread = null, capturedContext = null) {
    let id;
    try { id = operationId(); } catch (_) {
      setStatus("This browser cannot create a secure operation ID, so sending is unavailable.");
      return;
    }
    const context = capturedContext ? {...capturedContext} : thread ? {
      project: state.context.project, artifact: state.context.artifact,
      artifactId: thread.artifact_id || state.context.artifactId, revisionId: thread.revision_id,
      sourceSha256: state.context.sourceSha256, format: state.context.format,
      contentURL: state.context.contentURL, revisionURL: state.context.revisionURL,
    } : {...state.context};
    const draft = {
      id,
      operationId: id,
      mode,
      threadId: thread ? thread.thread_id : "",
      context,
      anchor: anchor || {type: "revision_only"},
      author: captureAuthor(),
      body: "",
      notice: "",
      pendingIntent: null,
      inFlight: false,
    };
    state.drafts.push(draft);
    state.activeDraftId = draft.id;
    threadDetail.hidden = mode !== "reply";
    renderDrafts();
    renderDraft();
    draftBody.focus();
  }

  function renderDrafts() {
    draftListSection.hidden = !state.drafts.length;
    const previous = new Map(Array.from(draftList.children, button => [button.dataset.draftId, button]));
    for (const draft of state.drafts) {
      let button = previous.get(draft.id);
      if (!button) {
        button = document.createElement("button");
        button.type = "button";
        button.className = "draft-button";
        button.dataset.draftId = draft.id;
        const label = document.createElement("span");
        label.textContent = `${draft.mode === "reply" ? "Reply" : "Comment"} · ${formatRevision(draft.context)}`;
        button.append(label, document.createElement("small"));
        button.addEventListener("click", () => {
          state.activeDraftId = draft.id;
          renderDrafts();
          renderDraft();
          draftBody.focus();
        });
        draftList.append(button);
      }
      button.lastElementChild.textContent = draft.pendingIntent ? "Send can be retried with its saved operation ID" : "Draft is held in this page";
      button.setAttribute("aria-current", draft.id === state.activeDraftId ? "true" : "false");
      previous.delete(draft.id);
    }
    for (const button of previous.values()) button.remove();
  }

  function showDraftBodyLimit(body) {
    const tooLong = utf8Bytes(body) > 4096;
    const message = tooLong ? "The comment exceeds 4,096 UTF-8 bytes. Shorten it before sending." : "";
    if (draftBodyError.textContent !== message) draftBodyError.textContent = message;
    if (tooLong) draftBody.setAttribute("aria-invalid", "true");
    else draftBody.removeAttribute("aria-invalid");
    return tooLong;
  }

  function renderDraft() {
    const draft = state.drafts.find(item => item.id === state.activeDraftId);
    draftSection.hidden = !draft;
    if (!draft) return;
    if (draftBody.value !== draft.body) draftBody.value = draft.body;
    showDraftBodyLimit(draft.body);
    const quote = draft.anchor?.live_hint?.quote ?? draft.anchor?.stored_projection?.quote ?? draft.anchor?.markdown_source?.quote ?? draft.anchor?.markdown_rendered?.quote;
    draftOrigin.textContent = `${draft.mode === "reply" ? `Reply to ${draft.threadId.slice(0, 12)}` : threadLabel({context:{anchor:draft.anchor}})}${quote ? ` · “${quote}”` : ""} · ${formatRevision(draft.context)} · as ${draft.author.author_name || "Anonymous"} (${draft.author.author_kind || "unknown"})`;
    sendButton.disabled = draft.needsReconfirmation && !draft.pendingIntent;
    if (draft.inFlight) sendButton.setAttribute("aria-disabled", "true");
    else sendButton.removeAttribute("aria-disabled");
    sendButton.textContent = draft.pendingIntent ? "Retry saved send" : "Send";
    if (draft.pendingIntent && draft.body !== draft.pendingIntent.body) {
      retryStatus.textContent = `${draft.notice || "The saved send may have reached the service."} The newer edit will remain after retry.`;
    } else {
      retryStatus.textContent = draft.pendingIntent ? (draft.notice || "The saved send is retained with the same operation ID.") : draft.needsReconfirmation ? "The quote changed. Review and confirm it again before sending." : draft.notice;
    }
  }

  draftBody.addEventListener("input", () => {
    const draft = state.drafts.find(item => item.id === state.activeDraftId);
    if (!draft) return;
    draft.body = draftBody.value;
    showDraftBodyLimit(draft.body);
    draft.notice = "";
    renderDrafts();
    if (draft.pendingIntent && draft.body !== draft.pendingIntent.body) {
      retryStatus.textContent = "The edited text is still in this draft. Retry the saved send first; the edit will remain afterward.";
    }
  });

  revisionComment.addEventListener("click", () => startDraft({type: "revision_only"}));
  document.getElementById("close-draft").addEventListener("click", () => {
    state.activeDraftId = "";
    renderDraft();
    renderDrafts();
    revisionComment.focus();
  });
  replyButton.addEventListener("click", () => {
    if (state.selectedThread) startDraft({type: "revision_only"}, "reply", state.selectedThread);
  });

  function normalizeChildAnchor(candidate) {
    if (!candidate || typeof candidate !== "object") return null;
    const origin = {artifact_id: state.context.artifactId, revision_id: state.context.revisionId, source_sha256: state.context.sourceSha256};
    if (state.context.format === "text/markdown" && candidate.type === "markdown_source" && candidate.markdown_source) {
      const selection = candidate.markdown_source;
      if (selection.version !== "markdown-source-v1" || !Number.isSafeInteger(selection.start_byte) || !Number.isSafeInteger(selection.end_byte) ||
          selection.start_byte < 0 || selection.end_byte <= selection.start_byte || typeof selection.quote !== "string" ||
          new TextEncoder().encode(selection.quote).length > 1500) return null;
      return {type: "markdown_source", markdown_source: {...selection, origin}};
    }
    if (state.context.format === "text/markdown" && candidate.type === "markdown_rendered" && candidate.markdown_rendered) {
      const selection = candidate.markdown_rendered;
      if (selection.version !== "markdown-rendered-v1" || !Number.isSafeInteger(selection.block) || !Number.isSafeInteger(selection.start_utf16) ||
          !Number.isSafeInteger(selection.end_utf16) || selection.block < 1 || selection.start_utf16 < 0 || selection.end_utf16 <= selection.start_utf16 ||
          typeof selection.quote !== "string" || new TextEncoder().encode(selection.quote).length > 1500) return null;
      return {type: "markdown_rendered", markdown_rendered: {...selection, origin}};
    }
    return null;
  }

  function setPendingSelection(next) {
    state.pendingSelection = next;
    state.markdownConfirmation = null;
    suggestion.hidden = next.status === "idle" || next.quiet === true;
    confirmSelection.hidden = next.status !== "available";
    if (next.status === "idle") return;
    suggestionLabel.textContent = next.status === "available" ? next.label : "Selection unavailable";
    suggestionQuote.textContent = next.status === "available" ? next.quote : "";
    suggestionDetails.textContent = `${next.details} Selected context: ${formatRevision(next.context)}.`;
  }

  function showSuggestion(anchor, label, details = "") {
    const quote = anchor.live_hint ? anchor.live_hint.quote : anchor.markdown_source ? anchor.markdown_source.quote : anchor.markdown_rendered ? anchor.markdown_rendered.quote :
      anchor.stored_projection ? anchor.stored_projection.quote : "";
    setPendingSelection({status: "available", anchor, context: {...state.context}, label, quote, details});
  }

  function showSelectionUnavailable(reason, status = "unavailable", quiet = false) {
    setPendingSelection({status, context: {...state.context}, details: reason, quiet});
  }

  function hasPendingStoredProjection() {
    return state.pendingSelection.status === "available" && state.pendingSelection.anchor.type === "stored_projection";
  }

  function hasTrustedStoredSelection() {
    return hasPendingStoredProjection() || !!state.projectionGesture;
  }

  confirmSelection.addEventListener("click", () => {
    const pending = state.pendingSelection;
    if (pending.status !== "available") return;
    if (pending.anchor.type === "markdown_source" || pending.anchor.type === "markdown_rendered") {
      const port = state.markdownSelectionPort;
      if (!port || state.markdownConfirmation) return;
      // The departing document stops answering before the shell sees its pagehide message.
      const id = operationId();
      state.markdownConfirmation = {id, pending};
      port.postMessage({type: "confirm", id});
      return;
    }
    confirmPendingSelection(pending);
  });

  function confirmPendingSelection(pending) {
    if (state.pendingSelection !== pending || state.projectionGesture || !sameRevision(pending.context, state.context)) return;
    if (pending.anchor.type === "live_hint" && (quoteInput.value !== pending.anchor.live_hint.quote || quoteProblem(quoteInput.value))) return;
    if (hasPendingStoredProjection()) {
      const source = pending.anchor.stored_projection;
      if (!state.projection || source.file_path !== state.projection.file_path || source.file_sha256 !== state.projection.file_sha256) {
        showSelectionUnavailable("The stored source changed. Select text again or comment on the revision.");
        return;
      }
    }
    setPendingSelection({status: "idle"});
    if (pending.anchor.type === "live_hint") {
      const draft = state.drafts.find(item => item.id === state.activeDraftId);
      if (draft?.needsReconfirmation && !draft.pendingIntent && !draft.inFlight && sameRevision(draft.context, pending.context)) {
        draft.anchor = pending.anchor;
        draft.needsReconfirmation = false;
        draft.operationId = operationId();
        renderDraft();
        draftBody.focus();
        return;
      }
    }
    startDraft(pending.anchor, "create", null, pending.context);
  }
  document.getElementById("dismiss-selection").addEventListener("click", () => {
    setPendingSelection({status: "idle"});
  });

  function messageAnchor(anchor) {
    if (anchor && anchor.type === "markdown_source" && anchor.markdown_source) {
      return normalizeChildAnchor({type: "markdown_source", markdown_source: anchor.markdown_source});
    }
    if (anchor && anchor.type === "markdown_rendered" && anchor.markdown_rendered) {
      return normalizeChildAnchor({type: "markdown_rendered", markdown_rendered: anchor.markdown_rendered});
    }
    return null;
  }

  function retireMarkdownSelection() {
    if (!state.markdownSelectionPort) return;
    state.markdownSelectionPort.close();
    state.markdownSelectionPort = null;
    setPendingSelection({status: "idle"});
  }

  function receiveMarkdownSelection(port, message) {
    if (port !== state.markdownSelectionPort || !message || typeof message !== "object") return;
    if (message.type === "departed") {
      retireMarkdownSelection();
      return;
    }
    if (message.type === "confirmed") {
      const confirmation = state.markdownConfirmation;
      if (confirmation && confirmation.id === message.id) confirmPendingSelection(confirmation.pending);
      return;
    }
    if (message.type === "aidrop-review-selection-begin") {
      if (!hasTrustedStoredSelection()) showSelectionUnavailable("Selection in progress. Complete it to review the new context, or comment on the revision.", "selecting");
      return;
    }
    if (message.type === "aidrop-review-selection-unavailable" &&
        typeof message.reason === "string" && /^[a-z_]{1,40}$/.test(message.reason) && message.reason !== "selection_too_large") {
      if (!hasTrustedStoredSelection()) showSelectionUnavailable(`The Markdown selection is unavailable (${message.reason}). Choose original source or comment on the revision.`);
      return;
    }
    if (message.type === "aidrop-review-selection-unavailable" && message.reason === "selection_too_large") {
      if (hasTrustedStoredSelection()) return;
      showSelectionUnavailable("This Markdown selection exceeds the supported 1,500-byte limit. Select a shorter range, open the original source for a rendered selection, or comment on this revision.");
      return;
    }
    if (message.type === "aidrop-review-selection") {
      const anchor = messageAnchor(message.anchor);
      if (hasTrustedStoredSelection()) return;
      if (!anchor) {
        const quote = message.anchor?.markdown_source?.quote ?? message.anchor?.markdown_rendered?.quote;
        if (message.terminal === true &&
            typeof quote === "string" && new TextEncoder().encode(quote).length > 1500) {
          showSelectionUnavailable("This Markdown selection exceeds the supported 1,500-byte limit. Select a shorter range, open the original source for a rendered selection, or comment on this revision.");
        }
        return;
      }
      const label = anchor.type === "markdown_source" ? "Original Markdown source (server checks exact bytes)" :
        "Rendered Markdown selection (server checks the mapping)";
      showSuggestion(anchor, label, "This is a pending suggestion. The shell's selected revision remains authoritative.");
    }
  }

  window.addEventListener("message", event => {
    if (event.source !== frame.contentWindow || !event.data || typeof event.data !== "object") return;
    if (event.data.type === "aidrop-review-selection-ready" && state.context.format === "text/markdown" &&
        state.markdownSelectionToken && event.data.selectionToken === state.markdownSelectionToken && event.ports.length === 1) {
      retireMarkdownSelection();
      const [port] = event.ports;
      state.markdownSelectionPort = port;
      port.onmessage = ({data}) => receiveMarkdownSelection(port, data);
      return;
    }
    if (event.data.type === "aidrop-review-navigation" && typeof event.data.href === "string" && event.data.href.length <= 2048) {
      let destination;
      try { destination = new URL(event.data.href, location.href); } catch (_) { return; }
      if (destination.origin !== location.origin || !/^\/p\/[a-z0-9-]+\/[a-z0-9-]+\/$/.test(destination.pathname)) return;
      state.pendingNavigation = destination.pathname;
      navigationLabel.textContent = `${destination.pathname} was suggested by the preview. Open it from this trusted shell to change the displayed artifact.`;
      navigationSuggestion.hidden = false;
    }
  });

  async function fetchContext(pathname) {
    const response = await fetch(pathname, {credentials: "omit", cache: "no-store", redirect: "error"});
    if (!response.ok) throw new Error(`The linked artifact returned ${response.status}.`);
    const html = await response.text();
    const documentValue = new DOMParser().parseFromString(html, "text/html");
    const element = documentValue.getElementById("review-shell");
    if (!element) throw new Error("This link does not open a supported artifact preview.");
    const next = readContext(element);
    if (!next.project || !next.artifact || !next.artifactId || !next.revisionId || !next.contentURL || !next.revisionURL) {
      throw new Error("The linked preview did not provide a complete pinned revision.");
    }
    return next;
  }

  async function navigateToSuggestion(push) {
    const pathname = state.pendingNavigation;
    if (!pathname) return;
    document.getElementById("open-linked-artifact").disabled = true;
    try {
      const next = await fetchContext(pathname);
      if (push) history.pushState({reviewShell: true, context: {...next}}, "", pathname);
      applyContext(next);
      state.pendingNavigation = "";
      navigationSuggestion.hidden = true;
      setStatus(`Showing ${formatRevision(state.context)}. Existing drafts retain their original revision.`);
      refreshFeedback();
    } catch (error) {
      setStatus(error.message);
    } finally {
      document.getElementById("open-linked-artifact").disabled = false;
    }
  }

  function applyContext(next) {
    state.markdownSelectionToken = "";
    retireMarkdownSelection();
    state.context = next;
    setPendingSelection({status: "idle"});
    showQuoteForContext();
    state.projectionGesture = null;
    state.pendingNavigation = "";
    navigationSuggestion.hidden = true;
    state.projectionGeneration += 1;
    shell.dataset.project = next.project;
    shell.dataset.artifact = next.artifact;
    shell.dataset.artifactId = next.artifactId;
    shell.dataset.revisionId = next.revisionId;
    shell.dataset.sourceSha256 = next.sourceSha256;
    shell.dataset.format = next.format;
    shell.dataset.contentUrl = next.contentURL;
    shell.dataset.revisionUrl = next.revisionURL;
    frame.title = `${next.artifact} published content`;
    frame.dataset.contentUrl = next.contentURL;
    const contentURL = new URL(next.contentURL, location.href);
    if (next.format === "text/markdown") {
      state.markdownSelectionToken = operationId();
      contentURL.hash = `aidrop-review-selection-${state.markdownSelectionToken}`;
    }
    shell.dataset.selectionToken = state.markdownSelectionToken;
    frame.contentWindow.location.replace(contentURL.href);
    document.title = `${next.artifact} · ${next.project} · AI Drop`;
    const projectLink = document.getElementById("project-link");
    if (projectLink) {
      projectLink.href = `/p/${encodeURIComponent(next.project)}/`;
      projectLink.textContent = next.project;
    }
    const currentLabel = document.querySelector('.breadcrumbs [aria-current="page"]');
    if (currentLabel) currentLabel.textContent = next.artifact;
    const revisionLink = document.getElementById("revision-link");
    if (revisionLink) revisionLink.href = next.revisionURL;
    if (sourceDetails) {
      sourceDetails.hidden = next.format === "text/markdown";
      state.projection = null;
      state.projectionDisplayBlocks = [];
      state.projectionFilesLoaded = false;
      state.projectionAfter = null;
      sourceFile.replaceChildren();
      projectionText.replaceChildren();
      projectionMeta.textContent = "";
    }
    state.selectedThread = null;
    state.commentGeneration += 1;
    state.feedbackGeneration += 1;
    state.commentRequest = null;
    state.threadRequest = null;
    moreComments.disabled = false;
    moreThreads.removeAttribute("aria-disabled");
    threadDetail.hidden = true;
    if (sourceDetails && !panel.hidden && next.format !== "text/markdown") loadProjectionFiles();
  }

  document.getElementById("open-linked-artifact").addEventListener("click", () => navigateToSuggestion(true));
  document.getElementById("dismiss-navigation").addEventListener("click", () => {
    state.pendingNavigation = "";
    navigationSuggestion.hidden = true;
  });
  window.addEventListener("popstate", event => {
    const next = contextFromHistory(event.state);
    if (!next) {
      if (/^\/p\/[a-z0-9-]+\/[a-z0-9-]+\/$/.test(location.pathname)) {
        setStatus("The saved revision context for this history entry is unavailable. Reopen the artifact to select its current revision.");
      }
      return;
    }
    applyContext(next);
    setStatus(`Showing ${formatRevision(state.context)}. Existing drafts retain their original revision.`);
    refreshFeedback();
  });

  async function loadProjectionFiles() {
    if (!sourceDetails || state.projectionFilesLoaded) return;
    state.projectionFilesLoaded = true;
    const selected = {...state.context};
    const generation = ++state.projectionGeneration;
    const base = selected.revisionURL.replace(/\/preview\/$/, "");
    const after = state.projectionAfter;
    if (!after) sourceFile.replaceChildren();
    try {
      const url = new URL(`${base}/review/stored-projection-v1`, location.origin);
      if (after) url.searchParams.set("after", after);
      const page = await readJSON(url.pathname + url.search);
      if (generation !== state.projectionGeneration || !sameRevision(selected, state.context)) return;
      for (const file of page.files || []) {
        const option = document.createElement("option");
        option.value = file.file_path;
        option.textContent = `${file.file_path || "Standalone HTML"} · ${file.size} bytes`;
        sourceFile.append(option);
      }
      state.projectionAfter = page.after || null;
      document.getElementById("load-more-files").hidden = !state.projectionAfter;
      if (!sourceFile.options.length) {
        const option = document.createElement("option");
        option.value = "";
        option.textContent = "No supported HTML source files";
        sourceFile.append(option);
      }
      if ((page.files || []).length) await loadProjection();
      else projectionMeta.textContent = "Saved text is unavailable. Paste or type an unverified quote, or comment on this revision.";
    } catch (error) {
      if (generation !== state.projectionGeneration || !sameRevision(selected, state.context)) return;
      state.projectionFilesLoaded = false;
      projectionMeta.textContent = `Stored text is unavailable: ${error.message}. Paste or type an unverified quote, or comment on this revision.`;
    }
  }

  async function loadProjection() {
    if (!sourceDetails || !sourceFile.options.length) return;
    const selected = {...state.context};
    const filePath = sourceFile.value;
    const generation = ++state.projectionGeneration;
    state.projectionGesture = null;
    if (hasPendingStoredProjection()) {
      setPendingSelection({status: "idle"});
    }
    state.projection = null;
    state.projectionDisplayBlocks = [];
    projectionText.replaceChildren();
    projectionMeta.textContent = "Loading bounded stored text…";
    const base = state.context.revisionURL.replace(/\/preview\/$/, "");
    const url = new URL(`${base}/review/stored-projection-v1`, location.origin);
    url.searchParams.set("file_path", filePath);
    try {
      const projection = await readJSON(url.pathname + url.search);
      if (generation !== state.projectionGeneration || !sameRevision(selected, state.context) || sourceFile.value !== filePath) return;
      state.projection = projection;
      let value = "";
      state.projectionDisplayBlocks = projection.blocks.map((block, index) => {
        if (index > 0) value += "\n\n";
        const displayStart = value.length;
        value += block.text;
        return {displayStart, displayEnd: value.length, start: block.start, end: block.end};
      });
      const selectionArea = document.createElement("div");
      selectionArea.id = "projection-selection";
      selectionArea.contentEditable = "true";
      selectionArea.tabIndex = 0;
      selectionArea.setAttribute("role", "textbox");
      selectionArea.setAttribute("aria-readonly", "true");
      selectionArea.setAttribute("aria-multiline", "true");
      selectionArea.spellcheck = false;
      selectionArea.setAttribute("aria-label", `Read-only stored text from ${projection.file_path || "standalone HTML"}`);
      selectionArea.textContent = value;
      selectionArea.addEventListener("beforeinput", event => event.preventDefault());
      for (const eventName of ["paste", "cut", "drop"]) {
        selectionArea.addEventListener(eventName, event => event.preventDefault());
      }
      selectionArea.addEventListener("mousedown", () => beginProjectionSelection(selectionArea));
      selectionArea.addEventListener("mouseup", () => {
        if (!state.projectionGesture) captureProjectionSelection(selectionArea);
      });
      selectionArea.addEventListener("touchstart", () => beginProjectionSelection(selectionArea), {passive: true});
      selectionArea.addEventListener("keydown", event => {
        const rangeKey = ["ArrowLeft", "ArrowRight", "ArrowUp", "ArrowDown", "Home", "End", "PageUp", "PageDown"].includes(event.key);
        if ((event.shiftKey && rangeKey) || ((event.ctrlKey || event.metaKey) && event.key.toLowerCase() === "a")) beginProjectionSelection(selectionArea);
      });
      selectionArea.addEventListener("keyup", () => {
        if (state.projectionGesture?.area === selectionArea) completeProjectionSelection();
        else captureProjectionSelection(selectionArea);
      });
      projectionText.replaceChildren(selectionArea);
      projectionMeta.textContent = `Stored file: ${projection.file_path || "standalone HTML"} · ${formatRevision(selected)} · SHA-256 ${projection.file_sha256} · ${projection.mapping_version} · ${projection.units} · server validates on send.`;
      if (!projection.blocks.length) projectionMeta.textContent += " No supported prose was found; supply a quote or comment on this revision.";
    } catch (error) {
      if (generation !== state.projectionGeneration || !sameRevision(selected, state.context) || sourceFile.value !== filePath) return;
      state.projection = null;
      projectionMeta.textContent = `Stored text is unavailable: ${error.message}. Supply a quote or comment on this revision.`;
    }
  }

  if (sourceDetails) {
    sourceDetails.addEventListener("toggle", () => { if (sourceDetails.open) loadProjectionFiles(); });
    document.getElementById("load-source").addEventListener("click", loadProjection);
    sourceFile.addEventListener("change", loadProjection);
    document.getElementById("load-more-files").addEventListener("click", () => loadProjectionFilesPage());
  }

  async function loadProjectionFilesPage() {
    if (!sourceDetails || !state.projectionAfter) return;
    state.projectionFilesLoaded = false;
    await loadProjectionFiles();
  }

  function rangeOffset(root, container, offset) {
    const range = document.createRange();
    range.selectNodeContents(root);
    range.setEnd(container, offset);
    return range.toString().length;
  }

  function beginProjectionSelection(area) {
    state.projectionGesture = {area, projection: state.projection, context: {...state.context}};
    const quiet = state.pendingSelection.status === "idle";
    showSelectionUnavailable("Selection in progress. Complete it to review the new stored text, or comment on the revision.", "selecting", quiet);
  }

  function completeProjectionSelection() {
    const gesture = state.projectionGesture;
    if (!gesture) return;
    state.projectionGesture = null;
    if (gesture.area !== document.getElementById("projection-selection") || gesture.projection !== state.projection || !sameRevision(gesture.context, state.context)) return;
    captureProjectionSelection(gesture.area, true);
  }

  document.addEventListener("mouseup", completeProjectionSelection);
  document.addEventListener("touchend", completeProjectionSelection);
  document.addEventListener("touchcancel", () => {
    if (state.projectionGesture) {
      state.projectionGesture = null;
      showSelectionUnavailable("The stored-text selection was interrupted. Select again or comment on the revision.");
    }
  });
  window.addEventListener("blur", () => {
    if (state.projectionGesture) {
      state.projectionGesture = null;
      showSelectionUnavailable("The stored-text selection was interrupted. Select again or comment on the revision.");
    }
  });

  function captureProjectionSelection(selectionArea, replacement = false) {
    if (!state.projection || selectionArea !== document.getElementById("projection-selection")) return;
    const selection = window.getSelection();
    if (!selection || selection.rangeCount !== 1) {
      if (replacement) showSelectionUnavailable("The stored-text selection did not complete. Select again or comment on the revision.");
      return;
    }
    const range = selection.getRangeAt(0);
    if (!selectionArea.contains(range.startContainer) || !selectionArea.contains(range.endContainer)) {
      if (replacement) showSelectionUnavailable("The new stored-text selection extends outside the source. Select within one block or comment on the revision.");
      return;
    }
    const displayStart = rangeOffset(selectionArea, range.startContainer, range.startOffset);
    const displayEnd = rangeOffset(selectionArea, range.endContainer, range.endOffset);
    if (displayStart === displayEnd) {
      if (replacement) showSelectionUnavailable("The stored-text selection is empty. Select text or comment on the revision.");
      return;
    }
    const block = state.projectionDisplayBlocks.find(item => displayStart >= item.displayStart && displayEnd <= item.displayEnd);
    if (!block) {
      if (replacement || hasPendingStoredProjection()) showSelectionUnavailable("The new stored-text selection spans unsupported blocks. Select within one block, choose another file, or comment on the revision.");
      projectionMeta.textContent = "This selection spans unsupported stored-text blocks. Select within one block, choose another file, supply a quote, or comment on this revision.";
      return;
    }
    const quote = selection.toString();
    if (!quote.trim() || new TextEncoder().encode(quote).length > 1500) {
      if (replacement || hasPendingStoredProjection()) showSelectionUnavailable("The new stored-text selection is empty or too long. Select a smaller range or comment on the revision.");
      projectionMeta.textContent = "This selection is empty or longer than the supported limit. Choose a smaller selection, supply a quote, or comment on this revision.";
      return;
    }
    const start = block.start + displayStart - block.displayStart;
    const end = block.start + displayEnd - block.displayStart;
    if (start >= end || end > block.end) {
      if (replacement) showSelectionUnavailable("The stored-text range is unavailable. Select text again or comment on the revision.");
      return;
    }
    const file = state.projection;
    const anchor = {type: "stored_projection", stored_projection: {
      file_path: file.file_path, file_sha256: file.file_sha256, mapping_version: file.mapping_version,
      units: file.units, start, end, quote,
    }};
    showSuggestion(anchor, "Trusted stored text selection", `Stored source: ${file.file_path || "standalone HTML"} · SHA-256 ${file.file_sha256}. This does not identify the active live page.`);
  }

  async function sendActiveDraft() {
    const draft = state.drafts.find(item => item.id === state.activeDraftId);
    if (!draft || draft.inFlight) return;
    let newIntent;
    if (draft.needsReconfirmation && !draft.pendingIntent) {
      retryStatus.textContent = "Review and confirm the changed quote before sending.";
      quoteInput.focus();
      return;
    }
    if (!draft.pendingIntent) {
      if (!draft.body.trim()) {
        retryStatus.textContent = "Write a comment before sending.";
        draftBody.focus();
        return;
      }
      if (showDraftBodyLimit(draft.body)) {
        draftBody.focus();
        return;
      }
      newIntent = {
        operationId: draft.operationId,
        body: draft.body,
        author: {...draft.author},
        anchor: structuredClone(draft.anchor),
        context: {...draft.context},
        mode: draft.mode,
        threadId: draft.threadId,
      };
    }
    const intent = structuredClone(draft.pendingIntent || newIntent);
    const payload = {
      artifact_id: intent.context.artifactId,
      revision_id: intent.context.revisionId,
      operation_id: intent.operationId,
      author_id: intent.author.author_id,
      author_name: intent.author.author_name,
      author_kind: intent.author.author_kind,
      body: intent.body,
    };
    let path = `${apiBase(intent.context)}/feedback`;
    if (intent.mode === "reply") path = `${apiBase(intent.context)}/threads/${encodeURIComponent(intent.threadId)}/comments`;
    if (intent.mode === "create") payload.anchor = intent.anchor;
    if (payload.anchor && utf8Bytes(JSON.stringify(payload.anchor)) > 2048) {
      retryStatus.textContent = "The serialized context exceeds 2,048 bytes. Choose shorter context.";
      return;
    }
    const requestBody = JSON.stringify(payload);
    if (utf8Bytes(requestBody) > 8192) {
      retryStatus.textContent = "The complete request exceeds 8,192 bytes. Shorten the comment or context.";
      return;
    }
    if (!draft.pendingIntent) draft.pendingIntent = intent;
    draft.inFlight = true;
    renderDraft();
    retryStatus.textContent = "Sending…";
    let result;
    try {
      result = await readJSON(path, {method: "POST", headers: {"Content-Type": "application/json"}, body: requestBody});
    } catch (error) {
      draft.inFlight = false;
      if (error.status === 429 || error.code === "feedback_overloaded") {
        draft.pendingIntent = intent;
        draft.notice = "Feedback is temporarily busy. Retry the saved request with the same operation ID.";
      } else if (error instanceof TypeError || error.status >= 500 || error.status === 408 || error.code === "feedback_outcome_uncertain" || error.code === "feedback_timeout" || error.code === "network_error") {
        draft.pendingIntent = intent;
        draft.notice = "The result is uncertain. Retry the saved request with the same operation ID.";
      } else {
        draft.pendingIntent = null;
        draft.operationId = operationId();
        draft.notice = `Comment was rejected: ${error.message}`;
      }
      renderDrafts();
      if (state.activeDraftId === draft.id) renderDraft();
      return;
    }

    draft.inFlight = false;
    draft.pendingIntent = null;
    const active = state.activeDraftId === draft.id;
    const completed = draft.body === intent.body && !draft.needsReconfirmation;
    const focused = document.activeElement;
    const returnFocus = completed && !panel.hidden &&
      ((active && draftSection.contains(focused)) || focused?.dataset.draftId === draft.id);
    const currentRevision = sameRevision(intent.context, state.context);
    const isReply = intent.mode === "reply";
    const threadStillOpen = isReply && currentRevision && !threadDetail.hidden &&
      state.selectedThread?.thread_id === intent.threadId;
    if (completed) {
      state.drafts = state.drafts.filter(item => item.id !== draft.id);
      if (active) state.activeDraftId = "";
    } else {
      draft.operationId = operationId();
      draft.notice = "The sent text was saved. Newer edits remain as a separate draft.";
    }
    if (active) renderDraft();
    renderDrafts();
    if (threadStillOpen && result?.comment_id && !result.deleted && typeof result.body === "string") {
      addComment(result, true);
    }
    if (returnFocus) (threadStillOpen ? replyButton : revisionComment).focus();
    if (currentRevision) refreshFeedback(state.context, true);
    const sent = isReply ? "Reply sent" : "Comment sent";
    feedbackStatus.textContent = `${sent} to ${formatRevision(intent.context)}.`;
  }

  sendButton.addEventListener("click", sendActiveDraft);

  function refreshContextHint() {
    const revision = document.getElementById("revision-summary");
    if (revision) revision.textContent = `Comments and drafts stay on ${formatRevision(state.context)}.`;
  }

  refreshContextHint();
  showQuoteForContext();
})();
