import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { once } from 'node:events';
import { access, mkdir, mkdtemp, readFile, rm, writeFile } from 'node:fs/promises';
import { createServer } from 'node:http';
import { isAbsolute, join } from 'node:path';
import { setTimeout as sleep } from 'node:timers/promises';
import { fileURLToPath } from 'node:url';
import { connectCDP, stopChrome, until } from './cdp.mjs';
import { extensionID, hostName, nativeWire } from './native-wire.mjs';

const extension = fileURLToPath(new URL('../../internal/browser/extension/', import.meta.url));
const hostScript = fileURLToPath(new URL('./native-host.mjs', import.meta.url));
const chromePath = process.env.CHROME_BIN;
const display = process.env.DISPLAY;
const headless = process.env.CHROME_HEADLESS === '1';
const noSandbox = process.env.CHROME_NO_SANDBOX === '1';
const foregroundText = 'foreground';
const backgroundText = 'background fixture text';

const recorder = `<script>
  globalThis.record = [];
  function recordEvent(e) {
    record.push({type: e.type, visibility: document.visibilityState,
      focused: document.hasFocus(), trusted: e.isTrusted,
      value: document.querySelector('input').value});
  }
  window.addEventListener('blur', recordEvent);
  window.addEventListener('focus', recordEvent);
  document.addEventListener('visibilitychange', recordEvent);
  document.querySelector('input').addEventListener('input', recordEvent);
</script>`;

function fixtureServer() {
  const fixture = createServer((req, res) => {
    // This server is also Chrome's reject-only proxy for anything except our
    // exact fixture origin. Proxy request targets are absolute, never paths.
    const isFixture = req.method === 'GET' &&
      req.headers.host === `127.0.0.1:${fixture.address().port}`;
    if (!isFixture || !['/foreground', '/background', '/favicon.ico'].includes(req.url)) {
      res.writeHead(403).end();
      return;
    }
    if (req.url === '/favicon.ico') {
      res.writeHead(204).end();
      return;
    }
    const isFront = req.url === '/foreground';
    const name = isFront ? 'foreground-field' : 'background-field';
    res.writeHead(200, {
      'Content-Type': 'text/html; charset=utf-8', 'Cache-Control': 'no-store',
      'Content-Security-Policy': "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'",
    }).end(`<!doctype html><meta charset="utf-8"><title>${name}</title>
      <style>html { background: ${isFront ? '#823e22' : '#1d713e'}; }
      input {position:absolute; top:40px; left:40px; width:80%;}</style>
      <input id="${name}" aria-label="${name}">${recorder}`);
  });
  fixture.on('connect', (_req, socket) => socket.destroy());
  return fixture;
}

async function listen(server, ...args) {
  server.listen(...args);
  await once(server, 'listening');
}

function shellQuote(value) {
  return "'" + value.replaceAll("'", "'\\''") + "'";
}

async function setupHome(root, nativeSocket) {
  const [home, profile, config, cache, data, tmp] =
    ['home', 'profile', 'config', 'cache', 'data', 'tmp'].map((part) => join(root, part));
  await Promise.all([home, profile, config, cache, data, tmp].map((dir) => mkdir(dir, { mode: 0o700 })));
  const executable = join(root, 'native-host');
  await writeFile(executable, `#!/bin/sh\nexec ${shellQuote(process.execPath)} ${shellQuote(hostScript)}\n`,
    { mode: 0o700 });
  const manifest = JSON.stringify({
    name: hostName, description: 'Local browser acceptance fixture', path: executable,
    type: 'stdio', allowed_origins: [`chrome-extension://${extensionID}/`],
  });
  for (const base of [profile, ...['google-chrome', 'google-chrome-for-testing', 'chromium'].map(p => join(config,p))]) {
    const dir = join(base, 'NativeMessagingHosts');
    await mkdir(dir, { recursive: true, mode: 0o700 });
    await writeFile(join(dir, `${hostName}.json`), manifest, { mode: 0o600 });
  }
  return {
    profile,
    env: {
      HOME: home, XDG_CONFIG_HOME: config, XDG_CACHE_HOME: cache, XDG_DATA_HOME: data,
      TMPDIR: tmp, PATH: '/usr/bin:/bin', LANG: 'C.UTF-8',
      ...(!headless && { DISPLAY: display }),
      MIRA_TEST_NATIVE_SOCKET: nativeSocket,
      ...(process.env.LD_LIBRARY_PATH && { LD_LIBRARY_PATH: process.env.LD_LIBRARY_PATH }),
    },
  };
}

async function attach(cdp, targetId) {
  const { sessionId } = await cdp('Target.attachToTarget', { targetId, flatten: true });
  const command = (method, params) => cdp(method, params, sessionId);
  return {
    command,
    async eval(expression) {
      const { result, exceptionDetails } = await command('Runtime.evaluate', {
        expression, awaitPromise: true, returnByValue: true,
      });
      if (exceptionDetails) throw new Error(`Fixture evaluation failed: ${result.description}`);
      return result.value;
    },
  };
}

function typing(front) {
  let text = '';
  let error;
  const stop = new AbortController();
  const loop = (async () => {
    while (!stop.signal.aborted) {
      const key = foregroundText[text.length % foregroundText.length];
      await front.command('Input.dispatchKeyEvent', { type: 'keyDown', key, text: key });
      await front.command('Input.dispatchKeyEvent', { type: 'keyUp', key });
      text += key;
      await sleep(25, null, { signal: stop.signal });
    }
  })().catch((err) => { if (err.name !== 'AbortError') error = err; });
  return {
    typed: () => { if (error) throw error; return text; },
    async stop() { stop.abort(); await loop; return this.typed(); },
  };
}

async function unobservedInput(success, url) {
  const { tab_id } = (await success('open', { url })).data;
  for (const wait of [0, 600, 2600]) { // 2600 ms: past the extension's idle detach.
    await success('navigate', { tab_id, url });
    const input = async () => (await success('read_page', { tab_id })).data.elements[0];
    await success('click', { tab_id, ref: (await input()).ref });
    for (const key of 'abcd') {
      await sleep(wait);
      await success('press', { tab_id, key });
    }
    assert.equal((await input()).value, 'abcd');
  }
  // With no target, scroll lands on the middle of the view.
  await success('eval', { tab_id, expression: "document.body.style.height = '5000px'" });
  await success('scroll', { tab_id, delta_y: 300 });
  await until('page scrolled', async () =>
    (await success('eval', { tab_id, expression: 'scrollY' })).data.value === 300);
  const { width, height } = await success('screenshot', { tab_id });
  assert(width > 100 && height > 100, `background screenshot is ${width}x${height}`);
  await success('close', { tab_id });
}

async function scenario(cdp, wire, origin) {
  const frontURL = origin + '/foreground';
  const backURL = origin + '/background';
  const tabs = async () => (await cdp('Target.getTargets')).targetInfos
    .filter((target) => target.type === 'page');
  const initial = await until('initial Chrome tab', async () => (await tabs())[0]);
  async function success(verb, params) {
    const result = await wire.call(verb, params);
    assert.equal(result.ok, true, `${verb} failed: ${JSON.stringify(result.error)}`);
    return result;
  }

  await until('extension hello/welcome over Chrome Native Messaging', () => wire.isReady(), 15_000);
  // Before this harness attaches to any tab: its own sessions keep Chrome
  // painting, which hid input stalling on an unobserved background tab.
  await unobservedInput(success, backURL);

  const front = await attach(cdp, initial.targetId);
  await front.command('Page.bringToFront');
  const { errorText } = await front.command('Page.navigate', { url: frontURL });
  assert.equal(errorText, undefined, 'cannot load foreground fixture');
  await until('foreground fixture loaded', () => front.eval(
    `location.href === ${JSON.stringify(frontURL)} && Array.isArray(globalThis.record)`));
  // Click to establish focus; never call bringToFront again after typing starts.
  const point = { x: 65, y: 49, button: 'left', clickCount: 1 };
  await front.command('Input.dispatchMouseEvent', { ...point, type: 'mousePressed' });
  await front.command('Input.dispatchMouseEvent', { ...point, type: 'mouseReleased' });
  await until('foreground focused and visible', () => front.eval(
    "document.visibilityState === 'visible' && document.hasFocus() && document.activeElement.id === 'foreground-field'"));
  await front.eval('record.length = 0');

  const typer = typing(front);
  let expected;
  try {
    await until('foreground typing before open', () => typer.typed().length >= 5);
    const opened = await success('open', { url: backURL });
    const tab_id = opened.data?.tab_id;
    assert(Number.isInteger(tab_id) && tab_id >= 0, 'open must return data.tab_id');
    const target = await until('background tab opened', async () => (await tabs())
      .find((tab) => tab.url === backURL));
    assert.equal((await tabs()).length, 2, 'expected exactly two browser tabs');
    const back = await attach(cdp, target.targetId);
    await until('background fixture loaded', () => back.eval('Array.isArray(globalThis.record)'));
    assert.equal(await back.eval('document.visibilityState'), 'hidden');
    assert.equal(await back.eval('document.hasFocus()'), false);

    const page = await success('read_page', { tab_id });
    assert(Array.isArray(page.data?.elements), 'read_page must return data.elements');
    const refs = page.data.elements.filter((element) => typeof element.ref === 'string' && element.ref);
    const field = refs.find((element) => JSON.stringify(element).includes('background-field')) ??
      (refs.length === 1 ? refs[0] : undefined);
    assert(field, 'read_page did not expose a ref for the background fixture input');
    const { ref } = field;
    await success('type', { tab_id, ref, text: backgroundText });
    assert.equal(await back.eval("document.querySelector('input').value"), backgroundText);
    assert(await back.eval("record.some(e => e.type === 'input')"), 'background input event missing');

    const shot = await success('screenshot', { tab_id });
    assert.match(shot.mime, /^image\/(?:png|jpeg|webp)$/);
    assert(typeof shot.binary_base64 === 'string' && shot.binary_base64.length > 50);
    assert(Number.isInteger(shot.width) && shot.width > 0);
    assert(Number.isInteger(shot.height) && shot.height > 0);
    const imageURL = JSON.stringify(`data:${shot.mime};base64,${shot.binary_base64}`);
    const { width, height, rgb } = await front.eval(`(async () => {
      // Fetching data URLs is unnecessary and CSP blocks images inserted into
      // the page. Decode entirely in memory from the wire payload instead.
      const bytes = Uint8Array.from(atob(${imageURL}.split(',')[1]), ch => ch.charCodeAt(0));
      const image = await createImageBitmap(new Blob([bytes], {type:${JSON.stringify(shot.mime)}}));
      const canvas = new OffscreenCanvas(1,1);
      const ctx = canvas.getContext('2d');
      ctx.drawImage(image, 0, 0);
      return {width: image.width, height: image.height, rgb: [...ctx.getImageData(0,0,1,1).data].slice(0,3)};
    })()`);
    assert.equal(width, shot.width);
    assert.equal(height, shot.height);
    assert(rgb.every((value, i) => Math.abs(value - [29, 113, 62][i]) < 12),
      `screenshot was not the background fixture (top-left RGB ${rgb})`);

    // Debugger focus emulation can spoof the background document's focus or
    // visibility. Check the browser's real active-tab flag after those calls.
    const listing = (await success('tabs', {})).data?.tabs;
    assert.equal(listing?.length, 2);
    const foregroundTab = listing.find((tab) => tab.url === frontURL);
    const backgroundTab = listing.find((tab) => tab.url === backURL);
    assert.equal(foregroundTab?.active, true, 'foreground browser tab is no longer active');
    assert.equal(backgroundTab?.tab_id, tab_id);
    assert.equal(backgroundTab?.window_id, foregroundTab.window_id);
    assert.equal(backgroundTab.active, false, 'background browser tab became active');

    await back.eval(`{
      const el = document.querySelector('input');
      el.value = 'abcXYZ'; el.setSelectionRange(3,3);
    }`);
    for (const key of ['.', "'", '(', '!', 'Shift+a']) await success('press',{tab_id,key});
    assert.equal(await back.eval("document.querySelector('input').value"), "abc.'(!AXYZ");
    const failure = await wire.call('eval',{tab_id,expression:'nope.x'});
    assert.equal(failure.error,'evaluation_failed');
    assert.match(failure.message,/ReferenceError/);
    assert.equal((await wire.call('close',{tab_id},-1)).error,'deadline');
    const cancelled = wire.call('eval',{tab_id,expression:'window.inFlight=true; new Promise(()=>{})'});
    await until('expression dispatched before cancel', () => back.eval('window.inFlight === true'));
    wire.cancelLatest();
    assert.equal((await cancelled).error,'outcome_unknown');
    await success('navigate',{tab_id,url:backURL});
    const responses = (await success('network',{tab_id})).data.entries;
    assert(responses.some(r => r.url === backURL && r.status === 200));
    await back.eval(`document.querySelector('input').value = ${JSON.stringify(backgroundText)}`);
    await back.eval(`document.body.insertAdjacentHTML('beforeend',
      '<input type="password" value="password-sentinel"><div style="-webkit-text-security:disc">masked-sentinel</div>')`);
    for (const mode of ['interactive','text','all']) {
      const read = await success('read_page',{tab_id,mode});
      assert(!JSON.stringify(read).includes('-sentinel'), 'masked content leaked');
    }
    await back.eval(`document.querySelector('input').replaceWith(document.querySelector('input').cloneNode())`);
    assert.equal((await wire.call('type',{tab_id,ref,text:'stale'})).error,'stale_ref');
    const hanging = wire.call('eval',{tab_id,expression:'window.started=true; new Promise(()=>{})'});
    await until('in-flight expression', () => back.eval('window.started === true'));
    wire.switchOff();
    assert.equal((await hanging).error,'outcome_unknown');
    for (const [verb, params] of [
      ['open', { url: backURL }],
      ['read_page', { tab_id }],
      ['type', { tab_id, ref, text: 'this must not appear' }],
      ['screenshot', { tab_id }],
    ]) {
      const denied = await wire.call(verb, params);
      assert.equal(denied.ok, false, `${verb} was not refused after switch-off`);
      assert.equal(denied.error, 'disabled', `${verb} refusal did not report switch-off`);
    }
    assert.equal((await tabs()).length, 2, 'denied open created a tab');
    assert.equal(await back.eval("document.querySelector('input').value"), backgroundText);
    const beforeTail = typer.typed().length;
    await until('foreground typing after switch-off', () => typer.typed().length >= beforeTail + 5);
  } finally {
    expected = await typer.stop();
  }
  const state = await front.eval(`({
    events: record, value: document.querySelector('input').value,
    visibility: document.visibilityState, focused: document.hasFocus(),
    active: document.activeElement.id
  })`);
  assert.equal(state.value, expected, 'foreground typing was lost, duplicated, or redirected');
  assert.equal(state.events.length, expected.length, 'unexpected foreground events (blur/visibility/input)');
  for (const [i, event] of state.events.entries()) {
    assert.equal(event.type, 'input', `unexpected foreground event at ${i}: ${event.type}`);
    assert.equal(event.visibility, 'visible');
    assert.equal(event.focused, true);
    assert.equal(event.trusted, true);
    assert.equal(event.value, expected.slice(0, i + 1));
  }
  assert.equal(state.visibility, 'visible');
  assert.equal(state.focused, true);
  assert.equal(state.active, 'foreground-field');
  // Open the packaged popup as an extension page only after the two-tab
  // assertions. Its runtime port talks to the real worker and fixture host.
  const {targetId} = await cdp('Target.createTarget', {url:`chrome-extension://${extensionID}/popup.html`});
  const popup = await attach(cdp,targetId);
  const expectPopup = async (label, text) => until(label, () => popup.eval(
    `document.querySelector('button:enabled')?.textContent === ${JSON.stringify(label)} &&
     document.querySelector('#status').textContent === ${JSON.stringify(text)}`));
  const off = () => expectPopup('Allow browser access', "Residents can't use Chrome.");
  await off();
  assert.deepEqual(await popup.eval('Array.from(document.links, a => a.href)'),
    ['https://souls.house/privacy','https://souls.house/companion']);
  await popup.eval('document.querySelector("button").click()');
  await expectPopup('Stop browser access', "Residents you've allowed can use Chrome.");
  await popup.eval('document.querySelector("button").click()');
  await off();
  assert.equal((await wire.call('tabs', {})).error, 'disabled');
  console.log('PASS: popup links, off/on/off with worker and native host, final call refused');
  console.log(`PASS: ${expected.length} uninterrupted foreground keystrokes; background open/read_page/type/screenshot; switch-off refuses all four calls`);
}

async function main() {
  assert.equal(process.versions.node.split('.')[0], '22', 'use Node 22');
  assert(process.platform === 'linux', 'this harness targets Linux Chrome');
  assert(chromePath && isAbsolute(chromePath), 'set CHROME_BIN to an absolute Chrome/Chromium binary');
  assert(headless || /^:\d+(?:\.\d+)?$/.test(display ?? ''),
    'set DISPLAY to a local, dedicated Xvfb display or opt into CHROME_HEADLESS=1');
  await access(chromePath);
  const manifest = JSON.parse(await readFile(join(extension, 'manifest.json'), 'utf8'));
  assert.equal(manifest.version, '0.1.0');
  const root = await mkdtemp('/tmp/mira-browser-');
  const fixture = fixtureServer();
  const wire = nativeWire();
  let chrome;
  let stderr = '';
  try {
    const nativeSocket = join(root, 'host.sock');
    const { profile, env } = await setupHome(root, nativeSocket);
    await listen(wire.server, nativeSocket);
    await listen(fixture, 0, '127.0.0.1');
    const origin = `http://127.0.0.1:${fixture.address().port}`;
    chrome = spawn(chromePath, [
      `--user-data-dir=${profile}`, '--remote-debugging-pipe',
      ...(headless ? ['--headless=new'] : ['--ozone-platform=x11']),
      ...(noSandbox ? ['--no-sandbox'] : []),
      '--no-first-run', '--no-default-browser-check', '--disable-background-networking',
      '--disable-component-update', '--disable-sync', '--disable-dev-shm-usage',
      '--disable-quic', '--window-size=1280,900',
      `--force-device-scale-factor=${process.env.TEST_DPR === '2' ? 2 : 1}`,
      `--proxy-server=${origin}`, `--proxy-bypass-list=<-loopback>;${origin}`,
      '--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1',
      `--disable-extensions-except=${extension}`, `--load-extension=${extension}`, 'about:blank',
    ], { env, stdio: ['ignore', 'ignore', 'pipe', 'pipe', 'pipe'] });
    chrome.stderr.setEncoding('utf8').on('data', (text) => { stderr = (stderr + text).slice(-6000); });
    const cdp = connectCDP(chrome);
    const { product } = await cdp('Browser.getVersion');
    assert.match(product, /^Chrome\//, `unexpected browser product: ${product}`);
    await scenario(cdp, wire, origin);
  } catch (error) {
    if (stderr) process.stderr.write(stderr);
    throw error;
  } finally {
    try {
      await stopChrome(chrome);
    } finally {
      await wire.close();
      fixture.closeAllConnections();
      if (fixture.listening) await new Promise((resolve) => fixture.close(resolve));
      await rm(root, { recursive: true, force: true });
    }
  }
}

main().catch((error) => {
  console.error(error);
  process.exitCode = 1;
});
