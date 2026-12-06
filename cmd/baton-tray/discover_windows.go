//go:build windows

package main

import (
	"baton/internal/daemon"
	"golang.org/x/sys/windows"
)

const (
	mbYesNo           = 0x00000004
	mbIconInformation = 0x00000040
	idYes             = 6
)

func (t *winTray) detectAndShowDialog() {
	if !t.detectOpen.CompareAndSwap(false, true) {
		return
	}
	defer t.detectOpen.Store(false)

	rep := t.daemon.DiscoverSources()
	title, _ := windows.UTF16PtrFromString("Baton — 本机 AI 工具自动探测")
	msg, _ := windows.UTF16PtrFromString(formatDiscoveryDialog(rep))
	res, _ := windows.MessageBox(0, msg, title, mbYesNo|mbIconInformation)
	if res == idYes {
		_ = daemon.OpenBrowser(t.console + "/#devices")
	}
}
