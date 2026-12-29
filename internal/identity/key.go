package identity

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/Anirban-Majumder/llmlatch/internal/config"
)

// Apps on platforms without an identity service sign their own tokens. The app
// holds a P-256 private key; the config holds the public key. P-256 because
// every JavaScript runtime can sign with it.
const (
	keyIssuer = "llmlatch:"
	// maxKeyTokenLife limits how long a leaked token is useful.
	maxKeyTokenLife = 10 * time.Minute
	// clockSkew is how far iat is set back, for apps whose clock is a bit fast.
	clockSkew = time.Minute
)

func (v *Verifier) addKey(audience, app, encoded string) error {
	der, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return errors.New("public_key is not valid; copy it from \"llmlatch keygen\"")
	}
	parsed, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return errors.New("public_key is not valid; copy it from \"llmlatch keygen\"")
	}
	pub, ok := parsed.(*ecdsa.PublicKey)
	if !ok || pub.Curve != elliptic.P256() {
		return errors.New("public_key must be a P-256 key from \"llmlatch keygen\"")
	}
	v.sources[keyIssuer+app] = &source{
		key: func(context.Context) (jwt.Keyfunc, error) {
			return func(*jwt.Token) (any, error) { return pub, nil }, nil
		},
		parser: jwt.NewParser(
			jwt.WithValidMethods([]string{"ES256"}),
			jwt.WithIssuer(keyIssuer+app), jwt.WithAudience(audience),
			jwt.WithExpirationRequired(), jwt.WithIssuedAt(), jwt.WithLeeway(leeway),
		),
		rules: []rule{{app, func(c jwt.MapClaims) (Identity, error) {
			iat, err := c.GetIssuedAt()
			if err != nil || iat == nil {
				return Identity{}, errors.New("the token has no iat")
			}
			exp, _ := c.GetExpirationTime()
			if exp.Sub(iat.Time) > maxKeyTokenLife {
				return Identity{}, fmt.Errorf("the token is valid for longer than %s", maxKeyTokenLife)
			}
			return Identity{App: app, LimitKey: app}, nil
		}}},
	}
	return nil
}

// GenerateKey returns the secret for the app and the public_key for the config.
// The secret starts with the app's name, so it is all the app needs.
func GenerateKey(app string) (secret, public string, err error) {
	if !config.ValidName(app) {
		return "", "", fmt.Errorf("app name %q must be lowercase letters, digits and dashes", app)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", "", err
	}
	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return "", "", err
	}
	pub, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return "", "", err
	}
	return app + "." + base64.RawURLEncoding.EncodeToString(private), base64.StdEncoding.EncodeToString(pub), nil
}

// SignToken does what the client library does, for testing from a shell.
func SignToken(secret, audience string, life time.Duration) (string, error) {
	app, encoded, ok := strings.Cut(strings.TrimSpace(secret), ".")
	der, err := base64.RawURLEncoding.DecodeString(encoded)
	if !ok || err != nil {
		return "", errors.New("that is not a key from \"llmlatch keygen\"")
	}
	key, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return "", errors.New("that is not a key from \"llmlatch keygen\"")
	}
	if life <= 0 || life > maxKeyTokenLife-clockSkew {
		return "", fmt.Errorf("a token can be valid for at most %s", maxKeyTokenLife-clockSkew)
	}
	now := time.Now()
	return jwt.NewWithClaims(jwt.SigningMethodES256, jwt.MapClaims{
		"iss": keyIssuer + app, "aud": audience, "iat": now.Add(-clockSkew).Unix(), "exp": now.Add(life).Unix(),
	}).SignedString(key)
}
