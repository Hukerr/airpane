'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const {validate} = require('../../tools/publish-quietshift.cjs');
const config = require('../../quietshift.auto.json');
const head = 'a'.repeat(40), digest = 'b'.repeat(64), size = 60000000;
const tag = 'v4.7.2';
const env = {
  GITHUB_REPOSITORY: config.repository, GITHUB_EVENT_NAME: 'push', GITHUB_SHA: head,
  GITHUB_REF: 'refs/tags/'+tag, GITHUB_REF_NAME: tag,
};
const metadata = {
  tag_name: tag, published_at: '2026-12-29T10:00:00Z', draft: false, prerelease: false,
  assets: ['AirPane.exe','AirPane-'+tag+'.exe'].map(name=>({
    name, state:'uploaded', size, digest:'sha256:'+digest,
  })),
};

test('publish only the public stable tag through the existing tag or release workflow', () => {
  const check = (event={}, release={}) => validate(config,{...env,...event},head,{...metadata,...release},digest,size);
  assert.equal(check(), true);
  assert.equal(check({GITHUB_EVENT_NAME:'release'}), true);
  assert.equal(check({}, {draft:true}), false);
  assert.equal(check({}, {prerelease:true}), false);
  assert.throws(()=>check({}, {published_at:null}));
  assert.throws(()=>check({}, {tag_name:'v4.7.1'}));
  for (const event of [{GITHUB_EVENT_NAME:'pull_request'}, {GITHUB_SHA:'d'.repeat(40)},
    {GITHUB_REPOSITORY:'example/fork'}, {GITHUB_REF:'refs/heads/main'}]) {
    assert.throws(()=>check(event));
  }
});

test('both uploaded Windows assets must exactly match local bytes', () => {
  for (const mutation of [
    list=>list.pop(), list=>list.push(list[0]), list=>list[0].size++,
    list=>list[1].digest='sha256:'+'f'.repeat(64), list=>list[1].state='new',
  ]) {
    const release=structuredClone(metadata);
    mutation(release.assets);
    assert.throws(()=>validate(config,env,head,release,digest,size));
  }
});
