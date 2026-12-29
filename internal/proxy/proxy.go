// Package proxy lets verified apps reach the configured LLM servers, and
// nothing else.
package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/semaphore"
	"golang.org/x/time/rate"

	"github.com/Anirban-Majumder/llmlatch/internal/config"
	"github.com/Anirban-Majumder/llmlatch/internal/identity"
)

// statusDeny is Nginx's code for closing a connection without a response.
const statusDeny = 444

// minBodyMemory is the least memory that all checked request bodies together may
// use at one time.
var minBodyMemory int64 = 128 << 20 // changed in tests

var responseHeaders = []string{"Content-Type", "Content-Length", "Retry-After"}

type service struct {
	name, kind, path string
	upstream         *url.URL
	api              api
	apps             []string
	routes           []string
	models           *regexp.Regexp // nil allows every model
	requestHeaders   []string
	key              string
}

type Handler struct {
	verifier *identity.Verifier
	services []*service // longest path first
	limits   config.Limits
	onDeny   string
	proxy    *httputil.ReverseProxy
	// memory is shared by the bodies that are being checked for their model.
	memory *semaphore.Weighted

	mu    sync.Mutex
	usage map[string]*usage
}

type usage struct {
	rate  *rate.Limiter
	slots chan struct{} // nil when there is no limit
}

// target is where a request goes, passed to the reverse proxy in its context.
type target struct {
	service *service
	path    string
}

type targetKey struct{}

func New(cfg *config.Config, v *identity.Verifier) (*Handler, error) {
	h := &Handler{verifier: v, limits: cfg.Limits, onDeny: cfg.OnDeny, usage: map[string]*usage{},
		memory: semaphore.NewWeighted(max(minBodyMemory, cfg.Limits.MaxBodyMB<<20))}
	for _, sc := range cfg.Services {
		s, err := newService(sc)
		if err != nil {
			return nil, err
		}
		h.services = append(h.services, s)
	}
	slices.SortFunc(h.services, func(a, b *service) int { return len(b.path) - len(a.path) })

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DisableCompression = true
	transport.MaxIdleConnsPerHost = 64
	// Local models can take minutes to load before the first token.
	transport.ResponseHeaderTimeout = 10 * time.Minute

	h.proxy = &httputil.ReverseProxy{
		Transport:     withoutTrailers{transport},
		FlushInterval: -1, // send streamed tokens on immediately
		ErrorLog:      slog.NewLogLogger(slog.Default().Handler(), slog.LevelWarn),
		Rewrite: func(r *httputil.ProxyRequest) {
			t := r.In.Context().Value(targetKey{}).(target)
			u := *t.service.upstream
			u.Path += t.path
			u.RawQuery = t.service.filterQuery(r.In.URL.Query())
			r.Out.URL = &u
			r.Out.Host = u.Host
			r.Out.Header = pick(r.In.Header, t.service.requestHeaders)
			r.Out.Trailer = nil // some servers treat trailers like headers
			// The caller's token stops here; the upstream only sees its own key.
			for _, name := range tokenHeaders {
				r.Out.Header.Del(name)
			}
			if t.service.key != "" {
				r.Out.Header.Set(t.service.api.keyHeader, t.service.key)
			}
		},
		ModifyResponse: func(r *http.Response) error {
			if r.StatusCode == statusDeny {
				return errors.New("upstream answered 444")
			}
			r.Header = pick(r.Header, responseHeaders)
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			s := r.Context().Value(targetKey{}).(target).service
			var tooLarge *http.MaxBytesError
			switch {
			case errors.As(err, &tooLarge):
				s.fail(w, r, http.StatusRequestEntityTooLarge, "request body is too large")
			case errors.Is(err, context.Canceled):
				w.WriteHeader(499) // the caller has gone; this is only for the log
			default:
				slog.Error("upstream request failed", "service", s.name, "error", err)
				s.fail(w, r, http.StatusBadGateway, "the model server is unavailable")
			}
		},
	}
	return h, nil
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	// A stranger can put anything in the header, so it is logged under a name of
	// its own, and only if it is an address.
	client := []any{"client", r.RemoteAddr}
	if ip := net.ParseIP(r.Header.Get("X-Real-Ip")); ip != nil {
		client = append(client, "x_real_ip", ip.String())
	}

	id, err := h.verifier.Verify(r.Context(), findToken(r.Header))
	if err != nil {
		slog.Warn("dropped", append([]any{"reason", err.Error()}, client...)...)
		h.deny(w)
		return
	}

	// The caller is a known app from here on, so it gets real error messages.
	rec := &statusRecorder{ResponseWriter: w}
	defer func() {
		slog.Info("request", append([]any{"app", id.App, "from", id.Detail, "method", r.Method, "path", r.URL.Path,
			"status", rec.status, "ms", time.Since(start).Milliseconds()}, client...)...)
	}()

	s, path := h.route(r.URL)
	if s == nil || (len(s.apps) > 0 && !slices.Contains(s.apps, id.App)) {
		(&service{}).fail(rec, r, http.StatusNotFound, "there is no service for this app at "+r.URL.Path)
		return
	}
	model, status := s.find(r.Method, path)
	switch {
	case status == http.StatusMethodNotAllowed:
		s.fail(rec, r, status, "wrong HTTP method for "+r.URL.Path)
		return
	case status != 0:
		s.fail(rec, r, status, r.URL.Path+" is not a shared endpoint")
		return
	case model != "" && !s.modelAllowed(model):
		s.fail(rec, r, http.StatusForbidden, "model "+model+" is not allowed")
		return
	}
	maxBody := h.limits.MaxBodyMB << 20
	if r.ContentLength > maxBody {
		s.fail(rec, r, http.StatusRequestEntityTooLarge, "request body is too large")
		return
	}

	u := h.usageOf(id.LimitKey)
	if !u.rate.Allow() {
		rec.Header().Set("Retry-After", "5")
		s.fail(rec, r, http.StatusTooManyRequests, "rate limit reached")
		return
	}
	if u.slots != nil {
		select {
		case u.slots <- struct{}{}:
			defer func() { <-u.slots }()
		default:
			rec.Header().Set("Retry-After", "5")
			s.fail(rec, r, http.StatusTooManyRequests, "too many requests at once")
			return
		}
	}

	r.Body = http.MaxBytesReader(rec, r.Body, maxBody)
	if s.models != nil && r.Method != http.MethodGet {
		done, ok := h.checkBody(rec, r, s, model, maxBody)
		defer done()
		if !ok {
			return
		}
	}
	h.proxy.ServeHTTP(rec, r.WithContext(context.WithValue(r.Context(), targetKey{}, target{s, path})))
}

// checkBody reads the body and applies the model list to it. The caller must run
// done when the request is over.
func (h *Handler) checkBody(w http.ResponseWriter, r *http.Request, s *service, model string, maxBody int64) (done func(), ok bool) {
	size := r.ContentLength
	if size < 0 {
		size = maxBody
	}
	if h.memory.Acquire(r.Context(), size) != nil {
		return func() {}, false // the caller has gone
	}
	done = sync.OnceFunc(func() { h.memory.Release(size) })

	// A slow upload must not keep its share of the memory for ever.
	conn := http.NewResponseController(w)
	conn.SetReadDeadline(time.Now().Add(2 * time.Minute))
	data, err := readAll(r.Body, r.ContentLength)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			s.fail(w, r, http.StatusRequestEntityTooLarge, "request body is too large")
		} else {
			s.fail(w, r, http.StatusBadRequest, "could not read the request body")
		}
		return done, false
	}
	conn.SetReadDeadline(time.Time{})

	if status, err := s.checkModel(data, model); err != nil {
		s.fail(w, r, status, err.Error())
		return done, false
	}
	r.Body = &checkedBody{data, done}
	r.ContentLength = int64(len(data))
	// It was checked as JSON, so the LLM server must not read it as anything else.
	r.Header.Set("Content-Type", "application/json")
	return done, true
}

// readAll does not need more memory than the body when its size is known.
func readAll(r io.Reader, size int64) ([]byte, error) {
	if size < 0 {
		return io.ReadAll(r)
	}
	b := make([]byte, size)
	_, err := io.ReadFull(r, b)
	return b, err
}

// checkedBody gives its memory back once it has been sent on, because the answer
// can take minutes. It cannot wait for Close: the reverse proxy delays that until
// the answer is complete.
type checkedBody struct {
	data    []byte
	release func()
}

func (b *checkedBody) Read(p []byte) (int, error) {
	if len(b.data) == 0 {
		b.data = nil
		b.release()
		return 0, io.EOF
	}
	n := copy(p, b.data)
	b.data = b.data[n:]
	return n, nil
}

func (b *checkedBody) Close() error { return nil }

// withoutTrailers hides the trailers of an answer, which could carry headers that
// are not on the list. It has to return a copy, because the original gets its
// trailers later, while the body is being read.
type withoutTrailers struct{ http.RoundTripper }

func (t withoutTrailers) RoundTrip(r *http.Request) (*http.Response, error) {
	res, err := t.RoundTripper.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	answer := *res
	answer.Trailer = nil
	return &answer, nil
}

// deny ends a request without telling the caller anything.
func (h *Handler) deny(w http.ResponseWriter) {
	// Otherwise the server waits for the rest of the body before it closes the
	// connection, and a stranger who never sends it could keep it open.
	http.NewResponseController(w).SetReadDeadline(time.Now())
	if h.onDeny == config.Deny444 {
		w.WriteHeader(statusDeny)
		return
	}
	panic(http.ErrAbortHandler) // closes the connection without a response
}

// route finds the service for a URL and the path within it.
func (h *Handler) route(u *url.URL) (*service, string) {
	for _, s := range h.services {
		if rest, ok := strings.CutPrefix(u.Path, s.path); ok && strings.HasPrefix(rest, "/") {
			if !cleanPath(u) {
				rest = "" // matches no endpoint
			}
			return s, rest
		}
	}
	return nil, ""
}

// usageOf is only called for verified apps, so the map stays small.
func (h *Handler) usageOf(key string) *usage {
	h.mu.Lock()
	defer h.mu.Unlock()
	u, ok := h.usage[key]
	if !ok {
		u = &usage{rate: rate.NewLimiter(rate.Inf, 0)}
		if h.limits.RequestsPerMinute > 0 {
			u.rate = rate.NewLimiter(rate.Limit(float64(h.limits.RequestsPerMinute)/60), h.limits.Burst)
		}
		if h.limits.Concurrent > 0 {
			u.slots = make(chan struct{}, h.limits.Concurrent)
		}
		h.usage[key] = u
	}
	return u
}

// tokenHeaders are the places where LLM SDKs put their API key.
var tokenHeaders = []string{"X-Goog-Api-Key", "X-Api-Key", "Authorization"}

func findToken(h http.Header) string {
	for _, name := range tokenHeaders {
		if v := h.Get(name); v != "" {
			if len(v) > 7 && strings.EqualFold(v[:7], "Bearer ") {
				v = v[7:]
			}
			// SDKs insist on an API key, so a placeholder may sit in one header
			// and the token in another.
			if strings.Count(v, ".") == 2 {
				return v
			}
		}
	}
	return ""
}

func pick(from http.Header, names []string) http.Header {
	to := http.Header{}
	for _, n := range names {
		if v := from.Values(n); len(v) > 0 {
			to[http.CanonicalHeaderKey(n)] = v
		}
	}
	return to
}

var geminiStatus = map[int]string{
	400: "INVALID_ARGUMENT", 403: "PERMISSION_DENIED", 404: "NOT_FOUND", 405: "INVALID_ARGUMENT",
	413: "INVALID_ARGUMENT", 429: "RESOURCE_EXHAUSTED", 502: "UNAVAILABLE",
}

// fail answers in the error format of the API being used, so SDKs show the
// message.
func (s *service) fail(w http.ResponseWriter, r *http.Request, code int, message string) {
	message = "llmlatch: " + message
	var body any
	switch {
	case s.kind == "gemini":
		body = map[string]any{"error": map[string]any{"code": code, "status": geminiStatus[code], "message": message}}
	case s.kind == "anthropic" || strings.HasSuffix(r.URL.Path, "/v1/messages"):
		body = map[string]any{"type": "error", "error": map[string]any{"type": "invalid_request_error", "message": message}}
	case s.kind == "ollama" && strings.HasPrefix(strings.TrimPrefix(r.URL.Path, s.path), "/api/"):
		body = map[string]any{"error": message}
	default:
		body = map[string]any{"error": map[string]any{"message": message, "type": "llmlatch_error", "code": code}}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(body)
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	if code < 200 {
		return // interim answers would bring headers that are not on the list
	}
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

// Unwrap lets the reverse proxy reach the real writer's Flush.
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }
