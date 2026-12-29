// Package identity works out which app sent a request.
//
// Every caller proves itself with a short-lived signed token (a JWT). The
// signature comes either from the platform the app runs on, through OpenID
// Connect, or from a key pair whose public half is in the config.
package identity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/Anirban-Majumder/llmlatch/internal/config"
)

const leeway = 30 * time.Second

var vercelIssuer = "https://oidc.vercel.com/" // changed in tests

// Identity is a verified caller.
type Identity struct {
	App string
	// Detail narrows it down for the log, such as the Vercel project.
	Detail string
	// LimitKey groups the requests that share one set of limits.
	LimitKey string
}

// rule decides whether verified claims belong to an app.
type rule struct {
	app   string
	match func(jwt.MapClaims) (Identity, error)
}

// source is one token issuer and the apps that rely on it.
type source struct {
	parser *jwt.Parser
	key    func(context.Context) (jwt.Keyfunc, error)
	remote *remoteKeys // nil for key pairs
	rules  []rule
}

type Verifier struct {
	sources map[string]*source // by the token's iss claim
}

func New(ctx context.Context, cfg *config.Config) (*Verifier, error) {
	v := &Verifier{sources: map[string]*source{}}
	for _, a := range cfg.Apps {
		switch {
		case a.Vercel != nil:
			v.addOIDC(ctx, cfg.Audience, vercelIssuer+a.Vercel.Team, vercelRule(a.Name, *a.Vercel))
		case a.OIDC != nil:
			v.addOIDC(ctx, cfg.Audience, a.OIDC.Issuer, claimsRule(a.Name, a.OIDC.Claims))
		default:
			if err := v.addKey(cfg.Audience, a.Name, a.PublicKey); err != nil {
				return nil, fmt.Errorf("app %s: %w", a.Name, err)
			}
		}
	}
	return v, nil
}

func (v *Verifier) addOIDC(ctx context.Context, audience, issuer string, r rule) {
	s, ok := v.sources[issuer]
	if !ok {
		remote := newRemoteKeys(ctx, issuer)
		s = &source{
			remote: remote,
			key:    remote.keyfunc,
			// No HMAC: with it, a public key could pass for a shared secret.
			parser: jwt.NewParser(
				jwt.WithValidMethods([]string{"RS256", "RS384", "RS512", "PS256", "ES256", "ES384", "EdDSA"}),
				jwt.WithIssuer(issuer), jwt.WithAudience(audience),
				jwt.WithExpirationRequired(), jwt.WithLeeway(leeway),
				jwt.WithJSONNumber(), // float64 would round large IDs
			),
		}
		v.sources[issuer] = s
	}
	s.rules = append(s.rules, r)
}

// Wait blocks until every issuer's keys are loaded, or ctx ends.
func (v *Verifier) Wait(ctx context.Context) error {
	var errs []error
	for issuer, s := range v.sources {
		if s.remote == nil {
			continue
		}
		select {
		case <-s.remote.loaded:
		case <-ctx.Done():
			if err := s.remote.problem(); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", issuer, err))
			}
		}
	}
	return errors.Join(errs...)
}

// Verify returns who a token belongs to. The error is for the log only; callers
// must not learn why they were refused.
func (v *Verifier) Verify(ctx context.Context, token string) (Identity, error) {
	if token == "" {
		return Identity{}, errors.New("no token")
	}
	// The issuer is only used to pick the key. Nothing is trusted until the
	// signature has been checked below.
	unverified := jwt.MapClaims{}
	if _, _, err := jwt.NewParser().ParseUnverified(token, unverified); err != nil {
		return Identity{}, errors.New("not a signed token")
	}
	issuer, _ := unverified.GetIssuer()
	s, ok := v.sources[issuer]
	if !ok {
		return Identity{}, fmt.Errorf("unknown issuer %.200q", issuer)
	}
	key, err := s.key(ctx)
	if err != nil {
		return Identity{}, err
	}
	claims := jwt.MapClaims{}
	if _, err := s.parser.ParseWithClaims(token, claims, key); err != nil {
		return Identity{}, err
	}
	var errs []error
	for _, r := range s.rules {
		id, err := r.match(claims)
		if err == nil {
			return id, nil
		}
		errs = append(errs, fmt.Errorf("app %s: %w", r.app, err))
	}
	return Identity{}, errors.Join(errs...)
}

func vercelRule(app string, cfg config.Vercel) rule {
	return rule{app, func(c jwt.MapClaims) (Identity, error) {
		project, projectID, env := text(c["project"]), text(c["project_id"]), text(c["environment"])
		switch {
		case text(c["owner_id"]) != cfg.TeamID:
			return Identity{}, fmt.Errorf("team %q is not allowed", text(c["owner_id"]))
		case projectID == "":
			return Identity{}, errors.New("the token has no project")
		case !slices.Contains(cfg.Projects, "*") && !slices.Contains(cfg.Projects, project) && !slices.Contains(cfg.Projects, projectID):
			return Identity{}, fmt.Errorf("project %q is not allowed", project)
		case !slices.Contains(cfg.Environments, env):
			return Identity{}, fmt.Errorf("environment %q of project %q is not allowed", env, project)
		}
		return Identity{App: app, Detail: project + " (" + env + ")", LimitKey: app + "/" + projectID}, nil
	}}
}

func claimsRule(app string, want map[string]config.Values) rule {
	return rule{app, func(c jwt.MapClaims) (Identity, error) {
		for name, allowed := range want {
			if got := text(c[name]); !slices.Contains(allowed, got) {
				return Identity{}, fmt.Errorf("claim %s is %q, want %s", name, got, strings.Join(allowed, " or "))
			}
		}
		return Identity{App: app, Detail: text(c["sub"]), LimitKey: app}, nil
	}}
}

// text turns a claim into a string. Lists and objects become "", which no rule
// accepts.
func text(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case bool:
		return fmt.Sprint(v)
	case json.Number:
		return v.String()
	}
	return ""
}
