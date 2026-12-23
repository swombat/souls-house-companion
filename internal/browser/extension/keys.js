const Alt = 1, Control = 2, Meta = 4, Shift = 8;
const modifierBits = new Map([
  ["Alt", Alt], ["Control", Control], ["Ctrl", Control], ["Meta", Meta], ["Shift", Shift],
]);
const named = new Map([
  ["Enter", 13], ["Tab", 9], ["Escape", 27], ["Backspace", 8], ["Delete", 46],
  ["ArrowLeft", 37], ["ArrowRight", 39], ["ArrowUp", 38], ["ArrowDown", 40],
  ["Home", 36], ["End", 35], ["PageUp", 33], ["PageDown", 34], ["Space", 32],
]);

// US physical positions. The CDP Windows virtual key is an OEM key code,
// not the character's code point (e.g. "." is 0xbe, not Delete's 0x2e).
const printable = new Map();
for (const [base, shifted, code, vk] of [
  ["`", "~", "Backquote", 0xc0], ["-", "_", "Minus", 0xbd],
  ["=", "+", "Equal", 0xbb], ["[", "{", "BracketLeft", 0xdb],
  ["]", "}", "BracketRight", 0xdd], ["\\", "|", "Backslash", 0xdc],
  [";", ":", "Semicolon", 0xba], ["'", '"', "Quote", 0xde],
  [",", "<", "Comma", 0xbc], [".", ">", "Period", 0xbe],
  ["/", "?", "Slash", 0xbf],
  ...Array.from(")!@#$%^&*(", (symbol, i) => [String(i), symbol, `Digit${i}`, 48 + i]),
  ...Array.from("abcdefghijklmnopqrstuvwxyz", (letter, i) =>
    [letter, letter.toUpperCase(), `Key${letter.toUpperCase()}`, 65 + i]),
]) {
  const physical = {base, shifted, code, vk};
  printable.set(base, physical);
  printable.set(shifted, physical);
}

const shortcuts = new Map([
  ["a", "selectAll"], ["c", "copy"], ["v", "paste"],
  ["z", "undo"], ["x", "cut"],
]);
const arrowMoves = new Map([
  ["ArrowLeft", ["moveLeft", "moveWordLeft", "moveToBeginningOfLine"]],
  ["ArrowRight", ["moveRight", "moveWordRight", "moveToEndOfLine"]],
  ["ArrowUp", ["moveUp", "moveParagraphBackward", "moveToBeginningOfDocument"]],
  ["ArrowDown", ["moveDown", "moveParagraphForward", "moveToEndOfDocument"]],
]);

function macCommand(key, modifiers) {
  if (modifiers === Meta) {
    const shortcut = shortcuts.get(key.toLowerCase());
    if (shortcut) return shortcut;
  }
  if (modifiers === (Meta | Shift) && key.toLowerCase() === "z") return "redo";

  const chord = modifiers & ~Shift;
  const moves = arrowMoves.get(key);
  let command;
  if (moves) {
    if (chord === 0) command = moves[0];
    if (chord === Alt) command = moves[1];
    if (chord === Meta) command = moves[2];
  } else if (chord === 0 && (key === "Home" || key === "End")) {
    command = key === "Home" ? "moveToBeginningOfDocument" : "moveToEndOfDocument";
  }
  return command && (modifiers & Shift ? `${command}AndModifySelection` : command);
}

export function keyEvents(spec, isMac) {
  if (typeof spec !== "string") throw new Error("invalid");

  // A literal plus is also a key: "+" or, in a chord, e.g. "Ctrl++".
  const separator = spec.lastIndexOf("+", spec.endsWith("+") ? spec.length - 2 : spec.length - 1);
  const keySpec = spec === "+" ? spec : spec.slice(separator + 1);
  let modifiers = 0;
  if (keySpec !== spec) {
    for (const prefix of spec.slice(0, separator).split("+")) {
      const bit = modifierBits.get(prefix);
      if (!bit) throw new Error("invalid");
      modifiers |= bit;
    }
  }

  const physical = printable.get(keySpec);
  let key = keySpec;
  let code, windowsVirtualKeyCode, text = "", unmodifiedText = "";
  if (physical) {
    ({code, vk: windowsVirtualKeyCode} = physical);
    key = modifiers & Shift ? physical.shifted : keySpec;
    text = key;
    unmodifiedText = physical.base;
  } else if (keySpec === " " || named.has(keySpec)) {
    code = keySpec === " " ? "Space" : keySpec;
    windowsVirtualKeyCode = named.get(code);
    if (code === "Space") key = text = unmodifiedText = " ";
    if (code === "Enter") text = unmodifiedText = "\r";
  } else if (/^[^\p{Cc}\p{Cs}]$/u.test(keySpec)) {
    // A literal outside the US table has no known physical position.
    text = unmodifiedText = key;
  } else {
    throw new Error("invalid");
  }

  if (modifiers & (Alt | Control | Meta)) text = unmodifiedText = "";
  const fields = {key, modifiers};
  if (code !== undefined) Object.assign(fields, {code, windowsVirtualKeyCode});
  const down = {...fields, type: text ? "keyDown" : "rawKeyDown", text, unmodifiedText};
  const command = isMac ? macCommand(key, modifiers) : undefined;
  if (command) down.commands = [command];
  return [down, {...fields, type: "keyUp"}];
}
