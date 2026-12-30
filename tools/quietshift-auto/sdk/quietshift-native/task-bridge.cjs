'use strict';

// Only the supervisor sees the task client. onEvent is already gated on the
// active desktop slot. Reply to that exact child, never the next foreground job.
function taskBridge(options) {
  if (options?.checks) return options.checks(taskBridge(options.tasks));
  if (options === undefined) return null;
  const { service, types, allowSubmit = false, allowCancel = false } = options;
  if (!service || !['submit', 'list', 'read', 'get', 'cancel'].every(k => typeof service[k] === 'function') ||
      !Array.isArray(types) || !types.length || types.length > 128 ||
      !Array.from(types).every(t => typeof t === 'string' && /^[a-zA-Z0-9][a-zA-Z0-9._:-]{0,127}$/.test(t)) ||
      typeof allowSubmit !== 'boolean' || typeof allowCancel !== 'boolean') throw Error('Invalid task bridge');
  const allowed = new Set(types);
  const slots = new Map();
  function execute({ op, key, after, limit, request }) {
    if (op === 'list') return service.list(limit, [...allowed]).filter(x => allowed.has(x.type));
    if (op === 'submit' && allowSubmit && allowed.has(request?.type)) return service.submit(request);
    if (!['get', 'read', 'cancel'].includes(op) || (op === 'cancel' && !allowCancel)) throw Error('Task access denied');
    const task = service.get(key);
    if (!task || !allowed.has(task.type)) {
      if (op === 'get') return null;
      throw Error('Unknown task');
    }
    if (op === 'read') return service.read(key, after, limit);
    if (op === 'cancel') return service.cancel(key);
    return task;
  }
  function attach(child, version) {
    slots.set(version, child);
    child.once('close', () => { if (slots.get(version) === child) slots.delete(version); });
  }
  function receive(data, version) {
    const output = slots.get(version)?.stdin;
    if (!output?.writable || !Number.isSafeInteger(data?.ticket)) return;
    const reply = { method: 'task.reply', ticket: data.ticket };
    try {
      if (output.writableLength > 1048576) throw Error('Task bridge busy');
      reply.value = execute(data);
    } catch (e) {
      reply.error = String(e.message).slice(0, 200);
    }
    output.write(JSON.stringify(reply) + '\n');
  }
  return { attach, receive };
}

module.exports = { taskBridge };
