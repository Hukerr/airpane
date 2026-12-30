"""QuietShift's Tk adapter. Protocol I/O stays on the main thread, except for the line reader."""
from __future__ import annotations

import json
import os
import queue
import sys
import threading
import time
from concurrent.futures import Future
from typing import Any, Callable, Protocol, TYPE_CHECKING

from . import _window

if TYPE_CHECKING:
    import tkinter as tk

__version__ = '0.7.0'
PROTOCOL = 'quietshift/desktop/1'
LIMIT = 1024 * 1024


class View(Protocol):
    def capture(self) -> Any: ...
    def restore(self, state: Any) -> bool | None: ...
    def set_active(self, enabled: bool) -> None: ...
    def is_busy(self) -> bool: ...
    def health_check(self) -> bool: ...
    def on_job(self, data: Any) -> Any: ...


def _send(**msg: Any) -> None:
    data = json.dumps(msg, ensure_ascii=False, allow_nan=False, separators=(',', ':')).encode('utf-8')
    if len(data) > LIMIT:
        raise ValueError('QuietShift frame exceeds 1 MiB')
    sys.stdout.buffer.write(data + b'\n')
    sys.stdout.buffer.flush()


def _line() -> dict | None:
    data = sys.stdin.buffer.readline(LIMIT + 2)
    if not data:
        return None
    if not data.endswith(b'\n') or len(data) > LIMIT + 1:
        raise ValueError('Invalid frame')
    frame = json.loads(data.decode('utf-8'))
    if not isinstance(frame, dict):
        raise ValueError('Expected a frame')
    return frame


class Tasks:
    """Never call result() on a pending future on the Tk thread. Use add_done_callback."""

    def __init__(self, host: Host):
        self._host = host
        self._ticket = 0
        self._pending: dict[int, Future] = {}

    def _request(self, op: str, **data: Any) -> Future:
        host = self._host
        if not host.active or threading.current_thread() is not threading.main_thread():
            raise RuntimeError('Use the active Tk window on its UI thread')
        if len(self._pending) >= 32:
            raise RuntimeError('Too many task requests')
        self._ticket += 1
        ticket = self._ticket
        future: Future = Future()
        _send(event='task', data=dict(op=op, ticket=ticket, **data))
        self._pending[ticket] = future
        host._root.after(10000, lambda: self._finish(dict(ticket=ticket, error='Task reply timed out')))
        return future

    def _finish(self, frame: dict) -> None:
        future = self._pending.pop(frame['ticket'], None)
        if future is not None and not future.done():
            if 'error' in frame:
                future.set_exception(RuntimeError(frame['error']))
            else:
                future.set_result(frame['value'])

    def _detach(self) -> None:
        pending, self._pending = self._pending, {}
        for future in pending.values():
            future.cancel()

    def list(self, limit: int = 50) -> Future:
        return self._request('list', limit=limit)

    def get(self, key: str) -> Future:
        return self._request('get', key=key)

    def read(self, key: str, after: int = 0, limit: int = 32) -> Future:
        return self._request('read', key=key, after=after, limit=limit)

    def submit(self, key: str, task_type: str, value: Any) -> Future:
        return self._request('submit', request=dict(key=key, type=task_type, input=value))

    def cancel(self, key: str) -> Future:
        return self._request('cancel', key=key)


class Host:
    def __init__(self, factory: Callable[[tk.Tk, Host], View], meta: dict):
        self.version: int = meta['version']
        self.origin: int = meta['origin']
        self.active = False
        self.tasks = Tasks(self) if meta['tasks'] else None
        self._idle = meta['idleTime'] / 1000
        self._last = 0.0
        self._factory = factory
        self._view: View | None = None
        self._root: tk.Tk | None = None
        self._inbox: queue.Queue = queue.Queue(150)
        self._pending: dict | None = None

    def changed(self, event=None) -> None:
        """Publish the whole state after each edit. Task progress belongs outside this snapshot."""
        if self.active:
            self._last = time.monotonic()
            _send(event='state', data=self._view.capture())

    def quit(self) -> None:
        if self.active:
            _send(event='quit')

    def _enable(self, enabled: bool) -> None:
        self.active = enabled
        if self._view:
            self._view.set_active(enabled)
        if not enabled and self.tasks:
            self.tasks._detach()
        if enabled:
            self.changed()

    def _restore(self, data: dict | None) -> None:
        self._enable(False)
        self._pending = data
        if self._view is None:
            import tkinter as tk
            _window.prepare()
            self._root = w = tk.Tk()
            w.withdraw()
            w.protocol('WM_DELETE_WINDOW', self.quit)
            self._view = self._factory(w, self)
            self._view.set_active(False)
            w.update_idletasks()
        if data is not None:
            if self._view.restore(data['state']) is False:
                raise ValueError('State rejected')

    def _show(self) -> None:
        _window.show(self._root, self._pending and self._pending['bounds'])

    def _handle(self, method: str, params: Any) -> Any:
        w = self._root
        if method == 'hello':
            if params.get('protocol') != PROTOCOL:
                raise ValueError('Protocol mismatch')
            return dict(protocol=PROTOCOL, version=self.version, pid=os.getpid())
        if method == 'restore':
            self._restore(params)
        elif method == 'show':
            self._show()
        elif method == 'hide':
            self._enable(False)
            w.withdraw()
        elif method == 'engage':
            self._enable(True)
        elif method == 'health':
            return bool(self.active and w.winfo_viewable() and self._view.health_check())
        elif method in ('freeze', 'snapshot'):
            seal = method == 'freeze' or bool(params and params.get('afterFocus'))
            if method != 'freeze' and (self._view.is_busy() or _window.composing(w) or
                    not seal and (time.monotonic() - self._last < self._idle or
                                  w.state() != 'normal' or w.focus_displayof() is None)):
                return {'busy': True}
            snapshot = dict(state=self._view.capture(), bounds=_window.bounds(w))
            if seal:
                self._enable(False)
            return snapshot
        elif method == 'job':
            return self._view.on_job(params)
        else:
            raise ValueError('Unknown desktop method')
        return True

    def _dispatch(self, msg: dict) -> None:
        if msg['method'] == 'task.reply':
            if self.tasks:
                self.tasks._finish(msg)
            return
        ticket = msg['id']

        def finish(value: Future) -> None:
            try:
                _send(id=ticket, result=value.result())
            except Exception as error:
                _send(id=ticket, error=str(error)[:300])

        try:
            result = self._handle(msg['method'], msg.get('params'))
            if msg['method'] == 'show' and msg['params'].get('verifyFocus'):
                self._root.after(45, lambda: _send(id=ticket, result=self._root.focus_displayof() is not None))
            elif isinstance(result, Future):
                result.add_done_callback(lambda f: self._inbox.put_nowait((finish, f)))
            else:
                _send(id=ticket, result=result)
        except Exception as error:
            _send(id=ticket, error=str(error)[:300] or 'Host error')

    def _read(self) -> None:
        try:
            while (frame := _line()) is not None:
                self._inbox.put(frame)
        finally:
            self._inbox.put(None)

    def _tick(self) -> None:
        for _ in range(16):
            try:
                item = self._inbox.get_nowait()
            except queue.Empty:
                break
            if item is None:
                self._enable(False)
                self._root.destroy()
                return
            if isinstance(item, tuple):
                item[0](item[1])
            else:
                self._dispatch(item)
        self._root.after(8, self._tick)

    def _run(self) -> None:
        while self._root is None:
            frame = _line()
            if frame is None:
                return
            self._dispatch(frame)
        threading.Thread(target=self._read, daemon=True).start()
        self._root.after_idle(self._tick)
        self._root.mainloop()


def run(factory: Callable[[tk.Tk, Host], View]) -> None:
    """Entry point. The application must let the adapter create the Tk root."""
    meta = json.loads(os.environ.pop('QS_NATIVE_BOOT'))
    Host(factory, meta)._run()
