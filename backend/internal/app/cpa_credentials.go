package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"time"
)

// Prefer CPA Core's current v8 management route and fall back only when the
// current route is genuinely missing with a non-JSON 404 response.
func (a *App) keeperCompatibleRequest(ctx context.Context, cfg AppConfig, method, current, legacy string, query url.Values, body any) (*http.Response, []byte, error) {
	timeout := time.Duration(cfg.CodexKeeper.CPATimeoutSeconds) * time.Second
	response, payload, err := a.keeperRequest(ctx, cfg, method, current, query, body, timeout)
	if response != nil && response.StatusCode == http.StatusNotFound && legacy != "" && !json.Valid(payload) {
		return a.keeperRequest(ctx, cfg, method, legacy, query, body, timeout)
	}
	return response, payload, err
}
