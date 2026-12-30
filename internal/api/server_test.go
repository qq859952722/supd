package api

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/errors"

	"github.com/go-chi/chi/v5"
)

// TestNewServer Server 创建成功
func TestNewServer(t *testing.T) {
	s := NewServer(nil)
	if s == nil {
		t.Fatal("NewServer returned nil")
	}
	if s.router == nil {
		t.Fatal("Server router is nil")
	}
}

// TestRouteCount 精确校验注册的路由数量与规格 §2.6.5（106 端点）一致，防误删或未同步规格的新增。
func TestRouteCount(t *testing.T) {
	s := NewServer(nil)
	r := s.Router()

	var routeCount int
	walkFunc := func(method string, route string, handler http.Handler, middlewares ...func(http.Handler) http.Handler) error {
		// 排除 HEAD 方法（chi 自动为 GET 添加 HEAD）
		if method == http.MethodHead {
			return nil
		}
		routeCount++
		return nil
	}

	if err := chi.Walk(r, walkFunc); err != nil {
		t.Fatalf("Walk error: %v", err)
	}

	// v1.7 规格 §2.6.5 共 106 个注册路由（含 /api/health/、/api/auth/verify/ 尾斜杠兼容路由）
	const wantRoutes = 106
	if routeCount != wantRoutes {
		t.Errorf("expected exactly %d routes, got %d", wantRoutes, routeCount)
	}
}

// TestHealthEndpoint /api/health 端点工作正常
func TestHealthEndpoint(t *testing.T) {
	s := NewServer(nil)
	server := httptest.NewServer(s.Router())
	defer server.Close()

	resp, err := http.Get(server.URL + "/api/health")
	if err != nil {
		t.Fatalf("GET /api/health: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected 200, got %d", resp.StatusCode)
	}

	var result map[string]string
	json.NewDecoder(resp.Body).Decode(&result)
	if result["status"] != "ok" {
		t.Errorf("expected status ok, got %s", result["status"])
	}
}

// TestEndpointsWithoutProvider 无 provider 时端点返回 500
func TestEndpointsWithoutProvider(t *testing.T) {
	s := NewServer(nil)
	server := httptest.NewServer(s.Router())
	defer server.Close()

	// I-04-001 修复：测试 nil provider 时端点返回 500（非 notImplemented 占位）
	endpoints := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/services"},
		{http.MethodGet, "/api/system/status"},
		{http.MethodGet, "/api/extensions"},
		{http.MethodGet, "/api/events"},
		{http.MethodGet, "/api/settings"},
	}

	for _, ep := range endpoints {
		req, err := http.NewRequest(ep.method, server.URL+ep.path, nil)
		if err != nil {
			t.Fatalf("creating request %s %s: %v", ep.method, ep.path, err)
		}

		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", ep.method, ep.path, err)
		}
		resp.Body.Close()

		// nil provider 时 handler 返回 ErrInternal，映射到 HTTP 500
		// 而非 HTTP 501，因为错误码体系中无 501 专用码
		if resp.StatusCode != http.StatusInternalServerError {
			t.Errorf("%s %s: expected 500, got %d", ep.method, ep.path, resp.StatusCode)
		}
	}
}

// TestAuthVerifyEndpoint 认证端点正常工作
func TestAuthVerifyEndpoint(t *testing.T) {
	s := NewServer(nil)
	server := httptest.NewServer(s.Router())
	defer server.Close()

	// POST /api/auth/verify 无body返回400
	req, err := http.NewRequest(http.MethodPost, server.URL+"/api/auth/verify", nil)
	if err != nil {
		t.Fatalf("creating request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /api/auth/verify: %v", err)
	}
	defer resp.Body.Close()

	// 空body导致JSON解析失败，返回400
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", resp.StatusCode)
	}
}

// TestAuthModes_RequestLevel 挂载 api.Server 后，对三种认证模式做请求级端到端验证（L-04-001）
// 重点验证 always_token 模式下 /api/health 作为公共端点绕过认证。
func TestAuthModes_RequestLevel(t *testing.T) {
	// ---------- always_token 模式 ----------
	s := NewServer(&config.Config{Settings: config.Settings{AuthMode: "always_token", AuthToken: "secret"}})
	r := s.Router()

	// /api/health 为公共端点，绕过认证 → 200（即便带错误 token 也为 200）
	healthReq := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	healthReq.Header.Set("Authorization", "Bearer wrong")
	hr := httptest.NewRecorder()
	r.ServeHTTP(hr, healthReq)
	if hr.Code != http.StatusOK {
		t.Errorf("always_token: /api/health 应绕过认证(200)，实际 %d", hr.Code)
	}

	// /api/health/ 尾斜杠变体同样应绕过认证且返回 200（兼容反向代理与探针）
	healthSlashReq := httptest.NewRequest(http.MethodGet, "/api/health/", nil)
	healthSlashReq.Header.Set("Authorization", "Bearer wrong")
	hsr := httptest.NewRecorder()
	r.ServeHTTP(hsr, healthSlashReq)
	if hsr.Code != http.StatusOK {
		t.Errorf("always_token: /api/health/ 应绕过认证且返回 200，实际 %d", hsr.Code)
	}

	// /api/auth/verify 亦为公共端点 → 不应返回 401
	verifyReq := httptest.NewRequest(http.MethodPost, "/api/auth/verify", nil)
	verifyReq.Header.Set("Content-Type", "application/json")
	vr := httptest.NewRecorder()
	r.ServeHTTP(vr, verifyReq)
	if vr.Code == http.StatusUnauthorized {
		t.Errorf("always_token: /api/auth/verify 应绕过认证，实际 401")
	}

	// /api/auth/verify/ 尾斜杠变体应保留 POST 方法且不返回 401/404
	verifySlashReq := httptest.NewRequest(http.MethodPost, "/api/auth/verify/", nil)
	verifySlashReq.Header.Set("Content-Type", "application/json")
	vsr := httptest.NewRecorder()
	r.ServeHTTP(vsr, verifySlashReq)
	if vsr.Code == http.StatusUnauthorized || vsr.Code == http.StatusNotFound || vsr.Code == http.StatusMethodNotAllowed {
		t.Errorf("always_token: /api/auth/verify/ 应绕过认证并路由到 POST handler，实际 %d", vsr.Code)
	}

	// 受保护路由无 token → 401 AUTH_REQUIRED
	noTok := httptest.NewRequest(http.MethodGet, "/api/services", nil)
	nr := httptest.NewRecorder()
	r.ServeHTTP(nr, noTok)
	if nr.Code != http.StatusUnauthorized {
		t.Errorf("always_token: /api/services 无 token 应 401，实际 %d", nr.Code)
	}
	var noTokResp struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.NewDecoder(nr.Body).Decode(&noTokResp)
	if noTokResp.Error.Code != string(errors.ErrAuthRequired) {
		t.Errorf("always_token: 期望 AUTH_REQUIRED，实际 %q", noTokResp.Error.Code)
	}

	// 受保护路由无效 token → 401 AUTH_INVALID
	badTok := httptest.NewRequest(http.MethodGet, "/api/services", nil)
	badTok.Header.Set("Authorization", "Bearer wrong")
	br := httptest.NewRecorder()
	r.ServeHTTP(br, badTok)
	if br.Code != http.StatusUnauthorized {
		t.Errorf("always_token: /api/services 错误 token 应 401，实际 %d", br.Code)
	}
	var badTokResp struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.NewDecoder(br.Body).Decode(&badTokResp)
	if badTokResp.Error.Code != string(errors.ErrAuthInvalid) {
		t.Errorf("always_token: 期望 AUTH_INVALID，实际 %q", badTokResp.Error.Code)
	}

	// 受保护路由有效 token → 通过认证到达 handler（无 provider 返回 500，但关键是非 401）
	goodTok := httptest.NewRequest(http.MethodGet, "/api/services", nil)
	goodTok.Header.Set("Authorization", "Bearer secret")
	gr := httptest.NewRecorder()
	r.ServeHTTP(gr, goodTok)
	if gr.Code == http.StatusUnauthorized {
		t.Errorf("always_token: /api/services 正确 token 不应为 401，实际 401")
	}

	// ---------- local_skip 模式：远程 IP 无 token → 401 ----------
	ls := NewServer(&config.Config{Settings: config.Settings{AuthMode: "local_skip", AuthToken: "secret", LocalNetworks: []string{"127.0.0.0/8"}}})
	lsr := ls.Router()
	remote := httptest.NewRequest(http.MethodGet, "/api/services", nil)
	remote.RemoteAddr = "1.2.3.4:1234" // 非本地网段
	lsrr := httptest.NewRecorder()
	lsr.ServeHTTP(lsrr, remote)
	if lsrr.Code != http.StatusUnauthorized {
		t.Errorf("local_skip: 远程 IP 无 token 应 401，实际 %d", lsrr.Code)
	}

	// local_skip 模式：loopback IP 免认证
	local := httptest.NewRequest(http.MethodGet, "/api/services", nil)
	local.RemoteAddr = "127.0.0.1:1234"
	lslr := httptest.NewRecorder()
	lsr.ServeHTTP(lslr, local)
	if lslr.Code == http.StatusUnauthorized {
		t.Errorf("local_skip: loopback IP 应跳过认证，实际 401")
	}

	// ---------- none 模式：所有请求免认证 ----------
	ns := NewServer(&config.Config{Settings: config.Settings{AuthMode: "none"}})
	nsr := ns.Router()
	noneReq := httptest.NewRequest(http.MethodGet, "/api/services", nil)
	nsrr := httptest.NewRecorder()
	nsr.ServeHTTP(nsrr, noneReq)
	if nsrr.Code == http.StatusUnauthorized {
		t.Errorf("none: 请求应跳过认证，实际 401")
	}
}

// TestServer_Start_AddrReady 验证 Start 的 addrReady 回调返回实际监听地址。
func TestServer_Start_AddrReady(t *testing.T) {
	// 先占用一个已知端口，再让 supd Start 用同端口（确保能拿到实际地址）
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("预占端口失败: %v", err)
	}
	addr := ln.Addr().String()
	ln.Close()

	s := NewServer(&config.Config{Settings: config.Settings{HTTPListen: addr}})

	got := make(chan string, 1)
	errCh := make(chan error, 1)
	go func() {
		errCh <- s.Start(func(actual string) {
			got <- actual
		})
	}()

	select {
	case actual := <-got:
		// 回调地址应与请求地址一致（host:port 形式）
		if actual != addr {
			t.Errorf("addrReady 回调 = %q, want %q", actual, addr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("addrReady 回调超时未触发")
	}

	// 关闭服务器
	if err := s.Stop(context.Background()); err != nil {
		t.Logf("Stop 返回: %v", err)
	}
	_ = errCh
}

// TestServer_Start_PortZero 验证 :0 动态端口场景下回调返回非 :0 的实际地址。
func TestServer_Start_PortZero(t *testing.T) {
	s := NewServer(&config.Config{Settings: config.Settings{HTTPListen: "127.0.0.1:0"}})

	got := make(chan string, 1)
	go func() {
		_ = s.Start(func(actual string) {
			got <- actual
		})
	}()

	select {
	case actual := <-got:
		_, port, err := net.SplitHostPort(actual)
		if err != nil {
			t.Fatalf("回调地址 %q 无法拆分: %v", actual, err)
		}
		if port == "0" || port == "" {
			t.Errorf("动态端口应为非 0 实际端口，got %q", actual)
		}
	case <-time.After(2 * time.Second):
		t.Fatal(":0 回调超时未触发")
	}

	_ = s.Stop(context.Background())
}

// TestServer_Start_NilCallback 验证传 nil 回调不 panic 且能正常服务。
func TestServer_Start_NilCallback(t *testing.T) {
	s := NewServer(&config.Config{Settings: config.Settings{HTTPListen: "127.0.0.1:0"}})

	errCh := make(chan error, 1)
	go func() {
		errCh <- s.Start(nil)
	}()

	// 给一点时间让 Listen 完成（回调为 nil，无法精确同步，用轮询健康端点）
	deadline := time.Now().Add(2 * time.Second)
	var ok bool
	for time.Now().Before(deadline) {
		s.httpServerMu.RLock()
		started := s.httpServer != nil
		s.httpServerMu.RUnlock()
		if started {
			ok = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !ok {
		t.Fatal("Start(nil) 未在超时内完成 Listen")
	}

	_ = s.Stop(context.Background())
}

// TestServer_Start_ListenError 验证端口占用时返回错误（语义同 ListenAndServe）。
func TestServer_Start_ListenError(t *testing.T) {
	// 占用一个端口不释放
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("预占端口失败: %v", err)
	}
	defer ln.Close()
	addr := ln.Addr().String()

	s := NewServer(&config.Config{Settings: config.Settings{HTTPListen: addr}})
	err = s.Start(nil)
	if err == nil {
		t.Error("端口被占用时 Start 应返回错误，实际 nil")
	}
}

// TestSetupStaticFiles_UnknownAPIReturns404JSON_DEX01 验证 D-EX-01：
// 挂载前端静态资源与 SPA fallback 后，未知 /api 路径必须返回 404 结构化 JSON（禁止返回 index.html），
// 非 API 前端 SPA 路由（含 /api-docs）与静态文件仍正常返回，且 always_token 下未认证访问 /api 变体仍先返 401。
func TestSetupStaticFiles_UnknownAPIReturns404JSON_DEX01(t *testing.T) {
	webFS := http.FS(fstest.MapFS{
		"index.html":    &fstest.MapFile{Data: []byte("<!doctype html><html>SPA</html>")},
		"assets/app.js": &fstest.MapFile{Data: []byte("console.log('ok');")},
	})

	t.Run("none_mode_unknown_api_returns_404_json_and_spa_works", func(t *testing.T) {
		s := NewServer(&config.Config{Settings: config.Settings{AuthMode: "none"}})
		s.SetupStaticFiles(webFS)

		for _, apiPath := range []string{"/api/nonexistent", "/api/runs", "/api", "/api/", "//api/nonexistent"} {
			req := httptest.NewRequest(http.MethodGet, apiPath, nil)
			rec := httptest.NewRecorder()
			s.Router().ServeHTTP(rec, req)

			if rec.Code != http.StatusNotFound {
				t.Errorf("GET %s status = %d, want 404; body=%s", apiPath, rec.Code, rec.Body.String())
				continue
			}
			if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
				t.Errorf("GET %s Content-Type = %q, want application/json", apiPath, ct)
			}
			var payload struct {
				Error struct {
					Code    string `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
				t.Errorf("GET %s invalid JSON body %q: %v", apiPath, rec.Body.String(), err)
				continue
			}
			if payload.Error.Code != string(errors.ErrInvalidRequest) {
				t.Errorf("GET %s error.code = %q, want %q", apiPath, payload.Error.Code, errors.ErrInvalidRequest)
			}
		}

		for _, spaPath := range []string{"/services/foo", "/api-docs", "/"} {
			req := httptest.NewRequest(http.MethodGet, spaPath, nil)
			rec := httptest.NewRecorder()
			s.Router().ServeHTTP(rec, req)
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "<html>SPA</html>") {
				t.Errorf("GET %s expected 200 SPA index.html, got status=%d body=%q", spaPath, rec.Code, rec.Body.String())
			}
		}

		assetReq := httptest.NewRequest(http.MethodGet, "/assets/app.js", nil)
		assetRec := httptest.NewRecorder()
		s.Router().ServeHTTP(assetRec, assetReq)
		if assetRec.Code != http.StatusOK || !strings.Contains(assetRec.Body.String(), "console.log('ok')") {
			t.Errorf("GET /assets/app.js expected 200 static js, got status=%d body=%q", assetRec.Code, assetRec.Body.String())
		}
	})

	t.Run("always_token_enforces_401_before_404_on_api_paths", func(t *testing.T) {
		s := NewServer(&config.Config{Settings: config.Settings{
			AuthMode:  "always_token",
			AuthToken: "secret-tok",
		}})
		s.SetupStaticFiles(webFS)

		for _, apiPath := range []string{"/api/nonexistent", "/api", "//api/nonexistent"} {
			req := httptest.NewRequest(http.MethodGet, apiPath, nil)
			rec := httptest.NewRecorder()
			s.Router().ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Errorf("unauth GET %s status = %d, want 401; body=%s", apiPath, rec.Code, rec.Body.String())
			}

			authReq := httptest.NewRequest(http.MethodGet, apiPath, nil)
			authReq.Header.Set("Authorization", "Bearer secret-tok")
			authRec := httptest.NewRecorder()
			s.Router().ServeHTTP(authRec, authReq)
			if authRec.Code != http.StatusNotFound {
				t.Errorf("auth GET %s status = %d, want 404; body=%s", apiPath, authRec.Code, authRec.Body.String())
			}
		}

		// 非 API SPA 路径（含 /api-docs）在 always_token 下仍免认证加载前端登录页
		spaReq := httptest.NewRequest(http.MethodGet, "/api-docs", nil)
		spaRec := httptest.NewRecorder()
		s.Router().ServeHTTP(spaRec, spaReq)
		if spaRec.Code != http.StatusOK || !strings.Contains(spaRec.Body.String(), "<html>SPA</html>") {
			t.Errorf("always_token GET /api-docs status=%d body=%q, want 200 SPA", spaRec.Code, spaRec.Body.String())
		}
	})
}
