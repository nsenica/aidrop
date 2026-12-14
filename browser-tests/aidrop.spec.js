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
const evidenceDir = process.env.AIDROP_TEST_ARTIFACTS_DIR || path.join(__dirname, 'test-results');
const documentFixtures = [
  { pathname: 'images/active.svg', label: 'SVG', root: 'svg', safeTitle: 'safe SVG', scriptTitle: 'svg-script-ran', parentMarker: 'svgTouched' },
  { pathname: 'documents/page.xhtml', label: 'XHTML', root: 'html', safeTitle: 'safe XHTML', scriptTitle: 'xhtml-script-ran', parentMarker: 'xhtmlTouched' },
  { pathname: 'documents/page.xml', label: 'XML', root: 'body', nativeInertScript: true },
];
let fixture;
let browserEvidence;

function writeBrowserEvidence() {
  fs.writeFileSync(path.join(evidenceDir, 'browser-evidence.json'), `${JSON.stringify(browserEvidence, null, 2)}\n`);
}

async function recordLocationOrigin(label, pageOrFrame) {
  const origin = await pageOrFrame.evaluate(() => location.origin);
  browserEvidence.locationOrigins[label] = origin;
  writeBrowserEvidence();
  return origin;
}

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
  const iframe = await page.locator('iframe[title$=" published content"]').elementHandle();
  const frame = await iframe.contentFrame();
  assert.ok(frame, 'artifact iframe should be attached');
  await frame.locator('body').waitFor();
  return frame;
}

async function appendDocumentFrame(page, url, name) {
  await page.evaluate(({ frameName, frameURL }) => {
    const frame = document.createElement('iframe');
    frame.id = frameName;
    frame.name = frameName;
    document.body.append(frame);
    frame.src = frameURL;
  }, { frameName: name, frameURL: url });
  const frame = page.frame({ name });
  assert.ok(frame, `${name} should be attached`);
  await frame.waitForLoadState('domcontentloaded');
  return { frame, name };
}

async function installCSPFreeResponse(page, url) {
  const handler = async (route) => {
    const response = await route.fetch();
    const headers = { ...response.headers() };
    assert.equal(headers['content-security-policy'], 'sandbox', 'control starts with the service sandbox header');
    delete headers['content-security-policy'];
    await route.fulfill({ status: response.status(), headers, body: await response.body() });
  };
  await page.route(url, handler);
  return () => page.unroute(url, handler);
}

async function parentCanReadFrame(page, frameName) {
  return page.evaluate((name) => {
    try {
      return document.getElementById(name).contentWindow.document.documentElement ? 'accessible' : 'blocked';
    } catch (_) {
      return 'blocked';
    }
  }, frameName);
}

async function openArtifactFromTrustedShell(context, url, name) {
  const opener = await context.newPage();
  await opener.goto(`${baseURL}/p/${PROJECT}/${HTML_ARTIFACT}/`);
  await opener.evaluate(({ popupName, popupURL }) => {
    const button = document.createElement('button');
    button.id = `${popupName}-open`;
    button.type = 'button';
    button.textContent = 'Open document';
    button.addEventListener('click', () => { window.__aidropTestPopup = window.open(popupURL, '_blank'); });
    document.body.append(button);
  }, { popupName: name, popupURL: url });
  const popupPromise = opener.waitForEvent('popup');
  await opener.locator(`#${name}-open`).click();
  const popup = await popupPromise;
  await popup.waitForLoadState('domcontentloaded');
  return { opener, popup };
}

test.beforeAll(async ({ browser }) => {
  fixture = await setupArtifacts(baseURL, token);
  const browserVersion = browser.version();
  browserEvidence = {
    browser: { name: 'chromium', version: browserVersion },
    unavailableEngines: ['firefox', 'webkit'],
    baseURL,
    service: 'actual Go binary built from ./cmd/aidrop',
    fixtureRoutes: ['public direct', 'embedded content', 'authenticated extracted file', 'authenticated source'],
    locationOrigins: {},
    policyEvidence: {
      cspFreeActiveScriptControls: [],
      cspSandboxIsolationContexts: [],
      nativeXMLInertnessControl: null,
    },
  };
  fs.mkdirSync(evidenceDir, { recursive: true });
  writeBrowserEvidence();
  console.log(`AI Drop browser evidence: Chromium ${browserVersion}; unavailable engines: Firefox, WebKit`);
});

test.afterAll(async () => {
  if (browserEvidence) writeBrowserEvidence();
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

test('SVG, XHTML, and XML direct routes load with their documented representations', async ({ page }) => {
  for (const documentFixture of documentFixtures) {
    const routes = [
      { name: 'public direct', url: publicPath(documentFixture.pathname) },
      { name: 'embedded content', url: publicContent(documentFixture.pathname) },
      {
        name: 'authenticated extracted file',
        url: `${baseURL}/api/v1/projects/${PROJECT}/artifacts/${ZIP_ARTIFACT}/files/${documentFixture.pathname}`,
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
        assert.equal(response.status(), 200, `${route.name} ${documentFixture.pathname}`);
        await recordLocationOrigin(`direct:${documentFixture.label}:${route.name}`, page);
        if (documentFixture.nativeInertScript) {
          const documentInfo = await page.evaluate(() => ({
            contentType: document.contentType,
            renderedText: document.documentElement.textContent,
          }));
          assert.equal(documentInfo.contentType, 'application/xml', `${route.name} keeps XML MIME`);
          assert.match(documentInfo.renderedText, /xml-script-ran/, `${route.name} retains the XML fixture's inert script payload`);
        } else {
          await expect.poll(() => page.title()).not.toMatch(/script-ran/);
          assert.equal(await page.title(), documentFixture.safeTitle, `${route.name} ${documentFixture.label} script stays blocked`);
        }
      } finally {
        if (route.authenticated) await page.unroute(route.url, authorize);
      }
    }
  }
});

test('CSP-free controls prove SVG and XHTML scripts are executable and XML is natively inert', async ({ page }) => {
  for (const documentFixture of documentFixtures.filter((item) => !item.nativeInertScript)) {
    const url = publicContent(documentFixture.pathname);
    await page.goto(`${baseURL}/p/${PROJECT}/${HTML_ARTIFACT}/`);
    const removeCSP = await installCSPFreeResponse(page, url);
    try {
      const responsePromise = page.waitForResponse((response) => response.url() === url);
      const { frame } = await appendDocumentFrame(page, url, `control-${documentFixture.label.toLowerCase()}`);
      await frame.locator(documentFixture.root).waitFor({ state: 'attached' });
      const response = await responsePromise;
      assert.equal(response.headers()['content-security-policy'], undefined, `${documentFixture.label} control response omits the sandbox header`);
      assert.equal(await frame.evaluate(() => document.title), documentFixture.scriptTitle, `${documentFixture.label} script runs when CSP is removed`);
      const origin = await recordLocationOrigin(`csp-free-control:${documentFixture.label}:iframe`, frame);
      assert.equal(origin, new URL(baseURL).origin, `${documentFixture.label} control is same-origin without CSP`);
      browserEvidence.policyEvidence.cspFreeActiveScriptControls.push(`${documentFixture.label}: script executed after removing only Content-Security-Policy`);
      writeBrowserEvidence();
    } finally {
      await removeCSP();
    }
  }

  const xmlFixture = documentFixtures.find((item) => item.nativeInertScript);
  const xmlURL = publicContent(xmlFixture.pathname);
  await page.goto(`${baseURL}/p/${PROJECT}/${HTML_ARTIFACT}/`);
  const removeCSP = await installCSPFreeResponse(page, xmlURL);
  try {
    const response = await page.goto(xmlURL);
    assert.equal(response.headers()['content-security-policy'], undefined, 'XML control response omits the sandbox header');
    assert.equal(await page.evaluate(() => document.contentType), 'application/xml', 'control remains an XML document');
    assert.match(await page.evaluate(() => document.documentElement.textContent), /xml-script-ran/);
    assert.notEqual(await page.title(), 'xml-script-ran', 'generic XML script element remains natively inert without CSP');
    await recordLocationOrigin('csp-free-control:XML:direct', page);
    browserEvidence.policyEvidence.nativeXMLInertnessControl = 'The XML response contained the script payload with CSP removed, but the browser did not execute it.';
    writeBrowserEvidence();
  } finally {
    await removeCSP();
  }
});

test('CSP sandbox isolates SVG, XHTML, and XML in unsandboxed iframes and openers', async ({ page, context }) => {
  for (const documentFixture of documentFixtures) {
    const url = publicContent(documentFixture.pathname);
    const iframeName = `sandbox-${documentFixture.label.toLowerCase()}`;
    await page.goto(`${baseURL}/p/${PROJECT}/${HTML_ARTIFACT}/`);
    const frameResponsePromise = page.waitForResponse((response) => response.url() === url);
    const { frame } = await appendDocumentFrame(page, url, iframeName);
    const frameResponse = await frameResponsePromise;
    assert.equal(frameResponse.headers()['content-security-policy'], 'sandbox', `${documentFixture.label} iframe gets the service CSP sandbox`);
    assert.equal(await page.locator(`#${iframeName}`).getAttribute('sandbox'), null, `${documentFixture.label} iframe has no parent-added sandbox attribute`);
    if (!documentFixture.nativeInertScript) await frame.locator(documentFixture.root).waitFor({ state: 'attached' });
    else assert.equal(await frame.evaluate(() => document.contentType), 'application/xml', 'isolated frame remains an XML document');
    assert.equal(await parentCanReadFrame(page, iframeName), 'blocked', `${documentFixture.label} response CSP blocks parent DOM access`);
    await assertStorageBlocked(frame, `${documentFixture.label} sandboxed iframe`);
    await recordLocationOrigin(`sandbox:${documentFixture.label}:iframe`, frame);
    browserEvidence.policyEvidence.cspSandboxIsolationContexts.push(`${documentFixture.label}: CSP sandbox response blocks iframe parent DOM and storage access; iframe has no sandbox attribute`);
    if (documentFixture.nativeInertScript) {
      assert.match(await frame.evaluate(() => document.documentElement.textContent), /xml-script-ran/);
    } else {
      assert.equal(await frame.evaluate(() => document.title), documentFixture.safeTitle, `${documentFixture.label} script stays blocked with CSP`);
      assert.equal(await page.locator('body').getAttribute(`data-${documentFixture.parentMarker}`), null, `${documentFixture.label} cannot alter the trusted shell`);
    }
    writeBrowserEvidence();

    const popupName = `sandbox-popup-${documentFixture.label.toLowerCase()}`;
    const { opener, popup } = await openArtifactFromTrustedShell(context, url, popupName);
    try {
      if (!documentFixture.nativeInertScript) await popup.locator(documentFixture.root).waitFor({ state: 'attached' });
      const openerAccess = await opener.evaluate(() => {
        try {
          return window.__aidropTestPopup.document.documentElement ? 'accessible' : 'blocked';
        } catch (_) {
          return 'blocked';
        }
      });
      assert.equal(openerAccess, 'blocked', `${documentFixture.label} response CSP blocks opener DOM access`);
      await assertStorageBlocked(popup, `${documentFixture.label} sandboxed opener`);
      await recordLocationOrigin(`sandbox:${documentFixture.label}:opener`, popup);
      browserEvidence.policyEvidence.cspSandboxIsolationContexts.push(`${documentFixture.label}: CSP sandbox response blocks opener DOM and storage access`);
      if (documentFixture.nativeInertScript) {
        assert.equal(await popup.evaluate(() => document.contentType), 'application/xml', 'isolated opener remains an XML document');
        assert.match(await popup.evaluate(() => document.documentElement.textContent), /xml-script-ran/);
      } else {
        assert.equal(await popup.evaluate(() => document.title), documentFixture.safeTitle, `${documentFixture.label} script stays blocked in opener navigation`);
        assert.equal(await opener.locator('body').getAttribute(`data-${documentFixture.parentMarker}`), null, `${documentFixture.label} cannot alter the trusted opener`);
      }
      writeBrowserEvidence();
    } finally {
      await popup.close();
      await opener.close();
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
  await page.getByRole('button', { name: 'Comments' }).click();
  await frame.locator('#cross-link').click();
  await expect(page.getByText('Linked artifact suggestion')).toBeVisible();
  assert.equal(page.url(), beforeCrossArtifact, 'a child link cannot replace the trusted shell');
  await page.getByRole('button', { name: 'Open linked artifact' }).click();
  await expect(page.locator('#review-shell')).toHaveAttribute('data-artifact', HTML_ARTIFACT);
  assert.notEqual(page.url(), beforeCrossArtifact, 'trusted shell confirmation opens the linked artifact');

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
  const markdownFrame = page.frameLocator('#artifact-frame');
  await expect(markdownFrame.locator('.mermaid-diagram svg')).toBeVisible({ timeout: 30_000 });
  await expect(markdownFrame.locator('.plantuml-diagram img[alt="PlantUML diagram"]')).toBeVisible({ timeout: 30_000 });
  assert.deepEqual(externalRequests, [], `diagram rendering made remote requests: ${externalRequests.join(', ')}`);
});

test('public catalog Open artifact links have distinct accessible names and destinations', async ({ page }) => {
  const projectPath = `/p/${PROJECT}/`;
  const artifacts = [HTML_ARTIFACT, ZIP_ARTIFACT, MARKDOWN_ARTIFACT];
  await page.goto(projectPath);
  await expect(page.getByRole('link').filter({ hasText: 'Open artifact' })).toHaveCount(artifacts.length);

  for (const artifact of artifacts) {
    const title = page.getByRole('link', { name: artifact, exact: true });
    const card = page.getByRole('listitem').filter({ has: title });
    const action = card.getByRole('link').filter({ hasText: 'Open artifact' });
    const destination = `${projectPath}${artifact}/`;

    await expect(action).toBeVisible();
    await expect(action).toHaveText('Open artifact ↗');
    await expect(action).toHaveAccessibleName(`Open artifact: ${artifact}`);
    await expect(title).toHaveAttribute('href', destination);
    await expect(action).toHaveAttribute('href', destination);

    await title.focus();
    await page.keyboard.press('Tab');
    await expect(action).toBeFocused();
    await page.keyboard.press('Enter');
    await expect(page).toHaveURL(destination);
    await page.goBack();
  }
});
