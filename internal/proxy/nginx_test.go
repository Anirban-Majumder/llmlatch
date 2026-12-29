package proxy

import (
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Anirban-Majumder/llmlatch/internal/config"
)

// behindNginx puts a real Nginx with the shipped packaging/nginx.conf in front.
func behindNginx(t *testing.T, e env) env {
	t.Helper()
	bin, err := exec.LookPath("nginx")
	if err != nil {
		bin = "/usr/sbin/nginx"
		if _, err := os.Stat(bin); err != nil {
			if os.Getenv("LLMLATCH_NEED_NGINX") != "" {
				t.Fatal("nginx is not installed")
			}
			t.Skip("nginx is not installed")
		}
	}
	dir := t.TempDir()
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	shipped, err := os.ReadFile("../../packaging/nginx.conf")
	if err != nil {
		t.Fatal(err)
	}
	snippet := strings.NewReplacer("http://127.0.0.1:8484", e.url, "/ollama/", "/openai/").Replace(string(shipped))
	if !strings.Contains(snippet, e.url) || !strings.Contains(snippet, "/openai/") {
		t.Fatal("packaging/nginx.conf has changed; update this test")
	}
	write("llmlatch.conf", snippet)
	if out, err := exec.Command("openssl", "req", "-x509", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:prime256v1",
		"-nodes", "-days", "1", "-subj", "/CN=test", "-keyout", filepath.Join(dir, "key.pem"), "-out", filepath.Join(dir, "cert.pem")).CombinedOutput(); err != nil {
		t.Fatalf("openssl: %v %s", err, out)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	write("nginx.conf", fmt.Sprintf(`
daemon off; worker_processes 1; pid nginx.pid; error_log error.log;
events {}
http {
    access_log off;
    client_body_temp_path body; proxy_temp_path proxy;
    fastcgi_temp_path fastcgi; uwsgi_temp_path uwsgi; scgi_temp_path scgi;
    server {
        listen %s ssl;
        ssl_certificate cert.pem; ssl_certificate_key key.pem;
        include llmlatch.conf;
        location / { return 404; }
    }
}`, addr))
	cmd := exec.Command(bin, "-p", dir, "-c", "nginx.conf", "-e", "error.log")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cmd.Process.Signal(os.Interrupt)
		cmd.Wait()
	})
	for range 100 {
		if c, err := net.Dial("tcp", addr); err == nil {
			c.Close()
			return env{e.issuer, "https://" + addr, &http.Client{Timeout: 10 * time.Second,
				Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}}
		}
		time.Sleep(50 * time.Millisecond)
	}
	log, _ := os.ReadFile(filepath.Join(dir, "error.log"))
	t.Fatalf("nginx did not start: %s", log)
	return env{}
}

func TestNginx(t *testing.T) {
	e := behindNginx(t, newEnv(t, nil, func(c *config.Config) { c.OnDeny = config.Deny444 }))
	big := strings.Repeat("x", 900_000)
	for name, headers := range map[string][]string{
		"nothing": {}, "API key": {"X-Api-Key", "sk-example"}, "forged": bearer(e.forged(t)), "wrong app": bearer(e.token(t, "three")),
	} {
		for _, body := range []string{"{}", big} {
			if status, _ := e.send(t, "POST", chat, body, headers...); status != 0 {
				t.Errorf("%s: got a response: %d", name, status)
			}
		}
	}
	tok := e.token(t, "one")
	for _, headers := range [][]string{bearer(tok), {"X-Goog-Api-Key", tok}, {"X-Api-Key", tok}} {
		if status, body := e.send(t, "POST", chat, big, headers...); status != 200 || body != `{"ok":true}` {
			t.Errorf("%s: %d %s", headers[0], status, body)
		}
	}
	// Our own callers still get readable errors.
	if status, body := e.send(t, "POST", "/openai/v1/files", "{}", bearer(tok)...); status != 404 || !strings.Contains(body, "llmlatch") {
		t.Errorf("unshared endpoint: %d %s", status, body)
	}
	if status, _ := e.send(t, "GET", "/", ""); status != 404 {
		t.Errorf("other locations changed: %d", status)
	}
}

func TestNginxStreams(t *testing.T) {
	release, gone := make(chan struct{}), make(chan struct{})
	e := behindNginx(t, newEnv(t, streamer(release, gone), func(c *config.Config) { c.OnDeny = config.Deny444 }))
	checkStreaming(t, e.client, e.url+chat, e.token(t, "one"), release, gone)
}
