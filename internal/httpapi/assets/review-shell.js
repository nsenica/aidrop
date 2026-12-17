(() => {
  "use strict";

  const shell = document.getElementById("review-shell");
  if (!shell) return;

  let frame = document.getElementById("artifact-frame");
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
  const threadTitle = document.getElementById("thread-title");
  const threadContext = document.getElementById("thread-context");
  const threadProvenance = document.getElementById("thread-provenance");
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
  const revisionNotice = document.getElementById("revision-notice");
  const viewedRevision = document.getElementById("viewed-revision");
  const latestRevision = document.getElementById("latest-revision");
  const latestLink = document.getElementById("latest-link");
  const latestButton = document.getElementById("open-latest");
  const updateNotice = document.getElementById("revision-update");
  const dismissUpdate = document.getElementById("dismiss-update");
  const revisionStatus = document.getElementById("revision-announcement");
  const returnDiscussion = document.getElementById("return-discussion");
  const sentDiscussion = document.getElementById("sent-discussion");
  const allDiscussions = document.getElementById("all-discussions");
  const switchPrompt = document.getElementById("revision-switch");
  const stayButton = document.getElementById("stay-revision");
  const keepButton = document.getElementById("keep-work");
  const discardButton = document.getElementById("discard-work");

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
    threadSnapshots: new Map(),
    projectionGesture: null,
    quoteInputs: new Map(),
    parkedSelections: new Map(),
    discussions: new Map(),
    includeOtherRevisions: false,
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

  function showPanel() {
    panel.hidden = false;
    workspace.classList.add("panel-open");
    toggle.setAttribute("aria-expanded", "true");
  }

  function openPanel() {
    showPanel();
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
    if (event.key !== "Escape") return;
    if (pendingSwitch) stayButton.click();
    else if (!panel.hidden) closePanel();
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

  const revisionID = /^[a-f0-9]{32}$/;
  const stablePath = context => `/p/${encodeURIComponent(context.project)}/${encodeURIComponent(context.artifact)}/`;
  const pinnedPath = (context, id) => `/_aidrop/revisions/${encodeURIComponent(context.project)}/${encodeURIComponent(context.artifact)}/${id}/preview/`;
  const unavailableRevision = "This artifact is unavailable. Use the stable latest link to rediscover it.";

  const focusInterval = 15_000;
  const checkTimeout = 5_000;
  const failureDelays = [120_000, 240_000, 480_000, 900_000];
  const dismissedUpdates = new Set();
  const knownRevisions = new Map();
  let metadataSequence = 0;
  let latest;
  let metadataTimer;
  let metadataRequest;
  let revisionAnnouncementKind;

  function dismissKey() {
    return `aidrop.update.${state.context.artifactId}.${latest?.id}`;
  }

  function updateDismissed() {
    const key = dismissKey();
    try { if (sessionStorage.getItem(key)) return true; } catch (_) {}
    return dismissedUpdates.has(key);
  }

  function announceRevision(message, kind = "") {
    revisionAnnouncementKind = kind;
    if (revisionStatus && revisionStatus.textContent !== message) revisionStatus.textContent = message;
  }

  function renderRevision() {
    if (!viewedRevision) return;
    const selected = state.context;
    const viewed = `Viewing revision ${selected.revisionId}`;
    if (viewedRevision.textContent !== viewed) viewedRevision.textContent = viewed;
    latestLink.href = stablePath(selected);
    const available = !!latest?.id && !latest.replaced && !latest.missing;
    const different = available && latest.id !== selected.revisionId;
    const currentObservation = !latest?.failed && (!different || latest.checkedAt >= knownRevisions.get(quoteKey(selected)));
    const focused = document.activeElement;
    latestButton.hidden = !different && focused !== latestButton;
    latestButton.setAttribute("aria-disabled", String(!different));
    const action = currentObservation ? "Open latest revision" : "Open last known revision";
    if (latestButton.textContent !== action) latestButton.textContent = action;
    const label = latest?.replaced ? "This artifact was replaced. Open the stable latest link to discover it." :
      latest?.missing ? "Latest unknown · artifact unavailable" :
      !currentObservation ? (available ? `Latest unknown · last observed ${latest.id}` : "Latest unknown · check failed") :
      available ? `Latest observed ${latest.id}` : "Latest unknown";
    if (latestRevision.textContent !== label) latestRevision.textContent = label;
    const showNotice = different && currentObservation && !updateDismissed();
    updateNotice.hidden = !showNotice && focused !== dismissUpdate;
    updateNotice.firstElementChild.hidden = !showNotice;
    if ((!showNotice && revisionAnnouncementKind === "update") ||
        ((!different || !currentObservation) && revisionAnnouncementKind === "dismissed")) {
      announceRevision("");
    }
    returnDiscussion.hidden = !state.discussions.has(selected.artifactId);
  }

  function retryAfterDelay(value, now) {
    if (!value) return 0;
    const delay = /^\d+$/.test(value) ? Number(value) * 1000 : Date.parse(value) - now;
    return Number.isFinite(delay) ? Math.max(0, delay) : 0;
  }

  function scheduleMetadata(wake = false) {
    clearTimeout(metadataTimer);
    if (!latest || metadataRequest || document.hidden) return;
    const due = wake ? Math.min(latest.due, latest.lastAttempt + focusInterval) : latest.due;
    const now = Date.now();
    const delay = Math.max(0, Math.max(due, latest.backoffUntil) - now);
    // Browser timer delays are signed 32-bit integers. Recheck long Retry-After deadlines.
    metadataTimer = setTimeout(() => {
      if (Date.now() >= latest.backoffUntil) checkMetadata();
      else scheduleMetadata();
    }, Math.min(delay, 2_147_483_647));
  }

  async function checkMetadata() {
    if (!latest || metadataRequest || document.hidden) return;
    const observation = latest;
    const {project, artifact, artifactId} = state.context;
    const request = new AbortController();
    const sequence = ++metadataSequence;
    metadataRequest = request;
    observation.lastAttempt = Date.now();
    const timeout = setTimeout(() => request.abort(), checkTimeout);
    let response;
    try {
      response = await fetch(`/_aidrop/meta/${encodeURIComponent(project)}/${encodeURIComponent(artifact)}`, {
        credentials: "omit", cache: "no-store", redirect: "error", signal: request.signal,
        headers: observation.etag ? {"If-None-Match": observation.etag} : {},
      });
      if (observation !== latest) return;
      if (response.status !== 304 || !observation.etag) {
        if (!response.ok) throw new Error("Latest metadata unavailable");
        const identity = await response.json();
        if (observation !== latest) return;
        if (request.signal.aborted) throw new Error("Latest metadata timeout");
        if (!revisionID.test(identity.artifact_id) || !revisionID.test(identity.latest_revision_id)) throw new Error("Invalid latest metadata");
        if (identity.artifact_id !== artifactId) {
          observation.replaced = true;
          observation.etag = "";
          throw new Error("Artifact replaced");
        }
        observation.id = identity.latest_revision_id;
        observation.etag = response.headers.get("ETag") || "";
      }
      observation.checkedAt = sequence;
      const observedKey = quoteKey({artifactId, revisionId: observation.id});
      knownRevisions.set(observedKey, Math.min(knownRevisions.get(observedKey) ?? sequence, sequence));
      observation.missing = false;
      observation.failed = false;
      observation.failures = 0;
      observation.backoffUntil = 0;
      observation.due = Date.now() + 60_000 * (0.9 + 0.2 * Math.random());
      const announce = observation.id !== observation.announcedId;
      renderRevision();
      if (announce && !updateNotice.firstElementChild.hidden) {
        observation.announcedId = observation.id;
        announceRevision(`Newer revision available: ${observation.id}.`, "update");
      } else if (revisionAnnouncementKind === "check-failed") {
        announceRevision("Latest check recovered.");
      }
    } catch (_) {
      if (observation !== latest) return;
      observation.failed = true;
      if (response?.status === 404) observation.missing = true;
      if (observation.missing) observation.etag = "";
      const now = Date.now();
      const delay = failureDelays[Math.min(observation.failures++, failureDelays.length - 1)];
      observation.due = now + Math.max(delay, retryAfterDelay(response?.headers.get("Retry-After"), now));
      observation.backoffUntil = observation.due;
      renderRevision();
      if ((observation.replaced || observation.missing) && navigation?.target.expected?.artifactId === artifactId) {
        cancelRevisionNavigation();
        announceRevision(`${unavailableRevision} Still viewing revision ${state.context.revisionId}.`);
      } else {
        if (observation.replaced || observation.missing) {
          announceRevision(observation.replaced ? "This artifact was replaced. Rediscover it with the stable latest link." : unavailableRevision);
        } else {
          announceRevision("The latest revision could not be checked. The viewed revision is unchanged.", "check-failed");
        }
      }
    } finally {
      clearTimeout(timeout);
      metadataRequest = null;
      scheduleMetadata();
    }
  }

  function observeArtifact(previous) {
    if (!viewedRevision) return;
    const key = quoteKey(state.context);
    // A check begun before we knew this revision existed can only report a prior observation.
    if (!knownRevisions.has(key)) knownRevisions.set(key, metadataSequence + 1);
    if (previous?.artifactId !== state.context.artifactId) {
      latest = state.context.artifactId ? {due: Date.now(), lastAttempt: -Infinity, backoffUntil: 0, failures: 0} : null;
      metadataRequest?.abort();
      scheduleMetadata();
    } else if (latest?.checkedAt < knownRevisions.get(key)) {
      scheduleMetadata(true);
    }
    renderRevision();
  }

  window.addEventListener("focus", () => scheduleMetadata(true));
  document.addEventListener("visibilitychange", () => scheduleMetadata(true));
  dismissUpdate?.addEventListener("click", () => {
    if (updateNotice.firstElementChild.hidden) {
      viewedRevision.focus();
      return;
    }
    const key = dismissKey();
    dismissedUpdates.add(key);
    try { sessionStorage.setItem(key, "1"); } catch (_) {}
    (latestButton.hidden ? viewedRevision : latestButton).focus();
    renderRevision();
    announceRevision("Update notice dismissed. The latest revision is still available.", "dismissed");
  });
  for (const control of [latestButton, dismissUpdate]) control?.addEventListener("blur", () => queueMicrotask(renderRevision));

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

  function keepEditingQuote() {
    if (!navigation) return;
    cancelRevisionNavigation();
    announceRevision(`Revision switch canceled. Your quote stays on revision ${state.context.revisionId}.`);
  }

  quoteInput.addEventListener("compositionstart", keepEditingQuote);
  quoteInput.addEventListener("input", () => {
    keepEditingQuote();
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
      if (summary.artifact_id !== selected.artifactId) throw new Error("This artifact has been replaced.");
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
      const filter = state.includeOtherRevisions ? "" : `&revision_id=${encodeURIComponent(selected.revisionId)}`;
      const url = `${restBase(selected)}/threads?limit=50${filter}${cursor ? `&cursor=${encodeURIComponent(cursor)}` : ""}`;
      const page = await readJSON(url);
      if (state.threadRequest !== request || generation !== state.feedbackGeneration || !sameRevision(selected, state.context)) return;
      if (page.artifact_id !== selected.artifactId) throw new Error("This artifact has been replaced.");
      for (const item of page.threads || []) {
        const snapshot = rememberThread(item);
        updateThreadButton(snapshot);
        if (snapshot.thread.thread_id === state.selectedThread?.thread_id && snapshot.thread.version > state.selectedThread.version) {
          selectThread(snapshot.thread, selected);
        }
      }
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

  allDiscussions.addEventListener("click", () => {
    state.includeOtherRevisions = !state.includeOtherRevisions;
    renderDiscussionFilter();
    refreshFeedback();
  });

  function renderDiscussionFilter() {
    allDiscussions.setAttribute("aria-pressed", String(state.includeOtherRevisions));
    document.getElementById("thread-list-title").textContent = state.includeOtherRevisions ? "Comments across revisions" : "Comments on this revision";
  }

  function rememberThread(item) {
    const id = item.thread.thread_id;
    const known = state.threadSnapshots.get(id);
    // Both endpoints carry the thread version. A delayed page can predate the detail read.
    if (known && known.thread.version > item.thread.version) return known;
    state.threadSnapshots.set(id, item);
    return item;
  }

  function updateThreadButton(item, addIfMissing = true) {
    const thread = item.thread;
    let button = threadList.querySelector(`[data-thread-id="${CSS.escape(thread.thread_id)}"]`);
    if (!button) {
      if (!addIfMissing) return;
      button = document.createElement("button");
      button.type = "button";
      button.className = "thread-button";
      button.dataset.threadId = thread.thread_id;
      button.append(document.createElement("span"), document.createElement("small"));
      threadList.append(button);
    }
    button.firstElementChild.textContent = threadLabel(thread);
    const otherRevision = thread.revision_id !== state.context.revisionId;
    button.lastElementChild.textContent = `${thread.state} · ${item.comment_count} comments${otherRevision ? ` · revision ${thread.revision_id}` : ""}`;
    button.onclick = () => {
      if (otherRevision) {
        openDiscussion({context: state.context, thread}, button);
      } else {
        cancelRevisionNavigation();
        openThread(thread);
      }
    };
  }

  function selectThread(thread, context) {
    state.selectedThread = thread;
    state.discussions.set(context.artifactId, {context, thread});
    threadTitle.textContent = `${threadLabel(thread)} · ${thread.state}`;
  }

  async function openThread(thread, {keepSentReplies = false, focusHeading = false, revalidate = false} = {}) {
    state.selectedThread = revalidate ? null : thread;
    const selected = {...state.context};
    state.discussions.set(selected.artifactId, {context: selected, thread});
    renderRevision();
    const generation = ++state.commentGeneration;
    state.commentRequest = null;
    moreComments.disabled = false;
    threadDetail.hidden = false;
    if (keepSentReplies) {
      for (const item of commentList.querySelectorAll(":scope > :not([data-just-sent])")) item.remove();
    } else {
      commentList.replaceChildren();
    }
    state.commentCursor = null;
    moreComments.hidden = true;
    if (revalidate) {
      threadTitle.textContent = "Loading discussion…";
      threadContext.hidden = true;
      threadProvenance.textContent = "";
      replyButton.disabled = true;
      if (focusHeading) threadTitle.focus();
      const current = () => generation === state.commentGeneration && sameRevision(selected, state.context);
      try {
        const url = `${restBase(selected)}/threads/${encodeURIComponent(thread.thread_id)}?revision_id=${encodeURIComponent(selected.revisionId)}`;
        const detail = await readJSON(url);
        if (!current()) return;
        const fresh = detail?.thread;
        if (fresh?.thread_id !== thread.thread_id || fresh.revision_id !== selected.revisionId) {
          throw new Error("The returned discussion did not match the selected revision.");
        }
        const snapshot = rememberThread(detail);
        updateThreadButton(snapshot, false);
        thread = snapshot.thread;
      } catch (error) {
        if (!current()) return;
        threadTitle.textContent = "Discussion unavailable";
        threadProvenance.textContent = `${error.message} Choose Return to discussion to retry.`;
        return;
      }
    }
    selectThread(thread, selected);
    const anchor = thread.context?.anchor;
    const quote = anchor?.live_hint?.quote ?? anchor?.stored_projection?.quote ?? anchor?.markdown_source?.quote ?? anchor?.markdown_rendered?.quote ?? "";
    threadContext.hidden = !quote;
    threadContext.textContent = quote;
    threadProvenance.textContent = `${threadLabel(thread)} · ${thread.revision_id} · ${anchor?.type === "stored_projection" ? "Validated retained source; active page unverified" : anchor?.type === "live_hint" ? "Unverified quote; active page unverified" : "Pinned revision"}`;
    replyButton.disabled = false;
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
      if (page.artifact_id !== selected.artifactId) throw new Error("This artifact has been replaced.");
      commentList.querySelector(".comments-load-error")?.remove();
      for (const item of page.comments || []) addComment(item);
      state.commentCursor = page.next_cursor || null;
      moreComments.hidden = !state.commentCursor;
    } catch (error) {
      if (state.commentRequest !== request || generation !== state.commentGeneration || !sameRevision(selected, state.context) || state.selectedThread?.thread_id !== thread.thread_id) return;
      if (cursor && error.code === "stale_cursor") {
        openThread(state.selectedThread, {keepSentReplies: true});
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
      thread,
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
    document.getElementById("open-draft-revision").hidden = sameRevision(draft.context, state.context);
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
      if (!pending.restored && (!state.projection || source.file_path !== state.projection.file_path || source.file_sha256 !== state.projection.file_sha256)) {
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

  async function fetchContext(pathname, signal) {
    const response = await fetch(pathname, {credentials: "omit", cache: "no-store", redirect: "error", signal});
    if (!response.ok) throw new Error(`The requested revision is unavailable (${response.status}).`);
    const html = await response.text();
    const documentValue = new DOMParser().parseFromString(html, "text/html");
    const element = documentValue.getElementById("review-shell");
    if (!element) throw new Error("This link does not open a supported artifact preview.");
    const next = readContext(element);
    if (!next.project || !next.artifact || !revisionID.test(next.artifactId) || !revisionID.test(next.revisionId) ||
        next.revisionURL !== pinnedPath(next, next.revisionId) ||
        next.contentURL !== next.revisionURL.replace(/\/preview\/$/, "/content/")) {
      throw new Error("The linked preview did not provide a complete pinned revision.");
    }
    return next;
  }

  let pendingSwitch;
  let navigation;

  function cancelRevisionNavigation() {
    pendingSwitch = null;
    if (switchPrompt) switchPrompt.hidden = true;
    navigation?.controller.abort();
    navigation = null;
    if (revisionAnnouncementKind === "opening") announceRevision("");
  }

  function departureWork() {
    const drafts = state.drafts.filter(draft => sameRevision(draft.context, state.context));
    const key = quoteKey(state.context);
    const quote = state.quoteInputs.get(key) || "";
    const selection = state.pendingSelection.status === "available" ? state.pendingSelection : null;
    return {drafts, key, quote, selection};
  }

  function beginRevisionSwitch(target) {
    cancelRevisionNavigation();
    const work = departureWork();
    if (!work.drafts.length && !work.quote && !work.selection) {
      navigate(target);
      return;
    }
    pendingSwitch = target;
    document.getElementById("revision-switch-details").textContent =
      `Open revision ${target.expected.revisionId} from its start page. Embedded form state may reset. Kept drafts and quotes stay with the revision where you started them.`;
    document.getElementById("copy-work").hidden = !work.quote && !work.selection && !work.drafts.some(draft => draft.body);
    discardButton.hidden = work.drafts.some(draft => draft.inFlight || draft.pendingIntent);
    switchPrompt.hidden = false;
    stayButton.focus();
  }

  async function navigate(target, discard = false) {
    const start = state.context;
    if (target.expected?.artifactId === start.artifactId && (latest?.replaced || latest?.missing)) {
      announceRevision(`${unavailableRevision} Still viewing revision ${start.revisionId}.`);
      return;
    }
    const work = discard ? departureWork() : null;
    const draftSnapshots = work?.drafts.map(draft => ({draft, body: draft.body, operationId: draft.operationId}));
    const request = {controller: new AbortController(), target};
    navigation = request;
    if (target.expected) announceRevision(`Opening revision ${target.expected.revisionId}…`, "opening");
    try {
      const next = await fetchContext(target.path, request.controller.signal);
      if (navigation !== request || state.context !== start) return;
      if (target.expected && (!sameRevision(next, target.expected) || next.revisionURL !== target.path)) {
        throw new Error("The selected revision no longer matches this artifact. Use the stable latest link to rediscover it.");
      }
      if (!target.expected && stablePath(next) !== target.path) throw new Error("The linked artifact did not match the requested destination.");

      const focused = document.activeElement;
      const returnFocus = focused === target.trigger || switchPrompt?.contains(focused);
      const wasEditing = !panel.hidden && panel.contains(focused);
      if (work) {
        const current = departureWork();
        if (work.quote === current.quote) state.quoteInputs.delete(work.key);
        if (work.selection === current.selection && work.quote === current.quote) setPendingSelection({status: "idle"});
        for (const {draft, body, operationId} of draftSnapshots) {
          if (draft.body !== body || draft.operationId !== operationId || draft.pendingIntent || draft.inFlight) continue;
          if (draft.anchor.type === "live_hint" && work.quote !== current.quote) continue;
          state.drafts = state.drafts.filter(item => item !== draft);
          if (state.activeDraftId === draft.id) state.activeDraftId = "";
        }
        renderDrafts();
      }
      history.pushState({reviewShell: true, context: {...next}}, "", target.path);
      applyContext(next, !!target.expected);
      if (target.thread && (!wasEditing || returnFocus)) {
        showPanel();
        openThread(target.thread, {focusHeading: returnFocus, revalidate: true});
      } else if (returnFocus && target.expected) {
        viewedRevision.focus();
      }
      refreshFeedback();
      if (target.expected) announceRevision("Revision opened. Kept drafts still send to their original revision.");
      else setStatus(`Showing ${formatRevision(next)}. Existing drafts retain their original revision.`);
    } catch (error) {
      if (navigation !== request) return;
      if (target.expected) announceRevision(`${error.message} Still viewing revision ${start.revisionId}.`);
      else setStatus(error.message);
    } finally {
      if (navigation === request) navigation = null;
    }
  }

  function openPinned(context, id, trigger, thread = null) {
    if (!revisionID.test(id)) return;
    const expected = {...context, revisionId: id};
    beginRevisionSwitch({path: pinnedPath(context, id), expected, trigger, thread});
  }

  function openDiscussion({context, thread}, trigger) {
    if (sameRevision({...context, revisionId: thread.revision_id}, state.context)) {
      cancelRevisionNavigation();
      const wasHidden = panel.hidden;
      showPanel();
      openThread(thread, {focusHeading: true, revalidate: true});
      if (wasHidden) refreshFeedback();
      return;
    }
    openPinned(context, thread.revision_id, trigger, thread);
  }

  latestButton?.addEventListener("click", () => {
    if (latestButton.getAttribute("aria-disabled") !== "true") openPinned(state.context, latest.id, latestButton);
  });
  returnDiscussion?.addEventListener("click", () => {
    const discussion = state.discussions.get(state.context.artifactId);
    if (discussion) openDiscussion(discussion, returnDiscussion);
  });
  document.getElementById("open-draft-revision").addEventListener("click", event => {
    const draft = state.drafts.find(item => item.id === state.activeDraftId);
    if (draft) openPinned(draft.context, draft.context.revisionId, event.currentTarget);
  });
  stayButton?.addEventListener("click", () => {
    const trigger = pendingSwitch?.trigger;
    cancelRevisionNavigation();
    (trigger?.isConnected && !trigger.hidden ? trigger : viewedRevision).focus();
  });
  document.getElementById("finish-work")?.addEventListener("click", () => {
    cancelRevisionNavigation();
    if (panel.hidden) openPanel();
    const {drafts, quote, selection} = departureWork();
    const draft = drafts.find(item => item.id === state.activeDraftId) || drafts[0];
    if (draft) {
      state.activeDraftId = draft.id;
      renderDrafts();
      renderDraft();
    }
    if (draft?.needsReconfirmation || (!draft && quote)) quoteInput.focus();
    else if (draft) draftBody.focus();
    else if (selection) confirmSelection.focus();
  });
  document.getElementById("copy-work")?.addEventListener("click", async () => {
    const {drafts, quote, selection} = departureWork();
    const text = [...drafts.map(draft => draft.body), quote || selection?.quote].filter(Boolean).join("\n\n");
    if (!text) return;
    const target = pendingSwitch;
    try {
      await navigator.clipboard.writeText(text);
      if (target === pendingSwitch) announceRevision("Unsent text copied.");
    } catch (_) {
      if (target === pendingSwitch) announceRevision("Clipboard unavailable. Choose Finish here to select and copy your text.");
    }
  });
  for (const button of [keepButton, discardButton]) {
    button?.addEventListener("click", () => {
      const target = pendingSwitch;
      if (!target) return;
      const discard = button === discardButton;
      if (discard && departureWork().drafts.some(draft => draft.inFlight || draft.pendingIntent)) {
        announceRevision("A saved send must be kept while its result is pending.");
        discardButton.hidden = true;
        keepButton.focus();
        return;
      }
      cancelRevisionNavigation();
      (target.trigger?.isConnected && !target.trigger.hidden ? target.trigger : viewedRevision).focus();
      navigate(target, discard);
    });
  }

  function applyContext(next, replacePreview = false) {
    const previous = state.context;
    const previousKey = quoteKey(previous);
    const pending = state.pendingSelection;
    if (pending.status === "available" && ["live_hint", "stored_projection"].includes(pending.anchor.type)) {
      state.parkedSelections.set(previousKey, {...pending, restored: true});
    } else {
      state.parkedSelections.delete(previousKey);
    }
    state.markdownSelectionToken = "";
    retireMarkdownSelection();
    state.context = next;
    announceRevision("");
    const restored = state.parkedSelections.get(quoteKey(next));
    setPendingSelection(restored?.context.sourceSha256 === next.sourceSha256 ? restored : {status: "idle"});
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
    revisionNotice.hidden = next.format === "text/markdown";
    revisionNotice.firstElementChild.hidden = next.format !== "application/zip";
    frame.title = `${next.artifact} published content`;
    frame.dataset.contentUrl = next.contentURL;
    const contentURL = new URL(next.contentURL, location.href);
    if (next.format === "text/markdown") {
      state.markdownSelectionToken = operationId();
      contentURL.hash = `aidrop-review-selection-${state.markdownSelectionToken}`;
    }
    shell.dataset.selectionToken = state.markdownSelectionToken;
    if (replacePreview) {
      // The departing document must not remain visible under the newly selected revision.
      const departingFrame = frame;
      frame = departingFrame.cloneNode(false);
      frame.src = contentURL.href;
      departingFrame.replaceWith(frame);
    } else {
      frame.contentWindow.location.replace(contentURL.href);
    }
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
    state.threadSnapshots.clear();
    state.includeOtherRevisions = false;
    renderDiscussionFilter();
    state.commentGeneration += 1;
    state.feedbackGeneration += 1;
    state.commentRequest = null;
    state.threadRequest = null;
    moreComments.disabled = false;
    moreThreads.removeAttribute("aria-disabled");
    threadDetail.hidden = true;
    if (sourceDetails && !panel.hidden && next.format !== "text/markdown") loadProjectionFiles();
    renderDraft();
    observeArtifact(previous);
  }

  document.getElementById("open-linked-artifact").addEventListener("click", event => {
    const path = state.pendingNavigation;
    if (!path) return;
    cancelRevisionNavigation();
    navigate({path, trigger: event.currentTarget});
  });
  document.getElementById("dismiss-navigation").addEventListener("click", () => {
    if (navigation?.target.path === state.pendingNavigation) cancelRevisionNavigation();
    state.pendingNavigation = "";
    navigationSuggestion.hidden = true;
  });
  window.addEventListener("popstate", event => {
    cancelRevisionNavigation();
    const next = contextFromHistory(event.state);
    if (!next) {
      if (/^\/p\/[a-z0-9-]+\/[a-z0-9-]+\/$/.test(location.pathname)) {
        setStatus("The saved revision context for this history entry is unavailable. Reopen the artifact to select its current revision.");
      }
      return;
    }
    applyContext(next, next.artifactId === state.context.artifactId && !sameRevision(next, state.context));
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
      if ((page.files || []).length) {
        if (hasPendingStoredProjection() && state.pendingSelection.restored) {
          projectionMeta.textContent = "The saved selection is ready for confirmation. Load stored text to select again.";
        } else {
          await loadProjection();
        }
      }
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
    if (result?.thread_id) {
      const thread = {
        thread_id: result.thread_id, revision_id: intent.context.revisionId,
        state: result.state, context: {anchor: intent.anchor},
      };
      sentDiscussion.hidden = currentRevision && isReply;
      sentDiscussion.onclick = () => openDiscussion({
        context: intent.context,
        thread: isReply && draft.thread ? draft.thread : thread,
      }, sentDiscussion);
    }
  }

  sendButton.addEventListener("click", sendActiveDraft);

  function refreshContextHint() {
    const revision = document.getElementById("revision-summary");
    if (revision) revision.textContent = `Comments and drafts stay on ${formatRevision(state.context)}.`;
  }

  refreshContextHint();
  showQuoteForContext();
  observeArtifact();
})();
