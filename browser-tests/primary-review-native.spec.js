const {test, expect} = require('playwright/test');
const {makeZip} = require('./fixtures');

test('selectable link drag paused mid-gesture never proposes HTML context', async ({page, request}) => {
  const response = await request.post('/api/v1/projects/native-review/artifacts/link-drag', {
    headers: {authorization:'Bearer aidrop-browser-suite-token','content-type':'application/zip'},
    data: makeZip({'index.html':'<!doctype html><meta charset="utf-8"><style>a{-webkit-user-drag:none;user-select:text}</style><p><a id="link" href="nested/">Alpha Bravo</a> Charlie Delta and Echo</p>','nested/index.html':'<p>Nested.</p>'}),
  });
  expect(response.status()).toBe(201);
  await page.goto('/p/native-review/link-drag/');
  await page.getByRole('button',{name:'Comments'}).click();
  const link = page.frameLocator('#artifact-frame').locator('#link');
  const box = await link.boundingBox();
  await page.mouse.move(box.x + 2, box.y + box.height/2);
  await page.mouse.down();
  await page.mouse.move(box.x + box.width - 2, box.y + box.height/2, {steps:8});
  await page.waitForTimeout(150);
  await expect(page.locator('#selection-suggestion')).toBeHidden();
  await expect(page.locator('#quote-input')).toBeEmpty();
  await page.mouse.move(box.x + box.width + 75, box.y + box.height/2, {steps:8});
  await page.mouse.up();
  await expect(page.locator('#selection-suggestion')).toBeHidden();
  await expect(page.locator('#quote-input')).toBeEmpty();
  const child = page.frameLocator('#artifact-frame');
  expect(await child.locator('body').evaluate(() => getSelection().toString())).toContain('Alpha');
});
