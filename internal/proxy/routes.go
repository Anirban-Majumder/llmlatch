package proxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/Anirban-Majumder/llmlatch/internal/config"
)

// api describes one kind of LLM server: the endpoints that run models, and how
// it expects its key. Endpoints that manage the server (pull or delete models,
// files, batches, settings) are left out on purpose.
type api struct {
	routes    []string // "METHOD /path"; a trailing /* matches anything below
	keyHeader string
	headers   []string            // extra request headers to pass on
	query     map[string][]string // allowed query parameters and values
	anyQuery  bool
	inPath    *regexp.Regexp // set when the model is part of the path
}

var openAIRoutes = []string{
	"POST /v1/chat/completions",
	"POST /v1/completions",
	"POST /v1/responses",
	"POST /v1/embeddings",
	"POST /v1/images/generations",
	"POST /v1/audio/speech",
	"POST /v1/audio/transcriptions",
	"GET /v1/models",
}

var apis = map[string]api{
	"openai": {routes: openAIRoutes, keyHeader: "Authorization"},
	"ollama": {
		keyHeader: "Authorization",
		routes: []string{
			"POST /api/chat", "POST /api/generate", "POST /api/embed", "POST /api/embeddings",
			"POST /api/show", "GET /api/tags", "GET /api/version",
			"POST /v1/chat/completions", "POST /v1/completions", "POST /v1/responses",
			"POST /v1/embeddings", "POST /v1/messages", "GET /v1/models",
		},
		headers: []string{"Anthropic-Version", "Anthropic-Beta"},
	},
	"anthropic": {
		keyHeader: "X-Api-Key",
		routes:    []string{"POST /v1/messages", "POST /v1/messages/count_tokens", "GET /v1/models"},
		headers:   []string{"Anthropic-Version", "Anthropic-Beta"},
		query:     map[string][]string{"beta": {"true"}},
	},
	"gemini": {
		keyHeader: "X-Goog-Api-Key",
		headers:   []string{"X-Goog-Api-Client"},
		query:     map[string][]string{"alt": {"sse"}},
		// No slash in the model: gateways read "provider/model" as a request for
		// another provider.
		inPath: regexp.MustCompile(`^/v1(?:beta)?/models/([a-z0-9][a-z0-9.\-]*):(?:generateContent|streamGenerateContent|embedContent|batchEmbedContents|countTokens)$`),
	},
	"custom": {keyHeader: "Authorization", anyQuery: true},
}

// find checks a request against the endpoints of a service. status is 0 when it
// is allowed.
func (s *service) find(method, path string) (model string, status int) {
	if s.api.inPath != nil {
		if m := s.api.inPath.FindStringSubmatch(path); m != nil {
			if method != http.MethodPost {
				return "", http.StatusMethodNotAllowed
			}
			return m[1], 0
		}
	}
	status = http.StatusNotFound
	for _, r := range s.routes {
		m, p, _ := strings.Cut(r, " ")
		prefix, wildcard := strings.CutSuffix(p, "*")
		if path != p && !(wildcard && strings.HasPrefix(path, prefix)) {
			continue
		}
		if m == method {
			return "", 0
		}
		status = http.StatusMethodNotAllowed
	}
	return "", status
}

// cleanPath refuses paths that the upstream might read differently than we do.
func cleanPath(u *url.URL) bool {
	raw := strings.ToLower(u.EscapedPath())
	if strings.Contains(raw, "%2f") || strings.Contains(raw, "%5c") || strings.ContainsAny(u.Path, "\\\x00") {
		return false
	}
	segments := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	for i, seg := range segments {
		if seg == "." || seg == ".." || (seg == "" && i < len(segments)-1) {
			return false
		}
	}
	return true
}

func (s *service) filterQuery(q url.Values) string {
	if s.api.anyQuery {
		return q.Encode()
	}
	out := url.Values{}
	for name, allowed := range s.api.query {
		if v := q.Get(name); slices.Contains(allowed, v) {
			out.Set(name, v)
		}
	}
	return out.Encode()
}

// compileModels turns patterns into one expression. Unlike path.Match, "*" also
// matches slashes, because model names contain them.
func compileModels(patterns []string) *regexp.Regexp {
	if len(patterns) == 0 {
		return nil
	}
	alts := make([]string, len(patterns))
	for i, p := range patterns {
		alts[i] = strings.ReplaceAll(regexp.QuoteMeta(strings.TrimSuffix(p, ":latest")), `\*`, `.*`)
	}
	return regexp.MustCompile(`^(?:` + strings.Join(alts, "|") + `)$`)
}

// modelAllowed treats "llama3" and "llama3:latest" as the same model, as Ollama
// does.
func (s *service) modelAllowed(model string) bool {
	return s.models == nil || s.models.MatchString(strings.TrimSuffix(model, ":latest"))
}

// modelInBody reads the model from a JSON request. It refuses anything that the
// upstream could read as a different model than the one checked here.
func modelInBody(body []byte) (string, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return "", errors.New("the body must be a JSON object, because this service only allows some models")
	}
	model, found := "", false
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return "", errors.New("the body is not valid JSON")
		}
		key, _ := t.(string)
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return "", errors.New("the body is not valid JSON")
		}
		switch {
		case strings.EqualFold(key, "model"):
			if found || json.Unmarshal(value, &model) != nil {
				return "", errors.New("the body must name one model")
			}
			found = true
		case strings.EqualFold(key, "models"), strings.EqualFold(key, "fallbacks"):
			return "", errors.New(key + " is not allowed, because this service only allows some models")
		}
	}
	if _, err := dec.Token(); err != nil || dec.More() {
		return "", errors.New("the body is not valid JSON")
	}
	if model == "" {
		return "", errors.New("the body must name a model")
	}
	return model, nil
}

func newService(cfg config.Service) (*service, error) {
	upstream, err := url.Parse(cfg.Upstream)
	if err != nil {
		return nil, err
	}
	key, err := cfg.Key()
	if err != nil {
		return nil, err
	}
	a := apis[cfg.Type]
	s := &service{
		name: cfg.Name, kind: cfg.Type, path: cfg.Path, upstream: upstream, api: a,
		apps:   cfg.Apps,
		routes: slices.Concat(a.routes, cfg.Allow),
		models: compileModels(cfg.Models),
		// Allowlists, so callers cannot steer a gateway with its own control
		// headers.
		requestHeaders: slices.Concat([]string{"Accept", "Content-Type", "User-Agent"}, a.headers, cfg.ForwardHeaders),
	}
	if key != "" && a.keyHeader == "Authorization" {
		key = "Bearer " + key
	}
	s.key = key
	return s, nil
}
