'use strict';

// Loaded only by the opt-in task API. Keep component updates usable on Node 20.
const fs = require('node:fs');
const path = require('node:path');
const { createHash } = require('node:crypto');

const terminal = state => ['completed', 'failed', 'cancelled', 'interrupted'].includes(state);
const digest = bytes => createHash('sha256').update(bytes).digest('hex');
const columns = 'key,type,state,seq,workerPid,createdAt,updatedAt,error,redacted';
function number(value, min, max) {
  if (!Number.isSafeInteger(value) || value < min || value > max) throw Error('Invalid task limit or cursor');
  return value;
}
function name(value) {
  if (typeof value !== 'string' || !/^[a-zA-Z0-9][a-zA-Z0-9._:-]{0,127}$/.test(value)) {
    throw Error('Invalid task key or type');
  }
  return value;
}

// Normalize object keys before fingerprinting. Never treat invalid values as
// null or silently drop them and risk reusing a different request.
function encode(value) {
  let items = 0;
  function normalize(item, depth) {
    if (depth > 32 || ++items > 8192) throw Error('Task JSON too complex');
    if (item === null || typeof item === 'boolean' || Number.isFinite(item)) return item;
    if (typeof item === 'string' && item.length <= 32768) return item;
    if (typeof item === 'object' && !Object.getOwnPropertySymbols(item).length) {
      const array = Array.isArray(item);
      const keys = Object.getOwnPropertyNames(item);
      if (array) {
        if (item.length > 8192 || keys.length !== item.length + 1 || keys.pop() !== 'length' ||
            keys.some((k, i) => k !== String(i))) throw Error('Expected dense JSON array');
      } else if (![Object.prototype, null].includes(Object.getPrototypeOf(item))) {
        throw Error('Expected plain JSON object');
      } else keys.sort();
      const data = array ? [] : Object.create(null);
      for (const k of keys) {
        const d = Object.getOwnPropertyDescriptor(item, k);
        if (!d?.enumerable || !Object.hasOwn(d, 'value')) throw Error('Expected enumerable JSON data');
        data[k] = normalize(d.value, depth + 1);
      }
      return data;
    }
    throw Error('Expected plain task JSON up to 32768 bytes');
  }
  const text = JSON.stringify(normalize(value, 0));
  if (Buffer.byteLength(text) > 32768) throw Error('Task JSON exceeds 32768 bytes');
  return text;
}

function describe(row) {
  if (!row) return null;
  const task = { ...row, redacted: Boolean(row.redacted) };
  if (row.result != null) task.result = JSON.parse(row.result);
  return task;
}

function open(directory) {
  const { DatabaseSync } = require('node:sqlite');
  const file = path.join(directory, 'tasks.sqlite');
  fs.mkdirSync(directory, { recursive: true, mode: 0o700 });
  for (const p of [directory, file, file + '-wal', file + '-shm', file + '-journal']) {
    const st = fs.lstatSync(p, { throwIfNoEntry: false });
    if (st && (p === directory ? !st.isDirectory() : !st.isFile() || st.nlink !== 1)) {
      throw Error('Use a private local task directory');
    }
  }
  const db = new DatabaseSync(file);
  const prepared = new Map();
  function sql(query) {
    if (!prepared.has(query)) prepared.set(query, db.prepare(query));
    return prepared.get(query);
  }
  function tx(fn, write = true) {
    db.exec(write ? 'BEGIN IMMEDIATE' : 'BEGIN');
    try {
      const result = fn();
      db.exec('COMMIT');
      return result;
    } catch (error) {
      db.exec('ROLLBACK');
      throw error;
    }
  }
  try {
    db.exec('PRAGMA busy_timeout=4000; PRAGMA trusted_schema=OFF; PRAGMA synchronous=FULL;');
    // The database creation race is serialized by SQLite, including on a cold start.
    tx(() => {
      const version = sql('PRAGMA user_version').get().user_version;
      if (version === 1) return;
      if (version !== 0) throw Error('Unsupported task database version');
      db.exec(`
        CREATE TABLE service(id INTEGER PRIMARY KEY CHECK(id=1), worker TEXT NOT NULL,
          concurrency INTEGER NOT NULL, pid INTEGER NOT NULL, nonce TEXT NOT NULL) STRICT;
        CREATE TABLE tasks(key TEXT PRIMARY KEY, type TEXT NOT NULL, fingerprint TEXT NOT NULL,
          state TEXT NOT NULL, input TEXT, result TEXT, error TEXT, workerPid INTEGER,
          createdAt INTEGER NOT NULL, updatedAt INTEGER NOT NULL, seq INTEGER NOT NULL DEFAULT 0,
          bytes INTEGER NOT NULL DEFAULT 0, redacted INTEGER NOT NULL DEFAULT 0) STRICT;
        CREATE INDEX by_state ON tasks(state);
        CREATE TABLE events(key TEXT NOT NULL, seq INTEGER NOT NULL, data TEXT NOT NULL,
          PRIMARY KEY(key,seq)) WITHOUT ROWID, STRICT;
        PRAGMA user_version=1;
      `);
    });
    if (sql('PRAGMA journal_mode=WAL').get().journal_mode !== 'wal') throw Error('WAL unavailable');
    db.exec('PRAGMA synchronous=FULL;');
  } catch (e) { db.close(); throw e; }
  const get = key => describe(sql('SELECT ' + columns + ',result FROM tasks WHERE key=?').get(name(key)));
  function finish(key, state, result = null, error = null) {
    sql('UPDATE tasks SET state=?, result=?, error=?, input=NULL, updatedAt=? WHERE key=?')
      .run(state, result, error, Date.now(), key);
  }
  return { sql, tx, get, finish, close: () => db.close() };
}

module.exports = { open, terminal, digest, name, encode, number, columns, describe };
