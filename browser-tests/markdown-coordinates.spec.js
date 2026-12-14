const { createHash } = require('node:crypto');
const { execFileSync } = require('node:child_process');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { test, expect } = require('playwright/test');

const repo = path.resolve(__dirname, '..');
const fixture = require('../internal/mdview/testdata/coordinates.json');
const bytes = Buffer.from(fixture.source);
const bomSource = '\uFEFFfirst\rsecond';
const revision = { artifact_id: 'fixture-artifact', revision_id: 'fixture-r1' };
const adapterPath = '/__markdown-proof__/selection.mjs';
let scratch;
let manifest;
let markdownChildPath;

function markdownPath(slug, identity) {
  return `/_aidrop/revisions/markdown-proof/${slug}/${identity.revision_id}/content/`;
}

function validate(candidate = {}) {
  const output = execFileSync(path.join(scratch, 'markdown-proof'), {
    input: JSON.stringify({ revision, source: fixture.source, ...candidate }),
  });
  return JSON.parse(output);
}

function byteRange(text, after = 0) {
  const start = bytes.indexOf(Buffer.from(text), after);
  expect(start).toBeGreaterThanOrEqual(0);
  return { start_byte: start, end_byte: start + Buffer.byteLength(text) };
}

async function bindProof(page, projection) {
  await page.route(`**${adapterPath}`, route => route.fulfill({
    path: path.join(repo, 'internal/mdview/selection.mjs'),
    contentType: 'text/javascript',
  }));
  await page.evaluate(async ({ path, manifest }) => {
    const { bindMarkdownSelections } = await import(path);
    const original = Uint8Array.from(atob(document.getElementById('markdown-source-data').value), c => c.charCodeAt(0));
    window.markdownProof = bindMarkdownSelections(
      document.querySelector('.prose'), document.getElementById('markdown-source'), original, manifest,
    );
  }, { path: adapterPath, manifest: projection });
}

async function openProof(page, setup) {
  await page.goto(markdownChildPath);
  const prose = page.getByRole('article', { name: 'Rendered Markdown' });
  await expect(prose.locator('.mermaid-diagram svg')).toBeVisible({ timeout: 30_000 });
  await expect(prose.locator('.plantuml-diagram img')).toBeVisible({ timeout: 30_000 });
  await expect(prose.locator('pre > code.language-puml')).toHaveCount(0);
  if (setup) await setup(prose);
  await bindProof(page, manifest);
  return prose;
}

async function selectContents(locator) {
  return locator.evaluate(element => {
    const range = document.createRange();
    range.selectNodeContents(element);
    const selection = window.getSelection();
    selection.removeAllRanges();
    selection.addRange(range);
    return window.markdownProof.captureRendered(selection.getRangeAt(0));
  });
}

async function attach(testInfo, evidence) {
  await testInfo.attach('markdown-coordinate-evidence', { body: JSON.stringify(evidence, null, 2), contentType: 'application/json' });
}

async function publishFixture(slug, bytes) {
  const baseURL = process.env.AIDROP_TEST_BASE_URL;
  const authorization = `Bearer ${process.env.AIDROP_TEST_TOKEN}`;
  const artifact = `${baseURL}/api/v1/projects/markdown-proof/artifacts/${slug}`;
  const response = await fetch(artifact, {
    method: 'POST', headers: { authorization, 'content-type': 'text/markdown; charset=utf-8' }, body: bytes,
  });
  const responseText = await response.text();
  let identity;
  if (response.status === 201) identity = JSON.parse(responseText);
  // Playwright can restart the worker against the same isolated service.
  // A preexisting upload is reusable only if its source is still identical.
  expect([201, 409], responseText).toContain(response.status);
  const source = await fetch(`${artifact}/source`, { headers: { authorization } });
  expect(source.status).toBe(200);
  expect(Buffer.from(await source.arrayBuffer())).toEqual(bytes);
  if (!identity) {
    const shell = await fetch(`${baseURL}/p/markdown-proof/${slug}/`);
    expect(shell.status).toBe(200);
    identity = {
      artifact_id: shell.headers.get('x-ai-drop-artifact-id'),
      revision_id: shell.headers.get('x-ai-drop-revision-id'),
    };
  }
  return identity;
}

test.beforeAll(async () => {
  expect(createHash('sha256').update(bytes).digest('hex')).toBe(fixture.source_sha256);
  const runtimeRoot = process.env.AIDROP_TEST_RUNTIME_DIR || os.tmpdir();
  fs.mkdirSync(runtimeRoot, { recursive: true });
  scratch = fs.mkdtempSync(path.join(runtimeRoot, 'aidrop-markdown-proof-'));
  execFileSync('go', ['build', '-o', path.join(scratch, 'markdown-proof'), './browser-tests/markdown-proof'], { cwd: repo });
  manifest = validate();
  expect(manifest.origin).toEqual({ ...revision, source_sha256: fixture.source_sha256 });
  const identity = await publishFixture('coordinates', bytes);
  markdownChildPath = markdownPath('coordinates', identity);
});

test.afterAll(() => {
  if (scratch) fs.rmSync(scratch, { recursive: true, force: true });
});

test('native rendered ranges preserve block identity, inline gaps and Unicode', async ({ page }, testInfo) => {
  const prose = await openProof(page);
  const repeats = prose.getByText('echo and echo', { exact: true });
  const anchors = [];
  for (const [paragraph, start] of [[0, 9], [1, 0]]) {
    const { selection } = await repeats.nth(paragraph).evaluate((element, start) => {
      const range = document.createRange();
      range.setStart(element.firstChild, start);
      range.setEnd(element.firstChild, start + 4);
      return window.markdownProof.captureRendered(range);
    }, start);
    expect(selection).toMatchObject({ block: paragraph + 2, start_utf16: start, end_utf16: start + 4, quote: 'echo' });
    const text = byteRange('echo and echo', paragraph === 0 ? 0 : byteRange('echo and echo').end_byte);
    const anchor = validate({ rendered: selection });
    expect(anchor).toMatchObject({ origin: manifest.origin, provenance: 'rendered_projection',
      contributions: [{ start_byte: text.start_byte + start, end_byte: text.start_byte + start + 4 }] });
    anchors.push(anchor);
  }

  const { selection } = await prose.getByText('Before', { exact: false }).evaluate(element => {
    const range = document.createRange();
    const tail = [...element.childNodes].find(node => node.nodeType === Node.TEXT_NODE && node.textContent.includes('🚀'));
    range.setStart(element.querySelector('a').firstChild, 0);
    range.setEnd(tail, tail.textContent.indexOf('🚀') + '🚀'.length);
    return window.markdownProof.captureRendered(range);
  });
  expect(selection.quote).toBe('linked strong & 🚀');
  const inline = validate({ rendered: selection });
  expect(inline).toMatchObject({ provenance: 'rendered_projection',
    contributions: [byteRange('linked '), byteRange('strong'), byteRange(' &amp; &#x1F680;')] });

  const soft = await selectContents(prose.getByText('Soft line with', { exact: false }));
  expect(soft.selection.quote).toBe('Soft line with é 😀\nnext line ≂̸.');
  expect(validate({ rendered: soft.selection })).toMatchObject({ contributions: [
    byteRange('Soft line with é 😀\r\nnext line &NotEqualTilde;.'),
  ] });
  const split = await prose.getByText('Soft line with', { exact: false }).evaluate(element => {
    const range = document.createRange();
    const start = element.firstChild.textContent.indexOf('😀');
    range.setStart(element.firstChild, start);
    range.setEnd(element.firstChild, start + 1);
    return window.markdownProof.captureRendered(range);
  });
  expect(validate({ rendered: split.selection })).toEqual({ reason: 'split_token' });
  await attach(testInfo, { anchors, inline, soft: validate({ rendered: soft.selection }), split: 'split_token' });
});

test('unsupported and changed DOM offers source first and keeps revision fallback explicit', async ({ page }, testInfo) => {
  const prose = await openProof(page);
  const outcomes = {};
  for (const [selector, reason] of [
    ['td', 'unsupported_table'], ['li', 'unsupported_list'],
    ['pre > code.language-go', 'unsupported_code_block'], ['p:has-text("Raw inline markup")', 'unsupported_inline'],
  ]) {
    outcomes[reason] = await selectContents(prose.locator(selector).first());
    expect(outcomes[reason]).toEqual({ reason, next: 'source_pane' });
  }
  expect(await prose.locator('a').filter({ hasText: 'unsafe destination' }).getAttribute('href')).toBe('');
  await expect(prose.locator(':scope > script, :scope > p > span')).toHaveCount(0);
  expect(await page.evaluate(() => window.fixtureScriptRan)).toBeUndefined();

  outcomes.multi_block = await prose.evaluate(article => {
    const range = document.createRange();
    range.setStart(article.querySelector('h1').firstChild, 0);
    range.setEnd(article.querySelector('p').firstChild, 4);
    return window.markdownProof.captureRendered(range);
  });
  expect(outcomes.multi_block).toEqual({ reason: 'multi_block', next: 'source_pane' });

  outcomes.dynamic_selection = await prose.getByText('echo and echo').first().evaluate(element => {
    const original = element.textContent;
    element.textContent = 'New text in the same position';
    element.textContent = original;
    const range = document.createRange();
    range.selectNodeContents(element);
    return window.markdownProof.captureRendered(range);
  });
  expect(outcomes.dynamic_selection).toEqual({ reason: 'dynamic_selection', next: 'source_pane' });

  await page.evaluate(() => window.markdownProof.openSource());
  await expect(page.getByRole('textbox', { name: 'Original Markdown source' })).toBeFocused();
  expect(await page.evaluate(() => window.markdownProof.captureSource())).toEqual({
    reason: 'empty_selection', next: 'revision_only',
  });
  const fallback = await page.evaluate(() => window.markdownProof.revisionFallback());
  expect(fallback).toEqual({ kind: 'revision_only', origin: manifest.origin });

  const ambiguous = await openProof(page, async article => {
    await article.getByText('echo and echo').first().evaluate(element => element.before(element.cloneNode(true)));
  });
  outcomes.ambiguous_match = await selectContents(ambiguous.getByText('echo and echo').first());
  expect(outcomes.ambiguous_match).toEqual({ reason: 'ambiguous_match', next: 'source_pane' });
  await attach(testInfo, { outcomes, fallback });
});

test('source pane keyboard selection and copy lead to exact original-byte validation', async ({ page, context }, testInfo) => {
  await context.grantPermissions(['clipboard-read', 'clipboard-write']);
  const prose = await openProof(page);
  expect(await selectContents(prose.locator('td').first())).toEqual({ reason: 'unsupported_table', next: 'source_pane' });
  await page.evaluate(() => window.markdownProof.openSource());
  const textarea = page.getByRole('textbox', { name: 'Original Markdown source' });
  await expect(textarea).toBeFocused();
  await page.keyboard.press('Control+a');
  const selected = await textarea.evaluate(element => element.value.slice(element.selectionStart, element.selectionEnd));
  expect(selected).toBe(fixture.source.replaceAll('\r\n', '\n'));
  await page.keyboard.press('Control+c');
  await expect.poll(() => page.evaluate(() => navigator.clipboard.readText())).toBe(selected);
  const all = await page.evaluate(() => window.markdownProof.captureSource());
  expect(validate({ exact: all.selection })).toMatchObject({
    start_byte: 0, end_byte: bytes.length, quote: fixture.source, provenance: 'verified_source',
  });

  const line = '| cell | ready |';
  await textarea.evaluate((element, line) => {
    const start = element.value.indexOf(line);
    element.setSelectionRange(start, start + line.length + 1);
  }, line);
  const { selection } = await page.evaluate(() => window.markdownProof.captureSource());
  const anchor = validate({ exact: selection });
  expect(anchor).toMatchObject({ ...byteRange(line + '\r\n'), quote: line + '\r\n', provenance: 'verified_source' });
  expect(validate({ exact: { ...selection, quote: line + '\n' } })).toEqual({ reason: 'quote_mismatch' });

  await textarea.evaluate(element => {
    const start = element.value.indexOf('😀');
    element.setSelectionRange(start + 1, start + 2);
  });
  expect(await page.evaluate(() => window.markdownProof.captureSource())).toEqual({ reason: 'split_token', next: 'revision_only' });

  await page.getByRole('button', { name: 'Copy source' }).click();
  await expect.poll(() => page.evaluate(() => navigator.clipboard.readText())).toBe(fixture.source);
  await attach(testInfo, { keyboardSelectionUTF16: selected.length, anchor, copySHA256: fixture.source_sha256 });
});

test('source pane preserves a leading BOM and recovers a lone CR', async ({ page, context }) => {
  const input = { source: bomSource, revision: { ...revision, artifact_id: 'fixture-bom' } };
  const identity = await publishFixture('bom', Buffer.from(bomSource));
  await context.grantPermissions(['clipboard-read', 'clipboard-write']);
  await page.goto(markdownPath('bom', identity));
  await bindProof(page, validate(input));
  await page.evaluate(() => window.markdownProof.openSource());
  const textarea = page.getByRole('textbox', { name: 'Original Markdown source' });
  await expect(textarea).toHaveValue('\uFEFFfirst\nsecond');
  await page.getByRole('button', { name: 'Copy source' }).click();
  await expect.poll(() => page.evaluate(() => navigator.clipboard.readText())).toBe(bomSource);
  const { selection } = await page.evaluate(() => window.markdownProof.captureSource());
  expect(validate({ ...input, exact: selection })).toMatchObject({
    start_byte: 0, end_byte: Buffer.byteLength(bomSource), quote: bomSource, provenance: 'verified_source',
  });
});

test('local diagrams direct selection to their own original fence', async ({ page }, testInfo) => {
  const prose = await openProof(page);
  const anchors = [];
  for (const [selector, fence] of [
    ['.mermaid-diagram', '```mermaid\r\nflowchart LR\r\n  A[Upload] --> B[Preview]\r\n```\r\n'],
    ['.plantuml-diagram', '~~~puml\r\n@startuml\r\nAlice -> Bob: Review\r\n@enduml\r\n~~~\r\n'],
  ]) {
    const fallback = selector === '.mermaid-diagram'
      ? await selectContents(prose.locator(selector))
      : await prose.locator(`${selector} img`).evaluate(image => window.markdownProof.diagramFallback(image));
    const range = byteRange(fence);
    expect(fallback).toEqual({ reason: 'rendered_diagram', next: 'source_pane', source_range: range });
    const { selection } = await page.evaluate(range => {
      window.markdownProof.openSource(range);
      return window.markdownProof.captureSource();
    }, fallback.source_range);
    const anchor = validate({ exact: selection });
    expect(anchor).toMatchObject({ ...range, quote: fence, provenance: 'verified_source' });
    anchors.push(anchor);
  }
  await attach(testInfo, { anchors });
});

test('tab-separated diagram metadata preserves neighboring Mermaid fence hints', async ({ page }, testInfo) => {
  const fences = [
    '```mermaid\tmetadata\nflowchart LR\n  A[First] --> B[Node]\n```\n',
    '```mermaid\nflowchart LR\n  C[Second] --> D[Node]\n```\n',
  ];
  const source = fences.join('\n');
  const input = { source, revision: { ...revision, artifact_id: 'fixture-mixed-mermaid' } };
  const identity = await publishFixture('mixed-mermaid', Buffer.from(source));
  await page.goto(markdownPath('mixed-mermaid', identity));
  const diagrams = page.locator('.prose .mermaid-diagram');
  await expect(diagrams.locator('svg')).toHaveCount(fences.length, { timeout: 30_000 });
  await bindProof(page, validate(input));

  const ranges = fences.map(fence => {
    const start = Buffer.byteLength(source.slice(0, source.indexOf(fence)));
    return { start_byte: start, end_byte: start + Buffer.byteLength(fence) };
  });
  const fallbacks = [];
  for (const [index] of fences.entries()) {
    fallbacks.push(await selectContents(diagrams.nth(index)));
  }
  expect(fallbacks).toEqual(ranges.map(source_range => ({
    reason: 'rendered_diagram', next: 'source_pane', source_range,
  })));

  const anchors = [];
  for (const [index, fence] of fences.entries()) {
    const { selection } = await page.evaluate(range => {
      window.markdownProof.openSource(range);
      return window.markdownProof.captureSource();
    }, fallbacks[index].source_range);
    const anchor = validate({ ...input, exact: selection });
    expect(anchor).toMatchObject({ ...ranges[index], quote: fence, provenance: 'verified_source' });
    anchors.push(anchor);
  }
  await attach(testInfo, { fallbacks, anchors });
});
