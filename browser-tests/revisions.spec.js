const { createHash } = require('node:crypto');
const { test, expect } = require('playwright/test');
const { makeZip } = require('./fixtures');

const project = 'revision-fixture';
const artifact = 'site';
const management = `/api/v1/projects/${project}/artifacts/${artifact}`;
const latest = `/p/${project}/${artifact}/`;
const meta = `/_aidrop/meta/${project}/${artifact}`;
const binary = Buffer.from([0, 0x80, 0xff, 13, 10]);
const svg = '<svg xmlns="http://www.w3.org/2000/svg" width="12" height="12"><circle cx="6" cy="6" r="6"/></svg>';

function digest(bytes) {
  return createHash('sha256').update(bytes).digest('hex');
}

function site(version) {
  const index = Buffer.from(`<!doctype html><html><body>
    <h1>Root ${version}</h1><a href="nested/">Nested</a><p id="module">Waiting</p>
    <img src="assets/logo.svg" alt="Logo"><script type="module" src="js/app.mjs"></script>
    </body></html>\r\n`);
  const nested = Buffer.from(`<!doctype html><h1>Nested ${version}</h1>
    <a href="../">Root</a><a href="deep.html">Deep</a><p id="module">Waiting</p>
    <script type="module" src="../js/app.mjs"></script>`);
  const module = `import('./version.mjs').then(({version}) => document.querySelector('#module').textContent = version);`;
  const archive = makeZip({
    'wrapped/index.html': index,
    'wrapped/js/app.mjs': module,
    'wrapped/js/version.mjs': `export const version = '${version}';`,
    'wrapped/nested/index.html': nested,
    'wrapped/nested/deep.html': `<!doctype html><h1>Deep ${version}</h1><a href="../">Root</a>`,
    'wrapped/assets/logo.svg': svg,
    'wrapped/assets/bytes.aidrop-unknown': binary,
  });
  return { archive, index, nested, module };
}

function revisionPath(id, slug = artifact) {
  return `/_aidrop/revisions/${project}/${slug}/${id}`;
}

function managementHeaders(contentType) {
  return { authorization: `Bearer ${process.env.AIDROP_TEST_TOKEN}`, 'content-type': contentType };
}

async function publish(request, method, data, ifMatch, path = management, type = 'application/zip') {
  const headers = managementHeaders(type);
  if (ifMatch !== undefined) headers['if-match'] = ifMatch;
  return request.fetch(path, { method, headers, data });
}

test('a live ZIP viewer and its relative module graph remain on R1 after R2 publishes', async ({ page, request }) => {
  const r1 = site('R1');
  const r2 = site('R2');
  expect(r2.archive.length).toBe(r1.archive.length);
  const first = await publish(request, 'POST', r1.archive);
  expect(first.status()).toBe(201);
  const identity = await first.json();
  const firstTag = first.headers().etag;
  const firstPath = revisionPath(identity.revision_id);
  expect(identity).toMatchObject({ url: latest, source_sha256: digest(r1.archive) });

  const shellResponse = await page.goto(latest);
  expect(shellResponse.headers()['x-ai-drop-revision-id']).toBe(identity.revision_id);
  await expect(page.getByRole('link', { name: 'This revision' })).toHaveAttribute('href', firstPath + '/preview/');
  await expect(page.getByText('HTML base URLs are disabled.')).toBeVisible();
  await expect(page.locator('iframe')).toHaveAttribute('src', firstPath + '/content/');
  const frame = page.frameLocator('iframe');
  await expect(frame.getByRole('heading', { name: 'Root R1' })).toBeVisible();
  await expect(frame.locator('#module')).toHaveText('R1');
  await expect.poll(() => frame.getByRole('img', { name: 'Logo' }).evaluate((img) => img.naturalWidth)).toBe(12);
  await frame.getByRole('link', { name: 'Nested' }).click();
  await expect(frame.getByRole('heading', { name: 'Nested R1' })).toBeVisible();
  await expect(frame.locator('#module')).toHaveText('R1');

  const before = await request.get(meta);
  expect(await before.json()).toEqual({ artifact_id: identity.artifact_id, latest_revision_id: identity.revision_id });
  const unchanged = await request.get(meta, { headers: { 'if-none-match': firstTag } });
  expect(unchanged.status()).toBe(304);
  expect((await unchanged.body()).length).toBe(0);

  const second = await publish(request, 'PUT', r2.archive);
  expect(second.status()).toBe(200);
  const updated = await second.json();
  expect(updated.artifact_id).toBe(identity.artifact_id);
  expect(updated.revision_id).not.toBe(identity.revision_id);
  expect(updated.source_sha256).toBe(digest(r2.archive));
  const changed = await request.get(meta, { headers: { 'if-none-match': firstTag } });
  expect(changed.status()).toBe(200);
  expect(changed.headers().etag).toBe(second.headers().etag);
  expect(await changed.json()).toEqual({ artifact_id: identity.artifact_id, latest_revision_id: updated.revision_id });

  const requests = [];
  page.on('request', (req) => requests.push(new URL(req.url()).pathname));
  await frame.getByRole('link', { name: 'Deep' }).click();
  await expect(frame.getByRole('heading', { name: 'Deep R1' })).toBeVisible();
  await frame.locator('body').evaluate(() => history.back());
  await expect(frame.getByRole('heading', { name: 'Nested R1' })).toBeVisible();
  await frame.getByRole('link', { name: 'Root' }).click();
  await expect(frame.getByRole('heading', { name: 'Root R1' })).toBeVisible();
  await expect(frame.locator('#module')).toHaveText('R1');
  expect(requests).toContain(firstPath + '/content/js/version.mjs');
  expect(requests.every((path) => path.startsWith(firstPath + '/content/'))).toBe(true);

  const source = await request.get(firstPath + '/source');
  expect(await source.body()).toEqual(r1.archive);
  expect(source.headers()).toMatchObject({
    'cache-control': 'no-store', 'content-type': 'application/octet-stream',
    'content-disposition': 'attachment', 'content-security-policy': 'sandbox',
    'x-content-type-options': 'nosniff', 'x-ai-drop-source-sha256': digest(r1.archive),
    'x-ai-drop-representation': 'source',
  });
  const rawIndex = await request.get(firstPath + '/files/index.html');
  expect(await rawIndex.body()).toEqual(r1.index);
  expect(rawIndex.headers()).toMatchObject({
    'x-ai-drop-file-sha256': digest(r1.index),
    'x-ai-drop-representation': 'file',
    'content-security-policy': "sandbox allow-scripts; base-uri 'none'",
  });
  const derivedIndex = await request.get(firstPath + '/content/');
  expect(await derivedIndex.body()).not.toEqual(r1.index);
  expect(derivedIndex.headers()).toMatchObject({
    'x-ai-drop-source-sha256': digest(r1.archive),
    'x-ai-drop-revision-id': identity.revision_id,
    'x-ai-drop-file-sha256': digest(r1.index),
    'x-ai-drop-representation': 'html-preview-v1',
    'content-security-policy': "sandbox allow-scripts; base-uri 'none'",
  });
  const module = await request.get(firstPath + '/content/js/app.mjs');
  expect(await module.text()).toBe(r1.module);
  expect(module.headers()).toMatchObject({
    'access-control-allow-origin': '*', 'content-type': 'text/javascript; charset=utf-8',
    'x-ai-drop-file-sha256': digest(r1.module), 'cache-control': 'no-store',
  });
  for (const prefix of ['/files/', '/content/']) {
    const image = await request.head(firstPath + prefix + 'assets/logo.svg');
    expect(image.headers()).toMatchObject({
      'content-security-policy': 'sandbox', 'content-type': 'image/svg+xml',
      'x-content-type-options': 'nosniff',
    });
    expect((await image.body()).length).toBe(0);
    const download = await request.get(firstPath + prefix + 'assets/bytes.aidrop-unknown');
    expect(await download.body()).toEqual(binary);
    expect(download.headers()).toMatchObject({
      'content-disposition': 'attachment', 'content-type': 'application/octet-stream',
      'x-content-type-options': 'nosniff',
    });
  }
  const review = await request.get(firstPath + '/review/stored-projection-v1');
  expect(review.status()).toBe(200);
  const reviewFiles = await review.json();
  expect(reviewFiles.files.map(file => file.file_path)).toContain('index.html');
  expect(review.headers()).toMatchObject({
    'x-ai-drop-representation': 'stored-projection-v1', 'x-ai-drop-source-sha256': digest(r1.archive),
    'x-ai-drop-revision-id': identity.revision_id, 'cache-control': 'no-store',
  });

  await page.reload();
  await expect(frame.locator('#module')).toHaveText('R2');
  await page.goto(firstPath + '/preview/');
  await expect(frame.locator('#module')).toHaveText('R1');
  const other = await publish(request, 'POST', r1.archive, undefined, management.replace(/site$/, 'other'));
  expect(other.status()).toBe(201);
  expect((await request.get(revisionPath(identity.revision_id, 'other') + '/source', { maxRedirects: 0 })).status()).toBe(404);
  expect((await request.get(firstPath + '/files/missing.txt', { maxRedirects: 0 })).status()).toBe(404);
  expect((await request.get(firstPath + '/review/unknown-version', { maxRedirects: 0 })).status()).toBe(404);

  const raced = await Promise.all(['R3', 'R4'].map((version) => publish(request, 'PUT', site(version).archive, changed.headers().etag)));
  expect(raced.map((result) => result.status()).sort()).toEqual([200, 412]);
  const winner = await raced.find((result) => result.status() === 200).json();
  const loser = await raced.find((result) => result.status() === 412).json();
  expect(loser.code).toBe('revision_precondition_failed');
  expect((await (await request.get(meta)).json()).latest_revision_id).toBe(winner.revision_id);
  expect((await request.delete(management, { headers: managementHeaders('') })).status()).toBe(204);
  expect((await request.get(meta, { headers: { 'if-none-match': changed.headers().etag } })).status()).toBe(404);

  const recreated = await publish(request, 'POST', r1.archive);
  expect(recreated.status()).toBe(201);
  expect((await recreated.json()).artifact_id).not.toBe(identity.artifact_id);
  expect((await publish(request, 'PUT', r2.archive, firstTag)).status()).toBe(412);
  expect((await page.reload()).status()).toBe(404);
  for (const suffix of ['/source', '/files/index.html', '/content/', '/review/stored-projection-v1']) {
    const gone = await request.get(firstPath + suffix, { maxRedirects: 0 });
    expect(gone.status()).toBe(404);
    expect(gone.headers()['cache-control']).toBe('no-store');
    expect(gone.headers().location).toBeUndefined();
  }
});

test.describe('narrow exact-revision sharing', () => {
  test.use({ isMobile: true, hasTouch: true });

  const fixtures = [
    { slug: 'share-html', type: 'text/html', width: 390, body: version => `<!doctype html><h1>Root ${version}</h1>` },
    { slug: 'share-zip', type: 'application/zip', width: 320, body: version => site(version).archive },
    { slug: 'share-markdown', type: 'text/markdown', width: 390, body: version => `# Root ${version}\n` },
  ];

  for (const { slug, type, width, body } of fixtures) {
    test(`${type} keeps the exact link keyboard- and touch-operable after a new publication`, async ({ page, context, request }) => {
      const path = `/api/v1/projects/${project}/artifacts/${slug}`;
      const latestPath = `/p/${project}/${slug}/`;
      const first = await publish(request, 'POST', body('R1'), undefined, path, type);
      expect(first.status()).toBe(201);
      const initial = await first.json();
      const exactPath = revisionPath(initial.revision_id, slug) + '/preview/';
      const touchPage = await context.newPage();

      for (const viewer of [page, touchPage]) {
        await viewer.setViewportSize({ width, height: 844 });
        const response = await viewer.goto(latestPath);
        expect(response.headers()['x-ai-drop-revision-id']).toBe(initial.revision_id);
        const link = viewer.getByRole('link', { name: 'This revision' });
        await expect(link).toBeInViewport({ ratio: 1 });
        await expect(link).toHaveAttribute('href', exactPath);
      }

      const second = await publish(request, 'PUT', body('R2'), first.headers().etag, path, type);
      expect(second.status()).toBe(200);
      const updated = await second.json();
      expect(updated.revision_id).not.toBe(initial.revision_id);

      const keyboardLink = page.getByRole('link', { name: 'This revision' });
      for (const name of ['AI Drop', 'Home', project]) {
        await page.keyboard.press('Tab');
        await expect(page.getByRole('link', { name, exact: true })).toBeFocused();
      }
      await page.keyboard.press('Tab');
      await expect(keyboardLink).toBeFocused();
      await expect(keyboardLink).toHaveCSS('outline-style', 'solid');
      const [keyboardPreview] = await Promise.all([
        page.waitForEvent('popup'),
        page.keyboard.press('Enter'),
      ]);
      const [touchPreview] = await Promise.all([
        touchPage.waitForEvent('popup'),
        touchPage.getByRole('link', { name: 'This revision' }).tap(),
      ]);

      for (const viewer of [keyboardPreview, touchPreview]) {
        await expect(viewer).toHaveURL(exactPath);
        await expect(viewer.locator('#review-shell')).toHaveAttribute('data-revision-id', initial.revision_id);
        await expect(viewer.locator('#artifact-frame')).toHaveAttribute('sandbox', 'allow-scripts');
        await expect(viewer.frameLocator('#artifact-frame').getByRole('heading', { name: 'Root R1' })).toBeVisible();
      }
      await expect(page).toHaveURL(latestPath);
      await expect(touchPage).toHaveURL(latestPath);

      const refreshed = await touchPage.goto(latestPath);
      expect(refreshed.headers()['x-ai-drop-revision-id']).toBe(updated.revision_id);
      await expect(touchPage.frameLocator('#artifact-frame').getByRole('heading', { name: 'Root R2' })).toBeVisible();
      await expect(touchPage.getByRole('link', { name: 'This revision' }))
        .toHaveAttribute('href', revisionPath(updated.revision_id, slug) + '/preview/');
    });
  }
});

test('a revision-qualified Markdown preview identifies the exact, separately available source', async ({ request }) => {
  const raw = Buffer.from('# First revision\r\n\r\nCafé\r\n');
  const path = management.replace(/site$/, 'notes');
  const first = await publish(request, 'POST', raw, undefined, path, 'text/markdown');
  expect(first.status()).toBe(201);
  const identity = await first.json();
  const prefix = revisionPath(identity.revision_id, 'notes');
  const updated = await publish(request, 'PUT', Buffer.from('# Second revision\n'), undefined, path, 'text/markdown');
  expect(updated.status()).toBe(200);
  const shellResponse = await request.get(prefix + '/preview/');
  expect(await shellResponse.text()).toContain(`data-revision-id="${identity.revision_id}"`);
  expect(shellResponse.headers()).toMatchObject({
    'x-ai-drop-representation': 'viewer-v1',
    'x-ai-drop-source-sha256': digest(raw), 'cache-control': 'no-store',
    'x-ai-drop-revision-id': identity.revision_id,
  });
  expect(shellResponse.headers()['content-security-policy']).toContain("frame-ancestors 'none'");
  const rendered = await request.get(prefix + '/content/');
  const renderedBody = await rendered.text();
  expect(renderedBody).toContain('First revision');
  expect(rendered.headers()).toMatchObject({
    'x-ai-drop-representation': 'markdown-preview-v1',
    'x-ai-drop-source-sha256': digest(raw), 'cache-control': 'no-store',
    'x-ai-drop-revision-id': identity.revision_id,
  });
  expect(rendered.headers()['content-security-policy']).toContain("frame-ancestors 'self'");
  const shell = await request.get(latest.replace(/site\/$/, 'notes/'));
  expect(shell.status()).toBe(200);
  expect(shell.headers()['x-ai-drop-revision-id']).toBe((await updated.json()).revision_id);
  expect((await shell.text())).toContain('sandbox="allow-scripts"');
  expect(renderedBody).toContain('markdown-coordinate-manifest');
  const exact = await request.get(prefix + '/source');
  expect(await exact.body()).toEqual(raw);
  expect((await request.get(prefix + '/files/index.html')).status()).toBe(404);
});

test('standalone viewers explain the disabled base URL while the legacy embed still uses it', async ({ page, request }) => {
  const assets = await publish(request, 'POST', makeZip({
    'index.html': '<!doctype html><h1>Assets</h1>',
    'assets/logo.svg': svg,
  }), undefined, management.replace(/site$/, 'base-assets'));
  expect(assets.status()).toBe(201);
  const baseURL = `/_aidrop/content/${project}/base-assets/assets/`;
  const html = `<!doctype html><base href="${baseURL}"><img src="logo.svg" alt="Base logo">`;
  const first = await publish(request, 'POST', Buffer.from(html), undefined, management.replace(/site$/, 'base'), 'text/html');
  expect(first.status()).toBe(201);
  const { revision_id: revision } = await first.json();
  const pinned = revisionPath(revision, 'base');
  const latestHTML = `/p/${project}/base/`;
  const frame = page.frameLocator('iframe');
  for (const alias of [`/_aidrop/content/${project}/base/`, latestHTML + '?_aidrop_content=1']) {
    await page.goto(alias);
    await expect.poll(() => page.getByRole('img', { name: 'Base logo' }).evaluate((img) => img.naturalWidth)).toBe(12);
  }

  for (const viewer of [latestHTML, pinned + '/preview/']) {
    await page.goto(viewer);
    await expect(page.getByText('HTML base URLs are disabled.')).toBeVisible();
    await expect(page.getByText('root-relative or absolute URLs can leave this revision.')).toBeVisible();
    await expect(page.locator('iframe')).toHaveAttribute('sandbox', 'allow-scripts');
    await expect(page.locator('iframe')).toHaveAttribute('src', pinned + '/content/');
    const image = frame.getByRole('img', { name: 'Base logo' });
    expect(await image.evaluate((img) => new URL(img.baseURI).pathname)).toBe(pinned + '/content/');
    expect(await image.evaluate((img) => img.naturalWidth)).toBe(0);
  }
});
