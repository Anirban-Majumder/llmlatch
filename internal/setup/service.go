package setup

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
)

// The background service belongs to the current user: a systemd user unit on
// Linux, a launchd agent on macOS. Neither needs root.

const label = "llmlatch"

// Service installs, removes or shows the background service.
func Service(action, configFile string, out io.Writer) error {
	var m manager
	switch runtime.GOOS {
	case "linux":
		if _, err := exec.LookPath("systemctl"); err != nil {
			return errors.New("this needs systemd; run \"llmlatch serve\" from your own service manager instead")
		}
		m = systemd{}
	case "darwin":
		m = launchd{}
	default:
		return fmt.Errorf("background service is not supported on %s; use Docker, or run \"llmlatch serve\" at startup", runtime.GOOS)
	}
	switch action {
	case "install":
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		if exe, err = filepath.EvalSymlinks(exe); err != nil {
			return err
		}
		if configFile, err = filepath.Abs(configFile); err != nil {
			return err
		}
		if err := m.install(exe, configFile); err != nil {
			return err
		}
		fmt.Fprintf(out, "llmlatch is running in the background.\nLogs: %s\n", m.logs())
		return nil
	case "uninstall":
		if err := m.uninstall(); err != nil {
			return err
		}
		fmt.Fprintln(out, "Removed the background service. Your config is still there.")
		return nil
	case "status":
		return m.status(out)
	}
	return errors.New("usage: llmlatch service install | uninstall | status")
}

type manager interface {
	install(exe, configFile string) error
	uninstall() error
	status(io.Writer) error
	logs() string
}

func run(name string, args ...string) error {
	if b, err := exec.Command(name, args...).CombinedOutput(); err != nil {
		return fmt.Errorf("%s %s: %w\n%s", name, strings.Join(args, " "), err, bytes.TrimSpace(b))
	}
	return nil
}

type systemd struct{}

func (systemd) file() (string, error) {
	dir, err := os.UserConfigDir()
	return filepath.Join(dir, "systemd", "user", label+".service"), err
}

func unit(exe, configFile string) string {
	// systemd expands % and $ and splits on spaces.
	q := func(s string) string {
		return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`, `$`, `$$`).Replace(s) + `"`
	}
	return `[Unit]
Description=llmlatch, shares local LLM servers with your apps

[Service]
ExecStart=` + q(exe) + ` serve --config ` + q(configFile) + `
Restart=always
RestartSec=5
NoNewPrivileges=yes
LockPersonality=yes
MemoryDenyWriteExecute=yes
RestrictRealtime=yes
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX
SystemCallArchitectures=native
UMask=0077

[Install]
WantedBy=default.target
`
}

func (s systemd) install(exe, configFile string) error {
	file, err := s.file()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(file, []byte(unit(exe, configFile)), 0o644); err != nil {
		return err
	}
	for _, args := range [][]string{{"daemon-reload"}, {"enable", label}, {"restart", label}} {
		if err := run("systemctl", append([]string{"--user"}, args...)...); err != nil {
			return err
		}
	}
	// Without lingering, user services stop at logout and don't start at boot.
	if u, err := user.Current(); err == nil {
		if err := run("loginctl", "enable-linger", u.Username); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: it will stop when you log out. To fix that: sudo loginctl enable-linger %s\n", u.Username)
		}
	}
	return nil
}

func (s systemd) uninstall() error {
	file, err := s.file()
	if err != nil {
		return err
	}
	if err := run("systemctl", "--user", "disable", "--now", label); err != nil {
		return err
	}
	if err := os.Remove(file); err != nil {
		return err
	}
	return run("systemctl", "--user", "daemon-reload")
}

func (systemd) status(out io.Writer) error {
	b, _ := exec.Command("systemctl", "--user", "status", label, "--no-pager").CombinedOutput()
	_, err := out.Write(b)
	return err
}

func (systemd) logs() string { return "journalctl --user -u " + label + " -f" }

type launchd struct{}

func (launchd) paths() (plist, log string, err error) {
	home, err := os.UserHomeDir()
	return filepath.Join(home, "Library", "LaunchAgents", label+".plist"),
		filepath.Join(home, "Library", "Logs", label+".log"), err
}

func plist(exe, configFile, log string) string {
	q := func(s string) string {
		var b strings.Builder
		xml.EscapeText(&b, []byte(s))
		return "<string>" + b.String() + "</string>"
	}
	return `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>` + q(label) + `
	<key>ProgramArguments</key>
	<array>` + q(exe) + q("serve") + q("--config") + q(configFile) + `</array>
	<key>RunAtLoad</key><true/>
	<key>KeepAlive</key><true/>
	<key>StandardOutPath</key>` + q(log) + `
	<key>StandardErrorPath</key>` + q(log) + `
</dict>
</plist>
`
}

func domain() string { return fmt.Sprintf("gui/%d", os.Getuid()) }

func (l launchd) install(exe, configFile string) error {
	file, log, err := l.paths()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(file, []byte(plist(exe, configFile, log)), 0o644); err != nil {
		return err
	}
	run("launchctl", "bootout", domain()+"/"+label) // fails when it is not running yet
	return run("launchctl", "bootstrap", domain(), file)
}

func (l launchd) uninstall() error {
	file, _, err := l.paths()
	if err != nil {
		return err
	}
	if err := run("launchctl", "bootout", domain()+"/"+label); err != nil {
		return err
	}
	return os.Remove(file)
}

func (launchd) status(out io.Writer) error {
	b, _ := exec.Command("launchctl", "print", domain()+"/"+label).CombinedOutput()
	_, err := out.Write(b)
	return err
}

func (l launchd) logs() string {
	_, log, _ := l.paths()
	return "tail -f " + log
}
