'use strict';

const fs = require('node:fs');
const { setTimeout: delay } = require('node:timers/promises');
const { digest, encode, open } = require('./task-store.cjs');

async function run({ directory, worker, nonce }) {
  const { sql, tx, finish, close } = open(directory);
  const active = new Map();
  const owner = sql('SELECT * FROM service WHERE id=1').get();
  if (owner?.pid !== process.pid || owner.nonce !== nonce) return close();
  let handlers;
  function load() {
    if (digest(fs.readFileSync(worker)) !== owner.worker) throw Error('Task module changed');
    const exported = require(worker);
    if (!exported || typeof exported !== 'object') throw Error('Expected handlers');
    return exported;
  }

  function retire() {
    sql("UPDATE service SET pid=0,nonce='' WHERE nonce=?").run(nonce);
  }
  function checkCancel(key, controller) {
    const state = sql('SELECT state FROM tasks WHERE key=?').get(key)?.state;
    if (state === 'cancelling') controller.abort();
    return state;
  }
  async function perform({ key, type, input }, controller) {
    const { signal } = controller;
    function emit(value) {
      if (active.get(key) !== controller) throw Error('Task is no longer running');
      const data = encode(value);
      const bytes = Buffer.byteLength(data);
      return tx(() => {
        const row = sql('SELECT state,seq,bytes FROM tasks WHERE key=?').get(key);
        if (row.state === 'cancelling') throw new DOMException('Cancellation requested', 'AbortError');
        if (row.state !== 'running') throw Error('Task is no longer running');
        if (row.seq >= 100000 || row.bytes + bytes > 32 * 1024 * 1024) throw Error('Task event limit reached');
        const seq = row.seq + 1;
        sql('INSERT INTO events VALUES(?,?,?)').run(key, seq, data);
        sql('UPDATE tasks SET seq=?,bytes=?,updatedAt=? WHERE key=?').run(seq, row.bytes + bytes, Date.now(), key);
        return seq;
      });
    }
    let state = 'completed', result = null, error = null;
    try {
      if (!Object.hasOwn(handlers, type) || typeof handlers[type] !== 'function') throw Error('Unknown task type');
      checkCancel(key, controller);
      signal.throwIfAborted();
      const output = await handlers[type](JSON.parse(input), Object.freeze({ key, type, signal, emit }));
      result = encode(output === undefined ? null : output);
    } catch (cause) {
      const cancelling = checkCancel(key, controller) === 'cancelling';
      if (cancelling && (cause === signal.reason || cause?.name === 'AbortError')) state = 'cancelled';
      else {
        state = 'failed';
        error = String(cause?.message ?? 'Task failed').slice(0, 500);
      }
    }
    // Cancellation is cooperative. A real committed result beats a late cancel.
    tx(() => finish(key, state, result, error));
    active.delete(key);
  }

  for (;;) {
    for (const [key, controller] of active) checkCancel(key, controller);
    const rows = tx(() => {
      const pending = sql("SELECT key,type,input FROM tasks WHERE state='queued' ORDER BY rowid LIMIT ?")
        .all(owner.concurrency - active.size);
      for (const { key } of pending) {
        // Commit the claim BEFORE invoking user code. A process loss past this
        // point leaves uncertain effects and must never resubmit the request.
        sql("UPDATE tasks SET state='running',workerPid=?,updatedAt=? WHERE key=?")
          .run(process.pid, Date.now(), key);
      }
      if (!pending.length && !active.size) retire();
      return pending;
    });
    if (!rows.length && !active.size) break;
    // Module initialization is user code too. Reserve work before requiring
    // it so even an abrupt process.exit() cannot loop on the same request.
    if (!handlers) {
      try { handlers = load(); }
      catch {
        tx(() => {
          for (const row of rows) finish(row.key, 'failed', null, 'Cannot load task module');
          sql(`UPDATE tasks SET state='failed',input=NULL,error='Cannot load task module',
            updatedAt=? WHERE state='queued'`).run(Date.now());
          retire();
        });
        break;
      }
    }
    for (const row of rows) {
      const controller = new AbortController();
      active.set(row.key, controller);
      perform(row, controller).catch(() => process.exit(1));
    }
    await delay(40);
  }
  close();
}

const options = JSON.parse(process.env.QUIETSHIFT_TASK_BOOT);
delete process.env.QUIETSHIFT_TASK_BOOT;
run(options).then(() => process.exit(0), () => process.exit(1));
