const assert = require('node:assert/strict');

const PROJECT = 'demo';
const HTML_ARTIFACT = 'page';
const ZIP_ARTIFACT = 'site';
const MARKDOWN_ARTIFACT = 'diagrams';

function crc32(buffer) {
  let crc = 0xffffffff;
  for (const byte of buffer) {
    crc ^= byte;
    for (let bit = 0; bit < 8; bit += 1) {
      crc = (crc >>> 1) ^ (0xedb88320 & -(crc & 1));
    }
  }
  return (crc ^ 0xffffffff) >>> 0;
}

function makeZip(entries) {
  const local = [];
  const central = [];
  let offset = 0;
  for (const [name, value] of Object.entries(entries)) {
    const filename = Buffer.from(name);
    const contents = Buffer.isBuffer(value) ? value : Buffer.from(value);
    const crc = crc32(contents);
    const header = Buffer.alloc(30);
    header.writeUInt32LE(0x04034b50, 0);
    header.writeUInt16LE(20, 4);
    header.writeUInt16LE(0, 6);
    header.writeUInt16LE(0, 8);
    header.writeUInt16LE(0, 10);
    header.writeUInt16LE(0, 12);
    header.writeUInt32LE(crc, 14);
    header.writeUInt32LE(contents.length, 18);
    header.writeUInt32LE(contents.length, 22);
    header.writeUInt16LE(filename.length, 26);
    header.writeUInt16LE(0, 28);
    local.push(header, filename, contents);

    const directory = Buffer.alloc(46);
    directory.writeUInt32LE(0x02014b50, 0);
    directory.writeUInt16LE(20, 4);
    directory.writeUInt16LE(20, 6);
    directory.writeUInt16LE(0, 8);
    directory.writeUInt16LE(0, 10);
    directory.writeUInt16LE(0, 12);
    directory.writeUInt16LE(0, 14);
    directory.writeUInt32LE(crc, 16);
    directory.writeUInt32LE(contents.length, 20);
    directory.writeUInt32LE(contents.length, 24);
    directory.writeUInt16LE(filename.length, 28);
    directory.writeUInt16LE(0, 30);
    directory.writeUInt16LE(0, 32);
    directory.writeUInt16LE(0, 34);
    directory.writeUInt16LE(0, 36);
    directory.writeUInt32LE(0, 38);
    directory.writeUInt32LE(offset, 42);
    central.push(directory, filename);
    offset += header.length + filename.length + contents.length;
  }
  const centralSize = central.reduce((size, part) => size + part.length, 0);
  const end = Buffer.alloc(22);
  end.writeUInt32LE(0x06054b50, 0);
  end.writeUInt16LE(0, 4);
  end.writeUInt16LE(0, 6);
  end.writeUInt16LE(Object.keys(entries).length, 8);
  end.writeUInt16LE(Object.keys(entries).length, 10);
  end.writeUInt32LE(centralSize, 12);
  end.writeUInt32LE(offset, 16);
  end.writeUInt16LE(0, 20);
  return Buffer.concat([...local, ...central, end]);
}

const standaloneHTML = Buffer.from(`<!doctype html>
<html><head><meta charset="utf-8"><title>AI Drop browser fixture</title></head>
<body>
<h1 id="heading">Standalone HTML</h1>
<p id="status">waiting</p>
<form action="/p/demo/page/" method="post"><button type="submit">Submit form</button></form>
<button id="popup" type="button" onclick="window.open('/p/demo/page/')">Open popup</button>
<script>
document.body.dataset.scriptRan = 'yes';
document.getElementById('status').textContent = 'script executed';
try { parent.document.body.dataset.parentTouched = 'yes'; } catch (_) {}
try { window.top.document.body.dataset.topTouched = 'yes'; } catch (_) {}
try { if (window.opener) window.opener.document.body.dataset.openerTouched = 'yes'; } catch (_) {}
</script>
</body></html>`);

const logoSVG = Buffer.from('<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24"><circle cx="12" cy="12" r="10" fill="green"/></svg>');
const activeSVG = Buffer.from('<svg xmlns="http://www.w3.org/2000/svg"><title>safe SVG</title><script>document.title="svg-script-ran"; parent.document.body.dataset.svgTouched="yes"</script><rect width="10" height="10"/></svg>');
const xhtml = Buffer.from('<?xml version="1.0"?><html xmlns="http://www.w3.org/1999/xhtml"><head><title>safe XHTML</title></head><body><script>document.title="xhtml-script-ran"; parent.document.body.dataset.xhtmlTouched="yes"</script><p>XHTML fixture</p></body></html>');
const xml = Buffer.from('<?xml version="1.0"?><root><script id="native-inert-script">document.title="xml-script-ran"; parent.document.body.dataset.xmlTouched="yes"</script><value>XML fixture</value></root>');
const unknown = Buffer.from('unknown-file-download');

const zipEntries = {
  'index.html': `<!doctype html><html><body>
<h1>ZIP site</h1><p id="module-status">waiting</p>
<a id="nested-link" href="nested/">Nested page</a>
<a id="cross-link" href="/p/demo/page/">Cross artifact</a>
<form action="/p/demo/page/" method="post"><button type="submit">Submit form</button></form>
<button id="popup" type="button" onclick="window.open('/p/demo/page/')">Open popup</button>
<img id="logo" src="images/logo.svg" alt="Logo">
<script type="module" src="js/app.mjs"></script></body></html>`,
  'js/app.mjs': `document.body.dataset.moduleRan = 'yes'; document.getElementById('module-status').textContent = 'module executed';`,
  'images/logo.svg': logoSVG,
  'images/active.svg': activeSVG,
  'documents/page.xhtml': xhtml,
  'documents/page.xml': xml,
  'downloads/blob.aidrop-unknown': unknown,
  'nested/index.html': '<!doctype html><html><body><h1 id="nested">Nested page</h1><a href="../">Root</a></body></html>',
};

const markdown = Buffer.from(`# Local diagrams\n\nMermaid:\n\n\`\`\`mermaid\nflowchart LR\n  A[Upload] --> B[Preview]\n\`\`\`\n\nPlantUML:\n\n\`\`\`plantuml\n@startuml\nAlice -> Bob: Review\n@enduml\n\`\`\`\n`);

async function upload(baseURL, token, path, contentType, body) {
  const response = await fetch(`${baseURL}${path}`, {
    method: 'POST',
    headers: { authorization: `Bearer ${token}`, 'content-type': contentType },
    body,
  });
  const text = await response.text();
  assert.equal(response.status, 201, `POST ${path}: ${response.status} ${text}`);
  return JSON.parse(text);
}

async function setupArtifacts(baseURL, token) {
  const zip = makeZip(zipEntries);
  await upload(baseURL, token, `/api/v1/projects/${PROJECT}/artifacts/${HTML_ARTIFACT}`, 'text/html; charset=utf-8', standaloneHTML);
  await upload(baseURL, token, `/api/v1/projects/${PROJECT}/artifacts/${ZIP_ARTIFACT}`, 'application/zip', zip);
  await upload(baseURL, token, `/api/v1/projects/${PROJECT}/artifacts/${MARKDOWN_ARTIFACT}`, 'text/markdown; charset=utf-8', markdown);
  return { standaloneHTML, zip, markdown, logoSVG, activeSVG, xhtml, xml, unknown };
}

module.exports = {
  PROJECT,
  HTML_ARTIFACT,
  ZIP_ARTIFACT,
  MARKDOWN_ARTIFACT,
  makeZip,
  setupArtifacts,
};
