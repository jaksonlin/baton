//go:build windows

package main

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	gdi32            = windows.NewLazySystemDLL("gdi32.dll")
	procCreateBitmap = gdi32.NewProc("CreateBitmap")
	procDeleteObject = gdi32.NewProc("DeleteObject")
)

type iconInfo struct {
	fIcon    uint32
	xHotspot uint32
	yHotspot uint32
	hbmMask  windows.Handle
	hbmColor windows.Handle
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
