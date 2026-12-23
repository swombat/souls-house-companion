import assert from "node:assert/strict";
import test from "node:test";
import {keyEvents} from "../../internal/browser/extension/keys.js";

test("period inserts text instead of dispatching Delete", () => {
  const fields = {key: ".", code: "Period", modifiers: 0, windowsVirtualKeyCode: 0xbe};
  assert.deepEqual(keyEvents(".", false), [
    {...fields, type: "keyDown", text: ".", unmodifiedText: "."},
    {...fields, type: "keyUp"},
  ]);
  assert.equal(keyEvents("Delete", false)[0].windowsVirtualKeyCode, 46);
});

test("Shift changes printable text but preserves physical keys", () => {
  for (const [spec, key, code, vk, base] of [
    ["Shift+a", "A", "KeyA", 65, "a"],
    ["Shift+1", "!", "Digit1", 49, "1"],
    ["Shift+.", ">", "Period", 0xbe, "."],
    ["+", "+", "Equal", 0xbb, "="],
  ]) {
    const [down, up] = keyEvents(spec, false);
    const fields = {key, code, windowsVirtualKeyCode: vk, modifiers: spec === "+" ? 0 : 8};
    assert.deepEqual(down, {...fields, type: "keyDown", text: key, unmodifiedText: base});
    assert.deepEqual(up, {...fields, type: "keyUp"});
  }
});

test("Shift+Tab is a nonprinting chord with the Tab physical key", () => {
  const fields = {key: "Tab", code: "Tab", modifiers: 8, windowsVirtualKeyCode: 9};
  assert.deepEqual(keyEvents("Shift+Tab", false), [
    {...fields, type: "rawKeyDown", text: "", unmodifiedText: ""},
    {...fields, type: "keyUp"},
  ]);
});

test("modifiers preserve the physical key and suppress text on shortcuts", () => {
  assert.deepEqual(keyEvents("Control+a", false), keyEvents("Ctrl+a", false));
  for (const [spec, mask] of [["Alt+b", 1], ["Ctrl+b", 2], ["Meta+b", 4], ["Meta+Alt+Control+Shift+b", 15]]) {
    const [down, up] = keyEvents(spec, false);
    assert.equal(down.modifiers, mask);
    assert.equal(up.modifiers, mask);
    assert.equal(down.code, "KeyB");
    assert.equal(down.type, "rawKeyDown");
    assert.equal(down.text, "");
    assert.equal(down.unmodifiedText, "");
    assert.equal(down.commands, undefined);
  }
  assert.equal(keyEvents("Ctrl++", false)[0].code, "Equal");
});

test("Mac editing commands go only on keydown", () => {
  for (const [spec, command] of [
    ["Meta+a", "selectAll"], ["Meta+c", "copy"], ["Meta+v", "paste"],
    ["Meta+z", "undo"], ["Meta+Shift+z", "redo"], ["Meta+x", "cut"],
    ["ArrowLeft", "moveLeft"], ["Shift+ArrowUp", "moveUpAndModifySelection"],
    ["Alt+ArrowRight", "moveWordRight"], ["Shift+Alt+ArrowDown", "moveParagraphForwardAndModifySelection"],
    ["Meta+ArrowLeft", "moveToBeginningOfLine"],
    ["Meta+Shift+ArrowRight", "moveToEndOfLineAndModifySelection"],
    ["Meta+ArrowUp", "moveToBeginningOfDocument"], ["Meta+ArrowDown", "moveToEndOfDocument"],
    ["Home", "moveToBeginningOfDocument"], ["Shift+End", "moveToEndOfDocumentAndModifySelection"],
  ]) {
    const [down, up] = keyEvents(spec, true);
    assert.equal(down.type, "rawKeyDown", spec);
    assert.deepEqual(down.commands, [command], spec);
    assert.equal(up.commands, undefined, spec);
    assert.equal(keyEvents(spec, false)[0].commands, undefined, spec);
  }
  for (const spec of ["Ctrl+a", "Meta+Alt+a", "Meta+Shift+x", "Alt+Meta+ArrowLeft"]) {
    assert.equal(keyEvents(spec, true)[0].commands, undefined, spec);
  }
});

test("space, enter and non-US literal text have safe event fields", () => {
  const [space] = keyEvents("Space", false);
  assert.equal(space.key, " ");
  assert.equal(space.text, " ");
  assert.equal(space.code, "Space");
  assert.deepEqual(keyEvents(" ", false), keyEvents("Space", false));
  assert.equal(keyEvents("Enter", false)[0].text, "\r");
  for (const literal of ["é", "🙂"]) {
    const [down] = keyEvents(literal, false);
    assert.equal(down.text, literal);
    assert.equal(down.code, undefined);
    assert.equal(down.windowsVirtualKeyCode, undefined);
  }
});

test("rejects malformed or unknown key specs", () => {
  for (const spec of [undefined, null, 2, {}, "", "Shift+", "+a", "Shift++a",
    "Bogus+a", "Meta+Unknown", "toString", "constructor", "\n", "\ud800", "ab"]) {
    assert.throws(() => keyEvents(spec, false), {name: "Error", message: "invalid"});
  }
});
