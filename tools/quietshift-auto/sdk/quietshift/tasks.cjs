'use strict';

const fs = require('node:fs');
const path = require('node:path');
const { spawn } = require('node:child_process');
const { randomUUID } = require('node:crypto');
const { setTimeout: delay } = require('node:timers/promises');
const { open, terminal, digest, name, encode, number, columns, describe } = require('./task-store.cjs');

function alive(pid) {
  try { process.kill(pid, 0); return true; }
  catch (error) { if (error.code === 'ESRCH') return false; throw error; }
}

// SQLite is both the durable inbox and the local transport. No listening port,
// access token, global daemon or renderer-selected executable is needed.
function openTasks({ directory, worker, concurrency = 2 }) {
  const [major, minor] = process.versions.node.split('.').map(Number);
  if (major < 22 || (major === 22 && minor < 13) || (major === 23 && minor < 4)) {
    throw Error('Background tasks require Node 22.13+, 23.4+ or 24+');
  }
  if (!path.isAbsolute(directory) || !path.isAbsolute(worker) || !worker.endsWith('.cjs')) {
    throw Error('Use an absolute task directory and an absolute .cjs worker path');
  }
  number(concurrency, 1, 32);
  directory = path.resolve(directory);
  worker = fs.realpathSync(worker);
  const hash = digest(fs.readFileSync(worker));
  const { sql, get, tx, finish, close: disconnect } = open(directory);
  const lifecycle = new AbortController();
  function check() {
    if (lifecycle.signal.aborted) throw Error('Task client closed');
  }

  // Called under BEGIN IMMEDIATE, including the worker's idle-exit handshake.
  // An uncommitted child can never claim a task. PID reuse fails closed.
  function wake() {
    const owner = sql('SELECT * FROM service WHERE id=1').get();
    if (owner.worker !== hash || owner.concurrency !== concurrency) throw Error('Task worker configuration changed');
    if (owner.pid) {
      if (alive(owner.pid)) return;
      sql(`UPDATE tasks SET state='interrupted',input=NULL,error='Worker exited before committing an outcome',
        updatedAt=? WHERE state IN ('running','cancelling')`).run(Date.now());
      sql("UPDATE service SET pid=0,nonce='' WHERE id=1").run();
    }
    if (!sql("SELECT 1 FROM tasks WHERE state='queued' LIMIT 1").get()) return;
    const nonce = randomUUID();
    const env = { ...process.env, QUIETSHIFT_TASK_BOOT: JSON.stringify({ directory, worker, nonce }) };
    for (const key of ['NODE_OPTIONS', 'NODE_PATH', 'ELECTRON_RUN_AS_NODE', 'QUIETSHIFT_SIGNING_KEY']) delete env[key];
    const child = spawn(process.execPath, [path.join(__dirname, 'task-worker.cjs')], {
      cwd: directory, env, detached: true, windowsHide: true, stdio: 'ignore',
    });
    child.on('error', () => {}); // spawn failures have no PID, the transaction rolls back
    if (!child.pid) throw Error('Cannot launch task worker');
    child.unref();
    sql('UPDATE service SET pid=?,nonce=? WHERE id=1').run(child.pid, nonce);
  }
  function refresh() {
    check();
    const { pid } = sql('SELECT pid FROM service WHERE id=1').get();
    if (pid && !alive(pid)) tx(wake);
  }
  try {
    tx(() => {
      sql("INSERT OR IGNORE INTO service VALUES(1,?,?,0,'')").run(hash, concurrency);
      wake();
    });
  } catch (e) { disconnect(); throw e; }

  function submit({ key, type, input }) {
    check();
    name(key);
    name(type);
    const data = encode(input);
    const fingerprint = digest(data);
    return tx(() => {
      const existing = sql('SELECT type,fingerprint FROM tasks WHERE key=?').get(key);
      if (existing) {
        if (type !== existing.type || fingerprint !== existing.fingerprint) throw Error('Task key conflict');
      } else {
        const count = sql("SELECT count(*) AS n FROM tasks WHERE state IN ('running','cancelling','queued')").get();
        if (count.n >= 512) throw Error('Task queue full');
        const now = Date.now();
        sql(`INSERT INTO tasks(key,type,fingerprint,input,state,createdAt,updatedAt)
             VALUES(?,?,?,?,'queued',?,?)`).run(key, type, fingerprint, data, now, now);
      }
      wake();
      return { created: !existing, task: get(key) };
    });
  }
  function cancel(key) {
    check();
    return tx(() => {
      const task = get(key);
      if (!task) throw Error('Unknown task');
      if (task.state === 'queued') finish(key, 'cancelled');
      if (task.state === 'running') {
        sql("UPDATE tasks SET state='cancelling',updatedAt=? WHERE key=?").run(Date.now(), key);
      }
      wake();
      return get(key);
    });
  }
  function read(key, after = 0, limit = 32) {
    refresh();
    number(after, 0, Number.MAX_SAFE_INTEGER);
    number(limit, 1, 64);
    return tx(() => {
      const task = get(key);
      if (!task) throw Error('Unknown task');
      if (task.redacted) throw Error('Task data redacted');
      if (after > task.seq) throw Error('Invalid task cursor');
      const events = [];
      let bytes = 0;
      for (const row of sql('SELECT seq,data FROM events WHERE key=? AND seq>? ORDER BY seq LIMIT ?')
        .iterate(key, after, limit)) {
        if ((bytes += Buffer.byteLength(row.data)) > 196608) break;
        if (row.seq !== after + 1) throw Error('Task event gap');
        events.push({ seq: row.seq, data: JSON.parse(row.data) });
        after++;
      }
      if (!events.length && after !== task.seq) throw Error('Missing task events');
      return { task, events, next: after, done: after === task.seq && terminal(task.state) };
    }, false);
  }
  async function* watch(key, { after = 0, signal, pollMs = 80 } = {}) {
    number(pollMs, 10, 60000);
    const stop = signal ? AbortSignal.any([signal, lifecycle.signal]) : lifecycle.signal;
    let last;
    for (;;) {
      stop.throwIfAborted();
      const page = read(key, after);
      const next = page.next, state = page.task.state, done = page.done, caughtUp = next === page.task.seq;
      if (last !== state || next !== after || done) yield page;
      if (done) return;
      last = state;
      after = next;
      if (caughtUp) await delay(pollMs, undefined, { signal: stop });
    }
  }
  function redact(key) {
    check();
    return tx(() => {
      const task = get(key);
      if (!task || !terminal(task.state)) throw Error('Expected a finished task');
      sql('DELETE FROM events WHERE key=?').run(key);
      sql('UPDATE tasks SET redacted=1,error=NULL,result=NULL WHERE key=?').run(key);
    });
  }
  function list(limit = 50, types) {
    refresh();
    number(limit, 1, 200);
    const query = 'SELECT ' + columns + ' FROM tasks';
    const tail = ' ORDER BY rowid DESC LIMIT ?';
    if (types === undefined) return sql(query + tail).all(limit).map(describe);
    if (!Array.isArray(types) || !types.length || types.length > 128) throw Error('Invalid task types');
    // Filter before limiting. A private task must not hide the latest allowed one.
    return sql(query + ' WHERE type IN (SELECT value FROM json_each(?))' + tail)
      .all(JSON.stringify(Array.from(types, name)), limit).map(describe);
  }
  function close() {
    if (lifecycle.signal.aborted) return;
    lifecycle.abort();
    disconnect();
  }
  return Object.freeze({ submit, get: key => { refresh(); return get(key); }, list, read, watch, cancel, redact, close });
}
module.exports = { openTasks };
