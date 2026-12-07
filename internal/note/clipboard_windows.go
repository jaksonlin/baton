//go:build windows

package note

import (
	"fmt"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	cfUnicodeText = 13
	gmemMoveable  = 0x0002
)

var (
	modUser32            = windows.NewLazySystemDLL("user32.dll")
	modKernel32          = windows.NewLazySystemDLL("kernel32.dll")
	procOpenClipboard    = modUser32.NewProc("OpenClipboard")
	procCloseClipboard   = modUser32.NewProc("CloseClipboard")
	procEmptyClipboard   = modUser32.NewProc("EmptyClipboard")
	procSetClipboardData = modUser32.NewProc("SetClipboardData")
	procGlobalAlloc      = modKernel32.NewProc("GlobalAlloc")
	procGlobalFree       = modKernel32.NewProc("GlobalFree")
	procGlobalLock       = modKernel32.NewProc("GlobalLock")
	procGlobalUnlock     = modKernel32.NewProc("GlobalUnlock")
	procRtlMoveMemory    = modKernel32.NewProc("RtlMoveMemory")
)

// WriteClipboard writes UTF-8 text into the Windows Unicode clipboard (CF_UNICODETEXT) without spawning shells.
func WriteClipboard(text string) error {
	norm := strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\n", "\r\n")
	utf16, err := windows.UTF16FromString(norm)
	if err != nil {
		return fmt.Errorf("encode utf16 clipboard text: %w", err)
	}
	byteLen := uintptr(len(utf16) * 2)

	hMem, _, allocErr := procGlobalAlloc.Call(gmemMoveable, byteLen)
	if hMem == 0 {
		return fmt.Errorf("GlobalAlloc failed: %w", allocErr)
	}
	freed := false
	freeOnce := func() {
		if !freed && hMem != 0 {
			_, _, _ = procGlobalFree.Call(hMem)
			freed = true
		}
	}

	ptr, _, lockErr := procGlobalLock.Call(hMem)
	if ptr == 0 {
		freeOnce()
		return fmt.Errorf("GlobalLock failed: %w", lockErr)
	}
	_, _, _ = procRtlMoveMemory.Call(ptr, uintptr(unsafe.Pointer(&utf16[0])), byteLen)
	_, _, _ = procGlobalUnlock.Call(hMem)

	var opened uintptr
	var openErr error
	for attempt := 0; attempt < 5; attempt++ {
		opened, _, openErr = procOpenClipboard.Call(0)
		if opened != 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if opened == 0 {
		freeOnce()
		return fmt.Errorf("OpenClipboard failed: %w", openErr)
	}
	defer func() { _, _, _ = procCloseClipboard.Call() }()

	if emptied, _, empErr := procEmptyClipboard.Call(); emptied == 0 {
		freeOnce()
		return fmt.Errorf("EmptyClipboard failed: %w", empErr)
	}
	if res, _, setErr := procSetClipboardData.Call(cfUnicodeText, hMem); res == 0 {
		freeOnce()
		return fmt.Errorf("SetClipboardData failed: %w", setErr)
	}
	// Once SetClipboardData succeeds, Windows owns hMem; do NOT free it.
	freed = true
	return nil
}
