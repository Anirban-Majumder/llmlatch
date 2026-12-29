package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func load(t *testing.T, text string) (*Config, error) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(file)
}

const valid = `
audience: https://llm.example.com
apps:
  - name: site
    vercel: {team: acme, team_id: team_1, projects: ["*"]}
services:
  - name: ollama
    type: ollama
    upstream: http://127.0.0.1:11434/
`

func TestDefaults(t *testing.T) {
	c, err := load(t, valid)
	if err != nil {
		t.Fatal(err)
	}
	s := c.Services[0]
	if c.Listen != "127.0.0.1:8484" || c.OnDeny != DenyClose || c.Limits.MaxBodyMB != 32 || s.Path != "/ollama" ||
		s.Upstream != "http://127.0.0.1:11434" || strings.Join(c.Apps[0].Vercel.Environments, ",") != "production" {
		t.Errorf("%+v", c)
	}
}

func TestExampleIsValid(t *testing.T) {
	if _, err := Load("../../config.example.yaml"); err != nil {
		t.Error(err)
	}
}

func TestMistakesAreReported(t *testing.T) {
	for change, want := range map[string]string{
		"audience: https://llm.example.com=>":                                                      "audience is required",
		"audience:=>audiense:":                                                                     "audiense",
		"projects: [\"*\"]=>project: site":                                                         "project",
		"projects: [\"*\"]=>projects: []":                                                          "projects is empty",
		"team_id: team_1=>team_id: acme":                                                           "team_id must start with",
		"audience: https://llm.example.com=>audience: https://vercel.com/acme":                     "Vercel's default",
		"apps:=>on_deny: drop\napps:":                                                              "on_deny must be",
		"apps:=>limits: {concurrent: -1}\napps:":                                                   "must not be negative",
		"apps:=>limits: {burst: 5}\napps:":                                                         "burst does nothing",
		"apps:=>limits:\napps:":                                                                    "limits is empty",
		"upstream: http://127.0.0.1:11434/=>upstream: http://u:p@127.0.0.1:1":                      "must not contain a password",
		"11434/=>11434/?key=x":                                                                     "must not contain a password",
		"type: ollama=>type: ollama\n    models:\n      # - llama3":                                "models is empty",
		"type: ollama=>type: ollama\n    models: []":                                               "models is empty",
		"type: ollama=>type: ollama\n    apps: []":                                                 "apps is empty",
		"type: ollama=>type: ollama\n    apps:":                                                    "apps is empty",
		"type: ollama=>type: custom\n    allow: [\"GET /x\"]\n    models: [a]":                     "models does not work",
		"type: ollama=>type: ollama\n    key_env: A\n    key_file: B":                              "not both",
		"services:=>  - {name: site, public_key: x}\nservices:":                                    "this name is used twice",
		"services:=>services:\n  - {name: ollama, type: ollama, path: /b, upstream: \"http://x\"}": "used twice",
		"services:=>services:\n  - {name: b, type: ollama, path: /ollama, upstream: \"http://x\"}": "used twice",
		"services:=>---\nservices:":                                                                "only one YAML document",
		"type: ollama=>type: olama":                                                                "type must be one of",
		"type: ollama=>type: custom":                                                               "needs an allow list",
		"11434/=>11434/v1":                                                                         "leave the version",
		"upstream: http://=>upstream: ":                                                            "upstream must look like",
		"type: ollama=>type: ollama\n    apps: [other]":                                            "no app called",
		"type: ollama=>type: ollama\n    path: /a/../b":                                            "path must look like",
		"type: ollama=>type: ollama\n    allow: [\"/v1/x\"]":                                       "allow entry",
		"type: ollama=>type: ollama\n    allow: [\"GET /*/x\"]":                                    "allow entry",
		"vercel: {team: acme, team_id: team_1, projects: [\"*\"]}=>public_key: \"\"":               "exactly one of",
		"vercel: {team: acme, team_id: team_1, projects: [\"*\"]}=>oidc: {issuer: \"https://accounts.google.com\"}":                   "claims is required",
		"vercel: {team: acme, team_id: team_1, projects: [\"*\"]}=>oidc: {issuer: \"http://issuer.example.com\", claims: {a: b}}":     "https URL",
		"vercel: {team: acme, team_id: team_1, projects: [\"*\"]}=>oidc: {issuer: \"https://issuer.example.com\", claims: {a: \"\"}}": "is empty",
	} {
		from, to, _ := strings.Cut(change, "=>")
		text := strings.Replace(valid, from, to, 1)
		if text == valid {
			t.Fatalf("%q changed nothing", change)
		}
		if _, err := load(t, text); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", change, err, want)
		}
	}
}

func TestServiceKey(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "k"), []byte("from-file\n"), 0o600)
	t.Setenv("LLMLATCH_TEST_DIR", dir)
	t.Setenv("LLMLATCH_TEST_KEY", "from-env")
	for want, s := range map[string]Service{
		"from-file": {KeyFile: "${LLMLATCH_TEST_DIR}/k"}, "from-env": {KeyEnv: "LLMLATCH_TEST_KEY"}, "": {},
	} {
		if got, err := s.Key(); got != want || err != nil {
			t.Errorf("got %q %v, want %q", got, err, want)
		}
	}
	// A missing key must not quietly turn into requests without one.
	for _, s := range []Service{{KeyFile: dir + "/none"}, {KeyEnv: "LLMLATCH_TEST_NONE"}} {
		if _, err := s.Key(); err == nil {
			t.Errorf("%+v: no error", s)
		}
	}
}
