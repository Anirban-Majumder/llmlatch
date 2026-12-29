// Package config loads and checks the llmlatch config file.
package config

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// What to do with a caller that fails a check.
const (
	DenyClose = "close" // close the connection without a response
	Deny444   = "444"   // answer 444, which tells a reverse proxy to do the closing
)

type Config struct {
	Listen string `yaml:"listen"`
	// Health is an optional second address that serves /healthz. It is separate
	// because everything on Listen may be public.
	Health string `yaml:"health"`
	// Audience names this llmlatch. Apps ask for tokens made out to it, so a
	// token meant for another service is useless here and the other way around.
	Audience string    `yaml:"audience"`
	OnDeny   string    `yaml:"on_deny"`
	Apps     []App     `yaml:"apps"`
	Services []Service `yaml:"services"`
	Limits   Limits    `yaml:"limits"`
}

// App is a caller. Exactly one of Vercel, OIDC and PublicKey is set.
type App struct {
	Name      string  `yaml:"name"`
	Vercel    *Vercel `yaml:"vercel"`
	OIDC      *OIDC   `yaml:"oidc"`
	PublicKey string  `yaml:"public_key"`
}

type Vercel struct {
	Team string `yaml:"team"`
	// TeamID is required because a slug can be renamed and then claimed by
	// somebody else. The ID is permanent.
	TeamID       string   `yaml:"team_id"`
	Projects     []string `yaml:"projects"`
	Environments []string `yaml:"environments"`
}

type OIDC struct {
	Issuer string            `yaml:"issuer"`
	Claims map[string]Values `yaml:"claims"`
}

// Values accepts a single value or a list in YAML.
type Values []string

func (v *Values) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		*v = Values{n.Value}
		return nil
	}
	var list []string
	if err := n.Decode(&list); err != nil {
		return err
	}
	*v = list
	return nil
}

// Service is an LLM server that apps may use.
type Service struct {
	Name     string `yaml:"name"`
	Type     string `yaml:"type"`
	Path     string `yaml:"path"`
	Upstream string `yaml:"upstream"`
	// Models are patterns such as "llama3*". Empty means every model.
	Models []string `yaml:"models"`
	// Apps limits the service to these apps. Empty means every app.
	Apps []string `yaml:"apps"`
	// Allow adds endpoints, such as "POST /v1/rerank" or "GET /files/*".
	Allow          []string `yaml:"allow"`
	ForwardHeaders []string `yaml:"forward_headers"`
	// The upstream's own API key, if it needs one.
	KeyEnv  string `yaml:"key_env"`
	KeyFile string `yaml:"key_file"`
}

// Limits apply to each app separately, and to each project of a Vercel app.
// Zero means unlimited, except for MaxBodyMB.
type Limits struct {
	RequestsPerMinute int   `yaml:"requests_per_minute"`
	Burst             int   `yaml:"burst"`
	Concurrent        int   `yaml:"concurrent"`
	MaxBodyMB         int64 `yaml:"max_body_mb"`
}

var (
	ServiceTypes = []string{"openai", "ollama", "anthropic", "gemini", "custom"}

	nameRE  = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
	pathRE  = regexp.MustCompile(`^(/[A-Za-z0-9._~-]+)+$`)
	allowRE = regexp.MustCompile(`^(GET|POST|PUT|PATCH|DELETE) /\S*$`)
)

// ValidName reports whether s can name an app or a service.
func ValidName(s string) bool { return nameRE.MatchString(s) }

// DefaultPath is where init writes the config, and the first place serve looks.
func DefaultPath() string {
	if p := os.Getenv("LLMLATCH_CONFIG"); p != "" {
		return p
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "/etc/llmlatch/config.yaml"
	}
	return filepath.Join(dir, "llmlatch", "config.yaml")
}

// Find returns the config file to use when none was named.
func Find() string {
	const system = "/etc/llmlatch/config.yaml"
	p := DefaultPath()
	if _, err := os.Stat(p); err != nil {
		if _, err := os.Stat(system); err == nil {
			return system
		}
	}
	return p
}

func Load(file string) (*Config, error) {
	f, err := os.Open(file)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("no config at %s; run \"llmlatch init\" to create one", file)
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var c Config
	dec := yaml.NewDecoder(f)
	// A misspelt setting must be an error, not a rule that silently never applies.
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%s: only one YAML document is allowed; remove the line with ---", file)
	}
	if err := refuseEmpty(file); err != nil {
		return nil, err
	}
	c.setDefaults()
	if err := c.Validate(); err != nil {
		return nil, fmt.Errorf("%s:\n%w", file, err)
	}
	return &c, nil
}

// refuseEmpty reports settings that are there but have no value. Leaving out
// "models" or "apps" means all of them, so commenting out the last entry of a
// list would otherwise open a service instead of closing it.
func refuseEmpty(file string) error {
	b, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return err
	}
	var errs []error
	var walk func(n *yaml.Node, path string)
	walk = func(n *yaml.Node, path string) {
		switch {
		case n.Tag == "!!null", n.Kind == yaml.SequenceNode && len(n.Content) == 0, n.Kind == yaml.MappingNode && len(n.Content) == 0:
			errs = append(errs, fmt.Errorf("  - line %d: %s is empty; give it a value, or remove it", n.Line, path))
		case n.Kind == yaml.DocumentNode:
			walk(n.Content[0], "the file")
		case n.Kind == yaml.MappingNode:
			for i := 0; i+1 < len(n.Content); i += 2 {
				walk(n.Content[i+1], n.Content[i].Value)
			}
		case n.Kind == yaml.SequenceNode:
			for _, item := range n.Content {
				walk(item, "an entry of "+path)
			}
		}
	}
	walk(&doc, "")
	if len(errs) > 0 {
		return fmt.Errorf("%s:\n%w", file, errors.Join(errs...))
	}
	return nil
}

func (c *Config) setDefaults() {
	if c.Listen == "" {
		c.Listen = "127.0.0.1:8484"
	}
	if c.OnDeny == "" {
		c.OnDeny = DenyClose
	}
	if c.Limits.MaxBodyMB == 0 {
		c.Limits.MaxBodyMB = 32
	}
	if c.Limits.RequestsPerMinute > 0 && c.Limits.Burst == 0 {
		c.Limits.Burst = c.Limits.RequestsPerMinute
	}
	for i := range c.Apps {
		if v := c.Apps[i].Vercel; v != nil && len(v.Environments) == 0 {
			v.Environments = []string{"production"}
		}
	}
	for i := range c.Services {
		s := &c.Services[i]
		if s.Path == "" && s.Name != "" {
			s.Path = "/" + s.Name
		}
		s.Upstream = strings.TrimRight(s.Upstream, "/")
	}
}

// Validate reports every problem at once.
func (c *Config) Validate() error {
	var errs []error
	bad := func(format string, args ...any) { errs = append(errs, fmt.Errorf("  - "+format, args...)) }

	for field, addr := range map[string]string{"listen": c.Listen, "health": c.Health} {
		if _, _, err := net.SplitHostPort(addr); err != nil && (addr != "" || field == "listen") {
			bad("%s must look like 127.0.0.1:8484", field)
		}
	}
	if c.Audience == "" {
		bad("audience is required; use the public URL of this server")
	}
	if strings.HasPrefix(c.Audience, "https://vercel.com/") {
		bad("audience must not be Vercel's default, because apps also send those tokens to other services")
	}
	if c.OnDeny != DenyClose && c.OnDeny != Deny444 {
		bad("on_deny must be %q or %q", DenyClose, Deny444)
	}
	if c.Limits.RequestsPerMinute < 0 || c.Limits.Burst < 0 || c.Limits.Concurrent < 0 || c.Limits.MaxBodyMB < 0 {
		bad("limits must not be negative")
	}
	if c.Limits.Burst > 0 && c.Limits.RequestsPerMinute == 0 {
		bad("limits.burst does nothing without limits.requests_per_minute")
	}

	if len(c.Apps) == 0 {
		bad("apps is empty, so nobody could get in")
	}
	apps := map[string]bool{}
	for i, a := range c.Apps {
		where := fmt.Sprintf("apps[%d] (%s)", i, a.Name)
		if !nameRE.MatchString(a.Name) {
			bad("%s: name must be lowercase letters, digits and dashes", where)
		}
		if apps[a.Name] {
			bad("%s: this name is used twice", where)
		}
		apps[a.Name] = true
		c.validateApp(a, where, bad)
	}

	if len(c.Services) == 0 {
		bad("services is empty, so there is nothing to share")
	}
	names, paths := map[string]bool{}, map[string]bool{}
	for i, s := range c.Services {
		where := fmt.Sprintf("services[%d] (%s)", i, s.Name)
		if !nameRE.MatchString(s.Name) {
			bad("%s: name must be lowercase letters, digits and dashes", where)
		}
		if names[s.Name] || paths[s.Path] {
			bad("%s: this name or path is used twice", where)
		}
		names[s.Name], paths[s.Path] = true, true
		for _, a := range s.Apps {
			if !apps[a] {
				bad("%s: there is no app called %q", where, a)
			}
		}
		validateService(s, where, bad)
	}
	return errors.Join(errs...)
}

func (c *Config) validateApp(a App, where string, bad func(string, ...any)) {
	kinds := 0
	if v := a.Vercel; v != nil {
		kinds++
		if v.Team == "" || strings.ContainsAny(v.Team, "/?# ") {
			bad("%s: vercel.team must be the team slug from your Vercel URL", where)
		}
		if !strings.HasPrefix(v.TeamID, "team_") {
			bad("%s: vercel.team_id must start with team_ (Vercel, Team Settings, General)", where)
		}
		if len(v.Projects) == 0 {
			bad("%s: vercel.projects is empty; list projects, or use [\"*\"] for all of them", where)
		}
	}
	if o := a.OIDC; o != nil {
		kinds++
		u, err := url.Parse(o.Issuer)
		if err != nil || u.Host == "" || (u.Scheme != "https" && !IsLoopback(u.Host)) {
			bad("%s: oidc.issuer must be an https URL", where)
		}
		// Issuers such as GitHub and Google sign tokens for all of their users.
		if len(o.Claims) == 0 {
			bad("%s: oidc.claims is required, because an issuer alone can cover every customer of that platform", where)
		}
		for k, v := range o.Claims {
			if len(v) == 0 || slices.Contains(v, "") {
				bad("%s: oidc.claims.%s is empty", where, k)
			}
		}
	}
	if a.PublicKey != "" {
		kinds++
	}
	if kinds != 1 {
		bad("%s: set exactly one of vercel, oidc and public_key", where)
	}
}

func validateService(s Service, where string, bad func(string, ...any)) {
	if !slices.Contains(ServiceTypes, s.Type) {
		bad("%s: type must be one of %s", where, strings.Join(ServiceTypes, ", "))
	}
	if !pathRE.MatchString(s.Path) || strings.Contains(s.Path+"/", "/../") || strings.Contains(s.Path+"/", "/./") {
		bad("%s: path must look like /ollama", where)
	}
	u, err := url.Parse(s.Upstream)
	switch {
	case err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "":
		bad("%s: upstream must look like http://127.0.0.1:11434", where)
	case u.RawQuery != "" || u.User != nil:
		bad("%s: upstream must not contain a password or query; use key_env or key_file", where)
	case s.Type != "custom" && (strings.HasSuffix(u.Path, "/v1") || strings.HasSuffix(u.Path, "/v1beta")):
		bad("%s: leave the version (/v1, /v1beta) out of upstream; it is part of each request", where)
	}
	for _, a := range s.Allow {
		if !allowRE.MatchString(a) || strings.Contains(strings.TrimSuffix(a, "/*"), "*") {
			bad("%s: allow entry %q must look like \"POST /v1/rerank\" or \"GET /files/*\"", where, a)
		}
	}
	if s.Type == "custom" && len(s.Allow) == 0 {
		bad("%s: a custom service needs an allow list of endpoints", where)
	}
	if s.Type == "custom" && len(s.Models) > 0 {
		bad("%s: models does not work with type custom", where)
	}
	if s.KeyEnv != "" && s.KeyFile != "" {
		bad("%s: set key_env or key_file, not both", where)
	}
}

// Key returns the upstream's API key, or "" if the service has none.
func (s Service) Key() (string, error) {
	switch {
	case s.KeyEnv != "":
		if v := strings.TrimSpace(os.Getenv(s.KeyEnv)); v != "" {
			return v, nil
		}
		return "", fmt.Errorf("service %s: environment variable %s is empty", s.Name, s.KeyEnv)
	case s.KeyFile != "":
		b, err := os.ReadFile(os.ExpandEnv(s.KeyFile))
		if err != nil {
			return "", fmt.Errorf("service %s: %w", s.Name, err)
		}
		if v := strings.TrimSpace(string(b)); v != "" {
			return v, nil
		}
		return "", fmt.Errorf("service %s: %s is empty", s.Name, s.KeyFile)
	}
	return "", nil
}

// IsLoopback reports whether a host or host:port is this machine.
func IsLoopback(hostport string) bool {
	host, _, err := net.SplitHostPort(hostport)
	if err != nil {
		host = hostport
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return host == "localhost" || (ip != nil && ip.IsLoopback())
}
