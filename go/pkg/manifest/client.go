package manifest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Bundle 是推送给平台的形态（ManifestBundle）。
type Bundle struct {
	AppID       string    `json:"appId"`
	Version     string    `json:"version"`
	Contract    string    `json:"contract"`
	ContentHash string    `json:"contentHash"`
	Manifest    *Manifest `json:"manifest"`
}

// PublishResult 是推送结果。
//
// ⚠️ 关键：推送**不会**因 manifest 有问题返回 4xx。
// 有错误时返回 200 + Action="app.manifest.reject" + Issues。
// 必须读 Action 判断成功与否，不能只看状态码。
type PublishResult struct {
	Version  string   `json:"version"`
	Action   string   `json:"action"`
	Revision int64    `json:"revision"`
	Issues   []string `json:"issues"`
}

// Published 报告这次推送是否被接受。
func (r PublishResult) Published() bool { return r.Action == "app.manifest.publish" }

// ActivateResult 是激活结果。
type ActivateResult struct {
	AppID    string `json:"appId"`
	Version  string `json:"version"`
	Action   string `json:"action"`
	Revision int64  `json:"revision"`
	Previous string `json:"previous"`
}

// ActiveManifest 是平台当前生效的 manifest（GET 结果）。
type ActiveManifest struct {
	AppID       string    `json:"appId"`
	Version     string    `json:"version"`
	Contract    string    `json:"contract"`
	ContentHash string    `json:"contentHash"`
	Manifest    *Manifest `json:"manifest"`
	Status      string    `json:"status"`
}

// Client 是 manifest 推送客户端。
type Client struct {
	baseURL string
	token   string
	http    *http.Client
	appID   string
}

// ClientConfig 是 Client 的构造参数。
type ClientConfig struct {
	// BaseURL 是平台根地址，如 https://platform.internal。
	BaseURL string
	// Token 是服务令牌（sat.…）。**不是**用户 JWT。
	Token string
	// AppID 是应用标识。
	AppID string
	// HTTP 可替换（测试用）。
	HTTP *http.Client
}

// NewClient 创建推送客户端。
func NewClient(cfg ClientConfig) *Client {
	h := cfg.HTTP
	if h == nil {
		h = &http.Client{Timeout: 30 * time.Second}
	}
	return &Client{
		baseURL: strings.TrimRight(cfg.BaseURL, "/"),
		token:   cfg.Token,
		http:    h,
		appID:   cfg.AppID,
	}
}

// Publish 推送 manifest。
//
// 调用方必须检查返回的 Published()，而不是只看 error ——
// 平台对内容错误返回 200 + reject（见 PublishResult 注释）。
func (c *Client) Publish(ctx context.Context, m *Manifest) (PublishResult, error) {
	// 先把 nil 切片归一化成 []，否则平台反序列化会拒绝 null
	m.Normalize()

	// 本地先校验一遍：拦住必然被拒的 manifest，省配额也省往返
	if errs := m.Validate(); len(errs) > 0 {
		msgs := make([]string, len(errs))
		for i, e := range errs {
			msgs[i] = e.Error()
		}
		return PublishResult{}, fmt.Errorf("manifest: local validation failed:\n  %s",
			strings.Join(msgs, "\n  "))
	}

	hash, err := ContentHash(m)
	if err != nil {
		return PublishResult{}, err
	}
	bundle := Bundle{
		AppID:       m.ID,
		Version:     m.Version,
		Contract:    m.Runtime.Contract,
		ContentHash: hash,
		Manifest:    m,
	}
	body, err := json.Marshal(bundle)
	if err != nil {
		return PublishResult{}, fmt.Errorf("manifest: marshal bundle: %w", err)
	}

	var out PublishResult
	if err := c.do(ctx, http.MethodPut,
		fmt.Sprintf("/api/apps/%s/manifest", c.appID), body, &out); err != nil {
		return out, err
	}
	return out, nil
}

// Activate 激活指定版本。
func (c *Client) Activate(ctx context.Context, version string) (ActivateResult, error) {
	body, _ := json.Marshal(map[string]string{"version": version})
	var out ActivateResult
	err := c.do(ctx, http.MethodPost,
		fmt.Sprintf("/api/apps/%s/manifest/activate", c.appID), body, &out)
	return out, err
}

// GetActive 读取当前生效的 manifest。
func (c *Client) GetActive(ctx context.Context) (ActiveManifest, error) {
	var out ActiveManifest
	err := c.do(ctx, http.MethodGet,
		fmt.Sprintf("/api/apps/%s/manifest", c.appID), nil, &out)
	return out, err
}

// do 发一次请求并解码响应。
func (c *Client) do(ctx context.Context, method, path string, body []byte, out any) error {
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, rdr)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+c.token)

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("manifest: %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("manifest: read response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("manifest: %s %s returned %d: %s",
			method, path, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("manifest: decode response: %w", err)
	}
	return nil
}
