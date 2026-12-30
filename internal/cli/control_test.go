package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// withUnconnectableClient 临时覆盖 getAPIClient 为不可连接地址，用于 *WithoutSupd 类测试。
// L-04-003 修复：原测试依赖 localhost:8080 不可连接的假设，当真实 supd 运行时测试会失败。
// 改为显式使用 127.0.0.1:1（不可连接端口）确保测试可重复。
func withUnconnectableClient(t *testing.T) {
	t.Helper()
	orig := getAPIClient
	t.Cleanup(func() { getAPIClient = orig })
	getAPIClient = func() *APIClient { return NewAPIClient("http://127.0.0.1:1", "") }
}

// TestRunStart_NoArgsReturnsError 测试 runStart 无参数且无 --all 时返回错误
func TestRunStart_NoArgsReturnsError(t *testing.T) {
	withUnconnectableClient(t)
	// 保存原始状态
	origStartAll := startAll
	defer func() { startAll = origStartAll }()
	startAll = false

	err := runStart(nil, []string{})
	if err == nil {
		t.Errorf("无参数且 supd 未运行时应返回错误")
	}
}

// TestRunStart_AllFlagWithoutSupd 测试 --all 标志在 supd 未运行时返回错误
func TestRunStart_AllFlagWithoutSupd(t *testing.T) {
	withUnconnectableClient(t)
	origStartAll := startAll
	defer func() { startAll = origStartAll }()
	startAll = true

	err := runStart(nil, []string{})
	if err == nil {
		t.Errorf("--all 但 supd 未运行时应返回错误")
	}
}

// TestRunStop_NoArgsReturnsError 测试 runStop 无参数且无 --all 时返回错误
func TestRunStop_NoArgsReturnsError(t *testing.T) {
	withUnconnectableClient(t)
	origStopAll := stopAll
	defer func() { stopAll = origStopAll }()
	stopAll = false

	err := runStop(nil, []string{})
	if err == nil {
		t.Errorf("无参数且 supd 未运行时应返回错误")
	}
}

// TestRunStop_AllFlagWithoutSupd 测试 --all 标志在 supd 未运行时返回错误
func TestRunStop_AllFlagWithoutSupd(t *testing.T) {
	withUnconnectableClient(t)
	origStopAll := stopAll
	defer func() { stopAll = origStopAll }()
	stopAll = true

	err := runStop(nil, []string{})
	if err == nil {
		t.Errorf("--all 但 supd 未运行时应返回错误")
	}
}

// TestRunRestart_WithoutSupd 测试 runRestart 在 supd 未运行时返回错误
func TestRunRestart_WithoutSupd(t *testing.T) {
	withUnconnectableClient(t)
	err := runRestart(nil, []string{"svc1"})
	if err == nil {
		t.Errorf("supd 未运行时应返回错误")
	}
}

// TestStartService_Success 测试 startService 成功调用 API
func TestStartService_Success(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/services/svc1/start", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("期望 POST，得到 %s", r.Method)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(map[string]string{"status": "started"})
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	client := NewAPIClient(server.URL, "")
	if err := startService(client, "svc1"); err != nil {
		t.Errorf("startService 失败: %v", err)
	}
}

// TestStartService_APIError 测试 startService 处理后端错误
func TestStartService_APIError(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/services/svc1/start", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]string{
				"code":    "SERVICE_RUNNING",
				"message": "服务运行中，无法执行此操作",
			},
		})
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	client := NewAPIClient(server.URL, "")
	err := startService(client, "svc1")
	if err == nil {
		t.Errorf("API 错误应返回 error")
	}
}

// TestStartService_HTTPError 测试 startService 处理非 200/201 状态码
func TestStartService_HTTPError(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/services/svc1/start", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"error":{"code":"INTERNAL_ERROR","message":"服务器内部错误"}}`))
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	client := NewAPIClient(server.URL, "")
	err := startService(client, "svc1")
	if err == nil {
		t.Errorf("500 错误应返回 error")
	}
}

// TestStartService_NetworkError 测试 startService 处理网络错误
func TestStartStartService_NetworkError(t *testing.T) {
	// 使用一个不可达的地址
	client := NewAPIClient("http://localhost:1", "")
	err := startService(client, "svc1")
	if err == nil {
		t.Errorf("网络错误应返回 error")
	}
}

// TestStopService_Success 测试 stopService 成功调用 API
func TestStopService_Success(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/services/svc1/stop", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("期望 POST，得到 %s", r.Method)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(map[string]string{"status": "stopped"})
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	client := NewAPIClient(server.URL, "")
	if err := stopService(client, "svc1"); err != nil {
		t.Errorf("stopService 失败: %v", err)
	}
}

// TestStopService_APIError 测试 stopService 处理后端错误
func TestStopService_APIError(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/services/svc1/stop", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]string{
				"code":    "SERVICE_NOT_FOUND",
				"message": "服务不存在",
			},
		})
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	client := NewAPIClient(server.URL, "")
	err := stopService(client, "svc1")
	if err == nil {
		t.Errorf("API 错误应返回 error")
	}
}

// TestStartAllServices_Success 测试 startAllServices 调用批量端点并汇总失败返回非零错误（M-01）
func TestStartAllServices_Success(t *testing.T) {
	mux := http.NewServeMux()
	called := false
	mux.HandleFunc("/api/services/start", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		called = true
		w.WriteHeader(http.StatusAccepted)
		json.NewEncoder(w).Encode(map[string]int{"started": 2, "skipped": 1, "failed": 1})
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	client := NewAPIClient(server.URL, "")
	if err := startAllServices(client); err == nil {
		t.Errorf("startAllServices 存在失败服务时应返回错误")
	}
	if !called {
		t.Errorf("应调用 POST /api/services/start")
	}
}

// TestStartAllServices_EmptyList 测试空服务列表
func TestStartAllServices_EmptyList(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/services/start", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		json.NewEncoder(w).Encode(map[string]int{"started": 0, "skipped": 0, "failed": 0})
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	client := NewAPIClient(server.URL, "")
	if err := startAllServices(client); err != nil {
		t.Errorf("空列表不应返回错误: %v", err)
	}
}

// TestStartAllServices_ListError 测试批量启动请求失败
func TestStartAllServices_ListError(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/services/start", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"error":{"code":"INTERNAL_ERROR","message":"服务器内部错误"}}`))
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	client := NewAPIClient(server.URL, "")
	if err := startAllServices(client); err == nil {
		t.Errorf("批量启动失败应返回错误")
	}
}

// TestStartAllServices_SkipsEmptyName 测试仅跳过 autostart:false（全部成功返回 nil）
func TestStartAllServices_SkipsEmptyName(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/services/start", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		json.NewEncoder(w).Encode(map[string]int{"started": 1, "skipped": 1, "failed": 0})
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	client := NewAPIClient(server.URL, "")
	if err := startAllServices(client); err != nil {
		t.Errorf("startAllServices 失败: %v", err)
	}
}

// TestStopAllServices_Success 测试 stopAllServices 调用批量停止端点 POST /api/services/stop（F-07-EX-01）
func TestStopAllServices_Success(t *testing.T) {
	mux := http.NewServeMux()
	called := false
	mux.HandleFunc("/api/services/stop", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		called = true
		w.WriteHeader(http.StatusAccepted)
		json.NewEncoder(w).Encode(map[string]int{"stopped": 2, "skipped": 1, "failed": 0})
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	client := NewAPIClient(server.URL, "")
	if err := stopAllServices(client); err != nil {
		t.Errorf("stopAllServices 失败: %v", err)
	}
	if !called {
		t.Errorf("应调用 POST /api/services/stop")
	}
}

// TestStopAllServices_ListError 测试批量停止请求失败
func TestStopAllServices_ListError(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/services/stop", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	client := NewAPIClient(server.URL, "")
	err := stopAllServices(client)
	if err == nil {
		t.Errorf("批量停止失败应返回错误")
	}
}

// TestStopAllServices_PartialFailure 测试部分服务停止失败时返回汇总错误
func TestStopAllServices_PartialFailure(t *testing.T) {
	mux := http.NewServeMux()
	called := false
	mux.HandleFunc("/api/services/stop", func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusAccepted)
		json.NewEncoder(w).Encode(map[string]int{"stopped": 1, "skipped": 0, "failed": 1})
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	client := NewAPIClient(server.URL, "")
	// WP7-005 / F-07-EX-01：批量停止存在失败时应返回汇总错误（非零退出码）
	if err := stopAllServices(client); err == nil {
		t.Errorf("部分失败时应返回汇总错误")
	}
	if !called {
		t.Errorf("应调用 POST /api/services/stop")
	}
}

// TestStopAllServices_AllSkipped 测试全部服务已处于未运行态（skipped）时返回 nil
func TestStopAllServices_AllSkipped(t *testing.T) {
	mux := http.NewServeMux()
	called := false
	mux.HandleFunc("/api/services/stop", func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusAccepted)
		json.NewEncoder(w).Encode(map[string]int{"stopped": 0, "skipped": 2, "failed": 0})
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	client := NewAPIClient(server.URL, "")
	if err := stopAllServices(client); err != nil {
		t.Errorf("全部跳过不应返回错误: %v", err)
	}
	if !called {
		t.Errorf("应调用 POST /api/services/stop")
	}
}

// TestParseAPIError_WithKnownCode 测试 parseAPIError 处理已知错误码（应返回中文消息）
func TestParseAPIError_WithKnownCode(t *testing.T) {
	body := []byte(`{"error":{"code":"SERVICE_NOT_FOUND","message":"service not found"}}`)
	err := parseAPIError(http.StatusNotFound, body)
	if err == nil {
		t.Errorf("应返回 error")
	}
	// P-01-01：保留中文错误码文案并透出后端具体原因
	if err.Error() != "服务不存在: service not found" {
		t.Errorf("错误消息 = %q, want '服务不存在: service not found'", err.Error())
	}
}

// TestParseAPIError_WithUnknownCode 测试 parseAPIError 处理未知错误码（应回退到 message）
func TestParseAPIError_WithUnknownCode(t *testing.T) {
	body := []byte(`{"error":{"code":"UNKNOWN_CODE","message":"custom error message"}}`)
	err := parseAPIError(http.StatusBadRequest, body)
	if err == nil {
		t.Errorf("应返回 error")
	}
	if err.Error() != "custom error message" {
		t.Errorf("错误消息 = %q, want 'custom error message'", err.Error())
	}
}

// TestParseAPIError_WithCodeNoMessage 测试 parseAPIError 错误码无 message 时回退到错误码
func TestParseAPIError_WithCodeNoMessage(t *testing.T) {
	body := []byte(`{"error":{"code":"UNKNOWN_CODE"}}`)
	err := parseAPIError(http.StatusBadRequest, body)
	if err == nil {
		t.Errorf("应返回 error")
	}
	expected := "请求失败（错误码: UNKNOWN_CODE）"
	if err.Error() != expected {
		t.Errorf("错误消息 = %q, want %q", err.Error(), expected)
	}
}

// TestParseAPIError_InvalidJSON 测试 parseAPIError 处理无效 JSON
func TestParseAPIError_InvalidJSON(t *testing.T) {
	body := []byte(`not a json`)
	err := parseAPIError(http.StatusInternalServerError, body)
	if err == nil {
		t.Errorf("应返回 error")
	}
	expected := fmt.Sprintf("请求失败（HTTP %d）", http.StatusInternalServerError)
	if err.Error() != expected {
		t.Errorf("错误消息 = %q, want %q", err.Error(), expected)
	}
}

// TestCliErrorMessage_KnownCodes 测试所有已知错误码都有中文映射
func TestCliErrorMessage_KnownCodes(t *testing.T) {
	knownCodes := []string{
		"AUTH_REQUIRED", "AUTH_INVALID",
		"SERVICE_NOT_FOUND", "SERVICE_EXISTS", "SERVICE_RUNNING", "SERVICE_BUSY",
		"DEPENDENCY_CYCLE", "DEPENDENCY_MISSING",
		"SERVICE_CONFIG_INVALID",
		"RUNTIME_NOT_FOUND", "RUNTIME_NOT_EXECUTABLE", "RUNTIME_USER_NOT_FOUND",
		"EXTENSION_NOT_FOUND", "EXTENSION_FAILED",
		"RUN_NOT_FOUND", "RUN_ALREADY_DONE",
		"FILE_NOT_FOUND", "FILE_PERMISSION", "FILE_TOO_LARGE", "FILE_ACCESS_DENIED",
		"INVALID_REQUEST", "INTERNAL_ERROR",
	}
	for _, code := range knownCodes {
		msg := cliErrorMessage(code)
		if msg == "" {
			t.Errorf("错误码 %s 缺少中文映射", code)
		}
	}
}

// TestCliErrorMessage_UnknownCode 测试未知错误码返回空字符串
func TestCliErrorMessage_UnknownCode(t *testing.T) {
	msg := cliErrorMessage("UNKNOWN_CODE_XYZ")
	if msg != "" {
		t.Errorf("未知错误码应返回空字符串，got %q", msg)
	}
}

// TestCheckSupdRunning_Success 测试 CheckSupdRunning 在 supd 运行时返回 nil
func TestCheckSupdRunning_Success(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"ok"}`))
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	client := NewAPIClient(server.URL, "")
	if err := client.CheckSupdRunning(); err != nil {
		t.Errorf("supd 运行时不应返回错误: %v", err)
	}
}

// TestCheckSupdRunning_NotOKStatus 测试 CheckSupdRunning 在非 200 状态时返回错误
func TestCheckSupdRunning_NotOKStatus(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	client := NewAPIClient(server.URL, "")
	err := client.CheckSupdRunning()
	if err == nil {
		t.Errorf("非 200 状态应返回错误")
	}
	if err.Error() != "supd 未运行" {
		t.Errorf("错误消息 = %q, want 'supd 未运行'", err.Error())
	}
}

// TestAPIClient_PostJSON_Success 测试 PostJSON 成功路径
func TestAPIClient_PostJSON_Success(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/test", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("期望 POST，得到 %s", r.Method)
		}
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]string{"result": "created"})
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	client := NewAPIClient(server.URL, "")
	var result map[string]string
	if err := client.PostJSON("/api/test", map[string]string{"key": "value"}, &result); err != nil {
		t.Errorf("PostJSON 失败: %v", err)
	}
	if result["result"] != "created" {
		t.Errorf("result = %v, want {result: created}", result)
	}
}

// TestAPIClient_PostJSON_ServiceUnavailable 测试 PostJSON 处理 503 状态
func TestAPIClient_PostJSON_ServiceUnavailable(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/test", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	client := NewAPIClient(server.URL, "")
	err := client.PostJSON("/api/test", nil, nil)
	if err == nil {
		t.Errorf("503 应返回错误")
	}
	if err.Error() != "supd 服务暂不可用（HTTP 503）" {
		t.Errorf("错误消息 = %q, want 'supd 服务暂不可用（HTTP 503）'", err.Error())
	}
}

// TestAPIClient_GetJSON_ServiceUnavailable 测试 GetJSON 处理 503 状态
func TestAPIClient_GetJSON_ServiceUnavailable(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/test", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	client := NewAPIClient(server.URL, "")
	err := client.GetJSON("/api/test", nil)
	if err == nil {
		t.Errorf("503 应返回错误")
	}
	if err.Error() != "supd 服务暂不可用（HTTP 503）" {
		t.Errorf("错误消息 = %q, want 'supd 服务暂不可用（HTTP 503）'", err.Error())
	}
}

// TestAPIClient_PostJSON_NetworkError 测试 PostJSON 网络错误
func TestAPIClient_PostJSON_NetworkError(t *testing.T) {
	client := NewAPIClient("http://localhost:1", "")
	err := client.PostJSON("/api/test", nil, nil)
	if err == nil {
		t.Errorf("网络错误应返回 error")
	}
}

// TestAPIClient_DeleteMethod 测试 Post/Get/Put 方法在 DELETE 端点上的行为
// 补充 client.go 中各 HTTP method 的覆盖
func TestAPIClient_Put_JSONError(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/test", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"error":{"code":"INVALID_REQUEST","message":"请求参数错误"}}`))
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	client := NewAPIClient(server.URL, "")
	err := client.PutJSON("/api/test", map[string]string{"k": "v"}, nil)
	if err == nil {
		t.Errorf("400 应返回错误")
	}
	if err.Error() != "请求参数错误" {
		t.Errorf("错误消息 = %q, want '请求参数错误'", err.Error())
	}
}

// ===== runStatus 测试 =====

// TestRunStatus_WithoutSupd 测试 runStatus 在 supd 未运行时返回错误
func TestRunStatus_WithoutSupd(t *testing.T) {
	withUnconnectableClient(t)
	err := runStatus(nil, []string{})
	if err == nil {
		t.Errorf("supd 未运行时应返回错误")
	}
}

// TestShowServiceStatus_Success 测试 showServiceStatus 成功
func TestShowServiceStatus_Success(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/services/svc1", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(map[string]any{
			"name":   "svc1",
			"status": "up",
		})
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	client := NewAPIClient(server.URL, "")
	if err := showServiceStatus(client, "svc1"); err != nil {
		t.Errorf("showServiceStatus 失败: %v", err)
	}
}

// TestShowServiceStatus_NotFound 测试 showServiceStatus 处理 404
func TestShowServiceStatus_NotFound(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/services/svc1", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte(`{"error":{"code":"SERVICE_NOT_FOUND","message":"服务不存在"}}`))
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	client := NewAPIClient(server.URL, "")
	err := showServiceStatus(client, "svc1")
	if err == nil {
		t.Errorf("404 应返回错误")
	}
}

// TestShowAllServicesStatus_Success 测试 showAllServicesStatus 成功
func TestShowAllServicesStatus_Success(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/services", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(map[string]any{
			"services": []map[string]any{
				{"name": "svc1", "status": "up"},
				{"name": "svc2", "status": "down"},
			},
		})
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	client := NewAPIClient(server.URL, "")
	if err := showAllServicesStatus(client); err != nil {
		t.Errorf("showAllServicesStatus 失败: %v", err)
	}
}

// TestShowAllServicesStatus_EmptyList 测试 showAllServicesStatus 空列表
func TestShowAllServicesStatus_EmptyList(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/services", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(map[string]any{
			"services": []map[string]any{},
		})
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	client := NewAPIClient(server.URL, "")
	if err := showAllServicesStatus(client); err != nil {
		t.Errorf("空列表不应返回错误: %v", err)
	}
}

// TestShowAllServicesStatus_ListError 测试 showAllServicesStatus 获取列表失败
func TestShowAllServicesStatus_ListError(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/services", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"error":{"code":"INTERNAL_ERROR","message":"服务器内部错误"}}`))
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	client := NewAPIClient(server.URL, "")
	err := showAllServicesStatus(client)
	if err == nil {
		t.Errorf("获取列表失败应返回错误")
	}
}

// TestPrintServiceStatus 测试 printServiceStatus 输出
func TestPrintServiceStatus(t *testing.T) {
	// 仅验证不 panic 即可
	svc := map[string]any{
		"name":   "test-svc",
		"status": "running",
	}
	printServiceStatus(svc)

	// 空 map 也不应 panic
	emptySvc := map[string]any{}
	printServiceStatus(emptySvc)
}

// TestStopAllServices_SkipsStopped 验证 stop --all 直接调用批量端点 POST /api/services/stop，不再走 GET /api/services N+1 循环（F-07-EX-01）
func TestStopAllServices_SkipsStopped(t *testing.T) {
	calledBatch := false
	mux := http.NewServeMux()
	mux.HandleFunc("/api/services/stop", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST /api/services/stop, got %s", r.Method)
		}
		calledBatch = true
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"stopped":1,"skipped":3,"failed":0}`))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request (must use POST /api/services/stop): %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusBadRequest)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	client := NewAPIClient(srv.URL, "")
	if err := stopAllServices(client); err != nil {
		t.Fatalf("stopAllServices failed: %v", err)
	}
	if !calledBatch {
		t.Fatalf("expected POST /api/services/stop to be called")
	}
}

// ===== runReload 测试 =====

// TestRunReload_WithoutSupd 测试 runReload 在 supd 未运行时返回错误
// L-04-003 修复：使用不可连接地址避免环境依赖
func TestRunReload_WithoutSupd(t *testing.T) {
	origGetAPIClient := getAPIClient
	defer func() { getAPIClient = origGetAPIClient }()
	getAPIClient = func() *APIClient { return NewAPIClient("http://127.0.0.1:1", "") }

	err := runReload(nil, []string{})
	if err == nil {
		t.Errorf("supd 未运行时应返回错误")
	}
}

// TestRunReload_Success 测试 runReload 成功调用 POST /api/reload
// P-02-001 修复后：reload 调用 POST /api/reload（而非错误的 POST /api/settings）
func TestRunReload_Success(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"ok"}`))
	})
	mux.HandleFunc("/api/reload", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("期望 POST，得到 %s", r.Method)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(map[string]any{
			"status":            "ok",
			"services":          5,
			"global_extensions": 3,
			"scan_errors":       0,
		})
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	origGetAPIClient := getAPIClient
	defer func() { getAPIClient = origGetAPIClient }()
	getAPIClient = func() *APIClient { return NewAPIClient(server.URL, "") }

	if err := runReload(nil, []string{}); err != nil {
		t.Errorf("runReload 失败: %v", err)
	}
}

// TestRunReload_Partial 测试 runReload 部分成功（scan_errors > 0）
func TestRunReload_Partial(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"ok"}`))
	})
	mux.HandleFunc("/api/reload", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(map[string]any{
			"status":            "partial",
			"services":          4,
			"global_extensions": 3,
			"scan_errors":       1,
			"error_details": []map[string]string{
				{"path": "services/broken/service.yaml", "message": "yaml: invalid"},
			},
		})
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	origGetAPIClient := getAPIClient
	defer func() { getAPIClient = origGetAPIClient }()
	getAPIClient = func() *APIClient { return NewAPIClient(server.URL, "") }

	if err := runReload(nil, []string{}); err != nil {
		t.Errorf("partial 状态不应返回 error: %v", err)
	}
}

// TestRunReload_APIError 测试 runReload 处理 API 错误
func TestRunReload_APIError(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"ok"}`))
	})
	mux.HandleFunc("/api/reload", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"error":{"code":"INTERNAL_ERROR","message":"服务器内部错误"}}`))
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	origGetAPIClient := getAPIClient
	defer func() { getAPIClient = origGetAPIClient }()
	getAPIClient = func() *APIClient { return NewAPIClient(server.URL, "") }

	err := runReload(nil, []string{})
	if err == nil {
		t.Errorf("API 错误应返回 error")
	}
}

// ===== runSignal 测试 =====

// TestRunSignal_WithoutSupd 测试 runSignal 在 supd 未运行时返回错误
func TestRunSignal_WithoutSupd(t *testing.T) {
	withUnconnectableClient(t)
	err := runSignal(nil, []string{"svc1", "SIGTERM"})
	if err == nil {
		t.Errorf("supd 未运行时应返回错误")
	}
}

// ===== runTokenGenerate/Show/Verify 测试 =====

// TestRunTokenGenerate_Success 测试 runTokenGenerate 成功生成 token
func TestRunTokenGenerate_Success(t *testing.T) {
	// runTokenGenerate 不依赖 supd 运行，应直接成功
	if err := runTokenGenerate(nil, []string{}); err != nil {
		t.Errorf("runTokenGenerate 失败: %v", err)
	}
}

// TestRunTokenShow_FileNotFound 测试 runTokenShow 文件不存在时返回错误
func TestRunTokenShow_FileNotFound(t *testing.T) {
	origCfgPath := cfgPath
	defer func() { cfgPath = origCfgPath }()
	cfgPath = "/nonexistent/path/to/config.yaml"

	err := runTokenShow(nil, []string{})
	if err == nil {
		t.Errorf("文件不存在时应返回错误")
	}
}

// TestRunTokenShow_Success 测试 runTokenShow 成功显示 token
func TestRunTokenShow_Success(t *testing.T) {
	origCfgPath := cfgPath
	defer func() { cfgPath = origCfgPath }()

	tmpDir := t.TempDir()
	cfgPath = tmpDir + "/config.yaml"
	content := `settings:
  http_listen: ":8080"
  auth_mode: "local_skip"
  auth_token: "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"
`
	if err := os.WriteFile(cfgPath, []byte(content), 0644); err != nil {
		t.Fatalf("write config.yaml: %v", err)
	}

	if err := runTokenShow(nil, []string{}); err != nil {
		t.Errorf("runTokenShow 失败: %v", err)
	}
}

// TestRunTokenShow_NoToken 测试 runTokenShow 找不到 token 时返回错误
func TestRunTokenShow_NoToken(t *testing.T) {
	origCfgPath := cfgPath
	defer func() { cfgPath = origCfgPath }()

	tmpDir := t.TempDir()
	cfgPath = tmpDir + "/config.yaml"
	content := `settings:
  http_listen: ":8080"
`
	if err := os.WriteFile(cfgPath, []byte(content), 0644); err != nil {
		t.Fatalf("write config.yaml: %v", err)
	}

	err := runTokenShow(nil, []string{})
	if err == nil {
		t.Errorf("找不到 token 应返回错误")
	}
}

// TestRunTokenVerify_WithoutSupd 测试 runTokenVerify 在 supd 未运行时返回友好中文提示，且不暴露底层 dial tcp 堆栈（P-01-01）
func TestRunTokenVerify_WithoutSupd(t *testing.T) {
	resetCommandGlobals(t)
	withUnconnectableClient(t)
	err := runTokenVerify(nil, []string{"some-token"})
	if err == nil {
		t.Fatalf("supd 未运行时应返回错误")
	}
	if !strings.Contains(err.Error(), "无法连接到 supd 服务") {
		t.Errorf("错误应包含友好提示 '无法连接到 supd 服务'，实际: %v", err)
	}
	if strings.Contains(err.Error(), "dial tcp") {
		t.Errorf("错误不应泄漏底层 'dial tcp' 技术堆栈，实际: %v", err)
	}

	// 离线空 token 优先在本地拦截，不触发连接错误
	errBlank := runTokenVerify(nil, []string{"   "})
	if errBlank == nil {
		t.Fatalf("全空白 token 应返回错误")
	}
	if !strings.Contains(errBlank.Error(), "token 不能为空") {
		t.Errorf("空白 token 应返回 'token 不能为空'，实际: %v", errBlank)
	}
	if strings.Contains(errBlank.Error(), "无法连接到 supd 服务") {
		t.Errorf("空白 token 不应走网络连通性检查，实际: %v", errBlank)
	}
}

// ===== runVersion 测试 =====

// TestRunVersion_Success 测试 runVersion 输出版本信息
func TestRunVersion_Success(t *testing.T) {
	origVersion := Version
	origBuildTime := BuildTime
	defer func() {
		Version = origVersion
		BuildTime = origBuildTime
	}()
	Version = "v1.2.3"
	BuildTime = "2026-07-19"

	if err := runVersion(nil, []string{}); err != nil {
		t.Errorf("runVersion 失败: %v", err)
	}
}

// ===== runExtList/Show/Status/Run 测试 =====

// TestRunExtList_WithoutSupd 测试 runExtList 在 supd 未运行时返回错误
func TestRunExtList_WithoutSupd(t *testing.T) {
	withUnconnectableClient(t)
	err := runExtList(nil, []string{})
	if err == nil {
		t.Errorf("supd 未运行时应返回错误")
	}
}

// TestRunExtShow_WithoutSupd 测试 runExtShow 在 supd 未运行时返回错误
func TestRunExtShow_WithoutSupd(t *testing.T) {
	withUnconnectableClient(t)
	err := runExtShow(nil, []string{"ext1"})
	if err == nil {
		t.Errorf("supd 未运行时应返回错误")
	}
}

// TestRunExtRun_WithoutSupd 测试 runExtRun 在 supd 未运行时返回错误
func TestRunExtRun_WithoutSupd(t *testing.T) {
	withUnconnectableClient(t)
	origAction := extAction
	defer func() { extAction = origAction }()
	extAction = "default"

	err := runExtRun(nil, []string{"ext1"})
	if err == nil {
		t.Errorf("supd 未运行时应返回错误")
	}
}

// TestRunExtRun_NoAction 测试 runExtRun 未指定 --action 时返回错误
func TestRunExtRun_NoAction(t *testing.T) {
	origAction := extAction
	defer func() { extAction = origAction }()
	extAction = ""

	err := runExtRun(nil, []string{"ext1"})
	if err == nil {
		t.Errorf("应返回错误")
	}
}

// TestRunExtStatus_WithoutSupd 测试 runExtStatus 在 supd 未运行时返回错误
func TestRunExtStatus_WithoutSupd(t *testing.T) {
	withUnconnectableClient(t)
	err := runExtStatus(nil, []string{"ext1"})
	if err == nil {
		t.Errorf("supd 未运行时应返回错误")
	}
}

// TestSplitEnvVar_Comprehensive 测试 splitEnvVar 各种输入
func TestSplitEnvVar_Comprehensive(t *testing.T) {
	tests := []struct {
		input   string
		wantLen int
		wantKey string
		wantVal string
	}{
		{"KEY=value", 2, "KEY", "value"},
		{"KEY=", 2, "KEY", ""},
		{"KEY", 1, "KEY", ""},
		{"PATH=/usr/bin:/bin", 2, "PATH", "/usr/bin:/bin"},
		{"=value", 2, "", "value"},
		{"A=B=C=D", 2, "A", "B=C=D"},
		{"", 1, "", ""},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			parts := splitEnvVar(tt.input)
			if len(parts) != tt.wantLen {
				t.Errorf("splitEnvVar(%q) len = %d, want %d", tt.input, len(parts), tt.wantLen)
				return
			}
			if tt.wantLen >= 1 && parts[0] != tt.wantKey {
				t.Errorf("splitEnvVar(%q) key = %q, want %q", tt.input, parts[0], tt.wantKey)
			}
			if tt.wantLen >= 2 && parts[1] != tt.wantVal {
				t.Errorf("splitEnvVar(%q) value = %q, want %q", tt.input, parts[1], tt.wantVal)
			}
		})
	}
}

// ===== runRuntimes 测试 =====

// TestRunRuntimesList_WithoutSupd 测试 runRuntimesList 在 supd 未运行时返回错误
func TestRunRuntimesList_WithoutSupd(t *testing.T) {
	withUnconnectableClient(t)
	err := runRuntimesList(nil, []string{})
	if err == nil {
		t.Errorf("supd 未运行时应返回错误")
	}
}

// TestRunRuntimesInstall_WithoutSupd 测试 runRuntimesInstall 在 supd 未运行时返回错误。
// 相对路径属于合法输入，应进入 CheckSupdRunning 错误路径。
func TestRunRuntimesInstall_WithoutSupd(t *testing.T) {
	withUnconnectableClient(t)
	err := runRuntimesInstall(nil, []string{"bun", "runtimes/bun"})
	if err == nil {
		t.Errorf("应返回错误")
	}
}

// TestRunRuntimesRemove_WithoutSupd 测试 runRuntimesRemove 在 supd 未运行时返回错误
// 注：cobra 在 CLI 层通过 exactArgs(1) 校验参数，函数内部直接访问 args[0]；
// 因此测试需传入合法的 1 个参数，让其进入 CheckSupdRunning 错误路径。
func TestRunRuntimesRemove_WithoutSupd(t *testing.T) {
	withUnconnectableClient(t)
	err := runRuntimesRemove(nil, []string{"bun"})
	if err == nil {
		t.Errorf("应返回错误")
	}
}

// ===== runLogs/fetchLogs 测试 =====

// TestRunLogs_WithoutSupd 测试 runLogs 在 supd 未运行时返回错误
func TestRunLogs_WithoutSupd(t *testing.T) {
	withUnconnectableClient(t)
	origFollow := logsFollow
	origLines := logsLines
	origSince := logsSince
	defer func() {
		logsFollow = origFollow
		logsLines = origLines
		logsSince = origSince
	}()
	logsFollow = false
	logsLines = 100
	logsSince = ""

	err := runLogs(nil, []string{"svc1"})
	if err == nil {
		t.Errorf("supd 未运行时应返回错误")
	}
}

// TestFetchLogs_Success 测试 fetchLogs 成功获取日志
func TestFetchLogs_Success(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/services/svc1/logs", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("line1\nline2\nline3\n"))
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	client := NewAPIClient(server.URL, "")
	if err := fetchLogs(client, "/api/services/svc1/logs?lines=100"); err != nil {
		t.Errorf("fetchLogs 失败: %v", err)
	}
}

// TestFetchLogs_APIError 测试 fetchLogs 处理 API 错误
func TestFetchLogs_APIError(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/services/svc1/logs", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte(`{"error":{"code":"SERVICE_NOT_FOUND","message":"服务不存在"}}`))
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	client := NewAPIClient(server.URL, "")
	err := fetchLogs(client, "/api/services/svc1/logs?lines=100")
	if err == nil {
		t.Errorf("404 应返回错误")
	}
}

// ===== runExport/runImport 测试 =====

// TestRunExport_WithoutSupd 测试 runExport 在本地校验通过且 supd 未运行时返回连接错误
func TestRunExport_WithoutSupd(t *testing.T) {
	resetCommandGlobals(t)
	withUnconnectableClient(t)
	exportOutput = filepath.Join(t.TempDir(), "svc1.tar.gz")
	err := runExport(nil, []string{"svc1"})
	if err == nil {
		t.Fatalf("supd 未运行时应返回错误")
	}
	if !strings.Contains(err.Error(), "无法连接到 supd 服务") {
		t.Errorf("期望连接错误，实际: %v", err)
	}
}

// TestRunImport_WithoutSupd 测试 runImport 在本地文件有效且 supd 未运行时返回连接错误
func TestRunImport_WithoutSupd(t *testing.T) {
	resetCommandGlobals(t)
	withUnconnectableClient(t)
	src := filepath.Join(t.TempDir(), "ext1.tar.gz")
	if err := os.WriteFile(src, []byte("placeholder"), 0644); err != nil {
		t.Fatalf("写临时文件失败: %v", err)
	}
	err := runImport(nil, []string{src})
	if err == nil {
		t.Fatalf("supd 未运行时应返回错误")
	}
	if !strings.Contains(err.Error(), "无法连接到 supd 服务") {
		t.Errorf("期望连接错误，实际: %v", err)
	}
}

// TestOfflineLocalValidationBeforeConnect_P0202 测试 CLI 本地参数与文件校验优先于 CheckSupdRunning（P-02-02）
func TestOfflineLocalValidationBeforeConnect_P0202(t *testing.T) {
	assertLocalErr := func(t *testing.T, err error, wantSub string) {
		t.Helper()
		if err == nil {
			t.Fatalf("期望返回包含 %q 的本地校验错误，实际 nil", wantSub)
		}
		if strings.Contains(err.Error(), "无法连接到 supd 服务") {
			t.Errorf("本地校验应在 CheckSupdRunning 之前触发，不应报连接错误，实际: %v", err)
		}
		if !strings.Contains(err.Error(), wantSub) {
			t.Errorf("错误 = %q，期望包含 %q", err.Error(), wantSub)
		}
	}

	t.Run("ext_run_missing_action", func(t *testing.T) {
		resetCommandGlobals(t)
		withUnconnectableClient(t)
		extAction = ""
		assertLocalErr(t, runExtRun(nil, []string{"backup"}), "必须指定 --action 参数")
	})

	t.Run("ext_run_invalid_env", func(t *testing.T) {
		resetCommandGlobals(t)
		withUnconnectableClient(t)
		extAction = "start"
		extEnv = []string{"BADENV"}
		assertLocalErr(t, runExtRun(nil, []string{"backup"}), "无效的 --env 参数")
	})

	t.Run("ext_list_invalid_output", func(t *testing.T) {
		resetCommandGlobals(t)
		withUnconnectableClient(t)
		extOutputFormat = "xml"
		assertLocalErr(t, runExtList(nil, []string{}), "不支持的输出格式")
	})

	t.Run("ext_show_invalid_output", func(t *testing.T) {
		resetCommandGlobals(t)
		withUnconnectableClient(t)
		extOutputFormat = "xml"
		assertLocalErr(t, runExtShow(nil, []string{"backup"}), "不支持的输出格式")
	})

	t.Run("export_missing_output", func(t *testing.T) {
		resetCommandGlobals(t)
		withUnconnectableClient(t)
		exportOutput = ""
		assertLocalErr(t, runExport(nil, []string{"nginx"}), "必须指定 -o/--output")
	})

	t.Run("export_service_without_extension", func(t *testing.T) {
		resetCommandGlobals(t)
		withUnconnectableClient(t)
		exportExtension = false
		exportService = "svc-a"
		exportOutput = filepath.Join(t.TempDir(), "out.tar.gz")
		assertLocalErr(t, runExport(nil, []string{"nginx"}), "--service/-s 仅在配合 --extension")
	})

	t.Run("logs_non_positive_lines", func(t *testing.T) {
		resetCommandGlobals(t)
		withUnconnectableClient(t)
		logsLines = 0
		assertLocalErr(t, runLogs(nil, []string{"nginx"}), "无效的 -n/--lines")
	})

	t.Run("logs_negative_since", func(t *testing.T) {
		resetCommandGlobals(t)
		withUnconnectableClient(t)
		logsLines = 100
		logsSince = "-1h"
		assertLocalErr(t, runLogs(nil, []string{"nginx"}), "无效的 --since")
	})

	t.Run("import_missing_file", func(t *testing.T) {
		resetCommandGlobals(t)
		withUnconnectableClient(t)
		missing := filepath.Join(t.TempDir(), "does-not-exist.tar.gz")
		assertLocalErr(t, runImport(nil, []string{missing}), "不存在")
	})

	t.Run("import_directory_path", func(t *testing.T) {
		resetCommandGlobals(t)
		withUnconnectableClient(t)
		assertLocalErr(t, runImport(nil, []string{t.TempDir()}), "目录")
	})
}

// TestRunOrphansKill_NotFoundAndFailures_P0203 测试 supd orphans kill 单 PID 未命中与失败退出码收口（P-02-03）
func TestRunOrphansKill_NotFoundAndFailures_P0203(t *testing.T) {
	captureStdout := func(t *testing.T, fn func() error) (string, error) {
		t.Helper()
		origStdout := os.Stdout
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatalf("os.Pipe 失败: %v", err)
		}
		os.Stdout = w
		runErr := fn()
		_ = w.Close()
		os.Stdout = origStdout
		outBytes, _ := io.ReadAll(r)
		_ = r.Close()
		return string(outBytes), runErr
	}

	t.Run("pid_not_in_orphan_list_returns_error", func(t *testing.T) {
		resetCommandGlobals(t)
		_, mux := newCLITestServer(t)
		mux.HandleFunc("/api/system/orphans/kill", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"requested":0,"killed":0,"skipped":0,"released_mem_mb":0}`))
		})
		out, err := captureStdout(t, func() error {
			return runOrphansKill(nil, []string{"999999"})
		})
		if err == nil {
			t.Fatalf("PID 未命中当前孤儿列表时应返回非 nil 错误")
		}
		if !strings.Contains(err.Error(), "PID 999999 不在当前孤儿进程列表中") {
			t.Errorf("错误 = %q，期望包含 'PID 999999 不在当前孤儿进程列表中'", err.Error())
		}
		if strings.Contains(out, "0/0") {
			t.Errorf("未命中时不应输出 0/0 摘要，实际 stdout=%q", out)
		}
	})

	t.Run("single_target_kill_error_returns_error", func(t *testing.T) {
		resetCommandGlobals(t)
		_, mux := newCLITestServer(t)
		mux.HandleFunc("/api/system/orphans/kill", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"requested":1,"killed":0,"skipped":1,"released_mem_mb":0,"errors":["PID 12345: permission denied"]}`))
		})
		_, err := captureStdout(t, func() error {
			return runOrphansKill(nil, []string{"12345"})
		})
		if err == nil {
			t.Fatalf("单目标查杀报错时应返回非 nil 错误")
		}
		if !strings.Contains(err.Error(), "12345") || !strings.Contains(err.Error(), "permission denied") {
			t.Errorf("错误 = %q，期望包含 PID 12345 及失败原因", err.Error())
		}
	})

	t.Run("single_target_kill_success_returns_nil", func(t *testing.T) {
		resetCommandGlobals(t)
		_, mux := newCLITestServer(t)
		mux.HandleFunc("/api/system/orphans/kill", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"requested":1,"killed":1,"skipped":0,"released_mem_mb":12.5}`))
		})
		out, err := captureStdout(t, func() error {
			return runOrphansKill(nil, []string{"23456"})
		})
		if err != nil {
			t.Fatalf("查杀成功应返回 nil，实际: %v", err)
		}
		if !strings.Contains(out, "已清理 1/1 个孤儿进程树") {
			t.Errorf("stdout = %q，期望包含成功摘要", out)
		}
	})

	t.Run("concurrent_already_killing_skipped_without_error_returns_nil", func(t *testing.T) {
		resetCommandGlobals(t)
		_, mux := newCLITestServer(t)
		mux.HandleFunc("/api/system/orphans/kill", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"requested":1,"killed":0,"skipped":1,"released_mem_mb":0}`))
		})
		_, err := captureStdout(t, func() error {
			return runOrphansKill(nil, []string{"34567"})
		})
		if err != nil {
			t.Fatalf("并发查杀中（requested=1, skipped=1, 无 errors）应返回 nil，实际: %v", err)
		}
	})

	t.Run("orphans_clean_zero_targets_remains_idempotent_nil", func(t *testing.T) {
		resetCommandGlobals(t)
		_, mux := newCLITestServer(t)
		mux.HandleFunc("/api/system/orphans/kill", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"requested":0,"killed":0,"skipped":0,"released_mem_mb":0}`))
		})
		_, err := captureStdout(t, func() error {
			return runOrphansClean(nil, []string{})
		})
		if err != nil {
			t.Fatalf("orphans clean 0/0 应保持幂等返回 nil，实际: %v", err)
		}
	})
}

// TestParseDuration_AdditionalCases 测试 parseDuration 更多场景
func TestParseDuration_AdditionalCases(t *testing.T) {
	tests := []struct {
		input   string
		wantErr bool
		wantStr string
	}{
		{"1h", false, "1h0m0s"},
		{"30m", false, "30m0s"},
		{"60s", false, "1m0s"},
		{"2d", false, "48h0m0s"},
		{"", true, ""},
		{"  ", true, ""},
		{"1x", true, ""},         // 不支持的后缀，time.ParseDuration 会失败
		{"0s", true, ""},         // P-02-02: 拒绝非正时长
		{"0", true, ""},          // P-02-02: 拒绝 0
		{"-1h", true, ""},        // P-02-02: 拒绝负时长
		{"-30m", true, ""},       // P-02-02: 拒绝负时长
		{"0d", true, ""},         // P-02-02: 拒绝 0 天
		{"-2d", true, ""},        // P-02-02: 拒绝负天数
		{"1d_bad_d", true, ""},   // P-02-02: 拒绝 fmt.Sscanf 前缀误匹配畸形输入
		{"999999999d", true, ""}, // P-02-02: 拒绝天数乘法 int64 溢出
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			d, err := parseDuration(tt.input)
			if tt.wantErr {
				if err == nil {
					t.Errorf("parseDuration(%q) 应返回错误", tt.input)
				}
			} else {
				if err != nil {
					t.Errorf("parseDuration(%q) 不应返回错误: %v", tt.input, err)
				}
				if d.String() != tt.wantStr {
					t.Errorf("parseDuration(%q) = %v, want %v", tt.input, d.String(), tt.wantStr)
				}
			}
		})
	}
}

// TestSetAuth_TokenPresent 测试 setAuth 在有 token 时设置 Authorization 头
func TestSetAuth_TokenPresent(t *testing.T) {
	client := NewAPIClient("http://localhost", "my-secret-token")
	req, err := http.NewRequest("GET", "http://localhost/test", nil)
	if err != nil {
		t.Fatalf("NewRequest 失败: %v", err)
	}
	client.setAuth(req)
	auth := req.Header.Get("Authorization")
	if auth != "Bearer my-secret-token" {
		t.Errorf("Authorization = %q, want 'Bearer my-secret-token'", auth)
	}
}

// TestSetAuth_NoToken 测试 setAuth 在无 token 时不设置 Authorization 头
func TestSetAuth_NoToken(t *testing.T) {
	client := NewAPIClient("http://localhost", "")
	req, err := http.NewRequest("GET", "http://localhost/test", nil)
	if err != nil {
		t.Fatalf("NewRequest 失败: %v", err)
	}
	client.setAuth(req)
	auth := req.Header.Get("Authorization")
	if auth != "" {
		t.Errorf("无 token 时 Authorization 应为空，got %q", auth)
	}
}

// TestAPIClient_Get_NetworkError 测试 Get 网络错误
func TestAPIClient_Get_NetworkError(t *testing.T) {
	client := NewAPIClient("http://localhost:1", "")
	_, err := client.Get("/api/test")
	if err == nil {
		t.Errorf("网络错误应返回 error")
	}
}

// TestAPIClient_Post_NetworkError 测试 Post 网络错误
func TestAPIClient_Post_NetworkError(t *testing.T) {
	client := NewAPIClient("http://localhost:1", "")
	_, err := client.Post("/api/test", map[string]string{"k": "v"})
	if err == nil {
		t.Errorf("网络错误应返回 error")
	}
}

// TestAPIClient_Put_NetworkError 测试 Put 网络错误
func TestAPIClient_Put_NetworkError(t *testing.T) {
	client := NewAPIClient("http://localhost:1", "")
	_, err := client.Put("/api/test", map[string]string{"k": "v"})
	if err == nil {
		t.Errorf("网络错误应返回 error")
	}
}

// TestAPIClient_PostJSON_DecodeError 测试 PostJSON 响应体非 JSON 时返回错误
func TestAPIClient_PostJSON_DecodeError(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/test", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("not a json"))
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	client := NewAPIClient(server.URL, "")
	var result map[string]string
	err := client.PostJSON("/api/test", nil, &result)
	if err == nil {
		t.Errorf("非 JSON 响应应返回错误")
	}
}

// TestAPIClient_GetJSON_DecodeError 测试 GetJSON 响应体非 JSON 时返回错误
func TestAPIClient_GetJSON_DecodeError(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/test", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("not a json"))
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	client := NewAPIClient(server.URL, "")
	var result map[string]string
	err := client.GetJSON("/api/test", &result)
	if err == nil {
		t.Errorf("非 JSON 响应应返回错误")
	}
}

// TestAPIClient_PutJSON_DecodeError 测试 PutJSON 响应体非 JSON 时返回错误
func TestAPIClient_PutJSON_DecodeError(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/test", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("not a json"))
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	client := NewAPIClient(server.URL, "")
	var result map[string]string
	err := client.PutJSON("/api/test", map[string]string{"k": "v"}, &result)
	if err == nil {
		t.Errorf("非 JSON 响应应返回错误")
	}
}

// TestAPIClient_GetJSON_NetworkError 测试 GetJSON 网络错误
func TestAPIClient_GetJSON_NetworkError(t *testing.T) {
	client := NewAPIClient("http://localhost:1", "")
	err := client.GetJSON("/api/test", nil)
	if err == nil {
		t.Errorf("网络错误应返回 error")
	}
}

// TestAPIClient_PutJSON_NetworkError 测试 PutJSON 网络错误
func TestAPIClient_PutJSON_NetworkError(t *testing.T) {
	client := NewAPIClient("http://localhost:1", "")
	err := client.PutJSON("/api/test", map[string]string{"k": "v"}, nil)
	if err == nil {
		t.Errorf("网络错误应返回 error")
	}
}

// TestExactArgs 测试 exactArgs 函数
func TestExactArgs(t *testing.T) {
	tests := []struct {
		name    string
		n       int
		args    []string
		wantErr bool
	}{
		{"exact_match", 2, []string{"a", "b"}, false},
		{"too_few", 2, []string{"a"}, true},
		{"too_many", 2, []string{"a", "b", "c"}, true},
		{"zero_args", 0, []string{}, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fn := exactArgs(tt.n)
			err := fn(nil, tt.args)
			if tt.wantErr && err == nil {
				t.Errorf("exactArgs(%d)(%v) 应返回错误", tt.n, tt.args)
			}
			if !tt.wantErr && err != nil {
				t.Errorf("exactArgs(%d)(%v) 不应返回错误: %v", tt.n, tt.args, err)
			}
		})
	}
}

// TestMaximumNArgs 测试 maximumNArgs 函数
func TestMaximumNArgs(t *testing.T) {
	tests := []struct {
		name    string
		n       int
		args    []string
		wantErr bool
	}{
		{"exact_max", 2, []string{"a", "b"}, false},
		{"under_max", 2, []string{"a"}, false},
		{"zero_args", 2, []string{}, false},
		{"over_max", 2, []string{"a", "b", "c"}, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fn := maximumNArgs(tt.n)
			err := fn(nil, tt.args)
			if tt.wantErr && err == nil {
				t.Errorf("maximumNArgs(%d)(%v) 应返回错误", tt.n, tt.args)
			}
			if !tt.wantErr && err != nil {
				t.Errorf("maximumNArgs(%d)(%v) 不应返回错误: %v", tt.n, tt.args, err)
			}
		})
	}
}

// TestGetConfigPath 测试 getConfigPath 函数
func TestGetConfigPath(t *testing.T) {
	origCfgPath := cfgPath
	origWorkDir := workDir
	defer func() {
		cfgPath = origCfgPath
		workDir = origWorkDir
	}()

	// 测试自定义 cfgPath
	cfgPath = "/custom/path/config.yaml"
	if got := getConfigPath(); got != "/custom/path/config.yaml" {
		t.Errorf("getConfigPath() = %q, want /custom/path/config.yaml", got)
	}

	// 测试使用 workdir
	cfgPath = ""
	workDir = "/custom/workdir"
	if got := getConfigPath(); got != "/custom/workdir/config.yaml" {
		t.Errorf("getConfigPath() = %q, want /custom/workdir/config.yaml", got)
	}
}

// TestGetAPIClient 测试 getAPIClient 返回正确的客户端
func TestGetAPIClient(t *testing.T) {
	client := getAPIClient()
	if client == nil {
		t.Fatalf("getAPIClient 不应返回 nil")
	}
	if client.baseURL != "http://localhost:7979" {
		t.Errorf("baseURL = %q, want http://localhost:7979", client.baseURL)
	}
}

// TestReadFile_Success 测试 readFile 成功
func TestReadFile_Success(t *testing.T) {
	tmpDir := t.TempDir()
	path := tmpDir + "/test.txt"
	expected := "hello world"
	if err := os.WriteFile(path, []byte(expected), 0644); err != nil {
		t.Fatalf("write file: %v", err)
	}

	content, err := readFile(path)
	if err != nil {
		t.Errorf("readFile 失败: %v", err)
	}
	if content != expected {
		t.Errorf("content = %q, want %q", content, expected)
	}
}

// TestReadFile_NotFound 测试 readFile 文件不存在
func TestReadFile_NotFound(t *testing.T) {
	_, err := readFile("/nonexistent/file.txt")
	if err == nil {
		t.Errorf("文件不存在应返回错误")
	}
}

// TestVerbosef_VerboseMode 测试 verbosef 在 verbose 模式下输出
func TestVerbosef_VerboseMode(t *testing.T) {
	origVerbose := verbose
	defer func() { verbose = origVerbose }()
	verbose = true
	// 仅验证不 panic
	verbosef("test message: %s", "arg")
}

// TestInfof_NormalMode 测试 infof 在非 quiet 模式下输出
func TestInfof_NormalMode(t *testing.T) {
	origQuiet := quiet
	defer func() { quiet = origQuiet }()
	quiet = false
	// 仅验证不 panic
	infof("test message: %s", "arg")
}
