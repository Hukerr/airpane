"""Cross-framework outer frames. Windows uses physical pixels, Tk elsewhere uses logical units."""
import sys

if sys.platform == 'win32':
    import ctypes as c
    from ctypes import wintypes as w

    user = c.WinDLL('user32', use_last_error=True)
    user.GetAncestor.argtypes = [w.HWND, w.UINT]
    user.GetAncestor.restype = w.HWND
    user.GetWindowRect.argtypes = [w.HWND, c.POINTER(w.RECT)]
    user.GetDpiForWindow.argtypes = [w.HWND]
    user.SetWindowPos.argtypes = [w.HWND, w.HWND, c.c_int, c.c_int, c.c_int, c.c_int, w.UINT]
    imm = c.WinDLL('imm32')
    imm.ImmGetContext.argtypes = [w.HWND]
    imm.ImmGetContext.restype = w.HANDLE
    imm.ImmGetCompositionStringW.argtypes = [w.HANDLE, w.DWORD, c.c_void_p, w.DWORD]
    imm.ImmReleaseContext.argtypes = [w.HWND, w.HANDLE]


def prepare():
    if sys.platform == 'win32':
        user.SetProcessDpiAwarenessContext(c.c_void_p(-4))


def composing(root):
    if sys.platform != 'win32':
        return False
    widget = root.focus_displayof()
    if not widget:
        return False
    hwnd = widget.winfo_id()
    ctx = imm.ImmGetContext(hwnd)
    if not ctx:
        return False
    try:
        return imm.ImmGetCompositionStringW(ctx, 8, None, 0) > 0
    finally:
        imm.ImmReleaseContext(hwnd, ctx)


def bounds(root):
    if sys.platform == 'win32':
        hwnd = user.GetAncestor(root.winfo_id(), 2)
        rect = w.RECT()
        if not user.GetWindowRect(hwnd, c.byref(rect)):
            raise c.WinError(c.get_last_error())
        x, y, width, height = rect.left, rect.top, rect.right - rect.left, rect.bottom - rect.top
        scale = user.GetDpiForWindow(hwnd) / 96 or 1
    else:
        x, y, width, height = root.winfo_x(), root.winfo_y(), root.winfo_width(), root.winfo_height()
        scale = 1
    return dict(frame=[x, y, width, height, scale], x=round(x / scale), y=round(y / scale),
                width=round(width / scale), height=round(height / scale))


def show(root, saved):
    root.update_idletasks()
    if sys.platform == 'win32':
        if root.state() == 'withdrawn':
            root.iconify()
        root.deiconify()
        if saved:
            x, y, width, height, scale = saved['frame']
            if not all(isinstance(i, int) and abs(i) < 1000000 for i in [x, y, width, height]) or min(width, height) < 1:
                raise ValueError('Invalid window frame')
            if not user.SetWindowPos(user.GetAncestor(root.winfo_id(), 2), None, x, y, width, height, 0x14):
                raise c.WinError(c.get_last_error())
    else:
        if saved:
            root.geometry('{width}x{height}{x:+}{y:+}'.format(**saved))
        root.deiconify()
    root.lift()
    root.focus_force()
