const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { test, expect } = require('playwright/test');
const {
  PROJECT,
  HTML_ARTIFACT,
  ZIP_ARTIFACT,
  MARKDOWN_ARTIFACT,
  setupArtifacts,
} = require('./fixtures');

test.describe.configure({ mode: 'serial' });

const baseURL = process.env.AIDROP_TEST_BASE_URL || 'http://127.0.0.1:17420';
const token = process.env.AIDROP_TEST_TOKEN || 'aidrop-browser-suite-token';
let fixture;

async function responseBytes(response) {
  return Buffer.from(await response.arrayBuffer());
}

async function assertStorageBlocked(document, label) {
  assert.equal(await document.evaluate(() => {
    try {
      window.localStorage.setItem('probe', '1');
      return 'available';
    } catch (_) {
      return 'blocked';
    }
  }), 'blocked', `${label} cannot access trusted-origin storage`);
}

function publicContent(pathname) {
  return `${baseURL}/_aidrop/content/${PROJECT}/${ZIP_ARTIFACT}/${pathname}`;
}

function publicPath(pathname) {
  return `${baseURL}/p/${PROJECT}/${ZIP_ARTIFACT}/${pathname}`;
}

async function assertHTTPPolicy(pathname, expected) {
  const routes = [
    { name: 'public direct', url: publicPath(pathname), headers: {} },
    { name: 'embedded content', url: publicContent(pathname), headers: {} },
    {
      name: 'authenticated extracted file',
      url: `${baseURL}/api/v1/projects/${PROJECT}/artifacts/${ZIP_ARTIFACT}/files/${pathname}`,
      headers: { authorization: `Bearer ${token}` },
    },
  ];
  for (const route of routes) {
    for (const method of ['GET', 'HEAD']) {
      const response = await fetch(route.url, { method, headers: route.headers });
      assert.equal(response.status, 200, `${route.name} ${method} ${pathname}`);
      assert.equal(response.headers.get('content-type').split(';')[0], expected.contentType, `${route.name} MIME`);
      assert.equal(response.headers.get('x-content-type-options'), 'nosniff', `${route.name} nosniff`);
      assert.equal(response.headers.get('content-security-policy') || '', expected.csp || '', `${route.name} CSP`);
      assert.equal(response.headers.get('content-disposition') || '', expected.download ? 'attachment' : '', `${route.name} disposition`);
      const body = await responseBytes(response);
      if (method === 'GET') assert.deepEqual(body, expected.body, `${route.name} body`);
      else assert.equal(body.length, 0, `${route.name} HEAD body`);
      if (route.name !== 'authenticated extracted file') {
        assert.equal(response.headers.get('cache-control'), 'no-store', `${route.name} cache policy`);
        assert.equal(response.headers.get('x-robots-tag'), 'noindex, nofollow', `${route.name} indexing policy`);
        assert.equal(response.headers.get('referrer-policy'), 'no-referrer', `${route.name} referrer policy`);
        assert.equal(response.headers.get('access-control-allow-origin'), '*', `${route.name} CORS`);
      }
    }
  }
}

async function assertSource(pathname, body) {
  const url = `${baseURL}/api/v1/projects/${PROJECT}/artifacts/${pathname}/source`;
  for (const method of ['GET', 'HEAD']) {
    const response = await fetch(url, { method, headers: { authorization: `Bearer ${token}` } });
    assert.equal(response.status, 200, `${method} source`);
    assert.equal(response.headers.get('content-type'), 'application/octet-stream');
    assert.equal(response.headers.get('content-disposition'), 'attachment');
    assert.equal(response.headers.get('content-security-policy'), 'sandbox');
    assert.equal(response.headers.get('x-content-type-options'), 'nosniff');
    const bytes = await responseBytes(response);
    if (method === 'GET') assert.deepEqual(bytes, body, 'source preserves uploaded bytes');
    else assert.equal(bytes.length, 0, 'HEAD source has no body');
  }
}

async function artifactFrame(page) {
  await page.locator('iframe[src*="/_aidrop/content/"]').waitFor();
  const frame = page.frames().find((candidate) => candidate.url().includes('/_aidrop/content/'));
  assert.ok(frame, 'artifact iframe should be attached');
  await frame.locator('body').waitFor();
  return frame;
}

test.beforeAll(async ({ browser }) => {
  fixture = await setupArtifacts(baseURL, token);
  const browserVersion = browser.version();
  const evidence = {
    browser: { name: 'chromium', version: browserVersion },
    unavailableEngines: ['firefox', 'webkit'],
    baseURL,
    service: 'actual Go binary built from ./cmd/aidrop',
    fixtureRoutes: ['public direct', 'embedded content', 'authenticated extracted file', 'authenticated source'],
  };
  fs.mkdirSync(path.join(__dirname, 'test-results'), { recursive: true });
  fs.writeFileSync(path.join(__dirname, 'test-results', 'browser-evidence.json'), `${JSON.stringify(evidence, null, 2)}\n`);
  console.log(`AI Drop browser evidence: Chromium ${browserVersion}; unavailable engines: Firefox, WebKit`);
});

test('HTTP serving policy covers MIME, sandbox, downloads, HEAD, and source bytes', async () => {
  await assertHTTPPolicy('images/active.svg', { contentType: 'image/svg+xml', csp: 'sandbox', body: fixture.activeSVG });
  await assertHTTPPolicy('documents/page.xhtml', { contentType: 'application/xhtml+xml', csp: 'sandbox', body: fixture.xhtml });
  await assertHTTPPolicy('documents/page.xml', { contentType: 'application/xml', csp: 'sandbox', body: fixture.xml });
  await assertHTTPPolicy('downloads/blob.aidrop-unknown', { contentType: 'application/octet-stream', csp: '', download: true, body: fixture.unknown });
  await assertSource(`${ZIP_ARTIFACT}`, fixture.zip);
  await assertSource(`${HTML_ARTIFACT}`, fixture.standaloneHTML);
});

test('standalone HTML stays isolated in direct, iframe, and opener navigation', async ({ page, context }) => {
  await page.goto(`${baseURL}/p/${PROJECT}/${HTML_ARTIFACT}/`);
  const frame = await artifactFrame(page);
  await expect(frame.locator('body')).toHaveAttribute('data-script-ran', 'yes');
  // Chromium 155 serializes this sandboxed origin as its URL in location.origin;
  // the parent DOM and storage checks below verify the effective opaque boundary.
  assert.equal(await frame.evaluate(() => {
    try {
      void window.parent.document.body;
      return 'accessible';
    } catch (_) {
      return 'blocked';
    }
  }), 'blocked', 'HTML frame cannot read the trusted parent document');
  assert.equal(await frame.evaluate(() => {
    try {
      window.localStorage.setItem('probe', '1');
      return 'available';
    } catch (_) {
      return 'blocked';
    }
  }), 'blocked', 'HTML frame cannot access trusted-origin storage');
  assert.equal(await page.locator('body').getAttribute('data-parent-touched'), null, 'artifact cannot mutate trusted shell DOM');
  assert.equal(await page.locator('body').getAttribute('data-top-touched'), null, 'artifact cannot mutate trusted top DOM');

  const direct = await context.newPage();
  await direct.goto(`${baseURL}/_aidrop/content/${PROJECT}/${HTML_ARTIFACT}/`);
  await expect(direct.locator('body')).toHaveAttribute('data-script-ran', 'yes');
  await assertStorageBlocked(direct, 'direct /_aidrop/content HTML');

  await direct.goto(`${baseURL}/p/${PROJECT}/${HTML_ARTIFACT}/?_aidrop_content=1`);
  await expect(direct.locator('body')).toHaveAttribute('data-script-ran', 'yes');
  await assertStorageBlocked(direct, 'direct /p HTML');
  await direct.close();

  const openerShell = await context.newPage();
  await openerShell.goto(`${baseURL}/p/${PROJECT}/${HTML_ARTIFACT}/`);
  await openerShell.evaluate((url) => {
    const button = document.createElement('button');
    button.id = 'open-artifact';
    button.type = 'button';
    button.textContent = 'Open artifact';
    button.addEventListener('click', () => window.open(url));
    document.body.append(button);
  }, `${baseURL}/_aidrop/content/${PROJECT}/${HTML_ARTIFACT}/`);
  const [popup] = await Promise.all([
    context.waitForEvent('page'),
    openerShell.locator('#open-artifact').click(),
  ]);
  await popup.waitForLoadState('domcontentloaded');
  await expect(popup.locator('body')).toHaveAttribute('data-script-ran', 'yes');
  assert.equal(await popup.evaluate(() => {
    try {
      void window.opener.document.body;
      return 'accessible';
    } catch (_) {
      return 'blocked';
    }
  }), 'blocked', 'opener cannot read the trusted shell document');
  assert.equal(await popup.evaluate(() => {
    try {
      window.localStorage.setItem('probe', '1');
      return 'available';
    } catch (_) {
      return 'blocked';
    }
  }), 'blocked', 'opener HTML cannot access trusted-origin storage');
  assert.equal(await openerShell.locator('body').getAttribute('data-opener-touched'), null, 'artifact cannot mutate opener DOM');
  await popup.close();
  await openerShell.close();
});

test('SVG, XHTML, and XML scripts do not execute in browser documents', async ({ page }) => {
  for (const [name, expectedTitle] of [['images/active.svg', 'safe SVG'], ['documents/page.xhtml', 'safe XHTML'], ['documents/page.xml', '']]) {
    const routes = [
      { name: 'public direct', url: publicPath(name) },
      { name: 'embedded content', url: publicContent(name) },
      {
        name: 'authenticated extracted file',
        url: `${baseURL}/api/v1/projects/${PROJECT}/artifacts/${ZIP_ARTIFACT}/files/${name}`,
        authenticated: true,
      },
    ];
    for (const route of routes) {
      const authorize = (requestRoute) => requestRoute.continue({
        headers: { ...requestRoute.request().headers(), authorization: `Bearer ${token}` },
      });
      if (route.authenticated) await page.route(route.url, authorize);
      try {
        const response = await page.goto(route.url);
        assert.equal(response.status(), 200, `${route.name} ${name}`);
        await expect.poll(() => page.title()).not.toMatch(/script-ran/);
        if (expectedTitle) assert.equal(await page.title(), expectedTitle, `${route.name} ${name} retains inert title`);
      } finally {
        if (route.authenticated) await page.unroute(route.url, authorize);
      }
    }
  }
});

test('unknown files and authenticated source are browser downloads', async ({ page }) => {
  const unknownDownload = page.waitForEvent('download');
  await page.goto(publicPath('downloads/blob.aidrop-unknown')).catch((error) => {
    assert.match(error.message, /Download is starting/);
  });
  const unknown = await unknownDownload;
  assert.equal(await unknown.createReadStream().then(async (stream) => {
    const chunks = [];
    for await (const chunk of stream) chunks.push(chunk);
    return Buffer.concat(chunks).toString();
  }), fixture.unknown.toString());

  await page.route(`${baseURL}/api/v1/projects/${PROJECT}/artifacts/${ZIP_ARTIFACT}/source`, (route) => route.continue({
    headers: { ...route.request().headers(), authorization: `Bearer ${token}` },
  }));
  const sourceDownload = page.waitForEvent('download');
  await page.goto(`${baseURL}/api/v1/projects/${PROJECT}/artifacts/${ZIP_ARTIFACT}/source`).catch((error) => {
    assert.match(error.message, /Download is starting/);
  });
  const source = await sourceDownload;
  const stream = await source.createReadStream();
  const chunks = [];
  for await (const chunk of stream) chunks.push(chunk);
  assert.deepEqual(Buffer.concat(chunks), fixture.zip, 'source download preserves ZIP bytes');
});

test('supported HTML and ZIP behavior remains usable while isolated', async ({ page }) => {
  await page.goto(`${baseURL}/_aidrop/content/${PROJECT}/${HTML_ARTIFACT}/`);
  await expect(page.locator('body')).toHaveAttribute('data-script-ran', 'yes');

  await page.goto(`${baseURL}/p/${PROJECT}/${ZIP_ARTIFACT}/`);
  let frame = await artifactFrame(page);
  await expect(frame.locator('body')).toHaveAttribute('data-module-ran', 'yes');
  await expect(frame.locator('#logo')).toHaveJSProperty('complete', true);
  assert.ok(await frame.locator('#logo').evaluate((image) => image.naturalWidth > 0), 'SVG image renders in ZIP HTML');

  await frame.locator('#nested-link').click();
  frame = await artifactFrame(page);
  await expect(frame.locator('#nested')).toHaveText('Nested page');
  assert.match(frame.url(), /\/nested\/?$/);

  await page.goto(`${baseURL}/p/${PROJECT}/${ZIP_ARTIFACT}/`);
  frame = await artifactFrame(page);
  const beforeCrossArtifact = page.url();
  await frame.locator('#cross-link').click();
  await page.waitForURL(`${baseURL}/p/${PROJECT}/${HTML_ARTIFACT}/`);
  assert.notEqual(page.url(), beforeCrossArtifact, 'user-activated cross-artifact link navigates the trusted shell');

  await page.goto(`${baseURL}/p/${PROJECT}/${ZIP_ARTIFACT}/`);
  frame = await artifactFrame(page);
  const beforeForm = frame.url();
  const formSubmission = page.waitForRequest(
    (request) => request.method() === 'POST' && request.url() === `${baseURL}/p/${PROJECT}/${HTML_ARTIFACT}/`,
    { timeout: 1_000 },
  ).catch(() => null);
  await frame.getByRole('button', { name: 'Submit form' }).click();
  assert.equal(await formSubmission, null, 'sandboxed form submission sends no request');
  assert.equal(frame.url(), beforeForm, 'sandboxed form submission does not navigate the artifact frame');
  const popupPromise = page.waitForEvent('popup', { timeout: 1_000 }).catch(() => null);
  await frame.locator('#popup').click();
  assert.equal(await popupPromise, null, 'sandboxed content cannot open popups');
});

test('local Mermaid and PlantUML previews render without remote requests', async ({ page }) => {
  const externalRequests = [];
  page.on('request', (request) => {
    if (!request.url().startsWith(baseURL) && !request.url().startsWith('blob:') && !request.url().startsWith('data:')) {
      externalRequests.push(request.url());
    }
  });
  await page.goto(`${baseURL}/p/${PROJECT}/${MARKDOWN_ARTIFACT}/`);
  await expect(page.locator('.mermaid-diagram svg')).toBeVisible({ timeout: 30_000 });
  await expect(page.locator('.plantuml-diagram img[alt="PlantUML diagram"]')).toBeVisible({ timeout: 30_000 });
  assert.deepEqual(externalRequests, [], `diagram rendering made remote requests: ${externalRequests.join(', ')}`);
});
