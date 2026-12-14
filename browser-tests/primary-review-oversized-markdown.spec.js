const { test, expect } = require('playwright/test');

test('oversized Markdown source selection retires the prior quote with a terminal fallback', async ({page, request}, testInfo) => {
  const artifact = 'oversized-source-' + testInfo.repeatEachIndex;
  const quote = 'Known quote.';
  const source = quote + ' ' + 'large text '.repeat(141);
  expect(Buffer.byteLength(source)).toBeGreaterThan(1500);
  const publication = await request.post(`/api/v1/projects/native-review/artifacts/${artifact}`, {
    headers: {authorization:'Bearer aidrop-browser-suite-token','content-type':'text/markdown'},
    data: source,
  });
  expect(publication.status()).toBe(201);
  await page.goto(`/p/native-review/${artifact}/`);
  await page.getByRole('button',{name:'Comments'}).click();
  const child = page.frameLocator('#artifact-frame');
  await child.getByText('View original Markdown source').click();
  const pane = child.getByRole('textbox',{name:'Original Markdown source'});
  await pane.focus();
  await pane.evaluate((element, length) => {
    element.setSelectionRange(0, length);
    element.dispatchEvent(new Event('select'));
  }, quote.length);
  await expect(page.locator('#selection-quote')).toHaveText(quote);
  await expect(page.getByRole('button',{name:'Use this selection'})).toBeVisible();

  await page.keyboard.press('Control+a');
  expect(await pane.evaluate(element => element.selectionEnd - element.selectionStart)).toBe(source.length);
  await expect(page.getByRole('button',{name:'Use this selection'})).toBeHidden();
  await expect(page.locator('#selection-quote')).toBeEmpty();
  await expect(page.getByRole('button',{name:'Comment on this revision'})).toBeVisible();
  await expect(page.locator('#selection-details')).toContainText(/too long|too large|1,500|shorter/i, {timeout: 2000});
});

test('oversized rendered Markdown replacement ends with a source fallback', async ({page, request}, testInfo) => {
  const artifact = 'oversized-rendered-' + testInfo.repeatEachIndex;
  const source = 'Known quote.\n\n' + 'large text '.repeat(141);
  const publication = await request.post(`/api/v1/projects/native-review/artifacts/${artifact}`, {
    headers: {authorization:'Bearer aidrop-browser-suite-token','content-type':'text/markdown'},
    data: source,
  });
  expect(publication.status()).toBe(201);
  await page.goto(`/p/native-review/${artifact}/`);
  await page.getByRole('button',{name:'Comments'}).click();
  const child = page.frameLocator('#artifact-frame');
  const paragraphs = child.locator('article.prose p');
  await paragraphs.first().evaluate(element => {
    const range = document.createRange();
    range.selectNodeContents(element);
    const selection = window.getSelection();
    selection.removeAllRanges();
    selection.addRange(range);
  });
  await expect(page.locator('#selection-quote')).toHaveText('Known quote.');
  await paragraphs.nth(1).evaluate(element => {
    const range = document.createRange();
    range.selectNodeContents(element);
    const selection = window.getSelection();
    selection.removeAllRanges();
    selection.addRange(range);
  });
  await expect(page.getByRole('button',{name:'Use this selection'})).toBeHidden();
  await expect(page.locator('#selection-quote')).toBeEmpty();
  await expect(page.locator('#selection-details')).toContainText('1,500-byte limit');
  await expect(child.getByRole('button',{name:'Open original source'})).toBeVisible();
  await expect(page.getByRole('button',{name:'Comment on this revision'})).toBeVisible();
});
