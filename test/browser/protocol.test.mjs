import test from 'node:test';
import assert from 'node:assert/strict';

const unpacked = 'ajaccdflanpgmplaajclagipabihdhcf';
const store = 'kbefeccjdoigfffocalbjhfeenpgdonf';
const event = {addListener() {}};

async function worker(id, saved = {}) {
  const sent = [];
  let receive, reloads = 0;
  const port = {
    onDisconnect:event, onMessage:{addListener(fn) { receive = fn; }},
    postMessage:msg => sent.push(msg),
  };
  globalThis.chrome = {
    debugger:{onDetach:event,onEvent:event},
    alarms:{onAlarm:event},
    storage:{local:{get:async () => saved, set:async obj => Object.assign(saved,obj)}},
    runtime:{
      id, getManifest:() => ({version:'1.2.3'}), reload:() => reloads++,
      connectNative:() => port, onConnect:event, onStartup:event, onInstalled:event,
    },
  };
  await import(`../../internal/browser/extension/worker.js?${crypto.randomUUID()}`);
  assert.equal(sent.shift().protocol_version,1);
  return {
    welcome:protocol_version => receive({type:'welcome',protocol_version,
      expected_extension_version:'1.2.4',browser_enabled:true}),
    reloads:() => reloads,
    async probe() {
      // Only a connected and enabled worker checks the expired deadline.
      await receive({type:'call',params:{},deadline_ms:1});
      return sent.pop().error;
    },
    enable:() => receive({type:'switch_state',browser_enabled:true}),
  };
}

test('Store version skew does not reload; incompatible welcome stays disabled even after switch-on',async () => {
  const w = await worker(store);
  await w.welcome(1);
  assert.equal(await w.probe(),'deadline');
  for (const protocol of [2,undefined,'1']) {
    await w.welcome(protocol);
    await w.enable();
    assert.equal(await w.probe(),'disabled');
  }
  assert.equal(w.reloads(),0);
});

test('unpacked reloads once per update hint, then accepts compatible skew',async () => {
  const saved = {};
  const first = await worker(unpacked,saved);
  await first.welcome(1);
  assert.equal(first.reloads(),1);
  const next = await worker(unpacked,saved);
  await next.welcome(1);
  assert.equal(next.reloads(),0);
  assert.equal(await next.probe(),'deadline');
});
