const fs = require('node:fs');
const path = require('node:path');
const { test, expect } = require('playwright/test');
const { makeZip } = require('./fixtures');

const project = 'review-shell';
const baseURL = process.env.AIDROP_TEST_BASE_URL || 'http://127.0.0.1:17420';
const token = process.env.AIDROP_TEST_TOKEN || 'aidrop-browser-suite-token';

function management(artifact) {
  return `/api/v1/projects/${project}/artifacts/${artifact}`;
}

function latest(artifact) {
  return `/p/${project}/${artifact}/`;
}

function revision(artifact, id) {
  return `/_aidrop/revisions/${project}/${artifact}/${id}`;
}

async function publish(request, artifact, method, files) {
  const response = await request.fetch(management(artifact), {
    method,
    headers: { authorization: `Bearer ${token}`, 'content-type': 'application/zip' },
    data: makeZip(files),
  });
  expect(response.status()).toBe(method === 'POST' ? 201 : 200);
  return response.json();
}

async function publishMarkdown(request, artifact, source) {
  const response = await request.post(management(artifact), {
    headers: { authorization: `Bearer ${token}`, 'content-type': 'text/markdown' },
    data: source,
  });
  expect(response.status()).toBe(201);
  return response.json();
}

function reviewSite(version) {
  return {
    'index.html': `<!doctype html><html><head><meta charset="utf-8"></head><body>
      <h1>Browse ${version}</h1>
      <p id="unicode">Unicode café <em>😀 inline</em> text</p>
      <p id="repeat-one">echo</p><p id="repeat-two">echo</p>
      <p id="generated">waiting</p><p>Stored source quote café <em>😀</em>.</p>
      <p><a href="nested/">Nested page</a></p>
      <p><a id="cross-artifact" href="/p/${project}/other/">Other artifact</a></p>
      <script type="module" src="scripts/generate.mjs"></script>
    </body></html>`,
    'scripts/generate.mjs': `document.querySelector('#generated').textContent = 'generated ${version}';`,
    'nested/index.html': '<!doctype html><html><body><h1>Nested page</h1><p>Nested R1</p><a href="../">Back to root</a></body></html>',
    'strict.html': `<!doctype html><html><head><meta http-equiv="Content-Security-Policy" content="default-src 'none'; script-src 'none'"></head><body><h1>Strict page</h1><p id="strict-text">Stored strict source.</p></body></html>`,
    'malformed.html': '<!doctype html><html><head><meta http-equiv="Content-Security-Policy" content="invalid directive; default-src none"></head><body><p>Malformed policy remains publisher content.</p></body></html>',
    'race.html': '<!doctype html><html><body><p>Alternate stored source text.</p></body></html>',
  };
}

async function selectChildText(frame, selector, mode) {
  return frame.locator(selector).evaluate((element, mode) => {
    const range = document.createRange();
    if (mode === 'unicode') {
      range.setStart(element.firstChild, 'Unicode '.length);
      const inline = element.querySelector('em').firstChild;
      range.setEnd(inline, inline.length);
    } else {
      range.selectNodeContents(element);
    }
    const current = window.getSelection();
    current.removeAllRanges();
    current.addRange(range);
    return current.toString();
  }, mode);
}

async function feedbackSnapshot(request, artifact, revisionId) {
  const base = `/api/v1/review/projects/${project}/artifacts/${artifact}`;
  const summaryResponse = await request.get(`${base}/summary?revision_id=${revisionId}`);
  const threadsResponse = await request.get(`${base}/threads?revision_id=${revisionId}`);
  expect(summaryResponse.status()).toBe(200);
  expect(threadsResponse.status()).toBe(200);
  const summary = await summaryResponse.json();
  const page = await threadsResponse.json();
  const threads = [];
  for (const item of page.threads || []) {
    const thread = item.thread;
    const commentsResponse = await request.get(`${base}/threads/${thread.thread_id}/comments?revision_id=${revisionId}`);
    expect(commentsResponse.status()).toBe(200);
    threads.push({ thread, comments: (await commentsResponse.json()).comments });
  }
  return { summary, threads };
}

async function draftPresentation(page) {
  return {
    body: await page.locator('#comment-body').inputValue(),
    origin: (await page.locator('#draft-origin').textContent()).trim(),
    sendLabel: (await page.locator('#send-comment').textContent()).trim(),
    retryStatus: (await page.locator('#retry-status').textContent()).trim(),
    drafts: await page.locator('.draft-button').allTextContents(),
  };
}

async function postFeedback(request, artifact, revision, artifactId, sequence, body, threadId = '') {
  const base = `/api/v1/review/projects/${project}/artifacts/${artifact}`;
  const payload = {
    artifact_id: artifactId, revision_id: revision,
    operation_id: sequence.toString(16).padStart(32, '0'), body,
  };
  if (!threadId) payload.anchor = { type: 'revision_only' };
  const url = threadId ? `${base}/threads/${threadId}/comments` : `${base}/feedback`;
  const response = await request.post(url, { data: payload });
  expect(response.status()).toBe(201);
  return response.json();
}

async function selectStoredText(page, start, end) {
  await page.locator('#projection-selection').evaluate((element, offsets) => {
    const range = document.createRange();
    range.setStart(element.firstChild, offsets.start);
    range.setEnd(element.firstChild, offsets.end);
    const selection = window.getSelection();
    selection.removeAllRanges();
    selection.addRange(range);
    element.dispatchEvent(new MouseEvent('mouseup', { bubbles: true }));
  }, { start, end });
}

test('stored candidates expire on file changes and unsupported replacement ranges; collapse restores preview width and draft', async ({ page, request }) => {
  const r1 = await publish(request, 'selection-lifecycle', 'POST', reviewSite('R1'));
  await page.setViewportSize({ width: 1024, height: 768 });
  await page.goto(latest('selection-lifecycle'));
  const fullWidth = (await page.locator('#artifact-frame').boundingBox()).width;
  expect(fullWidth).toBeGreaterThan(900);
  await page.getByRole('button', { name: 'Comments' }).click();
  const panelWidth = (await page.locator('#artifact-frame').boundingBox()).width;
  expect(panelWidth).toBeLessThan(fullWidth - 300);
  await page.getByRole('button', { name: 'Comment on this revision' }).click();
  await page.locator('#comment-body').fill('Draft survives the panel toggle.');
  await page.getByRole('button', { name: 'Close', exact: true }).click();
  expect((await page.locator('#artifact-frame').boundingBox()).width).toBeGreaterThan(900);
  await page.getByRole('button', { name: 'Comments' }).click();
  await expect(page.locator('#comment-body')).toHaveValue('Draft survives the panel toggle.');
  expect((await page.locator('#artifact-frame').boundingBox()).width).toBeLessThan(fullWidth - 300);

  await page.locator('#stored-source summary').click();
  await expect(page.locator('#projection-selection')).toContainText('Stored source quote');
  const quote = 'Stored source quote café 😀.';
  const start = await page.locator('#projection-selection').evaluate((element, value) => element.textContent.indexOf(value), quote);
  expect(start).toBeGreaterThanOrEqual(0);
  await selectStoredText(page, start, start + quote.length);
  await expect(page.locator('#selection-quote')).toHaveText(quote);
  await page.getByLabel('HTML file').selectOption('race.html');
  await expect(page.locator('#projection-selection')).toContainText('Alternate stored source text.');
  await expect(page.getByRole('button', { name: 'Use this selection' })).toBeHidden();
  await expect(page.locator('#comment-body')).toHaveValue('Draft survives the panel toggle.');
  await page.getByLabel('HTML file').selectOption('index.html');
  await expect(page.locator('#projection-selection')).toContainText(quote);
  await selectStoredText(page, start, start + quote.length);
  await expect(page.locator('#selection-quote')).toHaveText(quote);
  const textLength = await page.locator('#projection-selection').evaluate(element => element.textContent.length);
  await selectStoredText(page, 0, textLength);
  await expect(page.locator('#selection-label')).toHaveText('Selection unavailable');
  await expect(page.getByRole('button', { name: 'Use this selection' })).toBeHidden();
  await expect(page.locator('#projection-meta')).toContainText('unsupported stored-text blocks');
  await expect(page.locator('#comment-body')).toHaveValue('Draft survives the panel toggle.');
  expect(await page.locator('#review-shell').getAttribute('data-revision-id')).toBe(r1.revision_id);
});

test('pinned thread and reply cursors reach later pages and recover after concurrent writes', async ({ page, request }) => {
  test.setTimeout(120000);
  const r1 = await publish(request, 'paged-feedback', 'POST', reviewSite('R1'));
  let firstThread = '';
  for (let i = 1; i <= 51; i++) {
    const result = await postFeedback(request, 'paged-feedback', r1.revision_id, r1.artifact_id, i, `Thread ${i}`);
    if (i === 1) firstThread = result.thread_id;
  }
  for (let i = 1; i <= 20; i++) {
    await postFeedback(request, 'paged-feedback', r1.revision_id, r1.artifact_id, 100 + i, `Reply ${i} ${'x'.repeat(3500)}`, firstThread);
  }
  await page.goto(latest('paged-feedback'));
  await page.getByRole('button', { name: 'Comments' }).click();
  await expect(page.locator('.thread-button')).toHaveCount(50);
  await expect(page.getByRole('button', { name: 'Load more threads' })).toBeVisible();
  await postFeedback(request, 'paged-feedback', r1.revision_id, r1.artifact_id, 200, 'A concurrent thread');
  await page.getByRole('button', { name: 'Load more threads' }).click();
  await expect(page.locator('.thread-button')).toHaveCount(50);
  await page.getByRole('button', { name: 'Load more threads' }).click();
  await expect(page.locator('.thread-button')).toHaveCount(52);
  await page.locator('.thread-button').first().click();
  await expect(page.locator('#thread-title')).toContainText('Revision comment');
  await expect(page.getByRole('button', { name: 'Load more replies' })).toBeVisible();
  const firstPageCount = await page.locator('.comment-card').count();
  expect(firstPageCount).toBeLessThan(21);
  await postFeedback(request, 'paged-feedback', r1.revision_id, r1.artifact_id, 201, 'Concurrent reply', firstThread);
  await page.getByRole('button', { name: 'Load more replies' }).click();
  await expect(page.locator('.comment-card')).toHaveCount(firstPageCount);
  await page.getByRole('button', { name: 'Load more replies' }).click();
  await expect(page.locator('.comment-card')).toHaveCount(22);
  await expect(page.getByRole('button', { name: 'Load more replies' })).toBeHidden();
  await expect(page.locator('#comment-list')).toContainText('Concurrent reply');
  await page.getByRole('button', { name: 'Reply', exact: true }).click();
  await expect(page.locator('#draft-origin')).toContainText(firstThread.slice(0, 12));
});

test('the shared shell keeps R1 context, drafts and explicit writes through hostile hints and navigation', async ({ page, request }) => {
  const r1 = await publish(request, 'site', 'POST', reviewSite('R1'));
  const other = await publish(request, 'other', 'POST', { 'index.html': '<!doctype html><html><body><h1>Other latest</h1></body></html>' });
  let releaseIndexProjection;
  let indexProjectionHeld = false;
  const delayedIndexProjection = page.waitForRequest(request => {
    const url = new URL(request.url());
    return url.pathname.endsWith('/review/stored-projection-v1') && url.searchParams.get('file_path') === 'index.html';
  });
  const delayedIndexResponse = delayedIndexProjection.then(request => request.response());
  await page.route('**/stored-projection-v1*', async route => {
    const url = new URL(route.request().url());
    if (url.searchParams.get('file_path') === 'index.html' && !indexProjectionHeld) {
      indexProjectionHeld = true;
      await new Promise(resolve => { releaseIndexProjection = resolve; });
    }
    await route.continue();
  });
  const shellResponse = await page.goto(latest('site'));
  expect(shellResponse.headers()['x-ai-drop-revision-id']).toBe(r1.revision_id);
  await expect(page.locator('#review-shell')).toHaveAttribute('data-revision-id', r1.revision_id);
  const viewportHeight = await page.evaluate(() => innerHeight);
  const previewBounds = await page.locator('#artifact-frame').boundingBox();
  expect(previewBounds.height).toBeGreaterThan(viewportHeight * 0.65);
  await expect(page.getByRole('link', { name: 'This revision' })).toHaveAttribute('href', revision('site', r1.revision_id) + '/preview/');
  await expect(page.locator('iframe')).toHaveAttribute('sandbox', 'allow-scripts');
  await expect(page.locator('iframe')).not.toHaveAttribute('sandbox', /allow-same-origin|allow-forms|allow-popups/);
  const frame = page.frameLocator('#artifact-frame');
  await expect(frame.getByRole('heading', { name: 'Browse R1' })).toBeVisible();
  await expect(frame.locator('#generated')).toHaveText('generated R1');

  await page.getByRole('button', { name: 'Comments' }).click();
  await expect(page.locator('#comments-panel')).toBeVisible();
  await page.getByLabel('Name for the next draft').fill('Reviewer One');
  await page.getByLabel('Kind for the next draft').selectOption('agent');
  await page.getByRole('button', { name: 'Comment on this revision' }).click();
  await page.locator('#comment-body').fill('Keep this revision-only draft.');
  const firstDraftOrigin = await page.locator('#draft-origin').textContent();
  expect(firstDraftOrigin).toContain(`as Reviewer One (agent)`);
  expect(firstDraftOrigin).toContain(r1.revision_id.slice(0, 12));

  const child = page.frames().find(candidate => candidate.url().includes(`${revision('site', r1.revision_id)}/content/`));
  expect(child).toBeTruthy();
  const unicodeQuote = await selectChildText(child, '#unicode', 'unicode');
  expect(unicodeQuote).toBe('café 😀 inline');
  await expect(page.locator('#selection-suggestion')).toBeVisible();
  await expect(page.locator('#selection-quote')).toHaveText(unicodeQuote);
  await expect(page.locator('#comment-body')).toHaveValue('Keep this revision-only draft.');
  expect(await page.locator('#draft-origin').textContent()).toBe(firstDraftOrigin);
  await page.getByRole('button', { name: 'Dismiss', exact: true }).last().click();

  await page.waitForTimeout(100);
  const repeatedQuote = await selectChildText(child, '#repeat-two', 'all');
  expect(repeatedQuote).toBe('echo');
  await expect(page.locator('#selection-quote')).toHaveText('echo');
  expect(await page.locator('#comment-body').inputValue()).toBe('Keep this revision-only draft.');
  await page.getByRole('button', { name: 'Dismiss', exact: true }).last().click();

  await page.waitForTimeout(100);
  const generatedQuote = await selectChildText(child, '#generated', 'all');
  expect(generatedQuote).toBe('generated R1');
  await expect(page.locator('#selection-quote')).toHaveText(generatedQuote);
  await page.getByRole('button', { name: 'Use this selection' }).click();
  await expect(page.locator('#draft-origin')).toContainText('Unverified live hint');
  expect(await page.locator('#comment-body').inputValue()).toBe('');
  await page.locator('#comment-body').fill('Keep the live hint draft too.');

  const updated = await publish(request, 'site', 'PUT', reviewSite('R2'));
  expect(updated.revision_id).not.toBe(r1.revision_id);
  await expect(page.locator('#review-shell')).toHaveAttribute('data-revision-id', r1.revision_id);
  await expect(frame.getByRole('heading', { name: 'Browse R1' })).toBeVisible();
  await expect(frame.locator('#generated')).toHaveText('generated R1');

  const browserRequests = [];
  page.on('request', browserRequest => browserRequests.push(browserRequest));
  await child.evaluate(() => {
    parent.postMessage({
      type: 'aidrop-review-selection',
      anchor: { type: 'live_hint', live_hint: { quote: 'Unique forged quote', path: '/outside/namespace/page.html' } },
    }, '*');
    parent.postMessage({ type: 'aidrop-review-navigation', href: 'https://outside.example/p/review-shell/other/' }, '*');
    parent.postMessage({ type: 'aidrop-review-navigation', href: `${location.origin}/api/v1/projects/review-shell/artifacts/other` }, '*');
  });
  await expect(page.locator('#selection-quote')).toHaveText('Unique forged quote');
  expect(await page.locator('#navigation-suggestion').isVisible()).toBe(false);
  expect(await page.locator('#review-shell').getAttribute('data-revision-id')).toBe(r1.revision_id);
  expect(await page.locator('#comment-body').inputValue()).toBe('Keep the live hint draft too.');
  await child.evaluate(() => parent.postMessage({
    type: 'aidrop-review-selection',
    anchor: { type: 'live_hint', live_hint: { quote: 'Unique forged quote', path: '/outside/namespace/page.html' } },
  }, '*'));
  await expect(page.locator('#selection-quote')).toHaveText('Unique forged quote');
  expect(await page.locator('#comment-body').inputValue()).toBe('Keep the live hint draft too.');
  expect(browserRequests.filter(item => item.method() === 'POST')).toHaveLength(0);
  await page.getByRole('button', { name: 'Dismiss', exact: true }).last().click();

  await page.locator('#stored-source summary').click();
  await expect(page.locator('#source-file option[value="index.html"]')).toHaveCount(1);
  await delayedIndexProjection;
  await page.getByLabel('HTML file').selectOption('race.html');
  await expect(page.locator('#projection-selection')).toHaveText(/Alternate stored source text\./);
  releaseIndexProjection();
  await delayedIndexResponse;
  await expect(page.locator('#projection-selection')).toHaveText(/Alternate stored source text\./);
  await expect(page.locator('#projection-meta')).toContainText('race.html');
  await page.getByLabel('HTML file').selectOption('index.html');
  await expect(page.locator('#projection-selection')).toHaveText(/Stored source quote café 😀\./);
  await page.getByLabel('Name for the next draft').fill('Reviewer Two');
  await page.getByLabel('Kind for the next draft').selectOption('human');
  await page.locator('#projection-selection').evaluate((element, quote) => {
    const start = element.textContent.indexOf(quote);
    if (start < 0) throw new Error('stored quote is missing from the projection');
    const range = document.createRange();
    range.setStart(element.firstChild, start);
    range.setEnd(element.firstChild, start + quote.length);
    const selection = window.getSelection();
    selection.removeAllRanges();
    selection.addRange(range);
    element.dispatchEvent(new MouseEvent('mouseup', { bubbles: true }));
  }, 'Stored source quote café 😀.');
  await expect(page.locator('#selection-suggestion')).toBeVisible();
  await expect(page.locator('#selection-label')).toContainText('Trusted stored text selection');
  await expect(page.locator('#selection-details')).toContainText(r1.revision_id.slice(0, 12));
  await page.waitForTimeout(100);
  await child.evaluate(() => parent.postMessage({
    type: 'aidrop-review-selection',
    anchor: { type: 'live_hint', live_hint: { quote: 'Untrusted live replacement.' } },
  }, '*'));
  await expect(page.locator('#selection-label')).toContainText('Trusted stored text selection');
  await expect(page.locator('#selection-quote')).toHaveText('Stored source quote café 😀.');
  await expect(page.getByRole('button', { name: 'Use this selection' })).toBeVisible();
  await page.waitForTimeout(100);
  await child.evaluate(() => parent.postMessage({ type: 'aidrop-review-selection-unavailable', reason: 'selection_too_large' }, '*'));
  await expect(page.locator('#selection-label')).toContainText('Trusted stored text selection');
  await expect(page.locator('#selection-quote')).toHaveText('Stored source quote café 😀.');
  await expect(page.getByRole('button', { name: 'Use this selection' })).toBeVisible();
  await page.getByRole('button', { name: 'Use this selection' }).click();
  await expect(page.locator('#draft-origin')).toContainText('as Reviewer Two (human)');
  await expect(page.locator('#draft-origin')).toContainText(r1.revision_id.slice(0, 12));
  await page.locator('#comment-body').fill('Stored selection comment <img src=x onerror=alert(1)>');

  const apiRequests = [];
  let intercepted = 0;
  const createURL = `**/_aidrop/review/projects/${project}/artifacts/site/feedback`;
  await page.route(createURL, async route => {
    apiRequests.push(route.request().postDataJSON());
    intercepted += 1;
    if (intercepted === 1) {
      const committed = await route.fetch();
      expect(committed.status()).toBe(201);
      await route.fulfill({ status: 502, contentType: 'text/plain', body: 'Bad gateway after the upstream write.' });
      return;
    }
    if (intercepted === 2) {
      await route.fulfill({
        status: 429,
        contentType: 'application/json',
        body: JSON.stringify({ code: 'feedback_overloaded', message: 'feedback capacity is busy; retry after the indicated delay' }),
      });
      return;
    }
    await route.continue();
  });
  await page.getByRole('button', { name: 'Send' }).click();
  await expect(page.locator('#retry-status')).toContainText('result is uncertain');
  await page.locator('#comment-body').fill('Newer edit remains after the saved send.');
  await expect(page.getByRole('button', { name: 'Retry saved send' })).toBeVisible();
  await page.getByRole('button', { name: 'Retry saved send' }).click();
  await expect(page.locator('#retry-status')).toContainText('temporarily busy');
  await expect(page.getByRole('button', { name: 'Retry saved send' })).toBeVisible();
  await page.getByRole('button', { name: 'Retry saved send' }).click();
  await expect(page.locator('#retry-status')).toContainText('Newer edits remain');
  expect(apiRequests).toHaveLength(3);
  expect(apiRequests[0]).toEqual(apiRequests[1]);
  expect(apiRequests[0]).toEqual(apiRequests[2]);
  expect(apiRequests[0]).toMatchObject({
    artifact_id: r1.artifact_id,
    revision_id: r1.revision_id,
    author_name: 'Reviewer Two',
    author_kind: 'human',
    anchor: {
      type: 'stored_projection',
      stored_projection: { file_path: 'index.html', mapping_version: 'html-prose-v1', units: 'utf16-code-units', quote: 'Stored source quote café 😀.' },
    },
  });
  expect(apiRequests[0].operation_id).toMatch(/^[a-f0-9]{32}$/);

  const feedbackBase = `/api/v1/review/projects/${project}/artifacts/site`;
  const summary = await request.get(`${feedbackBase}/summary?revision_id=${r1.revision_id}`);
  expect(summary.status()).toBe(200);
  expect(await summary.json()).toMatchObject({ thread_count: 1, comment_count: 1 });
  const threadPage = await request.get(`${feedbackBase}/threads?revision_id=${r1.revision_id}`);
  const thread = (await threadPage.json()).threads[0].thread;
  expect(thread.context.anchor).toMatchObject({ type: 'stored_projection', stored_projection: { file_path: 'index.html' } });
  await page.locator('.thread-button').click();
  await expect(page.locator('#comment-list')).toContainText('Stored selection comment <img src=x onerror=alert(1)>');
  await expect(page.locator('#comment-list img')).toHaveCount(0);
  await page.getByRole('button', { name: 'Reply' }).click();
  await page.locator('#comment-body').fill('A reply through the trusted shell.');
  await page.getByRole('button', { name: 'Send' }).click();
  await expect(page.locator('#retry-status')).toContainText('Comment sent.');
  const comments = await request.get(`${feedbackBase}/threads/${thread.thread_id}/comments?revision_id=${r1.revision_id}`);
  expect((await comments.json()).comments).toHaveLength(2);

  await page.locator('.draft-button').last().click();
  await expect(page.locator('#comment-body')).toHaveValue('Newer edit remains after the saved send.');
  const dirtyOrigin = await page.locator('#draft-origin').textContent();
  expect(dirtyOrigin).toContain(r1.revision_id.slice(0, 12));
  const retainedDraftCount = await page.locator('.draft-button').count();
  expect(retainedDraftCount).toBeGreaterThan(1);
  await page.getByRole('button', { name: 'Close draft' }).click();
  await expect(page.locator('#draft-section')).toBeHidden();
  await expect(page.locator('#draft-list-section')).toBeVisible();
  await expect(page.locator('.draft-button')).toHaveCount(retainedDraftCount);
  await page.locator('.draft-button').last().click();
  await expect(page.locator('#comment-body')).toHaveValue('Newer edit remains after the saved send.');
  expect(await page.locator('#draft-origin').textContent()).toBe(dirtyOrigin);
  const originalURL = page.url();
  await frame.getByRole('link', { name: 'Other artifact' }).click();
  await expect(page.locator('#navigation-suggestion')).toBeVisible();
  expect(page.url()).toBe(originalURL);
  await expect(page.locator('#comment-body')).toHaveValue('Newer edit remains after the saved send.');
  await page.getByRole('button', { name: 'Open linked artifact' }).click();
  await expect(page.locator('#review-shell')).toHaveAttribute('data-artifact', 'other');
  expect(new URL(page.url()).pathname).toBe(latest('other'));
  await expect(page.locator('#artifact-frame')).toHaveAttribute('data-content-url', revision('other', other.revision_id) + '/content/');
  await expect(page.locator('#comment-body')).toHaveValue('Newer edit remains after the saved send.');
  expect(await page.locator('#draft-origin').textContent()).toBe(dirtyOrigin);
  expect(await page.evaluate(() => history.state)).toMatchObject({
    reviewShell: true,
    context: { artifact: 'other', revisionId: other.revision_id },
  });
  const updatedOther = await publish(request, 'other', 'PUT', { 'index.html': '<!doctype html><html><body><h1>Other R2</h1></body></html>' });
  expect(updatedOther.revision_id).not.toBe(other.revision_id);
  await page.goBack();
  await expect(page).toHaveURL(originalURL);
  await expect(page.locator('#review-shell')).toHaveAttribute('data-artifact', 'site');
  await expect(page.locator('#review-shell')).toHaveAttribute('data-revision-id', r1.revision_id);
  await expect(page.locator('#comment-body')).toHaveValue('Newer edit remains after the saved send.');
  await page.goForward();
  await expect(page).toHaveURL(latest('other'));
  await expect(page.locator('#review-shell')).toHaveAttribute('data-artifact', 'other');
  await expect(page.locator('#review-shell')).toHaveAttribute('data-revision-id', other.revision_id);
  await expect(page.locator('#artifact-frame')).toHaveAttribute('data-content-url', revision('other', other.revision_id) + '/content/');
  await expect(page.locator('#comment-body')).toHaveValue('Newer edit remains after the saved send.');

  const shellScript = await request.get('/assets/review-shell.js');
  const scriptText = await shellScript.text();
  expect(scriptText).not.toMatch(/Bearer\s|Authorization|\/moderate|\/delete/);
  expect(await page.locator('a[href*="api/v1"], button:has-text("Resolve"), button:has-text("Delete")').count()).toBe(0);
  expect(await page.evaluate(() => Object.keys(localStorage))).toEqual(['aidrop.review.profile.v1']);
  expect(JSON.stringify(await page.evaluate(() => Object.values(localStorage)))).not.toContain(token);
  expect(browserRequests.every(item => !item.headers().authorization)).toBe(true);
  expect(browserRequests.every(item => !new URL(item.url()).username && !new URL(item.url()).password)).toBe(true);
});

test('a late send completion preserves a newer draft and a closed single draft remains reachable', async ({ page, request }) => {
  const r1 = await publish(request, 'draft-race', 'POST', reviewSite('R1'));
  await page.goto(latest('draft-race'));
  await page.getByRole('button', { name: 'Comments' }).click();
  await page.getByLabel('Name for the next draft').fill('Earlier reviewer');
  await page.getByLabel('Kind for the next draft').selectOption('agent');
  const frameElement = await page.locator('#artifact-frame').elementHandle();
  const child = await frameElement.contentFrame();
  await selectChildText(child, '#unicode', 'unicode');
  await expect(page.locator('#selection-suggestion')).toBeVisible();
  await page.getByRole('button', { name: 'Use this selection' }).click();
  await page.locator('#comment-body').fill('Earlier request body.');
  const earlierOrigin = await page.locator('#draft-origin').textContent();
  expect(earlierOrigin).toContain('as Earlier reviewer (agent)');

  let releaseResponse;
  const responseGate = new Promise(resolve => { releaseResponse = resolve; });
  let markUpstreamCommitted;
  const upstreamCommitted = new Promise(resolve => { markUpstreamCommitted = resolve; });
  await page.route(`**/_aidrop/review/projects/${project}/artifacts/draft-race/feedback`, async route => {
    const upstream = await route.fetch();
    markUpstreamCommitted(upstream.status());
    await responseGate;
    await route.fulfill({ response: upstream });
  });
  const responseArrived = page.waitForResponse(response => response.url().endsWith(`/artifacts/draft-race/feedback`) && response.request().method() === 'POST');
  await page.getByRole('button', { name: 'Send' }).click();
  expect(await upstreamCommitted).toBe(201);

  await page.getByLabel('Name for the next draft').fill('Later reviewer');
  await page.getByLabel('Kind for the next draft').selectOption('human');
  await page.getByRole('button', { name: 'Comment on this revision' }).click();
  await page.locator('#comment-body').fill('Newer draft remains active.');
  const newerOrigin = (await page.locator('#draft-origin').textContent()).trim();
  expect(newerOrigin).toContain('as Later reviewer (human)');
  expect(newerOrigin).toContain(r1.revision_id.slice(0, 12));
  await expect(page.locator('.draft-button')).toHaveCount(2);

  releaseResponse();
  await responseArrived;
  await expect(page.locator('#comment-body')).toHaveValue('Newer draft remains active.');
  await expect(page.locator('#draft-origin')).toHaveText(newerOrigin);
  await expect(page.locator('.draft-button')).toHaveCount(1);

  const saved = await feedbackSnapshot(request, 'draft-race', r1.revision_id);
  expect(saved.summary).toMatchObject({ thread_count: 1, comment_count: 1 });
  expect(saved.threads[0].thread).toMatchObject({
    revision_id: r1.revision_id,
    context: { anchor: { type: 'live_hint', live_hint: { quote: 'café 😀 inline' } } },
  });
  expect(saved.threads[0].comments[0]).toMatchObject({ body: 'Earlier request body.', author_name: 'Earlier reviewer', author_kind: 'agent' });

  await page.getByRole('button', { name: 'Close draft' }).click();
  await expect(page.locator('#draft-section')).toBeHidden();
  await expect(page.locator('#draft-list-section')).toBeVisible();
  await expect(page.locator('.draft-button')).toHaveCount(1);
  await page.locator('.draft-button').click();
  await expect(page.locator('#comment-body')).toHaveValue('Newer draft remains active.');
  await expect(page.locator('#draft-origin')).toHaveText(newerOrigin);
});

test('a definite feedback rejection is reported separately from an uncertain send', async ({ page, request }) => {
  const r1 = await publish(request, 'definite-rejection', 'POST', reviewSite('R1'));
  await page.goto(latest('definite-rejection'));
  await page.getByRole('button', { name: 'Comments' }).click();
  await page.getByRole('button', { name: 'Comment on this revision' }).click();
  await page.locator('#comment-body').fill('A request rejected before it was saved.');
  const attempts = [];
  await page.route(`**/_aidrop/review/projects/${project}/artifacts/definite-rejection/feedback`, async route => {
    attempts.push(route.request().postDataJSON());
    await route.fulfill({ status: 400, contentType: 'application/json', body: JSON.stringify({ code: 'invalid_feedback', message: 'body rejected' }) });
  });
  await page.getByRole('button', { name: 'Send' }).click();
  await expect(page.locator('#retry-status')).toContainText('Comment was rejected: body rejected');
  await expect(page.getByRole('button', { name: 'Send' })).toBeVisible();
  await expect(page.getByRole('button', { name: 'Retry saved send' })).toHaveCount(0);
  await expect(page.locator('#comment-body')).toHaveValue('A request rejected before it was saved.');

  await page.locator('#comment-body').fill('A corrected request after rejection.');
  await page.getByRole('button', { name: 'Send' }).click();
  await expect(page.locator('#retry-status')).toContainText('Comment was rejected: body rejected');
  expect(attempts).toHaveLength(2);
  expect(attempts[0].revision_id).toBe(r1.revision_id);
  expect(attempts[1].revision_id).toBe(r1.revision_id);
  expect(attempts[0].operation_id).not.toBe(attempts[1].operation_id);
  expect(attempts[0].body).toBe('A request rejected before it was saved.');
  expect(attempts[1].body).toBe('A corrected request after rejection.');
  expect(await feedbackSnapshot(request, 'definite-rejection', r1.revision_id)).toMatchObject({
    summary: { thread_count: 0, comment_count: 0 },
    threads: [],
  });
});

test('Back and Forward restore pinned revision context from a pinned entry after publication', async ({ page, request }) => {
  const pinned = await publish(request, 'history-pinned', 'POST', {
    'index.html': `<!doctype html><html><body><h1>Pinned R1</h1><a href="/p/${project}/history-other/">Other artifact</a></body></html>`,
  });
  const other = await publish(request, 'history-other', 'POST', { 'index.html': '<!doctype html><html><body><h1>Other R1</h1></body></html>' });
  const pinnedPreview = `${revision('history-pinned', pinned.revision_id)}/preview/`;
  await page.goto(pinnedPreview);
  await expect(page.locator('#review-shell')).toHaveAttribute('data-artifact', 'history-pinned');
  await expect(page.locator('#review-shell')).toHaveAttribute('data-revision-id', pinned.revision_id);
  const frame = page.frameLocator('#artifact-frame');
  const frameElement = await page.locator('#artifact-frame').elementHandle();
  const child = await frameElement.contentFrame();
  await expect(child.locator('script[data-aidrop-review-bridge]')).toHaveCount(1);
  await frame.getByRole('link', { name: 'Other artifact' }).click();
  await expect(page.locator('#navigation-suggestion')).toBeVisible();
  await page.getByRole('button', { name: 'Open linked artifact' }).click();
  await expect(page.locator('#review-shell')).toHaveAttribute('data-artifact', 'history-other');
  await expect(page.locator('#review-shell')).toHaveAttribute('data-revision-id', other.revision_id);
  const pinnedR2 = await publish(request, 'history-pinned', 'PUT', {
    'index.html': '<!doctype html><html><body><h1>Pinned R2</h1></body></html>',
  });
  const otherR2 = await publish(request, 'history-other', 'PUT', {
    'index.html': '<!doctype html><html><body><h1>Other R2</h1></body></html>',
  });
  expect(pinnedR2.revision_id).not.toBe(pinned.revision_id);
  expect(otherR2.revision_id).not.toBe(other.revision_id);

  await page.goBack();
  await expect(page).toHaveURL(new URL(pinnedPreview, baseURL).toString());
  await expect(page.locator('#review-shell')).toHaveAttribute('data-artifact', 'history-pinned');
  await expect(page.locator('#review-shell')).toHaveAttribute('data-revision-id', pinned.revision_id);
  await expect(page.locator('#artifact-frame')).toHaveAttribute('data-content-url', `${revision('history-pinned', pinned.revision_id)}/content/`);

  await page.goForward();
  await expect(page).toHaveURL(new URL(latest('history-other'), baseURL).toString());
  await expect(page.locator('#review-shell')).toHaveAttribute('data-artifact', 'history-other');
  await expect(page.locator('#review-shell')).toHaveAttribute('data-revision-id', other.revision_id);
  await expect(page.locator('#artifact-frame')).toHaveAttribute('data-content-url', `${revision('history-other', other.revision_id)}/content/`);
});

test('an oversized live selection retires the previous quote and offers trusted fallbacks', async ({ page, request }) => {
  const longText = 'x'.repeat(1600);
  await publish(request, 'selection-limit', 'POST', {
    'index.html': `<!doctype html><html><body><p id="short">Old usable quote.</p><p id="long">${longText}</p></body></html>`,
  });
  await page.goto(latest('selection-limit'));
  await page.getByRole('button', { name: 'Comments' }).click();
  const frameElement = await page.locator('#artifact-frame').elementHandle();
  const child = await frameElement.contentFrame();
  await selectChildText(child, '#short', 'all');
  await expect(page.locator('#selection-quote')).toHaveText('Old usable quote.');
  await page.waitForTimeout(100);
  expect(await selectChildText(child, '#long', 'all')).toBe(longText);
  await expect(page.locator('#selection-label')).toHaveText('Selection unavailable');
  await expect(page.locator('#selection-quote')).toBeEmpty();
  await expect(page.getByRole('button', { name: 'Use this selection' })).toBeHidden();
  await expect(page.locator('#selection-details')).toContainText('1,500-byte limit');
  await expect(page.locator('#selection-details')).toContainText('Review trusted stored text (A)');
  await expect(page.locator('#selection-details')).toContainText('Comment on this revision');
  await expect(page.locator('#draft-section')).toBeHidden();
});

test('same-frame, outside-namespace, stale and replayed hints remain pending and cannot change saved drafts', async ({ page, request }) => {
  const quote = 'Unique stored candidate café 😀 from R1.';
  const site = await publish(request, 'origin-boundary', 'POST', {
    'index.html': `<!doctype html><html><body><h1>Origin boundary R1</h1><p id="stored-quote">${quote}</p><p><a id="outside-link" href="/outside-namespace/review.html">Leave this revision</a></p></body></html>`,
  });
  const other = await publish(request, 'origin-other', 'POST', { 'index.html': '<!doctype html><html><body><h1>Other R1</h1></body></html>' });
  const projectionResponse = await request.get(`${revision('origin-boundary', site.revision_id)}/review/stored-projection-v1?file_path=index.html`);
  expect(projectionResponse.status()).toBe(200);
  const projection = await projectionResponse.json();
  expect(projection.blocks.some(block => block.text.includes(quote))).toBe(true);

  const browserRequests = [];
  page.on('request', browserRequest => browserRequests.push(browserRequest));
  await page.route('**/outside-namespace/review.html', route => route.fulfill({
    status: 200,
    contentType: 'text/html',
    body: '<!doctype html><html><body><h1>External child destination</h1></body></html>',
  }));
  await page.goto(latest('origin-boundary'));
  await page.getByRole('button', { name: 'Comments' }).click();
  await page.getByLabel('Name for the next draft').fill('Original reviewer');
  await page.getByLabel('Kind for the next draft').selectOption('agent');
  const frameElement = await page.locator('#artifact-frame').elementHandle();
  const child = await frameElement.contentFrame();
  await expect(child.getByRole('heading', { name: 'Origin boundary R1' })).toBeVisible();
  await selectChildText(child, '#stored-quote', 'all');
  await expect(page.locator('#selection-quote')).toHaveText(quote);
  await page.getByRole('button', { name: 'Use this selection' }).click();
  await page.locator('#comment-body').fill('Keep the original uncertain draft.');
  const originalDraft = await draftPresentation(page);
  expect(originalDraft.origin).toContain('Unverified live hint');
  expect(originalDraft.origin).toContain('as Original reviewer (agent)');
  expect(originalDraft.origin).toContain(site.revision_id.slice(0, 12));

  const attempts = [];
  await page.route(`**/_aidrop/review/projects/${project}/artifacts/origin-boundary/feedback`, async route => {
    attempts.push(route.request().postDataJSON());
    if (attempts.length === 1) {
      const committed = await route.fetch();
      expect(committed.status()).toBe(201);
      await route.fulfill({ status: 502, contentType: 'text/plain', body: 'gateway response after committed write' });
      return;
    }
    await route.continue();
  });
  await page.getByRole('button', { name: 'Send' }).click();
  await expect(page.locator('#retry-status')).toContainText('The result is uncertain');
  await expect(page.getByRole('button', { name: 'Retry saved send' })).toBeVisible();
  const savedBefore = await feedbackSnapshot(request, 'origin-boundary', site.revision_id);
  expect(savedBefore.summary).toMatchObject({ thread_count: 1, comment_count: 1 });
  expect(savedBefore.threads[0].thread).toMatchObject({
    revision_id: site.revision_id,
    context: { anchor: { type: 'live_hint', live_hint: { quote } } },
  });
  expect(savedBefore.threads[0].comments[0]).toMatchObject({ body: 'Keep the original uncertain draft.', author_name: 'Original reviewer', author_kind: 'agent' });
  const savedPresentation = await draftPresentation(page);
  const savedRequest = structuredClone(attempts[0]);
  expect(savedRequest).toMatchObject({
    artifact_id: site.artifact_id,
    revision_id: site.revision_id,
    author_name: 'Original reviewer',
    author_kind: 'agent',
    body: 'Keep the original uncertain draft.',
    anchor: { type: 'live_hint', live_hint: { quote } },
  });
  expect(savedRequest.operation_id).toMatch(/^[a-f0-9]{32}$/);

  const forged = {
    type: 'aidrop-review-selection',
    anchor: { type: 'live_hint', live_hint: { quote, path: '/outside/namespace/page.html' } },
  };
  await child.evaluate(message => parent.postMessage(message, '*'), forged);
  await expect(page.locator('#selection-suggestion')).toBeVisible();
  await expect(page.locator('#selection-label')).toContainText('Unverified live selection');
  await expect(page.locator('#selection-quote')).toHaveText(quote);
  expect(await draftPresentation(page)).toEqual(savedPresentation);
  expect(await feedbackSnapshot(request, 'origin-boundary', site.revision_id)).toEqual(savedBefore);
  expect(attempts).toEqual([savedRequest]);
  await page.getByRole('button', { name: 'Dismiss', exact: true }).last().click();
  await page.waitForTimeout(100);

  await child.getByRole('link', { name: 'Leave this revision' }).click();
  await expect.poll(() => child.url()).toBe(`${baseURL}/outside-namespace/review.html`);
  await expect(child.getByRole('heading', { name: 'External child destination' })).toBeVisible();
  const parentStorageAccess = await child.evaluate(() => {
    try { parent.localStorage.getItem('aidrop.review.profile.v1'); return 'readable'; }
    catch (error) { return error.name; }
  });
  expect(parentStorageAccess).toBe('SecurityError');

  await child.evaluate(message => parent.postMessage(message, '*'), forged);
  await expect(page.locator('#selection-suggestion')).toBeVisible();
  await expect(page.locator('#selection-label')).toContainText('Unverified live selection');
  await expect(page.locator('#selection-quote')).toHaveText(quote);
  expect(await draftPresentation(page)).toEqual(savedPresentation);
  expect(await feedbackSnapshot(request, 'origin-boundary', site.revision_id)).toEqual(savedBefore);
  expect(attempts).toEqual([savedRequest]);
  await page.getByRole('button', { name: 'Dismiss', exact: true }).last().click();
  await page.waitForTimeout(100);

  const otherURL = new URL(latest('origin-other'), baseURL).toString();
  await child.evaluate(href => parent.postMessage({ type: 'aidrop-review-navigation', href }, '*'), otherURL);
  await expect(page.locator('#navigation-suggestion')).toBeVisible();
  expect(await page.locator('#review-shell').getAttribute('data-artifact')).toBe('origin-boundary');
  await page.getByRole('button', { name: 'Open linked artifact' }).click();
  await expect(page.locator('#review-shell')).toHaveAttribute('data-artifact', 'origin-other');
  await expect(page.locator('#review-shell')).toHaveAttribute('data-revision-id', other.revision_id);
  await expect(page.locator('#draft-origin')).toHaveText(savedPresentation.origin);
  await expect(page.locator('#comment-body')).toHaveValue(savedPresentation.body);
  expect(await draftPresentation(page)).toEqual(savedPresentation);
  expect(await feedbackSnapshot(request, 'origin-boundary', site.revision_id)).toEqual(savedBefore);
  expect(attempts).toEqual([savedRequest]);
  await expect.poll(() => child.url()).toContain(`${revision('origin-other', other.revision_id)}/content/`);

  const stale = {
    type: 'aidrop-review-selection',
    anchor: { type: 'live_hint', live_hint: { quote, path: `${revision('origin-boundary', site.revision_id)}/content/index.html` } },
    revision_id: site.revision_id,
    artifact_id: site.artifact_id,
  };
  await child.evaluate(message => parent.postMessage(message, '*'), stale);
  await expect(page.locator('#selection-suggestion')).toBeVisible();
  await expect(page.locator('#selection-quote')).toHaveText(quote);
  await expect(page.locator('#selection-details')).toContainText(`Selected context: ${project}/origin-other`);
  await expect(page.locator('#selection-details')).toContainText(other.revision_id.slice(0, 12));
  expect(await draftPresentation(page)).toEqual(savedPresentation);
  expect(await feedbackSnapshot(request, 'origin-boundary', site.revision_id)).toEqual(savedBefore);
  expect(attempts).toEqual([savedRequest]);

  await page.waitForTimeout(100);
  await child.evaluate(message => parent.postMessage(message, '*'), stale);
  await expect(page.locator('#selection-suggestion')).toBeVisible();
  await expect(page.locator('#selection-quote')).toHaveText(quote);
  expect(await draftPresentation(page)).toEqual(savedPresentation);
  expect(await feedbackSnapshot(request, 'origin-boundary', site.revision_id)).toEqual(savedBefore);
  expect(attempts).toEqual([savedRequest]);

  await page.getByRole('button', { name: 'Retry saved send' }).click();
  await expect(page.locator('#retry-status')).toContainText('Comment sent.');
  expect(attempts).toEqual([savedRequest, savedRequest]);
  expect(attempts[0]).toMatchObject({
    artifact_id: site.artifact_id,
    revision_id: site.revision_id,
    author_name: 'Original reviewer',
    author_kind: 'agent',
    body: 'Keep the original uncertain draft.',
    anchor: { type: 'live_hint', live_hint: { quote } },
  });
  expect(await feedbackSnapshot(request, 'origin-boundary', site.revision_id)).toEqual(savedBefore);
  expect(await feedbackSnapshot(request, 'origin-other', other.revision_id)).toMatchObject({
    summary: { thread_count: 0, comment_count: 0 },
    threads: [],
  });

  const shellScript = await request.get('/assets/review-shell.js');
  expect(await shellScript.text()).not.toMatch(/Bearer\s|Authorization|\/moderate|\/delete/);
  expect(await page.evaluate(() => Object.keys(localStorage))).toEqual(['aidrop.review.profile.v1']);
  expect(JSON.stringify(await page.evaluate(() => Object.values(localStorage)))).not.toContain(token);
  expect(browserRequests.every(item => !item.headers().authorization)).toBe(true);
  expect(browserRequests.every(item => {
    const url = new URL(item.url());
    return !url.username && !url.password && ![...url.searchParams.keys()].some(key => /token|authorization|bearer/i.test(key));
  })).toBe(true);
  expect(browserRequests.filter(item => item.method() === 'POST')).toHaveLength(2);
});

test('Markdown child response stays opaque directly and embedded while local diagrams render', async ({ page, request }) => {
  const source = [
    '# Opaque Markdown child',
    '',
    'Boundary selection café 😀.',
    '',
    '```mermaid',
    'flowchart TD',
    '  A[Start] --> B[Finish]',
    '```',
    '',
    '```plantuml',
    '@startuml',
    'Alice -> Bob: review',
    '@enduml',
    '```',
    '',
  ].join('\n');
  const identity = await publishMarkdown(request, 'markdown-sandbox', source);
  const contentPath = `${revision('markdown-sandbox', identity.revision_id)}/content/`;
  const response = await request.get(contentPath);
  const head = await request.head(contentPath);
  expect(response.status()).toBe(200);
  expect(head.status()).toBe(200);
  expect(head.headers()['content-security-policy']).toBe(response.headers()['content-security-policy']);
  expect(response.headers()['content-security-policy']).toContain("frame-ancestors 'self'");
  expect(response.headers()['content-security-policy']).toContain('sandbox allow-scripts');
  expect(response.headers()['content-security-policy']).not.toContain('allow-same-origin');
  expect(await head.body()).toHaveLength(0);

  const externalRequests = [];
  page.on('request', browserRequest => {
    if (!browserRequest.url().startsWith(baseURL) && !browserRequest.url().startsWith('blob:') && !browserRequest.url().startsWith('data:')) {
      externalRequests.push(browserRequest.url());
    }
  });
  await page.goto(new URL(contentPath, baseURL).toString());
  await expect(page.getByRole('heading', { name: 'Opaque Markdown child' })).toBeVisible();
  const directIsolation = await page.evaluate(() => {
    let storage = 'available';
    try { localStorage.setItem('aidrop-probe', '1'); } catch (error) { storage = error.name; }
    return { origin: self.origin, storage };
  });
  expect(directIsolation).toEqual({ origin: 'null', storage: 'SecurityError' });
  await expect(page.locator('.mermaid-diagram svg')).toBeVisible({ timeout: 30_000 });
  await expect(page.locator('.plantuml-diagram img[alt="PlantUML diagram"]')).toBeVisible({ timeout: 30_000 });

  await page.goto(latest('markdown-sandbox'));
  const frameElement = await page.locator('#artifact-frame').elementHandle();
  const child = await frameElement.contentFrame();
  await expect(child.getByRole('heading', { name: 'Opaque Markdown child' })).toBeVisible();
  const embeddedIsolation = await child.evaluate(() => {
    let storage = 'available';
    try { localStorage.setItem('aidrop-probe', '1'); } catch (error) { storage = error.name; }
    return { origin: self.origin, storage };
  });
  expect(embeddedIsolation).toEqual({ origin: 'null', storage: 'SecurityError' });
  await expect(child.locator('.mermaid-diagram svg')).toBeVisible({ timeout: 30_000 });
  await expect(child.locator('.plantuml-diagram img[alt="PlantUML diagram"]')).toBeVisible({ timeout: 30_000 });
  expect(externalRequests).toEqual([]);
});

test('the Markdown review shell captures server-validated rendered and exact source coordinates', async ({ page, request }) => {
  const source = '\uFEFFRendered quote café 😀.\r\n\r\nSource quote café 😀.\r\n';
  const identity = await publishMarkdown(request, 'notes', source);
  await page.goto(latest('notes'));
  await expect(page.locator('#review-shell')).toHaveAttribute('data-revision-id', identity.revision_id);
  await expect(page.locator('#artifact-frame')).toHaveAttribute('sandbox', 'allow-scripts');
  await page.getByRole('button', { name: 'Comments' }).click();
  const frameElement = await page.locator('#artifact-frame').elementHandle();
  const child = await frameElement.contentFrame();
  await expect(child.locator('article.prose p').filter({ hasText: 'Rendered quote café 😀.' })).toBeVisible();
  const isolation = await child.evaluate(() => {
    let storage = 'available';
    try { localStorage.setItem('aidrop-probe', '1'); } catch (error) { storage = error.name; }
    return { origin: self.origin, storage };
  });
  expect(isolation).toEqual({ origin: 'null', storage: 'SecurityError' });

  const submissions = [];
  await page.route(`**/_aidrop/review/projects/${project}/artifacts/notes/feedback`, async route => {
    submissions.push(route.request().postDataJSON());
    await route.continue();
  });
  const feedbackURL = `/_aidrop/review/projects/${project}/artifacts/notes/feedback`;
  const renderedSelection = child.locator('article.prose p').filter({ hasText: 'Rendered quote café' });
  await renderedSelection.evaluate(element => {
    const text = element.firstChild;
    const quote = 'Rendered quote café 😀.';
    const start = text.textContent.indexOf(quote);
    const range = document.createRange();
    range.setStart(text, start);
    range.setEnd(text, start + quote.length);
    const selection = window.getSelection();
    selection.removeAllRanges();
    selection.addRange(range);
    document.dispatchEvent(new Event('selectionchange'));
  });
  await expect(page.locator('#selection-suggestion')).toBeVisible();
  await expect(page.locator('#selection-label')).toContainText('Rendered Markdown selection');
  await page.getByRole('button', { name: 'Use this selection' }).click();
  await page.locator('#comment-body').fill('Comment on the rendered Markdown range.');
  const renderedResponse = page.waitForResponse(response => response.url().endsWith(feedbackURL) && response.request().method() === 'POST');
  await page.getByRole('button', { name: 'Send' }).click();
  expect((await renderedResponse).status()).toBe(201);

  await child.locator('article.prose p').first().evaluate((first, second) => {
    const start = first.firstChild;
    const end = second.lastChild;
    const range = document.createRange();
    range.setStart(start, 0);
    range.setEnd(end, end.textContent.length);
    const selection = window.getSelection();
    selection.removeAllRanges();
    selection.addRange(range);
  }, await child.locator('article.prose p').nth(1).elementHandle());
  await expect(child.locator('#markdown-selection-status')).toContainText('multi_block');
  await expect(child.locator('#markdown-open-source-selection')).toBeVisible();
  await child.locator('#markdown-open-source-selection').click();
  await expect(child.locator('.source-panel')).toHaveAttribute('open', '');
  const sourceQuote = 'Source quote café 😀.';
  await child.locator('#markdown-source').evaluate((textarea, quote) => {
    const start = textarea.value.indexOf(quote);
    textarea.setSelectionRange(start, start + quote.length);
    textarea.dispatchEvent(new Event('select', { bubbles: true }));
  }, sourceQuote);
  await expect(page.locator('#selection-suggestion')).toBeVisible();
  await expect(page.locator('#selection-label')).toContainText('Original Markdown source');
  await page.getByRole('button', { name: 'Use this selection' }).click();
  await page.locator('#comment-body').fill('Comment on exact Markdown source bytes.');
  const sourceResponse = page.waitForResponse(response => response.url().endsWith(feedbackURL) && response.request().method() === 'POST');
  await page.getByRole('button', { name: 'Send' }).click();
  expect((await sourceResponse).status()).toBe(201);

  expect(submissions).toHaveLength(2);
  expect(submissions[0].anchor).toMatchObject({
    type: 'markdown_rendered',
    markdown_rendered: { quote: 'Rendered quote café 😀.', origin: { artifact_id: identity.artifact_id, revision_id: identity.revision_id } },
  });
  const sourceStartByte = Buffer.byteLength(source.slice(0, source.indexOf(sourceQuote)));
  expect(submissions[1].anchor).toMatchObject({
    type: 'markdown_source',
    markdown_source: {
      quote: sourceQuote,
      start_byte: sourceStartByte,
      end_byte: sourceStartByte + Buffer.byteLength(sourceQuote),
      origin: { artifact_id: identity.artifact_id, revision_id: identity.revision_id },
    },
  });
});

test('strict publisher CSP falls back to paged trusted source on a narrow keyboard-accessible shell', async ({ page, request }) => {
  const files = {
    'index.html': '<!doctype html><html><body><h1>Root text</h1><p>Projection fallback.</p></body></html>',
    'strict.html': `<!doctype html><html><head><meta http-equiv="Content-Security-Policy" content="default-src 'none'; script-src 'none'"></head><body><h1>Strict page</h1><p id="strict-text">Stored strict source.</p></body></html>`,
    'malformed.html': '<!doctype html><html><head><meta http-equiv="Content-Security-Policy" content="invalid directive; default-src none"></head><body><p>Malformed policy remains publisher content.</p></body></html>',
  };
  for (let index = 0; index < 55; index += 1) {
    files[`pages/page-${String(index).padStart(2, '0')}.html`] = `<p>Page ${index}</p>`;
  }
  const identity = await publish(request, 'policy', 'POST', files);
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto(latest('policy'));
  const frameElement = await page.locator('#artifact-frame').elementHandle();
  const frame = await frameElement.contentFrame();
  expect(frame).toBeTruthy();
  await expect(frame.locator('h1')).toHaveText('Root text');
  await page.locator('#comments-toggle').focus();
  await page.keyboard.press('Enter');
  await expect(page.locator('#comments-panel')).toBeVisible();
  await expect(page.locator('#close-panel')).toBeFocused();
  await page.keyboard.press('Escape');
  await expect(page.locator('#comments-panel')).toBeHidden();
  await expect(page.locator('#comments-toggle')).toBeFocused();
  await page.getByRole('button', { name: 'Comments' }).click();
  await page.locator('#stored-source summary').click();
  await expect(page.locator('#load-more-files')).toBeVisible();
  await page.getByRole('button', { name: 'Load more files' }).click();
  await expect(page.locator('#source-file option')).toHaveCount(58);

  const strictURL = `${baseURL}${revision('policy', identity.revision_id)}/content/strict.html`;
  await frame.goto(strictURL);
  await expect(frame.locator('#strict-text')).toHaveText('Stored strict source.');
  await frame.locator('#strict-text').evaluate(element => {
    const range = document.createRange();
    range.selectNodeContents(element);
    const selection = window.getSelection();
    selection.removeAllRanges();
    selection.addRange(range);
  });
  await page.waitForTimeout(150);
  await expect(page.locator('#selection-suggestion')).toBeHidden();
  await page.getByLabel('HTML file').selectOption('strict.html');
  await expect(page.locator('#projection-selection')).toHaveText(/Stored strict source\./);
  await expect(page.locator('#projection-meta')).toContainText('strict.html');
  await page.locator('#projection-selection').evaluate((element, quote) => {
    const start = element.textContent.lastIndexOf(quote);
    if (start < 0) throw new Error('stored quote is missing from the projection');
    const range = document.createRange();
    range.setStart(element.firstChild, start);
    range.setEnd(element.firstChild, start + quote.length);
    const selection = window.getSelection();
    selection.removeAllRanges();
    selection.addRange(range);
    element.dispatchEvent(new MouseEvent('mouseup', { bubbles: true }));
  }, 'Stored strict source.');
  await expect(page.locator('#selection-suggestion')).toBeVisible();
  await expect(page.locator('#selection-label')).toContainText('Trusted stored text selection');
  await page.getByRole('button', { name: 'Use this selection' }).click();
  await expect(page.locator('#draft-origin')).toContainText('strict.html');

  const malformed = await request.get(`${revision('policy', identity.revision_id)}/content/malformed.html`);
  expect(malformed.status()).toBe(200);
  expect(await malformed.text()).toContain('content="invalid directive; default-src none"');
  expect(malformed.headers()['content-security-policy']).toContain('sandbox allow-scripts');
  const storedIndexPath = path.join(process.env.AIDROP_TEST_DATA_DIR, 'v2', 'projects', project, 'policy', 'revisions', identity.revision_id, 'site', 'index.html');
  expect(fs.existsSync(storedIndexPath)).toBe(true);
  fs.rmSync(storedIndexPath);
  const unavailable = await request.get(`${revision('policy', identity.revision_id)}/review/stored-projection-v1?file_path=index.html`);
  expect(unavailable.status()).toBe(503);
  expect(await unavailable.json()).toMatchObject({ code: 'stored_projection_unavailable' });
});

test('stored projection can be selected and confirmed with keyboard input', async ({ page, request }) => {
  const identity = await publish(request, 'keyboard-source', 'POST', {
    'index.html': '<!doctype html><html><body><p>Keyboard source quote.</p></body></html>',
  });
  await page.goto(latest('keyboard-source'));
  await page.getByRole('button', { name: 'Comments' }).click();
  await page.locator('#stored-source summary').click();
  const selection = page.getByRole('textbox', { name: 'Read-only stored text from index.html' });
  await expect(selection).toBeVisible();
  await selection.focus();
  await page.keyboard.press('Control+Home');
  await page.keyboard.press('Shift+End');
  await expect(selection).toBeFocused();
  expect(await selection.evaluate(element => window.getSelection().toString())).toBe('Keyboard source quote.');
  await expect(selection).toHaveText('Keyboard source quote.');
  await page.keyboard.press('x');
  await expect(selection).toHaveText('Keyboard source quote.');
  await expect(page.locator('#selection-label')).toContainText('Trusted stored text selection');
  await expect(page.locator('#selection-quote')).toHaveText('Keyboard source quote.');
  await page.getByRole('button', { name: 'Use this selection' }).click();
  await expect(page.locator('#draft-origin')).toContainText('index.html');
  await page.locator('#comment-body').fill('Keyboard selected the stored source.');
  await page.getByRole('button', { name: 'Send' }).click();
  await expect(page.locator('#retry-status')).toContainText('Comment sent.');

  const saved = await feedbackSnapshot(request, 'keyboard-source', identity.revision_id);
  expect(saved.summary).toMatchObject({ thread_count: 1, comment_count: 1 });
  expect(saved.threads[0].thread.context.anchor).toMatchObject({
    type: 'stored_projection',
    stored_projection: { file_path: 'index.html', quote: 'Keyboard source quote.' },
  });
});

test('local-storage failure keeps Anonymous/unknown drafting available and attribution snapshots per draft', async ({ browser, request }) => {
  const identity = await publish(request, 'fallback', 'POST', { 'index.html': '<!doctype html><html><body><p>Ready.</p></body></html>' });
  const context = await browser.newContext();
  const page = await context.newPage();
  await page.addInitScript(() => Object.defineProperty(window, 'localStorage', {
    configurable: true,
    get() { throw new DOMException('storage is disabled', 'SecurityError'); },
  }));
  await page.goto(latest('fallback'));
  await expect(page.locator('#review-shell')).toHaveAttribute('data-revision-id', identity.revision_id);
  await page.getByRole('button', { name: 'Comments' }).click();
  await expect(page.getByLabel('Kind for the next draft')).toHaveValue('unknown');
  await page.getByRole('button', { name: 'Comment on this revision' }).click();
  await expect(page.locator('#draft-origin')).toContainText('as Anonymous (unknown)');
  await page.locator('#comment-body').fill('First anonymous draft.');
  await page.getByLabel('Name for the next draft').fill('Later Reviewer');
  await expect(page.locator('#draft-origin')).toContainText('as Anonymous (unknown)');
  await page.getByRole('button', { name: 'Comment on this revision' }).click();
  await expect(page.locator('#draft-origin')).toContainText('as Later Reviewer (unknown)');
  await expect(page.locator('#draft-list')).toContainText('Comment');
  await expect(page.locator('#author-id')).toHaveValue(/^[a-f0-9]{32}$/);
  await context.close();
});
