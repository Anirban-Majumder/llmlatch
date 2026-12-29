package proxy

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Anirban-Majumder/llmlatch/internal/config"
)

func TestProbe(t *testing.T) {
	t.Setenv("LLMLATCH_TEST_KEY", "good")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/open/"):
		case strings.HasPrefix(r.URL.Path, "/locked/"):
			if r.Header.Get("Authorization") != "Bearer good" {
				w.WriteHeader(http.StatusUnauthorized)
			}
		case strings.HasPrefix(r.URL.Path, "/broken"):
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	for _, tc := range []struct{ kind, path, key, want string }{
		{"openai", "/open", "", ""},
		{"ollama", "/open", "", ""},
		{"openai", "/locked", "LLMLATCH_TEST_KEY", ""},
		{"openai", "/locked", "", "needs an API key"},
		{"anthropic", "/locked", "LLMLATCH_TEST_KEY", "refused the API key"}, // it sends x-api-key
		{"openai", "/elsewhere", "", "no model list"},
		{"anthropic", "/elsewhere", "", ""},
		{"custom", "/elsewhere", "", ""},
		{"custom", "/broken", "", "500"},
	} {
		err := Probe(t.Context(), config.Service{Name: "x", Type: tc.kind, Upstream: srv.URL + tc.path, KeyEnv: tc.key})
		if (tc.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s %s: got %v, want %q", tc.kind, tc.path, err, tc.want)
		}
	}
	if err := Probe(t.Context(), config.Service{Name: "x", Type: "openai", Upstream: "http://127.0.0.1:1"}); err == nil {
		t.Error("an unreachable server passed")
	}
}
