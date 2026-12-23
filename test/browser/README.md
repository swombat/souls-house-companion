# Two-tab Chrome acceptance

From the repository root, use Node 22 and an unpacked-extension-capable
Chrome/Chromium binary (e.g. Chrome for Testing or Playwright's full Chromium
binary, not `headless_shell`). Modern retail Chrome can ignore `--load-extension`.
For headful acceptance, run as a non-root user on a dedicated local Xvfb display with access for this
process (e.g. `Xvfb :92 -screen 0 1280x900x24 -nolisten tcp -ac` on an isolated
test machine; do not use your everyday desktop). Then:

```sh
DISPLAY=:92 \
CHROME_BIN=/home/agent/work/.playwright/chromium-1187/chrome-linux/chrome \
LD_LIBRARY_PATH=/home/agent/work/.browser-libs/usr/lib/x86_64-linux-gnu \
node test/browser/accept.mjs
```

`LD_LIBRARY_PATH` is optional if Chrome's libraries are installed normally.
Without X11, set `CHROME_HEADLESS=1` instead of `DISPLAY` to run full Chrome's
unified headless mode. The same assertions apply, but headless does not prove
interaction with a real desktop window. If the browser sandbox cannot work,
`CHROME_NO_SANDBOX=1` is an explicit opt-in for a disposable container only.

Chrome gets only explicitly allowlisted variables, and no existing profile,
HOME, XDG directories, or Xauthority file. No npm dependencies or Go host are
required. The harness registers the Node host in temporary native-messaging
manifests for `house.souls.companion` and only the expected extension origin.
Chrome launches that host and exchanges real native messages through it;
CDP uses anonymous pipes and is used only to drive/inspect fixture tabs, not
to perform the extension operations. The two HTTP fixtures bind to loopback
and Chrome is configured to reject non-fixture web requests via the test proxy.

Assertions cover foreground trusted input events, exact text, visibility,
focus and blur; background element-ref typing and decoded screenshot
identity/dimensions; real browser active-tab state through `tabs` (not the
background document's emulated focus); and refusals for all four verbs after switch-off, without
an extra tab or mutation. This tests browser behavior with synthetic CDP
keystrokes, not physical input, Go integration, Chrome installation, resident
credentials, internet sites, or persistence across launches. Normal exit
cleans up the browser and temporary directories.
