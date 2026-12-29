package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Anirban-Majumder/llmlatch/internal/identity"
)

func TestCommandsRefuseStrayArguments(t *testing.T) {
	for _, args := range []string{"check other.yaml", "serve other.yaml", "where x", "service status x", "nonsense"} {
		if err := run(t.Context(), strings.Fields(args)); err == nil {
			t.Errorf("%s: no error", args)
		}
	}
}

// startServe runs the real command and returns its address and a way to stop it.
func startServe(t *testing.T, upstream string) (url, token string, stop func() error) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := l.Addr().String()
	l.Close()
	secret, public, err := identity.GenerateKey("app")
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "config.yaml")
	os.WriteFile(file, fmt.Appendf(nil, "listen: %s\naudience: a\napps: [{name: app, public_key: %q}]\nservices: [{name: llm, type: openai, upstream: %q}]\n", address, public, upstream), 0o600)
	ctx, cancel := context.WithCancel(t.Context())
	result := make(chan error, 1)
	go func() { result <- serve(ctx, file) }()
	for range 100 {
		if c, err := net.Dial("tcp", address); err == nil {
			c.Close()
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	token, err = identity.SignToken(secret, "a", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	return "http://" + address, token, func() error { cancel(); return <-result }
}

func TestServe(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-release
		io.WriteString(w, "done")
	}))
	defer upstream.Close()
	url, token, stop := startServe(t, upstream.URL)

	conn, err := net.Dial("tcp", strings.TrimPrefix(url, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprint(conn, "OPTIONS * HTTP/1.1\r\nHost: x\r\n\r\n")
	conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	if b, _ := io.ReadAll(conn); len(b) > 0 {
		t.Errorf("a stranger's OPTIONS got an answer: %s", b)
	}

	// Stopping lets a running request finish, and is not an error.
	answer := make(chan string)
	go func() {
		req, _ := http.NewRequest("POST", url+"/llm/v1/chat/completions", strings.NewReader("{}"))
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			answer <- err.Error()
			return
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		answer <- string(b)
	}()
	<-entered
	time.AfterFunc(200*time.Millisecond, func() { close(release) })
	if err := stop(); err != nil {
		t.Error(err)
	}
	if got := <-answer; got != "done" {
		t.Errorf("the running request got %q", got)
	}
}
