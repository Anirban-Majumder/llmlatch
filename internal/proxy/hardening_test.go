package proxy

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Anirban-Majumder/llmlatch/internal/config"
)

// A stranger who announces a body and never sends it must not keep the
// connection.
func TestStrangersCannotHoldConnections(t *testing.T) {
	for _, onDeny := range []string{config.DenyClose, config.Deny444} {
		e := newEnv(t, nil, func(c *config.Config) { c.OnDeny = onDeny })
		conn, err := net.Dial("tcp", strings.TrimPrefix(e.url, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		fmt.Fprint(conn, "POST / HTTP/1.1\r\nHost: x\r\nContent-Length: 10\r\n\r\n")
		conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		if _, err := io.ReadAll(conn); err != nil && strings.Contains(err.Error(), "timeout") {
			t.Errorf("%s: the connection is still open", onDeny)
		}
	}
}

func TestBodiesAreForwardedAsTheyWereChecked(t *testing.T) {
	var contentType, trailer string
	e := newEnv(t, func(w http.ResponseWriter, r *http.Request) {
		contentType = r.Header.Get("Content-Type")
		io.Copy(io.Discard, r.Body)
		trailer = fmt.Sprint(r.Trailer)
	}, func(c *config.Config) { c.Services[0].Models = []string{"llama3"} })

	// Read as a form, this names another model.
	headers := append(bearer(e.token(t, "one")), "Content-Type", "application/x-www-form-urlencoded")
	if status, _ := e.send(t, "POST", chat, `{"model":"llama3","x":"&model=secret&"}`, headers...); status != 200 || contentType != "application/json" {
		t.Errorf("got %d, and the LLM server saw %q", status, contentType)
	}

	req, _ := http.NewRequest("POST", e.url+chat, io.MultiReader(strings.NewReader(`{"model":"llama3"}`)))
	req.Header.Set("Authorization", "Bearer "+e.token(t, "one"))
	req.Trailer = http.Header{"X-Api-Key": {"other"}}
	res, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 200 || strings.Contains(trailer, "other") {
		t.Errorf("got %d, and the LLM server saw the trailer %s", res.StatusCode, trailer)
	}
}

func TestModelListCoversGatewayTricks(t *testing.T) {
	e := newEnv(t, nil, func(c *config.Config) {
		c.Services[0].Models = []string{"llama3"}
		c.Services[3].Models = []string{"gemini-flash"}
		c.Services[3].Allow = []string{"POST /v1beta/openai/chat/completions", "POST /v1beta/more/*"}
	})
	tok := bearer(e.token(t, "one"))
	gemini := "/gemini/v1beta/models/gemini-flash:generateContent"
	for _, tc := range []struct {
		path, body string
		want       int
	}{
		{chat, `{"model":"llama3","context_window_fallbacks":[{"llama3":["secret"]}]}`, 400},
		{chat, `{"model":"llama3","Content_Policy_Fallbacks":[]}`, 400},
		{chat, `{"model":"llama3","messages":[{"fallbacks":1}]}`, 200},
		{chat, "{\"model\":\"llama3\",\"x\":\"\xff\"}", 400},
		{gemini, `{"contents":[]}`, 200},
		{gemini, `{"contents":[],"model":"models/gemini-flash"}`, 200},
		{gemini, `{"contents":[],"fallbacks":["openai/gpt"]}`, 400},
		{gemini, `not json`, 400},
		{"/gemini/v1beta/openai/chat/completions", `{"model":"gemini-flash"}`, 200},
		{"/gemini/v1beta/openai/chat/completions", `{"model":"gemini-pro"}`, 403},
		{"/gemini/v1beta/more/gemini-pro:generateContent", `{"contents":[]}`, 400},
	} {
		if status, answer := e.send(t, "POST", tc.path, tc.body, tok...); status != tc.want {
			t.Errorf("%s %s: got %d %s, want %d", tc.path, tc.body, status, answer, tc.want)
		}
	}
}

// fields walks JSON by hand, so compare it with the standard library.
func TestFieldsAgreesWithEncodingJSON(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	texts := []string{`"a"`, `"\""`, `"\\"`, `"\\\""`, `"{"`, `"},"`, `":"`, `"\u006dodel"`, `""`, `"é[]"`}
	space := func() string { return []string{"", " ", "\n\t "}[r.IntN(3)] }
	var value func(depth int) string
	object := func(depth int) string {
		parts := make([]string, r.IntN(4))
		for i := range parts {
			parts[i] = space() + texts[r.IntN(len(texts))] + space() + ":" + space() + value(depth-1) + space()
		}
		return "{" + strings.Join(parts, ",") + space() + "}"
	}
	value = func(depth int) string {
		switch n := r.IntN(8); {
		case depth > 0 && n < 2:
			return object(depth)
		case depth > 0 && n < 4:
			return "[" + value(depth-1) + space() + "," + value(depth-1) + "]"
		case n < 6:
			return texts[r.IntN(len(texts))]
		}
		return []string{"1.5e3", "null", "true", "-0"}[r.IntN(4)]
	}
	for range 20000 {
		text := space() + object(3) + space()
		dec := json.NewDecoder(strings.NewReader(text))
		dec.Token()
		var want, got []string
		for dec.More() {
			key, _ := dec.Token()
			var v json.RawMessage
			if err := dec.Decode(&v); err != nil {
				t.Fatal(text, err)
			}
			want = append(want, key.(string), string(v))
		}
		for k, v := range fields([]byte(text)) {
			got = append(got, k, strings.TrimSpace(string(v)))
		}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("%s\ngot  %q\nwant %q", text, got, want)
		}
	}
}

func TestCheckedBodiesShareLimitedMemory(t *testing.T) {
	defer func(old int64) { minBodyMemory = old }(minBodyMemory)
	minBodyMemory = 1 << 20
	sent, release := make(chan struct{}, 10), make(chan struct{})
	finish := sync.OnceFunc(func() { close(release) })
	t.Cleanup(finish)
	e := newEnv(t, func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.(http.Flusher).Flush()
		sent <- struct{}{}
		<-release
	}, func(c *config.Config) {
		c.Services[0].Models = []string{"*"}
	})
	body := `{"model":"x","image":"` + strings.Repeat("x", 700<<10) + `"}`
	done := make(chan int, 2)
	for range 2 {
		go func() { s, _ := e.send(t, "POST", chat, body, bearer(e.token(t, "one"))...); done <- s }()
	}
	// The second one waits for the first to be sent on, not for its answer.
	for range 2 {
		select {
		case <-sent:
		case <-time.After(15 * time.Second):
			t.Fatal("the second request never got its share of the memory")
		}
	}
	finish()
	for range 2 {
		if s := <-done; s != 200 {
			t.Errorf("got %d", s)
		}
	}
}

func TestAnswersOnlyCarryListedHeaders(t *testing.T) {
	e := newEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Internal", "early")
		w.WriteHeader(http.StatusEarlyHints)
		w.Header().Del("X-Internal")
		w.Header().Set("Trailer", "X-Internal")
		io.WriteString(w, "{}")
		w.Header().Set("X-Internal", "late")
		w.Header().Set(http.TrailerPrefix+"X-Unannounced", "late")
	}, nil)
	conn, err := net.Dial("tcp", strings.TrimPrefix(e.url, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\nContent-Length: 2\r\nConnection: close\r\n\r\n{}", chat, e.token(t, "one"))
	answer, _ := io.ReadAll(bufio.NewReader(conn))
	if s := string(answer); !strings.HasPrefix(s, "HTTP/1.1 200") || strings.Contains(s, "X-Internal") || strings.Contains(s, "X-Unannounced") {
		t.Errorf("the caller got:\n%s", s)
	}
}

func TestTokenStopsHereEvenWithoutAnUpstreamKey(t *testing.T) {
	var seen string
	e := newEnv(t, func(w http.ResponseWriter, r *http.Request) { seen = fmt.Sprint(r.Header) }, func(c *config.Config) {
		c.Services[0].KeyEnv = ""
		c.Services[0].ForwardHeaders = []string{"Authorization", "X-Api-Key"}
	})
	tok := e.token(t, "one")
	if status, _ := e.send(t, "POST", chat, "{}", "Authorization", "Bearer "+tok, "X-Api-Key", tok); status != 200 || strings.Contains(seen, tok) {
		t.Errorf("got %d, and the LLM server saw %s", status, seen)
	}
}

func TestUpstream444IsNotADrop(t *testing.T) {
	e := newEnv(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(444) }, func(c *config.Config) { c.OnDeny = config.Deny444 })
	if status, _ := e.send(t, "POST", chat, "{}", bearer(e.token(t, "one"))...); status != 502 {
		t.Errorf("got %d, want 502", status)
	}
}
