// WebView2 acceptance driver. No HTTP server or external data.
let requestID = 0;
const waiting = new Map();
window.acceptAnswer = (id, data) => {
  waiting.get(id)?.(data);
  waiting.delete(id);
};
const call = (route, body = {}) => new Promise(resolve => {
  waiting.set(++requestID, resolve);
  window.chrome.webview.postMessage(JSON.stringify({id: requestID, route, body}));
});
apiGet = apiPost = call;
window.addEventListener('error', event => call('event', {error: String(event.message)}));
window.addEventListener('unhandledrejection', event => call('event', {error: String(event.reason)}));
(async () => {
  const first = (await call('control')).initial;
  const wait = ms => new Promise(resolve => setTimeout(resolve,ms));
  await loadPrefs();
  bindEvents();
  if (first) $('deviceSearch').value = 'draft kept during SDK refresh';
  await refreshState();
  if (first) {
    switchView('settings','security');
    app.selectedId = 'lab';
    app.selectionExplicit = true;
    $('viewSettings').scrollTop = 76;
    shift.lastInput = 0; // time threshold is unit-tested; accelerate the idle clock here.
  }
  const describe = () => ({
    draft: $('deviceSearch').value.length, tab: app.settingsTab, view: app.view,
    selected: app.selectedId, scroll: $('viewSettings').scrollTop, frozen: !!document.body.inert,
    sdkVisible: !!document.querySelector('#sdkState,[id*="sdkInterval"]') ||
      /QuietShift|SDK/i.test($('setTabAbout').textContent), waiting: shift.waiting,
    interval: app.checks && $('checkInterval').value, hint: $('checkIntervalHint').textContent
  });
  let previous;
  for (;;) {
    const control = await call('control');
    if (control.interval) {
      switchView('settings', 'about');
      const select = $('checkInterval');
      if (select.disabled || !select.getClientRects().length) throw Error('interval is unavailable');
      if (control.interval === 'manual') {
        if ($('btnCheckUpdate').disabled) throw Error('manual check disabled');
        $('btnCheckUpdate').click();
      } else {
        select.value = control.interval;
        select.dispatchEvent(new Event('change'));
        while (app.savingInterval) await wait(25);
        if (select.value !== control.interval) throw Error('setting failed: ' + $('toast').textContent);
      }
      switchView('settings','security');
      $('viewSettings').scrollTop = 76;
      shift.lastInput = 0;
    }
    if (!control.draft) $('deviceSearch').value = '';
    await refreshState();
    const state = describe();
    if (JSON.stringify(state) !== previous) {
      await call('event',state);
      previous = JSON.stringify(state);
    }
    if (!first && !state.frozen && !shift.trial && shift.restored) {
      await call('done',state);
      return;
    }
    await wait(300);
  }
})();
