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

for (const inputMethod of ['typing', 'paste']) {
  test(`oversized native comment ${inputMethod} stays editable and only corrected text persists`, async ({ page, context, request }) => {
    const artifact = `body-limit-${inputMethod}`;
    const published = await publishMarkdown(request, artifact, 'Comment limit fixture.');
    const posted = [];
    page.on('request', outgoing => {
      if (outgoing.method() === 'POST' && outgoing.url().endsWith(`/artifacts/${artifact}/feedback`)) {
        posted.push(outgoing.postDataJSON());
      }
    });
    await page.goto(latest(artifact));
    await page.getByRole('button', { name: 'Comments' }).click();
    await page.getByRole('button', { name: 'Comment on this revision' }).click();

    const body = page.getByRole('textbox', { name: 'Comment', exact: true });
    const send = page.getByRole('button', { name: 'Send', exact: true });
    const prefix = 'x'.repeat(4095);
    const ending = ' final words';
    const oversized = prefix + ending;
    if (inputMethod === 'typing') {
      await body.fill(prefix);
      await body.press('End');
      await body.pressSequentially(ending);
    } else {
      await context.grantPermissions(['clipboard-read', 'clipboard-write']);
      await page.evaluate(value => navigator.clipboard.writeText(value), oversized);
      await body.press('Control+v');
    }

    await expect(body).toHaveValue(oversized);
    await expect(body).toHaveAttribute('aria-invalid', 'true');
    await expect(body).toHaveAccessibleDescription(/4,096 UTF-8 bytes/);
    await send.click();
    await expect(body).toBeFocused();
    await expect(body).toHaveValue(oversized);
    expect(posted).toHaveLength(0);
    expect((await feedbackSnapshot(request, artifact, published.revision_id)).threads).toEqual([]);

    // Remove the excess while retaining the words that formerly disappeared.
    await body.press('Control+Home');
    for (let index = 0; index < oversized.length - 4096; index += 1) {
      await body.press('Delete');
    }
    const corrected = oversized.slice(-4096);
    await expect(body).toHaveValue(corrected);
    await expect(body).not.toHaveAttribute('aria-invalid', 'true');
    await send.click();
    await expect(page.locator('#feedback-status')).toHaveText(`Comment sent to ${project}/${artifact} · ${published.revision_id}.`);
    expect(posted).toHaveLength(1);
    expect(posted[0]).toMatchObject({ revision_id: published.revision_id, body: corrected });
    const saved = await feedbackSnapshot(request, artifact, published.revision_id);
    expect(saved.threads).toHaveLength(1);
    expect(saved.threads[0].comments.map(comment => comment.body)).toEqual([corrected]);
  });
}

for (const format of ['HTML', 'Markdown']) {
  test(`pinned ${format} links follow native navigation directly and need confirmation inside the shell`, async ({ page, request }) => {
    const artifact = `direct-links-${format.toLowerCase()}`;
    const destination = `${artifact}-target`;
    const target = await publishMarkdown(request, destination, '# Linked destination');
    const linkURL = latest(destination);
    let source;
    if (format === 'Markdown') {
      source = await publishMarkdown(request, artifact, `[Linked artifact](${linkURL})`);
    } else {
      const response = await request.post(management(artifact), {
        headers: { authorization: `Bearer ${token}`, 'content-type': 'text/html' },
        data: `<!doctype html><a href="${linkURL}">Linked artifact</a>`,
      });
      expect(response.status()).toBe(201);
      source = await response.json();
    }
    const pinned = revision(artifact, source.revision_id);
    const response = await page.goto(`${pinned}/content/`);
    expect(response.headers()['content-security-policy']).toMatch(/(?:^|; )sandbox allow-scripts(?:;|$)/);
    await page.getByRole('link', { name: 'Linked artifact' }).click();
    await expect(page).toHaveURL(baseURL + linkURL);
    await expect(page.locator('#review-shell')).toHaveAttribute('data-revision-id', target.revision_id);

    await page.goto(`${pinned}/preview/`);
    await page.frameLocator('#artifact-frame').getByRole('link', { name: 'Linked artifact' }).click();
    await expect(page.getByRole('button', { name: 'Open linked artifact' })).toBeVisible();
    await expect(page).toHaveURL(`${baseURL}${pinned}/preview/`);
    await expect(page.locator('#review-shell')).toHaveAttribute('data-revision-id', source.revision_id);
    await page.getByRole('button', { name: 'Open linked artifact' }).click();
    await expect(page.locator('#review-shell')).toHaveAttribute('data-revision-id', target.revision_id);
  });
}

async function reachWithKeyboard(page, target, key = 'Tab') {
  for (let step = 0; step < 80; step += 1) {
    if (await target.evaluate(element => element.ownerDocument.activeElement === element)) return;
    await page.keyboard.press(key);
  }
  throw new Error(`Could not reach ${target} with ${key}`);
}

test('anonymous Markdown keyboard comment and reply show accessible success and return focus', async ({ page, request }) => {
  const artifact = 'keyboard-send-completion';
  const published = await publishMarkdown(request, artifact, '# Keyboard feedback');
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto(latest(artifact));
  const button = name => page.getByRole('button', { name, exact: true });
  const activate = async name => {
    await reachWithKeyboard(page, button(name));
    await page.keyboard.press('Enter');
  };
  const panel = page.getByRole('complementary', { name: 'Comments and review source' });
  const composer = page.getByRole('textbox', { name: 'Comment', exact: true });
  const saved = page.locator('#feedback-status');
  const notice = page.locator('#draft-section').getByText('Feedback is public.', { exact: true });

  await activate('Comments');
  await activate('Comment on this revision');
  await expect(page.locator('#draft-origin')).toContainText('Anonymous (unknown)');
  await expect.soft(notice).toBeInViewport({ timeout: 1000 });
  await page.keyboard.type('Keyboard comment.');
  await activate('Send');
  await expect(composer).toBeHidden();
  await expect.soft(button('Comment on this revision')).toBeFocused({ timeout: 1000 });
  await expect.soft(panel).toMatchAriaSnapshot('- status: /Comment sent to/', { timeout: 1000 });
  await expect.soft(saved).toBeVisible({ timeout: 1000 });

  const threadButton = page.getByRole('button', { name: 'Revision comment open · 1 comments' });
  await reachWithKeyboard(page, threadButton);
  await page.keyboard.press('Enter');
  await expect(page.locator('#comment-list')).toContainText('Keyboard comment.');
  await activate('Reply');
  await expect.soft(notice).toBeInViewport({ timeout: 1000 });
  await page.keyboard.type('Keyboard reply.');
  await activate('Send');
  await expect(composer).toBeHidden();
  await expect.soft(button('Reply')).toBeFocused({ timeout: 1000 });
  await expect.soft(panel).toMatchAriaSnapshot('- status: /Reply sent to/', { timeout: 1000 });
  await expect.soft(saved).toBeVisible({ timeout: 1000 });
  await expect.soft(page.locator('#comment-list').getByText('Keyboard reply.', { exact: true })).toBeVisible({ timeout: 1000 });
  const snapshot = await feedbackSnapshot(request, artifact, published.revision_id);
  expect(snapshot.threads[0].comments.map(comment => comment.body)).toEqual(['Keyboard comment.', 'Keyboard reply.']);
});

for (const format of ['Markdown', 'ZIP']) {
  test(`public feedback notice is visible and associated with the ${format} comment and reply composer`, async ({ page, request }) => {
    const artifact = `public-feedback-notice-${format.toLowerCase()}`;
    const published = format === 'Markdown'
      ? await publishMarkdown(request, artifact, '# Feedback notice')
      : await publish(request, artifact, 'POST', { 'index.html': '<p>Feedback notice</p>' });
    await postFeedback(request, artifact, published.revision_id, published.artifact_id, 1, 'Existing public thread.');
    await page.goto(latest(artifact));
    await page.getByRole('button', { name: 'Comments', exact: true }).click();
    const composer = page.getByRole('textbox', { name: 'Comment', exact: true });
    const notice = page.locator('#draft-section').getByText('Feedback is public.', { exact: true });
    await page.getByRole('button', { name: 'Comment on this revision' }).click();
    await expect.soft(notice).toBeVisible({ timeout: 1000 });
    await expect.soft(composer).toHaveAccessibleDescription(/Feedback is public\./, { timeout: 1000 });
    await page.getByRole('button', { name: 'Close draft' }).click();
    await page.locator('.thread-button').click();
    await page.getByRole('button', { name: 'Reply', exact: true }).click();
    await expect.soft(notice).toBeVisible({ timeout: 1000 });
    await expect.soft(composer).toHaveAccessibleDescription(/Feedback is public\./, { timeout: 1000 });
  });
}

test('a late reply leaves the newly opened thread, newer draft and keyboard focus intact', async ({ page, request }) => {
  const artifact = 'late-reply-completion';
  const published = await publishMarkdown(request, artifact, '# Reply ownership');
  const original = await postFeedback(request, artifact, published.revision_id, published.artifact_id, 1, 'First thread.');
  const newer = await postFeedback(request, artifact, published.revision_id, published.artifact_id, 2, 'Second thread.');
  await page.goto(latest(artifact));
  await page.getByRole('button', { name: 'Comments', exact: true }).click();
  const threads = page.locator('.thread-button');
  const secondThread = threads.nth(1);
  const replies = page.locator('#comment-list');
  const composer = page.getByRole('textbox', { name: 'Comment', exact: true });
  const reply = page.getByRole('button', { name: 'Reply', exact: true });
  const committed = deferred();
  const release = deferred();
  await page.route(`**/_aidrop/review/projects/${project}/artifacts/${artifact}/threads/${original.thread_id}/comments`, async route => {
    const response = await route.fetch();
    committed.resolve(response.status());
    await release.promise;
    await route.fulfill({ response });
  });

  await threads.first().click();
  await reply.click();
  await composer.fill('Saved to the first thread.');
  await page.getByRole('button', { name: 'Send', exact: true }).click();
  try {
    expect(await committed.promise).toBe(201);
    await secondThread.click();
    await expect(replies).toContainText('Second thread.');
    await reply.click();
    await composer.fill('Unsent draft for the second thread.');
    await reachWithKeyboard(page, secondThread);
  } finally {
    release.resolve();
  }
  await expect(page.locator('#feedback-status')).toHaveText(`Reply sent to ${project}/${artifact} · ${published.revision_id}.`);
  // Wait for the discussion refresh too, which must keep the focused thread button.
  await expect(threads.first()).toContainText('2 comments');
  await expect(secondThread).toBeFocused();
  await expect(replies.locator('.comment-card')).toHaveCount(1);
  await expect(replies).toHaveText(/Second thread\./);
  await expect(composer).toHaveValue('Unsent draft for the second thread.');
  await expect(page.locator('#draft-origin')).toContainText(newer.thread_id.slice(0, 12));
  await expect(page.getByRole('button', { name: 'Send', exact: true })).toBeEnabled();
  const saved = await feedbackSnapshot(request, artifact, published.revision_id);
  expect(saved.threads.map(item => item.comments.map(comment => comment.body))).toEqual([
    ['First thread.', 'Saved to the first thread.'],
    ['Second thread.'],
  ]);
});

test('a late send preserves a quote edited during the request until it is confirmed again', async ({ page, request }) => {
  const artifact = 'pending-quote-edit';
  const published = await publish(request, artifact, 'POST', { 'index.html': '<p>Quote draft.</p>' });
  await page.goto(latest(artifact));
  const button = name => page.getByRole('button', { name, exact: true });
  await button('Comments').click();
  const quote = page.getByRole('textbox', { name: 'Unverified quote' });
  const body = page.getByRole('textbox', { name: 'Comment', exact: true });
  await quote.fill('Original quote.');
  await button('Review quote and destination').click();
  await button('Confirm context').click();
  await body.fill('The body stays the same.');
  const committed = deferred();
  const release = deferred();
  const attempts = [];
  await page.route(`**/_aidrop/review/projects/${project}/artifacts/${artifact}/feedback`, async route => {
    attempts.push(route.request().postDataJSON());
    const response = await route.fetch();
    committed.resolve(response.status());
    await release.promise;
    await route.fulfill({ response });
  });
  await button('Send').click();
  try {
    expect(await committed.promise).toBe(201);
    await quote.fill('Edited quote.');
  } finally {
    release.resolve();
  }
  await expect(page.locator('#feedback-status')).toContainText('Comment sent to');
  await expect(quote).toBeFocused();
  await expect(quote).toHaveValue('Edited quote.');
  await expect(body).toHaveValue('The body stays the same.');
  await expect(button('Send')).toBeDisabled();
  expect(attempts).toHaveLength(1);

  await button('Review quote and destination').click();
  await expect(page.locator('#selection-quote')).toHaveText('Edited quote.');
  await button('Confirm context').click();
  await button('Send').click();
  await expect(body).toBeHidden();
  expect(attempts).toHaveLength(2);
  expect(attempts[1].operation_id).not.toBe(attempts[0].operation_id);
  const saved = await feedbackSnapshot(request, artifact, published.revision_id);
  expect(saved.threads.map(item => item.thread.context.anchor.live_hint.quote)).toEqual([
    'Original quote.', 'Edited quote.',
  ]);
});

async function draftPresentation(page) {
  return {
    body: await page.locator('#comment-body').inputValue(),
    origin: (await page.locator('#draft-origin').textContent()).trim(),
    sendLabel: (await page.locator('#send-comment').textContent()).trim(),
    retryStatus: (await page.locator('#retry-status').textContent()).trim(),
    drafts: await page.locator('.draft-button').allTextContents(),
  };
}

test.describe('draft-safe exact-revision sharing', () => {
  test.use({ viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true });

  for (const entry of ['latest', 'exact']) {
    for (const activation of ['keyboard', 'tap']) {
      test(`${activation} from the ${entry} viewer preserves unsent feedback`, async ({ page, context, request }) => {
        const artifact = `draft-share-${entry}-${activation}`;
        const publishHTML = (method, version) => request.fetch(management(artifact), {
          method,
          headers: { authorization: `Bearer ${token}`, 'content-type': 'text/html' },
          data: `<!doctype html><h1>Sharing ${version}</h1>`,
        });
        const first = await publishHTML('POST', 'R1');
        expect(first.status()).toBe(201);
        const initial = await first.json();
        const exactPath = revision(artifact, initial.revision_id) + '/preview/';
        const entryPath = entry === 'latest' ? latest(artifact) : exactPath;
        await page.goto(entryPath);

        const button = name => page.getByRole('button', { name, exact: true });
        const quote = page.getByRole('textbox', { name: 'Unverified quote' });
        const originalQuote = 'Confirmed café quote 😀.';
        const editedQuote = 'Edited café quote 😀, awaiting confirmation.';
        const body = 'Keep the entire unsent comment.\nSecond line.';
        await button('Comments').click();
        await page.getByLabel('Name for the next draft').fill('Original reviewer');
        await page.getByLabel('Kind for the next draft').selectOption('human');
        const authorId = await page.getByLabel('Local participant ID').inputValue();
        await quote.fill(originalQuote);
        await button('Review quote and destination').click();
        await button('Confirm context').click();
        await page.getByRole('textbox', { name: 'Comment', exact: true }).fill(body);
        await page.getByLabel('Name for the next draft').fill('Next reviewer');
        await page.getByLabel('Kind for the next draft').selectOption('agent');
        await quote.fill(editedQuote);
        await button('Review quote and destination').click();
        await expect(button('Send')).toBeDisabled();
        const draft = await draftPresentation(page);
        const draftButton = page.locator('.draft-button');
        const draftId = await draftButton.getAttribute('data-draft-id');
        const pendingDetails = await page.locator('#selection-details').textContent();
        expect(pendingDetails).toContain(`${project}/${artifact} · ${initial.revision_id}`);

        const second = await publishHTML('PUT', 'R2');
        expect(second.status()).toBe(200);
        const updated = await second.json();
        expect(updated.revision_id).not.toBe(initial.revision_id);

        const writes = [];
        context.on('request', outgoing => {
          if (outgoing.method() === 'POST' && outgoing.url().includes('/review/')) {
            writes.push(outgoing.postDataJSON());
          }
        });
        const sourceNavigations = [];
        page.on('framenavigated', frame => {
          if (frame === page.mainFrame()) sourceNavigations.push(frame.url());
        });
        const link = page.getByRole('link', { name: 'This revision (new tab)', exact: true });
        await expect(link).toBeInViewport({ ratio: 1 });
        await expect(link).toHaveAttribute('href', exactPath);
        const [opened] = await Promise.all([
          page.waitForEvent('popup'),
          activation === 'keyboard' ? link.press('Enter') : link.tap(),
        ]);
        await expect(opened).toHaveURL(exactPath);
        await expect(opened.locator('#review-shell')).toHaveAttribute('data-revision-id', initial.revision_id);
        await expect(opened.frameLocator('#artifact-frame').getByRole('heading', { name: 'Sharing R1' })).toBeVisible();
        expect(await opened.evaluate(() => window.opener === null)).toBe(true);
        await opened.close();

        await expect(page).toHaveURL(entryPath);
        expect(sourceNavigations).toEqual([]);
        await expect(quote).toHaveValue(editedQuote);
        await expect(page.locator('#selection-quote')).toHaveText(editedQuote);
        await expect(page.locator('#selection-details')).toHaveText(pendingDetails);
        await expect(button('Confirm context')).toBeVisible();
        await expect(button('Send')).toBeDisabled();
        await expect(draftButton).toHaveAttribute('data-draft-id', draftId);
        expect(await draftPresentation(page)).toEqual(draft);
        expect(writes).toEqual([]);
        expect((await feedbackSnapshot(request, artifact, initial.revision_id)).threads).toEqual([]);

        await button('Confirm context').click();
        await button('Send').click();
        await expect(page.locator('#feedback-status')).toContainText('Comment sent to');
        expect(writes).toHaveLength(1);
        expect(writes[0]).toMatchObject({
          artifact_id: initial.artifact_id, revision_id: initial.revision_id, body,
          author_id: authorId, author_name: 'Original reviewer', author_kind: 'human',
          anchor: { type: 'live_hint', live_hint: { quote: editedQuote } },
        });
        expect(writes[0].operation_id).toMatch(/^[a-f0-9]{32}$/);
        expect(writes[0].operation_id).not.toBe(draftId); // Reconfirming an edited quote creates a new send intent.
        const saved = await feedbackSnapshot(request, artifact, initial.revision_id);
        expect(saved.threads).toHaveLength(1);
        expect(saved.threads[0].comments.map(comment => comment.body)).toEqual([body]);
        expect((await feedbackSnapshot(request, artifact, updated.revision_id)).threads).toEqual([]);
      });
    }
  }
});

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

function deferred() {
  let resolve;
  const promise = new Promise(done => { resolve = done; });
  return { promise, resolve };
}

async function storedEdge(pane, quote, end) {
  return pane.evaluate((node, value) => {
    const text = node.firstChild;
    const start = text.data.indexOf(value.quote);
    if (start < 0) throw new Error('Missing stored fixture quote');
    const range = document.createRange();
    range.setStart(text, start);
    range.setEnd(text, start + value.quote.length);
    const rects = [...range.getClientRects()];
    const rect = value.end ? rects.at(-1) : rects[0];
    return { x: value.end ? rect.right + 1 : rect.left + 1, y: (rect.top + rect.bottom) / 2 };
  }, { quote, end });
}

async function dragStored(page, pane, from, to, outside = false) {
  const start = await storedEdge(pane, from, false);
  const end = await storedEdge(pane, to, true);
  await page.mouse.move(start.x, start.y);
  await page.mouse.down();
  await page.mouse.move(end.x, end.y, { steps: 12 });
  if (outside) {
    const box = await pane.boundingBox();
    await page.mouse.move(end.x, box.y + box.height + 5, { steps: 8 });
  }
  await page.mouse.up();
}

async function dragMarkdown(page, frame, from, to) {
  const prose = frame.getByRole('article', { name: 'Rendered Markdown' });
  const edge = (quote, end) => prose.getByText(quote, { exact: true }).evaluate((node, atEnd) => {
    const range = document.createRange();
    range.selectNodeContents(node.firstChild);
    const rect = range.getBoundingClientRect();
    return { x: atEnd ? rect.right + 1 : rect.left + 1, y: (rect.top + rect.bottom) / 2 };
  }, end);
  const [start, finish, bounds] = await Promise.all([edge(from, false), edge(to, true), page.locator('#artifact-frame').boundingBox()]);
  await page.mouse.move(bounds.x + start.x, bounds.y + start.y);
  await page.mouse.down();
  await page.mouse.move(bounds.x + finish.x, bounds.y + finish.y, { steps: 12 });
  await page.mouse.up();
}

test('native stored replacement released outside the pane retires the prior quote without changing a confirmed draft', async ({ page, request }) => {
  const artifact = 'native-replacement';
  const identity = await publish(request, artifact, 'POST', {
    'index.html': '<!doctype html><html><body><p>Earlier stored quote.</p><p>Second stored passage.</p><p>Third stored passage.</p></body></html>',
  });
  await page.setViewportSize({ width: 1300, height: 1100 });
  await page.goto(latest(artifact));
  await page.getByRole('button', { name: 'Comments', exact: true }).click();
  await page.locator('#stored-source summary').click();
  const pane = page.locator('#projection-selection');
  await pane.scrollIntoViewIfNeeded();
  await dragStored(page, pane, 'Earlier stored quote.', 'Earlier stored quote.');
  await expect(page.locator('#selection-quote')).toHaveText('Earlier stored quote.');
  await dragStored(page, pane, 'Second stored passage.', 'Third stored passage.', true);
  expect(await page.evaluate(() => String(getSelection()))).toMatch(/Second stored passage\.\s+Third stored passage\./);
  await expect(page.locator('#selection-label')).toHaveText('Selection unavailable');
  await expect(page.getByRole('button', { name: 'Confirm context' })).toBeHidden();

  await page.evaluate(() => getSelection().removeAllRanges());
  await dragStored(page, pane, 'Second stored passage.', 'Second stored passage.');
  await expect(page.locator('#selection-quote')).toHaveText('Second stored passage.');
  await page.getByRole('button', { name: 'Confirm context' }).click();
  await page.locator('#comment-body').fill('Confirmed draft stays on the second passage.');
  const interrupted = await storedEdge(pane, 'Earlier stored quote.', false);
  await page.mouse.move(interrupted.x, interrupted.y);
  await page.mouse.down();
  await page.evaluate(() => window.dispatchEvent(new Event('blur')));
  await page.mouse.move(interrupted.x, interrupted.y - 30);
  await page.mouse.up();
  await expect(page.getByRole('button', { name: 'Confirm context' })).toBeHidden();
  await expect(page.locator('#comment-body')).toHaveValue('Confirmed draft stays on the second passage.');
  await dragStored(page, pane, 'Earlier stored quote.', 'Third stored passage.', true);
  await expect(page.getByRole('button', { name: 'Confirm context' })).toBeHidden();
  await expect(page.locator('#comment-body')).toHaveValue('Confirmed draft stays on the second passage.');
  const storedSend = page.waitForResponse(response => response.request().method() === 'POST' && response.url().endsWith('/feedback'));
  await page.getByRole('button', { name: 'Send', exact: true }).click();
  expect((await storedSend).status()).toBe(201);
  const saved = await request.get(`/api/v1/review/projects/${project}/artifacts/${artifact}/threads?revision_id=${identity.revision_id}`);
  expect(saved.status()).toBe(200);
  const [item] = (await saved.json()).threads;
  expect(item.thread.context.anchor.stored_projection.quote).toBe('Second stored passage.');
});

test('unsupported native Markdown replacement retires rendered context and offers source fallback', async ({ page, request }) => {
  const identity = await publishMarkdown(request, 'native-markdown', 'Earlier Markdown quote.\n\nSecond Markdown passage.\n\nThird Markdown passage.\n');
  await page.setViewportSize({ width: 1300, height: 1100 });
  await page.goto(latest('native-markdown'));
  await page.getByRole('button', { name: 'Comments', exact: true }).click();
  const frame = page.frameLocator('#artifact-frame');
  await dragMarkdown(page, frame, 'Earlier Markdown quote.', 'Earlier Markdown quote.');
  await expect(page.locator('#selection-quote')).toHaveText('Earlier Markdown quote.');
  await dragMarkdown(page, frame, 'Second Markdown passage.', 'Third Markdown passage.');
  await expect(frame.locator('#markdown-selection-status')).toContainText('multi_block');
  await expect(page.locator('#selection-label')).toHaveText('Selection unavailable');
  await expect(page.getByRole('button', { name: 'Confirm context' })).toBeHidden();
  await frame.getByRole('button', { name: 'Open original source' }).click();
  await frame.locator('#markdown-source').evaluate(node => {
    node.setSelectionRange(0, 'Earlier Markdown quote.'.length);
    node.dispatchEvent(new Event('select'));
  });
  await expect(page.locator('#selection-quote')).toHaveText('Earlier Markdown quote.');
  await page.getByRole('button', { name: 'Confirm context' }).click();
  await page.locator('#comment-body').fill('Source fallback after unsupported rendered selection.');
  const markdownSend = page.waitForResponse(response => response.request().method() === 'POST' && response.url().endsWith('/feedback'));
  await page.getByRole('button', { name: 'Send', exact: true }).click();
  expect((await markdownSend).status()).toBe(201);
  const saved = await request.get(`/api/v1/review/projects/${project}/artifacts/native-markdown/threads?revision_id=${identity.revision_id}`);
  expect(saved.status()).toBe(200);
  const [item] = (await saved.json()).threads;
  expect(item.thread.context.anchor.type).toBe('markdown_source');
  expect(item.thread.context.anchor.markdown_source.quote).toBe('Earlier Markdown quote.');
});

test('departing HTML and replayed selection traffic cannot become Markdown context across delayed navigation and history', async ({ page, request }) => {
  const html = 'selection-departure-html';
  const markdown = 'selection-departure-markdown';
  await publish(request, html, 'POST', {
    'index.html': `<!doctype html><html><body><h1>Outgoing HTML</h1><a href="${latest(markdown)}">Open Markdown</a></body></html>`,
  });
  const identity = await publishMarkdown(request, markdown, 'Current Markdown passage.\n');
  const held = deferred();
  const entered = deferred();
  await page.route(`**${revision(markdown, identity.revision_id)}/content/**`, async route => {
    entered.resolve();
    await held.promise;
    await route.continue();
  });
  await page.goto(latest(html));
  await page.getByRole('button', { name: 'Comments' }).click();
  await page.getByRole('button', { name: 'Comment on this revision' }).click();
  await page.locator('#comment-body').fill('Existing HTML draft.');
  const htmlFrame = page.frameLocator('#artifact-frame');
  await expect(htmlFrame.getByRole('heading', { name: 'Outgoing HTML' })).toBeVisible();
  const departingFrame = await page.locator('#artifact-frame').elementHandle();
  const departingWindow = await departingFrame.evaluateHandle(element => element.contentWindow);
  await htmlFrame.getByRole('link', { name: 'Open Markdown' }).click();
  await expect(page.locator('#navigation-suggestion')).toBeVisible();
  try {
    await page.getByRole('button', { name: 'Open linked artifact' }).click();
    await entered.promise;
    await expect(page.locator('#review-shell')).toHaveAttribute('data-format', 'text/markdown');
    expect(await departingFrame.evaluate(element => element.isConnected)).toBe(false);
    // Simulate delivery of a queued message from the retired browsing context.
    await page.evaluate(source => {
      window.dispatchEvent(new MessageEvent('message', {
        source, data: {type: 'aidrop-review-navigation', href: '/p/review-shell/stale-suggestion/'},
      }));
    }, departingWindow);
    await expect(page.locator('#navigation-suggestion')).toBeHidden();
    await expect(page.locator('#selection-suggestion')).toBeHidden();
    await expect(page.locator('#comment-body')).toHaveValue('Existing HTML draft.');
  } finally {
    held.resolve();
    await departingWindow.dispose();
    await departingFrame.dispose();
  }
  const frame = page.frameLocator('#artifact-frame');
  await expect(frame.getByRole('article', { name: 'Rendered Markdown' })).toContainText('Current Markdown passage.');
  await dragMarkdown(page, frame, 'Current Markdown passage.', 'Current Markdown passage.');
  await expect(page.locator('#selection-quote')).toHaveText('Current Markdown passage.');
  const firstToken = await frame.locator('body').evaluate(() => location.hash);
  await page.goBack();
  await expect(page.locator('#review-shell')).toHaveAttribute('data-format', 'application/zip');
  await expect(frame.getByRole('heading', { name: 'Outgoing HTML' })).toBeVisible();
  await expect(page.locator('#selection-suggestion')).toBeHidden();
  await page.goForward();
  await expect(page.locator('#review-shell')).toHaveAttribute('data-format', 'text/markdown');
  await expect(frame.getByRole('article', { name: 'Rendered Markdown' })).toContainText('Current Markdown passage.');
  const secondToken = await frame.locator('body').evaluate(() => location.hash);
  expect(secondToken).not.toBe(firstToken);
  await frame.locator('body').evaluate((_, token) => parent.postMessage({type: 'aidrop-review-selection-unavailable', reason: 'multi_block', selectionToken: token}, '*'), firstToken.replace('#aidrop-review-selection-', ''));
  await page.waitForTimeout(100);
  await expect(page.locator('#selection-suggestion')).toBeHidden();
  await dragMarkdown(page, frame, 'Current Markdown passage.', 'Current Markdown passage.');
  await expect(page.locator('#selection-quote')).toHaveText('Current Markdown passage.');
  await expect(page.locator('#comment-body')).toHaveValue('Existing HTML draft.');
});

test('Markdown context expires when its iframe navigates before the destination finishes loading', async ({ page, request }) => {
  const zip = 'markdown-departure-zip';
  const markdown = 'markdown-departure';
  const quote = 'Select this Markdown passage.';
  const destination = await publish(request, zip, 'POST', {
    'index.html': `<!doctype html><html><body><h1>ZIP destination</h1>
      <button onclick="this.textContent = 'Clicked'">Interact</button><img src="held.svg" alt="Pending image"></body></html>`,
    'held.svg': '<svg xmlns="http://www.w3.org/2000/svg" width="1" height="1"/>',
  });
  const destinationPath = `${revision(zip, destination.revision_id)}/content/`;
  const identity = await publishMarkdown(request, markdown, `${quote}\n\n[Open ZIP page](${destinationPath})\n`);
  const held = deferred();
  await page.route(`**${destinationPath}held.svg`, async route => {
    await held.promise;
    await route.continue();
  });
  await page.goto(latest(markdown));
  await page.getByRole('button', { name: 'Comments' }).click();
  await page.getByRole('button', { name: 'Comment on this revision' }).click();
  await page.locator('#comment-body').fill('Keep this confirmed draft.');
  const draft = await draftPresentation(page);
  const feedback = await feedbackSnapshot(request, markdown, identity.revision_id);
  const frame = page.frameLocator('#artifact-frame');
  const confirm = page.getByRole('button', { name: 'Confirm context' });
  await dragMarkdown(page, frame, quote, quote);
  await expect(confirm).toBeVisible();
  await expect(page.locator('#selection-quote')).toHaveText(quote);

  try {
    await frame.getByRole('link', { name: 'Open ZIP page' }).click();
    await expect(frame.getByRole('heading', { name: 'ZIP destination' })).toBeVisible();
    await frame.getByRole('button', { name: 'Interact' }).click();
    await expect(frame.getByRole('button', { name: 'Clicked' })).toBeVisible();
    expect(await frame.getByAltText('Pending image').evaluate(image => image.complete)).toBe(false);
    await expect(confirm).toBeHidden();
    await expect(page.locator('#selection-suggestion')).toBeHidden();
    expect(await draftPresentation(page)).toEqual(draft);
    expect(await feedbackSnapshot(request, markdown, identity.revision_id)).toEqual(feedback);
  } finally {
    held.resolve();
  }

  await page.evaluate(() => history.back());
  await expect(frame.getByRole('article', { name: 'Rendered Markdown' })).toContainText(quote);
  await expect(confirm).toBeHidden();
  await dragMarkdown(page, frame, quote, quote);
  await expect(confirm).toBeVisible();

  await page.evaluate(() => history.forward());
  await expect(frame.getByRole('heading', { name: 'ZIP destination' })).toBeVisible();
  await expect(confirm).toBeHidden();
  expect(await draftPresentation(page)).toEqual(draft);

  await page.evaluate(() => history.back());
  await expect(frame.getByRole('article', { name: 'Rendered Markdown' })).toContainText(quote);
  await expect(confirm).toBeHidden();
  await dragMarkdown(page, frame, quote, quote);
  await confirm.click();
  await expect(page.locator('#draft-origin')).toContainText(quote);
  await page.locator('#comment-body').fill('New pinned Markdown context after Back.');
  expect(await feedbackSnapshot(request, markdown, identity.revision_id)).toEqual(feedback);
  await page.locator('#send-comment').click();
  await expect(page.locator('#draft-section')).toBeHidden();
  const saved = await feedbackSnapshot(request, markdown, identity.revision_id);
  expect(saved.threads).toHaveLength(1);
  expect(saved.threads[0].thread.context.anchor).toMatchObject({
    type: 'markdown_rendered',
    markdown_rendered: { quote, origin: { artifact_id: identity.artifact_id, revision_id: identity.revision_id } },
  });
  expect(saved.threads[0].comments[0].body).toBe('New pinned Markdown context after Back.');
  expect((await feedbackSnapshot(request, zip, destination.revision_id)).threads).toEqual([]);
});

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
  await expect(page.getByRole('button', { name: 'Confirm context' })).toBeHidden();
  await expect(page.locator('#comment-body')).toHaveValue('Draft survives the panel toggle.');
  await page.getByLabel('HTML file').selectOption('index.html');
  await expect(page.locator('#projection-selection')).toContainText(quote);
  await selectStoredText(page, start, start + quote.length);
  await expect(page.locator('#selection-quote')).toHaveText(quote);
  const textLength = await page.locator('#projection-selection').evaluate(element => element.textContent.length);
  await selectStoredText(page, 0, textLength);
  await expect(page.locator('#selection-label')).toHaveText('Selection unavailable');
  await expect(page.getByRole('button', { name: 'Confirm context' })).toBeHidden();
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

  // Reopen the first page before sending a reply that belongs beyond it.
  await page.locator('.thread-button').first().click();
  await expect(page.locator('.comment-card')).toHaveCount(firstPageCount);
  await page.getByRole('textbox', { name: 'Comment', exact: true }).fill('Saved beyond the first page.');
  await page.getByRole('button', { name: 'Send', exact: true }).click();
  const sent = page.locator('#comment-list').getByText('Saved beyond the first page.', { exact: true });
  await expect(sent).toBeVisible();
  const moreReplies = page.getByRole('button', { name: 'Load more replies' });
  const firstPageReload = page.waitForResponse(response => {
    const url = new URL(response.url());
    return url.pathname.endsWith(`/threads/${firstThread}/comments`) &&
      response.request().method() === 'GET' && !url.searchParams.has('cursor');
  });
  await moreReplies.click();
  await firstPageReload;
  await expect(sent).toBeVisible();
  await moreReplies.click();
  await expect(page.locator('.comment-card')).toHaveCount(23);
  await expect(sent).toHaveCount(1);
});

test('obsolete reply continuations cannot release or change the current thread in either response order', async ({ page, request }) => {
  test.setTimeout(120000);
  const artifact = 'reply-ownership';
  const identity = await publish(request, artifact, 'POST', { 'index.html': '<p>Paging</p>' });
  const a = (await postFeedback(request, artifact, identity.revision_id, identity.artifact_id, 1, 'Thread A')).thread_id;
  const b = (await postFeedback(request, artifact, identity.revision_id, identity.artifact_id, 2, 'Thread B')).thread_id;
  for (let n = 1; n <= 20; n++) {
    await postFeedback(request, artifact, identity.revision_id, identity.artifact_id, 2 * n + 1, `A reply ${n} ${'x'.repeat(3500)}`, a);
    await postFeedback(request, artifact, identity.revision_id, identity.artifact_id, 2 * n + 2, `B reply ${n} ${'x'.repeat(3500)}`, b);
  }
  const base = `/api/v1/review/projects/${project}/artifacts/${artifact}/threads/`;
  for (const order of ['obsolete-first', 'current-first']) {
    await page.goto(latest(artifact));
    await page.getByRole('button', { name: 'Comments', exact: true }).click();
    const buttons = page.locator('.thread-button');
    await expect(buttons).toHaveCount(2);
    const heldA = deferred();
    const heldB = deferred();
    const releaseA = deferred();
    const releaseB = deferred();
    const settledA = deferred();
    const settledB = deferred();
    let bRequests = 0;
    const handler = async route => {
      const path = new URL(route.request().url()).pathname;
      if (path.includes(`/${a}/`)) {
        heldA.resolve();
        await releaseA.promise;
        await route.abort('failed');
        settledA.resolve();
      } else if (path.includes(`/${b}/`)) {
        bRequests++;
        heldB.resolve();
        await releaseB.promise;
        await route.continue();
        settledB.resolve();
      } else {
        await route.continue();
      }
    };
    await page.route(url => url.pathname.startsWith(base) && url.pathname.endsWith('/comments') && url.searchParams.has('cursor'), handler);
    await buttons.nth(0).click();
    const more = page.getByRole('button', { name: 'Load more replies' });
    await expect(more).toBeVisible();
    await more.click();
    await heldA.promise;
    await buttons.nth(1).click();
    await more.click();
    await heldB.promise;
    if (order === 'obsolete-first') {
      releaseA.resolve();
      await settledA.promise;
      await expect(more).toBeDisabled();
      await more.evaluate(node => node.click());
      expect(bRequests).toBe(1);
      releaseB.resolve();
      await settledB.promise;
    } else {
      releaseB.resolve();
      await settledB.promise;
      await expect(page.locator('.comment-card')).toHaveCount(21);
      releaseA.resolve();
      await settledA.promise;
    }
    await expect(page.locator('.comment-card')).toHaveCount(21);
    const rows = (await page.locator('.comment-card p').allTextContents()).map(text => text.split(' ').slice(0, 3).join(' '));
    expect(rows).toEqual(['Thread B', ...Array.from({ length: 20 }, (_, i) => `B reply ${i + 1}`)]);
    expect(bRequests).toBe(1);
    await page.unrouteAll({ behavior: 'wait' });
  }
  await page.goto(latest(artifact));
  await page.getByRole('button', { name: 'Comments', exact: true }).click();
  await page.locator('.thread-button').nth(1).click();
  const moreReplies = page.getByRole('button', { name: 'Load more replies' });
  let failedReply = false;
  await page.route(url => url.pathname.includes(`/${b}/comments`) && url.searchParams.has('cursor'), async route => {
    if (!failedReply) {
      failedReply = true;
      await route.abort('failed');
    } else await route.continue();
  });
  await moreReplies.click();
  await expect(page.locator('#comment-list')).toContainText('Comments could not be loaded');
  await expect(moreReplies).toBeEnabled();
  await moreReplies.click();
  await expect(page.locator('.comment-card')).toHaveCount(21);
  await expect(page.locator('.comments-load-error')).toHaveCount(0);
  expect(failedReply).toBe(true);
});

test('obsolete thread continuations cannot release a refreshed list or append duplicate rows', async ({ page, request }) => {
  test.setTimeout(120000);
  const artifact = 'thread-ownership';
  const identity = await publish(request, artifact, 'POST', { 'index.html': '<p>Paging</p>' });
  for (let n = 1; n <= 52; n++) {
    await postFeedback(request, artifact, identity.revision_id, identity.artifact_id, n, `Thread ${n}`);
  }
  const base = `/api/v1/review/projects/${project}/artifacts/${artifact}/threads`;
  for (const order of ['obsolete-first', 'current-first']) {
    await page.goto(latest(artifact));
    await page.getByRole('button', { name: 'Comments', exact: true }).click();
    await expect(page.locator('.thread-button')).toHaveCount(50);
    const heldA = deferred();
    const heldB = deferred();
    const releaseA = deferred();
    const releaseB = deferred();
    const settledA = deferred();
    const settledB = deferred();
    let requests = 0;
    await page.route(url => url.pathname === base && url.searchParams.has('cursor'), async route => {
      requests++;
      if (requests === 1) {
        heldA.resolve();
        await releaseA.promise;
        await route.abort('failed');
        settledA.resolve();
      } else {
        heldB.resolve();
        await releaseB.promise;
        await route.continue();
        settledB.resolve();
      }
    });
    const more = page.getByRole('button', { name: 'Load more threads' });
    await more.click();
    await heldA.promise;
    await page.getByRole('button', { name: 'Close', exact: true }).click();
    await page.getByRole('button', { name: 'Comments', exact: true }).click();
    await expect(page.locator('.thread-button')).toHaveCount(50);
    await more.click();
    await heldB.promise;
    if (order === 'obsolete-first') {
      releaseA.resolve();
      await settledA.promise;
      await expect(more).toBeDisabled();
      await more.evaluate(node => node.click());
      expect(requests).toBe(2);
      releaseB.resolve();
      await settledB.promise;
    } else {
      releaseB.resolve();
      await settledB.promise;
      await expect(page.locator('.thread-button')).toHaveCount(52);
      releaseA.resolve();
      await settledA.promise;
    }
    await expect(page.locator('.thread-button')).toHaveCount(52);
    expect(requests).toBe(2);
    await expect(more).toBeHidden();
    await page.unrouteAll({ behavior: 'wait' });
  }
  await page.goto(latest(artifact));
  await page.getByRole('button', { name: 'Comments', exact: true }).click();
  const moreThreads = page.getByRole('button', { name: 'Load more threads' });
  let failedThread = false;
  await page.route(url => url.pathname === base && url.searchParams.has('cursor'), async route => {
    if (!failedThread) {
      failedThread = true;
      await route.abort('failed');
    } else await route.continue();
  });
  await moreThreads.click();
  await expect(page.locator('#panel-status')).toContainText('Comments could not be loaded');
  await expect(moreThreads).toBeEnabled();
  await moreThreads.click();
  await expect(page.locator('.thread-button')).toHaveCount(52);
  expect(failedThread).toBe(true);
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
  await expect(page.locator('#selection-suggestion')).toBeHidden();
  await expect(page.locator('#comment-body')).toHaveValue('Keep this revision-only draft.');
  expect(await page.locator('#draft-origin').textContent()).toBe(firstDraftOrigin);
  const repeatedQuote = await selectChildText(child, '#repeat-two', 'all');
  expect(repeatedQuote).toBe('echo');
  await expect(page.locator('#selection-suggestion')).toBeHidden();
  expect(await page.locator('#comment-body').inputValue()).toBe('Keep this revision-only draft.');
  const generatedQuote = await selectChildText(child, '#generated', 'all');
  expect(generatedQuote).toBe('generated R1');
  await expect(page.locator('#selection-suggestion')).toBeHidden();
  await page.locator('#quote-input').fill(generatedQuote);
  await page.getByRole('button', { name: 'Review quote and destination' }).click();
  await expect(page.locator('#selection-quote')).toHaveText(generatedQuote);
  await page.getByRole('button', { name: 'Confirm context' }).click();
  await expect(page.locator('#draft-origin')).toContainText('Unverified quote');
  expect(await page.locator('#comment-body').inputValue()).toBe('');
  await page.locator('#comment-body').fill('Keep the supplied quote draft too.');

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
  await expect(page.locator('#selection-suggestion')).toBeHidden();
  expect(await page.locator('#navigation-suggestion').isVisible()).toBe(false);
  expect(await page.locator('#review-shell').getAttribute('data-revision-id')).toBe(r1.revision_id);
  expect(await page.locator('#comment-body').inputValue()).toBe('Keep the supplied quote draft too.');
  await child.evaluate(() => parent.postMessage({
    type: 'aidrop-review-selection',
    anchor: { type: 'live_hint', live_hint: { quote: 'Unique forged quote', path: '/outside/namespace/page.html' } },
  }, '*'));
  await expect(page.locator('#selection-suggestion')).toBeHidden();
  expect(await page.locator('#comment-body').inputValue()).toBe('Keep the supplied quote draft too.');
  expect(browserRequests.filter(item => item.method() === 'POST')).toHaveLength(0);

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
  await expect(page.getByRole('button', { name: 'Confirm context' })).toBeVisible();
  await page.waitForTimeout(100);
  await child.evaluate(() => parent.postMessage({ type: 'aidrop-review-selection-unavailable', reason: 'selection_too_large' }, '*'));
  await expect(page.locator('#selection-label')).toContainText('Trusted stored text selection');
  await expect(page.locator('#selection-quote')).toHaveText('Stored source quote café 😀.');
  await expect(page.getByRole('button', { name: 'Confirm context' })).toBeVisible();
  await page.getByRole('button', { name: 'Confirm context' }).click();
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
  await expect(page.locator('#feedback-status')).toContainText('Reply sent to');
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
  const quote = await selectChildText(child, '#unicode', 'unicode');
  await expect(page.locator('#selection-suggestion')).toBeHidden();
  await page.locator('#quote-input').fill(quote);
  await page.getByRole('button', { name: 'Review quote and destination' }).click();
  await expect(page.locator('#selection-suggestion')).toBeVisible();
  await page.getByRole('button', { name: 'Confirm context' }).click();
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

test('oversized supplied quote stays editable and cannot be confirmed', async ({ page, request }) => {
  const longText = 'x'.repeat(1600);
  const target = await publishMarkdown(request, 'selection-limit-target', '# Another artifact');
  await publish(request, 'selection-limit', 'POST', {
    'index.html': `<!doctype html><html><body><p id="short">Old usable quote.</p><p id="long">${longText}</p><a href="${latest('selection-limit-target')}">Another artifact</a></body></html>`,
  });
  await page.goto(latest('selection-limit'));
  await page.getByRole('button', { name: 'Comments' }).click();
  const frameElement = await page.locator('#artifact-frame').elementHandle();
  const child = await frameElement.contentFrame();
  await page.locator('#quote-input').fill('Old usable quote.');
  await page.getByRole('button', { name: 'Review quote and destination' }).click();
  await expect(page.locator('#selection-quote')).toHaveText('Old usable quote.');
  expect(await selectChildText(child, '#long', 'all')).toBe(longText);
  await expect(page.locator('#selection-quote')).toHaveText('Old usable quote.');
  await page.locator('#quote-input').fill(longText);
  await expect(page.locator('#selection-suggestion')).toBeHidden();
  await page.getByRole('button', { name: 'Review quote and destination' }).click();
  await expect(page.locator('#quote-input')).toHaveValue(longText);
  await expect(page.getByRole('button', { name: 'Confirm context' })).toBeHidden();
  await expect(page.locator('#quote-error')).toContainText('1,500 UTF-8 bytes');
  await expect(page.locator('#draft-section')).toBeHidden();

  await page.frameLocator('#artifact-frame').getByRole('link', { name: 'Another artifact' }).click();
  await page.getByRole('button', { name: 'Open linked artifact' }).click();
  await expect(page.locator('#review-shell')).toHaveAttribute('data-revision-id', target.revision_id);
  await page.goBack();
  const quote = page.getByRole('textbox', { name: 'Unverified quote' });
  await expect(quote).toHaveValue(longText);
  await expect(quote).toBeEditable();
  await expect.soft(quote).toHaveAccessibleDescription(/1,500 UTF-8 bytes/, { timeout: 1000 });
  await page.getByRole('button', { name: 'Review quote and destination' }).click();
  await expect(page.getByRole('button', { name: 'Confirm context' })).toBeHidden();
});

test('same-frame, outside-namespace, stale and replayed hints cannot change authoring or saved drafts', async ({ page, request }) => {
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
  await expect(page.locator('#selection-suggestion')).toBeHidden();
  await page.locator('#quote-input').fill(quote);
  await page.getByRole('button', { name: 'Review quote and destination' }).click();
  await expect(page.locator('#selection-quote')).toHaveText(quote);
  await page.getByRole('button', { name: 'Confirm context' }).click();
  await page.locator('#comment-body').fill('Keep the original uncertain draft.');
  const originalDraft = await draftPresentation(page);
  expect(originalDraft.origin).toContain('Unverified quote');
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
  await expect(page.locator('#selection-suggestion')).toBeHidden();
  expect(await draftPresentation(page)).toEqual(savedPresentation);
  expect(await feedbackSnapshot(request, 'origin-boundary', site.revision_id)).toEqual(savedBefore);
  expect(attempts).toEqual([savedRequest]);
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
  await expect(page.locator('#selection-suggestion')).toBeHidden();
  expect(await draftPresentation(page)).toEqual(savedPresentation);
  expect(await feedbackSnapshot(request, 'origin-boundary', site.revision_id)).toEqual(savedBefore);
  expect(attempts).toEqual([savedRequest]);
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
  const linkedChild = page.frameLocator('#artifact-frame');
  await expect(linkedChild.getByRole('heading', { name: 'Other R1' })).toBeVisible();
  expect(await linkedChild.locator('body').evaluate(() => location.pathname)).toBe(revision('origin-other', other.revision_id) + '/content/');

  const stale = {
    type: 'aidrop-review-selection',
    anchor: { type: 'live_hint', live_hint: { quote, path: `${revision('origin-boundary', site.revision_id)}/content/index.html` } },
    revision_id: site.revision_id,
    artifact_id: site.artifact_id,
  };
  await linkedChild.locator('body').evaluate((_, message) => parent.postMessage(message, '*'), stale);
  await expect(page.locator('#selection-suggestion')).toBeHidden();
  await expect(page.locator('#quote-input')).toBeEmpty();
  expect(await draftPresentation(page)).toEqual(savedPresentation);
  expect(await feedbackSnapshot(request, 'origin-boundary', site.revision_id)).toEqual(savedBefore);
  expect(attempts).toEqual([savedRequest]);

  await page.waitForTimeout(100);
  await linkedChild.locator('body').evaluate((_, message) => parent.postMessage(message, '*'), stale);
  await expect(page.locator('#selection-suggestion')).toBeHidden();
  expect(await draftPresentation(page)).toEqual(savedPresentation);
  expect(await feedbackSnapshot(request, 'origin-boundary', site.revision_id)).toEqual(savedBefore);
  expect(attempts).toEqual([savedRequest]);

  await page.getByRole('button', { name: 'Retry saved send' }).click();
  await expect(page.locator('#feedback-status')).toContainText('Comment sent');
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
  await page.getByRole('button', { name: 'Confirm context' }).click();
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
  await page.getByRole('button', { name: 'Confirm context' }).click();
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
  await page.getByRole('button', { name: 'Confirm context' }).click();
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
  await page.getByRole('button', { name: 'Confirm context' }).click();
  await expect(page.locator('#draft-origin')).toContainText('index.html');
  await page.locator('#comment-body').fill('Keyboard selected the stored source.');
  await page.getByRole('button', { name: 'Send' }).click();
  await expect(page.locator('#feedback-status')).toContainText('Comment sent to');

  const saved = await feedbackSnapshot(request, 'keyboard-source', identity.revision_id);
  expect(saved.summary).toMatchObject({ thread_count: 1, comment_count: 1 });
  expect(saved.threads[0].thread.context.anchor).toMatchObject({
    type: 'stored_projection',
    stored_projection: { file_path: 'index.html', quote: 'Keyboard source quote.' },
  });
});

test('stored ZIP selection survives keyboard focus transfer through Send', async ({ page, request }) => {
  const quote = 'Keyboard stored quote.';
  const body = 'Stored source keyboard review.';
  const identity = await publish(request, 'keyboard-stored-transfer', 'POST', {
    'index.html': `<!doctype html><html><body><p>${quote}</p></body></html>`,
  });
  await page.goto(latest('keyboard-stored-transfer'));
  await reachWithKeyboard(page, page.getByRole('button', { name: 'Comments' }));
  await page.keyboard.press('Enter');
  const summary = page.locator('#stored-source summary');
  await reachWithKeyboard(page, summary);
  await page.keyboard.press('Enter');
  const source = page.getByRole('textbox', { name: 'Read-only stored text from index.html' });
  await expect(source).toBeVisible();
  await reachWithKeyboard(page, source);
  await page.keyboard.press('Control+Home');
  await page.keyboard.press('Shift+End');
  await expect(page.locator('#selection-quote')).toHaveText(quote);
  await page.keyboard.press('Shift+Tab');
  await expect(source).not.toBeFocused();
  await expect(page.locator('#selection-quote')).toHaveText(quote);
  const confirm = page.getByRole('button', { name: 'Confirm context' });
  await expect(confirm).toBeVisible();
  await reachWithKeyboard(page, confirm, 'Shift+Tab');
  await page.keyboard.press('Enter');
  await expect(page.locator('#draft-origin')).toContainText('index.html');
  const composer = page.getByRole('textbox', { name: 'Comment', exact: true });
  await reachWithKeyboard(page, composer);
  await page.keyboard.type(body);
  await reachWithKeyboard(page, page.getByRole('button', { name: 'Send' }));
  await page.keyboard.press('Enter');
  await expect(page.locator('#feedback-status')).toContainText('Comment sent to');

  const saved = await feedbackSnapshot(request, 'keyboard-stored-transfer', identity.revision_id);
  expect(saved.threads).toHaveLength(1);
  expect(saved.threads[0].comments[0].body).toBe(body);
  expect(saved.threads[0].thread.revision_id).toBe(identity.revision_id);
  expect(saved.threads[0].thread.context.anchor).toMatchObject({
    type: 'stored_projection', stored_projection: { file_path: 'index.html', quote },
  });
});

test('Markdown source selection survives keyboard focus transfer through Send', async ({ page, request }) => {
  const quote = 'Keyboard Markdown source.';
  const body = 'Markdown source keyboard review.';
  const identity = await publishMarkdown(request, 'keyboard-markdown-transfer', quote);
  await page.goto(latest('keyboard-markdown-transfer'));
  await reachWithKeyboard(page, page.getByRole('button', { name: 'Comments' }));
  await page.keyboard.press('Enter');
  const frame = page.frameLocator('#artifact-frame');
  const summary = frame.getByText('View original Markdown source');
  await reachWithKeyboard(page, summary);
  await page.keyboard.press('Enter');
  const source = frame.getByRole('textbox', { name: 'Original Markdown source' });
  await reachWithKeyboard(page, source);
  await page.keyboard.press('Control+a');
  await expect(page.locator('#selection-quote')).toHaveText(quote);
  await page.keyboard.press('Shift+Tab');
  await expect(source).not.toBeFocused();
  await expect(page.locator('#selection-quote')).toHaveText(quote);
  const confirm = page.getByRole('button', { name: 'Confirm context' });
  await expect(confirm).toBeVisible();
  await reachWithKeyboard(page, confirm, 'Shift+Tab');
  await page.keyboard.press('Enter');
  await expect(page.locator('#draft-origin')).toContainText('Markdown source selection');
  const composer = page.getByRole('textbox', { name: 'Comment', exact: true });
  await reachWithKeyboard(page, composer);
  await page.keyboard.type(body);
  await reachWithKeyboard(page, page.getByRole('button', { name: 'Send' }));
  await page.keyboard.press('Enter');
  await expect(page.locator('#feedback-status')).toContainText('Comment sent to');

  const saved = await feedbackSnapshot(request, 'keyboard-markdown-transfer', identity.revision_id);
  expect(saved.threads).toHaveLength(1);
  expect(saved.threads[0].comments[0].body).toBe(body);
  expect(saved.threads[0].thread.revision_id).toBe(identity.revision_id);
  expect(saved.threads[0].thread.context.anchor).toMatchObject({
    type: 'markdown_source', markdown_source: { quote, start_byte: 0, end_byte: Buffer.byteLength(quote) },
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

for (const basis of ['quote', 'saved text']) {
  test(`P15 keeps an R1 ${basis} draft and discussion through delayed R2 and deliberate R3`, async ({ page, request }, testInfo) => {
    const artifact = basis === 'quote' ? 'p15-quote-switch' : 'p15-saved-switch';
    if (basis === 'quote') await page.setViewportSize({ width: 390, height: 844 });
    const first = reviewSite('R1');
    const r1 = await publish(request, artifact, 'POST', first);
    const original = await postFeedback(request, artifact, r1.revision_id, r1.artifact_id, 2001, 'Original R1 discussion');
    const second = reviewSite('R2');
    delete second['nested/index.html'];
    const r2 = await publish(request, artifact, 'PUT', second);
    const r1Path = revision(artifact, r1.revision_id) + '/preview/';
    const r2Path = revision(artifact, r2.revision_id) + '/preview/';
    const metaPath = `/_aidrop/meta/${project}/${artifact}`;
    const getButton = name => page.getByRole('button', { name, exact: true });
    const key = name => getButton(name).press('Enter');
    const preview = page.frameLocator('#artifact-frame');
    const assertViewed = async (version, identity) => {
      await expect(preview.getByRole('heading', { name: `Browse ${version}` })).toBeVisible();
      await expect(page.locator('#viewed-revision')).toHaveText(`Viewing revision ${identity.revision_id}`);
      await expect(page.locator('#revision-link')).toHaveAttribute('href', revision(artifact, identity.revision_id) + '/preview/');
      await expect(page.locator('#latest-link')).toHaveAttribute('href', latest(artifact));
    };

    await page.clock.install({ time: new Date('2026-01-01T00:00:00Z') });
    await page.clock.pauseAt(new Date('2026-01-01T00:01:00Z'));
    await page.goto(latest(artifact));
    await page.clock.runFor(1);
    await assertViewed('R2', r2);
    await expect(page.locator('#comments-panel')).toBeHidden();
    await expect(page.locator('#latest-revision')).toHaveText(`Latest observed ${r2.revision_id}`);
    await key('Comments');
    await key('Include other revisions');
    await page.locator(`[data-thread-id="${original.thread_id}"]`).press('Enter');
    await assertViewed('R1', r1);
    await expect(page.getByText('Original R1 discussion')).toBeVisible();
    await expect(page.locator('#thread-title')).toBeFocused();
    await page.clock.runFor(15_000);
    await expect(page.locator('#latest-revision')).toHaveText(`Latest observed ${r2.revision_id}`);
    await expect(page.locator('#revision-update')).toBeVisible();
    await key('Dismiss update notice');
    await expect(getButton('Open latest revision')).toBeFocused();
    await expect(page.locator('#revision-update')).toBeHidden();

    await page.getByLabel('Name for the next draft').fill('R1 Reviewer');
    await page.getByLabel('Kind for the next draft').selectOption('human');
    const authorId = await page.getByLabel('Local participant ID').inputValue();
    const quote = 'Supplied on R1 only.';
    let savedQuote;
    if (basis === 'quote') {
      await page.getByLabel('Unverified quote', { exact: true }).fill(quote);
      await key('Review quote and destination');
    } else {
      await page.getByText('Choose saved text', { exact: true }).press('Enter');
      const source = page.getByRole('textbox', { name: 'Read-only stored text from index.html' });
      await expect(source).toContainText('Browse R1');
      await source.press('Control+Home');
      await page.keyboard.press('Shift+End');
      savedQuote = await page.locator('#selection-quote').textContent();
      expect(savedQuote).toBe('Browse R1');
    }
    await key('Confirm context');
    const composer = page.getByRole('textbox', { name: 'Comment', exact: true });
    const body = `Feedback from the R1 ${basis} context.\nKeep this second line.`;
    await composer.fill(body);
    const draftId = await page.locator('.draft-button').getAttribute('data-draft-id');
    if (basis === 'quote') {
      await page.getByLabel('Unverified quote', { exact: true }).fill('Edited and still unconfirmed on R1.');
      await key('Review quote and destination');
    }
    await preview.getByRole('link', { name: 'Nested page' }).press('Enter');
    await expect(preview.getByRole('heading', { name: 'Nested page' })).toBeVisible();
    await key('Close');
    await reachWithKeyboard(page, getButton('Open latest revision'), 'Shift+Tab');
    await page.keyboard.press('Enter');
    await expect(getButton('Stay here')).toBeFocused();
    await key('Stay here');
    await expect(getButton('Open latest revision')).toBeFocused();
    await key('Open latest revision');
    await key('Finish here');
    await expect(basis === 'quote' ? page.getByLabel('Unverified quote', { exact: true }) : composer).toBeFocused();

    const held = deferred();
    const release = deferred();
    const previewRequested = deferred();
    const previewRelease = deferred();
    await page.route(r2Path, async route => {
      const response = await route.fetch();
      held.resolve();
      await release.promise;
      await route.fulfill({ response }).catch(() => {});
    });
    await page.route(revision(artifact, r2.revision_id) + '/content/', async route => {
      previewRequested.resolve();
      await previewRelease.promise;
      await route.continue();
    }, { times: 1 });
    try {
      await key('Open latest revision');
      await key('Keep work and switch');
      await held.promise;
      const r3 = await publish(request, artifact, 'PUT', reviewSite('R3'));
      const check = page.waitForResponse(response => new URL(response.url()).pathname === metaPath);
      await page.clock.fastForward(66_001);
      await check;
      await expect(page.locator('#latest-revision')).toHaveText(`Latest observed ${r3.revision_id}`);
      await expect(preview.getByRole('heading', { name: 'Nested page' })).toBeVisible();
      await expect(page.locator('#revision-link')).toHaveAttribute('href', r1Path);
      const departingFrame = await page.locator('#artifact-frame').elementHandle();
      release.resolve();
      await previewRequested.promise;
      await expect(page.locator('#revision-link')).toHaveAttribute('href', r2Path);
      expect(await departingFrame.evaluate(element => element.isConnected)).toBe(false);
      await departingFrame.dispose();
      previewRelease.resolve();
      await assertViewed('R2', r2);
      await expect(page.locator('#viewed-revision')).toBeFocused();
      await expect(page.locator('#latest-revision')).toHaveText(`Latest observed ${r3.revision_id}`);
      expect((await request.get(revision(artifact, r2.revision_id) + '/content/nested/')).status()).toBe(404);

      await key('Open latest revision');
      await assertViewed('R3', r3);
      if (basis === 'quote') {
        await expect(page.locator('#draft-origin')).toContainText(r1.revision_id);
        await expect(getButton('Send')).toBeDisabled();
        await key('Open draft revision');
        await assertViewed('R1', r1);
        await expect(page.getByLabel('Unverified quote', { exact: true })).toHaveValue('Edited and still unconfirmed on R1.');
        await expect(page.locator('#selection-quote')).toHaveText('Edited and still unconfirmed on R1.');
        await key('Confirm context');
        await key('Open latest revision');
        await key('Keep work and switch');
        await assertViewed('R3', r3);
      }
      await expect(page.locator('.draft-button')).toHaveAttribute('data-draft-id', draftId);
      await expect(composer).toHaveValue(body);
      await expect(page.locator('#draft-origin')).toContainText(r1.revision_id);
      await expect(page.locator('#draft-origin')).toContainText('R1 Reviewer (human)');
      if (basis === 'quote') {
        const [frameBox, panelBox] = await Promise.all([
          page.locator('#artifact-frame').boundingBox(),
          page.locator('#comments-panel').boundingBox(),
        ]);
        expect(panelBox.y).toBeGreaterThanOrEqual(frameBox.y + frameBox.height);
        await page.locator('#draft-origin').scrollIntoViewIfNeeded();
        await page.screenshot({ path: testInfo.outputPath('narrow-r3-r1-draft.png'), fullPage: true });
      }

      const sent = deferred();
      const sendRelease = deferred();
      await page.route(`**/_aidrop/review/projects/${project}/artifacts/${artifact}/feedback`, async route => {
        const response = await route.fetch();
        sent.resolve(route.request().postDataJSON());
        await sendRelease.promise;
        await route.fulfill({ response });
      });
      try {
        await key('Send');
        const intent = await sent.promise;
        expect(intent).toMatchObject({
          revision_id: r1.revision_id, artifact_id: r1.artifact_id,
          author_name: 'R1 Reviewer', author_kind: 'human', author_id: authorId, body,
        });
        expect(intent.operation_id).toMatch(/^[a-f0-9]{32}$/);
        if (basis === 'quote') expect(intent.anchor).toEqual({ type: 'live_hint', live_hint: { quote: 'Edited and still unconfirmed on R1.' } });
        else expect(intent.anchor.stored_projection).toMatchObject({ quote: savedQuote, file_path: 'index.html' });
        await key('Return to discussion');
        await assertViewed('R1', r1);
        await expect(page.locator('#thread-title')).toBeFocused();
        await expect(page.getByText('Original R1 discussion')).toBeVisible();
        sendRelease.resolve();
        await expect(page.locator('#feedback-status')).toContainText(`Comment sent to ${project}/${artifact} · ${r1.revision_id}`);
        await expect(page.locator('#thread-title')).toBeFocused();
        await expect(page.getByText('Original R1 discussion')).toBeVisible();
        const snapshot = await feedbackSnapshot(request, artifact, r1.revision_id);
        expect(snapshot.threads.flatMap(item => item.comments).map(comment => comment.body)).toEqual(['Original R1 discussion', body]);
        expect((await feedbackSnapshot(request, artifact, r3.revision_id)).threads).toEqual([]);
        await key('Open latest revision');
        if (basis === 'quote') await key('Keep work and switch');
        await assertViewed('R3', r3);
        await key('Return to discussion');
        await expect(page.getByText('Original R1 discussion')).toBeVisible();
      } finally {
        sendRelease.resolve();
      }
    } finally {
      release.resolve();
      previewRelease.resolve();
    }
  });
}

test('revision switching preserves work on stale and missing responses and discards only on success', async ({ page, context, request }) => {
  const artifact = 'p15-discard-after-load';
  const first = await publish(request, artifact, 'POST', reviewSite('R1'));
  const r1Path = revision(artifact, first.revision_id) + '/preview/';
  const second = await publish(request, artifact, 'PUT', reviewSite('R2'));
  const r2Path = revision(artifact, second.revision_id) + '/preview/';
  const original = await postFeedback(request, artifact, first.revision_id, first.artifact_id, 2002, 'Return here');
  const key = name => page.getByRole('button', { name, exact: true }).press('Enter');
  const composer = page.getByRole('textbox', { name: 'Comment', exact: true });
  const held = deferred();
  const release = deferred();

  await context.grantPermissions(['clipboard-read', 'clipboard-write']);
  await page.goto(r1Path);
  await expect(page.locator('#latest-revision')).toHaveText(`Latest observed ${second.revision_id}`);
  await key('Comments');
  await page.locator(`[data-thread-id="${original.thread_id}"]`).press('Enter');
  await key('Comment on this revision');
  await composer.fill('Discard only after loading a revision.');
  await key('Open latest revision');
  await key('Copy unsent text');
  await expect(page.locator('#revision-announcement')).toHaveText('Unsent text copied.');
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe('Discard only after loading a revision.');
  await page.route(r2Path, async route => {
    const response = await route.fetch();
    held.resolve();
    await release.promise;
    await route.fulfill({ response }).catch(() => {});
  });
  const responseReleased = deferred();
  page.on('requestfailed', outgoing => {
    if (new URL(outgoing.url()).pathname === r2Path) responseReleased.resolve();
  });
  try {
    await key('Discard unsent work and switch');
    await held.promise;
    await key('Return to discussion');
    await expect(page.getByText('Return here')).toBeVisible();
    release.resolve();
    await responseReleased.promise;
    await expect(page).toHaveURL(r1Path);
    await expect(composer).toHaveValue('Discard only after loading a revision.');
  } finally {
    release.resolve();
  }

  await page.unroute(r2Path);
  await page.route(r2Path, route => route.fulfill({ status: 404 }), { times: 1 });
  await key('Open latest revision');
  await key('Discard unsent work and switch');
  await expect(page.locator('#revision-announcement')).toContainText('unavailable (404)');
  await expect(page.locator('#revision-link')).toHaveAttribute('href', r1Path);
  await expect(composer).toHaveValue('Discard only after loading a revision.');

  await key('Open latest revision');
  await key('Discard unsent work and switch');
  await expect(page).toHaveURL(r2Path);
  await expect(page.locator('#draft-section')).toBeHidden();
  await expect(page.locator('.draft-button')).toHaveCount(0);
  expect((await feedbackSnapshot(request, artifact, first.revision_id)).summary.comment_count).toBe(1);
});

for (const entry of ['latest', 'discussion', 'draft']) {
  test(`P15 cancels a held pinned preview from ${entry} after observing deletion or replacement`, async ({ page, request }) => {
    const artifact = `p15-departed-${entry}`;
    const r1 = await publish(request, artifact, 'POST', reviewSite('R1'));
    const r2 = await publish(request, artifact, 'PUT', reviewSite('R2'));
    const target = entry === 'latest' ? r2 : r1;
    const origin = entry === 'latest' ? r1 : r2;
    const previewPath = record => revision(artifact, record.revision_id) + '/preview/';
    const button = name => page.getByRole('button', { name, exact: true });
    const composer = page.getByRole('textbox', { name: 'Comment', exact: true });
    const announcement = page.locator('#revision-announcement');
    const held = deferred();
    const release = deferred();
    const discarded = 'Keep this draft when the requested revision is gone.';

    await page.clock.install();
    if (entry !== 'latest') {
      const thread = await postFeedback(request, artifact, r1.revision_id, r1.artifact_id, 3000, 'Original R1 discussion');
      await page.goto(previewPath(r1));
      await button('Comments').click();
      await page.locator(`[data-thread-id="${thread.thread_id}"]`).click();
      await button('Comment on this revision').click();
      await composer.fill('Draft kept on R1.');
      await expect(button('Open latest revision')).toBeVisible();
      await button('Open latest revision').click();
      await button('Keep work and switch').click();
      await expect(page).toHaveURL(previewPath(r2));
    } else {
      await page.goto(previewPath(r1));
      await button('Comments').click();
    }
    if (entry !== 'draft') {
      await button('Comment on this revision').click();
      await composer.fill(discarded);
    }
    await page.route(previewPath(target), async route => {
      const response = await route.fetch();
      held.resolve(response.status());
      await release.promise;
      await route.fulfill({ response }).catch(() => {});
    });
    try {
      const action = { latest: 'Open latest revision', discussion: 'Return to discussion', draft: 'Open draft revision' };
      await button(action[entry]).click();
      if (entry !== 'draft') await button('Discard unsent work and switch').click();
      expect(await held.promise).toBe(200);
      expect((await request.delete(management(artifact), { headers: { authorization: `Bearer ${token}` } })).status()).toBe(204);
      if (entry === 'discussion') {
        const replacement = await publish(request, artifact, 'POST', reviewSite('Replacement'));
        expect(replacement.artifact_id).not.toBe(r1.artifact_id);
      }
      await page.clock.fastForward(67_000);
      await expect(page.locator('#latest-revision')).toContainText(entry === 'discussion' ? 'This artifact was replaced' : 'artifact unavailable');
      release.resolve();
      await expect(announcement).toContainText('Use the stable latest link to rediscover it.');
      await expect(page).toHaveURL(previewPath(origin));
      await expect(page.locator('#revision-link')).toHaveAttribute('href', previewPath(origin));
      await expect(composer).toHaveValue(entry === 'draft' ? 'Draft kept on R1.' : discarded);
      await expect(page.locator('.draft-button')).toHaveCount(entry === 'discussion' ? 2 : 1);
      await expect(page.frameLocator('#artifact-frame').getByRole('heading', { name: entry === 'latest' ? 'Browse R1' : 'Browse R2' })).toBeVisible();
      await expect(page.locator('#latest-link')).toHaveAttribute('href', latest(artifact));
    } finally {
      release.resolve();
    }
  });
}

test('P15 editing a quote during a held preview keeps the whole edit at its origin', async ({ page, request }) => {
  const artifact = 'p15-quote-resumed';
  const r1 = await publish(request, artifact, 'POST', reviewSite('R1'));
  const r2 = await publish(request, artifact, 'PUT', reviewSite('R2'));
  const r1Path = revision(artifact, r1.revision_id) + '/preview/';
  const r2Path = revision(artifact, r2.revision_id) + '/preview/';
  const held = deferred();
  const release = deferred();
  const button = name => page.getByRole('button', { name, exact: true });
  const quote = page.getByLabel('Unverified quote', { exact: true });
  await page.goto(r1Path);
  await button('Comments').click();
  await quote.fill('Initial R1 quote');
  await page.route(r2Path, async route => {
    const response = await route.fetch();
    held.resolve(response.status());
    await release.promise;
    await route.fulfill({ response }).catch(() => {});
  });
  const previewSettled = deferred();
  for (const event of ['requestfailed', 'requestfinished']) {
    page.on(event, outgoing => {
      if (new URL(outgoing.url()).pathname === r2Path) previewSettled.resolve();
    });
  }
  try {
    await button('Open latest revision').click();
    await button('Keep work and switch').click();
    expect(await held.promise).toBe(200);
    await quote.fill('edited R1 prefix');
    release.resolve();
    await previewSettled.promise;
    await page.keyboard.type(' and suffix');
    await expect(page.locator('#revision-announcement')).toContainText('Revision switch canceled');
    await expect(page).toHaveURL(r1Path);
    await expect(quote).toBeFocused();
    await expect(quote).toHaveValue('edited R1 prefix and suffix');
    await button('Review quote and destination').click();
    await expect(page.locator('#selection-quote')).toHaveText('edited R1 prefix and suffix');
    await button('Confirm context').click();
    await expect(page.locator('#draft-origin')).toContainText(r1.revision_id);
    await expect(page.locator('#draft-origin')).toContainText('edited R1 prefix and suffix');
  } finally {
    release.resolve();
  }
});

test('P15 return revalidates a paged discussion and ignores detail superseded by another selection', async ({ page, request }) => {
  const artifact = 'p15-discussion-return';
  const r1 = await publish(request, artifact, 'POST', reviewSite('R1'));
  const sibling = await postFeedback(request, artifact, r1.revision_id, r1.artifact_id, 3100, 'Different R1 discussion');
  for (let i = 1; i < 50; i++) {
    await postFeedback(request, artifact, r1.revision_id, r1.artifact_id, 3100 + i, `Earlier discussion ${i}`);
  }
  const original = await postFeedback(request, artifact, r1.revision_id, r1.artifact_id, 3150, 'Original paged R1 discussion');
  const r2 = await publish(request, artifact, 'PUT', reviewSite('R2'));
  const r1Path = revision(artifact, r1.revision_id) + '/preview/';
  const r2Path = revision(artifact, r2.revision_id) + '/preview/';
  const button = name => page.getByRole('button', { name, exact: true });
  const row = thread => page.locator(`[data-thread-id="${thread.thread_id}"]`);
  const title = page.locator('#thread-title');
  const detail = `/api/v1/review/projects/${project}/artifacts/${artifact}/threads/${original.thread_id}?revision_id=${r1.revision_id}`;

  async function moderate(action, version, state) {
    const response = await request.patch(`${management(artifact)}/feedback/threads/${original.thread_id}`, {
      headers: { authorization: `Bearer ${token}` },
      data: {
        artifact_id: r1.artifact_id, revision_id: r1.revision_id,
        operation_id: (3200 + version).toString(16).padStart(32, '0'),
        action, expected_version: version,
      },
    });
    expect(response.status()).toBe(200);
    expect((await response.json()).state).toBe(state);
  }

  await page.goto(r1Path);
  await button('Comments').click();
  await expect(page.locator('#more-threads')).toBeVisible();
  await expect(row(original)).toHaveCount(0);
  await page.locator('#more-threads').click();
  await row(original).click();
  await expect(page.getByText('Original paged R1 discussion')).toBeVisible();
  await button('Open latest revision').click();
  await expect(page).toHaveURL(r2Path);
  await moderate('resolve', 1, 'resolved');
  await button('Return to discussion').click();
  await expect(title).toHaveText('Revision comment · resolved');
  await expect(title).toBeFocused();
  await expect(page.getByText('Original paged R1 discussion')).toBeVisible();
  await expect(page.locator('#more-threads')).toBeVisible();
  await expect(row(original)).toHaveCount(0);

  await button('Open latest revision').click();
  await expect(page).toHaveURL(r2Path);
  await moderate('reopen', 2, 'open');
  await button('Return to discussion').click();
  await expect(title).toHaveText('Revision comment · open');
  await expect(page.getByText('Original paged R1 discussion')).toBeVisible();

  await moderate('resolve', 3, 'resolved');
  const held = deferred();
  const release = deferred();
  await page.route(detail, async route => {
    const response = await route.fetch();
    held.resolve(response.status());
    await release.promise;
    await route.fulfill({ response });
  }, { times: 1 });
  try {
    await button('Return to discussion').click();
    expect(await held.promise).toBe(200);
    await row(sibling).click();
    await expect(page.getByText('Different R1 discussion')).toBeVisible();
    const response = page.waitForResponse(item => item.url().endsWith(detail));
    release.resolve();
    expect(await (await response).finished()).toBeNull();
    await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
    await expect(title).toHaveText('Revision comment · open');
    await expect(page.getByText('Different R1 discussion')).toBeVisible();
    await expect(page.getByText('Original paged R1 discussion')).toHaveCount(0);
    await expect(row(sibling)).toBeFocused();
    await button('Reply').click();
    await expect(page.locator('#draft-origin')).toContainText(`Reply to ${sibling.thread_id.slice(0, 12)}`);
  } finally {
    release.resolve();
  }
});

test('P15 Back retires the announcement from a failed return to discussion', async ({ page, request }) => {
  const artifact = 'p15-back-announcement';
  const r1 = await publish(request, artifact, 'POST', reviewSite('R1'));
  const original = await postFeedback(request, artifact, r1.revision_id, r1.artifact_id, 3300, 'Back to R1');
  const r2 = await publish(request, artifact, 'PUT', reviewSite('R2'));
  const r1Path = revision(artifact, r1.revision_id) + '/preview/';
  const r2Path = revision(artifact, r2.revision_id) + '/preview/';
  const button = name => page.getByRole('button', { name, exact: true });
  const announcement = page.locator('#revision-announcement');
  const preview = page.frameLocator('#artifact-frame');

  await page.goto(r1Path);
  await button('Comments').click();
  await page.locator(`[data-thread-id="${original.thread_id}"]`).click();
  await button('Open latest revision').click();
  await expect(page).toHaveURL(r2Path);
  await expect(announcement).toContainText('Revision opened.');
  await page.route(r1Path, route => route.fulfill({ status: 503 }), { times: 1 });
  await button('Return to discussion').click();
  await expect(announcement).toHaveText(`The requested revision is unavailable (503). Still viewing revision ${r2.revision_id}.`);
  await expect(preview.getByRole('heading', { name: 'Browse R2' })).toBeVisible();

  await page.goBack();
  await expect(page).toHaveURL(r1Path);
  await expect(preview.getByRole('heading', { name: 'Browse R1' })).toBeVisible();
  await expect(page.locator('#viewed-revision')).toHaveText(`Viewing revision ${r1.revision_id}`);
  await expect(page.locator('#revision-link')).toHaveAttribute('href', r1Path);
  await expect(page.locator('#revision-update')).toBeVisible();
  await expect(announcement).not.toContainText('Still viewing revision');
});

test('P15 a linked artifact retires the previous artifact’s update announcement', async ({ page, request }) => {
  const artifact = 'p15-linked-announcement';
  const destination = artifact + '-target';
  const target = await publishMarkdown(request, destination, '# Linked destination');
  const r1 = await publishMarkdown(request, artifact, `[Linked artifact](${latest(destination)})`);
  const r2 = await publish(request, artifact, 'PUT', reviewSite('R2'));
  const announcement = page.locator('#revision-announcement');
  const notice = page.locator('#revision-update');
  await page.goto(revision(artifact, r1.revision_id) + '/preview/');
  await expect(notice).toBeVisible();
  await expect(announcement).toHaveText(`Newer revision available: ${r2.revision_id}.`);

  const preview = page.frameLocator('#artifact-frame');
  await preview.getByRole('link', { name: 'Linked artifact' }).click();
  await page.getByRole('button', { name: 'Open linked artifact' }).click();
  await expect(page).toHaveURL(latest(destination));
  await expect(preview.getByRole('heading', { name: 'Linked destination' })).toBeVisible();
  await expect(page.locator('#viewed-revision')).toHaveText(`Viewing revision ${target.revision_id}`);
  await expect(page.locator('#latest-revision')).toHaveText(`Latest observed ${target.revision_id}`);
  await expect(notice).toBeHidden();
  await expect(announcement).toBeEmpty();
});

test('P15 Back from a draft revision detaches the origin preview while the linked artifact loads', async ({ page, request }) => {
  const origin = 'p15-history-preview-origin';
  const linked = 'p15-history-preview-linked';
  const a = await publish(request, origin, 'POST', {
    'index.html': `<h1>Browse origin</h1><a href="${latest(linked)}">Linked artifact</a>`,
  });
  const b = await publish(request, linked, 'POST', reviewSite('linked artifact'));
  const aPath = revision(origin, a.revision_id);
  const bPath = revision(linked, b.revision_id);
  const preview = page.frameLocator('#artifact-frame');
  const button = name => page.getByRole('button', { name, exact: true });
  const body = page.getByRole('textbox', { name: 'Comment', exact: true });

  await page.goto(aPath + '/preview/');
  await button('Comments').click();
  await button('Comment on this revision').click();
  await body.fill('Keep the original draft');
  await preview.getByRole('link', { name: 'Linked artifact' }).click();
  await button('Open linked artifact').click();
  await expect(preview.getByRole('heading', { name: 'Browse linked artifact' })).toBeVisible();
  await button('Open draft revision').click();
  await expect(page).toHaveURL(aPath + '/preview/');
  const originHeading = preview.getByRole('heading', { name: 'Browse origin' });
  await expect(originHeading).toBeVisible();

  const entered = deferred();
  const release = deferred();
  await page.route(bPath + '/content/', async route => {
    entered.resolve();
    await release.promise;
    await route.continue();
  }, { times: 1 });
  const departingFrame = await page.locator('#artifact-frame').elementHandle();
  try {
    await page.goBack();
    await entered.promise;
    await expect(page).toHaveURL(latest(linked));
    await expect(page.locator('#viewed-revision')).toHaveText(`Viewing revision ${b.revision_id}`);
    await expect(page.locator('#revision-link')).toHaveAttribute('href', bPath + '/preview/');
    expect(await departingFrame.evaluate(element => element.isConnected)).toBe(false);
    await expect(body).toHaveValue('Keep the original draft');
    await expect(page.locator('#draft-origin')).toContainText(a.revision_id);
  } finally {
    release.resolve();
    await departingFrame.dispose();
  }
  await expect(preview.getByRole('heading', { name: 'Browse linked artifact' })).toBeVisible();
  await page.goForward();
  await expect(page).toHaveURL(aPath + '/preview/');
  await expect(originHeading).toBeVisible();
  await expect(body).toHaveValue('Keep the original draft');
});

test('P15 a stable link to the same artifact detaches R1 while the R2 preview loads', async ({ page, request }) => {
  const artifact = 'p15-linked-preview-revision';
  const r1 = await publish(request, artifact, 'POST', {
    'index.html': `<h1>Browse R1</h1><a href="${latest(artifact)}">Stable artifact link</a>`,
  });
  const r2 = await publish(request, artifact, 'PUT', reviewSite('R2'));
  const r2Path = revision(artifact, r2.revision_id);
  const entered = deferred();
  const release = deferred();
  await page.route(r2Path + '/content/', async route => {
    entered.resolve();
    await release.promise;
    await route.continue();
  }, { times: 1 });
  const preview = page.frameLocator('#artifact-frame');
  const button = name => page.getByRole('button', { name, exact: true });
  await page.goto(revision(artifact, r1.revision_id) + '/preview/');
  await button('Comments').click();
  await preview.getByRole('link', { name: 'Stable artifact link' }).click();
  const departingFrame = await page.locator('#artifact-frame').elementHandle();
  try {
    await button('Open linked artifact').click();
    await entered.promise;
    await expect(page.locator('#viewed-revision')).toHaveText(`Viewing revision ${r2.revision_id}`);
    await expect(page.locator('#revision-link')).toHaveAttribute('href', r2Path + '/preview/');
    expect(await departingFrame.evaluate(element => element.isConnected)).toBe(false);
  } finally {
    release.resolve();
    await departingFrame.dispose();
  }
  const heading = preview.getByRole('heading', { name: 'Browse R2' });
  await expect(heading).toBeVisible();
  await page.getByRole('textbox', { name: 'Unverified quote' }).fill(await heading.innerText());
  await button('Review quote and destination').click();
  await button('Confirm context').click();
  await expect(page.locator('#draft-origin')).toContainText(r2.revision_id);
  await page.getByRole('textbox', { name: 'Comment', exact: true }).fill('Feedback on the displayed preview');
  await button('Send').click();
  await expect(page.locator('#feedback-status')).toContainText(`Comment sent to ${project}/${artifact} · ${r2.revision_id}`);
  const saved = await feedbackSnapshot(request, artifact, r2.revision_id);
  expect(saved.threads[0].thread.context.anchor).toMatchObject({ type: 'live_hint', live_hint: { quote: 'Browse R2' } });
  expect((await feedbackSnapshot(request, artifact, r1.revision_id)).threads).toHaveLength(0);
});

for (const listFirst of [true, false]) {
  test(`P15 reconciles discussion row and detail with the old page arriving ${listFirst ? 'first' : 'last'}`, async ({ page, request }) => {
    const artifact = `p15-discussion-page-${listFirst ? 'first' : 'last'}`;
    const r1 = await publish(request, artifact, 'POST', reviewSite('R1'));
    const original = await postFeedback(request, artifact, r1.revision_id, r1.artifact_id, 3400, 'Discussion to revalidate');
    const r2 = await publish(request, artifact, 'PUT', reviewSite('R2'));
    const r1Path = revision(artifact, r1.revision_id) + '/preview/';
    const r2Path = revision(artifact, r2.revision_id) + '/preview/';
    const button = name => page.getByRole('button', { name, exact: true });
    const row = page.locator(`[data-thread-id="${original.thread_id}"]`);
    const title = page.locator('#thread-title');
    const threadList = `/api/v1/review/projects/${project}/artifacts/${artifact}/threads?limit=50&revision_id=${r1.revision_id}`;

    async function moderate(action, version, state) {
      const response = await request.patch(`${management(artifact)}/feedback/threads/${original.thread_id}`, {
        headers: { authorization: `Bearer ${token}` },
        data: {
          artifact_id: r1.artifact_id, revision_id: r1.revision_id,
          operation_id: (3410 + version).toString(16).padStart(32, '0'),
          action, expected_version: version,
        },
      });
      expect(response.status()).toBe(200);
      expect((await response.json()).state).toBe(state);
    }

    await page.goto(r1Path);
    await button('Comments').click();
    await row.click();
    await expect(title).toHaveText('Revision comment · open');
    await button('Open latest revision').click();
    await expect(page).toHaveURL(r2Path);

    const held = deferred();
    const release = deferred();
    await page.route(threadList, async route => {
      const response = await route.fetch();
      const payload = await response.json();
      held.resolve(payload.threads[0].thread.state);
      await release.promise;
      await route.fulfill({ response });
    }, { times: 1 });
    try {
      await button('Return to discussion').click();
      expect(await held.promise).toBe('open');
      await expect(title).toHaveText('Revision comment · open');
      await moderate('resolve', 1, 'resolved');
      if (listFirst) {
        release.resolve();
        await expect(row).toContainText('open · 1 comments');
      }
      await button('Return to discussion').click();
      await expect(title).toHaveText('Revision comment · resolved');
      await expect(title).toBeFocused();
      if (!listFirst) {
        await expect(row).toHaveCount(0);
        release.resolve();
      }
      await expect(row).toContainText('resolved · 1 comments');
      await row.click();
      await expect(title).toHaveText('Revision comment · resolved');
      await expect(page.getByText('Discussion to revalidate')).toBeVisible();

      await moderate('reopen', 2, 'open');
      await button('Return to discussion').click();
      await expect(row).toContainText('open · 1 comments');
      await row.click();
      await expect(title).toHaveText('Revision comment · open');
      await button('Reply').click();
      await expect(page.locator('#draft-origin')).toContainText(`Reply to ${original.thread_id.slice(0, 12)}`);
    } finally {
      release.resolve();
    }
  });
}

for (const returnToDiscussion of [false, true]) {
  test(`P15 restores file choices without replacing a pending saved selection on ${returnToDiscussion ? 'discussion return' : 'Back'}`, async ({ page, request }) => {
    const artifact = `p15-restored-file-choices-${returnToDiscussion ? 'discussion' : 'back'}`;
    const r1 = await publish(request, artifact, 'POST', reviewSite('R1'));
    const original = returnToDiscussion
      ? await postFeedback(request, artifact, r1.revision_id, r1.artifact_id, 3400, 'Return to this discussion')
      : null;
    const r2 = await publish(request, artifact, 'PUT', reviewSite('R2'));
    const r1Path = revision(artifact, r1.revision_id) + '/preview/';
    const button = name => page.getByRole('button', { name, exact: true });
    const source = page.getByRole('textbox', { name: 'Read-only stored text from index.html' });
    const savedText = page.locator('#selection-quote');
    await page.goto(r1Path);
    await button('Comments').click();
    if (original) await page.locator(`[data-thread-id="${original.thread_id}"]`).click();
    await page.getByText('Choose saved text', { exact: true }).press('Enter');
    await expect(source).toContainText('Browse R1');
    await source.press('Control+Home');
    await page.keyboard.press('Shift+End');
    await expect(savedText).toHaveText('Browse R1');
    if (original) await page.locator('#close-panel').click();
    await button('Open latest revision').click();
    await button('Keep work and switch').click();
    await expect(page).toHaveURL(revision(artifact, r2.revision_id) + '/preview/');
    if (original) {
      await expect(page.locator('#comments-panel')).toBeHidden();
      await button('Return to discussion').click();
      await expect(page.getByText('Return to this discussion')).toBeVisible();
    } else {
      await page.goBack();
    }
    await expect(page).toHaveURL(r1Path);
    await expect(page.locator('#stored-source')).toHaveJSProperty('open', true);
    await expect(savedText).toHaveText('Browse R1');
    await expect(page.locator('#source-file option[value="index.html"]')).toHaveCount(1);
    await button('Confirm context').click();
    await expect(page.locator('#draft-origin')).toContainText(r1.revision_id);
    await page.getByRole('textbox', { name: 'Comment', exact: true }).fill('Feedback from restored saved text');
    await button('Send').click();
    await expect(page.locator('#feedback-status')).toContainText(`Comment sent to ${project}/${artifact} · ${r1.revision_id}`);
    const saved = await feedbackSnapshot(request, artifact, r1.revision_id);
    const sent = saved.threads.find(item => item.thread.context.anchor.type === 'stored_projection');
    expect(sent.thread.context.anchor.stored_projection.quote).toBe('Browse R1');

    await button('Load stored text').click();
    await expect(source).toContainText('Browse R1');
  });
}

test('P15 the URL and base warning follows the loaded format through browser history', async ({ page, request }) => {
  const artifact = 'p15-revision-format';
  const r1 = await publishMarkdown(request, artifact, '# Markdown R1');
  const r2 = await publish(request, artifact, 'PUT', reviewSite('R2'));
  const r1Path = revision(artifact, r1.revision_id) + '/preview/';
  const r2Path = revision(artifact, r2.revision_id) + '/preview/';
  const warning = page.locator('.revision-notice');
  await page.goto(r1Path);
  await expect(warning).toBeHidden();
  await page.getByRole('button', { name: 'Open latest revision', exact: true }).click();
  await expect(page).toHaveURL(r2Path);
  await expect(warning).toBeVisible();
  await expect(warning).toContainText('Relative site URLs stay in this revision.');
  await expect(warning).toContainText('HTML base URLs are disabled.');
  await page.goBack();
  await expect(page).toHaveURL(r1Path);
  await expect(warning).toBeHidden();
});

test('a late metadata snapshot cannot present an older revision as newer', async ({ page, request }) => {
  const artifact = 'p15-stale-observation';
  const r1 = await publish(request, artifact, 'POST', reviewSite('R1'));
  const metadataPath = `/_aidrop/meta/${project}/${artifact}`;
  const held = deferred();
  const release = deferred();
  await page.route(metadataPath, async route => {
    const response = await route.fetch();
    held.resolve();
    await release.promise;
    await route.fulfill({ response });
  }, { times: 1 });
  await page.clock.install({ time: new Date('2026-01-01T00:00:00Z') });
  await page.clock.pauseAt(new Date('2026-01-01T00:01:00Z'));
  await page.goto(latest(artifact));
  await page.clock.runFor(1);
  try {
    await held.promise;
    const r2 = await publish(request, artifact, 'PUT', reviewSite('R2'));
    const thread = await postFeedback(request, artifact, r2.revision_id, r2.artifact_id, 2003, 'Discussion published after the check');
    await page.getByRole('button', { name: 'Comments', exact: true }).press('Enter');
    await page.getByRole('button', { name: 'Include other revisions', exact: true }).press('Enter');
    await page.locator(`[data-thread-id="${thread.thread_id}"]`).press('Enter');
    await expect(page.frameLocator('#artifact-frame').getByRole('heading', { name: 'Browse R2' })).toBeVisible();
    await expect(page.locator('#thread-title')).toBeFocused();
    release.resolve();
    await expect(page.locator('#latest-revision')).toHaveText(`Latest unknown · last observed ${r1.revision_id}`);
    await expect(page.locator('#revision-update')).toBeHidden();
    await expect(page.locator('#thread-title')).toBeFocused();
    await page.evaluate(() => window.dispatchEvent(new Event('focus')));
    await page.clock.runFor(15_000);
    await expect(page.locator('#latest-revision')).toHaveText(`Latest observed ${r2.revision_id}`);
    await expect(page.locator('#revision-link')).toHaveAttribute('href', revision(artifact, r2.revision_id) + '/preview/');
  } finally {
    release.resolve();
  }
});
