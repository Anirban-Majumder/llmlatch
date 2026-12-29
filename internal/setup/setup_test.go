package setup

import (
	"context"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Anirban-Majumder/llmlatch/internal/config"
	"github.com/Anirban-Majumder/llmlatch/internal/identity"
)

func server(t *testing.T, answers map[string]string, status int) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if body, ok := answers[r.URL.Path]; ok {
			w.WriteHeader(status)
			io.WriteString(w, body)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// wizardRun answers the questions in order and returns the config and output.
func wizardRun(t *testing.T, input string, args ...string) (*config.Config, string, error) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "new", "config.yaml")
	var out strings.Builder
	err := Init(t.Context(), append([]string{"--config", file}, args...), strings.NewReader(input), &out)
	if err != nil {
		return nil, out.String(), err
	}
	if s, _ := os.Stat(file); s.Mode().Perm() != 0o600 && os.PathSeparator == '/' {
		t.Errorf("config mode is %v", s.Mode())
	}
	c, err := config.Load(file)
	return c, out.String(), err
}

func TestWizard(t *testing.T) {
	t.Setenv("PATH", "") // no tailscale
	ollama := server(t, map[string]string{"/api/version": `{"version":"1"}`, "/api/tags": `{"models":[]}`, "/v1/models": `{"data":[]}`}, 200)
	locked := server(t, map[string]string{"/v1/models": `{"error":"key"}`}, 401)
	knownServers = []known{{label: "Ollama", name: "ollama", url: ollama}, {label: "Off", url: "http://127.0.0.1:1"}, {label: "Gateway", name: "gateway", url: locked}}

	c, out, err := wizardRun(t, "1\n1\nacme\nteam_1\n\n3\nhttps://llm.example.com/\n")
	if err != nil {
		t.Fatal(err, out)
	}
	if s := c.Services[0]; s.Type != "ollama" || s.Upstream != ollama || s.Name != "ollama" {
		t.Errorf("service: %+v", s)
	}
	if v := c.Apps[0].Vercel; v == nil || v.Team != "acme" || v.TeamID != "team_1" || v.Projects[0] != "*" {
		t.Errorf("app: %+v", c.Apps[0])
	}
	if c.Audience != "https://llm.example.com" || c.OnDeny != config.Deny444 {
		t.Errorf("%+v", c)
	}
	for _, want := range []string{"https://llm.example.com/ollama/v1", "audience: 'https://llm.example.com'", "@vercel/oidc"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "Off") {
		t.Error("offered a server that is not running")
	}

	// The key that is shown must open the config that was written.
	c, out, err = wizardRun(t, "2\n3\nvps\n1\n\n")
	if err != nil {
		t.Fatal(err, out)
	}
	if s := c.Services[0]; s.Type != "openai" || !strings.HasSuffix(s.KeyFile, "gateway.key") || !strings.Contains(out, s.KeyFile) {
		t.Errorf("service: %+v", s)
	}
	secret := regexp.MustCompile(`vps\.[\w-]+`).FindString(out)
	token, err := identity.SignToken(secret, c.Audience, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	v, err := identity.New(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if id, err := v.Verify(t.Context(), token); err != nil || id.App != "vps" {
		t.Errorf("%+v %v", id, err)
	}
	if !strings.Contains(out, "tailscale funnel") || c.OnDeny != config.DenyClose {
		t.Errorf("funnel setup is incomplete:\n%s", out)
	}
}

func TestFlagsNeedNoAnswers(t *testing.T) {
	c, out, err := wizardRun(t, "", "--server", "http://127.0.0.1:1/v1", "--type", "openai", "--models", "a*,b",
		"--issuer", "https://oidc.fly.io/acme", "--claim", "app_name=my-app", "--claim", "region=ams", "--url", "https://llm.example.com")
	if err != nil {
		t.Fatal(err, out)
	}
	if o := c.Apps[0].OIDC; o == nil || o.Issuer != "https://oidc.fly.io/acme" || o.Claims["app_name"][0] != "my-app" || o.Claims["region"][0] != "ams" {
		t.Errorf("%+v", c.Apps[0])
	}
	if s := c.Services[0]; s.Upstream != "http://127.0.0.1:1" || len(s.Models) != 2 {
		t.Errorf("%+v", s)
	}
}

func TestUnreachableServerIsMentioned(t *testing.T) {
	c, out, err := wizardRun(t, "", "--server", "http://127.0.0.1:1", "--key", "--url", "https://llm.example.com")
	if err != nil || c.Services[0].Type != "openai" || !strings.Contains(out, "Could not recognize") {
		t.Errorf("%v\n%s", err, out)
	}
}

func TestBadAnswers(t *testing.T) {
	if _, _, err := wizardRun(t, "", "--server", "http://127.0.0.1:1", "--type", "openai"); err == nil {
		t.Error("no error when the input ends early")
	}
	if _, _, err := wizardRun(t, "", "--server", "http://x", "--type", "openai", "--vercel-team", "a", "--vercel-team-id", "wrong", "--url", "https://x"); err == nil || !strings.Contains(err.Error(), "team_") {
		t.Errorf("wrong team ID: %v", err)
	}
	file := filepath.Join(t.TempDir(), "c.yaml")
	os.WriteFile(file, []byte("mine"), 0o600)
	if err := Init(t.Context(), []string{"--config", file, "--key"}, strings.NewReader(""), io.Discard); err == nil {
		t.Error("an existing config was not protected")
	}
	if b, _ := os.ReadFile(file); string(b) != "mine" {
		t.Error("an existing config was overwritten")
	}
}

func TestServiceFilesSurviveOddPaths(t *testing.T) {
	odd := `/home/a b/50% "$x" <&>/llmlatch`
	if u := unit(odd, "/c"); !strings.Contains(u, `ExecStart="/home/a b/50%% \"$$x\" <&>/llmlatch" serve --config "/c"`) {
		t.Error(u)
	}
	var p struct {
		Args []string `xml:"dict>array>string"`
	}
	if err := xml.Unmarshal([]byte(plist(odd, "/c", "/l")), &p); err != nil || p.Args[0] != odd || p.Args[3] != "/c" {
		t.Errorf("%v %q", err, p.Args)
	}
}

func TestWrongAnswersAreAskedAgain(t *testing.T) {
	t.Setenv("PATH", "")
	knownServers = nil
	c, out, err := wizardRun(t, strings.Join([]string{
		"ftp://x", "localhost:11434/v1", // server
		"1", "not a team", "https://vercel.com/acme/site", "acme", "team_1", "web, api ,", // Vercel
		"3", "http://llm.example.com", "llm.example.com/path", "llm.example.com", // reach
	}, "\n")+"\n")
	if err != nil {
		t.Fatal(err, out)
	}
	v := c.Apps[0].Vercel
	if c.Services[0].Upstream != "http://localhost:11434" || v.Team != "acme" || strings.Join(v.Projects, "|") != "web|api" || c.Audience != "https://llm.example.com" {
		t.Errorf("%+v %+v %s", c.Services[0], v, c.Audience)
	}
}

func TestForceKeepsTheOldConfigUntilTheNewOneWorks(t *testing.T) {
	file := filepath.Join(t.TempDir(), "c.yaml")
	os.WriteFile(file, []byte("mine"), 0o600)
	if err := writeConfig(file, "listen: nonsense"); err == nil {
		t.Error("a broken config was accepted")
	}
	if b, _ := os.ReadFile(file); string(b) != "mine" {
		t.Errorf("the old config is now %q", b)
	}
	if err := Init(t.Context(), []string{"--force", "--config", file, "--server", "x:1", "--key", "--url", "https://x"}, strings.NewReader(""), io.Discard); err != nil {
		t.Error(err)
	}
	if _, err := config.Load(file); err != nil {
		t.Error(err)
	}
	if left, _ := filepath.Glob(filepath.Dir(file) + "/.config-*"); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
}

func TestPrintedStepsFitTheSetup(t *testing.T) {
	t.Setenv("PATH", "")
	for kind, want := range map[string][]string{
		"openai":    {"new OpenAI(", "https://x/llm/v1'"},
		"anthropic": {"new Anthropic(", "https://x/anthropic'"},
		"gemini":    {"createGoogleGenerativeAI(", "https://x/gemini/v1beta'"},
	} {
		_, out, err := wizardRun(t, "", "--server", "x:1", "--type", kind, "--key", "--url", "https://x", "--reach", "funnel", "--listen", "0.0.0.0:9000")
		if err != nil {
			t.Fatal(err)
		}
		exe, _ := os.Executable()
		// The test binary is not on the PATH, and the config is not in its usual place.
		for _, w := range append(want, shellQuote(exe)+" check --config ", "Install Tailscale", "tcp://127.0.0.1:9000") {
			if !strings.Contains(out, w) {
				t.Errorf("%s: output lacks %q:\n%s", kind, w, out)
			}
		}
	}
}
