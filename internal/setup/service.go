package setup

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/Anirban-Majumder/llmlatch/internal/config"
)

// The background service belongs to the current user: a systemd user unit on
// Linux, a launchd agent on macOS. Neither needs root.

const label = "llmlatch"

// Supported reports why there is no background service here, or nil.
func Supported() error {
	switch runtime.GOOS {
	case "linux":
		if _, err := exec.LookPath("systemctl"); err != nil {
			return errors.New("this needs systemd; run \"llmlatch serve\" from your own service manager instead")
		}
		return nil
	case "darwin":
		return nil
	}
	return fmt.Errorf("there is no background service for %s yet; use Docker, or run \"llmlatch serve\" at startup", runtime.GOOS)
}

// Service installs, removes or shows the background service.
func Service(action, configFile string, out io.Writer) error {
	if err := Supported(); err != nil {
		return err
	}
	var m manager = systemd{}
	if runtime.GOOS == "darwin" {
		m = launchd{}
	}
	switch action {
	case "install":
		if err := install(m, configFile); err != nil {
			return err
		}
		fmt.Fprintf(out, "llmlatch is running in the background, and starts again %s.\nLogs: %s\n", m.starts(), m.logs())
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

// install also updates and restarts a running service. It only reports success
// once llmlatch really answers.
func install(m manager, configFile string) error {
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
	cfg, err := config.Load(configFile)
	if err != nil {
		return err
	}
	for _, s := range cfg.Services {
		if s.KeyEnv != "" {
			return fmt.Errorf("service %s: the background service cannot see the variable %s; save the key in a file and use key_file", s.Name, s.KeyEnv)
		}
		if _, err := s.Key(); err != nil {
			return err
		}
	}
	if err := m.stop(); err != nil {
		return err
	}
	l, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return fmt.Errorf("another program is using %s; stop it, or change listen in the config", cfg.Listen)
	}
	l.Close()
	if err := m.start(exe, configFile); err != nil {
		return err
	}
	if !answers(cfg.Listen, 25*time.Second) {
		return fmt.Errorf("it was installed, but does not start. The end of its log:\n\n%s\n\nMore: %s", m.recent(), m.logs())
	}
	return nil
}

func answers(address string, limit time.Duration) bool {
	host, port, _ := net.SplitHostPort(address)
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	for end := time.Now().Add(limit); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		if c, err := net.DialTimeout("tcp", net.JoinHostPort(host, port), time.Second); err == nil {
			c.Close()
			return true
		}
	}
	return false
}

type manager interface {
	stop() error
	start(exe, configFile string) error
	uninstall() error
	status(io.Writer) error
	starts() string // when it starts by itself
	logs() string   // the command that shows the log
	recent() string // the end of the log
}

func run(name string, args ...string) error {
	if b, err := exec.Command(name, args...).CombinedOutput(); err != nil {
		hint := ""
		if name == "systemctl" && bytes.Contains(b, []byte("bus")) {
			hint = "\nLog in as this user directly, not through su or sudo, and try again."
		}
		return fmt.Errorf("%s %s: %w\n%s%s", name, strings.Join(args, " "), err, bytes.TrimSpace(b), hint)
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

func (systemd) stop() error {
	exec.Command("systemctl", "--user", "stop", label).Run() // fails when it was never installed
	return nil
}

func (s systemd) start(exe, configFile string) error {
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

func (systemd) starts() string { return "when this machine does" }

func (systemd) logs() string { return "journalctl --user -u " + label + " -f" }

func (systemd) recent() string {
	b, _ := exec.Command("journalctl", "--user", "-u", label, "-n", "8", "-o", "cat", "--no-pager").CombinedOutput()
	return string(bytes.TrimSpace(b))
}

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

// stop also waits for the old process to go. launchd refuses to start a job
// whose previous run is still finishing its last requests.
func (launchd) stop() error {
	job := domain() + "/" + label
	exec.Command("launchctl", "bootout", job).Run() // fails when it is not running
	for range 400 {
		if exec.Command("launchctl", "print", job).Run() != nil {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("the running llmlatch does not stop; try again in a minute")
}

func (l launchd) start(exe, configFile string) error {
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
	if err := run("launchctl", "bootstrap", domain(), file); err != nil {
		return fmt.Errorf("%w\nmacOS only starts it for a user who is logged in on the Mac's own screen", err)
	}
	return nil
}

func (l launchd) uninstall() error {
	file, _, err := l.paths()
	if err != nil {
		return err
	}
	if err := l.stop(); err != nil {
		return err
	}
	return os.Remove(file)
}

func (launchd) status(out io.Writer) error {
	b, _ := exec.Command("launchctl", "print", domain()+"/"+label).CombinedOutput()
	_, err := out.Write(b)
	return err
}

func (launchd) starts() string { return "when you log in" }

func (l launchd) recent() string {
	_, log, _ := l.paths()
	b, _ := exec.Command("tail", "-n", "8", log).CombinedOutput()
	return string(bytes.TrimSpace(b))
}

func (l launchd) logs() string {
	_, log, _ := l.paths()
	return "tail -f " + log
}
