package proxy

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/Anirban-Majumder/llmlatch/internal/config"
	"github.com/Anirban-Majumder/llmlatch/internal/identity"
	"github.com/Anirban-Majumder/llmlatch/internal/testissuer"
)

const (
	audience = "https://llm.example.com"
	chat     = "/openai/v1/chat/completions"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

type env struct {
	issuer, url string
	client      *http.Client
}

// newEnv runs llmlatch in front of a stand-in LLM server, shared once as every
// type of service.
func newEnv(t *testing.T, upstream http.HandlerFunc, change func(*config.Config)) env {
	t.Helper()
	if upstream == nil {
		upstream = func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, `{"ok":true}`) }
	}
	up := httptest.NewServer(upstream)
	t.Cleanup(up.Close)
	t.Setenv("LLMLATCH_TEST_KEY", "upstream-secret")

	issuer := testissuer.New(t)
	app := func(name string) config.App {
		return config.App{Name: name, OIDC: &config.OIDC{Issuer: issuer, Claims: map[string]config.Values{"app": {name}}}}
	}
	service := func(kind string) config.Service {
		return config.Service{Name: kind, Type: kind, Path: "/" + kind, Upstream: up.URL + "/base", KeyEnv: "LLMLATCH_TEST_KEY"}
	}
	custom := service("custom")
	custom.Allow = []string{"POST /run", "GET /files/*"}
	cfg := &config.Config{
		Listen: "127.0.0.1:1", Audience: audience, OnDeny: config.DenyClose,
		Apps:     []config.App{app("one"), app("two")},
		Services: []config.Service{service("openai"), service("ollama"), service("anthropic"), service("gemini"), custom},
		Limits:   config.Limits{MaxBodyMB: 1},
	}
	if change != nil {
		change(cfg)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	v, err := identity.New(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := v.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	h, err := New(cfg, v)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return env{issuer, srv.URL, &http.Client{Timeout: 20 * time.Second}}
}

func (e env) token(t *testing.T, app string) string {
	return testissuer.Sign(t, jwt.SigningMethodRS256, testissuer.Key, "k1", testissuer.Claims(e.issuer, audience, jwt.MapClaims{"app": app}))
}

func (e env) forged(t *testing.T) string {
	return testissuer.Sign(t, jwt.SigningMethodRS256, testissuer.Stranger, "k1", testissuer.Claims(e.issuer, audience, jwt.MapClaims{"app": "one"}))
}

// send returns status 0 when the connection was closed without a response.
func (e env) send(t *testing.T, method, path, body string, headers ...string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, e.url+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	res, err := e.client.Do(req)
	if err != nil {
		if os.IsTimeout(err) {
			t.Fatalf("%s %s: left hanging: %v", method, path, err)
		}
		return 0, ""
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func bearer(token string) []string { return []string{"Authorization", "Bearer " + token} }

func TestStrangersGetNoResponse(t *testing.T) {
	for onDeny, want := range map[string]int{config.DenyClose: 0, config.Deny444: 444} {
		var reached sync.Map
		e := newEnv(t, func(w http.ResponseWriter, r *http.Request) { reached.Store(r.URL.Path, true) }, func(c *config.Config) { c.OnDeny = onDeny })
		for name, headers := range map[string][]string{
			"nothing":   {},
			"API key":   {"X-Goog-Api-Key", "AIzaSyExample"},
			"forged":    bearer(e.forged(t)),
			"wrong app": bearer(e.token(t, "three")),
		} {
			for _, path := range []string{chat, "/", "/healthz", "/openai/v1/models"} {
				if status, body := e.send(t, "POST", path, "{}", headers...); status != want || body != "" {
					t.Errorf("%s, %s %s: got %d %q", onDeny, name, path, status, body)
				}
			}
		}
		reached.Range(func(path, _ any) bool { t.Errorf("%v reached the LLM server", path); return true })
		if status, _ := e.send(t, "POST", chat, "{}", bearer(e.token(t, "one"))...); status != 200 {
			t.Errorf("%s: valid token got %d", onDeny, status)
		}
	}
}

func TestTokenInAnySDKHeader(t *testing.T) {
	e := newEnv(t, nil, nil)
	tok := e.token(t, "one")
	for _, headers := range [][]string{
		bearer(tok), {"Authorization", "bearer " + tok}, {"X-Api-Key", tok}, {"X-Goog-Api-Key", tok},
		{"X-Api-Key", "unused", "Authorization", "Bearer " + tok},
	} {
		if status, _ := e.send(t, "POST", chat, "{}", headers...); status != 200 {
			t.Errorf("%s: got %d", headers[0], status)
		}
	}
}

func TestOnlySharedEndpoints(t *testing.T) {
	var got []string
	e := newEnv(t, func(w http.ResponseWriter, r *http.Request) { got = append(got, r.Method+" "+r.URL.RequestURI()) }, nil)
	tok := bearer(e.token(t, "one"))
	for _, tc := range []struct {
		request string
		want    int
		reaches string
	}{
		{"POST /openai/v1/chat/completions?x=1", 200, "/base/v1/chat/completions"},
		{"GET /openai/v1/models", 200, "/base/v1/models"},
		{"GET /openai/v1/files", 404, ""},
		{"DELETE /openai/v1/models", 405, ""},
		{"POST /ollama/api/chat", 200, "/base/api/chat"},
		{"POST /ollama/v1/messages", 200, "/base/v1/messages"},
		{"POST /ollama/api/pull", 404, ""},
		{"DELETE /ollama/api/delete", 404, ""},
		{"POST /ollama/api/create", 404, ""},
		{"POST /anthropic/v1/messages?beta=true&x=1", 200, "/base/v1/messages?beta=true"},
		{"POST /gemini/v1beta/models/gemini-3:streamGenerateContent?alt=sse&key=x", 200, "/base/v1beta/models/gemini-3:streamGenerateContent?alt=sse"},
		{"POST /gemini/v1/models/gemini-3:generateContent", 200, "/base/v1/models/gemini-3:generateContent"},
		{"POST /gemini/v1beta/models/gemini-3:batchGenerateContent", 404, ""},
		{"POST /gemini/v1beta/models/openai/gpt:generateContent", 404, ""},
		{"POST /gemini/v1beta/models/openai%2Fgpt:generateContent", 404, ""},
		{"GET /gemini/v1beta/models/gemini-3:generateContent", 405, ""},
		{"POST /gemini/v1beta/files", 404, ""},
		{"POST /custom/run?a=b", 200, "/base/run?a=b"},
		{"GET /custom/files/a/b.txt", 200, "/base/files/a/b.txt"},
		{"GET /custom/files/../run", 404, ""},
		{"GET /custom/files/%2e%2e/admin", 404, ""},
		{"GET /custom/files/..%2fadmin", 404, ""},
		{"GET /custom/files/a%5c..%5cadmin", 404, ""},
		{"GET /custom/files//admin", 404, ""},
		{"POST /custom/other", 404, ""},
		{"POST /openai", 404, ""},
		{"POST /openaiv1/chat/completions", 404, ""},
		{"GET /", 404, ""},
	} {
		got = nil
		method, target, _ := strings.Cut(tc.request, " ")
		status, body := e.send(t, method, target, "{}", tok...)
		if status != tc.want {
			t.Errorf("%s: got %d %s, want %d", tc.request, status, body, tc.want)
		}
		want := ""
		if tc.reaches != "" {
			want = method + " " + tc.reaches
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%s: the LLM server saw %v, want %q", tc.request, got, want)
		}
	}
}

func TestServicesCanBeLimitedToApps(t *testing.T) {
	e := newEnv(t, nil, func(c *config.Config) { c.Services[0].Apps = []string{"two"} })
	if status, _ := e.send(t, "POST", chat, "{}", bearer(e.token(t, "one"))...); status != 404 {
		t.Errorf("app one: got %d", status)
	}
	if status, _ := e.send(t, "POST", chat, "{}", bearer(e.token(t, "two"))...); status != 200 {
		t.Errorf("app two: got %d", status)
	}
}

func TestModels(t *testing.T) {
	var seen string
	e := newEnv(t, func(w http.ResponseWriter, r *http.Request) { b, _ := io.ReadAll(r.Body); seen = string(b) }, func(c *config.Config) {
		for i := range 4 {
			c.Services[i].Models = []string{"llama3", "qwen*", "hf.co/me/*", "gemini-*"}
		}
	})
	tok := bearer(e.token(t, "one"))
	for body, want := range map[string]int{
		`{"model":"llama3"}`: 200,
		`{"model":"llama3:latest","x":[{"model":"other"}]}`:     200,
		`{"model":"qwen3:8b"}`:                                  200,
		`{"model":"hf.co/me/a/b"}`:                              200,
		`{"model":"llama3:70b"}`:                                403,
		`{"model":"hf.co/you/a"}`:                               403,
		`{"model":"xqwen"}`:                                     403,
		`{}`:                                                    400,
		`{"model":""}`:                                          400,
		`{"model":["llama3"]}`:                                  400,
		`{"model":"llama3","model":"other"}`:                    400,
		`{"model":"llama3","Model":"other"}`:                    400,
		`{"model":"llama3","\u006dodel":"other"}`:               400,
		`{"model":"llama3","fallbacks":["openai/gpt"]}`:         400,
		`{"model":"llama3","models":["openai/gpt"]}`:            400,
		`{"model":"llama3"} {"model":"other"}`:                  400,
		`{"model":"llama3"`:                                     400,
		`[{"model":"llama3"}]`:                                  400,
		"--x\r\nContent-Disposition: form-data; name=model\r\n": 400,
		``: 400,
	} {
		seen = "nothing"
		status, answer := e.send(t, "POST", "/ollama/api/chat", body, tok...)
		if status != want {
			t.Errorf("%s: got %d %s, want %d", body, status, answer, want)
		}
		if want == 200 && seen != body || want != 200 && seen != "nothing" {
			t.Errorf("%s: the LLM server saw %s", body, seen)
		}
	}
	for model, want := range map[string]int{"gemini-3": 200, "imagen-4": 403} {
		if status, _ := e.send(t, "POST", "/gemini/v1beta/models/"+model+":generateContent", "{}", tok...); status != want {
			t.Errorf("%s: got %d", model, status)
		}
	}
	if status, _ := e.send(t, "GET", "/ollama/api/tags", "", tok...); status != 200 {
		t.Errorf("listing models: got %d", status)
	}
}

func TestSwapsCredentialsAndFiltersHeaders(t *testing.T) {
	var seen http.Header
	e := newEnv(t, func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Clone()
		w.Header().Set("Set-Cookie", "a=b")
		w.Header().Set("X-Internal", "x")
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(429)
	}, func(c *config.Config) { c.Services[4].ForwardHeaders = []string{"X-Mine", "Authorization"} })
	tok := e.token(t, "one")
	for path, want := range map[string][2]string{
		chat:                     {"Authorization", "Bearer upstream-secret"},
		"/anthropic/v1/messages": {"X-Api-Key", "upstream-secret"},
		"/gemini/v1beta/models/gemini-3:generateContent": {"X-Goog-Api-Key", "upstream-secret"},
		"/custom/run": {"Authorization", "Bearer upstream-secret"},
	} {
		req, _ := http.NewRequest("POST", e.url+path, strings.NewReader("{}"))
		for k, v := range map[string]string{"X-Goog-Api-Key": tok, "Authorization": "Bearer " + tok, "X-Api-Key": tok, "X-Bf-Provider": "openai",
			"Cookie": "c=d", "X-Forwarded-For": "1.2.3.4", "X-Mine": "yes", "Anthropic-Version": "2023-06-01", "Content-Type": "application/json"} {
			req.Header.Set(k, v)
		}
		res, err := e.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if got := seen.Get(want[0]); got != want[1] {
			t.Errorf("%s: %s is %q", path, want[0], got)
		}
		all, _ := json.Marshal(seen)
		if strings.Contains(string(all), tok) {
			t.Errorf("%s: the caller's token reached the LLM server", path)
		}
		for _, h := range []string{"X-Bf-Provider", "Cookie", "X-Forwarded-For"} {
			if seen.Get(h) != "" {
				t.Errorf("%s: %s reached the LLM server", path, h)
			}
		}
		if (seen.Get("X-Mine") != "") != strings.HasPrefix(path, "/custom") || (seen.Get("Anthropic-Version") != "") != strings.HasPrefix(path, "/anthropic") {
			t.Errorf("%s: optional headers are wrong: %v", path, seen)
		}
		if res.StatusCode != 429 || res.Header.Get("Retry-After") != "7" || res.Header.Get("Set-Cookie") != "" || res.Header.Get("X-Internal") != "" {
			t.Errorf("%s: the caller got %d %v", path, res.StatusCode, res.Header)
		}
	}
}

func TestErrorsUseTheFormatOfTheAPI(t *testing.T) {
	e := newEnv(t, nil, func(c *config.Config) {
		for i := range 4 {
			c.Services[i].Models = []string{"allowed"}
		}
	})
	for path, find := range map[string]func(map[string]any) any{
		chat:                     func(m map[string]any) any { return m["error"].(map[string]any)["message"] },
		"/ollama/api/chat":       func(m map[string]any) any { return m["error"] },
		"/anthropic/v1/messages": func(m map[string]any) any { return m["error"].(map[string]any)["message"] },
		"/gemini/v1beta/models/x:generateContent": func(m map[string]any) any { return m["error"].(map[string]any)["message"] },
	} {
		status, body := e.send(t, "POST", path, `{"model":"x"}`, bearer(e.token(t, "one"))...)
		var m map[string]any
		if json.Unmarshal([]byte(body), &m) != nil || status != 403 {
			t.Errorf("%s: %d %s", path, status, body)
			continue
		}
		if s, _ := find(m).(string); !strings.Contains(s, "not allowed") {
			t.Errorf("%s: %s", path, body)
		}
	}
}

func TestLimitsArePerApp(t *testing.T) {
	e := newEnv(t, nil, func(c *config.Config) { c.Limits.RequestsPerMinute, c.Limits.Burst = 1, 2 })
	var got []int
	for _, app := range []string{"one", "one", "one", "two"} {
		status, _ := e.send(t, "POST", chat, "{}", bearer(e.token(t, app))...)
		got = append(got, status)
	}
	if got[0] != 200 || got[1] != 200 || got[2] != 429 || got[3] != 200 {
		t.Errorf("got %v, want [200 200 429 200]", got)
	}
}

func TestConcurrentLimitIsReleased(t *testing.T) {
	entered, release := make(chan struct{}, 2), make(chan struct{})
	e := newEnv(t, func(http.ResponseWriter, *http.Request) { entered <- struct{}{}; <-release }, func(c *config.Config) { c.Limits.Concurrent = 1 })
	tok := bearer(e.token(t, "one"))
	first := make(chan int)
	go func() { s, _ := e.send(t, "POST", chat, "{}", tok...); first <- s }()
	<-entered
	if s, _ := e.send(t, "POST", chat, "{}", tok...); s != 429 {
		t.Errorf("second at once: got %d", s)
	}
	close(release)
	if s := <-first; s != 200 {
		t.Errorf("first: got %d", s)
	}
	if s, _ := e.send(t, "POST", chat, "{}", tok...); s != 200 {
		t.Errorf("after release: got %d", s)
	}
}

func TestNoLimitsByDefault(t *testing.T) {
	const n = 100
	var waiting sync.WaitGroup
	waiting.Add(n)
	// Every request is held until all have arrived, so none was limited.
	e := newEnv(t, func(http.ResponseWriter, *http.Request) { waiting.Done(); waiting.Wait() }, nil)
	tok := bearer(e.token(t, "one"))
	got := make(chan int, n)
	for range n {
		go func() { s, _ := e.send(t, "POST", chat, "{}", tok...); got <- s }()
	}
	for range n {
		if s := <-got; s != 200 {
			t.Fatal(s)
		}
	}
}

func TestBodyLimit(t *testing.T) {
	for _, models := range [][]string{nil, {"*"}} {
		e := newEnv(t, func(w http.ResponseWriter, r *http.Request) { io.Copy(io.Discard, r.Body) }, func(c *config.Config) { c.Services[0].Models = models })
		big := `{"model":"` + strings.Repeat("x", 2<<20) + `"}`
		for _, body := range []io.Reader{strings.NewReader(big), io.MultiReader(strings.NewReader(big))} { // with and without Content-Length
			req, _ := http.NewRequest("POST", e.url+chat, body)
			req.Header.Set("Authorization", "Bearer "+e.token(t, "one"))
			res, err := e.client.Do(req)
			if err != nil {
				continue // the connection may close while the upload is still going
			}
			res.Body.Close()
			if res.StatusCode != http.StatusRequestEntityTooLarge {
				t.Errorf("got %d, want 413", res.StatusCode)
			}
		}
	}
}

func TestLLMServerDown(t *testing.T) {
	e := newEnv(t, nil, func(c *config.Config) { c.Services[0].Upstream = "http://127.0.0.1:1" })
	if status, body := e.send(t, "POST", chat, "{}", bearer(e.token(t, "one"))...); status != 502 || strings.Contains(body, "127.0.0.1") {
		t.Errorf("got %d %s", status, body)
	}
}

// streamer sends one event, then waits: a test only passes if the event arrives
// before the answer is finished.
func streamer(release, gone chan struct{}) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: one\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-release:
			io.WriteString(w, "data: two\n\n")
		case <-r.Context().Done():
			close(gone)
		}
	}
}

func checkStreaming(t *testing.T, client *http.Client, url, token string, release, gone chan struct{}) {
	t.Helper()
	open := func(ctx context.Context) (*http.Response, *bufio.Reader) {
		req, _ := http.NewRequestWithContext(ctx, "POST", url, strings.NewReader("{}"))
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		r := bufio.NewReader(res.Body)
		if line, err := r.ReadString('\n'); line != "data: one\n" {
			t.Fatalf("first event: %q %v", line, err)
		}
		return res, r
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	// A caller that hangs up must stop the model.
	hangUp, hang := context.WithCancel(ctx)
	res, _ := open(hangUp)
	hang()
	res.Body.Close()
	select {
	case <-gone:
	case <-ctx.Done():
		t.Fatal("the model kept running after the caller left")
	}

	res, r := open(ctx)
	close(release)
	rest, err := io.ReadAll(r)
	res.Body.Close()
	if !strings.Contains(string(rest), "data: two") || err != nil {
		t.Errorf("rest of the stream: %q %v", rest, err)
	}
}

func TestStreaming(t *testing.T) {
	release, gone := make(chan struct{}), make(chan struct{})
	e := newEnv(t, streamer(release, gone), nil)
	checkStreaming(t, e.client, e.url+chat, e.token(t, "one"), release, gone)
}
