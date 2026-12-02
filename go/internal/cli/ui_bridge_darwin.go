//go:build darwin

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
	macMu          sync.Mutex
	macLockedAppID string
	macLockedTitle string
	macLockedX     int
	macLockedY     int
	macHasLockedPt bool
	macF8WasDown   bool
	macLastPoll    time.Time
)

func runMacJXA(script string) (string, error) {
	cmd := exec.Command("osascript", "-l", "JavaScript", "-e", script)
	var outB bytes.Buffer
	cmd.Stdout = &outB
	if err := cmd.Run(); err != nil {
		return "", err
	}
	return strings.TrimSpace(outB.String()), nil
}

func getClipboardSeq() uint32 {
	out, err := runMacJXA(`ObjC.import('AppKit'); $.NSPasteboard.generalPasteboard.changeCount`)
	if err != nil {
		return 0
	}
	v, err := strconv.ParseUint(strings.TrimSpace(out), 10, 32)
	if err != nil {
		return 0
	}
	return uint32(v)
}

func getClipboardText() (string, error) {
	cmd := exec.Command("pbpaste")
	cmd.Env = append(os.Environ(), "LANG=en_US.UTF-8", "LC_ALL=en_US.UTF-8")
	var outB bytes.Buffer
	cmd.Stdout = &outB
	if err := cmd.Run(); err != nil {
		return "", err
	}
	return outB.String(), nil
}

func setClipboardText(text string) error {
	cmd := exec.Command("pbcopy")
	cmd.Env = append(os.Environ(), "LANG=en_US.UTF-8", "LC_ALL=en_US.UTF-8")
	cmd.Stdin = strings.NewReader(text)
	return cmd.Run()
}

func pollF8WindowLock() (bool, string) {
	macMu.Lock()
	if time.Since(macLastPoll) < 160*time.Millisecond {
		macMu.Unlock()
		return false, ""
	}
	macLastPoll = time.Now()
	macMu.Unlock()

	jxa := `
ObjC.import('CoreGraphics');
ObjC.import('AppKit');
var down = $.CGEventSourceKeyState(1, 100);
if (!down) {
  "0";
} else {
  var app = $.NSWorkspace.sharedWorkspace.frontmostApplication;
  var bid = app ? ObjC.unwrap(app.bundleIdentifier) : "";
  var name = app ? ObjC.unwrap(app.localizedName) : "Window";
  var pt = $.NSEvent.mouseLocation;
  var h = $.CGDisplayPixelsHigh($.CGMainDisplayID());
  var x = Math.round(pt.x);
  var y = Math.round(h - pt.y);
  "1|" + bid + "|" + name + "|" + x + "|" + y;
}
`
	res, err := runMacJXA(jxa)
	if err != nil {
		return false, ""
	}
	isDown := strings.HasPrefix(res, "1|")

	macMu.Lock()
	defer macMu.Unlock()
	triggered := isDown && !macF8WasDown
	macF8WasDown = isDown
	if !triggered {
		return false, ""
	}

	parts := strings.SplitN(res, "|", 5)
	if len(parts) < 5 {
		return false, ""
	}
	macLockedAppID = parts[1]
	macLockedTitle = parts[2]
	macLockedX, _ = strconv.Atoi(parts[3])
	macLockedY, _ = strconv.Atoi(parts[4])
	macHasLockedPt = true
	return true, fmt.Sprintf("%s @(%d,%d)", macLockedTitle, macLockedX, macLockedY)
}

func sendPasteAndSubmit() {
	macMu.Lock()
	appID := macLockedAppID
	x, y := macLockedX, macLockedY
	hasPt := macHasLockedPt
	macMu.Unlock()

	if appID != "" {
		escID := strings.ReplaceAll(appID, `"`, `"`)
		_ = exec.Command("osascript", "-e", fmt.Sprintf(`tell application id "%s" to activate`, escID)).Run()
		time.Sleep(150 * time.Millisecond)
	}

	if hasPt {
		clickJXA := fmt.Sprintf(`
ObjC.import('CoreGraphics');
var pt = $.CGPointMake(%d, %d);
var down = $.CGEventCreateMouseEvent(null, $.kCGEventLeftMouseDown, pt, $.kCGMouseButtonLeft);
var up = $.CGEventCreateMouseEvent(null, $.kCGEventLeftMouseUp, pt, $.kCGMouseButtonLeft);
$.CGEventPost($.kCGHIDEventTap, down);
$.CGEventPost($.kCGHIDEventTap, up);
`, x, y)
		_, _ = runMacJXA(clickJXA)
		time.Sleep(90 * time.Millisecond)
	}

	pasteScript := `
tell application "System Events"
	keystroke "v" using command down
	delay 0.18
	key code 36
end tell
`
	if err := exec.Command("osascript", "-e", pasteScript).Run(); err != nil {
		fmt.Fprintln(os.Stderr, "[Bridge] WARN: osascript paste failed (grant Accessibility permission to terminal in System Settings).")
	}
}
