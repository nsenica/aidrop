const { test, expect } = require('playwright/test');
const { makeZip } = require('./fixtures');

test('primary review: native HTML gestures and pinned H and A readback', async ({page, request}, testInfo) => {
  const project = 'native-review';
  const artifact = 'native-site-' + testInfo.repeatEachIndex;
  const stem = `/p/${project}/${artifact}/`;
  const markup = `<!doctype html><html><head><meta charset="utf-8"></head><body><h1>Native gesture</h1>
    <p id="unicode">café <em>😀 inline</em></p><p id="first">echo</p><p id="second">echo</p>
    <p id="generated"></p><script>document.getElementById("generated").textContent = "generated";</script></body></html>`;
  const publication = await request.post(`/api/v1/projects/${project}/artifacts/${artifact}`, {
    headers: {authorization: 'Bearer aidrop-browser-suite-token', 'content-type': 'application/zip'},
    data: makeZip({'index.html': markup}),
  });
  expect(publication.status()).toBe(201);
  const identity = await publication.json();
  await page.goto(stem);
  await page.getByRole('button', {name:'Comments'}).click();
  const child = page.frameLocator('#artifact-frame');
  const confirm = page.getByRole('button',{name:'Use this selection'});
  const dismiss = page.locator('#dismiss-selection');
  const quote = page.locator('#selection-quote');
  await child.locator('#second').dblclick({position:{x:10,y:8}});
  await expect(quote).toHaveText('echo');
  await dismiss.click();
  await child.locator('#generated').dblclick({position:{x:15,y:8}});
  await expect(quote).toHaveText('generated');
  await dismiss.click();

  const outer = await child.locator('#unicode').boundingBox();
  const inner = await child.locator('#unicode em').boundingBox();
  await page.mouse.move(outer.x + 1, outer.y + outer.height / 2);
  await page.mouse.down();
  await child.locator('#unicode').evaluate(() => window.dispatchEvent(new Event('blur')));
  await page.mouse.up();
  await expect(confirm).toBeHidden();
  await expect(page.locator('#selection-details')).toContainText('did not complete');
  await page.mouse.move(outer.x + 1, outer.y + outer.height / 2);
  await page.mouse.down();
  await page.mouse.move(inner.x + inner.width + 2, inner.y + inner.height / 2, {steps:12});
  await expect(confirm).toBeHidden();
  await expect(page.locator('#selection-details')).toContainText('Selection in progress');
  await page.mouse.up();
  const actual = await child.locator('#unicode').evaluate(element => String(element.ownerDocument.getSelection()));
  expect(actual).toBe('café 😀 inline');
  await page.waitForTimeout(200);
  const suggested = await quote.textContent();
  console.log('Final browser range:', JSON.stringify(actual), 'trusted pending quote:', JSON.stringify(suggested));
  await confirm.click();
  await page.getByRole('textbox',{name:'Comment',exact:true}).fill('Native live selection.');
  await page.getByRole('button',{name:'Send',exact:true}).click();
  await expect(page.locator('#retry-status')).toHaveText('Comment sent.');

  const liveFeedback = await request.get(`/api/v1/review/projects/${project}/artifacts/${artifact}/threads?revision_id=${identity.revision_id}`);
  const [savedLive] = (await liveFeedback.json()).threads;
  expect(savedLive.thread.context).toMatchObject({
    verification_status: 'unverified', live_page_verified: false,
    anchor: {live_hint: {quote:suggested}},
  });
  console.log('Saved unverified hint:', JSON.stringify(savedLive.thread.context.anchor.live_hint.quote));
  expect(suggested).toBe(actual);

  await page.locator('#stored-source summary').click();
  const stored = page.getByRole('textbox',{name:'Read-only stored text from index.html'});
  await expect(stored).toBeVisible();
  await stored.click();
  await page.keyboard.press('Control+Home');
  await page.keyboard.press('Shift+End');
  await expect(quote).toHaveText('Native gesture');
  await child.locator('#unicode').dblclick({position:{x:12,y:8}});
  await expect(quote).toHaveText('Native gesture');
  await confirm.click();
  await page.getByRole('textbox',{name:'Comment',exact:true}).fill('Verified stored selection.');
  await page.getByRole('button',{name:'Send',exact:true}).click();
  await expect(page.locator('#retry-status')).toHaveText('Comment sent.');

  const base = `/api/v1/review/projects/${project}/artifacts/${artifact}`;
  const response = await request.get(`${base}/threads?revision_id=${identity.revision_id}`);
  expect(response.status()).toBe(200);
  const {threads} = await response.json();
  expect(threads).toHaveLength(2);
  const byType = new Map(threads.map(({thread}) => [thread.context.anchor.type, thread]));
  const live = byType.get('live_hint');
  expect(live).toMatchObject({revision_id:identity.revision_id,context:{
    verification_status:'unverified',live_page_verified:false,
    anchor:{live_hint:{quote:'café 😀 inline'}},
  }});
  const text = byType.get('stored_projection');
  expect(text).toMatchObject({revision_id:identity.revision_id,context:{
    verification_status:'verified_rendered_projection',live_page_verified:false,
    anchor:{stored_projection:{file_path:'index.html',quote:'Native gesture'}},
  }});
});
