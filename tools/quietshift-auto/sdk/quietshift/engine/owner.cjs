'use strict';

const fs = require('node:fs/promises');
const { join } = require('node:path');
const { randomUUID } = require('node:crypto');

function alive(pid) {
  try { process.kill(pid, 0); return true; }
  catch (error) { return error.code !== 'ESRCH'; }
}

// Publish a unique claim BEFORE listing. Concurrent contenders may both back off,
// but cannot both win on a coherent local filesystem. Never unlink a shared name.
async function claim(directory) {
  const name = '.quietshift-' + process.pid + '-' + randomUUID() + '.lock';
  const file = join(directory, name);
  await fs.writeFile(file, '', { flag: 'wx', mode: 0o600 });
  const release = () => fs.rm(file, { force: true });
  try {
    for (const entry of await fs.readdir(directory)) {
      const match = /^\.quietshift-([1-9][0-9]{0,9})-[0-9a-f-]{36}\.lock$/.exec(entry);
      if (entry === name || !match) continue;
      const pid = Number(match[1]);
      if (pid > 2147483647 || alive(pid)) throw Error('Cache directory already in use');
      await fs.rm(join(directory, entry), { force: true });
    }
    return release;
  } catch (error) {
    await release();
    throw error;
  }
}

module.exports = { claim };
