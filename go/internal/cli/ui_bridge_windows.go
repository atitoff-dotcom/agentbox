//go:build windows

package cli

import (
	"fmt"
	"os"
	"runtime"
	"syscall"
	"time"
	"unsafe"
)

var (
	user32Proc                     = syscall.NewLazyDLL("user32.dll")
	procSetProcessDPIAware         = user32Proc.NewProc("SetProcessDPIAware")
	kernel32Proc                   = syscall.NewLazyDLL("kernel32.dll")
	procGetClipboardSequenceNumber = user32Proc.NewProc("GetClipboardSequenceNumber")
	procOpenClipboard              = user32Proc.NewProc("OpenClipboard")
	procCloseClipboard             = user32Proc.NewProc("CloseClipboard")
	procEmptyClipboard             = user32Proc.NewProc("EmptyClipboard")
	procGetClipboardData           = user32Proc.NewProc("GetClipboardData")
	procSetClipboardData           = user32Proc.NewProc("SetClipboardData")
	procSendInput                  = user32Proc.NewProc("SendInput")
	procMapVirtualKeyW             = user32Proc.NewProc("MapVirtualKeyW")
	procGetAsyncKeyState           = user32Proc.NewProc("GetAsyncKeyState")
	procGetForegroundWindow        = user32Proc.NewProc("GetForegroundWindow")
	procGetWindowTextW             = user32Proc.NewProc("GetWindowTextW")
	procIsWindow                   = user32Proc.NewProc("IsWindow")
	procIsIconic                   = user32Proc.NewProc("IsIconic")
	procShowWindow                 = user32Proc.NewProc("ShowWindow")
	procSetForegroundWindow        = user32Proc.NewProc("SetForegroundWindow")
	procBringWindowToTop           = user32Proc.NewProc("BringWindowToTop")
	procGetWindowThreadProcessId   = user32Proc.NewProc("GetWindowThreadProcessId")
	procAttachThreadInput          = user32Proc.NewProc("AttachThreadInput")
	procGetCursorPos               = user32Proc.NewProc("GetCursorPos")
	procSetCursorPos               = user32Proc.NewProc("SetCursorPos")
	procMouseEvent                 = user32Proc.NewProc("mouse_event")
	procGetCurrentThreadId         = kernel32Proc.NewProc("GetCurrentThreadId")
	procGlobalAlloc                = kernel32Proc.NewProc("GlobalAlloc")
	procGlobalLock                 = kernel32Proc.NewProc("GlobalLock")
	procGlobalUnlock               = kernel32Proc.NewProc("GlobalUnlock")
)

const (
	cfUnicodeText  = 13
	gmemMoveable   = 0x0002
	inputKeyboard  = 1
	keyeventfKeyUp = 0x0002
	vkControl      = 0x11
	vkMenu         = 0x12
	vkV            = 0x56
	vkReturn       = 0x0D
	vkF8           = 0x77
	swRestore      = 9
	mouseLeftDown  = 0x0002
	mouseLeftUp    = 0x0004
)

type pointWin struct {
	x int32
	y int32
}

type keybdInput struct {
	wVk         uint16
	wScan       uint16
	dwFlags     uint32
	time        uint32
	dwExtraInfo uintptr
}

type inputEvent struct {
	itype uint32
	_     uint32
	ki    keybdInput
	_     [8]byte
}

var (
	lockedHWND   uintptr
	lockedTitle  string
	lockedPt     pointWin
	hasLockedPt  bool
	f8WasDown    bool
)

func getWindowTitle(hwnd uintptr) string {
	if hwnd == 0 {
		return ""
	}
	var buf [256]uint16
	n, _, _ := procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf)), uintptr(len(buf)))
	if n == 0 {
		return fmt.Sprintf("HWND(0x%X)", hwnd)
	}
	return syscall.UTF16ToString(buf[:n])
}

func pollF8WindowLock() (bool, string) {
	state, _, _ := procGetAsyncKeyState.Call(vkF8)
	isDown := (state & 0x8000) != 0
	triggered := isDown && !f8WasDown
	f8WasDown = isDown
	if !triggered {
		return false, ""
	}
	hwnd, _, _ := procGetForegroundWindow.Call()
	if hwnd == 0 {
		return false, ""
	}
	lockedHWND = hwnd
	lockedTitle = getWindowTitle(hwnd)
	var pt pointWin
	if ok, _, _ := procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt))); ok != 0 {
		lockedPt = pt
		hasLockedPt = true
	}
	return true, fmt.Sprintf("%s @(%d,%d)", lockedTitle, lockedPt.x, lockedPt.y)
}

func focusLockedWindow() {
	if lockedHWND == 0 {
		return
	}
	valid, _, _ := procIsWindow.Call(lockedHWND)
	if valid == 0 {
		lockedHWND = 0
		lockedTitle = ""
		hasLockedPt = false
		return
	}
	fg, _, _ := procGetForegroundWindow.Call()
	if fg != lockedHWND {
		iconic, _, _ := procIsIconic.Call(lockedHWND)
		if iconic != 0 {
			procShowWindow.Call(lockedHWND, swRestore)
		}
		fgTid, _, _ := procGetWindowThreadProcessId.Call(fg, 0)
		targetTid, _, _ := procGetWindowThreadProcessId.Call(lockedHWND, 0)
		curTid, _, _ := procGetCurrentThreadId.Call()
		if fgTid != 0 && curTid != 0 && fgTid != curTid {
			procAttachThreadInput.Call(curTid, fgTid, 1)
			defer procAttachThreadInput.Call(curTid, fgTid, 0)
		}
		if targetTid != 0 && curTid != 0 && targetTid != curTid && targetTid != fgTid {
			procAttachThreadInput.Call(curTid, targetTid, 1)
			defer procAttachThreadInput.Call(curTid, targetTid, 0)
		}
		altSeq := [2]inputEvent{
			makeKeyEv(vkMenu, 0),
			makeKeyEv(vkMenu, keyeventfKeyUp),
		}
		procSendInput.Call(uintptr(len(altSeq)), uintptr(unsafe.Pointer(&altSeq[0])), unsafe.Sizeof(altSeq[0]))
		procBringWindowToTop.Call(lockedHWND)
		procSetForegroundWindow.Call(lockedHWND)
		time.Sleep(150 * time.Millisecond)
	}
	if hasLockedPt {
		procSetCursorPos.Call(uintptr(lockedPt.x), uintptr(lockedPt.y))
		time.Sleep(25 * time.Millisecond)
		procMouseEvent.Call(mouseLeftDown, 0, 0, 0, 0)
		time.Sleep(25 * time.Millisecond)
		procMouseEvent.Call(mouseLeftUp, 0, 0, 0, 0)
		time.Sleep(90 * time.Millisecond)
	}
}

func getClipboardSeq() uint32 {
	r, _, _ := procGetClipboardSequenceNumber.Call()
	return uint32(r)
}

func getClipboardText() (string, error) {
	var opened uintptr
	for i := 0; i < 5; i++ {
		opened, _, _ = procOpenClipboard.Call(0)
		if opened != 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if opened == 0 {
		return "", syscall.EINVAL
	}
	defer procCloseClipboard.Call()

	h, _, _ := procGetClipboardData.Call(cfUnicodeText)
	if h == 0 {
		return "", nil
	}
	ptr, _, _ := procGlobalLock.Call(h)
	if ptr == 0 {
		return "", syscall.EINVAL
	}
	defer procGlobalUnlock.Call(h)

	u16 := unsafe.Slice((*uint16)(unsafe.Pointer(ptr)), 1<<22)
	n := 0
	for n < len(u16) && u16[n] != 0 {
		n++
	}
	return syscall.UTF16ToString(u16[:n]), nil
}

func setClipboardText(text string) error {
	u16, err := syscall.UTF16FromString(text)
	if err != nil {
		return err
	}
	var opened uintptr
	for i := 0; i < 8; i++ {
		opened, _, _ = procOpenClipboard.Call(0)
		if opened != 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if opened == 0 {
		return syscall.EINVAL
	}
	defer procCloseClipboard.Call()

	procEmptyClipboard.Call()
	hMem, _, _ := procGlobalAlloc.Call(gmemMoveable, uintptr(len(u16)*2))
	if hMem == 0 {
		return syscall.ENOMEM
	}
	ptr, _, _ := procGlobalLock.Call(hMem)
	if ptr == 0 {
		return syscall.EINVAL
	}
	copy(unsafe.Slice((*uint16)(unsafe.Pointer(ptr)), len(u16)), u16)
	procGlobalUnlock.Call(hMem)

	if r, _, _ := procSetClipboardData.Call(cfUnicodeText, hMem); r == 0 {
		return syscall.EINVAL
	}
	return nil
}

func makeKeyEv(vk uint16, flags uint32) inputEvent {
	scan, _, _ := procMapVirtualKeyW.Call(uintptr(vk), 0)
	return inputEvent{
		itype: inputKeyboard,
		ki: keybdInput{
			wVk:     vk,
			wScan:   uint16(scan),
			dwFlags: flags,
		},
	}
}

func init() {
	procSetProcessDPIAware.Call()
}

func sendSingleKey(vk uint16, flags uint32) bool {
	ev := makeKeyEv(vk, flags)
	sent, _, _ := procSendInput.Call(1, uintptr(unsafe.Pointer(&ev)), unsafe.Sizeof(ev))
	return sent == 1
}

func sendPasteAndSubmit() {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	focusLockedWindow()
	time.Sleep(80 * time.Millisecond)
	if !sendSingleKey(vkControl, 0) {
		fmt.Fprintln(os.Stderr, "[Bridge] WARN: SendInput blocked (target window may be Admin).")
		return
	}
	time.Sleep(25 * time.Millisecond)
	sendSingleKey(vkV, 0)
	time.Sleep(25 * time.Millisecond)
	sendSingleKey(vkV, keyeventfKeyUp)
	time.Sleep(25 * time.Millisecond)
	sendSingleKey(vkControl, keyeventfKeyUp)

	time.Sleep(180 * time.Millisecond)
	sendSingleKey(vkReturn, 0)
	time.Sleep(25 * time.Millisecond)
	sendSingleKey(vkReturn, keyeventfKeyUp)
}
