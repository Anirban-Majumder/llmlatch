package proxy

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/Anirban-Majumder/llmlatch/internal/config"
)

var modelLists = map[string]string{
	"openai": "/v1/models", "ollama": "/api/tags", "anthropic": "/v1/models", "gemini": "/v1beta/models",
}

// Probe asks an LLM server for its model list, with the key that apps' requests
// would get.
func Probe(ctx context.Context, cfg config.Service) error {
	s, err := newService(cfg)
	if err != nil {
		return err
	}
	list, hasList := modelLists[cfg.Type]
	url := cfg.Upstream + list
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	if s.key != "" {
		req.Header.Set(s.api.keyHeader, s.key)
	}
	if cfg.Type == "anthropic" {
		req.Header.Set("Anthropic-Version", "2023-06-01")
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	res.Body.Close()
	switch code := res.StatusCode; {
	case code < 300:
		return nil
	case (code == http.StatusUnauthorized || code == http.StatusForbidden) && s.key == "":
		return errors.New("it needs an API key; set key_file")
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		return errors.New("it refused the API key")
	case code == http.StatusNotFound && (!hasList || cfg.Type == "anthropic"):
		return nil // it answers, and not every server of this kind has a model list
	case code == http.StatusNotFound:
		return fmt.Errorf("there is no model list at %s; check type and upstream", url)
	case !hasList && code < 500:
		return nil
	}
	return fmt.Errorf("%s answered %s", url, res.Status)
}
