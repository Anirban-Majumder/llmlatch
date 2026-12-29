package identity

import (
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/Anirban-Majumder/llmlatch/internal/config"
	"github.com/Anirban-Majumder/llmlatch/internal/testissuer"
)

const audience = "https://llm.example.com"

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

func verifier(t *testing.T, apps ...config.App) *Verifier {
	t.Helper()
	v, err := New(t.Context(), &config.Config{Audience: audience, Apps: apps})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := v.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	return v
}

type c = jwt.MapClaims

func TestVercel(t *testing.T) {
	vercelIssuer = testissuer.New(t) + "/"
	issuer := vercelIssuer + "ours"
	v := verifier(t, config.App{Name: "vercel", Vercel: &config.Vercel{
		Team: "ours", TeamID: "team_ours", Projects: []string{"site", "prj_by_id"}, Environments: []string{"production"}}})

	claims := func(changes c) c {
		base := c{"owner_id": "team_ours", "project": "site", "project_id": "prj_site", "environment": "production"}
		for k, val := range changes {
			base[k] = val
		}
		return testissuer.Claims(issuer, audience, base)
	}
	token := func(changes c) string {
		return testissuer.Sign(t, jwt.SigningMethodRS256, testissuer.Key, "k1", claims(changes))
	}
	publicKey, _ := x509.MarshalPKIXPublicKey(&testissuer.Key.PublicKey)
	valid, other := strings.Split(token(nil), "."), strings.Split(token(c{"project": "other"}), ".")

	for name, tc := range map[string]struct {
		token string
		ok    bool
	}{
		"valid":                    {token(nil), true},
		"project allowed by ID":    {token(c{"project": "renamed", "project_id": "prj_by_id"}), true},
		"empty":                    {"", false},
		"not a token":              {"sk-something", false},
		"signed by someone else":   {testissuer.Sign(t, jwt.SigningMethodRS256, testissuer.Stranger, "k1", claims(nil)), false},
		"unknown key ID":           {testissuer.Sign(t, jwt.SigningMethodRS256, testissuer.Stranger, "k2", claims(nil)), false},
		"payload swapped":          {valid[0] + "." + other[1] + "." + valid[2], false},
		"unsigned":                 {testissuer.Sign(t, jwt.SigningMethodNone, jwt.UnsafeAllowNoneSignatureType, "k1", claims(nil)), false},
		"HMAC with the public key": {testissuer.Sign(t, jwt.SigningMethodHS256, publicKey, "k1", claims(nil)), false},
		"another issuer":           {token(c{"iss": vercelIssuer + "theirs"}), false},
		"another audience":         {token(c{"aud": "https://vercel.com/ours"}), false},
		"another team":             {token(c{"owner_id": "team_theirs"}), false},
		"another project":          {token(c{"project": "x", "project_id": "prj_x"}), false},
		"no project":               {token(c{"project_id": nil}), false},
		"another environment":      {token(c{"environment": "preview"}), false},
		"expired":                  {token(c{"exp": time.Now().Add(-time.Minute).Unix()}), false},
		"no expiry":                {token(c{"exp": nil}), false},
		"not valid yet":            {token(c{"nbf": time.Now().Add(time.Hour).Unix()}), false},
	} {
		id, err := v.Verify(t.Context(), tc.token)
		if (err == nil) != tc.ok {
			t.Errorf("%s: %+v, %v", name, id, err)
		}
		if !tc.ok && id != (Identity{}) {
			t.Errorf("%s: refused, but returned %+v", name, id)
		}
	}
	id, _ := v.Verify(t.Context(), token(nil))
	if want := (Identity{"vercel", "site (production)", "vercel/prj_site"}); id != want {
		t.Errorf("got %+v, want %+v", id, want)
	}
}

func TestOIDCMatchesClaimsToApps(t *testing.T) {
	issuer := testissuer.New(t)
	v := verifier(t,
		config.App{Name: "one", OIDC: &config.OIDC{Issuer: issuer, Claims: map[string]config.Values{"app_name": {"one"}, "verified": {"true"}}}},
		config.App{Name: "two", OIDC: &config.OIDC{Issuer: issuer, Claims: map[string]config.Values{"app_name": {"two", "zwei"}, "id": {"1234567890123"}}}},
	)
	for want, claims := range map[string]c{
		"one": {"app_name": "one", "verified": true},
		"two": {"app_name": "zwei", "id": 1234567890123},
	} {
		id, err := v.Verify(t.Context(), testissuer.Sign(t, jwt.SigningMethodRS256, testissuer.Key, "k1", testissuer.Claims(issuer, audience, claims)))
		if err != nil || id.App != want {
			t.Errorf("%v: got %+v %v", claims, id, err)
		}
	}
	for _, claims := range []c{{}, {"app_name": "three"}, {"app_name": "one"}, {"app_name": "one", "verified": false}, {"app_name": []string{"one"}, "verified": true}} {
		if id, err := v.Verify(t.Context(), testissuer.Sign(t, jwt.SigningMethodRS256, testissuer.Key, "k1", testissuer.Claims(issuer, audience, claims))); err == nil {
			t.Errorf("%v was accepted as %+v", claims, id)
		}
	}
}

func TestKeyPairs(t *testing.T) {
	secret, public, err := GenerateKey("vps")
	if err != nil {
		t.Fatal(err)
	}
	otherSecret, otherPublic, _ := GenerateKey("other")
	v := verifier(t, config.App{Name: "vps", PublicKey: public}, config.App{Name: "other", PublicKey: otherPublic})
	sign := func(secret, audience string, life time.Duration) string {
		s, err := SignToken(secret, audience, life)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if id, err := v.Verify(t.Context(), sign(secret, audience, time.Minute)); err != nil || id.App != "vps" {
		t.Errorf("valid: %+v %v", id, err)
	}
	der, _ := base64.StdEncoding.DecodeString(public)
	for name, token := range map[string]string{
		"another app's key":         sign("vps."+strings.SplitN(otherSecret, ".", 2)[1], audience, time.Minute),
		"another audience":          sign(secret, "https://elsewhere", time.Minute),
		"valid for too long":        signFor(t, secret, audience, time.Hour),
		"expired":                   signFor(t, secret, audience, -time.Minute),
		"HMAC with the public key":  testissuer.Sign(t, jwt.SigningMethodHS256, der, "", testissuer.Claims("llmlatch:vps", audience, nil)),
		"RSA":                       testissuer.Sign(t, jwt.SigningMethodRS256, testissuer.Key, "", testissuer.Claims("llmlatch:vps", audience, nil)),
		"an app that doesn't exist": sign("ghost."+strings.SplitN(secret, ".", 2)[1], audience, time.Minute),
	} {
		if id, err := v.Verify(t.Context(), token); err == nil {
			t.Errorf("%s: accepted as %+v", name, id)
		}
	}
	if _, _, err := GenerateKey("Not.Valid"); err == nil {
		t.Error("a name that breaks the key format was accepted")
	}
}

// signFor signs tokens that SignToken refuses to make.
func signFor(t *testing.T, secret, audience string, life time.Duration) string {
	t.Helper()
	app, encoded, _ := strings.Cut(secret, ".")
	der, _ := base64.RawURLEncoding.DecodeString(encoded)
	key, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		t.Fatal(err)
	}
	return testissuer.Sign(t, jwt.SigningMethodES256, key, "", testissuer.Claims("llmlatch:"+app, audience, c{"exp": time.Now().Add(life).Unix()}))
}

func TestSignTokenRefusesUselessTokens(t *testing.T) {
	secret, _, _ := GenerateKey("vps")
	for _, life := range []time.Duration{0, -time.Minute, 10 * time.Minute, time.Hour} {
		if _, err := SignToken(secret, audience, life); err == nil {
			t.Errorf("%s: no error", life)
		}
	}
}

func TestStartsWhileTheIssuerIsDown(t *testing.T) {
	var up atomic.Bool
	real := testissuer.New(t)
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !up.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		json.NewEncoder(w).Encode(map[string]string{"issuer": srv.URL, "jwks_uri": real + "/jwks"})
	}))
	defer srv.Close()
	v, err := New(t.Context(), &config.Config{Audience: audience, Apps: []config.App{{Name: "a", OIDC: &config.OIDC{Issuer: srv.URL, Claims: map[string]config.Values{"x": {"y"}}}}}})
	if err != nil {
		t.Fatal(err)
	}
	token := testissuer.Sign(t, jwt.SigningMethodRS256, testissuer.Key, "k1", testissuer.Claims(srv.URL, audience, c{"x": "y"}))
	short, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if err := v.Wait(short); err == nil || !strings.Contains(err.Error(), "503") {
		t.Errorf("Wait: %v", err)
	}
	if _, err := v.Verify(t.Context(), token); err == nil {
		t.Error("accepted a token without having the keys")
	}
	up.Store(true)
	long, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := v.Wait(long); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Verify(t.Context(), token); err != nil {
		t.Errorf("after recovery: %v", err)
	}
}

// Without the limiter, made-up key IDs could tie up llmlatch and the issuer.
func TestUnknownKeyIDsAreRefusedQuickly(t *testing.T) {
	issuer := testissuer.New(t)
	v := verifier(t, config.App{Name: "a", OIDC: &config.OIDC{Issuer: issuer, Claims: map[string]config.Values{"x": {"y"}}}})
	token := testissuer.Sign(t, jwt.SigningMethodRS256, testissuer.Stranger, "made-up", testissuer.Claims(issuer, audience, nil))
	start := time.Now()
	for range 50 {
		if _, err := v.Verify(t.Context(), token); err == nil {
			t.Fatal("accepted")
		}
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("50 refusals took %s", d)
	}
}
