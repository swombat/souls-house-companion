// This function is serialized by Chrome, so it must not close over module state.
function inPage(tabId, verb, params, session) {
  const MAX_NODES = 6000;
  const MAX_REFS = 1024;
  const MAX_ELEMENTS = 300;
  const MAX_TEXT = 24000;
  const MAX_FIELD = 240;
  const stateKey = Symbol.for("companion.page.refs.v1");
  let state = globalThis[stateKey];
  if (!state || state.document !== document) {
    const bytes = crypto.getRandomValues(new Uint32Array(4));
    state = {
      document,
      prefix: Array.from(bytes, (n) => n.toString(16).padStart(8, "0")).join(""),
      next: 0,
      refs: new Map(),
    };
    globalThis[stateKey] = state;
    const refs = state.refs;
    addEventListener("pagehide", () => refs.clear());
  }

  const fail = (error) => ({ error });
  const getRef = (ref) => {
    const entry = state.refs.get(ref);
    if (entry?.session === session && entry.tabId === tabId &&
        entry.node.isConnected && entry.node.getRootNode() === document) {
      return entry.node;
    }
    return null;
  };
  const makeRef = (node) => {
    const ref = `${state.prefix}-${++state.next}`;
    if (state.refs.size >= MAX_REFS) {
      state.refs.delete(state.refs.keys().next().value);
    }
    state.refs.set(ref, { node, tabId, session });
    return ref;
  };

  const tag = (el) => el.localName;
  const password = (el) => tag(el) === "input" && el.type === "password";
  const cached = new WeakMap();
  function flags(el) {
    let result = cached.get(el);
    if (result) return result;
    const style = getComputedStyle(el);
    result = {
      skip: ["head", "script", "style", "noscript", "template", "iframe", "frame"].includes(tag(el)) ||
        el.hasAttribute("hidden") || el.getAttribute("aria-hidden") === "true" ||
        style.display === "none" || style.contentVisibility === "hidden",
      invisible: style.visibility === "hidden" || style.visibility === "collapse",
      secret: password(el) ||
        !["", "none"].includes(style.getPropertyValue("-webkit-text-security")),
    };
    cached.set(el, result);
    return result;
  }
  function ancestors(el) {
    let secret = false;
    let count = 0;
    for (let parent = el.parentElement; parent; parent = parent.parentElement) {
      if (++count > 128) return { skip: true, secret: true, limited: true };
      const f = flags(parent);
      if (f.skip) return { skip: true, secret };
      secret ||= f.secret;
    }
    return { skip: false, secret };
  }

  if (verb === "resolve" || verb === "focus") {
    const el = getRef(params.ref);
    if (!el) return fail("stale_ref");
    const f = flags(el);
    if (f.skip || f.invisible || ancestors(el).skip) return fail("not_visible");
    if (verb === "resolve") {
      el.scrollIntoView({ block: "center", inline: "center", behavior: "instant" });
      const rect = el.getBoundingClientRect();
      const left = Math.max(0, rect.left);
      const top = Math.max(0, rect.top);
      const right = Math.min(innerWidth, document.documentElement.clientWidth, rect.right);
      const bottom = Math.min(innerHeight, document.documentElement.clientHeight, rect.bottom);
      if (!(right > left && bottom > top)) return fail("not_visible");
      return { x: (left + right) / 2, y: (top + bottom) / 2 };
    }
    const input = tag(el) === "input" &&
      ["text", "search", "tel", "url", "email", "password", "number", "date",
        "datetime-local", "month", "time", "week"].includes(el.type);
    const control = input || tag(el) === "textarea";
    if ((!control && !el.isContentEditable) || el.matches(":disabled") ||
        (control && el.readOnly)) return fail("not_editable");
    el.focus();
    if (document.activeElement !== el) return fail("not_focused");
    if (params.clear === true) {
      if (control) {
        // Some input types expose select() as a no-op, not an exception.
        if (el.selectionStart === null) return fail("not_selectable");
        el.select();
      } else {
        const range = document.createRange();
        range.selectNodeContents(el);
        const selection = getSelection();
        if (!selection) return fail("not_selectable");
        selection.removeAllRanges();
        selection.addRange(range);
      }
    }
    return { focused: true };
  }

  const root = params.root_ref === undefined
    ? document.documentElement : getRef(params.root_ref);
  if (params.root_ref !== undefined && !root) return fail("stale_ref");
  const elements = [];
  let text = "";
  let truncated = false;
  let budget = MAX_NODES;
  const normalized = (s, max = MAX_FIELD) =>
    (s || "").slice(0, max * 2).replace(/\s+/g, " ").trim().slice(0, max);
  function walk(start, inheritedSecret, depthLimit, visit, onLimit, nodeLimit = MAX_NODES) {
    if (!start) return;
    // Keep only the active ancestor chain; never enqueue all siblings.
    const stack = [{ node: start, secret: inheritedSecret, invisible: false, root: true }];
    while (stack.length) {
      const frame = stack[stack.length - 1];
      if (!frame.node) {
        stack.pop();
        continue;
      }
      if (budget <= 0) {
        markTruncated();
        return;
      }
      if (nodeLimit-- <= 0) return;
      budget--;
      const { node } = frame;
      frame.node = frame.root ? null : node.nextSibling;
      const depth = stack.length - 1;
      if (node.nodeType === 3 && !frame.secret && !frame.invisible) {
        if (visit(node, depth, false) === false) return;
      } else if (node.nodeType === 1) {
        const f = flags(node);
        if (f.skip) continue;
        const secret = frame.secret || f.secret;
        if (!f.invisible && visit(node, depth, secret) === false) return;
        if (!secret && node.firstChild) {
          if (depth < depthLimit) {
            stack.push({ node: node.firstChild, secret, invisible: f.invisible });
          } else {
            onLimit();
          }
        }
      }
    }
  }
  const markTruncated = () => { truncated = true; };
  function smallText(el) {
    let out = "";
    // Visit only a small bounded subtree for an element's name or value.
    walk(el, false, 5, (node) => {
      if (node.nodeType === 3) out = normalized(`${out} ${normalized(node.data)}`);
      return out.length < MAX_FIELD;
    }, () => {}, 32);
    return out;
  }
  const interactiveRoles = new Set([
    "button", "checkbox", "combobox", "link", "listbox", "menuitem",
    "menuitemcheckbox", "menuitemradio", "option", "radio", "scrollbar",
    "searchbox", "slider", "spinbutton", "switch", "tab", "textbox", "treeitem",
  ]);
  const nativeRoles = {
    button: "button", summary: "button", textarea: "textbox", option: "option",
    img: "img", ul: "list", ol: "list", li: "listitem", table: "table",
    tr: "row", th: "columnheader", td: "cell", main: "main", nav: "navigation",
    article: "article", form: "form", p: "paragraph",
  };
  function describe(el, secret, depth) {
    const t = tag(el);
    if (t === "input" && el.type === "hidden") return null;
    const explicit = normalized(el.getAttribute("role")).split(" ")[0].toLowerCase();
    const rolesByType = {
      button: "button", color: "button", file: "button", image: "button",
      reset: "button", submit: "button", checkbox: "checkbox", radio: "radio",
      range: "slider", number: "spinbutton", search: "searchbox",
    };
    const native = t === "input" ? (rolesByType[el.type] || "textbox")
      : t === "select" ? (el.multiple || el.size > 1 ? "listbox" : "combobox")
      : (t === "a" || t === "area") && el.hasAttribute("href") ? "link"
      : /^h[1-6]$/.test(t) ? "heading"
      : el.isContentEditable ? "textbox"
      : Object.hasOwn(nativeRoles, t) ? nativeRoles[t] : "generic";
    const role = explicit || native;
    const interactive = interactiveRoles.has(role) || interactiveRoles.has(native) ||
      el.tabIndex >= 0 || el.hasAttribute("onclick");
    if (params.mode === "interactive" && !interactive) return null;
    if (secret) return { role, name: "", depth, redacted: true };

    let name = "";
    const labelled = normalized(el.getAttribute("aria-labelledby")).split(" ").slice(0, 4);
    for (const id of labelled) {
      if (!id || budget <= 0) continue;
      const label = document.getElementById(id);
      if (!label || ancestors(label).secret) continue;
      name = normalized(`${name} ${smallText(label)}`);
    }
    name ||= normalized(el.getAttribute("aria-label"));
    // Limit labels and their text, including for controls in very large forms.
    const label = !name && el.labels?.[0];
    if (label && !ancestors(label).secret) name = smallText(label);
    name ||= normalized(el.getAttribute("alt")) || normalized(el.getAttribute("title"));
    if (!name && (interactive || native !== "generic" || !el.firstElementChild)) name = smallText(el);
    if (!name && t === "input" && ["button", "submit", "reset"].includes(el.type)) {
      name = normalized(el.value);
    }
    name ||= normalized(el.getAttribute("placeholder"));
    const entry = { role, name, depth };
    if (t === "input" && ["checkbox", "radio"].includes(el.type)) entry.checked = el.checked;
    if (el.matches(":disabled") || el.getAttribute("aria-disabled") === "true") entry.disabled = true;
    if (t === "textarea" ||
        (t === "input" && ["textbox", "searchbox", "spinbutton", "slider"].includes(native))) {
      entry.value = String(el.value ?? "").slice(0, MAX_FIELD);
    } else if (el.isContentEditable) {
      entry.value = smallText(el);
    }
    return entry;
  }

  const query = verb === "find" ? normalized(params.query).toLowerCase() : "";
  const limit = verb === "find" ? params.limit : MAX_ELEMENTS;
  const inherited = root ? ancestors(root) : { skip: false, secret: false };
  if (inherited.limited) markTruncated();
  if (!inherited.skip) {
    walk(root, inherited.secret, params.max_depth, (node, depth, secret) => {
      if (params.mode === "text") {
        if (node.nodeType !== 3) return;
        const part = normalized(node.data, MAX_TEXT);
        if (!part) return;
        const remaining = MAX_TEXT - text.length - Number(Boolean(text));
        const exceeded = part.length > remaining || node.length > MAX_TEXT * 2;
        if (remaining > 0) text += (text ? " " : "") + part.slice(0, remaining);
        if (exceeded || text.length === MAX_TEXT) {
          markTruncated();
          return false;
        }
        return;
      }
      if (node.nodeType !== 1) return;
      const entry = describe(node, secret, depth);
      if (!entry || (query && !`${entry.role} ${entry.name}`.toLowerCase().includes(query))) return;
      if (elements.length >= limit) {
        markTruncated();
        return false;
      }
      elements.push({ ref: makeRef(node), ...entry });
    }, markTruncated);
  }
  return {
    url: location.href.slice(0, 4096),
    title: document.title.slice(0, MAX_FIELD),
    truncated,
    ...(params.mode === "text" ? { text } : { elements }),
  };
}

export async function page(tabId, verb, params = {}, session) {
  if (!Number.isInteger(tabId) || tabId < 0 || typeof session !== "string" ||
      !session.length || session.length > 256 || !params || typeof params !== "object") {
    throw new Error("invalid_params");
  }
  const integer = (value, fallback, min, max) => {
    if (value === undefined) return fallback;
    if (!Number.isInteger(value) || value < min) throw new Error("invalid_params");
    return Math.min(value, max);
  };
  const ref = (value) => {
    if (typeof value !== "string" || !value.length || value.length > 96) {
      throw new Error("stale_ref");
    }
    return value;
  };
  let args;
  switch (verb) {
    case "read_page": {
      const mode = params.mode ?? "interactive";
      if (!["interactive", "all", "text"].includes(mode)) throw new Error("invalid_params");
      args = { mode, max_depth: integer(params.max_depth, 12, 0, 64) };
      if (params.root_ref !== undefined) args.root_ref = ref(params.root_ref);
      break;
    }
    case "find":
      if (typeof params.query !== "string" || params.query.length > 240 || !params.query.trim()) {
        throw new Error("invalid_params");
      }
      args = { mode: "all", query: params.query, limit: integer(params.limit, 50, 1, 100), max_depth: 64 };
      break;
    case "resolve":
      args = { ref: ref(params.ref) };
      break;
    case "focus":
      if (params.clear !== undefined && typeof params.clear !== "boolean") {
        throw new Error("invalid_params");
      }
      args = { ref: ref(params.ref), clear: params.clear === true };
      break;
    default:
      throw new Error("unknown_verb");
  }
  const results = await chrome.scripting.executeScript({
    target: { tabId, frameIds: [0] },
    world: "ISOLATED",
    func: inPage,
    args: [tabId, verb, args, session],
  });
  const result = results?.[0]?.result;
  if (!result) throw new Error("page_unavailable");
  if (result.error) throw new Error(result.error);
  return result;
}
