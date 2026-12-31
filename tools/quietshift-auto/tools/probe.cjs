'use strict';
// Fixed build-side check, run with Node permissions on a private candidate.
// Require the same exports used by an installation without running an app,
// opening a network connection, writing a cache or invoking an OS installer.
const assert=require('node:assert/strict');
const path=require('node:path');
const [root,version]=process.argv.slice(2);

function check(file,names) {
  const mod=require(path.join(root,file));
  for(const name of names) assert.equal(typeof mod[name],'function');
  return mod;
}

async function main() {
  check('start.cjs',['openAuto','readBase','inspect','sdkStatus','refreshSDK']);
  check('components/index.cjs',['openComponentDesktop','openComponents']);
  check('components/bridge.cjs',['bridge']);
  check('components/desktop.cjs',['openComponentDesktop']);
  check('components/review.cjs',['review']);
  const probe=check('bootstrap/probe.cjs',['load']);
  const api=probe.load(root,version);
  assert.equal(api.version,version);
  assert.equal(await api.health(),true);
  assert.equal(await api.components.check(),true);
  process.stdout.write('ready '+version);
}
main().catch(()=>{process.exitCode=1;});
