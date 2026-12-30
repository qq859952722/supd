package api

import (
	"encoding/json"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/supdorg/supd/internal/config"
	"github.com/supdorg/supd/internal/core"
	"github.com/supdorg/supd/internal/guard"
)

// TestHandleServiceResources_VirtualSystemDiskStatUsesHostServiceDir_G0601 验证 G-06-01：
// 虚拟系统服务在停机态（PID=0）与运行态（PID>0）调用 GET /api/services/{name}/resources 时，
// 宿主机 Statfs 必须查询宿主机服务目录视图而非容器内 /opt/<svc> 或 /app 路径，确保 DiskTotalMB > 0；
// 非虚拟系统服务配置尚不存在的子目录 workdir 时，应安全回退至 serviceRoot 统计分区容量。
func TestHandleServiceResources_VirtualSystemDiskStatUsesHostServiceDir_G0601(t *testing.T) {
	baseDir := t.TempDir()
	extDir := t.TempDir()

	makeSvc := func(name string) string {
		svcDir := filepath.Join(baseDir, "services", name)
		if err := os.MkdirAll(svcDir, 0755); err != nil {
			t.Fatal(err)
		}
		cfgPath := filepath.Join(svcDir, "service.yaml")
		if err := os.WriteFile(cfgPath, []byte("name: "+name+"\n"), 0644); err != nil {
			t.Fatal(err)
		}
		return cfgPath
	}

	virtDefaultCfg := makeSvc("virt-default")
	virtAbsCfg := makeSvc("virt-abs")
	virtCollisionCfg := makeSvc("virt-collision")
	virtLinkProcCfg := makeSvc("virt-link-proc")
	if err := os.Symlink("/proc", filepath.Join(filepath.Dir(virtLinkProcCfg), "link-to-proc")); err != nil {
		t.Fatal(err)
	}
	hostMissingSubCfg := makeSvc("host-missing-sub")
	hostExtWorkdirCfg := makeSvc("host-ext-workdir")

	var expectedHostStat syscall.Statfs_t
	if err := syscall.Statfs(filepath.Dir(virtCollisionCfg), &expectedHostStat); err != nil || expectedHostStat.Bsize <= 0 || expectedHostStat.Blocks == 0 {
		t.Fatalf("statfs host service dir failed: err=%v stat=%+v", err, expectedHostStat)
	}
	expectedHostTotalMB := float64(expectedHostStat.Blocks*uint64(expectedHostStat.Bsize)) / 1024 / 1024

	curPID := os.Getpid()
	states := map[string]ServiceStateInfo{
		"virt-default-stopped": {
			Name:       "virt-default-stopped",
			State:      core.StateDown,
			PID:        0,
			ConfigPath: virtDefaultCfg,
			Config: &config.ServiceConfig{
				Name:   "virt-default-stopped",
				System: "deb12",
			},
		},
		"virt-default-running": {
			Name:       "virt-default-running",
			State:      core.StateReady,
			PID:        curPID,
			ConfigPath: virtDefaultCfg,
			Config: &config.ServiceConfig{
				Name:   "virt-default-running",
				System: "deb12",
			},
		},
		"virt-abs-stopped": {
			Name:       "virt-abs-stopped",
			State:      core.StateDown,
			PID:        0,
			ConfigPath: virtAbsCfg,
			Config: &config.ServiceConfig{
				Name:    "virt-abs-stopped",
				System:  "deb12",
				Workdir: "/nonexistent-in-host-app-g0601",
			},
		},
		"virt-abs-running": {
			Name:       "virt-abs-running",
			State:      core.StateReady,
			PID:        curPID,
			ConfigPath: virtAbsCfg,
			Config: &config.ServiceConfig{
				Name:    "virt-abs-running",
				System:  "deb12",
				Workdir: "/nonexistent-in-host-app-g0601",
			},
		},
		// 容器绝对路径碰巧在宿主机存在且位于独立文件系统（/proc 的 Statfs Blocks==0）时，
		// 仍必须查询宿主机 serviceRoot 分区而非被 /proc 截胡或错报其他分区。
		"virt-host-collision-stopped": {
			Name:       "virt-host-collision-stopped",
			State:      core.StateDown,
			PID:        0,
			ConfigPath: virtCollisionCfg,
			Config: &config.ServiceConfig{
				Name:    "virt-host-collision-stopped",
				System:  "deb12",
				Workdir: "/proc",
			},
		},
		"virt-host-collision-running": {
			Name:       "virt-host-collision-running",
			State:      core.StateReady,
			PID:        curPID,
			ConfigPath: virtCollisionCfg,
			Config: &config.ServiceConfig{
				Name:    "virt-host-collision-running",
				System:  "deb12",
				Workdir: "/proc",
			},
		},
		// 服务目录下存在指向伪文件系统（/proc，Statfs 返回 err==nil 但 Blocks==0）的相对软链时，
		// 应安全回退宿主机 serviceRoot 统计真实分区容量。
		"virt-pseudo-fs-symlink-fallback": {
			Name:       "virt-pseudo-fs-symlink-fallback",
			State:      core.StateDown,
			PID:        0,
			ConfigPath: virtLinkProcCfg,
			Config: &config.ServiceConfig{
				Name:    "virt-pseudo-fs-symlink-fallback",
				System:  "deb12",
				Workdir: "./link-to-proc",
			},
		},
		"host-missing-sub": {
			Name:       "host-missing-sub",
			State:      core.StateDown,
			PID:        0,
			ConfigPath: hostMissingSubCfg,
			Config: &config.ServiceConfig{
				Name:    "host-missing-sub",
				Workdir: "./not-created-yet",
			},
		},
		"host-ext-workdir": {
			Name:       "host-ext-workdir",
			State:      core.StateReady,
			PID:        curPID,
			ConfigPath: hostExtWorkdirCfg,
			Config: &config.ServiceConfig{
				Name:    "host-ext-workdir",
				Workdir: extDir,
			},
		},
	}

	server := NewServer(&config.Config{Settings: config.Settings{AuthMode: "none"}})
	server.stateProvider = &fakeStateProvider{states: states}

	for name, info := range states {
		t.Run(name, func(t *testing.T) {
			rec := doAPICall(t, server, http.MethodGet, "/api/services/"+name+"/resources", nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET resources for %s: status = %d, body = %s", name, rec.Code, rec.Body.String())
			}
			var got ResourceResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatalf("decode response failed: %v", err)
			}
			if got.DiskTotalMB <= 0 {
				t.Fatalf("%s: expected DiskTotalMB > 0, got %v", name, got.DiskTotalMB)
			}
			if got.DiskUsedMB < 0 || got.DiskUsedMB > got.DiskTotalMB {
				t.Fatalf("%s: invalid DiskUsedMB=%v (DiskTotalMB=%v)", name, got.DiskUsedMB, got.DiskTotalMB)
			}
			if info.Config != nil && info.Config.System != "" {
				if math.Abs(got.DiskTotalMB-expectedHostTotalMB) > 1.0 {
					t.Fatalf("%s: DiskTotalMB=%v does not match host serviceRoot partition %v", name, got.DiskTotalMB, expectedHostTotalMB)
				}
			}
		})
	}
}

func TestHandleServiceResources_SnapEnginePopulatesMemoryPercent_G06EX01(t *testing.T) {
	baseDir := t.TempDir()
	svcDir := filepath.Join(baseDir, "services", "selfsvc")
	if err := os.MkdirAll(svcDir, 0755); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(svcDir, "service.yaml")
	if err := os.WriteFile(cfgPath, []byte("name: selfsvc\n"), 0644); err != nil {
		t.Fatal(err)
	}

	server := NewServer(&config.Config{Settings: config.Settings{AuthMode: "none"}})
	server.stateProvider = &fakeStateProvider{
		states: map[string]ServiceStateInfo{
			"selfsvc": {
				Name:       "selfsvc",
				State:      core.StateReady,
				PID:        os.Getpid(),
				ConfigPath: cfgPath,
				Config:     &config.ServiceConfig{Name: "selfsvc"},
			},
		},
	}
	server.snapEngine = guard.NewProcessSnapshotEngine()

	rec := doAPICall(t, server, http.MethodGet, "/api/services/selfsvc/resources", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var got ResourceResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode failed: %v", err)
	}
	if got.ProcessCount < 1 {
		t.Fatalf("ProcessCount = %d, want >= 1", got.ProcessCount)
	}
	if got.MemoryMB <= 0 {
		t.Fatalf("MemoryMB = %v, want > 0", got.MemoryMB)
	}
	if got.MemoryPercent <= 0 || got.MemoryPercent > 100 {
		t.Fatalf("MemoryPercent = %v, want in (0, 100]", got.MemoryPercent)
	}
}
