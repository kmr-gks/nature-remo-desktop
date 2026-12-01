//go:build windows

package main

// The Windows release is a single remo-panel.exe that installs itself:
// double-clicking it copies the exe into %LOCALAPPDATA%\RemoPanel, registers
// it to start at logon, starts it and opens the panel. The installed copy
// runs as the server. Everything is per-user, so no administrator rights
// are needed, and it uses only reg.exe / taskkill.exe that ship with Windows
// to keep the build free of dependencies.

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const (
	appTitle     = "Remo Panel"
	runKey       = `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`
	runValue     = "RemoPanel"
	uninstallKey = `HKCU\Software\Microsoft\Windows\CurrentVersion\Uninstall\RemoPanel`
	// The scheduled task the old install-windows.ps1 registered.
	legacyTask = "RemoPanel"
)

func installDir() string   { return filepath.Join(os.Getenv("LOCALAPPDATA"), "RemoPanel") }
func installedExe() string { return filepath.Join(installDir(), "remo-panel.exe") }

func winLogPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".remo-panel", "remo-panel.log")
}

// launchedAsInstaller reports a double-click on the downloaded exe: no
// arguments, and not the installed copy (which autostart runs with -log).
func launchedAsInstaller() bool {
	if len(os.Args) > 1 {
		return false
	}
	self, err := os.Executable()
	if err != nil {
		return false
	}
	return !strings.EqualFold(filepath.Clean(self), filepath.Clean(installedExe()))
}

func runInstall(quiet bool) int {
	port, err := doInstall()
	if err != nil {
		report(quiet, true, "インストールに失敗しました。\n\n"+err.Error())
		return 1
	}
	url := fmt.Sprintf("http://localhost:%d/", port)
	if !quiet {
		report(false, false, "インストールしました。\n\n"+
			"ログオン時に自動で起動します。ブラウザで "+url+" を開くので、"+
			"右上の「設定」からアクセストークンを登録してください。\n\n"+
			"アンインストールは「設定」→「アプリ」→「インストールされているアプリ」から行えます。")
		_ = exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
	}
	return 0
}

func doInstall() (int, error) {
	self, err := os.Executable()
	if err != nil {
		return 0, err
	}
	target := installedExe()

	// Replace a running copy, and drop the old installer's scheduled task so
	// two copies do not fight over the port at the next logon.
	stopOthers()
	_ = run("schtasks", "/Delete", "/TN", legacyTask, "/F")

	if err := os.MkdirAll(installDir(), 0o755); err != nil {
		return 0, err
	}
	if !strings.EqualFold(filepath.Clean(self), filepath.Clean(target)) {
		if err := copyExe(self, target); err != nil {
			return 0, fmt.Errorf("%s にコピーできません: %w", target, err)
		}
	}

	logPath := winLogPath()
	command := fmt.Sprintf(`"%s" -log "%s"`, target, logPath)
	if err := run("reg", "add", runKey, "/v", runValue, "/t", "REG_SZ", "/d", command, "/f"); err != nil {
		return 0, fmt.Errorf("自動起動を登録できません: %w", err)
	}
	// Per-user entry in 設定 → アプリ, so it can be removed like any app.
	size := "0"
	if fi, err := os.Stat(target); err == nil {
		size = strconv.FormatInt(fi.Size()/1024, 10)
	}
	for _, v := range [][3]string{
		{"DisplayName", "REG_SZ", appTitle},
		{"DisplayVersion", "REG_SZ", strings.TrimPrefix(version, "v")},
		{"Publisher", "REG_SZ", "kmr-gks"},
		{"DisplayIcon", "REG_SZ", target},
		{"InstallLocation", "REG_SZ", installDir()},
		{"UninstallString", "REG_SZ", fmt.Sprintf(`"%s" -uninstall`, target)},
		{"QuietUninstallString", "REG_SZ", fmt.Sprintf(`"%s" -uninstall -quiet`, target)},
		{"NoModify", "REG_DWORD", "1"},
		{"NoRepair", "REG_DWORD", "1"},
		{"EstimatedSize", "REG_DWORD", size},
	} {
		if err := run("reg", "add", uninstallKey, "/v", v[0], "/t", v[1], "/d", v[2], "/f"); err != nil {
			return 0, fmt.Errorf("アンインストール情報を登録できません: %w", err)
		}
	}

	cmd := exec.Command(target, "-log", logPath)
	cmd.Dir = installDir()
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: 0x00000008 | syscall.CREATE_NEW_PROCESS_GROUP, // DETACHED_PROCESS
	}
	if err := cmd.Start(); err != nil {
		return 0, fmt.Errorf("起動できません: %w", err)
	}
	_ = cmd.Process.Release()

	port := configuredPort()
	if !waitListening(port, 10*time.Second) {
		return 0, fmt.Errorf("起動を確認できませんでした（ポート %d）。ログを確認してください: %s", port, logPath)
	}
	return port, nil
}

func runUninstall(quiet bool) int {
	if !quiet && messageBox(appTitle+" のアンインストール",
		"Remo Panel をアンインストールしますか？\n\n設定（アクセストークンや学習した信号）は残します。",
		mbYesNo|mbIconQuestion) != idYes {
		return 0
	}
	stopOthers()
	_ = run("reg", "delete", runKey, "/v", runValue, "/f")
	_ = run("reg", "delete", uninstallKey, "/f")
	_ = run("schtasks", "/Delete", "/TN", legacyTask, "/F")

	if err := removeInstallDir(); err != nil {
		report(quiet, true, "アンインストールしましたが、フォルダを削除できませんでした。\n\n"+err.Error())
		return 1
	}
	if !quiet {
		report(false, false, "アンインストールしました。\n\n設定は "+filepath.Dir(winLogPath())+" に残っています。")
	}
	return 0
}

// removeInstallDir deletes the install folder. When that folder holds this
// very exe (uninstalling from 設定 → アプリ), Windows will not delete a running
// image, so a detached cmd finishes the job a moment after we exit.
func removeInstallDir() error {
	self, _ := os.Executable()
	dir := installDir()
	if !strings.HasPrefix(strings.ToLower(filepath.Clean(self)), strings.ToLower(filepath.Clean(dir))+`\`) {
		return os.RemoveAll(dir)
	}
	// cmd.exe parses its own command line and does not understand the
	// escaped quoting exec.Command would apply, so hand it the line verbatim.
	// Run it from %TEMP%: a working directory inside the folder would keep
	// rmdir from removing it.
	cmd := exec.Command("cmd.exe")
	cmd.Dir = os.TempDir()
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CmdLine:       fmt.Sprintf(`cmd.exe /C ping -n 3 127.0.0.1 >nul & rmdir /S /Q "%s"`, dir),
		HideWindow:    true,
		CreationFlags: 0x00000008, // DETACHED_PROCESS
	}
	return cmd.Start()
}

// stopOthers ends every remo-panel.exe except this process, which may itself
// be named remo-panel.exe.
func stopOthers() {
	_ = run("taskkill", "/F", "/IM", "remo-panel.exe", "/FI", fmt.Sprintf("PID ne %d", os.Getpid()))
	// taskkill returns before the image file is released.
	time.Sleep(500 * time.Millisecond)
}

// copyExe writes beside the target and renames over it, retrying while a
// just-killed process still holds the old file.
func copyExe(src, dst string) error {
	tmp := dst + ".new"
	var err error
	for i := 0; i < 10; i++ {
		if err = copyFile(src, tmp); err == nil {
			if err = os.Rename(tmp, dst); err == nil {
				return nil
			}
		}
		time.Sleep(300 * time.Millisecond)
	}
	_ = os.Remove(tmp)
	return err
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func configuredPort() int {
	if p, err := defaultConfigPath(); err == nil {
		if cfg, err := LoadConfig(p); err == nil && cfg.Snapshot().Port != 0 {
			return cfg.Snapshot().Port
		}
	}
	return 8080
}

func waitListening(port int, timeout time.Duration) bool {
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if c, err := net.DialTimeout("tcp", addr, 500*time.Millisecond); err == nil {
			c.Close()
			return true
		}
		time.Sleep(250 * time.Millisecond)
	}
	return false
}

// run executes a Windows tool without flashing a console window.
func run(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000} // CREATE_NO_WINDOW
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			return err
		}
		return errors.New(msg)
	}
	return nil
}

// report shows a message box, or with -quiet writes to stderr instead (the
// release exe is a GUI-subsystem build, so there is usually no console).
func report(quiet, isErr bool, msg string) {
	if quiet {
		if isErr {
			fmt.Fprintln(os.Stderr, msg)
		}
		return
	}
	flags := uint32(mbIconInformation)
	if isErr {
		flags = mbIconError
	}
	messageBox(appTitle, msg, flags)
}

const (
	mbYesNo           = 0x04
	mbIconError       = 0x10
	mbIconQuestion    = 0x20
	mbIconInformation = 0x40
	idYes             = 6
)

var procMessageBoxW = syscall.NewLazyDLL("user32.dll").NewProc("MessageBoxW")

func messageBox(title, text string, flags uint32) int {
	t, _ := syscall.UTF16PtrFromString(text)
	c, _ := syscall.UTF16PtrFromString(title)
	r, _, _ := procMessageBoxW.Call(0, uintptr(unsafe.Pointer(t)), uintptr(unsafe.Pointer(c)), uintptr(flags))
	return int(r)
}
