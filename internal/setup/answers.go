package setup

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/Anirban-Majumder/llmlatch/internal/config"
)

// These check one answer each, and accept what people really paste.

func anything(s string) (string, error) { return s, nil }

func oneOf(allowed ...string) func(string) (string, error) {
	return func(s string) (string, error) {
		if slices.Contains(allowed, s) {
			return s, nil
		}
		return "", errors.New("must be one of " + strings.Join(allowed, ", "))
	}
}

func cleanName(s string) (string, error) {
	if !config.ValidName(s) {
		return "", errors.New("use lowercase letters, digits and dashes, such as my-app")
	}
	return s, nil
}

// cleanServer accepts localhost:11434 as well as http://localhost:11434/v1.
func cleanServer(s string) (string, error) {
	if !strings.Contains(s, "://") {
		s = "http://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" {
		return "", errors.New("use an address such as http://127.0.0.1:11434")
	}
	s = strings.TrimRight(u.Scheme+"://"+u.Host+u.Path, "/")
	return strings.TrimSuffix(strings.TrimSuffix(s, "/v1"), "/v1beta"), nil
}

// cleanURL returns the origin of a public URL.
func cleanURL(s string) (string, error) {
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	switch {
	case err != nil || u.Hostname() == "":
		return "", errors.New("use an address such as https://llm.example.com")
	case u.Scheme != "https" && !config.IsLoopback(u.Host):
		return "", errors.New("it must start with https://, because tokens may not travel unencrypted")
	case strings.Trim(u.Path, "/") != "" || u.RawQuery != "":
		return "", errors.New("leave out everything after the host name")
	}
	return u.Scheme + "://" + u.Host, nil
}

var (
	teamRE   = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
	teamIDRE = regexp.MustCompile(`^team_[A-Za-z0-9]+$`)
	claimRE  = regexp.MustCompile(`^[A-Za-z0-9_./:-]+$`)
)

// cleanTeam accepts the slug and any vercel.com address that contains it.
func cleanTeam(s string) (string, error) {
	s = strings.TrimPrefix(strings.TrimPrefix(s, "https://"), "http://")
	s = strings.TrimPrefix(s, "vercel.com/")
	s, _, _ = strings.Cut(s, "/")
	if !teamRE.MatchString(s) || strings.HasPrefix(s, "team_") {
		return "", errors.New("use the part after vercel.com/ in your team's address, such as acme")
	}
	return s, nil
}

func cleanTeamID(s string) (string, error) {
	if !teamIDRE.MatchString(s) {
		return "", errors.New("it starts with team_, and is in Vercel under Team Settings, General")
	}
	return s, nil
}

func cleanIssuer(s string) (string, error) {
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Hostname() == "" || (u.Scheme != "https" && !config.IsLoopback(u.Host)) {
		return "", errors.New("use an https address, such as https://oidc.fly.io/acme")
	}
	return s, nil
}

func cleanClaim(s string) (string, error) {
	name, value, _ := strings.Cut(s, "=")
	name, value = strings.TrimSpace(name), strings.TrimSpace(value)
	if !claimRE.MatchString(name) || value == "" {
		return "", fmt.Errorf("%q must look like app_name=my-app", s)
	}
	return name + "=" + value, nil
}
