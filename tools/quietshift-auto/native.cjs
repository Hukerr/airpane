'use strict';
const {settings,sdk,verified,serial}=require('./common.cjs');

// This interface only checks an application offer. Its caller still enforces
// its own OS signature, permissions, monotonic counter and handover barriers.
async function inspect(root,current,raw) {
  const c=settings(root);
  if (c.kind!=='tauri') throw Error('Native executable required');
  const floor=serial(current);
  if(!Buffer.isBuffer(raw)) throw Error('Missing signed application manifest');
  const release=verified(raw,c);
  const doc=require(sdk(c.kind)+'/image.cjs').parseImage(release.body,release.version);
  const [,file]=doc.entries.find(([name])=>name===doc.entry);
  return {
    format:'quietshift/offer/1', id:c.id,
    status:release.version>floor?'available':'unchanged',
    tag:release.tag, version:release.version, digest:release.hash,
    entry:doc.entry, size:file.size, sha256:file.sha256,
    resources:doc.entries.length,
    ...require('./sdk/auto/components.cjs').footprint(doc),
  };
}
module.exports={inspect};
