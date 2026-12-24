//go:build windows

package main

import (
	"fmt"
	"os/exec"
	"syscall"
	"time"
	"unsafe"
)

// Pure-Go Win32 via lazy DLLs — no external packages, no cgo.

var (
	user32           = syscall.NewLazyDLL("user32.dll")
	kernel32         = syscall.NewLazyDLL("kernel32.dll")
	procTaskkillFree = kernel32.NewProc("GetCurrentProcess")
	_                = procTaskkillFree
)

func platformStopThunder(cfg *Config) error {
	for _, exe := range []string{"Thunder.exe", "DownloadSDKServer.exe"} {
		_ = exec.Command("taskkill", "/IM", exe, "/T").Run()
	}
	for i := 0; i < 20; i++ {
		if !thunderRunning() {
			return nil
		}
		time.Sleep(500 * time.Millisecond)
	}
	for _, exe := range []string{"Thunder.exe", "DownloadSDKServer.exe"} {
		_ = exec.Command("taskkill", "/IM", exe, "/F", "/T").Run()
	}
	time.Sleep(1 * time.Second)
	return nil
}

func thunderRunning() bool {
	out, err := exec.Command("tasklist", "/FI", "IMAGENAME eq Thunder.exe", "/NH").Output()
	return err == nil && len(out) > 0
}

func platformStartThunder(cfg *Config) error {
	if cfg.ThunderExePath == "" {
		return fmt.Errorf("thunder_exe_path not configured")
	}
	c := exec.Command(cfg.ThunderExePath)
	c.SysProcAttr = &syscall.SysProcAttr{}
	return c.Start()
}

// shellOpen launches the default association for a file (Thunder.exe "%1" via .torrent assoc).
func shellOpen(path string) error {
	shell32 := syscall.NewLazyDLL("shell32.dll")
	p := shell32.NewProc("ShellExecuteW")
	verb, _ := syscall.UTF16PtrFromString("open")
	file, _ := syscall.UTF16PtrFromString(path)
	ret, _, _ := p.Call(0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(file)), 0, 0, 1)
	if ret <= 32 {
		return fmt.Errorf("ShellExecute failed rc=%d", ret)
	}
	return nil
}

var (
	procEnumWindows              = user32.NewProc("EnumWindows")
	procIsWindowVisible          = user32.NewProc("IsWindowVisible")
	procGetWindowTextW           = user32.NewProc("GetWindowTextW")
	procGetWindowRect            = user32.NewProc("GetWindowRect")
	procSetCursorPos             = user32.NewProc("SetCursorPos")
	procMouseEvent               = user32.NewProc("mouse_event")
	procSetForeground            = user32.NewProc("SetForegroundWindow")
	procGetWindowThreadProcessId = user32.NewProc("GetWindowThreadProcessId")
	procKeybdEvent               = user32.NewProc("keybd_event")
	procGetDC                    = user32.NewProc("GetDC")
	procGetPixel                 = user32.NewProc("GetPixel")
	procReleaseDC                = user32.NewProc("ReleaseDC")
)

type winRect struct{ Left, Top, Right, Bottom int32 }

func windowText(hwnd uintptr) string {
	buf := make([]uint16, 256)
	n, _, _ := procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	return syscall.UTF16ToString(buf[:n])
}

func windowRect(hwnd uintptr) winRect {
	var r winRect
	procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&r)))
	return r
}

func findThunderDialog() (uintptr, bool) {
	var found uintptr
	cb := syscall.NewCallback(func(hwnd uintptr, _ uintptr) uintptr {
		vis, _, _ := procIsWindowVisible.Call(hwnd)
		if vis == 0 {
			return 1
		}
		if windowText(hwnd) != "新建任务" {
			return 1
		}
		var pid uint32
		procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&pid)), 0)
		out, err := exec.Command("tasklist", "/FI", fmt.Sprintf("PID eq %d", pid), "/NH").Output()
		if err == nil && len(out) > 0 {
			s := string(out)
			if contains(s, "Thunder.exe") || contains(s, "thunder.exe") {
				found = hwnd
				return 0
			}
		}
		return 1
	})
	procEnumWindows.Call(cb, 0)
	return found, found != 0
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func clickAt(x, y int) {
	procSetCursorPos.Call(uintptr(x), uintptr(y))
	time.Sleep(50 * time.Millisecond)
	procMouseEvent.Call(0x0002, 0, 0, 0, 0) // LEFTDOWN
	time.Sleep(40 * time.Millisecond)
	procMouseEvent.Call(0x0004, 0, 0, 0, 0) // LEFTUP
}

func focusWindow(hwnd uintptr) {
	procKeybdEvent.Call(0x12, 0, 0, 0) // Alt down
	procSetForeground.Call(hwnd)
	procKeybdEvent.Call(0x12, 0, 2, 0) // Alt up (KEYEVENTF_KEYUP=2)
}

func buttonBrightness(hwnd uintptr, x, y int) float64 {
	dc, _, _ := procGetDC.Call(hwnd)
	if dc == 0 {
		return 255
	}
	c, _, _ := procGetPixel.Call(dc, uintptr(x), uintptr(y))
	procReleaseDC.Call(hwnd, dc)
	r := float64(c & 0xFF)
	g := float64((c >> 8) & 0xFF)
	b := float64((c >> 16) & 0xFF)
	return (r + g + b) / 3
}

// uiImportTorrent opens a .torrent with Thunder and clicks through the
// "新建任务" dialog (mirrors the Python runner's proven click points).
func uiImportTorrent(torrentPath string) (bool, string) {
	if err := shellOpen(torrentPath); err != nil {
		return false, "shellexec: " + err.Error()
	}
	var hwnd uintptr
	for i := 0; i < 80; i++ {
		time.Sleep(150 * time.Millisecond)
		if h, ok := findThunderDialog(); ok {
			hwnd = h
			break
		}
	}
	if hwnd == 0 {
		return false, "no_dialog"
	}
	// wait until dialog fully laid out (height>=800 in the Python version)
	for i := 0; i < 40; i++ {
		r := windowRect(hwnd)
		if r.Bottom-r.Top >= 800 {
			break
		}
		time.Sleep(120 * time.Millisecond)
	}
	time.Sleep(500 * time.Millisecond)
	focusWindow(hwnd)
	for _, off := range [][2]int{{72, 240}, {72, 262}, {72, 232}, {110, 240}} {
		r := windowRect(hwnd)
		absX, absY := int(r.Right)-210, int(r.Bottom)-70
		if buttonBrightness(hwnd, absX-int(r.Left), absY-int(r.Top)) <= 140 {
			break
		}
		clickAt(int(r.Left)+off[0], int(r.Top)+off[1])
		time.Sleep(280 * time.Millisecond)
	}
	for i := 0; i < 25; i++ {
		r := windowRect(hwnd)
		clickAt(int(r.Right)-176, int(r.Bottom)-70)
		time.Sleep(400 * time.Millisecond)
		if _, still := findSameDialog(hwnd); !still {
			return true, "ok"
		}
	}
	return false, "still_open"
}

func findSameDialog(hwnd uintptr) (uintptr, bool) {
	vis, _, _ := procIsWindowVisible.Call(hwnd)
	return hwnd, vis != 0
}
