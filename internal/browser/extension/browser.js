import {page} from "./page.js";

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

async function debug(tab, verb, check, work) {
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
        // Request a composited frame without activating the background tab.
        if (!tab.active) await send("Page.captureScreenshot",{
          clip:{x:0,y:0,width:1,height:1,scale:1},captureBeyondViewport:true
        });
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

export async function run({verb,params:p,resident}, profile_id, primary, session, check) {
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
    const tab = await chrome.tabs.create({url:p.url,active:false});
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
    await chrome.tabs.remove(id);
    return data({closed:true});
  }
  if (verb === "navigate") {
    if (p.url && !p.action && web(p.url)) await chrome.tabs.update(id,{url:p.url});
    else if (!p.url && p.action === "back") await chrome.tabs.goBack(id);
    else if (!p.url && p.action === "forward") await chrome.tabs.goForward(id);
    else if (!p.url && p.action === "reload") await chrome.tabs.reload(id);
    else throw Error("invalid");
    return data(await loaded(id,check));
  }
  if (["read_page","find"].includes(verb)) return data(await page(id,verb,p,session));
  return debug(tab,verb,check,async (send,state) => {
    switch (verb) {
    case "click":
    case "scroll": {
      const {x,y} = p.ref ? await page(id,"resolve",p,session) : p;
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
      requireValid(typeof p.key === "string");
      const parts = p.key.split("+");
      const key = parts.pop();
      const bits = {Alt:1,Control:2,Ctrl:2,Meta:4,Shift:8};
      requireValid(parts.every(s => Object.hasOwn(bits,s)));
      const modifiers = parts.reduce((m,s) => m | bits[s],0);
      const special = {Enter:13,Tab:9,Escape:27,Backspace:8,Delete:46,ArrowLeft:37,
        ArrowRight:39,ArrowUp:38,ArrowDown:40,Home:36,End:35,PageUp:33,PageDown:34,Space:32};
      requireValid(key.length === 1 || Object.hasOwn(special,key));
      const windowsVirtualKeyCode = special[key] ?? key.toUpperCase().charCodeAt(0);
      const fields = {key:key === "Space" ? " " : key,modifiers,windowsVirtualKeyCode};
      const text = modifiers & 7 ? "" : key === "Enter" ? "\r" :
        fields.key.length === 1 ? fields.key : "";
      await send("Input.dispatchKeyEvent",{...fields,type:text ? "keyDown" : "rawKeyDown",text});
      await send("Input.dispatchKeyEvent",{...fields,type:"keyUp"});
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
      if (exceptionDetails) throw Error("evaluation_failed");
      return data({value:result.value ?? result.unserializableValue ?? null});
    }
    case "type":
      requireValid(typeof p.text === "string");
      if (p.ref || p.clear) await page(id,"focus",p,session);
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
