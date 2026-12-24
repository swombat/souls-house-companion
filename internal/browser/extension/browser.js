import {page} from "./page.js";
import {keyEvents} from "./keys.js";

const attached = new Map();
const web = url => /^https?:\/\//i.test(url);
const wait = ms => new Promise(resolve => setTimeout(resolve, ms));
function requireValid(value) { if (!value) throw Error("invalid"); }

export function detach(id) {
  const state = attached.get(id);
  if (!state) return;
  clearTimeout(state.timer);
  attached.delete(id);
  state.ready.then(() => chrome.debugger.detach({tabId:id})).catch(() => {});
}
export function detachAll() { for (const id of attached.keys()) detach(id); }
chrome.debugger.onDetach.addListener(({tabId}) => {
  clearTimeout(attached.get(tabId)?.timer);
  attached.delete(tabId);
});
chrome.debugger.onEvent.addListener(({tabId}, method, p) => {
  const state = attached.get(tabId);
  if (!state) return;
  if (method === "Page.javascriptDialogOpening") {
    state.dialog = {dialog_type:p.type, message:p.message.slice(0,4096)};
    state.blocked?.(Object.assign(Error("js_dialog_open"), {dialog:state.dialog}));
  }
  if (method === "Page.javascriptDialogClosed") state.dialog = undefined;
  if (method === "Page.frameNavigated" && !p.frame.parentId) state.epoch++;
  if (method === "Runtime.consoleAPICalled")
    state.console.push({type:p.type, text:p.args.slice(0,20).map(a =>
      String(a.value ?? a.description ?? a.type).slice(0,512)).join(" ")});
  if (method === "Network.responseReceived")
    state.network.push({url:p.response.url.slice(0,4096), status:p.response.status, type:p.type});
  for (const rows of [state.console, state.network]) if (rows.length > 200) rows.shift();
});

async function debug(tab, verb, check, mutating, work) {
  const tabId = tab.id;
  let state = attached.get(tabId);
  const fresh = !state;
  if (fresh) {
    state = {ready:chrome.debugger.attach({tabId}, "1.3"), epoch:0, console:[], network:[]};
    attached.set(tabId,state);
  }
  clearTimeout(state.timer);
  const send = (method, params = {}) => {
    check();
    if (attached.get(tabId) !== state) throw Error("detached");
    if (method.startsWith("Input.") || method === "Runtime.evaluate" ||
        method === "Page.handleJavaScriptDialog") mutating();
    return chrome.debugger.sendCommand({tabId},method,params);
  };
  try {
    await state.ready;
    if (verb !== "dialog" && state.dialog)
      throw Object.assign(Error("js_dialog_open"), {dialog:state.dialog});
    const blocked = new Promise((_,reject) => { state.blocked = reject; });
    const perform = async () => {
      if (fresh) {
        await send("Page.enable");
        await send("Runtime.enable");
        await send("Network.enable");
      }
      if (["click","type","press","scroll"].includes(verb)) {
        await send("Emulation.setFocusEmulationEnabled",{enabled:!tab.active});
      }
      // Chrome holds input and screenshots until the tab paints: a background tab,
      // or for screenshots any tab in a window that other windows cover. A tiny
      // screencast keeps it painting, without activating it, until the debugger detaches.
      const paints = verb === "screenshot" || !tab.active && ["click","type","press","scroll"].includes(verb);
      if (paints && !state.painting) {
        await send("Page.startScreencast",{format:"jpeg",quality:1,maxWidth:64,maxHeight:64});
        state.painting = true;
      }
      check();
      return work(send,state);
    };
    return await Promise.race([blocked,perform()]);
  } catch (e) {
    if (fresh && !state.dialog && attached.get(tabId) === state) detach(tabId);
    throw e;
  } finally {
    state.blocked = undefined;
    if (attached.get(tabId) === state)
      state.timer = setTimeout(() => detach(tabId), state.dialog ? 30000 : 2000);
  }
}

async function loaded(id, check) {
  const end = Date.now()+10000;
  for (;;) {
    check();
    const tab = await chrome.tabs.get(id);
    if (tab.status === "complete" && !tab.pendingUrl || Date.now() >= end)
      return {tab_id:id,url:tab.url,title:tab.title,loading:tab.status !== "complete" || !!tab.pendingUrl};
    await wait(75);
  }
}

export async function run({verb,params:p,resident}, profile_id, primary, session, check, mutating) {
  const id = p.tab_id;
  const data = fields => ({data:{profile_id,tab_id:id,...fields}});
  if (verb === "tabs") {
    const groups = await chrome.tabGroups.query({});
    const tabs = (await chrome.tabs.query({windowType:"normal"})).filter(t => web(t.url) && !t.incognito);
    return data({profiles:[{profile_id,default:primary}],tabs:tabs.map(t => ({
      profile_id,tab_id:t.id,window_id:t.windowId,title:t.title,url:t.url,active:t.active,
      group_title:groups.find(g => g.id === t.groupId)?.title || ""
    }))});
  }
  if (verb === "open") {
    requireValid(typeof p.url === "string" && web(p.url) && resident);
    const windows = (await chrome.windows.getAll({windowTypes:["normal"]})).filter(w => !w.incognito);
    const target = windows.find(w => w.focused) || windows[0];
    // Choose before dispatch rather than retrying an ambiguous creation error.
    mutating();
    const tab = target
      ? await chrome.tabs.create({windowId:target.id,url:p.url,active:false})
      : (await chrome.windows.create({url:p.url,focused:false})).tabs[0];
    check();
    const [existing] = await chrome.tabGroups.query({windowId:tab.windowId,title:resident});
    check();
    const groupId = await chrome.tabs.group({tabIds:[tab.id],groupId:existing?.id});
    check();
    if (!existing) await chrome.tabGroups.update(groupId,{title:resident});
    return data(await loaded(tab.id, check));
  }
  requireValid(Number.isInteger(id) && id >= 0);
  const tab = await chrome.tabs.get(id);
  check();
  if (!web(tab.url) || tab.incognito) throw Error("unsupported_tab");
  if (verb === "close") {
    mutating();
    await chrome.tabs.remove(id);
    return data({closed:true});
  }
  if (verb === "screenshot") {
    const win = await chrome.windows.get(tab.windowId);
    check();
    if (win.state === "minimized") throw Error("window_minimized");
  }
  if (["read_page","find"].includes(verb)) return data(await page(id,verb,p,session));
  return debug(tab,verb,check,mutating,async (send,state) => {
    switch (verb) {
    case "navigate": {
      requireValid((typeof p.url === "string" && web(p.url) && !p.action) ||
        (!p.url && ["back","forward","reload"].includes(p.action)));
      mutating();
      if (p.url) await chrome.tabs.update(id,{url:p.url});
      else if (p.action === "back") await chrome.tabs.goBack(id);
      else if (p.action === "forward") await chrome.tabs.goForward(id);
      else await chrome.tabs.reload(id);
      return data(await loaded(id,check));
    }
    case "click":
    case "scroll": {
      if (p.ref) mutating(); // Resolving a ref may scroll it into view.
      let {x,y} = p.ref ? await page(id,"resolve",p,session) : p;
      if (verb === "scroll" && x === undefined && y === undefined) {
        const {cssVisualViewport:v} = await send("Page.getLayoutMetrics");
        [x,y] = [v.clientWidth/2,v.clientHeight/2];
      }
      requireValid(Number.isFinite(x) && Number.isFinite(y) && x >= 0 && y >= 0);
      if (verb === "scroll") {
        const {delta_x:deltaX=0,delta_y:deltaY=0} = p;
        requireValid(Number.isFinite(deltaX) && Number.isFinite(deltaY) && (deltaX || deltaY));
        await send("Input.dispatchMouseEvent",{type:"mouseWheel",x,y,deltaX,deltaY});
      } else {
        const {button="left",count=1} = p;
        requireValid(["left","middle","right"].includes(button) && [1,2,3].includes(count));
        for (let clickCount=1; clickCount<=count; clickCount++) {
          for (const type of ["mousePressed","mouseReleased"])
            await send("Input.dispatchMouseEvent",{type,x,y,button,clickCount});
        }
      }
      break;
    }
    case "press": {
      const {os} = await chrome.runtime.getPlatformInfo();
      for (const event of keyEvents(p.key,os === "mac"))
        await send("Input.dispatchKeyEvent",event);
      break;
    }
    case "dialog":
      requireValid(["accept","dismiss"].includes(p.action));
      await send("Page.handleJavaScriptDialog",{accept:p.action === "accept",promptText:p.prompt_text});
      break;
    case "console":
    case "network": {
      const limit = p.limit ?? 50;
      requireValid(Number.isInteger(limit) && limit > 0 && limit <= 200);
      const entries = state[verb].slice(-limit);
      if (p.clear === true) state[verb].length = 0;
      return data({entries});
    }
    case "eval": {
      requireValid(typeof p.expression === "string");
      const {result,exceptionDetails} = await send("Runtime.evaluate",{
        expression:p.expression,awaitPromise:p.await_promise ?? true,returnByValue:true
      });
      if (exceptionDetails) throw Object.assign(Error("evaluation_failed"), {
        detail:exceptionDetails.exception?.description || exceptionDetails.text
      });
      return data({value:result.value ?? result.unserializableValue ?? null});
    }
    case "type":
      requireValid(typeof p.text === "string");
      if (p.ref || p.clear) {
        mutating();
        await page(id,"focus",p,session);
      }
      await send("Input.insertText",{text:p.text});
      break;
    case "screenshot": {
      const format = p.format ?? "png";
      requireValid(["png","jpeg"].includes(format));
      const epoch = state.epoch;
      const [{result:dpr}] = await chrome.scripting.executeScript({
        target:{tabId:id},world:"ISOLATED",func:() => window.devicePixelRatio
      });
      requireValid(Number.isFinite(dpr) && dpr > 0);
      const {cssVisualViewport:v,cssContentSize:c} = await send("Page.getLayoutMetrics");
      const width = Math.ceil(p.full_page ? c.width : v.clientWidth);
      const height = Math.ceil(p.full_page ? c.height : v.clientHeight);
      if (width*height > 32000000) throw Error("image_too_large");
      const {data:binary_base64} = await send("Page.captureScreenshot",{format,
        captureBeyondViewport:true,clip:{x:p.full_page ? 0 : v.pageX,y:p.full_page ? 0 : v.pageY,
          width,height,scale:1/dpr}});
      if (epoch !== state.epoch) throw Error("navigated");
      if (binary_base64.length > 11184812) throw Error("image_too_large");
      return {binary_base64,mime:`image/${format}`,width,height};
    }
    default: throw Error("unsupported_verb");
    }
    return data({});
  });
}
