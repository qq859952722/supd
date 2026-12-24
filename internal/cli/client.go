package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// APIClient HTTP API 客户端，用于 CLI 与运行中的 supd 通信。
// REQ-F-039: CLI 命令通过 HTTP API 与 supd 通信
type APIClient struct {
	baseURL        string
	token          string
	httpClient     *http.Client
	longPollClient *http.Client // F-07-001 修复：长轮询请求不设 30s 硬超时，由 ctx 控制取消
	extraHeaders   map[string]string
}

// SetHeader 设置附加请求头（如 CLI 触发来源头 X-Supd-Trigger-Source）。
func (c *APIClient) SetHeader(k, v string) {
	if c.extraHeaders == nil {
		c.extraHeaders = make(map[string]string)
	}
	c.extraHeaders[k] = v
}

// NewAPIClient 创建 API 客户端。
func NewAPIClient(baseURL, token string) *APIClient {
	return &APIClient{
		baseURL: baseURL,
		token:   token,
		httpClient: &http.Client{
			Timeout: 30 * time.Second,
		},
		longPollClient: &http.Client{
			Timeout: 0,
		},
	}
}

// Get 发送 GET 请求。
func (c *APIClient) Get(path string) (*http.Response, error) {
	return c.GetWithContext(context.Background(), path)
}

// GetWithContext 发送带 context 取消控制的 GET 请求（EX-3 修复：支持 Ctrl-C 立即中止长轮询）。
func (c *APIClient) GetWithContext(ctx context.Context, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", c.baseURL+path, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	c.setAuth(req)
	// F-07-001 / R-5 修复：通过 url.Parse 精确解析 wait 查询参数，避免 strings.Contains 子串误判
	if c.longPollClient != nil {
		if u, uerr := url.Parse(path); uerr == nil {
			wv := strings.TrimSpace(strings.ToLower(u.Query().Get("wait")))
			if wv == "true" || (wv != "" && wv != "0" && wv != "false") {
				return c.longPollClient.Do(req)
			}
		}
	}
	return c.httpClient.Do(req)
}

// Post 发送 POST 请求。
func (c *APIClient) Post(path string, body any) (*http.Response, error) {
	var bodyReader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("marshal body: %w", err)
		}
		bodyReader = bytes.NewReader(data)
	}
	req, err := http.NewRequest("POST", c.baseURL+path, bodyReader)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	c.setAuth(req)
	return c.httpClient.Do(req)
}

// Put 发送 PUT 请求。
func (c *APIClient) Put(path string, body any) (*http.Response, error) {
	var bodyReader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("marshal body: %w", err)
		}
		bodyReader = bytes.NewReader(data)
	}
	req, err := http.NewRequest("PUT", c.baseURL+path, bodyReader)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	c.setAuth(req)
	return c.httpClient.Do(req)
}

// GetJSON 发送 GET 请求并解析 JSON 响应。
func (c *APIClient) GetJSON(path string, result any) error {
	resp, err := c.Get(path)
	if err != nil {
		return fmt.Errorf("请求失败: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusServiceUnavailable {
		body, _ := io.ReadAll(resp.Body)
		if len(bytes.TrimSpace(body)) > 0 {
			return parseAPIError(resp.StatusCode, body)
		}
		return fmt.Errorf("supd 服务暂不可用（HTTP 503）")
	}

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return parseAPIError(resp.StatusCode, body)
	}

	if result != nil {
		if err := json.NewDecoder(resp.Body).Decode(result); err != nil {
			return fmt.Errorf("解析响应失败: %w", err)
		}
	}
	return nil
}

// PostJSON 发送 POST 请求并解析 JSON 响应。
func (c *APIClient) PostJSON(path string, body any, result any) error {
	resp, err := c.Post(path, body)
	if err != nil {
		return fmt.Errorf("请求失败: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusServiceUnavailable {
		body, _ := io.ReadAll(resp.Body)
		if len(bytes.TrimSpace(body)) > 0 {
			return parseAPIError(resp.StatusCode, body)
		}
		return fmt.Errorf("supd 服务暂不可用（HTTP 503）")
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		bodyBytes, _ := io.ReadAll(resp.Body)
		return parseAPIError(resp.StatusCode, bodyBytes)
	}

	if result != nil && resp.StatusCode != http.StatusNoContent {
		if err := json.NewDecoder(resp.Body).Decode(result); err != nil {
			return fmt.Errorf("解析响应失败: %w", err)
		}
	}
	return nil
}

// PutJSON 发送 PUT 请求并解析 JSON 响应。
func (c *APIClient) PutJSON(path string, body any, result any) error {
	resp, err := c.Put(path, body)
	if err != nil {
		return fmt.Errorf("请求失败: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusServiceUnavailable {
		body, _ := io.ReadAll(resp.Body)
		if len(bytes.TrimSpace(body)) > 0 {
			return parseAPIError(resp.StatusCode, body)
		}
		return fmt.Errorf("supd 服务暂不可用（HTTP 503）")
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		bodyBytes, _ := io.ReadAll(resp.Body)
		return parseAPIError(resp.StatusCode, bodyBytes)
	}

	if result != nil && resp.StatusCode != http.StatusNoContent {
		if err := json.NewDecoder(resp.Body).Decode(result); err != nil {
			return fmt.Errorf("解析响应失败: %w", err)
		}
	}
	return nil
}

// setAuth 设置认证头。
func (c *APIClient) setAuth(req *http.Request) {
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	for k, v := range c.extraHeaders {
		req.Header.Set(k, v)
	}
}

// parseAPIError 解析后端错误响应并返回中文提示。
// 后端错误响应格式：{"error":{"code":"...","message":"..."}}
// P-01-02: 避免直接暴露 HTTP 状态码和原始 JSON body
func parseAPIError(statusCode int, body []byte) error {
	var errResp struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &errResp) == nil && errResp.Error.Code != "" {
		// P-01-01 修复：本地通用文案与后端精确 message 均存在且不同时一并输出
		codeMsg := cliErrorMessage(errResp.Error.Code)
		if codeMsg != "" && errResp.Error.Message != "" && codeMsg != errResp.Error.Message {
			return fmt.Errorf("%s: %s", codeMsg, errResp.Error.Message)
		}
		if codeMsg != "" {
			return fmt.Errorf("%s", codeMsg)
		}
		if errResp.Error.Message != "" {
			return fmt.Errorf("%s", errResp.Error.Message)
		}
		return fmt.Errorf("请求失败（错误码: %s）", errResp.Error.Code)
	}
	return fmt.Errorf("请求失败（HTTP %d）", statusCode)
}

// CheckSupdRunning 检查 supd 是否在运行。
// P-01-01: 捕获网络错误，输出用户友好中文消息，不泄漏 dial tcp 等技术堆栈
func (c *APIClient) CheckSupdRunning() error {
	resp, err := c.Get("/api/health")
	if err != nil {
		// 保留原始错误供 --verbose 调试
		verbosef("连接 supd 失败: %v", err)
		// 区分网络连接类错误（连接拒绝/超时/不可达），输出友好提示
		// F-07-04 修复：连接错误附带实际 c.baseURL，便于排查监听地址不一致
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			var opErr *net.OpError
			if errors.As(urlErr.Err, &opErr) {
				return fmt.Errorf("无法连接到 supd 服务 %s（请确认 supd 已启动）", c.baseURL)
			}
			return fmt.Errorf("无法连接到 supd 服务 %s（请确认 supd 已启动）", c.baseURL)
		}
		return fmt.Errorf("无法连接到 supd 服务 %s（请确认 supd 已启动）", c.baseURL)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("supd 未运行")
	}
	return nil
}

// PostMultipartFile 以 multipart/form-data 上传文件及附加表单字段，并解析 JSON 响应。
func (c *APIClient) PostMultipartFile(path, fieldName, filePath string, extraFields map[string]string, result any) error {
	f, err := os.Open(filePath)
	if err != nil {
		return fmt.Errorf("打开文件失败: %w", err)
	}
	defer f.Close()

	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	for k, v := range extraFields {
		if err := writer.WriteField(k, v); err != nil {
			return fmt.Errorf("写入表单字段失败: %w", err)
		}
	}
	part, err := writer.CreateFormFile(fieldName, filepath.Base(filePath))
	if err != nil {
		return fmt.Errorf("创建表单文件字段失败: %w", err)
	}
	if _, err := io.Copy(part, f); err != nil {
		return fmt.Errorf("复制文件内容失败: %w", err)
	}
	if err := writer.Close(); err != nil {
		return fmt.Errorf("封装 multipart 请求失败: %w", err)
	}

	req, err := http.NewRequest("POST", c.baseURL+path, &buf)
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	c.setAuth(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("请求失败: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusServiceUnavailable {
		body, _ := io.ReadAll(resp.Body)
		if len(bytes.TrimSpace(body)) > 0 {
			return parseAPIError(resp.StatusCode, body)
		}
		return fmt.Errorf("supd 服务暂不可用（HTTP 503）")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(resp.Body)
		return parseAPIError(resp.StatusCode, body)
	}
	if result != nil {
		if err := json.NewDecoder(resp.Body).Decode(result); err != nil {
			return fmt.Errorf("解析响应失败: %w", err)
		}
	}
	return nil
}
