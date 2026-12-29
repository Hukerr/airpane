'use strict';

// Reuse the frozen gear codec. Only its copy() entry point dispatches on
// the document tag. Do not accept an Electron manifest in a native feed.
const codec = require('./shared/blocks.cjs');
const FORMAT = 'quietshift/native/1';

function copy(image, dirs, dest) {
  if (image.format !== FORMAT || Object.hasOwn(image, 'page')) throw Error('Expected a native release');
  return codec.copy({ ...image, format: codec.FORMAT }, dirs, dest);
}

module.exports = { ...codec, FORMAT, copy };
