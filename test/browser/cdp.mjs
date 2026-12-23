import { once } from 'node:events';
import { setTimeout as sleep } from 'node:timers/promises';

export async function until(label, check, ms = 10_000) {
  const end = Date.now() + ms;
  while (Date.now() < end) {
    const value = await check();
    if (value) return value;
    await sleep(30);
  }
  throw new Error(`Timed out: ${label}`);
}

export function connectCDP(chrome) {
  let next = 0;
  let tail = '';
  let closed;
  const pending = new Map();
  function close(error) {
    closed ??= error;
    for (const complete of pending.values()) complete(closed);
  }
  chrome.on('error', close);
  chrome.on('exit', (code, signal) =>
    close(new Error(`Chrome exited (${signal ?? code})`)));
  chrome.stdio[3].on('error', close);
  chrome.stdio[4].on('error', close);
  chrome.stdio[4].on('end', () => close(new Error('Chrome closed its CDP pipe')));
  chrome.stdio[4].setEncoding('utf8');
  chrome.stdio[4].on('data', (data) => {
    const messages = (tail + data).split('\0');
    tail = messages.pop();
    for (const raw of messages) {
      if (!raw) continue;
      const { id, error, result } = JSON.parse(raw);
      pending.get(id)?.(error && new Error(error.message), result);
    }
  });
  return function send(method, params = {}, sessionId) {
    if (closed) return Promise.reject(closed);
    const id = ++next;
    return new Promise((resolve, reject) => {
      const complete = (error, result) => {
        clearTimeout(timer);
        pending.delete(id);
        error ? reject(new Error(`${method}: ${error.message}`)) : resolve(result);
      };
      const timer = setTimeout(() => complete(new Error('timed out')), 10_000);
      pending.set(id, complete);
      chrome.stdio[3].write(JSON.stringify({ id, method, params, sessionId }) + '\0');
    });
  };
}

export async function stopChrome(chrome) {
  if (!chrome?.pid || chrome.exitCode !== null || chrome.signalCode !== null) return;
  const exited = once(chrome, 'exit');
  chrome.kill('SIGTERM');
  await Promise.race([exited, sleep(3000, undefined, { ref: false })]);
  if (chrome.exitCode === null && chrome.signalCode === null) {
    chrome.kill('SIGKILL');
    await exited;
  }
}
