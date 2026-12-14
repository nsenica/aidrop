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
  await expect(page.locator('#projection-text')).toContainText('Alternate stored source text.');
  releaseIndexProjection();
  await delayedIndexResponse;
  await expect(page.locator('#projection-text')).toContainText('Alternate stored source text.');
  await expect(page.locator('#projection-meta')).toContainText('race.html');
  await page.getByLabel('HTML file').selectOption('index.html');
  await expect(page.locator('#projection-text')).toContainText('Stored source quote café 😀.');
  await page.getByLabel('Name for the next draft').fill('Reviewer Two');
  await page.getByLabel('Kind for the next draft').selectOption('human');
  await page.locator('#projection-text p').filter({ hasText: 'Stored source quote' }).evaluate(element => {
    const range = document.createRange();
    range.selectNodeContents(element);
    const selection = window.getSelection();
    selection.removeAllRanges();
    selection.addRange(range);
    element.parentElement.dispatchEvent(new MouseEvent('mouseup', { bubbles: true }));
  });
  await expect(page.locator('#selection-suggestion')).toBeVisible();
  await expect(page.locator('#selection-label')).toContainText('Trusted stored text selection');
  await expect(page.locator('#selection-details')).toContainText(r1.revision_id.slice(0, 12));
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
      await route.fulfill({ status: 503, contentType: 'application/json', body: JSON.stringify({
        code: 'feedback_outcome_uncertain', message: 'retry the saved request with the same operation ID',
      }) });
      return;
    }
    await route.continue();
  });
  await page.getByRole('button', { name: 'Send' }).click();
  await expect(page.locator('#retry-status')).toContainText('result is uncertain');
  await page.locator('#comment-body').fill('Newer edit remains after the saved send.');
  await expect(page.getByRole('button', { name: 'Retry saved send' })).toBeVisible();
  await page.getByRole('button', { name: 'Retry saved send' }).click();
  await expect(page.locator('#retry-status')).toContainText('Newer edits remain');
  expect(apiRequests).toHaveLength(2);
  expect(apiRequests[0]).toEqual(apiRequests[1]);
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
  const originalURL = page.url();
  await frame.getByRole('link', { name: 'Other artifact' }).click();
  await expect(page.locator('#navigation-suggestion')).toBeVisible();
  expect(page.url()).toBe(originalURL);
  await expect(page.locator('#comment-body')).toHaveValue('Newer edit remains after the saved send.');
  await page.getByRole('button', { name: 'Open linked artifact' }).click();
  await expect(page.locator('#review-shell')).toHaveAttribute('data-artifact', 'other');
  expect(new URL(page.url()).pathname).toBe(latest('other'));
  await expect(page.locator('#artifact-frame')).toHaveAttribute('src', revision('other', other.revision_id) + '/content/');
  await expect(page.locator('#comment-body')).toHaveValue('Newer edit remains after the saved send.');
  expect(await page.locator('#draft-origin').textContent()).toBe(dirtyOrigin);
  expect(await page.evaluate(() => history.state)).toEqual({ reviewShell: true });
  for (let step = 0; step < 4 && page.url() !== originalURL; step += 1) {
    await page.evaluate(() => history.back());
    await page.waitForTimeout(100);
  }
  await expect(page).toHaveURL(originalURL);
  await expect(page.locator('#review-shell')).toHaveAttribute('data-artifact', 'site');
  await expect(page.locator('#review-shell')).toHaveAttribute('data-revision-id', updated.revision_id);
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
  await expect(page.locator('#projection-text')).toContainText('Stored strict source.');
  await expect(page.locator('#projection-meta')).toContainText('strict.html');
  await page.locator('#projection-text p').last().evaluate(element => {
    const range = document.createRange();
    range.selectNodeContents(element);
    const selection = window.getSelection();
    selection.removeAllRanges();
    selection.addRange(range);
    element.parentElement.dispatchEvent(new MouseEvent('mouseup', { bubbles: true }));
  });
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
