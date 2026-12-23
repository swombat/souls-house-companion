import {run, detachAll, detach} from "./browser.js";

const version = chrome.runtime.getManifest().version;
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
  if (native === port) native.postMessage({type:"hello", protocol_version:1,
    extension_version:version, profile_id:profile});
}

async function receive(native, msg) {
  if (port !== native) return;
  if (msg.type === "welcome") {
    stop("reconnecting");
    const expected = msg.expected_extension_version;
    if (expected !== version || msg.protocol_version !== 1) {
      status = "Reload required";
      refresh();
      const {last_reloaded_for} = await chrome.storage.local.get("last_reloaded_for");
      if (expected && expected !== version && expected !== last_reloaded_for) {
        await chrome.storage.local.set({last_reloaded_for:expected});
        if (native === port) chrome.runtime.reload();
      }
      return;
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
      deadline_ms <= Date.now() || !params || (params.profile_id && params.profile_id !== profile))
    return reply({ok:false,error:!enabled ? "disabled" : current ? "busy" : "invalid"});

  const controller = new AbortController();
  const {signal} = controller;
  current = {op_id, step_id, abort(reason) {
    controller.abort(new Error(reason));
    detach(params.tab_id);
  }};
  const timeout = setTimeout(() => current.abort("deadline"), deadline_ms - Date.now());
  try {
    const result = await Promise.race([
      run(msg, profile, primary, session, () => {
        signal.throwIfAborted();
        if (Date.now() >= deadline_ms) throw Error("deadline");
      }),
      new Promise((_, reject) => signal.addEventListener("abort", () => reject(signal.reason)))
    ]);
    reply({ok:true,...result});
  } catch (e) {
    const error = /^[a-z_]{1,60}$/.test(e.message) ? e.message : "chrome_error";
    reply({ok:false,error,message:error.replaceAll("_"," "),open_dialog:e.dialog});
  } finally {
    clearTimeout(timeout);
    current = undefined;
  }
}

chrome.alarms.onAlarm.addListener(a => { if (a.name === "retry") connect(); });
chrome.runtime.onStartup.addListener(connect);
chrome.runtime.onInstalled.addListener(connect);
connect();
