package main

import (
	"log"
	"os"
	"os/exec"
	"runtime"
	"syscall"
	"time"
	"unsafe"
)

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	shell32  = syscall.NewLazyDLL("shell32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")

	pAppendMenu         = user32.NewProc("AppendMenuW")
	pCreateIcon         = user32.NewProc("CreateIconFromResourceEx")
	pCreatePopupMenu    = user32.NewProc("CreatePopupMenu")
	pCreateWindowEx     = user32.NewProc("CreateWindowExW")
	pDefWindowProc      = user32.NewProc("DefWindowProcW")
	pDestroyMenu        = user32.NewProc("DestroyMenu")
	pDispatchMessage    = user32.NewProc("DispatchMessageW")
	pFindWindow         = user32.NewProc("FindWindowW")
	pGetCursorPos       = user32.NewProc("GetCursorPos")
	pGetMessage         = user32.NewProc("GetMessageW")
	pGetSystemMetrics   = user32.NewProc("GetSystemMetrics")
	pMessageBox         = user32.NewProc("MessageBoxW")
	pPostMessage        = user32.NewProc("PostMessageW")
	pPostQuitMessage    = user32.NewProc("PostQuitMessage")
	pRegisterClassEx    = user32.NewProc("RegisterClassExW")
	pRegisterWindowMsg  = user32.NewProc("RegisterWindowMessageW")
	pSetDpiAwareness    = user32.NewProc("SetProcessDpiAwarenessContext")
	pSetForegroundWnd   = user32.NewProc("SetForegroundWindow")
	pTrackPopupMenu     = user32.NewProc("TrackPopupMenu")
	pNotifyIcon         = shell32.NewProc("Shell_NotifyIconW")
	pShellExecute       = shell32.NewProc("ShellExecuteW")
	pGetModuleHandle    = kernel32.NewProc("GetModuleHandleW")
	pCreateMutex        = kernel32.NewProc("CreateMutexW")
	trayTitle           = "Claude relay"
	errAlreadyExists    = syscall.Errno(183)
	dpiPerMonitorV2     = ^uintptr(3) // -4
	latestInstaller     = "https://github.com/tgrover24/claude-relay/releases/latest/download/install-relay.ps1"
	updateRelayCommands = `$ErrorActionPreference = 'Stop'
try {
    [Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12
    $f = Join-Path $env:TEMP 'install-relay.ps1'
    Invoke-WebRequest '` + latestInstaller + `' -OutFile $f -UseBasicParsing
    & $f
} catch { Write-Host $_ -ForegroundColor Red }
Read-Host 'Press Enter to close this window'`
)

const (
	wmNull      = 0x0000
	wmDestroy   = 0x0002
	wmClose     = 0x0010
	wmCommand   = 0x0111
	wmLButtonUp = 0x0202
	wmRButtonUp = 0x0205
	wmTray      = 0x8001 // the mouse, on the icon
	wmRefresh   = 0x8002 // the status changed
	wmAgain     = 0x8003 // the shortcut was opened while the icon is already there

	cmdOpen = iota + 100
	cmdStart
	cmdStop
	cmdRestart
	cmdProxy
	cmdUpdate
	cmdQuit
)

type wndClassEx struct {
	size, style                        uint32
	wndProc                            uintptr
	clsExtra, wndExtra                 int32
	instance, icon, cursor, background uintptr
	menuName, className                *uint16
	iconSm                             uintptr
}

type notifyIconData struct {
	size                       uint32
	wnd                        uintptr
	id, flags, callbackMessage uint32
	icon                       uintptr
	tip                        [128]uint16
	state, stateMask           uint32
	info                       [256]uint16
	version                    uint32
	infoTitle                  [64]uint16
	infoFlags                  uint32
	guid                       [16]byte
	balloonIcon                uintptr
}

type point struct{ x, y int32 }

type winMsg struct {
	wnd            uintptr
	message        uint32
	wParam, lParam uintptr
	time           uint32
	pt             point
	private        uint32
}

func utf16Ptr(s string) *uint16 {
	p, err := syscall.UTF16PtrFromString(s)
	if err != nil {
		p, _ = syscall.UTF16PtrFromString("?")
	}
	return p
}

func ptr(s string) uintptr { return uintptr(unsafe.Pointer(utf16Ptr(s))) }

// tray belongs to the window's thread, except keep, which the worker goroutine uses.
type tray struct {
	wnd            uintptr
	taskbarCreated uint32
	icons          map[trayIcon]uintptr
	status         trayStatus
	shown          bool
	asking         bool // a question is on the screen
	pageURL        string
	keep           *keeper
	work           chan func() *statusJSON
	updates        chan trayStatus
}

func runTray(settingsPath string) int {
	runtime.LockOSThread() // a window belongs to one thread
	listen := readSettings(settingsPath).listen
	class := "claude-relay-tray-" + listen
	_, _, errMutex := pCreateMutex.Call(0, 0, ptr("Local\\"+class))
	if errMutex == errAlreadyExists {
		if wnd, _, _ := pFindWindow.Call(ptr(class), 0); wnd != 0 {
			// Let the other copy bring the browser to the front.
			_, _, _ = user32.NewProc("AllowSetForegroundWindow").Call(^uintptr(0))
			_, _, _ = pPostMessage.Call(wnd, wmAgain, 0, 0)
		}
		return 0
	}
	if pSetDpiAwareness.Find() == nil {
		_, _, _ = pSetDpiAwareness.Call(dpiPerMonitorV2)
	}

	client := newTrayClient(listen)
	t := &tray{
		icons: map[trayIcon]uintptr{}, pageURL: client.base + "/",
		status: trayStatus{icon: iconStopped, text: "Starting…"},
		keep:   &keeper{client: client, wanted: true, launch: func() error { return launchRelay(settingsPath) }},
		work:   make(chan func() *statusJSON, 4), updates: make(chan trayStatus, 1),
	}
	size, _, _ := pGetSystemMetrics.Call(49) // SM_CXSMICON
	for _, icon := range []trayIcon{iconStopped, iconProxy, iconDirect} {
		data := iconPNG(icon, int(size))
		t.icons[icon], _, _ = pCreateIcon.Call(uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)), 1, 0x00030000, size, size, 0)
	}
	created, _, _ := pRegisterWindowMsg.Call(ptr("TaskbarCreated"))
	t.taskbarCreated = uint32(created)
	instance, _, _ := pGetModuleHandle.Call(0)
	wc := wndClassEx{wndProc: syscall.NewCallback(t.window), instance: instance, className: utf16Ptr(class)}
	wc.size = uint32(unsafe.Sizeof(wc))
	if atom, _, err := pRegisterClassEx.Call(uintptr(unsafe.Pointer(&wc))); atom == 0 {
		log.Printf("cannot register the window: %v", err)
		return 1
	}
	// A normal window that is never shown: message-only windows do not hear TaskbarCreated.
	wnd, _, err := pCreateWindowEx.Call(0, ptr(class), ptr(trayTitle), 0, 0, 0, 0, 0, 0, 0, instance, 0)
	if wnd == 0 {
		log.Printf("cannot create the window: %v", err)
		return 1
	}
	t.wnd = wnd
	t.show()
	go t.watch()

	var m winMsg
	for {
		got, _, _ := pGetMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(got) <= 0 {
			return 0
		}
		_, _, _ = pDispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
	}
}

// watch follows the relay and does what the menu asks, one thing at a time.
func (t *tray) watch() {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		t.publish(describe(t.keep.poll(time.Now())))
		if t.keep.tries > 0 && t.keep.misses <= 1 { // just launched
			t.publish(describe(t.keep.waitUntil(true)))
		}
		select {
		case <-ticker.C:
		case job := <-t.work:
			t.publish(describe(job()))
		}
	}
}

func (t *tray) publish(s trayStatus) {
	select {
	case <-t.updates: // not read yet, and out of date
	default:
	}
	t.updates <- s
	_, _, _ = pPostMessage.Call(t.wnd, wmRefresh, 0, 0)
}

func (t *tray) queue(text string, job func() *statusJSON) {
	select {
	case t.work <- job:
		t.status.text = text
		t.show()
	default: // still busy with earlier clicks
	}
}

func (t *tray) window(wnd, message, wParam, lParam uintptr) uintptr {
	switch uint32(message) {
	case wmTray:
		if lParam == wmLButtonUp || lParam == wmRButtonUp {
			t.menu()
		}
		return 0
	case wmRefresh:
		select {
		case s := <-t.updates:
			if s != t.status || !t.shown {
				t.status = s
				t.show()
			}
		default:
		}
		return 0
	case wmAgain:
		if t.status.running {
			t.command(cmdOpen)
		} else {
			t.command(cmdStart)
		}
		return 0
	case wmCommand:
		t.command(int(wParam & 0xffff))
		return 0
	case wmClose, wmDestroy:
		data := t.data()
		_, _, _ = pNotifyIcon.Call(2, uintptr(unsafe.Pointer(&data))) // NIM_DELETE
		_, _, _ = pPostQuitMessage.Call(0)
		return 0
	}
	if t.taskbarCreated != 0 && uint32(message) == t.taskbarCreated { // Explorer restarted
		t.shown = false
		t.show()
		return 0
	}
	result, _, _ := pDefWindowProc.Call(wnd, message, wParam, lParam)
	return result
}

func (t *tray) data() notifyIconData {
	d := notifyIconData{wnd: t.wnd, id: 1, flags: 1 | 2 | 4, callbackMessage: wmTray, icon: t.icons[t.status.icon]}
	d.size = uint32(unsafe.Sizeof(d))
	tip, _ := syscall.UTF16FromString(trayTitle + "\n" + t.status.text)
	copy(d.tip[:len(d.tip)-1], tip)
	return d
}

func (t *tray) show() {
	d := t.data()
	action := uintptr(1) // NIM_MODIFY
	if !t.shown {
		action = 0 // NIM_ADD
	}
	ok, _, _ := pNotifyIcon.Call(action, uintptr(unsafe.Pointer(&d)))
	// Right after login the taskbar may not be ready; the next refresh tries again.
	t.shown = ok != 0
}

func (t *tray) menu() {
	menu, _, _ := pCreatePopupMenu.Call()
	defer func() { _, _, _ = pDestroyMenu.Call(menu) }()
	const grayed, checked, separator = 0x1, 0x8, 0x800
	add := func(flags, id uintptr, text string) { _, _, _ = pAppendMenu.Call(menu, flags, id, ptr(text)) }
	add(grayed, 0, t.status.text)
	add(separator, 0, "")
	if t.status.running {
		add(0, cmdOpen, "Open the status page")
		proxy := uintptr(checked)
		if t.status.proxyOff {
			proxy = 0
		}
		add(proxy, cmdProxy, "Use the proxy")
		add(separator, 0, "")
		add(0, cmdStop, "Stop the relay…")
		add(0, cmdRestart, "Restart the relay…")
	} else {
		add(0, cmdStart, "Start the relay")
	}
	add(separator, 0, "")
	add(0, cmdUpdate, "Update to the latest version…")
	add(0, cmdQuit, "Hide this icon")

	var at point
	_, _, _ = pGetCursorPos.Call(uintptr(unsafe.Pointer(&at)))
	_, _, _ = pSetForegroundWnd.Call(t.wnd) // so that a click elsewhere closes the menu
	_, _, _ = pTrackPopupMenu.Call(menu, 0x2|0x20, uintptr(at.x), uintptr(at.y), 0, t.wnd, 0)
	_, _, _ = pPostMessage.Call(t.wnd, wmNull, 0, 0)
}

// ask shows a yes/no question; the window keeps working while it is open.
func (t *tray) ask(question string) bool {
	if t.asking {
		return false
	}
	t.asking = true
	defer func() { t.asking = false }()
	const yesNo, warning, second, foreground, topmost, yes = 0x4, 0x30, 0x100, 0x10000, 0x40000, 6
	answer, _, _ := pMessageBox.Call(t.wnd, ptr(question), ptr(trayTitle), yesNo|warning|second|foreground|topmost)
	return answer == yes
}

func (t *tray) command(id int) {
	switch id {
	case cmdOpen:
		_, _, _ = pShellExecute.Call(0, ptr("open"), ptr(t.pageURL), 0, 0, 1)
	case cmdProxy:
		on := t.status.proxyOff
		text := "Turning the proxy off…"
		if on {
			text = "Turning the proxy on…"
		}
		t.queue(text, func() *statusJSON {
			s, err := t.keep.client.setProxy(on)
			if err != nil {
				log.Printf("cannot change the proxy switch: %v", err)
				s, _ = t.keep.client.status()
			}
			return s
		})
	case cmdStart:
		t.queue("Starting…", func() *statusJSON {
			t.keep.start(time.Now())
			return t.keep.waitUntil(true)
		})
	case cmdStop:
		if t.ask("Stop the relay?\n\nClaude Code and Codex cannot connect until you start it again, and replies under way are cut off.\n\n" +
			"To go straight to Anthropic and ChatGPT instead, choose No and untick \"Use the proxy\".") {
			t.queue("Stopping…", t.stop)
		}
	case cmdRestart:
		if t.ask("Restart the relay?\n\nReplies under way in Claude Code and Codex are cut off.") {
			t.queue("Restarting…", func() *statusJSON {
				if s := t.stop(); s != nil {
					return s
				}
				t.keep.start(time.Now())
				return t.keep.waitUntil(true)
			})
		}
	case cmdUpdate:
		if t.ask("Update to the latest version?\n\nThis restarts the relay, so replies under way in Claude Code and Codex are cut off.") {
			cmd := exec.Command("powershell.exe", "-NoProfile", "-ExecutionPolicy", "Bypass", "-Command", updateRelayCommands)
			cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x10} // CREATE_NEW_CONSOLE
			if err := cmd.Start(); err != nil {
				log.Printf("cannot start the update: %v", err)
				return
			}
			_ = cmd.Process.Release()
		}
	case cmdQuit:
		_, _, _ = pPostMessage.Call(t.wnd, wmClose, 0, 0)
	}
}

func (t *tray) stop() *statusJSON {
	if err := t.keep.stop(); err != nil {
		log.Printf("cannot stop the relay: %v", err)
	}
	s, _ := t.keep.client.status()
	return s
}

// launchRelay starts the relay as a process that outlives this one.
func launchRelay(settingsPath string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	const detached, newGroup, breakaway = 0x8, 0x200, 0x01000000
	// Outside this process's job if that is allowed, so that whatever ends the job (an app that
	// ran the installer, for example) does not end the relay.
	for _, flags := range []uint32{detached | newGroup | breakaway, detached | newGroup} {
		cmd := exec.Command(exe, "-config", settingsPath)
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: flags}
		if err = cmd.Start(); err == nil {
			return cmd.Process.Release()
		}
	}
	return err
}
