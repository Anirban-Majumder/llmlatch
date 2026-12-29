package identity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/MicahParks/keyfunc/v3"
	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/time/rate"

	"github.com/Anirban-Majumder/llmlatch/internal/config"
)

var client = &http.Client{Timeout: 10 * time.Second}

// remoteKeys loads an issuer's public keys and keeps them fresh. It retries in
// the background, so a platform outage at startup does not stop llmlatch.
type remoteKeys struct {
	issuer string
	loaded chan struct{} // closed once keys is set

	mu   sync.Mutex
	keys keyfunc.Keyfunc
	err  error
}

func newRemoteKeys(ctx context.Context, issuer string) *remoteKeys {
	r := &remoteKeys{issuer: issuer, loaded: make(chan struct{}), err: errors.New("still loading")}
	go func() {
		for wait := time.Second; ; wait = min(wait*2, time.Minute) {
			keys, err := loadKeys(ctx, issuer)
			r.mu.Lock()
			r.keys, r.err = keys, err
			r.mu.Unlock()
			if err == nil {
				close(r.loaded)
				return
			}
			slog.Error("could not load signing keys, will retry", "issuer", issuer, "error", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
		}
	}()
	return r
}

func (r *remoteKeys) problem() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.err
}

func (r *remoteKeys) keyfunc(ctx context.Context) (jwt.Keyfunc, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.keys == nil {
		return nil, fmt.Errorf("signing keys of %s are not loaded: %w", r.issuer, r.err)
	}
	// Looking for an unknown key may download the keys again. A caller that hangs
	// up must not cancel that for everyone else.
	return r.keys.KeyfuncCtx(context.WithoutCancel(ctx)), nil
}

func loadKeys(ctx context.Context, issuer string) (keys keyfunc.Keyfunc, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(issuer, "/")+"/.well-known/openid-configuration", nil)
	if err != nil {
		return nil, err
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s answered %s", req.URL, res.Status)
	}
	var doc struct {
		Issuer  string `json:"issuer"`
		JWKSURI string `json:"jwks_uri"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&doc); err != nil {
		return nil, fmt.Errorf("%s: %w", req.URL, err)
	}
	if doc.Issuer != issuer {
		return nil, fmt.Errorf("%s belongs to issuer %q; use that exact value", req.URL, doc.Issuer)
	}
	if u, err := url.Parse(doc.JWKSURI); err != nil || (u.Scheme != "https" && !config.IsLoopback(u.Host)) {
		return nil, fmt.Errorf("%s has an unusable jwks_uri %q", req.URL, doc.JWKSURI)
	}
	// On failure, end the refresh that keyfunc runs in the background.
	ctx, cancel := context.WithCancel(ctx)
	defer func() {
		if err != nil {
			cancel()
		}
	}()
	failOnFirst := false
	return keyfunc.NewDefaultOverrideCtx(ctx, []string{doc.JWKSURI}, keyfunc.Override{
		Client:                    client,
		HTTPTimeout:               client.Timeout,
		NoErrorReturnFirstHTTPReq: &failOnFirst,
		RefreshInterval:           time.Hour,
		// An unknown key ID usually means that the issuer has new keys, but
		// anyone can make one up. The limiter keeps that from turning into a
		// flood of requests to the issuer: callers that would have to wait for
		// longer than RateLimitWaitMax are refused at once. The same time also
		// has to be enough for the download itself.
		RefreshUnknownKID: rate.NewLimiter(rate.Every(30*time.Second), 1),
		RateLimitWaitMax:  5 * time.Second,
		RefreshErrorHandlerFunc: func(u string) func(context.Context, error) {
			return func(_ context.Context, err error) {
				slog.Error("could not refresh signing keys", "url", u, "error", err)
			}
		},
	})
}
