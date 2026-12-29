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
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/Anirban-Majumder/llmlatch/internal/config"
	"github.com/Anirban-Majumder/llmlatch/internal/identity"
)

type options struct {
	configFile, listen string
	force              bool

	server, kind, name string
	needsKey           bool
	models             list

	app                  string
	vercelTeam, vercelID string
	vercelProjects       list
	issuer               string
	claims               []string
	key                  bool
	url, reach           string

	generatedKey, audience string
}

// list is a comma-separated flag that can also be repeated.
type list []string

func (l *list) String() string { return strings.Join(*l, ",") }

func (l *list) Set(s string) error {
	for _, item := range strings.Split(s, ",") {
		if item = strings.TrimSpace(item); item != "" {
			*l = append(*l, item)
		}
	}
	return nil
}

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
	// Flags and typed answers go through the same checks.
	checked := func(target *string, name, help string, clean func(string) (string, error)) {
		fs.Func(name, help, func(s string) (err error) {
			*target, err = clean(s)
			return err
		})
	}
	fs.StringVar(&o.configFile, "config", config.DefaultPath(), "where to write the config")
	fs.StringVar(&o.listen, "listen", "127.0.0.1:8484", "address to listen on; 0.0.0.0:8484 inside a container")
	fs.BoolVar(&o.force, "force", false, "replace an existing config")
	checked(&o.server, "server", "URL of the LLM server, such as http://127.0.0.1:11434", cleanServer)
	checked(&o.kind, "type", "its API: "+strings.Join(config.ServiceTypes[:4], ", "), oneOf(config.ServiceTypes[:4]...))
	fs.Var(&o.models, "models", "models to share, such as \"llama3*,qwen3*\" (default all)")
	checked(&o.app, "app", "a name for your app", cleanName)
	checked(&o.vercelTeam, "vercel-team", "Vercel team slug", cleanTeam)
	checked(&o.vercelID, "vercel-team-id", "Vercel team ID (team_...)", cleanTeamID)
	fs.Var(&o.vercelProjects, "vercel-project", "Vercel project (default all)")
	checked(&o.issuer, "issuer", "OpenID Connect issuer of another platform", cleanIssuer)
	fs.Func("claim", "claim the token must have, such as app_name=my-app", func(s string) error {
		c, err := cleanClaim(s)
		o.claims = append(o.claims, c)
		return err
	})
	fs.BoolVar(&o.key, "key", false, "create a key for an app that runs anywhere")
	checked(&o.reach, "reach", "how apps reach this machine: funnel, cloudflare, proxy", oneOf(reachFunnel, reachCloudflare, reachProxy))
	checked(&o.url, "url", "public URL of this machine", cleanURL)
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
	if err := writeConfig(o.configFile, text); err != nil {
		return err
	}
	o.printNextSteps(w)
	return nil
}

// writeConfig replaces the config only with one that loads.
func writeConfig(file, text string) error {
	dir := filepath.Dir(file)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".config-*.yaml") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.WriteString(text)
	if err = errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	if _, err := config.Load(tmp.Name()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), file)
}

func (o *options) ask(ctx context.Context, w *wizard) error {
	if o.server == "" {
		if err := o.askServer(ctx, w); err != nil {
			return err
		}
	}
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
		if err := o.askApp(w); err != nil {
			return err
		}
	}
	if o.vercelTeam != "" && o.vercelID == "" {
		return errors.New("--vercel-team also needs --vercel-team-id")
	}
	if o.issuer != "" && len(o.claims) == 0 {
		return errors.New("--issuer also needs --claim")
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
		if o.url, err = w.askOptional("Public URL, such as https://llm.example.com (empty if you don't know yet)", cleanURL); err != nil {
			return err
		}
	}
	o.audience = o.url
	if o.audience == "" {
		// It only has to be unique to this machine.
		b := make([]byte, 6)
		rand.Read(b)
		o.audience = "llmlatch-" + hex.EncodeToString(b)
	}
	return nil
}

func (o *options) askApp(w *wizard) error {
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
		if o.vercelTeam, err = w.ask("Team slug (Team URL: vercel.com/<slug>)", "", cleanTeam); err != nil {
			return err
		}
		if o.vercelID, err = w.ask("Team ID (team_...)", "", cleanTeamID); err != nil {
			return err
		}
		projects, err := w.ask("Project names, or * for every project", "*", anything)
		if err != nil {
			return err
		}
		return o.vercelProjects.Set(projects)
	case 1:
		w.say("Issuers and claims for common platforms: " + docs("platforms.md"))
		if o.issuer, err = w.ask("Issuer URL", "", cleanIssuer); err != nil {
			return err
		}
		claim, err := w.ask("Claim that identifies your app (name=value)", "", cleanClaim)
		o.claims = []string{claim}
		return err
	default:
		o.key = true
		o.app, err = w.ask("Name for the app", "my-app", cleanName)
		return err
	}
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
	o.server, err = w.ask("URL of your LLM server", "http://127.0.0.1:11434", cleanServer)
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

// tailscale returns the command to run Tailscale with, or "" if it is missing.
func tailscale() string {
	if _, err := exec.LookPath("tailscale"); err == nil {
		return "tailscale"
	}
	// The Mac app does not put its command on the PATH.
	const app = "/Applications/Tailscale.app/Contents/MacOS/Tailscale"
	if _, err := os.Stat(app); err == nil {
		return app
	}
	return ""
}

func tailscaleURL(ctx context.Context) string {
	command := tailscale()
	if command == "" {
		return ""
	}
	out, err := exec.CommandContext(ctx, command, "status", "--json").Output()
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
	p("listen: %s", q(o.listen))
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
			name, value, _ := strings.Cut(c, "=")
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
	w.say("\nWrote %s", o.configFile)
	step := 1
	next := func(format string, args ...any) {
		w.say("\n%d. "+format, append([]any{step}, args...)...)
		step++
	}
	if o.needsKey {
		next("Your LLM server needs a key. Save it in:\n\n     %s", o.keyFile())
	}
	next("Test the config and your LLM server:\n\n     %s", o.command("check"))
	start := o.command("serve")
	if Supported() == nil {
		start = o.command("service install") + "\n\n   Or run it in this terminal: " + start
	}
	next("Start it:\n\n     %s", start)
	port := o.listen[strings.LastIndex(o.listen, ":")+1:]
	switch o.reach {
	case reachFunnel:
		command, install := tailscale(), ""
		if command == "" {
			command, install = "tailscale", "Install Tailscale from https://tailscale.com/download and log in. Then make"
		} else {
			install = "Make"
		}
		if runtime.GOOS == "linux" && os.Geteuid() != 0 {
			command = "sudo " + command
		}
		next("%s this machine reachable:\n\n     %s funnel --bg --tls-terminated-tcp=443 tcp://127.0.0.1:%s\n\n   The first time, it shows a link to allow this in your Tailscale account.", install, command, port)
	case reachCloudflare:
		next("Point your Cloudflare Tunnel at http://127.0.0.1:%s. See %s", port, docs("expose.md#cloudflare-tunnel"))
	default:
		next("Send HTTPS traffic to http://127.0.0.1:%s. Nginx and Caddy examples: %s", port, docs("expose.md"))
	}
	if o.generatedKey != "" {
		next("Give your app this key as LLMLATCH_KEY. It is shown only once:\n\n     %s", o.generatedKey)
	}
	next("Use it in your app:\n\n%s", o.snippet())
	w.say("")
}

// command returns a llmlatch command that works when it is pasted as it is.
func (o *options) command(args string) string {
	command := "llmlatch"
	if exe, err := os.Executable(); err == nil {
		found, err := exec.LookPath("llmlatch")
		if err != nil || !sameFile(found, exe) {
			command = shellQuote(exe)
		}
	}
	command += " " + args
	if o.configFile != config.DefaultPath() {
		command += " --config " + shellQuote(o.configFile)
	}
	return command
}

func sameFile(a, b string) bool {
	x, err1 := os.Stat(a)
	y, err2 := os.Stat(b)
	return err1 == nil && err2 == nil && os.SameFile(x, y)
}

func shellQuote(s string) string {
	if strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789/._-:\\") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func (o *options) snippet() string {
	base := o.url
	if base == "" {
		base = "https://<your public URL>"
	}
	base += "/" + o.name

	packages, imports, client := "openai", "import OpenAI from 'openai';", "new OpenAI({\n       baseURL: '"+base+"/v1',"
	switch o.kind {
	case "anthropic":
		packages, imports, client = "@anthropic-ai/sdk", "import Anthropic from '@anthropic-ai/sdk';", "new Anthropic({\n       baseURL: '"+base+"',"
	case "gemini":
		packages, imports = "ai @ai-sdk/google", "import { createGoogleGenerativeAI } from '@ai-sdk/google';"
		client = "createGoogleGenerativeAI({\n       baseURL: '" + base + "/v1beta',"
	}
	token := ""
	switch {
	case o.vercelTeam != "":
		packages += " @vercel/oidc"
		imports += "\n     import { getVercelOidcToken } from '@vercel/oidc';\n     import { latchFetch } from 'llmlatch';"
		token = "() => getVercelOidcToken({ audience: '" + o.audience + "' })"
	case o.issuer != "":
		imports += "\n     import { latchFetch } from 'llmlatch';"
		token = "getToken /* returns your platform's token for audience '" + o.audience + "' */"
	default:
		imports += "\n     import { latchFetch, signedToken } from 'llmlatch';"
		token = "signedToken({ key: process.env.LLMLATCH_KEY, audience: '" + o.audience + "' })"
	}
	return fmt.Sprintf(`     npm install llmlatch %s

     %s

     const llm = %s
       apiKey: 'unused',
       fetch: latchFetch(%s),
     });

   Other SDKs and Python: %s`, packages, imports, client, token, docs("clients.md"))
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

// ask repeats the question until the answer passes clean, which may also tidy it.
func (w *wizard) ask(question, fallback string, clean func(string) (string, error)) (string, error) {
	prompt := question + ": "
	if strings.TrimSpace(fallback) != "" {
		prompt = question + " [" + fallback + "]: "
	}
	for {
		fmt.Fprint(w.out, prompt)
		answer, err := w.read()
		if err != nil {
			return "", err
		}
		if answer == "" {
			answer = fallback
		}
		if answer == "" {
			continue
		}
		if answer, err = clean(answer); err == nil {
			return answer, nil
		}
		w.say("  %v", err)
	}
}

func (w *wizard) askOptional(question string, clean func(string) (string, error)) (string, error) {
	return w.ask(question, " ", func(s string) (string, error) {
		if s == " " {
			return "", nil
		}
		return clean(s)
	})
}

func (w *wizard) choose(question string, choices ...string) (int, error) {
	fmt.Fprintf(w.out, "\n%s\n", question)
	valid := []string{}
	for i, c := range choices {
		fmt.Fprintf(w.out, "  %d) %s\n", i+1, c)
		valid = append(valid, fmt.Sprint(i+1))
	}
	for {
		answer, err := w.ask("Choose", "1", anything)
		if err != nil {
			return 0, err
		}
		if i := slices.Index(valid, answer); i >= 0 {
			return i, nil
		}
	}
}
