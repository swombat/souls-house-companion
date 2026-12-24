import assert from 'node:assert/strict';
import { createServer } from 'node:net';
import { endianness } from 'node:os';

export const hostName = 'house.souls.companion';
export const extensionID = 'ajaccdflanpgmplaajclagipabihdhcf';

// Native messaging uses native-endian uint32 lengths. Chrome caps host->browser
// messages at 1 MiB and extension->host messages at 64 MiB.
const little = endianness() === 'LE';
const readSize = little ? 'readUInt32LE' : 'readUInt32BE';
const writeSize = little ? 'writeUInt32LE' : 'writeUInt32BE';

export function nativeWire() {
  let peer;
  let ready = false;
  let failure;
  let sequence = 0;
  const pending = new Map();
  const sockets = new Set();
  function fail(error) {
    failure ??= error;
    for (const finish of pending.values()) finish(failure);
  }
  function send(message) {
    if (failure) throw failure;
    assert(peer?.writable, 'native host disconnected');
    const body = Buffer.from(JSON.stringify(message));
    assert(body.length <= 1024 * 1024);
    const header = Buffer.alloc(4);
    header[writeSize](body.length);
    peer.write(Buffer.concat([header, body]));
  }
  const server = createServer((socket) => {
    sockets.add(socket);
    socket.on('error', fail);
    socket.on('close', () => {
      sockets.delete(socket);
      if (socket === peer) fail(new Error('Chrome native host disconnected'));
    });
    if (peer) {
      fail(new Error('Unexpected second Chrome native host connection'));
      socket.destroy();
      return;
    }
    peer = socket;
    let tail = Buffer.alloc(0);
    socket.on('data', (chunk) => {
      try {
        tail = Buffer.concat([tail, chunk]);
        while (tail.length >= 4) {
          const size = tail[readSize](0);
          assert(size > 0 && size <= 64 * 1024 * 1024, 'invalid native message length');
          if (tail.length < 4 + size) break;
          const message = JSON.parse(tail.subarray(4, 4 + size).toString('utf8'));
          tail = tail.subarray(4 + size);
          if (!ready) {
            assert.equal(message.type, 'hello');
            assert.equal(message.protocol_version, 1);
            assert.equal(message.extension_version, '0.1.0');
            send({
              type: 'welcome', protocol_version: 1, expected_extension_version: '0.1.0',
              browser_enabled: true, default_profile: true,
            });
            ready = true;
          } else if (message.type === 'set_switch') {
            assert.equal(typeof message.enabled, 'boolean');
            send({type:'switch_state', browser_enabled:message.enabled});
          } else if (message.type === 'result') {
            const finish = pending.get(message.op_id);
            assert(finish, 'unexpected native result op_id');
            assert.equal(message.step_id, 1);
            assert.equal(typeof message.ok, 'boolean');
            finish(null, message);
          }
        }
      } catch (error) {
        fail(error);
      }
    });
  });
  return {
    server,
    isReady() {
      if (failure) throw failure;
      return ready;
    },
    switchOff() {
      send({ type: 'switch_state', browser_enabled: false });
    },
    cancelLatest() {
      send({type:'cancel',op_id:`browser-acceptance-${sequence}`,step_id:1});
    },
    call(verb, params, timeout = 10_000) {
      const op_id = `browser-acceptance-${++sequence}`;
      const deadline_ms = Date.now() + timeout;
      return new Promise((resolve, reject) => {
        const complete = (error, result) => {
          clearTimeout(timer);
          pending.delete(op_id);
          error ? reject(error) : resolve(result);
        };
        const timer = setTimeout(() => complete(new Error(`No native result for ${verb}`)), 12_000);
        pending.set(op_id, complete);
        try {
          send({ type: 'call', op_id, step_id: 1, deadline_ms, resident: 'Mira', verb, params });
        } catch (error) {
          complete(error);
        }
      });
    },
    close() {
      for (const socket of sockets) socket.destroy();
      if (server.listening) return new Promise((resolve) => server.close(resolve));
    },
  };
}
