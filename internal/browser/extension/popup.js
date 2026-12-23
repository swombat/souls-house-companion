const button = document.querySelector("button");
const port = chrome.runtime.connect({name:"popup"});
port.onMessage.addListener(({status, profile, enabled, primary}) => {
  document.querySelector("#status").textContent =
    `${status} · ${profile || ""}${primary ? " (default)" : ""}`;
  button.disabled = status !== "Connected";
  button.textContent = enabled ? "Stop browser access" : "Allow browser access on this computer";
  button.onclick = () => {
    button.disabled = true;
    port.postMessage({enabled:!enabled});
  };
});
