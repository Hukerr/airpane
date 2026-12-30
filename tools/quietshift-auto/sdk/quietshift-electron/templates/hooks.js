(() => {
  const field = document.querySelector('textarea');
  const preview = document.getElementById('preview');
  const edition = document.getElementById('edition');
  if (edition) edition.textContent = '第 ' + document.currentScript.dataset.version + ' 版';
  if (!field) throw Error('请先在 quietshift/hooks.js 中配置要交接的业务状态');
  window.quietshift.registerState({
    capture() {
      return { schema: 1, draft: field.value, start: field.selectionStart, end: field.selectionEnd,
        direction: field.selectionDirection, scroll: field.scrollTop, preview: preview?.scrollTop ?? 0 };
    },
    restore(s) {
      if (s?.schema !== 1 || typeof s.draft !== 'string' ||
          (field.maxLength >= 0 && s.draft.length > field.maxLength)) return false;
      field.value = s.draft;
      field.dispatchEvent(new Event('input', { bubbles: true }));
      field.focus({ preventScroll: true });
      field.setSelectionRange(s.start, s.end, s.direction);
      field.scrollTop = s.scroll;
      if (preview) preview.scrollTop = s.preview;
      return field.value === s.draft && field.selectionStart === s.start && field.selectionEnd === s.end;
    },
    isBusy() { return Boolean(document.querySelector('[aria-busy="true"]')); },
    healthCheck() { return field.isConnected && !field.disabled && !field.readOnly; },
  });
})();
