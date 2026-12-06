//go:build windows

package main

import (
	"fmt"
	"strings"
	"unsafe"

	"baton/internal/web"
	"golang.org/x/sys/windows"
)

func (t *winTray) showBalloonFromState() {
	t.mu.Lock()
	tip := t.tipText
	title := t.balloonTitle
	body := t.balloonBody
	t.mu.Unlock()

	if title == "" {
		return
	}
	nid := notifyIconDataW{
		cbSize:           uint32(unsafe.Sizeof(notifyIconDataW{})),
		hWnd:             t.hwnd,
		uID:              1,
		uFlags:           nifMessage | nifIcon | nifTip | nifInfo,
		uCallbackMessage: wmTrayCallback,
		hIcon:            t.hIcon,
		dwInfoFlags:      niifInfo,
	}
	copyUTF16(nid.szTip[:], tip)
	copyUTF16(nid.szInfoTitle[:], title)
	copyUTF16(nid.szInfo[:], body)
	_, _, _ = procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&nid)))
}

func (t *winTray) promptAndApplyUpdate() {
	if !t.updateOpen.CompareAndSwap(false, true) {
		return
	}
	defer t.updateOpen.Store(false)

	st := t.daemon.Status()
	var res web.UpdateCheckResult
	if st.UpdateAvailable && strings.TrimSpace(st.LatestVersion) != "" {
		res = web.UpdateCheckResult{
			Available:      true,
			CurrentVersion: st.Version,
			LatestVersion:  st.LatestVersion,
			Notes:          st.UpdateNotes,
		}
	} else {
		checked, err := t.daemon.CheckUpdate(t.ctx)
		if err != nil {
			showErrorDialog("Baton 检查更新失败", err.Error())
			return
		}
		res = checked
	}
	if !res.Available {
		return
	}
	t.confirmAndApplyUpdate(res)
}

func (t *winTray) checkUpdateAndDialog() {
	if !t.updateOpen.CompareAndSwap(false, true) {
		return
	}
	defer t.updateOpen.Store(false)

	res, err := t.daemon.CheckUpdate(t.ctx)
	if err != nil {
		showErrorDialog("Baton 检查更新失败", err.Error())
		return
	}
	if !res.Available {
		cur := strings.TrimSpace(res.CurrentVersion)
		if cur == "" {
			cur = "dev"
		}
		showInfoDialog("Baton — 客户端更新", fmt.Sprintf("当前已是最新版本 (%s)。", cur))
		return
	}
	t.confirmAndApplyUpdate(res)
}

func (t *winTray) confirmAndApplyUpdate(res web.UpdateCheckResult) {
	cur := strings.TrimSpace(res.CurrentVersion)
	if cur == "" {
		cur = "dev"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "检测到 Baton 服务端发布了新版本！\n\n当前版本：%s\n最新版本：%s\n", cur, res.LatestVersion)
	if notes := strings.TrimSpace(res.Notes); notes != "" {
		fmt.Fprintf(&b, "\n更新说明：\n%s\n", notes)
	}
	b.WriteString("\n是否立即通过加密通道下载、校验并重启客户端？")

	tPtr, _ := windows.UTF16PtrFromString("Baton — 发现新版本")
	mPtr, _ := windows.UTF16PtrFromString(b.String())
	choice, _ := windows.MessageBox(0, mPtr, tPtr, mbYesNo|mbIconInformation)
	if choice != idYes {
		return
	}

	applyRes, err := t.daemon.ApplyUpdate(t.ctx)
	if err != nil {
		showErrorDialog("Baton 更新失败", err.Error())
		return
	}
	if !applyRes.Restarting {
		showInfoDialog("Baton 更新成功", fmt.Sprintf("已更新到 %s，请重新启动 Baton 生效。", applyRes.Version))
	}
}

func showInfoDialog(title, msg string) {
	tPtr, _ := windows.UTF16PtrFromString(title)
	mPtr, _ := windows.UTF16PtrFromString(msg)
	_, _ = windows.MessageBox(0, mPtr, tPtr, windows.MB_OK|mbIconInformation)
}

func copyUTF16(dst []uint16, s string) {
	if len(dst) == 0 || s == "" {
		return
	}
	u, err := windows.UTF16FromString(s)
	if err != nil {
		return
	}
	limit := len(dst) - 1
	if len(u) < limit {
		limit = len(u)
	}
	copy(dst, u[:limit])
}
