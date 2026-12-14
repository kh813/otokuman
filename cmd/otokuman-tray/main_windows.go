//go:build windows

package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"otokuman/internal/paths"
	"otokuman/internal/tray"
	"otokuman/internal/version"
)

const (
	trayMutexName = `Local\otokuman-tray-singleton`
	windowClass   = "OtokumanTrayHiddenWindow"
	trayIconID    = 1

	wmDestroy         = 0x0002
	wmClose           = 0x0010
	wmQueryEndSession = 0x0011
	wmNull            = 0x0000
	wmCommand         = 0x0111
	wmLButtonUp       = 0x0202
	wmRButtonUp       = 0x0205
	wmContextMenu     = 0x007B
	wmApp             = 0x8000
	wmTrayCallback    = wmApp + 1
	wmStatusUpdated   = wmApp + 2

	nimAdd    = 0x00000000
	nimModify = 0x00000001
	nimDelete = 0x00000002

	nifMessage = 0x00000001
	nifIcon    = 0x00000002
	nifTip     = 0x00000004

	mfString    = 0x00000000
	mfGrayed    = 0x00000001
	mfDisabled  = 0x00000002
	mfPopup     = 0x00000010
	mfSeparator = 0x00000800

	tpmRightButton = 0x0002
	tpmReturnCmd   = 0x0100
	tpmBottomAlign = 0x0020

	swHide       = 0
	swShowNormal = 1

	lrDefaultColor = 0x00000000

	assocFNone       = 0x00000000
	assocStrExec     = 2
	errorAlreadyEx   = 183
	iconFormatVer    = 0x00030000
	pollIntervalSecs = 10
)

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	shell32  = windows.NewLazySystemDLL("shell32.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")
	shlwapi  = windows.NewLazySystemDLL("shlwapi.dll")

	procRegisterClassExW       = user32.NewProc("RegisterClassExW")
	procCreateWindowExW        = user32.NewProc("CreateWindowExW")
	procDefWindowProcW         = user32.NewProc("DefWindowProcW")
	procDestroyWindow          = user32.NewProc("DestroyWindow")
	procGetMessageW            = user32.NewProc("GetMessageW")
	procTranslateMessage       = user32.NewProc("TranslateMessage")
	procDispatchMessageW       = user32.NewProc("DispatchMessageW")
	procPostMessageW           = user32.NewProc("PostMessageW")
	procPostQuitMessage        = user32.NewProc("PostQuitMessage")
	procCreatePopupMenu        = user32.NewProc("CreatePopupMenu")
	procAppendMenuW            = user32.NewProc("AppendMenuW")
	procDestroyMenu            = user32.NewProc("DestroyMenu")
	procTrackPopupMenuEx       = user32.NewProc("TrackPopupMenuEx")
	procSetForegroundWindow    = user32.NewProc("SetForegroundWindow")
	procGetCursorPos           = user32.NewProc("GetCursorPos")
	procCreateIconFromResEx    = user32.NewProc("CreateIconFromResourceEx")
	procDestroyIcon            = user32.NewProc("DestroyIcon")
	procRegisterWindowMessageW = user32.NewProc("RegisterWindowMessageW")
	procShellNotifyIconW       = shell32.NewProc("Shell_NotifyIconW")
	procShellExecuteW          = shell32.NewProc("ShellExecuteW")
	procGetModuleHandleW       = kernel32.NewProc("GetModuleHandleW")
	procAssocQueryStringW      = shlwapi.NewProc("AssocQueryStringW")
)

type point struct {
	X int32
	Y int32
}

type msg struct {
	HWnd    syscall.Handle
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      point
}

type wndClassExW struct {
	CbSize        uint32
	Style         uint32
	LpfnWndProc   uintptr
	CbClsExtra    int32
	CbWndExtra    int32
	HInstance     syscall.Handle
	HIcon         syscall.Handle
	HCursor       syscall.Handle
	HbrBackground syscall.Handle
	LpszMenuName  *uint16
	LpszClassName *uint16
	HIconSm       syscall.Handle
}

type notifyIconDataW struct {
	CbSize           uint32
	HWnd             syscall.Handle
	UID              uint32
	UFlags           uint32
	UCallbackMessage uint32
	HIcon            syscall.Handle
	SzTip            [128]uint16
	DwState          uint32
	DwStateMask      uint32
	SzInfo           [256]uint16
	UVersion         uint32
	SzInfoTitle      [64]uint16
	DwInfoFlags      uint32
	GuidItem         windows.GUID
	HBalloonIcon     syscall.Handle
}

type trayApp struct {
	layout           paths.Layout
	hwnd             syscall.Handle
	taskbarCreatedMs uint32
	icons            map[tray.StatusState]syscall.Handle

	mu     sync.RWMutex
	status tray.RuntimeStatus

	pollNowCh chan struct{}
	cancel    context.CancelFunc
}

var activeApp *trayApp

func main() {
	if len(os.Args) > 1 {
		switch strings.ToLower(strings.TrimSpace(os.Args[1])) {
		case "version", "--version", "-v":
			fmt.Println(version.String())
			return
		case "--selftest", "selftest":
			if err := runSelfTest(); err != nil {
				fmt.Fprintf(os.Stderr, "otokuman-tray selftest failed: %v\n", err)
				os.Exit(1)
			}
			fmt.Println("otokuman-tray selftest: OK")
			return
		case "help", "--help", "-h":
			fmt.Println("otokuman-tray.exe - Windows system tray controller for otokuman")
			fmt.Println("  (no args)   Start system tray resident icon")
			fmt.Println("  version     Show binary version")
			fmt.Println("  --selftest  Verify icon rendering and path resolution")
			return
		}
	}

	// Enforce single instance per user session
	mutexNamePtr, err := windows.UTF16PtrFromString(trayMutexName)
	if err != nil {
		os.Exit(1)
	}
	mutexHandle, err := windows.CreateMutex(nil, false, mutexNamePtr)
	if err != nil {
		if err == syscall.Errno(errorAlreadyEx) {
			if mutexHandle != 0 {
				_ = windows.CloseHandle(mutexHandle)
			}
			return
		}
		os.Exit(1)
	}
	defer windows.CloseHandle(mutexHandle)

	layout, err := paths.Resolve()
	if err != nil {
		os.Exit(1)
	}

	if err := runTrayLoop(layout); err != nil {
		os.Exit(1)
	}
}

func runSelfTest() error {
	if _, err := paths.Resolve(); err != nil {
		return fmt.Errorf("paths.Resolve: %w", err)
	}
	for _, st := range []tray.StatusState{tray.StateUnknown, tray.StateRunning, tray.StateDegraded, tray.StateStopped} {
		hIcon, err := createIconForState(st)
		if err != nil {
			return fmt.Errorf("createIconForState(%v): %w", st, err)
		}
		_, _, _ = procDestroyIcon.Call(uintptr(hIcon))
	}
	return nil
}

func runTrayLoop(layout paths.Layout) error {
	// Win32 message loops and window handles must remain pinned to one OS thread.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	icons := make(map[tray.StatusState]syscall.Handle, 4)
	for _, st := range []tray.StatusState{tray.StateUnknown, tray.StateRunning, tray.StateDegraded, tray.StateStopped} {
		h, err := createIconForState(st)
		if err != nil {
			for _, created := range icons {
				_, _, _ = procDestroyIcon.Call(uintptr(created))
			}
			return err
		}
		icons[st] = h
	}
	defer func() {
		for _, h := range icons {
			_, _, _ = procDestroyIcon.Call(uintptr(h))
		}
	}()

	hInst, _, _ := procGetModuleHandleW.Call(0)
	clsPtr, err := windows.UTF16PtrFromString(windowClass)
	if err != nil {
		return err
	}

	wc := wndClassExW{
		CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		LpfnWndProc:   syscall.NewCallback(wndProc),
		HInstance:     syscall.Handle(hInst),
		LpszClassName: clsPtr,
	}
	if r, _, callErr := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
		return fmt.Errorf("RegisterClassExW failed: %w", callErr)
	}

	tbMsgPtr, _ := windows.UTF16PtrFromString("TaskbarCreated")
	tbMsg, _, _ := procRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(tbMsgPtr)))

	app := &trayApp{
		layout:           layout,
		taskbarCreatedMs: uint32(tbMsg),
		icons:            icons,
		status: tray.RuntimeStatus{
			State:   tray.StateUnknown,
			Header:  "otokuman（確認中）",
			Tooltip: "otokuman - 状態確認中",
			WebURL:  "http://127.0.0.1:8080",
		},
		pollNowCh: make(chan struct{}, 1),
		cancel:    cancel,
	}
	activeApp = app

	hwndRaw, _, callErr := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(clsPtr)),
		uintptr(unsafe.Pointer(clsPtr)),
		0,
		0, 0, 0, 0,
		0, 0, hInst, 0,
	)
	if hwndRaw == 0 {
		return fmt.Errorf("CreateWindowExW failed: %w", callErr)
	}
	app.hwnd = syscall.Handle(hwndRaw)

	app.addOrUpdateTrayIcon(nimAdd)
	defer app.removeTrayIcon()

	// Background status poller notifies UI thread via wmStatusUpdated
	go app.pollLoop(ctx)

	var m msg
	for {
		ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
	return nil
}

func (a *trayApp) pollLoop(ctx context.Context) {
	doPoll := func() {
		st := tray.PollStatus(ctx, nil, a.layout.ConfigFile())
		a.mu.Lock()
		a.status = st
		a.mu.Unlock()
		if a.hwnd != 0 {
			_, _, _ = procPostMessageW.Call(uintptr(a.hwnd), wmStatusUpdated, 0, 0)
		}
	}

	doPoll()
	ticker := time.NewTicker(pollIntervalSecs * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			doPoll()
		case <-a.pollNowCh:
			doPoll()
		}
	}
}

func (a *trayApp) triggerPollSoon() {
	select {
	case a.pollNowCh <- struct{}{}:
	default:
	}
}

func (a *trayApp) currentStatus() tray.RuntimeStatus {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.status
}

func (a *trayApp) addOrUpdateTrayIcon(action uint32) {
	st := a.currentStatus()
	icon := a.icons[st.State]
	if icon == 0 {
		icon = a.icons[tray.StateUnknown]
	}

	var nid notifyIconDataW
	nid.CbSize = uint32(unsafe.Sizeof(nid))
	nid.HWnd = a.hwnd
	nid.UID = trayIconID
	nid.UFlags = nifMessage | nifIcon | nifTip
	nid.UCallbackMessage = wmTrayCallback
	nid.HIcon = icon

	if tipSlice, err := windows.UTF16FromString(tray.TruncateUTF16(st.Tooltip, 127)); err == nil {
		copy(nid.SzTip[:], tipSlice)
	}

	_, _, _ = procShellNotifyIconW.Call(uintptr(action), uintptr(unsafe.Pointer(&nid)))
}

func (a *trayApp) removeTrayIcon() {
	var nid notifyIconDataW
	nid.CbSize = uint32(unsafe.Sizeof(nid))
	nid.HWnd = a.hwnd
	nid.UID = trayIconID
	_, _, _ = procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
}

func (a *trayApp) showContextMenu() {
	st := a.currentStatus()

	hMenuRaw, _, _ := procCreatePopupMenu.Call()
	if hMenuRaw == 0 {
		return
	}
	hMenu := syscall.Handle(hMenuRaw)
	defer procDestroyMenu.Call(uintptr(hMenu))

	hSvcRaw, _, _ := procCreatePopupMenu.Call()
	hSvc := syscall.Handle(hSvcRaw)
	appendMenuItem(hSvc, mfString, uintptr(tray.CmdRestartService), "サービスを再起動 (UAC)")
	appendMenuItem(hSvc, mfString, uintptr(tray.CmdStartService), "サービスを起動 (UAC)")
	appendMenuItem(hSvc, mfString, uintptr(tray.CmdStopService), "サービスを停止 (UAC)")
	appendMenuItem(hSvc, mfSeparator, 0, "")
	appendMenuItem(hSvc, mfString, uintptr(tray.CmdShowStatus), "稼働ステータスを表示")

	hMaintRaw, _, _ := procCreatePopupMenu.Call()
	hMaint := syscall.Handle(hMaintRaw)
	appendMenuItem(hMaint, mfString, uintptr(tray.CmdRunCheck), "ヘルスチェック実行 (otokuman check)")
	appendMenuItem(hMaint, mfString, uintptr(tray.CmdUpgrade), "最新版へアップグレード (UAC)")
	appendMenuItem(hMaint, mfString, uintptr(tray.CmdSetupRapidOCR), "RapidOCR セットアップ (UAC)")
	appendMenuItem(hMaint, mfSeparator, 0, "")
	appendMenuItem(hMaint, mfString, uintptr(tray.CmdOpenDataDir), "データフォルダを開く (ProgramData)")
	appendMenuItem(hMaint, mfString, uintptr(tray.CmdOpenLogsDir), "ログフォルダを開く")

	appendMenuItem(hMenu, mfString|mfGrayed|mfDisabled, uintptr(tray.CmdHeader), st.Header)
	appendMenuItem(hMenu, mfSeparator, 0, "")
	appendMenuItem(hMenu, mfString, uintptr(tray.CmdOpenWebUI), "Web UI をブラウザで開く")
	appendMenuItem(hMenu, mfString, uintptr(tray.CmdEditConfig), "設定ファイルを開く (config.yaml)...")
	appendMenuItem(hMenu, mfString, uintptr(tray.CmdReloadConfig), "設定を検証して再読み込み (UAC)")
	appendMenuItem(hMenu, mfSeparator, 0, "")
	appendMenuItem(hMenu, mfPopup, uintptr(hSvc), "サービス操作")
	appendMenuItem(hMenu, mfPopup, uintptr(hMaint), "メンテナンス")
	appendMenuItem(hMenu, mfString, uintptr(tray.CmdRefreshStatus), "状態を今すぐ更新")
	appendMenuItem(hMenu, mfSeparator, 0, "")
	appendMenuItem(hMenu, mfString, uintptr(tray.CmdExitTray), "タスクトレイを終了（サービスは稼働継続）")

	var pt point
	_, _, _ = procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	_, _, _ = procSetForegroundWindow.Call(uintptr(a.hwnd))

	cmdID, _, _ := procTrackPopupMenuEx.Call(
		uintptr(hMenu),
		tpmRightButton|tpmReturnCmd|tpmBottomAlign,
		uintptr(pt.X),
		uintptr(pt.Y),
		uintptr(a.hwnd),
		0,
	)
	_, _, _ = procPostMessageW.Call(uintptr(a.hwnd), wmNull, 0, 0)

	if cmdID != 0 {
		a.handleMenuCommand(uint32(cmdID))
	}
}

func (a *trayApp) handleMenuCommand(cmdID uint32) {
	ctlPath := filepath.Join(a.layout.InstallDir, "otokuman-ctl.ps1")
	cfgPath := a.layout.ConfigFile()
	st := a.currentStatus()

	switch cmdID {
	case tray.CmdOpenWebUI:
		webURL := st.WebURL
		if webURL == "" {
			_, webURL = tray.ResolveLocalEndpoint(cfgPath)
		}
		launchCommand(tray.BuildOpenURLCommand(webURL))

	case tray.CmdEditConfig:
		assocExe := queryAssociatedExecutable(".yaml")
		launchCommand(tray.ResolveEditorCommand(assocExe, cfgPath))

	case tray.CmdReloadConfig:
		launchCommand(tray.BuildCtlCommand(ctlPath, "-ReloadConfig", true, false, true))
		go func() {
			time.Sleep(3 * time.Second)
			a.triggerPollSoon()
		}()

	case tray.CmdRestartService:
		launchCommand(tray.BuildCtlCommand(ctlPath, "-Restart", true, false, true))
		go func() {
			time.Sleep(3 * time.Second)
			a.triggerPollSoon()
		}()

	case tray.CmdStartService:
		launchCommand(tray.BuildCtlCommand(ctlPath, "-Start", true, false, true))
		go func() {
			time.Sleep(3 * time.Second)
			a.triggerPollSoon()
		}()

	case tray.CmdStopService:
		launchCommand(tray.BuildCtlCommand(ctlPath, "-Stop", true, false, true))
		go func() {
			time.Sleep(2 * time.Second)
			a.triggerPollSoon()
		}()

	case tray.CmdShowStatus:
		launchCommand(tray.BuildCtlCommand(ctlPath, "-Status", false, true, true))

	case tray.CmdRunCheck:
		launchCommand(tray.BuildCheckCommand(a.layout.WebappBinary()))

	case tray.CmdUpgrade:
		launchCommand(tray.BuildCtlCommand(ctlPath, "-Upgrade", true, true, true))

	case tray.CmdSetupRapidOCR:
		launchCommand(tray.BuildCtlCommand(ctlPath, "-SetupRapidOcr", true, true, true))

	case tray.CmdOpenDataDir:
		launchCommand(tray.BuildOpenFolderCommand(a.layout.DataDir))

	case tray.CmdOpenLogsDir:
		launchCommand(tray.BuildOpenFolderCommand(a.layout.LogsDir()))

	case tray.CmdRefreshStatus:
		a.triggerPollSoon()

	case tray.CmdExitTray:
		// Exit ONLY the tray icon app; never stop the otokuman Windows service.
		a.cancel()
		_, _, _ = procDestroyWindow.Call(uintptr(a.hwnd))
	}
}

func wndProc(hwnd syscall.Handle, message uint32, wParam, lParam uintptr) uintptr {
	app := activeApp
	if app != nil && app.taskbarCreatedMs != 0 && message == app.taskbarCreatedMs {
		// Explorer restarted; re-register the tray icon automatically.
		app.addOrUpdateTrayIcon(nimAdd)
		return 0
	}

	switch message {
	case wmTrayCallback:
		ev := uint32(lParam & 0xFFFF)
		if ev == wmLButtonUp || ev == wmRButtonUp || ev == wmContextMenu {
			if app != nil {
				app.showContextMenu()
			}
			return 0
		}
	case wmStatusUpdated:
		if app != nil {
			app.addOrUpdateTrayIcon(nimModify)
		}
		return 0
	case wmCommand:
		if app != nil {
			app.handleMenuCommand(uint32(wParam & 0xFFFF))
		}
		return 0
	case wmClose:
		_, _, _ = procDestroyWindow.Call(uintptr(hwnd))
		return 0
	case wmQueryEndSession:
		if app != nil {
			app.removeTrayIcon()
		}
		return 1
	case wmDestroy:
		if app != nil {
			app.removeTrayIcon()
		}
		_, _, _ = procPostQuitMessage.Call(0)
		return 0
	}

	ret, _, _ := procDefWindowProcW.Call(uintptr(hwnd), uintptr(message), wParam, lParam)
	return ret
}

func appendMenuItem(hMenu syscall.Handle, flags uint32, id uintptr, label string) {
	if flags&mfSeparator != 0 {
		_, _, _ = procAppendMenuW.Call(uintptr(hMenu), uintptr(flags), 0, 0)
		return
	}
	ptr, err := windows.UTF16PtrFromString(label)
	if err != nil {
		return
	}
	_, _, _ = procAppendMenuW.Call(uintptr(hMenu), uintptr(flags), id, uintptr(unsafe.Pointer(ptr)))
}

func createIconForState(st tray.StatusState) (syscall.Handle, error) {
	pngBytes, err := tray.RenderIconPNG(st)
	if err != nil {
		return 0, err
	}
	hIcon, _, callErr := procCreateIconFromResEx.Call(
		uintptr(unsafe.Pointer(&pngBytes[0])),
		uintptr(len(pngBytes)),
		1, // TRUE = icon
		iconFormatVer,
		32,
		32,
		lrDefaultColor,
	)
	if hIcon == 0 {
		return 0, fmt.Errorf("CreateIconFromResourceEx failed: %w", callErr)
	}
	return syscall.Handle(hIcon), nil
}

func queryAssociatedExecutable(ext string) string {
	extPtr, err := windows.UTF16PtrFromString(ext)
	if err != nil {
		return ""
	}
	var size uint32
	r, _, _ := procAssocQueryStringW.Call(
		assocFNone,
		assocStrExec,
		uintptr(unsafe.Pointer(extPtr)),
		0,
		0,
		uintptr(unsafe.Pointer(&size)),
	)
	if r != 0 && size == 0 {
		return ""
	}
	if size == 0 || size > 4096 {
		return ""
	}
	buf := make([]uint16, size)
	r, _, _ = procAssocQueryStringW.Call(
		assocFNone,
		assocStrExec,
		uintptr(unsafe.Pointer(extPtr)),
		0,
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&size)),
	)
	if r != 0 {
		return ""
	}
	return strings.TrimSpace(windows.UTF16ToString(buf))
}

func launchCommand(spec tray.CommandSpec) {
	verb := "open"
	if spec.Elevate {
		verb = "runas"
	}
	verbPtr, err := windows.UTF16PtrFromString(verb)
	if err != nil {
		return
	}
	exePtr, err := windows.UTF16PtrFromString(spec.Executable)
	if err != nil {
		return
	}
	var argsPtr *uint16
	if spec.Args != "" {
		argsPtr, err = windows.UTF16PtrFromString(spec.Args)
		if err != nil {
			return
		}
	}
	var dirPtr *uint16
	if spec.WorkDir != "" {
		dirPtr, err = windows.UTF16PtrFromString(spec.WorkDir)
		if err != nil {
			return
		}
	}
	showCmd := uintptr(swShowNormal)
	if spec.Hidden {
		showCmd = uintptr(swHide)
	}
	_, _, _ = procShellExecuteW.Call(
		0,
		uintptr(unsafe.Pointer(verbPtr)),
		uintptr(unsafe.Pointer(exePtr)),
		uintptr(unsafe.Pointer(argsPtr)),
		uintptr(unsafe.Pointer(dirPtr)),
		showCmd,
	)
}
