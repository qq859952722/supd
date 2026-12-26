package cli

import (
	"bytes"
	"context"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/supdorg/supd/internal/api"
	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/core"
	"github.com/supdorg/supd/internal/extension"
	"github.com/supdorg/supd/internal/watch"
)

type contractMockOperator struct {
	started []string
	stopped []string
}

func (m *contractMockOperator) StartService(name string) error                  { m.started = append(m.started, name); return nil }
func (m *contractMockOperator) StopService(name string) error                   { m.stopped = append(m.stopped, name); return nil }
func (m *contractMockOperator) RestartService(name string) error                { return nil }
func (m *contractMockOperator) SendSignal(name string, sig syscall.Signal) error { return nil }
func (m *contractMockOperator) ForceStopService(name string) error              { return nil }
func (m *contractMockOperator) ClearFailedState(name string) error              { return nil }

type contractMockLogProvider struct{}

func (m *contractMockLogProvider) GetServiceLogs(serviceName string, sincePos int64) ([]string, int64, error) {
	if sincePos > 0 {
		return []string{}, sincePos, nil
	}
	return []string{"line-1", "line-2"}, 14, nil
}
func (m *contractMockLogProvider) SearchServiceLogs(serviceName, pattern string, maxLines int) ([]string, error) {
	return nil, nil
}

type contractMockExtProvider struct {
	api.ExtensionProvider
}

func (m *contractMockExtProvider) GetExtension(name string) (*api.ExtensionInfo, bool) {
	if name == "demo-ext" {
		return &api.ExtensionInfo{
			Name:    "demo-ext",
			Enabled: true,
			Meta: &config.ExtensionMeta{
				Name:    "demo-ext",
				Actions: []config.Action{{ID: "run", Label: "Run"}},
			},
		}, true
	}
	return nil, false
}

func (m *contractMockExtProvider) RunExtension(ctx context.Context, name, actionID, service string, dryRun bool, env map[string]string) (*extension.RunResult, error) {
	return &extension.RunResult{
		RunID:         "run-contract-1",
		ExtensionName: name,
		ActionID:      actionID,
		State:         extension.TaskRunning,
	}, nil
}

// TestCLIContract_RealAPIServer 验证 CLI 对真实 api.NewServer JSON 契约的兼容性（L-04 / F-07-01 / F-07-02 / P-01-01）
func TestCLIContract_RealAPIServer(t *testing.T) {
	cfg := &config.Config{}
	config.SetDefaults(cfg)
	cfg.Settings.AuthMode = "none"

	smUp := core.NewStateMachine()
	smUp.SetName("svc-up")
	_, _ = smUp.Transition(core.EventDependsReady)
	_, _ = smUp.Transition(core.EventProcessStarted)

	smDown := core.NewStateMachine()
	smDown.SetName("svc-down")

	autoFalse := false
	disc := &watch.DiscoveryResult{
		Services: map[string]*watch.ServiceEntry{
			"svc-up": {
				Name:   "svc-up",
				Config: &config.ServiceConfig{Name: "svc-up", Command: []string{"/bin/true"}},
			},
			"svc-down": {
				Name:   "svc-down",
				Config: &config.ServiceConfig{Name: "svc-down", Command: []string{"/bin/true"}, Autostart: &autoFalse},
			},
		},
	}

	stateProvider := &api.CoreStateProvider{
		StateMachines: map[string]*core.StateMachine{
			"svc-up":   smUp,
			"svc-down": smDown,
		},
		ProcessMgr: core.NewProcessManager(),
		Discovery:  disc,
		Config:     cfg,
		StartTime:  time.Now(),
	}
	op := &contractMockOperator{}

	srv := api.NewServer(cfg)
	srv.SetProviders(
		stateProvider,
		op,
		&contractMockExtProvider{},
		nil, nil, nil, nil, nil, nil, nil,
		&contractMockLogProvider{},
		nil, nil,
		api.NewEventRingBuffer(200),
		nil,
	)

	ts := httptest.NewServer(srv.Router())
	defer ts.Close()

	client := NewAPIClient(ts.URL, "")

	// 1. status 单服务 & 全部服务都能正确消费真实 JSON（status 字段 + float64 uptime）并校验渲染输出
	var singleOut bytes.Buffer
	singleCmd := &cobra.Command{}
	singleCmd.SetOut(&singleOut)
	if err := showServiceStatusWithFormat(client, "svc-up", OutputJSON, singleCmd); err != nil {
		t.Fatalf("showServiceStatusWithFormat(svc-up) failed: %v", err)
	}
	if !strings.Contains(singleOut.String(), `"svc-up"`) || !strings.Contains(singleOut.String(), `"up"`) {
		t.Fatalf("expected rendered status output to include svc-up and up, got: %s", singleOut.String())
	}
	var allOut bytes.Buffer
	allCmd := &cobra.Command{}
	allCmd.SetOut(&allOut)
	if err := showAllServicesStatusWithFormat(client, OutputJSON, allCmd); err != nil {
		t.Fatalf("showAllServicesStatusWithFormat failed: %v", err)
	}
	if !strings.Contains(allOut.String(), `"svc-up"`) || !strings.Contains(allOut.String(), `"svc-down"`) {
		t.Fatalf("expected rendered all-services status output to include svc-up and svc-down, got: %s", allOut.String())
	}

	// 2. stop --all 必须基于真实 status 字段跳过 svc-down，仅停止 svc-up
	if err := stopAllServices(client); err != nil {
		t.Fatalf("stopAllServices failed: %v", err)
	}
	if len(op.stopped) != 1 || op.stopped[0] != "svc-up" {
		t.Fatalf("expected only svc-up stopped via real API contract, got %v", op.stopped)
	}

	// 3. start --all 真实批量启动端点契约（自动跳过 autostart:false）
	if err := startAllServices(client); err != nil {
		t.Fatalf("startAllServices failed: %v", err)
	}
	if len(op.started) == 0 {
		t.Fatalf("expected startAllServices to invoke start on eligible services, got %v", op.started)
	}
	for _, s := range op.started {
		if s == "svc-down" {
			t.Fatalf("expected startAllServices to skip autostart:false svc-down, got started=%v", op.started)
		}
	}

	// 4. logs 真实 JSON 响应契约（data 数组，每项含 content）
	pages, _, err := fetchLogTailPages(client, "svc-up", time.Time{}, 10)
	if err != nil {
		t.Fatalf("fetchLogTailPages failed: %v", err)
	}
	if len(pages) != 2 || !strings.Contains(pages[0], "line-1") || !strings.Contains(pages[1], "line-2") {
		t.Fatalf("expected log lines [line-1, line-2] from fetchLogTailPages, got %#v", pages)
	}

	// 5. ext run 真实 CLI 函数 runExtRun 端到端契约验证（含 run_id 与 state 解码）
	prevGetClient := getAPIClient
	prevAction, prevService, prevEnv := extAction, extService, extEnv
	getAPIClient = func() *APIClient { return NewAPIClient(ts.URL, "") }
	extAction = "run"
	extService = ""
	extEnv = nil
	defer func() {
		getAPIClient = prevGetClient
		extAction, extService, extEnv = prevAction, prevService, prevEnv
	}()
	if err := runExtRun(extRunCmd, []string{"demo-ext"}); err != nil {
		t.Fatalf("runExtRun(demo-ext) failed: %v", err)
	}
}
