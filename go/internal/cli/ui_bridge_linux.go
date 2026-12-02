//go:build linux

package cli

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	linMu          sync.Mutex
	linLockedWinID string
	linLockedTitle string
	linLockedX     int
	linLockedY     int
	linHasLockedPt bool
	linF8WasDown   bool
	linLastPoll    time.Time
)

func isWaylandSession() bool {
	return strings.TrimSpace(os.Getenv("WAYLAND_DISPLAY")) != ""
}

func getClipboardSeq() uint32 {
	// ui_bridge falls back to SHA-256 content hashing when seq == 0
	return 0
}

func getClipboardText() (string, error) {
	if isWaylandSession() {
		if _, err := exec.LookPath("wl-paste"); err == nil {
			out, err := exec.Command("wl-paste", "-n").Output()
			return string(out), err
		}
	}
	if _, err := exec.LookPath("xclip"); err == nil {
		out, err := exec.Command("xclip", "-o", "-selection", "clipboard").Output()
		return string(out), err
	}
	if _, err := exec.LookPath("xsel"); err == nil {
		out, err := exec.Command("xsel", "-ob").Output()
		return string(out), err
	}
	return "", fmt.Errorf("no clipboard utility found (install wl-clipboard or xclip/xsel)")
}

func setClipboardText(text string) error {
	var cmd *exec.Cmd
	if isWaylandSession() {
		if _, err := exec.LookPath("wl-copy"); err == nil {
			cmd = exec.Command("wl-copy")
		}
	}
	if cmd == nil {
		if _, err := exec.LookPath("xclip"); err == nil {
			cmd = exec.Command("xclip", "-i", "-selection", "clipboard")
		} else if _, err := exec.LookPath("xsel"); err == nil {
			cmd = exec.Command("xsel", "-ib")
		}
	}
	if cmd == nil {
		return fmt.Errorf("no clipboard utility found (install wl-clipboard or xclip/xsel)")
	}
	cmd.Stdin = strings.NewReader(text)
	return cmd.Run()
}

func isLinuxF8Pressed() bool {
	if isWaylandSession() {
		return false
	}
	// Query X11 keymap via python3 + libX11.so.6 (zero build dependencies)
	pyBin := "python3"
	if _, err := exec.LookPath(pyBin); err != nil {
		return false
	}
	script := `
import ctypes, sys
try:
    x11 = ctypes.cdll.LoadLibrary("libX11.so.6")
    x11.XOpenDisplay.restype = ctypes.c_void_p
    dpy = x11.XOpenDisplay(None)
    if not dpy:
        sys.exit(1)
    kc = x11.XKeysymToKeycode(ctypes.c_void_p(dpy), 0xFFC5) # XK_F8
    keys = (ctypes.c_char * 32)()
    x11.XQueryKeymap(ctypes.c_void_p(dpy), keys)
    x11.XCloseDisplay(ctypes.c_void_p(dpy))
    pressed = (ord(keys[kc >> 3]) & (1 << (kc & 7))) != 0
    sys.stdout.write("1" if pressed else "0")
except Exception:
    sys.stdout.write("0")
`
	var outB bytes.Buffer
	cmd := exec.Command(pyBin, "-c", script)
	cmd.Stdout = &outB
	if err := cmd.Run(); err != nil {
		return false
	}
	return strings.TrimSpace(outB.String()) == "1"
}

func pollF8WindowLock() (bool, string) {
	linMu.Lock()
	if time.Since(linLastPoll) < 160*time.Millisecond {
		linMu.Unlock()
		return false, ""
	}
	linLastPoll = time.Now()
	linMu.Unlock()

	isDown := isLinuxF8Pressed()
	linMu.Lock()
	defer linMu.Unlock()
	triggered := isDown && !linF8WasDown
	linF8WasDown = isDown
	if !triggered {
		return false, ""
	}

	if _, err := exec.LookPath("xdotool"); err != nil {
		return false, ""
	}
	winOut, err := exec.Command("xdotool", "getactivewindow").Output()
	if err != nil {
		return false, ""
	}
	winID := strings.TrimSpace(string(winOut))
	if winID == "" {
		return false, ""
	}
	title := "Window(" + winID + ")"
	if nameOut, err := exec.Command("xdotool", "getwindowname", winID).Output(); err == nil {
		if t := strings.TrimSpace(string(nameOut)); t != "" {
			title = t
		}
	}

	linLockedWinID = winID
	linLockedTitle = title
	linHasLockedPt = false
	if locOut, err := exec.Command("xdotool", "getmouselocation", "--shell").Output(); err == nil {
		for _, line := range strings.Split(string(locOut), "\n") {
			if strings.HasPrefix(line, "X=") {
				linLockedX, _ = strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line, "X=")))
				linHasLockedPt = true
			} else if strings.HasPrefix(line, "Y=") {
				linLockedY, _ = strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line, "Y=")))
			}
		}
	}
	return true, fmt.Sprintf("%s @(%d,%d)", linLockedTitle, linLockedX, linLockedY)
}

func sendPasteAndSubmit() {
	if isWaylandSession() {
		if _, err := exec.LookPath("wtype"); err == nil {
			_ = exec.Command("wtype", "-M", "ctrl", "-k", "v", "-m", "ctrl", "-k", "Return").Run()
			return
		}
		if _, err := exec.LookPath("ydotool"); err == nil {
			// keycodes: 29=LCtrl, 47=V, 28=Enter
			_ = exec.Command("ydotool", "key", "29:1", "47:1", "47:0", "29:0", "28:1", "28:0").Run()
			return
		}
		fmt.Fprintln(os.Stderr, "[Bridge] WARN: install wtype or ydotool for auto-paste on Wayland.")
		return
	}

	if _, err := exec.LookPath("xdotool"); err != nil {
		fmt.Fprintln(os.Stderr, "[Bridge] WARN: install xdotool for auto-paste on X11.")
		return
	}

	linMu.Lock()
	winID := linLockedWinID
	x, y := linLockedX, linLockedY
	hasPt := linHasLockedPt
	linMu.Unlock()

	if winID != "" {
		_ = exec.Command("xdotool", "windowactivate", "--sync", winID).Run()
		time.Sleep(120 * time.Millisecond)
		if hasPt {
			_ = exec.Command("xdotool", "mousemove", "--sync", strconv.Itoa(x), strconv.Itoa(y), "click", "1").Run()
			time.Sleep(90 * time.Millisecond)
		}
	}
	_ = exec.Command("xdotool", "key", "--clearmodifiers", "ctrl+v").Run()
	time.Sleep(180 * time.Millisecond)
	_ = exec.Command("xdotool", "key", "--clearmodifiers", "Return").Run()
}
