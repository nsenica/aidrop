const { execFileSync, spawn } = require('node:child_process');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');

const repoRoot = path.resolve(__dirname, '..');
const port = Number(process.env.AIDROP_TEST_PORT || 17420);
const baseURL = `http://127.0.0.1:${port}`;
const token = process.env.AIDROP_TEST_TOKEN || 'aidrop-browser-suite-token';
const runtimeRoot = process.env.AIDROP_TEST_RUNTIME_DIR || os.tmpdir();
const artifactDir = process.env.AIDROP_TEST_ARTIFACTS_DIR || path.join(__dirname, 'test-results');

function delay(milliseconds) {
  return new Promise((resolve) => setTimeout(resolve, milliseconds));
}

function serviceExited(service) {
  return service.exitCode !== null || service.signalCode !== null;
}

function waitForExit(service, milliseconds) {
  return new Promise((resolve) => {
    const onExit = () => {
      clearTimeout(timeout);
      resolve(true);
    };
    const timeout = setTimeout(() => {
      service.off('exit', onExit);
      resolve(false);
    }, milliseconds);
    service.once('exit', onExit);
    if (serviceExited(service)) onExit();
  });
}

async function stopService(service) {
  if (!service || serviceExited(service)) return;

  service.kill('SIGTERM');
  if (!await waitForExit(service, 10_000)) {
    service.kill('SIGKILL');
    await waitForExit(service, 2_000);
  }
}

async function waitForHealth(service, stderr) {
  const deadline = Date.now() + 120_000;
  while (Date.now() < deadline) {
    if (serviceExited(service)) {
      throw new Error(`AI Drop exited before becoming ready: ${stderr.join('')}`);
    }
    try {
      const response = await fetch(`${baseURL}/healthz`, { signal: AbortSignal.timeout(1_000) });
      if (response.ok) return;
    } catch (_) {}
    await delay(150);
  }
  throw new Error(`Timed out waiting for AI Drop at ${baseURL}: ${stderr.join('')}`);
}

async function globalSetup() {
  fs.mkdirSync(runtimeRoot, { recursive: true });
  fs.mkdirSync(artifactDir, { recursive: true });
  const tempRoot = fs.mkdtempSync(path.join(runtimeRoot, 'aidrop-browser-suite-'));
  const binaryPath = path.join(tempRoot, 'aidrop');
  const dataDir = process.env.AIDROP_TEST_DATA_DIR || path.join(tempRoot, 'data');
  const stderr = [];
  let service;

  try {
    execFileSync('go', ['build', '-o', binaryPath, './cmd/aidrop'], {
      cwd: repoRoot,
      env: process.env,
      stdio: 'inherit',
    });
    service = spawn(binaryPath, [], {
      cwd: repoRoot,
      env: {
        ...process.env,
        AIDROP_LISTEN_ADDR: `127.0.0.1:${port}`,
        AIDROP_DATA_DIR: dataDir,
        AIDROP_BEARER_TOKEN: token,
      },
      stdio: ['ignore', 'ignore', 'pipe'],
    });
    service.stderr.on('data', (chunk) => stderr.push(chunk.toString()));
    await waitForHealth(service, stderr);
  } catch (error) {
    await stopService(service);
    fs.rmSync(tempRoot, { recursive: true, force: true });
    throw error;
  }

  process.env.AIDROP_TEST_BASE_URL = baseURL;
  process.env.AIDROP_TEST_TOKEN = token;
  process.env.AIDROP_TEST_DATA_DIR = dataDir;
  console.log(`AI Drop browser service ready at ${baseURL} with isolated storage`);

  return async () => {
    await stopService(service);
    // tempRoot is always created by this setup. A caller-provided data directory
    // is kept outside tempRoot and is never removed by the suite.
    fs.rmSync(tempRoot, { recursive: true, force: true });
  };
}

module.exports = globalSetup;
