'use strict';

const { setTimeout: delay } = require('node:timers/promises');
const { TextDecoder } = require('node:util');

const LIMIT = 1024 * 1024;
const SLOTS = 128;
const protocol = 'quietshift/desktop/1';

// One duplex stdio channel per child. Keep framing independent of the host
// framework, OS, stdout chunk boundaries and asynchronous response order.
function connect(child, version, timeout, event, lost) {
  const pending = new Map();
  const decoder = new TextDecoder('utf-8', { fatal: true });
  let next = 0, ended, stop, ready = false;
  let goodbye;
  const gone = new Promise(resolve => { goodbye = resolve; });
  const buffer = Buffer.allocUnsafe(LIMIT);
  let offset = 0;

  function fail(error) {
    if (ended) return;
    ended = error;
    for (const item of pending.values()) item.reject(error);
    pending.clear();
    if (!stop) lost(error);
  }
  child.once('error', fail);
  child.stdin.on('error', fail);
  child.stdout.on('error', fail);
  child.once('exit', (code, signal) => {
    fail(Error('Host ' + version + ' exited (' + (signal ?? code) + ')'));
    goodbye();
  });
  child.once('close', goodbye);
  child.stdout.once('end', () => fail(Error('Host ' + version + ' closed the channel')));

  function frame(bytes) {
    // Stock Electron for Windows prints an initial CRLF to stdout.
    if (bytes.length === 0 || (bytes.length === 1 && bytes[0] === 13)) return;
    const msg = JSON.parse(decoder.decode(bytes));
    if (!msg || typeof msg !== 'object' || Array.isArray(msg)) throw Error('Invalid host message');
    if (typeof msg.event === 'string' && !Object.hasOwn(msg, 'id')) {
      if (!ready || !/^[a-z][a-z0-9.-]{0,47}$/.test(msg.event)) throw Error('Unexpected host event');
      event(msg.event, msg.data);
      return;
    }
    if (!Number.isSafeInteger(msg.id) || msg.id < 1 || msg.id > next ||
        Object.hasOwn(msg, 'result') === Object.hasOwn(msg, 'error')) throw Error('Invalid response');
    const p = pending.get(msg.id);
    if (!p) return; // A timed-out job may still reply. Never issue that ID again.
    if (Object.hasOwn(msg, 'error')) p.reject(Error(String(msg.error).slice(0, 300)));
    else p.resolve(msg.result);
  }

  child.stdout.on('data', chunk => {
    if (ended) return;
    try {
      for (let pos = 0; pos < chunk.length;) {
        const lf = chunk.indexOf(10, pos);
        const end = lf < 0 ? chunk.length : lf;
        if (offset + end - pos > LIMIT) throw Error('Host message too large');
        offset += chunk.copy(buffer, offset, pos, end);
        if (lf === -1) break;
        frame(buffer.subarray(0, offset));
        offset = 0;
        pos = end + 1;
      }
    } catch (error) {
      fail(error);
      child.kill();
    }
  });

  async function request(method, params = null, ms = timeout) {
    if (ended) throw ended;
    // Reserve room for control traffic under a full application workload.
    if (pending.size >= SLOTS + (method === 'job' ? 0 : 8) ||
        child.stdin.writableLength >= 4 * LIMIT) throw Error('Host channel busy');
    const id = ++next;
    const line = JSON.stringify({ id, method, params });
    if (Buffer.byteLength(line) > LIMIT) throw Error('Request too large');
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => finish(reject, Error('Host timeout: ' + method)), ms);
      function finish(fn, value) {
        if (!pending.delete(id)) return;
        clearTimeout(timer);
        fn(value);
      }
      pending.set(id, {
        resolve: value => finish(resolve, value),
        reject: error => finish(reject, error),
      });
      child.stdin.write(line + '\n', error => { if (error) fail(error); });
    });
  }

  async function handshake() {
    const answer = await request('hello', { protocol });
    if (answer?.protocol !== protocol || answer.version !== version || answer.pid !== child.pid) {
      throw Error('Unexpected host protocol, version or PID');
    }
    ready = true;
  }

  function close() {
    stop ??= Promise.resolve().then(async () => {
      if (!ended) child.stdin.end();
      const controller = new AbortController();
      try {
        await Promise.race([gone, delay(Math.min(timeout, 1500), undefined, { signal: controller.signal })]);
      } finally { controller.abort(); }
      if (child.exitCode === null && child.signalCode === null && child.pid) child.kill('SIGKILL');
      await gone;
    });
    return stop;
  }
  return { pid: child.pid, version, handshake, request, close, get error() { return ended; } };
}

module.exports = { connect, protocol };
