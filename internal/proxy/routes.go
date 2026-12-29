package proxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"iter"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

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

// checkModel applies the model list to a JSON body. inPath is the model from the
// URL, or "" if the body has to name it. It refuses anything that the LLM server
// could read as a request for a different model than the one checked here.
func (s *service) checkModel(body []byte, inPath string) (status int, err error) {
	if !json.Valid(body) || !utf8.Valid(body) || bytes.TrimLeft(body, " \t\r\n")[0] != '{' {
		return http.StatusBadRequest, errors.New("the body must be a JSON object, because this service only allows some models")
	}
	model, named := inPath, 0
	for key, value := range fields(body) {
		key = strings.ToLower(key)
		switch {
		case key == "model" && inPath == "":
			named++
			if json.Unmarshal(value, &model) != nil {
				return http.StatusBadRequest, errors.New("model must be a text")
			}
		case key == "models" || strings.HasSuffix(key, "fallbacks"):
			return http.StatusBadRequest, errors.New(key + " is not allowed, because this service only allows some models")
		}
	}
	if inPath == "" && (named != 1 || model == "") {
		return http.StatusBadRequest, errors.New("the body must name one model")
	}
	if !s.modelAllowed(model) {
		return http.StatusForbidden, errors.New("model " + model + " is not allowed")
	}
	return 0, nil
}

// fields yields the top level of a valid JSON object, including repeated keys.
// Unlike json.Decoder it does not copy the values, which can be large images.
func fields(object []byte) iter.Seq2[string, []byte] {
	return func(yield func(string, []byte) bool) {
		i := bytes.IndexByte(object, '{') + 1
		// next returns the end of the text or value that starts at i.
		next := func(i int) int {
			depth := 0
			for ; i < len(object); i++ {
				switch object[i] {
				case '"':
					for i++; object[i] != '"'; i++ {
						if object[i] == '\\' {
							i++
						}
					}
				case '{', '[':
					depth++
				case '}', ']':
					if depth == 0 {
						return i
					}
					depth--
				case ',', ':':
					if depth == 0 {
						return i
					}
				}
			}
			return i
		}
		for object[i-1] != '}' {
			end := next(i)
			if object[end] != ':' {
				return // an empty object
			}
			var key string
			if json.Unmarshal(object[i:end], &key) != nil {
				return
			}
			start := end + 1
			end = next(start)
			if !yield(key, object[start:end]) {
				return
			}
			i = end + 1
		}
	}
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
