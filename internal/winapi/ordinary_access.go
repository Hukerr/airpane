//go:build windows

package winapi

import (
	"errors"
	"fmt"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// TOKEN_STATISTICS, as defined in winnt.h. The limited and elevated halves
// of a split logon need not have the same AuthenticationId. Compare the
// desktop only to the *limited* half, never to the administrator token.
type tokenStats struct {
	id, logon                              windows.LUID
	expires                                int64
	kind, level                            uint32
	dynamic, available, groups, privileges uint32
	modified                               windows.LUID
}

type ordinaryIdentity struct {
	user    string
	logon   windows.LUID
	session uint32
}

func tokenValue(t windows.Token, class uint32) (uint32, error) {
	var value, n uint32
	if err := windows.GetTokenInformation(t, class, (*byte)(unsafe.Pointer(&value)), 4, &n); err != nil {
		return 0, err
	}
	if n != 4 {
		return 0, windows.ERROR_INVALID_DATA
	}
	return value, nil
}

// Accept only the signed-in account's non-elevated, medium-integrity
// desktop. A different logon of the same account is not interchangeable.
func limitedIdentity(t windows.Token) (ordinaryIdentity, error) {
	const limited = 3 // TokenElevationTypeLimited
	user, err := t.GetTokenUser()
	if err != nil {
		return ordinaryIdentity{}, err
	}
	self, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || !self.User.Sid.Equals(user.User.Sid) || tokenIntegrity(t) != 0x2000 {
		return ordinaryIdentity{}, windows.ERROR_ACCESS_DENIED
	}
	session, err := tokenValue(windows.GetCurrentProcessToken(), windows.TokenSessionId)
	if err != nil || session == 0 {
		return ordinaryIdentity{}, windows.ERROR_NO_SUCH_LOGON_SESSION
	}
	for _, check := range [...]struct{ class, want uint32 }{
		{windows.TokenSessionId, session}, {windows.TokenElevationType, limited},
		{windows.TokenElevation, 0}, {windows.TokenUIAccess, 0},
	} {
		if v, err := tokenValue(t, check.class); err != nil || v != check.want {
			return ordinaryIdentity{}, windows.ERROR_ACCESS_DENIED
		}
	}
	var stats tokenStats
	var n uint32
	if err := windows.GetTokenInformation(t, windows.TokenStatistics, (*byte)(unsafe.Pointer(&stats)), uint32(unsafe.Sizeof(stats)), &n); err != nil {
		return ordinaryIdentity{}, err
	}
	if n != uint32(unsafe.Sizeof(stats)) || stats.logon == (windows.LUID{}) {
		return ordinaryIdentity{}, windows.ERROR_INVALID_DATA
	}
	return ordinaryIdentity{user.User.Sid.String(), stats.logon, session}, nil
}

type ordinaryAccess struct {
	process, thread windows.Token
}

// Merely querying the linked token does not prove Windows will let us
// use it for either operation. Require both, without running any program.
func duplicateOrdinary(source windows.Token) (ordinaryAccess, error) {
	var a ordinaryAccess
	const rights = windows.TOKEN_QUERY | windows.TOKEN_DUPLICATE | windows.TOKEN_ASSIGN_PRIMARY
	if err := windows.DuplicateTokenEx(source, rights, nil, windows.SecurityImpersonation, windows.TokenPrimary, &a.process); err != nil {
		return ordinaryAccess{}, err
	}
	if err := windows.DuplicateTokenEx(a.process, windows.TOKEN_IMPERSONATE|windows.TOKEN_QUERY, nil, windows.SecurityImpersonation, windows.TokenImpersonation, &a.thread); err != nil {
		a.process.Close()
		return ordinaryAccess{}, err
	}
	return a, nil
}

var errDesktopStarting = errors.New("正在等待 Windows 桌面就绪")

// The only alternative to the limited UAC handle is the ordinary desktop
// for exactly that user, Windows session and logon. No caller supplies a PID.
func desktopAccess(want ordinaryIdentity) (ordinaryAccess, error) {
	w := windows.GetShellWindow()
	var pid uint32
	if w == 0 {
		return ordinaryAccess{}, errDesktopStarting
	}
	if _, err := windows.GetWindowThreadProcessId(w, &pid); err != nil || pid == 0 {
		return ordinaryAccess{}, errDesktopStarting
	}
	shell, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ordinaryAccess{}, err
	}
	defer windows.CloseHandle(shell)
	var t windows.Token
	if err := windows.OpenProcessToken(shell, windows.TOKEN_QUERY|windows.TOKEN_DUPLICATE, &t); err != nil {
		return ordinaryAccess{}, err
	}
	defer t.Close()
	got, err := limitedIdentity(t)
	if err != nil || got != want || windows.GetShellWindow() != w {
		return ordinaryAccess{}, windows.ERROR_NO_SUCH_LOGON_SESSION
	}
	return duplicateOrdinary(t)
}

func resolveOrdinary(linked windows.Token, identify func(windows.Token) (ordinaryIdentity, error),
	duplicate func(windows.Token) (ordinaryAccess, error), desktop func(ordinaryIdentity) (ordinaryAccess, error)) (ordinaryAccess, error) {
	id, err := identify(linked)
	if err != nil {
		return ordinaryAccess{}, err
	}
	a, err := duplicate(linked)
	if err == nil {
		return a, nil
	}
	// A linked handle can allow identification but not impersonation.
	// Never retry a file operation or an already-started child.
	return desktop(id)
}

// An elevated tray belongs to one interactive logon for its entire lifetime.
// Reuse only the two verified ordinary handles. Do not cache startup failures
// (the desktop might not yet exist at logon). No worker, timer or listener.
var ordinaryCache struct {
	sync.Mutex
	access ordinaryAccess
}

func getOrdinaryAccess() (ordinaryAccess, error) {
	level := ownIntegrity()
	switch {
	case level == 0:
		return ordinaryAccess{}, ErrOrdinaryAccess
	case level < 0x3000 || unsplitAccount():
		return ordinaryAccess{}, nil
	}
	ordinaryCache.Lock()
	defer ordinaryCache.Unlock()
	if ordinaryCache.access.process != 0 {
		return ordinaryCache.access, nil
	}
	linked, err := windows.GetCurrentProcessToken().GetLinkedToken()
	if err != nil {
		return ordinaryAccess{}, fmt.Errorf("%w（%w）", ErrOrdinaryAccess, err)
	}
	defer linked.Close()
	a, err := resolveOrdinary(linked, limitedIdentity, duplicateOrdinary, desktopAccess)
	if err != nil {
		return ordinaryAccess{}, fmt.Errorf("%w（%w）", ErrOrdinaryAccess, err)
	}
	ordinaryCache.access = a
	return a, nil
}
