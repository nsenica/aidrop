const {test, expect} = require('playwright/test');
const {makeZip} = require('./fixtures');

async function publish(request, slug, fixture) {
  const response = await request.post('/api/v1/projects/native-review/artifacts/' + slug, {
    headers: {authorization: 'Bearer aidrop-browser-suite-token', 'content-type': 'application/zip'},
    data: makeZip({'index.html': fixture}),
  });
  expect(response.status()).toBe(201);
  return response.json();
}

async function open(page, slug) {
  await page.goto('/p/native-review/' + slug + '/');
  await page.getByRole('button', {name:'Comments'}).click();
  return page.frameLocator('#artifact-frame');
}

test('publisher application state coexists with native live quotes and cross-artifact links', async ({page, request}, testInfo) => {
  const target = 'destination-' + testInfo.repeatEachIndex;
  const slug = 'state-' + testInfo.repeatEachIndex;
  await publish(request, target, '<p>Destination.</p>');
  await publish(request, slug, `<!doctype html><meta charset="utf-8"><p id="quote">Example live quote.</p>
    <a id="link" href="/p/native-review/${target}/">Open destination</a>
    <script>const reviewTimer = 15; document.body.dataset.appTimer = String(reviewTimer);</script>`);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  const child = await open(page, slug);
  await expect(child.locator('body')).toHaveAttribute('data-app-timer', '15');
  const paragraph = child.locator('#quote');
  await paragraph.dblclick({position:{x:12,y:8}});
  expect(await paragraph.evaluate(() => getSelection().toString())).toBe('Example');
  await expect(page.locator('#selection-quote')).toHaveText('Example');
  await expect(page.getByRole('button', {name:'Use this selection'})).toBeVisible();
  await page.locator('#dismiss-selection').click();
  await paragraph.dblclick({position:{x:12,y:8}});
  await expect(page.locator('#selection-quote')).toHaveText('Example');
  await child.locator('#link').click();
  const navigation = page.locator('#navigation-label');
  await expect(navigation).toContainText('/p/native-review/' + target + '/', {timeout: 2000});
  expect(errors).toEqual([]);
});

test('native gesture reaches a terminal quote when a publisher widget handles mouse release', async ({page, request}, testInfo) => {
  const slug = 'widget-' + testInfo.repeatEachIndex;
  await publish(request, slug, `<!doctype html><meta charset="utf-8"><p id="quote">Example live quote.</p>
    <script>document.getElementById('quote').addEventListener('mouseup', event => event.stopPropagation());</script>`);
  const child = await open(page, slug);
  const paragraph = child.locator('#quote');
  await paragraph.dblclick({position:{x:12,y:8}});
  expect(await paragraph.evaluate(() => getSelection().toString())).toBe('Example');
  await expect(page.locator('#selection-quote')).toHaveText('Example', {timeout: 2000});
  await expect(page.getByRole('button', {name:'Use this selection'})).toBeVisible();
});

test('interactive ZIP preserves native quote, draft, and explicit saved provenance', async ({page, request}, testInfo) => {
  const slug = 'interactive-' + testInfo.repeatEachIndex;
  const target = 'interactive-target-' + testInfo.repeatEachIndex;
  await publish(request, target, '<p>Linked artifact.</p>');
  const response = await request.post('/api/v1/projects/native-review/artifacts/' + slug, {
    headers: {authorization: 'Bearer aidrop-browser-suite-token', 'content-type': 'application/zip'},
    data: makeZip({
      'index.html': `<!doctype html><meta charset="utf-8"><p id="quote">café <em>😀 inline</em> phrase.</p>
        <p id="repeat">echo echo</p><p id="generated"></p>
        <a id="nested" href="nested/">Nested page</a>
        <a id="linked" href="/p/native-review/${target}/">Linked artifact</a>
        <script>const reviewTimer = 15; document.getElementById('quote').addEventListener('mouseup', event => event.stopPropagation());</script>
        <script type="module" src="./generated.mjs"></script>`,
      'generated.mjs': `document.getElementById('generated').textContent = 'Generated text';`,
      'nested/index.html': '<p id="nested-text">Nested page text.</p>',
    }),
  });
  expect(response.status()).toBe(201);
  const identity = await response.json();
  const child = await open(page, slug);
  await expect(child.locator('#generated')).toHaveText('Generated text');
  const paragraph = child.locator('#quote');
  const outer = await paragraph.boundingBox();
  const inner = await child.locator('#quote em').boundingBox();
  await page.mouse.move(outer.x + 1, outer.y + outer.height / 2);
  await page.mouse.down();
  await page.mouse.move(inner.x + inner.width + 2, inner.y + inner.height / 2, {steps: 12});
  await expect(page.getByRole('button', {name:'Use this selection'})).toBeHidden();
  await page.mouse.up();
  const quote = await paragraph.evaluate(() => String(getSelection()));
  expect(quote).toBe('café 😀 inline');
  await expect(page.locator('#selection-quote')).toHaveText(quote);
  await page.getByRole('button', {name:'Use this selection'}).click();
  await page.getByRole('textbox', {name:'Comment', exact:true}).fill('Context from interactive ZIP.');
  await child.locator('#linked').click();
  await expect(page.locator('#navigation-label')).toContainText('/p/native-review/' + target + '/');
  await expect(page.getByRole('textbox', {name:'Comment', exact:true})).toHaveValue('Context from interactive ZIP.');
  await page.getByRole('button', {name:'Open linked artifact'}).click();
  await expect(page.locator('#review-shell')).toHaveAttribute('data-artifact', target);
  await expect(page.getByRole('textbox', {name:'Comment', exact:true})).toHaveValue('Context from interactive ZIP.');
  await page.getByRole('button', {name:'Send', exact:true}).click();
  await expect(page.locator('#retry-status')).toContainText('Comment sent.');
  const saved = await request.get(`/api/v1/review/projects/native-review/artifacts/${slug}/threads?revision_id=${identity.revision_id}`);
  expect(saved.status()).toBe(200);
  const {threads} = await saved.json();
  expect(threads).toHaveLength(1);
  expect(threads[0].thread.context).toMatchObject({
    live_page_verified: false, verification_status: 'unverified',
    anchor: {type: 'live_hint', live_hint: {quote}},
  });
  const comments = await request.get(`/api/v1/review/projects/native-review/artifacts/${slug}/threads/${threads[0].thread.thread_id}/comments?revision_id=${identity.revision_id}`);
  expect(comments.status()).toBe(200);
  expect((await comments.json()).comments[0].body).toBe('Context from interactive ZIP.');
});

test('empty and interrupted live gestures retire the prior quote with a fallback', async ({page, request}, testInfo) => {
  const slug = 'terminal-' + testInfo.repeatEachIndex;
  await publish(request, slug, '<!doctype html><meta charset="utf-8"><p id="quote">Example live quote.</p><button id="empty">Widget</button>');
  const child = await open(page, slug);
  const paragraph = child.locator('#quote');
  await paragraph.dblclick({position:{x:12,y:8}});
  await expect(page.locator('#selection-quote')).toHaveText('Example');
  await child.locator('#empty').click();
  await expect(page.locator('#selection-quote')).toHaveText('Example');
  await paragraph.click({position:{x:120,y:8}});
  await expect(page.getByRole('button', {name:'Use this selection'})).toBeHidden();
  await expect(page.locator('#selection-details')).toContainText('did not complete');
  await paragraph.dblclick({position:{x:12,y:8}});
  await expect(page.locator('#selection-quote')).toHaveText('Example');
  const rect = await paragraph.boundingBox();
  await page.mouse.move(rect.x + 3, rect.y + rect.height / 2);
  await page.mouse.down();
  await paragraph.evaluate(() => window.dispatchEvent(new Event('blur')));
  await page.mouse.up();
  await expect(page.getByRole('button', {name:'Use this selection'})).toBeHidden();
  await expect(page.locator('#selection-details')).toContainText('did not complete');
});

test('keyboard live selection survives focus transfer to trusted confirmation', async ({page, request}, testInfo) => {
  const slug = 'keyboard-live-' + testInfo.repeatEachIndex;
  const quote = 'Keyboard live phrase.';
  const identity = await publish(request, slug, `<!doctype html><meta charset="utf-8"><div id="editable" contenteditable="true" tabindex="0">${quote}</div>`);
  const child = await open(page, slug);
  await child.locator('#editable').focus();
  await page.keyboard.press('Control+a');
  await expect(page.locator('#selection-quote')).toHaveText(quote);
  await page.keyboard.press('Tab');
  await expect(page.locator('#selection-quote')).toHaveText(quote);
  const confirm = page.getByRole('button', {name:'Use this selection'});
  await confirm.focus();
  await page.keyboard.press('Enter');
  await page.getByRole('textbox', {name:'Comment', exact:true}).fill('Keyboard live review.');
  await page.getByRole('button', {name:'Send', exact:true}).click();
  await expect(page.locator('#retry-status')).toContainText('Comment sent.');
  const saved = await request.get(`/api/v1/review/projects/native-review/artifacts/${slug}/threads?revision_id=${identity.revision_id}`);
  expect(saved.status()).toBe(200);
  expect((await saved.json()).threads[0].thread.context.anchor).toMatchObject({type:'live_hint', live_hint:{quote}});
});

test('native drag released over the trusted shell always settles', async ({page, request}, testInfo) => {
  const slug = 'cross-frame-' + testInfo.repeatEachIndex;
  await publish(request, slug, '<!doctype html><meta charset=utf-8><p id=quote>Example live quote.</p>');
  const child = await open(page, slug);
  const paragraph = await child.locator('#quote').boundingBox();
  const panel = await page.locator('#comments-panel').boundingBox();
  await page.mouse.move(paragraph.x + 1, paragraph.y + paragraph.height / 2);
  await page.mouse.down();
  await page.mouse.move(panel.x + 30, paragraph.y + paragraph.height / 2, {steps: 10});
  await page.mouse.up();
  const details = page.locator('#selection-details');
  await expect(details).not.toContainText('Selection in progress', {timeout: 2000});
});
