package identity

import (
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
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
		"no iat":                    signClaims(t, secret, c{"iat": nil, "exp": time.Now().Add(5 * time.Minute).Unix()}),
		"from the future":           signClaims(t, secret, c{"iat": time.Now().Add(5 * time.Minute).Unix(), "exp": time.Now().Add(9 * time.Minute).Unix()}),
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
	return signClaims(t, secret, c{"aud": audience, "exp": time.Now().Add(life).Unix()})
}

func signClaims(t *testing.T, secret string, changes c) string {
	t.Helper()
	app, encoded, _ := strings.Cut(secret, ".")
	der, _ := base64.RawURLEncoding.DecodeString(encoded)
	key, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		t.Fatal(err)
	}
	return testissuer.Sign(t, jwt.SigningMethodES256, key, "", testissuer.Claims("llmlatch:"+app, audience, changes))
}

func TestSignTokenRefusesUselessTokens(t *testing.T) {
	secret, _, _ := GenerateKey("vps")
	for _, life := range []time.Duration{0, -time.Minute, 10 * time.Minute, time.Hour} {
		if _, err := SignToken(secret, audience, life); err == nil {
			t.Errorf("%s: no error", life)
		}
	}
}

// An issuer replaces its keys from time to time. Apps must not notice.
func TestNewKeysAreFoundWhenTheIssuerRotates(t *testing.T) {
	var rotated atomic.Bool
	old, replacement := testissuer.New(t), testissuer.NewWithKey(t, "k2", testissuer.Stranger)
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(50 * time.Millisecond) // real issuers are not instant
		if r.URL.Path != "/jwks" {
			json.NewEncoder(w).Encode(map[string]string{"issuer": srv.URL, "jwks_uri": srv.URL + "/jwks"})
			return
		}
		from := old
		if rotated.Load() {
			from = replacement
		}
		res, err := http.Get(from + "/jwks")
		if err != nil {
			t.Error(err)
			return
		}
		defer res.Body.Close()
		io.Copy(w, res.Body)
	}))
	defer srv.Close()
	v := verifier(t, config.App{Name: "a", OIDC: &config.OIDC{Issuer: srv.URL, Claims: map[string]config.Values{"x": {"y"}}}})
	token := testissuer.Sign(t, jwt.SigningMethodRS256, testissuer.Stranger, "k2", testissuer.Claims(srv.URL, audience, c{"x": "y"}))
	rotated.Store(true)

	// The first caller hangs up during the download, which must not spoil it for
	// the next one.
	gone, hangUp := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer hangUp()
	v.Verify(gone, token)
	if _, err := v.Verify(t.Context(), token); err != nil {
		t.Error(err)
	}
}

func TestIssuerDocumentsAreChecked(t *testing.T) {
	var document map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/x/.well-known/openid-configuration" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		json.NewEncoder(w).Encode(document)
	}))
	defer srv.Close()
	keys := testissuer.New(t) + "/jwks"
	for name, tc := range map[string]struct{ issuer, document, jwks, want string }{
		"good":               {"/x", "/x", keys, ""},
		"ends with a slash":  {"/x/", "/x/", keys, ""},
		"someone else's":     {"/x", "/y", keys, "belongs to issuer"},
		"keys without https": {"/x", "/x", "http://keys.example.com/jwks", "unusable jwks_uri"},
	} {
		document = map[string]string{"issuer": srv.URL + tc.document, "jwks_uri": tc.jwks}
		_, err := loadKeys(t.Context(), srv.URL+tc.issuer)
		if (tc.want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want %q", name, err, tc.want)
		}
	}
}

func TestFailedLoadsLeaveNothingRunning(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/jwks" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		json.NewEncoder(w).Encode(map[string]string{"issuer": srv.URL, "jwks_uri": srv.URL + "/jwks"})
	}))
	defer srv.Close()
	before := runtime.NumGoroutine()
	for range 20 {
		if _, err := loadKeys(t.Context(), srv.URL); err == nil {
			t.Fatal("no error")
		}
	}
	for range 100 {
		if runtime.NumGoroutine() < before+10 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Errorf("%d goroutines before, %d after", before, runtime.NumGoroutine())
}

func TestWaitOnlyNamesBrokenIssuers(t *testing.T) {
	v := verifier(t, config.App{Name: "a", OIDC: &config.OIDC{Issuer: testissuer.New(t), Claims: map[string]config.Values{"x": {"y"}}}})
	over, cancel := context.WithCancel(t.Context())
	cancel()
	for range 200 {
		if err := v.Wait(over); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLargeNumbersAreNotRounded(t *testing.T) {
	issuer := testissuer.New(t)
	v := verifier(t, config.App{Name: "a", OIDC: &config.OIDC{Issuer: issuer, Claims: map[string]config.Values{"id": {"9007199254740992"}}}})
	for id, want := range map[string]bool{"9007199254740992": true, "9007199254740993": false, "9007199254740992.4": false} {
		_, err := v.Verify(t.Context(), testissuer.Sign(t, jwt.SigningMethodRS256, testissuer.Key, "k1", testissuer.Claims(issuer, audience, c{"id": json.Number(id)})))
		if (err == nil) != want {
			t.Errorf("%s: %v", id, err)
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
