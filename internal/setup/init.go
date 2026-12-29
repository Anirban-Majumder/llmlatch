// Package setup creates a config and runs llmlatch in the background.
package setup

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Anirban-Majumder/llmlatch/internal/config"
	"github.com/Anirban-Majumder/llmlatch/internal/identity"
)

type options struct {
	configFile string
	force      bool

	server, kind, name string
	needsKey           bool
	models             list

	app                    string
	vercelTeam, vercelID   string
	vercelProjects         list
	issuer                 string
	claims                 list
	key                    bool
	url, reach             string
	generatedKey, audience string
}

type list []string

func (l *list) String() string     { return strings.Join(*l, ",") }
func (l *list) Set(s string) error { *l = append(*l, strings.Split(s, ",")...); return nil }

const (
	reachFunnel     = "funnel"
	reachCloudflare = "cloudflare"
	reachProxy      = "proxy"
)

// Init asks a few questions, or takes the answers as flags, and writes a config.
func Init(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	var o options
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(out)
	fs.StringVar(&o.configFile, "config", config.DefaultPath(), "where to write the config")
	fs.BoolVar(&o.force, "force", false, "replace an existing config")
	fs.StringVar(&o.server, "server", "", "URL of the LLM server, such as http://127.0.0.1:11434")
	fs.StringVar(&o.kind, "type", "", "its API: "+strings.Join(config.ServiceTypes[:4], ", "))
	fs.Var(&o.models, "models", "models to share, such as \"llama3*,qwen3*\" (default all)")
	fs.StringVar(&o.app, "app", "", "a name for your app")
	fs.StringVar(&o.vercelTeam, "vercel-team", "", "Vercel team slug")
	fs.StringVar(&o.vercelID, "vercel-team-id", "", "Vercel team ID (team_...)")
	fs.Var(&o.vercelProjects, "vercel-project", "Vercel project (default all)")
	fs.StringVar(&o.issuer, "issuer", "", "OpenID Connect issuer of another platform")
	fs.Var(&o.claims, "claim", "claim the token must have, such as app_name=my-app")
	fs.BoolVar(&o.key, "key", false, "create a key for an app that runs anywhere")
	fs.StringVar(&o.reach, "reach", "", "how apps reach this machine: funnel, cloudflare, proxy")
	fs.StringVar(&o.url, "url", "", "public URL of this machine")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if _, err := os.Stat(o.configFile); err == nil && !o.force {
		return fmt.Errorf("%s already exists; edit it, or use --force to replace it", o.configFile)
	}

	w := &wizard{in: bufio.NewScanner(in), out: out}
	if err := o.ask(ctx, w); err != nil {
		return err
	}
	text, err := o.render()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(o.configFile), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(o.configFile, []byte(text), 0o600); err != nil {
		return err
	}
	if _, err := config.Load(o.configFile); err != nil {
		os.Remove(o.configFile)
		return err
	}
	o.printNextSteps(w)
	return nil
}

func (o *options) ask(ctx context.Context, w *wizard) error {
	if o.server == "" {
		if err := o.askServer(ctx, w); err != nil {
			return err
		}
	}
	o.server = strings.TrimSuffix(strings.TrimRight(o.server, "/"), "/v1")
	if o.kind == "" {
		o.kind = "openai"
		if kind, needsKey, ok := probe(ctx, o.server); ok {
			o.kind, o.needsKey = kind, needsKey
		} else {
			w.say("Could not recognize an LLM server at %s. Assuming it has an OpenAI-compatible API;\nif not, change type in the config.", o.server)
		}
	}
	if o.name == "" {
		o.name = "llm"
		if o.kind != "openai" {
			o.name = o.kind
		}
	}

	if o.vercelTeam == "" && o.issuer == "" && !o.key {
		n, err := w.choose("Where does your app run?",
			"Vercel",
			"Fly.io, GitHub Actions, Google Cloud, or another platform with OpenID Connect",
			"Anywhere else (I'll create a key for it)")
		if err != nil {
			return err
		}
		switch n {
		case 0:
			w.say("Both values are in Vercel under Team Settings, General.")
			if o.vercelTeam, err = w.ask("Team slug (Team URL: vercel.com/<slug>)", ""); err != nil {
				return err
			}
			if o.vercelID, err = w.ask("Team ID (team_...)", ""); err != nil {
				return err
			}
			p, err := w.ask("Project name, or * for every project", "*")
			if err != nil {
				return err
			}
			o.vercelProjects.Set(p)
		case 1:
			w.say("Issuers and claims for common platforms: " + docs("platforms.md"))
			if o.issuer, err = w.ask("Issuer URL", ""); err != nil {
				return err
			}
			c, err := w.ask("Claim that identifies your app (name=value)", "")
			if err != nil {
				return err
			}
			o.claims.Set(c)
		case 2:
			o.key = true
			if o.app, err = w.ask("Name for the app", "my-app"); err != nil {
				return err
			}
		}
	}
	if o.app == "" {
		o.app = "my-app"
		if o.vercelTeam != "" {
			o.app = "vercel"
		}
	}

	if o.reach == "" && o.url == "" {
		n, err := w.choose("How will your app reach this machine?",
			"Tailscale Funnel (free, works from home, no domain needed)",
			"Cloudflare Tunnel (works from home, needs a domain on Cloudflare)",
			"My own reverse proxy with HTTPS (Nginx, Caddy, Traefik)")
		if err != nil {
			return err
		}
		o.reach = []string{reachFunnel, reachCloudflare, reachProxy}[n]
	}
	if o.url == "" && o.reach == reachFunnel {
		o.url = tailscaleURL(ctx)
	}
	if o.url == "" {
		var err error
		if o.url, err = w.ask("Public URL, such as https://llm.example.com (empty if you don't know yet)", "-"); err != nil {
			return err
		}
		if o.url == "-" {
			o.url = ""
		}
	}
	o.url = strings.TrimRight(o.url, "/")
	o.audience = o.url
	if o.audience == "" {
		// It only has to be unique to this machine.
		b := make([]byte, 6)
		rand.Read(b)
		o.audience = "llmlatch-" + hex.EncodeToString(b)
	}
	return nil
}

func (o *options) askServer(ctx context.Context, w *wizard) error {
	w.say("Looking for LLM servers on this machine...")
	var found []known
	for _, k := range knownServers {
		if kind, needsKey, ok := probe(ctx, k.url); ok {
			k.kind, k.needsKey = kind, needsKey
			found = append(found, k)
		}
	}
	choices := []string{}
	for _, k := range found {
		choices = append(choices, k.label+" at "+k.url)
	}
	n := 0
	if len(found) > 0 {
		var err error
		if n, err = w.choose("Which one do you want to share?", append(choices, "Another one")...); err != nil {
			return err
		}
	}
	if n < len(found) {
		k := found[n]
		o.server, o.kind, o.name, o.needsKey = k.url, k.kind, k.name, k.needsKey
		return nil
	}
	if len(found) == 0 {
		w.say("None found on the usual ports.")
	}
	var err error
	o.server, err = w.ask("URL of your LLM server", "http://127.0.0.1:11434")
	return err
}

type known struct {
	label, name, url, kind string
	needsKey               bool
}

var knownServers = []known{
	{label: "Ollama", name: "ollama", url: "http://127.0.0.1:11434"},
	{label: "LM Studio", name: "lm-studio", url: "http://127.0.0.1:1234"},
	{label: "Server on vLLM's port", name: "vllm", url: "http://127.0.0.1:8000"},
	{label: "Server on llama.cpp's port", name: "llm", url: "http://127.0.0.1:8080"},
	{label: "Server on LiteLLM's port", name: "litellm", url: "http://127.0.0.1:4000"},
	{label: "Jan", name: "jan", url: "http://127.0.0.1:1337"},
}

// probe finds out whether an LLM server answers at base, and which API it has.
func probe(ctx context.Context, base string) (kind string, needsKey, ok bool) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	get := func(path string) (int, map[string]any) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
		if err != nil {
			return 0, nil
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, nil
		}
		defer res.Body.Close()
		var body map[string]any
		json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&body)
		return res.StatusCode, body
	}
	if code, body := get("/api/version"); code == http.StatusOK && body["version"] != nil {
		if code, tags := get("/api/tags"); code == http.StatusOK && tags["models"] != nil {
			return "ollama", false, true
		}
	}
	code, body := get("/v1/models")
	switch {
	case code == http.StatusOK && body["data"] != nil:
		return "openai", false, true
	case (code == http.StatusUnauthorized || code == http.StatusForbidden) && body != nil:
		return "openai", true, true
	}
	return "", false, false
}

func tailscaleURL(ctx context.Context) string {
	out, err := exec.CommandContext(ctx, "tailscale", "status", "--json").Output()
	if err != nil {
		return ""
	}
	var status struct{ Self struct{ DNSName string } }
	if json.Unmarshal(out, &status) != nil || status.Self.DNSName == "" {
		return ""
	}
	return "https://" + strings.TrimSuffix(status.Self.DNSName, ".")
}

// render writes YAML by hand to keep the comments. JSON strings are valid YAML.
func (o *options) render() (string, error) {
	q := func(v any) string {
		b, _ := json.Marshal(v)
		return string(b)
	}
	var b strings.Builder
	p := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }

	p("# llmlatch config. Every setting: %s", docs("configuration.md"))
	p("listen: 127.0.0.1:8484")
	p("")
	p("# Your apps ask for tokens made out to this name. Keep it unique to this machine.")
	p("audience: %s", q(o.audience))
	p("")
	if o.reach == reachProxy {
		p("# Answer 444, so the reverse proxy closes the connection without a response.")
		p("on_deny: \"444\"")
	} else {
		p("# Close the connection without a response when a check fails.")
		p("on_deny: close")
	}
	p("")
	p("# Who may connect.")
	p("apps:")
	p("  - name: %s", q(o.app))
	switch {
	case o.vercelTeam != "":
		if len(o.vercelProjects) == 0 {
			o.vercelProjects = list{"*"}
		}
		p("    vercel:")
		p("      team: %s", q(o.vercelTeam))
		p("      team_id: %s", q(o.vercelID))
		p("      projects: %s", q(o.vercelProjects))
		p("      environments: [production, preview] # add development for \"vercel env pull\"")
	case o.issuer != "":
		p("    oidc:")
		p("      issuer: %s", q(o.issuer))
		p("      claims:")
		for _, c := range o.claims {
			name, value, ok := strings.Cut(c, "=")
			if !ok || !regexp.MustCompile(`^[A-Za-z0-9_./:-]+$`).MatchString(name) {
				return "", fmt.Errorf("claim %q must look like name=value", c)
			}
			p("        %s: %s", q(name), q(value))
		}
	default:
		secret, public, err := identity.GenerateKey(o.app)
		if err != nil {
			return "", err
		}
		o.generatedKey = secret
		p("    public_key: %s", q(public))
	}
	p("")
	p("# What they may use. Only endpoints that run models are shared, never the ones")
	p("# that manage the server.")
	p("services:")
	p("  - name: %s", q(o.name))
	p("    type: %s", q(o.kind))
	p("    upstream: %s", q(o.server))
	if len(o.models) > 0 {
		p("    models: %s", q(o.models))
	} else {
		p("    # models: [\"llama3*\"] # share only these; default is all of them")
	}
	if o.needsKey {
		p("    key_file: %s", q(o.keyFile()))
	}
	p("")
	p("# Per app. 0 means unlimited.")
	p("limits:")
	p("  requests_per_minute: 0")
	p("  concurrent: 0")
	return b.String(), nil
}

func (o *options) keyFile() string {
	return filepath.Join(filepath.Dir(o.configFile), o.name+".key")
}

func (o *options) printNextSteps(w *wizard) {
	base := o.url
	if base == "" {
		base = "https://<your public URL>"
	}
	base += "/" + o.name
	if o.kind != "gemini" && o.kind != "anthropic" {
		base += "/v1"
	}

	w.say("\nWrote %s", o.configFile)
	step := 1
	next := func(format string, args ...any) {
		w.say("\n%d. "+format, append([]any{step}, args...)...)
		step++
	}
	if o.needsKey {
		next("Your LLM server needs a key. Save it in:\n\n     %s", o.keyFile())
	}
	next("Start it:\n\n     llmlatch serve             # in this terminal\n     llmlatch service install   # or in the background, also after a reboot")
	switch o.reach {
	case reachFunnel:
		next("Make it reachable:\n\n     tailscale funnel --bg --tls-terminated-tcp=443 tcp://127.0.0.1:8484")
	case reachCloudflare:
		next("Point your Cloudflare Tunnel at http://127.0.0.1:8484. See %s", docs("expose.md"))
	default:
		next("Send HTTPS traffic to http://127.0.0.1:8484. Nginx and Caddy examples: %s", docs("expose.md"))
	}
	if o.generatedKey != "" {
		next("Give your app this key as LLMLATCH_KEY. It is shown only once:\n\n     %s", o.generatedKey)
	}
	next("Use it in your app:\n\n%s", snippet(o, base))
	w.say("")
}

func snippet(o *options, base string) string {
	imp, token := "", ""
	pkgs := "llmlatch openai"
	switch {
	case o.vercelTeam != "":
		pkgs += " @vercel/oidc"
		imp = "import { getVercelOidcToken } from '@vercel/oidc';\n     import { latchFetch } from 'llmlatch';"
		token = "() => getVercelOidcToken({ audience: '" + o.audience + "' })"
	case o.issuer != "":
		imp = "import { latchFetch } from 'llmlatch';"
		token = "getToken /* returns your platform's token for audience '" + o.audience + "' */"
	default:
		imp = "import { latchFetch, signedToken } from 'llmlatch';"
		token = "signedToken({ key: process.env.LLMLATCH_KEY, audience: '" + o.audience + "' })"
	}
	return fmt.Sprintf(`     npm install %s

     import OpenAI from 'openai';
     %s

     const llm = new OpenAI({
       baseURL: '%s',
       apiKey: 'unused',
       fetch: latchFetch(%s),
     });

     AI SDK, Anthropic, Gemini, Ollama and Python: %s`, pkgs, imp, base, token, docs("clients.md"))
}

func docs(page string) string {
	return "https://github.com/Anirban-Majumder/llmlatch/blob/main/docs/" + page
}

type wizard struct {
	in  *bufio.Scanner
	out io.Writer
}

var errNoInput = errors.New("no answer; run this in a terminal, or pass the answers as flags (llmlatch init --help)")

func (w *wizard) say(format string, args ...any) { fmt.Fprintf(w.out, format+"\n", args...) }

func (w *wizard) read() (string, error) {
	if !w.in.Scan() {
		fmt.Fprintln(w.out)
		return "", errNoInput
	}
	return strings.TrimSpace(w.in.Text()), nil
}

func (w *wizard) ask(question, fallback string) (string, error) {
	for {
		if fallback != "" && fallback != "-" {
			fmt.Fprintf(w.out, "%s [%s]: ", question, fallback)
		} else {
			fmt.Fprintf(w.out, "%s: ", question)
		}
		answer, err := w.read()
		if err != nil {
			return "", err
		}
		if answer == "" {
			answer = fallback
		}
		if answer != "" {
			return answer, nil
		}
	}
}

func (w *wizard) choose(question string, choices ...string) (int, error) {
	fmt.Fprintf(w.out, "\n%s\n", question)
	valid := []string{}
	for i, c := range choices {
		fmt.Fprintf(w.out, "  %d) %s\n", i+1, c)
		valid = append(valid, fmt.Sprint(i+1))
	}
	for {
		answer, err := w.ask("Choose", "1")
		if err != nil {
			return 0, err
		}
		if i := slices.Index(valid, answer); i >= 0 {
			return i, nil
		}
	}
}
