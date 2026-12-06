//go:build windows

package main

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"unsafe"

	"baton/internal/config"
	"baton/internal/daemon"
	"baton/internal/web"
	"golang.org/x/sys/windows"
)

const (
	wmApp            = 0x8000
	wmTrayCallback   = wmApp + 1
	wmUpdateTooltip  = wmApp + 2
	wmQuit           = 0x0012
	wmCommand        = 0x0111
	wmLButtonDblClk  = 0x0203
	wmRButtonUp      = 0x0205
	nifMessage       = 0x00000001
	nifIcon          = 0x00000002
	nifTip           = 0x00000004
	nimAdd           = 0x00000000
	nimModify        = 0x00000001
	nimDelete        = 0x00000002
	mfString         = 0x00000000
	mfSeparator      = 0x00000800
	mfGrayed         = 0x00000001
	tpmRightAlign    = 0x0008
	tpmBottomAlign   = 0x0020
	tpmLeftButton    = 0x0000
	idiApplication   = 32512
	cmdOpenUI        = 1001
	cmdSyncNow       = 1002
	cmdExit          = 1003
	cmdDetectTools   = 1004
)

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	shell32  = windows.NewLazySystemDLL("shell32.dll")
	gdi32    = windows.NewLazySystemDLL("gdi32.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")

	procGetModuleHandleW      = kernel32.NewProc("GetModuleHandleW")
	procRegisterClassExW      = user32.NewProc("RegisterClassExW")
	procCreateWindowExW       = user32.NewProc("CreateWindowExW")
	procDestroyWindow         = user32.NewProc("DestroyWindow")
	procDefWindowProcW        = user32.NewProc("DefWindowProcW")
	procGetMessageW           = user32.NewProc("GetMessageW")
	procTranslateMessage      = user32.NewProc("TranslateMessage")
	procDispatchMessageW      = user32.NewProc("DispatchMessageW")
	procPostMessageW          = user32.NewProc("PostMessageW")
	procPostQuitMessage       = user32.NewProc("PostQuitMessage")
	procLoadIconW             = user32.NewProc("LoadIconW")
	procCreateIconIndirect    = user32.NewProc("CreateIconIndirect")
	procDestroyIcon           = user32.NewProc("DestroyIcon")
	procCreatePopupMenu       = user32.NewProc("CreatePopupMenu")
	procDestroyMenu           = user32.NewProc("DestroyMenu")
	procAppendMenuW           = user32.NewProc("AppendMenuW")
	procTrackPopupMenu        = user32.NewProc("TrackPopupMenu")
	procGetCursorPos          = user32.NewProc("GetCursorPos")
	procSetForegroundWindow   = user32.NewProc("SetForegroundWindow")
	procRegisterWindowMessage = user32.NewProc("RegisterWindowMessageW")
	procShellNotifyIconW      = shell32.NewProc("Shell_NotifyIconW")
	procCreateBitmap          = gdi32.NewProc("CreateBitmap")
	procDeleteObject          = gdi32.NewProc("DeleteObject")
)

type wndClassExW struct {
	cbSize        uint32
	style         uint32
	lpfnWndProc   uintptr
	cbClsExtra    int32
	cbWndExtra    int32
	hInstance     windows.Handle
	hIcon         windows.Handle
	hCursor       windows.Handle
	hbrBackground windows.Handle
	lpszMenuName  *uint16
	lpszClassName *uint16
	hIconSm       windows.Handle
}

type point struct {
	x int32
	y int32
}

type winMsg struct {
	hwnd    windows.Handle
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      point
}

type notifyIconDataW struct {
	cbSize           uint32
	hWnd             windows.Handle
	uID              uint32
	uFlags           uint32
	uCallbackMessage uint32
	hIcon            windows.Handle
	szTip            [128]uint16
	dwState          uint32
	dwStateMask      uint32
	szInfo           [256]uint16
	uVersion         uint32
	szInfoTitle      [64]uint16
	dwInfoFlags      uint32
	guidItem         windows.GUID
	hBalloonIcon     windows.Handle
}

type iconInfo struct {
	fIcon    uint32
	xHotspot uint32
	yHotspot uint32
	hbmMask  windows.Handle
	hbmColor windows.Handle
}

type winTray struct {
	ctx       context.Context
	cancel    context.CancelFunc
	daemon    *daemon.Daemon
	console   string
	hwnd      windows.Handle
	hIcon     windows.Handle
	taskbarWM uint32

	mu         sync.Mutex
	tipText    string
	detectOpen atomic.Bool
}

var activeTray *winTray

func showErrorDialog(title, msg string) {
	t, _ := windows.UTF16PtrFromString(title)
	m, _ := windows.UTF16PtrFromString(msg)
	_, _ = windows.MessageBox(0, m, t, windows.MB_OK|windows.MB_ICONERROR)
}

func runTray(ctx context.Context, cancel context.CancelFunc, d *daemon.Daemon, cfg config.ClientConfig) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	daemonErrCh := make(chan error, 1)
	go func() {
		daemonErrCh <- d.Run(ctx)
	}()

	hInst, _, _ := procGetModuleHandleW.Call(0)
	className, _ := windows.UTF16PtrFromString("BatonTrayWindowClass")
	winTitle, _ := windows.UTF16PtrFromString("Baton")
	taskbarMsgName, _ := windows.UTF16PtrFromString("TaskbarCreated")
	tbWM, _, _ := procRegisterWindowMessage.Call(uintptr(unsafe.Pointer(taskbarMsgName)))

	hIcon, ownIcon := createBatonIcon()
	if hIcon == 0 {
		r, _, _ := procLoadIconW.Call(0, uintptr(idiApplication))
		hIcon = windows.Handle(r)
	}

	tray := &winTray{
		ctx:       ctx,
		cancel:    cancel,
		daemon:    d,
		console:   "http://" + cfg.ListenAddr,
		hIcon:     hIcon,
		taskbarWM: uint32(tbWM),
		tipText:   "Baton — 就绪",
	}
	activeTray = tray
	defer func() {
		activeTray = nil
		if ownIcon && hIcon != 0 {
			_, _, _ = procDestroyIcon.Call(uintptr(hIcon))
		}
	}()

	wcx := wndClassExW{
		cbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		lpfnWndProc:   windows.NewCallback(trayWndProc),
		hInstance:     windows.Handle(hInst),
		hIcon:         hIcon,
		lpszClassName: className,
	}
	if r, _, err := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wcx))); r == 0 {
		return fmt.Errorf("RegisterClassExW: %w", err)
	}

	hwnd, _, err := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(winTitle)),
		0, 0, 0, 0, 0,
		0, 0, hInst, 0,
	)
	if hwnd == 0 {
		return fmt.Errorf("CreateWindowExW: %w", err)
	}
	tray.hwnd = windows.Handle(hwnd)
	tray.notifyIcon(nimAdd)
	defer tray.notifyIcon(nimDelete)

	d.SetOnStatus(func(st web.SyncStatus) {
		tray.mu.Lock()
		tray.tipText = formatTrayTooltip(st)
		tray.mu.Unlock()
		_, _, _ = procPostMessageW.Call(uintptr(tray.hwnd), wmUpdateTooltip, 0, 0)
	})

	go func() {
		select {
		case <-ctx.Done():
		case <-daemonErrCh:
			cancel()
		}
		_, _, _ = procPostMessageW.Call(uintptr(tray.hwnd), wmQuit, 0, 0)
	}()

	var m winMsg
	for {
		r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}

	cancel()
	_, _, _ = procDestroyWindow.Call(uintptr(tray.hwnd))
	select {
	case dErr := <-daemonErrCh:
		return dErr
	default:
		return nil
	}
}

func trayWndProc(hwnd windows.Handle, msg uint32, wParam, lParam uintptr) uintptr {
	t := activeTray
	if t != nil && t.taskbarWM != 0 && msg == t.taskbarWM {
		t.notifyIcon(nimAdd)
		return 0
	}

	switch msg {
	case wmTrayCallback:
		switch uint32(lParam) {
		case wmLButtonDblClk:
			if t != nil {
				_ = daemon.OpenBrowser(consoleURLForStatus(t.console, t.daemon.Status()))
			}
		case wmRButtonUp:
			if t != nil {
				t.showMenu()
			}
		}
		return 0
	case wmUpdateTooltip:
		if t != nil {
			t.notifyIcon(nimModify)
		}
		return 0
	case wmCommand:
		if t != nil {
			switch uint32(wParam & 0xFFFF) {
			case cmdOpenUI:
				_ = daemon.OpenBrowser(consoleURLForStatus(t.console, t.daemon.Status()))
			case cmdDetectTools:
				go t.detectAndShowDialog()
			case cmdSyncNow:
				go func() { _, _ = t.daemon.TriggerSync(t.ctx) }()
			case cmdExit:
				t.cancel()
				_, _, _ = procPostQuitMessage.Call(0)
			}
		}
		return 0
	}
	r, _, _ := procDefWindowProcW.Call(uintptr(hwnd), uintptr(msg), wParam, lParam)
	return r
}

func (t *winTray) notifyIcon(action uintptr) {
	t.mu.Lock()
	tip := t.tipText
	t.mu.Unlock()

	nid := notifyIconDataW{
		cbSize:           uint32(unsafe.Sizeof(notifyIconDataW{})),
		hWnd:             t.hwnd,
		uID:              1,
		uFlags:           nifMessage | nifIcon | nifTip,
		uCallbackMessage: wmTrayCallback,
		hIcon:            t.hIcon,
	}
	if utf16, err := windows.UTF16FromString(tip); err == nil {
		limit := len(nid.szTip) - 1
		if len(utf16) < limit {
			limit = len(utf16)
		}
		copy(nid.szTip[:], utf16[:limit])
	}
	_, _, _ = procShellNotifyIconW.Call(action, uintptr(unsafe.Pointer(&nid)))
}

func (t *winTray) showMenu() {
	menuHandle, _, _ := procCreatePopupMenu.Call()
	if menuHandle == 0 {
		return
	}
	defer procDestroyMenu.Call(menuHandle)

	st := t.daemon.Status()
	appendMenuItem(menuHandle, mfString|mfGrayed, 0, formatTrayStatus(st))
	appendMenuItem(menuHandle, mfString|mfGrayed, 0, formatTraySourcesLine(st))
	_, _, _ = procAppendMenuW.Call(menuHandle, mfSeparator, 0, 0)
	openLabel := "打开控制台 (127.0.0.1)"
	if st.Status == "unconfigured" {
		openLabel = "打开首次配对向导..."
	}
	appendMenuItem(menuHandle, mfString, cmdOpenUI, openLabel)
	appendMenuItem(menuHandle, mfString, cmdDetectTools, "探测本机 AI 工具...")
	appendMenuItem(menuHandle, mfString, cmdSyncNow, "立即同步")
	_, _, _ = procAppendMenuW.Call(menuHandle, mfSeparator, 0, 0)
	appendMenuItem(menuHandle, mfString, cmdExit, "退出 Baton")

	var pt point
	_, _, _ = procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	_, _, _ = procSetForegroundWindow.Call(uintptr(t.hwnd))
	_, _, _ = procTrackPopupMenu.Call(
		menuHandle,
		tpmRightAlign|tpmBottomAlign|tpmLeftButton,
		uintptr(pt.x), uintptr(pt.y),
		0, uintptr(t.hwnd), 0,
	)
	_, _, _ = procPostMessageW.Call(uintptr(t.hwnd), 0, 0, 0)
}

func appendMenuItem(menu uintptr, flags, id uintptr, label string) {
	p, err := windows.UTF16PtrFromString(label)
	if err != nil {
		return
	}
	_, _, _ = procAppendMenuW.Call(menu, flags, id, uintptr(unsafe.Pointer(p)))
}

func createBatonIcon() (windows.Handle, bool) {
	const size = 16
	var pixels [size * size]uint32
	var mask [size * 2]byte

	// 16x16 BGRA badge (#0284c7 background with white baton diagonal).
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			col := uint32(0xFF0284C7)
			if x == 0 || y == 0 || x == size-1 || y == size-1 {
				col = 0xFF0F172A
			}
			if (x+y >= 13 && x+y <= 16) && x >= 3 && x <= 12 {
				col = 0xFFFFFFFF
			}
			pixels[y*size+x] = col
		}
	}

	colorBmp, _, _ := procCreateBitmap.Call(size, size, 1, 32, uintptr(unsafe.Pointer(&pixels[0])))
	if colorBmp == 0 {
		return 0, false
	}
	defer procDeleteObject.Call(colorBmp)

	maskBmp, _, _ := procCreateBitmap.Call(size, size, 1, 1, uintptr(unsafe.Pointer(&mask[0])))
	if maskBmp == 0 {
		return 0, false
	}
	defer procDeleteObject.Call(maskBmp)

	ii := iconInfo{
		fIcon:    1,
		hbmMask:  windows.Handle(maskBmp),
		hbmColor: windows.Handle(colorBmp),
	}
	hIcon, _, _ := procCreateIconIndirect.Call(uintptr(unsafe.Pointer(&ii)))
	if hIcon == 0 {
		return 0, false
	}
	return windows.Handle(hIcon), true
}
