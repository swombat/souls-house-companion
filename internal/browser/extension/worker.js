import {run, detachAll, detach} from "./browser.js";

const version = chrome.runtime.getManifest().version;
// Only this development ID loads files refreshed by the companion. Chrome
// updates the Store copy independently. Neither ID is authorized here:
// native messaging and the host both enforce the exact origin allowlist.
const unpacked = chrome.runtime.id === "ajaccdflanpgmplaajclagipabihdhcf";
const protocol = 1;
const views = new Set();
let port, profile, primary, session, current;
let enabled = false, status = "Disconnected";

function refresh() {
  for (const view of views) view.postMessage({status, profile, primary, enabled});
}

function stop(reason) {
  enabled = false;
  current?.abort(reason);
  detachAll();
  session = crypto.randomUUID();
  refresh();
}

chrome.runtime.onConnect.addListener(view => {
  if (view.name !== "popup" || view.sender.url !== chrome.runtime.getURL("popup.html")) return;
  views.add(view);
  view.onDisconnect.addListener(() => views.delete(view));
  view.onMessage.addListener(msg => {
    if (status !== "Connected" || typeof msg.enabled !== "boolean") return;
    if (!msg.enabled) stop("disabled");
    port.postMessage({type:"set_switch", enabled:msg.enabled});
  });
  connect();
  refresh();
});

async function connect() {
  if (port) return;
  const native = port = chrome.runtime.connectNative("house.souls.companion");
  native.onDisconnect.addListener(() => {
    void chrome.runtime.lastError;
    port = primary = undefined;
    status = "Disconnected";
    stop("disconnected");
    chrome.alarms.create("retry", {delayInMinutes:0.5});
  });
  native.onMessage.addListener(msg => receive(native, msg));
  const saved = await chrome.storage.local.get("profile_id");
  profile = saved.profile_id || `p_${crypto.randomUUID()}`;
  if (!saved.profile_id) await chrome.storage.local.set({profile_id:profile});
  if (native === port) native.postMessage({type:"hello", protocol_version:protocol,
    extension_version:version, profile_id:profile});
}

async function receive(native, msg) {
  if (port !== native) return;
  if (msg.type === "welcome") {
    stop("reconnecting");
    if (msg.protocol_version !== protocol) {
      status = "Incompatible protocol; update Chrome extension and companion";
      refresh();
      return;
    }
    const expected = msg.expected_extension_version;
    if (unpacked && expected && expected !== version) {
      status = "Checking for update";
      refresh();
      const {last_reloaded_for} = await chrome.storage.local.get("last_reloaded_for");
      if (native !== port) return;
      if (expected !== last_reloaded_for) {
        await chrome.storage.local.set({last_reloaded_for:expected});
        if (native === port) chrome.runtime.reload();
        return;
      }
    }
    status = "Connected";
    primary = msg.default_profile === true;
  }
  if (["welcome","switch_state"].includes(msg.type) && status === "Connected") {
    if (msg.browser_enabled === true) enabled = true;
    else stop("disabled");
    refresh();
  }
  const {op_id, step_id, deadline_ms, params} = msg;
  if (msg.type === "cancel" && current?.op_id === op_id && current?.step_id === step_id)
    current?.abort("cancelled");
  if (msg.type !== "call") return;
  function reply(body) {
    if (port !== native) return;
    const frame = {type:"result",op_id,step_id,...body};
    if (new Blob([JSON.stringify(frame)]).size > 12 * 1024 * 1024)
      return native.postMessage({type:"result",op_id,step_id,ok:false,error:"result_too_large"});
    native.postMessage(frame);
  }
  if (!enabled || current || !Number.isSafeInteger(deadline_ms) ||
      !params || (params.profile_id && params.profile_id !== profile))
    return reply({ok:false,error:!enabled ? "disabled" : current ? "busy" : "invalid"});
  if (deadline_ms <= Date.now()) return reply({ok:false,error:"deadline"});

  const controller = new AbortController();
  const {signal} = controller;
  let dispatched = false;
  function check() {
    signal.throwIfAborted();
    if (Date.now() >= deadline_ms) throw Error("deadline");
  }
  function mutating() {
    check();
    dispatched = true;
  }
  current = {op_id, step_id, abort(reason) {
    controller.abort(new Error(reason));
    detach(params.tab_id);
  }};
  const timeout = setTimeout(() => current.abort("deadline"), deadline_ms - Date.now());
  try {
    const result = await Promise.race([
      run(msg, profile, primary, session, check, mutating),
      new Promise((_, reject) => signal.addEventListener("abort", () => reject(signal.reason)))
    ]);
    check();
    reply({ok:true,...result});
  } catch (e) {
    if (dispatched && (signal.aborted || e.message === "deadline"))
      return reply({ok:false,error:"outcome_unknown",message:"Chrome may have acted. Check before retrying."});
    const error = /^[a-z_]{1,60}$/.test(e.message) ? e.message : "chrome_error";
    const message = e.detail || (error === "chrome_error" ? e.message : error.replaceAll("_"," "));
    reply({ok:false,error,message:String(message).slice(0,512),open_dialog:e.dialog});
  } finally {
    clearTimeout(timeout);
    current = undefined;
  }
}

chrome.alarms.onAlarm.addListener(a => { if (a.name === "retry") connect(); });
chrome.runtime.onStartup.addListener(connect);
chrome.runtime.onInstalled.addListener(connect);
connect();
