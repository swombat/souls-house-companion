import test from 'node:test';
import assert from 'node:assert/strict';

const listener = {addListener() {}};
globalThis.chrome = {debugger:{onDetach:listener,onEvent:listener}};
const {run} = await import('../../internal/browser/extension/browser.js');
const url = 'https://fixture.invalid/';
const tab = {id:1, windowId:3, url, status:'complete'};
const check = () => {};

test('no normal windows: create once, unfocused, then group that tab',async () => {
  const actions = [];
  chrome.windows = {
    getAll:async () => [],
    create:async options => { actions.push(options); return {tabs:[tab]}; }
  };
  chrome.tabs = {
    group:async ({tabIds}) => { actions.push(tabIds); return 42; },
    get:async () => tab
  };
  chrome.tabGroups = {
    query:async () => [],
    update:async (id,{title}) => actions.push([id,title])
  };
  const response = await run({verb:'open',params:{url},resident:'Mira'},'p',true,'s',check,
    () => actions.push('dispatched'));
  assert.equal(response.data.tab_id,1);
  assert.deepEqual(actions,['dispatched',{url,focused:false},[1],[42,'Mira']]);
});

test('minimized window refuses screenshot before debugger attach',async () => {
  chrome.tabs = {get:async () => tab};
  chrome.windows = {get:async () => ({state:'minimized'})};
  await assert.rejects(run({verb:'screenshot',params:{tab_id:1}},'p',true,'s',check,check),
    /window_minimized/);
});
