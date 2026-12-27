//go:build windows

package main

import (
	"context"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"fyne.io/systray"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const runKey = `Software\Microsoft\Windows\CurrentVersion\Run`

var procMessageBoxW = user32.NewProc("MessageBoxW")

func setupLogging(cfgPath string) {
	dir := filepath.Dir(cfgPath)
	os.MkdirAll(dir, 0o700)
	p := filepath.Join(dir, "kite.log")
	if st, err := os.Stat(p); err == nil && st.Size() > 2<<20 {
		os.Rename(p, p+".old")
	}
	if f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
		log.SetOutput(f)
	}
}

func showError(msg string) {
	t, _ := windows.UTF16PtrFromString("kite")
	m, _ := windows.UTF16PtrFromString(msg)
	procMessageBoxW.Call(0, uintptr(unsafePtr(m)), uintptr(unsafePtr(t)), 0x10)
}

func dashboardURL(cfg *Config) string {
	for _, l := range cfg.Listen {
		if strings.HasPrefix(l, "127.0.0.1:") {
			return "http://" + l + "/"
		}
	}
	return "http://127.0.0.1:8130/"
}

// alreadyRunning: a second launch just opens the dashboard of the running copy.
func alreadyRunning(addr string) bool {
	c := &http.Client{Timeout: 2 * time.Second}
	resp, err := c.Get("http://" + addr + "/healthz")
	if err != nil {
		return false
	}
	resp.Body.Close()
	openDashboard("http://" + addr + "/")
	return true
}

func openDashboard(u string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// Edge in app mode looks like a normal app window; fall back to the default browser.
	if err := command(ctx, "cmd", "/c", "start", "", "msedge", "--app="+u, "--window-size=1280,860").Run(); err != nil {
		command(ctx, "rundll32", "url.dll,FileProtocolHandler", u).Run()
	}
}

func installedPath() string { return filepath.Join(os.Getenv("LOCALAPPDATA"), "kite", "kite.exe") }

// ensureInstalled copies a freshly downloaded kite.exe to %LOCALAPPDATA%\kite and starts that copy.
// It returns true if this process should exit.
func ensureInstalled(open bool) bool {
	self, err := os.Executable()
	if err != nil {
		return false
	}
	dst := installedPath()
	if strings.EqualFold(filepath.Clean(self), filepath.Clean(dst)) {
		return false
	}
	os.MkdirAll(filepath.Dir(dst), 0o700)
	in, err := os.Open(self)
	if err != nil {
		return false
	}
	defer in.Close()
	tmp := dst + ".new"
	out, err := os.Create(tmp)
	if err != nil {
		return false
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return false
	}
	out.Close()
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return false
	}
	setAutostart(true)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	args := []string{"/c", "start", "", dst}
	if open {
		args = append(args, "open")
	}
	return command(ctx, "cmd", args...).Run() == nil
}

// beforeServe runs before any port is bound. First run: autostart + firewall rule. Returns true to exit
// (a downloaded copy installed itself and started the installed copy).
func beforeServe(cfg *Config, created bool) bool {
	if created {
		setAutostart(true)
		allowFirewall()
		openOnStart = true
	}
	return ensureInstalled(openOnStart)
}

func autostartOn() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	_, _, err = k.GetStringValue("kite")
	return err == nil
}

func setAutostart(on bool) {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return
	}
	defer k.Close()
	if on {
		k.SetStringValue("kite", `"`+installedPath()+`"`)
	} else {
		k.DeleteValue("kite")
	}
}

// allowFirewall asks for admin once and lets other tailnet devices (100.64.0.0/10 only) reach port 8130.
func allowFirewall() {
	ps := `Remove-NetFirewallRule -DisplayName 'kite (tailnet)' -ErrorAction SilentlyContinue; ` +
		`New-NetFirewallRule -DisplayName 'kite (tailnet)' -Direction Inbound -Action Allow -Protocol TCP -LocalPort 8130 -RemoteAddress 100.64.0.0/10 -Profile Any`
	verb, _ := windows.UTF16PtrFromString("runas")
	exe, _ := windows.UTF16PtrFromString("powershell.exe")
	args, _ := windows.UTF16PtrFromString(`-NoProfile -WindowStyle Hidden -Command "` + ps + `"`)
	windows.ShellExecute(0, verb, exe, args, nil, windows.SW_HIDE)
}

func runApp(ctx context.Context, srv *Server, cfgPath string) {
	cfg := srv.cfg
	if openOnStart {
		go func() { time.Sleep(time.Second); openDashboard(dashboardURL(cfg)) }()
	}
	_, ico := kiteIcon(32)
	systray.Run(func() {
		systray.SetIcon(ico)
		systray.SetTitle("kite")
		systray.SetTooltip("kite — " + cfg.Name)
		mOpen := systray.AddMenuItem("Open dashboard", "")
		mPair := systray.AddMenuItem("Pair phone…", "Show the QR code for the Android app")
		systray.AddSeparator()
		mWid := systray.AddMenuItemCheckbox("Bluetooth battery widget", "Shows Bluetooth batteries on the desktop", !cfg.widget().Off)
		widget := newDesktopWidget(srv, func(on bool) {
			if on {
				mWid.Check()
			} else {
				mWid.Uncheck()
			}
		})
		go widget.run()
		mAuto := systray.AddMenuItemCheckbox("Start with Windows", "", autostartOn())
		mFW := systray.AddMenuItem("Allow phone through firewall", "Adds a Windows Firewall rule for the tailnet (asks for admin)")
		mDir := systray.AddMenuItem("Open settings folder", "")
		systray.AddSeparator()
		mQuit := systray.AddMenuItem("Quit kite", "")
		systray.SetOnTapped(func() { openDashboard(dashboardURL(cfg)) })
		go func() {
			for {
				select {
				case <-mOpen.ClickedCh:
					openDashboard(dashboardURL(cfg))
				case <-mPair.ClickedCh:
					openDashboard(dashboardURL(cfg) + "#pair")
				case <-mWid.ClickedCh:
					widget.setOn(!mWid.Checked())
				case <-mAuto.ClickedCh:
					if mAuto.Checked() {
						setAutostart(false)
						mAuto.Uncheck()
					} else {
						setAutostart(true)
						mAuto.Check()
					}
				case <-mFW.ClickedCh:
					allowFirewall()
				case <-mDir.ClickedCh:
					c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					command(c, "explorer", filepath.Dir(cfgPath)).Run()
					cancel()
				case <-mQuit.ClickedCh:
					systray.Quit()
					return
				}
			}
		}()
	}, func() {})
}
