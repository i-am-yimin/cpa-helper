package app

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	cpaConfigMaxBytes        = 8 << 20
	cpaConfigRequestMaxBytes = (cpaConfigMaxBytes * 2) + 1024
)

type cpaConfigPayload struct {
	Content    string `json:"content"`
	APIVersion int    `json:"api_version"`
	Revision   string `json:"revision"`
}

func (a *App) handleCPAConfig(w http.ResponseWriter, r *http.Request) error {
	if _, err := a.adminUser(r.Context(), r); err != nil {
		return err
	}

	cfg, err := a.loadConfig(r.Context())
	if err != nil {
		return err
	}
	timeout := time.Duration(cfg.CodexKeeper.CPATimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 30 * time.Second
	}

	switch r.Method {
	case http.MethodGet:
		content, err := a.loadCPAConfigYAML(r, cfg, timeout)
		if err != nil {
			return err
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, content)
		return nil
	case http.MethodPut:
		payload, err := decodeCPAConfigPayload(r)
		if err != nil {
			return err
		}
		if strings.TrimSpace(payload.Content) == "" {
			return validationError("CPA 配置内容不能为空")
		}
		if len(payload.Content) > cpaConfigMaxBytes {
			return validationError("CPA 配置内容超过大小限制")
		}
		// Probe the current API, but never replace the draft's revision with the
		// freshly read ETag: that would silently overwrite a concurrent edit.
		current, err := a.loadCPAConfigYAML(r, cfg, timeout)
		if err != nil {
			return err
		}
		if payload.APIVersion != current.APIVersion {
			return conflictError("CPA 配置接口已变更，请重新加载后再保存")
		}
		if current.APIVersion == 8 && !strongCPAConfigRevision(payload.Revision) {
			return conflictError("CPA 配置版本缺失，请重新加载后再保存")
		}
		draft, err := parseRoutingConfig(payload.Content)
		if err != nil {
			if current.APIVersion == 8 && payload.Revision != current.Revision {
				return conflictError("CPA 配置已被修改，请重新加载并核对后再保存")
			}
			return err
		}
		if draft.weighted() {
			previous, err := parseRoutingConfig(current.Content)
			if err != nil {
				return err
			}
			if !previous.weighted() || (draft.groupEnabled() && !previous.groupEnabled()) {
				phase, _ := a.groupSchedulerPhase(r.Context(), cfg)
				if draft.groupEnabled() || phase == "ready" || (phase == "unknown" && previous.groupEnabled()) {
					return validationError("分组调度插件不支持加权轮询，请选择轮询或优先填满")
				}
			}
		}
		path := "/v0/management/config.yaml"
		if current.APIVersion == 8 {
			path = "/v8/management/config.yaml"
		}
		headers := http.Header{}
		if payload.Revision != "" {
			headers.Set("If-Match", payload.Revision)
		}
		response, _, err := a.keeperRawRequest(
			r.Context(),
			cfg,
			http.MethodPut,
			path,
			nil,
			[]byte(payload.Content),
			"application/yaml",
			timeout,
			cpaConfigMaxBytes,
			headers,
		)
		if response != nil && (response.StatusCode == http.StatusPreconditionFailed || response.StatusCode == http.StatusPreconditionRequired) {
			return conflictError("CPA 配置已被修改，请重新加载并核对后再保存")
		}
		if err != nil {
			return err
		}
		content, err := a.loadCPAConfigYAML(r, cfg, timeout)
		if err != nil {
			return err
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, content)
		return nil
	default:
		return methodNotAllowed()
	}
}

func decodeCPAConfigPayload(r *http.Request) (cpaConfigPayload, error) {
	defer r.Body.Close()
	body, err := io.ReadAll(io.LimitReader(r.Body, cpaConfigRequestMaxBytes+1))
	if err != nil || len(body) > cpaConfigRequestMaxBytes {
		return cpaConfigPayload{}, validationError("CPA 配置请求超过大小限制")
	}
	var payload cpaConfigPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		return cpaConfigPayload{}, validationError("请求体不是有效 JSON")
	}
	return payload, nil
}

func (a *App) loadCPAConfigYAML(r *http.Request, cfg AppConfig, timeout time.Duration) (cpaConfigPayload, error) {
	for _, version := range []int{8, 0} {
		path := "/v8/management/config.yaml"
		if version == 0 {
			path = "/v0/management/config.yaml"
		}
		response, payload, err := a.keeperRawRequest(r.Context(), cfg, http.MethodGet, path, nil, nil, "", timeout, cpaConfigMaxBytes)
		if version == 8 && response != nil && response.StatusCode == http.StatusNotFound {
			continue
		}
		if err != nil {
			return cpaConfigPayload{}, err
		}
		revision := response.Header.Get("ETag")
		if version == 8 {
			revision = cpaConfigRevisionFromETag(revision)
			if revision == "" {
				return cpaConfigPayload{}, validationError("CPA V8 配置响应缺少有效版本，请检查 CPA Core 或反向代理配置")
			}
		}
		return cpaConfigPayload{Content: string(payload), APIVersion: version, Revision: revision}, nil
	}
	return cpaConfigPayload{}, notFoundError("CPA 配置接口不存在")
}

func strongCPAConfigRevision(value string) bool {
	// Core uses a quoted SHA-256. Do not accept weak tags, lists or wildcards.
	if len(value) != 66 || value[0] != '"' || value[len(value)-1] != '"' {
		return false
	}
	for _, c := range value[1 : len(value)-1] {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func cpaConfigRevisionFromETag(value string) string {
	// Core's application revision is the SHA-256 of the persisted config file,
	// independent of the JSON/YAML response representation. Compression proxies
	// may add W/ without changing that revision. Extract only this specific Core
	// token; writes still send the original quoted hash for Core's exact check.
	revision := strings.TrimPrefix(value, "W/")
	if strongCPAConfigRevision(revision) {
		return revision
	}
	return ""
}

// Inspect routing without re-serializing the original document or dropping unknown fields.
type routingConfig struct {
	Routing struct {
		Strategy string `yaml:"strategy"`
	} `yaml:"routing"`
	Plugins struct {
		Enabled bool `yaml:"enabled"`
		Configs struct {
			Scheduler struct {
				Enabled bool `yaml:"enabled"`
			} `yaml:"cpa-group-scheduler"`
		} `yaml:"configs"`
	} `yaml:"plugins"`
}

func (c routingConfig) weighted() bool {
	return strings.EqualFold(strings.TrimSpace(c.Routing.Strategy), "weighted-round-robin")
}

func (c routingConfig) groupEnabled() bool {
	return c.Plugins.Enabled && c.Plugins.Configs.Scheduler.Enabled
}

func parseRoutingConfig(content string) (routingConfig, error) {
	var c routingConfig
	decoder := yaml.NewDecoder(strings.NewReader(content))
	var doc yaml.Node
	if decoder.Decode(&doc) != nil || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode ||
		doc.Decode(&c) != nil || decoder.Decode(&yaml.Node{}) != io.EOF {
		return c, validationError("CPA 配置必须是单个有效的 YAML 对象")
	}
	return c, nil
}
