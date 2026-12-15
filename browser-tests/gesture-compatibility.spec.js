const {test, expect} = require('playwright/test');
const {makeZip} = require('./fixtures');

async function publish(request, slug, files) {
  const response = await request.post('/api/v1/projects/native-review/artifacts/' + slug, {
    headers: {authorization: 'Bearer aidrop-browser-suite-token', 'content-type': 'application/zip'},
    data: makeZip(files),
  });
  expect(response.status()).toBe(201);
  return response.json();
}

test('ZIP browsing, copy and publisher widgets cannot author a quote', async ({page, request}) => {
  const target = await publish(request, 'destination', {'index.html': '<p>Destination.</p>'});
  const site = await publish(request, 'browse-only', {
    'index.html': '<!doctype html><meta charset="utf-8"><p id="quote">café <em>😀 inline</em> phrase.</p><button id="widget">Widget</button><p id="generated"></p><a id="nested" href="nested/">Nested page</a><a id="linked" href="/p/native-review/destination/">Linked artifact</a><script>const reviewTimer = 15; document.getElementById("widget").onclick = () => document.body.dataset.widget = String(reviewTimer);</script><script type="module" src="./generated.mjs"></script>',
    'generated.mjs': 'document.getElementById("generated").textContent = "Generated text";',
    'nested/index.html': '<p id="nested-text">Nested page text.</p><a href="../">Back</a>',
  });
  const derived = await request.get('/_aidrop/revisions/native-review/browse-only/' + site.revision_id + '/content/');
  expect(derived.status()).toBe(200);
  const derivedHTML = await derived.text();
  expect(derivedHTML).not.toContain('selectionchange');
  expect(derivedHTML).not.toContain('getSelection');
  await page.goto('/p/native-review/browse-only/');
  await page.getByRole('button', {name:'Comments'}).click();
  const child = page.frameLocator('#artifact-frame');
  await expect(child.locator('#generated')).toHaveText('Generated text');
  await child.locator('#widget').click();
  await expect(child.locator('body')).toHaveAttribute('data-widget', '15');
  const paragraph = child.locator('#quote');
  await paragraph.dblclick({position:{x:12,y:8}});
  expect(await paragraph.evaluate(() => getSelection().toString())).toBe('café');
  await page.keyboard.press('Control+c');
  await expect(page.locator('#selection-suggestion')).toBeHidden();
  await expect(page.locator('#quote-input')).toBeEmpty();
  await child.locator('#nested').click();
  await expect(child.locator('#nested-text')).toHaveText('Nested page text.');
  await expect(page.locator('#quote-input')).toBeEmpty();
  await child.getByRole('link',{name:'Back'}).click();
  await child.locator('#linked').click();
  await expect(page.locator('#navigation-label')).toContainText('/p/native-review/destination/');
  await expect(page.locator('#selection-suggestion')).toBeHidden();
  await expect(page.locator('#review-shell')).toHaveAttribute('data-revision-id', site.revision_id);
  expect(target.revision_id).not.toBe(site.revision_id);
});

test('deliberate quote preserves origin, requires reconfirmation and persists unverified', async ({page, request}) => {
  const site = await publish(request, 'manual-origin', {'index.html':'<p>First.</p><a href="/p/native-review/destination/">Next</a>'});
  await page.goto('/p/native-review/manual-origin/');
  await page.getByRole('button',{name:'Comments'}).click();
  const input = page.locator('#quote-input');
  await input.fill('  ');
  await page.getByRole('button',{name:'Review quote and destination'}).click();
  await expect(page.locator('#quote-error')).toContainText('Enter a quote');
  await input.fill('café 😀');
  await page.getByRole('button',{name:'Close'}).click();
  await page.getByRole('button',{name:'Comments'}).click();
  await expect(input).toHaveValue('café 😀');
  await page.getByRole('button',{name:'Review quote and destination'}).click();
  await expect(page.locator('#selection-quote')).toHaveText('café 😀');
  await expect(page.locator('#selection-details')).toContainText(site.revision_id.slice(0,12));
  await page.getByRole('button',{name:'Confirm context'}).click();
  await page.getByRole('textbox',{name:'Comment',exact:true}).fill('Observed after two travellers.');
  await input.fill('Changed quote');
  await expect(page.getByRole('button',{name:'Send',exact:true})).toBeDisabled();
  await page.getByRole('button',{name:'Review quote and destination'}).click();
  await page.getByRole('button',{name:'Confirm context'}).click();
  await expect(page.getByRole('textbox',{name:'Comment',exact:true})).toHaveValue('Observed after two travellers.');
  await page.getByRole('button',{name:'Send',exact:true}).click();
  await expect(page.locator('#feedback-status')).toContainText('Comment sent to');
  const result = await request.get('/api/v1/review/projects/native-review/artifacts/manual-origin/threads?revision_id=' + site.revision_id);
  expect(result.status()).toBe(200);
  const threads = (await result.json()).threads;
  expect(threads).toHaveLength(1);
  expect(threads[0].thread.context).toMatchObject({verification_status:'unverified',live_page_verified:false,anchor:{type:'live_hint',live_hint:{quote:'Changed quote'}}});
  await page.locator('.thread-button').click();
  await expect(page.locator('#thread-context')).toHaveText('Changed quote');
  await expect(page.locator('#thread-provenance')).toContainText('Unverified quote');
  await expect(page.locator('#comment-list')).toContainText('Observed after two travellers.');
});

test('quote byte limits reject without clipping', async ({page, request}) => {
  await publish(request, 'quote-limits', {'index.html':'<p>Limit.</p>'});
  await page.goto('/p/native-review/quote-limits/');
  await page.getByRole('button',{name:'Comments'}).click();
  const input = page.locator('#quote-input');
  const long = '😀'.repeat(376);
  await input.fill(long);
  await expect(input).toHaveValue(long);
  await page.getByRole('button',{name:'Review quote and destination'}).click();
  await expect(page.locator('#quote-error')).toContainText('1,500 UTF-8 bytes');
  await expect(page.locator('#selection-suggestion')).toBeHidden();
  await input.fill('Short quote');
  await page.getByRole('button',{name:'Review quote and destination'}).click();
  await page.getByRole('button',{name:'Confirm context'}).click();
  const body = page.getByRole('textbox',{name:'Comment',exact:true});
  await body.fill('😀'.repeat(1025));
  await expect(body).toHaveAccessibleDescription(/4,096 UTF-8 bytes/);
  await page.getByRole('button',{name:'Send',exact:true}).click();
  await expect(body).toBeFocused();
  await expect(body).toHaveValue('😀'.repeat(1025));
});

test('unfinished quotes stay on their original pinned revisions across navigation and shell switches', async ({page, request}) => {
  const origin = await publish(request, 'quote-origin', {
    'index.html':'<p>First.</p><a href="nested/">Nested</a><a href="/p/native-review/quote-destination/">Other artifact</a>',
    'nested/index.html':'<p>Nested page.</p><a href="../">Back</a>',
  });
  const destination = await publish(request, 'quote-destination', {'index.html':'<p>Other.</p>'});
  await page.goto('/p/native-review/quote-origin/');
  await page.getByRole('button',{name:'Comments'}).click();
  await page.locator('#quote-input').fill('Origin quote');
  const child = page.frameLocator('#artifact-frame');
  await child.getByRole('link',{name:'Nested'}).click();
  await expect(child.getByText('Nested page.')).toBeVisible();
  await expect(page.locator('#quote-input')).toHaveValue('Origin quote');
  await child.getByRole('link',{name:'Back'}).click();
  await child.getByRole('link',{name:'Other artifact'}).click();
  await page.getByRole('button',{name:'Open linked artifact'}).click();
  await expect(page.locator('#review-shell')).toHaveAttribute('data-revision-id',destination.revision_id);
  await expect(page.locator('#quote-input')).toBeEmpty();
  await page.locator('#quote-input').fill('Other quote');
  await page.goBack();
  await expect(page.locator('#review-shell')).toHaveAttribute('data-revision-id',origin.revision_id);
  await expect(page.locator('#quote-input')).toHaveValue('Origin quote');
  await page.goForward();
  await expect(page.locator('#quote-input')).toHaveValue('Other quote');
});

test('serialized quote limit applies to escaped input and strict publisher CSP cannot block authoring', async ({page, request}) => {
  await publish(request, 'quote-csp', {
    'index.html':'<!doctype html><meta http-equiv="Content-Security-Policy" content="default-src \'none\'; script-src \'none\'"><p>Visible wording.</p>',
  });
  await page.goto('/p/native-review/quote-csp/');
  await page.getByRole('button',{name:'Comments'}).click();
  const input = page.locator('#quote-input');
  await input.fill('"'.repeat(1100));
  await page.getByRole('button',{name:'Review quote and destination'}).click();
  await expect(page.locator('#quote-error')).toContainText('serialized context exceeds 2,048 bytes');
  await expect(input).toHaveValue('"'.repeat(1100));
  await input.fill('Visible wording.');
  await page.getByRole('button',{name:'Review quote and destination'}).click();
  await page.getByRole('button',{name:'Confirm context'}).click();
  await expect(page.locator('#draft-origin')).toContainText('Visible wording.');
});

test('uncertain retry keeps the original quote while newer quote and body wait for reconfirmation', async ({page, request}) => {
  await publish(request, 'quote-retry', {'index.html':'<p>First quote.</p>'});
  await page.goto('/p/native-review/quote-retry/');
  await page.getByRole('button',{name:'Comments'}).click();
  const input = page.locator('#quote-input');
  await input.fill('First quote.');
  await page.getByRole('button',{name:'Review quote and destination'}).click();
  await page.getByRole('button',{name:'Confirm context'}).click();
  const body = page.getByRole('textbox',{name:'Comment',exact:true});
  await body.fill('First body.');
  const attempts = [];
  await page.route('**/_aidrop/review/projects/native-review/artifacts/quote-retry/feedback', async route => {
    attempts.push(route.request().postDataJSON());
    if (attempts.length === 1) {
      const committed = await route.fetch();
      expect(committed.status()).toBe(201);
      await route.fulfill({status:502,contentType:'text/plain',body:'uncertain result'});
      return;
    }
    await route.continue();
  });
  await page.getByRole('button',{name:'Send',exact:true}).click();
  await expect(page.locator('#retry-status')).toContainText('uncertain');
  await input.fill('New quote.');
  await body.fill('New body.');
  await page.getByRole('button',{name:'Retry saved send'}).click();
  await expect(page.locator('#retry-status')).toContainText('Review and confirm it again');
  expect(attempts[1]).toEqual(attempts[0]);
  await expect(page.getByRole('button',{name:'Send',exact:true})).toBeDisabled();
  await expect(input).toHaveValue('New quote.');
  await expect(body).toHaveValue('New body.');
  await page.getByRole('button',{name:'Review quote and destination'}).click();
  await page.getByRole('button',{name:'Confirm context'}).click();
  await page.getByRole('button',{name:'Send',exact:true}).click();
  await expect(page.locator('#feedback-status')).toContainText('Comment sent to');
  expect(attempts[0].anchor.live_hint.quote).toBe('First quote.');
  expect(attempts[2].anchor.live_hint.quote).toBe('New quote.');
  expect(attempts[2].body).toBe('New body.');
  expect(attempts[2].operation_id).not.toBe(attempts[0].operation_id);
});
