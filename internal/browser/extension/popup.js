const button = document.querySelector("button");
const statusLine = document.querySelector("#status");
const profileLine = document.querySelector("#profile");
const port = chrome.runtime.connect({name:"popup"});

function describe(status, enabled) {
  if (status === "Connected") return enabled ? "Residents you've allowed can use Chrome." : "Residents can't use Chrome.";
  if (status === "Disconnected") return "Can't reach the companion app. Check that it's installed and running on this computer.";
  return `${status}.`;
}

port.onMessage.addListener(({status, profile, enabled, primary}) => {
  statusLine.textContent = describe(status, enabled);
  profileLine.hidden = !profile;
  profileLine.textContent = `Chrome profile ${profile}${primary ? " (default)" : ""}`;
  button.disabled = status !== "Connected";
  button.className = enabled ? "" : "allow";
  button.textContent = enabled ? "Stop browser access" : "Allow browser access";
  button.onclick = () => {
    button.disabled = true;
    port.postMessage({enabled:!enabled});
  };
});
