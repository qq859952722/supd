package guard

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// waitProcExecReady 等待子进程完成内核 load_elf_binary（含 mm->env_start/env_end 初始化）。
// Go 的 forkExec 在 execve 关闭 O_CLOEXEC 管道时即返回，极短窗口内 /proc/<pid>/environ 可能仍为空；
// 轮询至 environ 非空即可消除跨核时序竞态，通常 1ms 内完成。
func waitProcExecReady(t *testing.T, pid int) {
	t.Helper()
	envPath := fmt.Sprintf("/proc/%d/environ", pid)
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(envPath); err == nil && len(data) > 0 {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("timed out waiting for /proc/%d/environ to become non-empty", pid)
}

// spawnAttrProbeProc 启动一个无孙进程的受控睡眠子进程，用于构造真实的 /proc/<pid>/* 视图。
// 使用 exec.LookPath("sleep") 直接启动 sleep，避免 /bin/sh 派生孤儿孙进程；
// 并通过 t.Cleanup 确保测试结束后必定 Kill + Wait，零进程残留。
func spawnAttrProbeProc(t *testing.T, dir string, env []string) *exec.Cmd {
	t.Helper()
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skipf("sleep binary not found in PATH: %v", err)
	}
	cmd := exec.Command(sleepBin, "30")
	cmd.Dir = dir
	cmd.Env = env
	if err := cmd.Start(); err != nil {
		t.Fatalf("start probe process failed: %v", err)
	}
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	})
	if len(env) > 0 {
		waitProcExecReady(t, cmd.Process.Pid)
	}
	return cmd
}

func TestOrphanAttribution_FourDimensionsFallbackChain_L0101(t *testing.T) {
	baseDir := t.TempDir()
	neutralDir := t.TempDir()

	// 1. 维度 1 最高优先：mount_ns 覆盖冲突的 SUPD_ORIGIN 环境变量
	t.Run("dim1_mount_ns_overrides_environ", func(t *testing.T) {
		cmd := spawnAttrProbeProc(t, neutralDir, []string{
			"PATH=/bin:/usr/bin",
			"SUPD_ORIGIN=service:wrong-svc",
			"SUPD_VIRTUAL_SYSTEM=wrong-sys",
		})
		pid := cmd.Process.Pid
		childInode := ReadMountNSInode(pid)
		if childInode == 0 {
			t.Skip("ReadMountNSInode returned 0 (no /proc/<pid>/ns/mnt access)")
		}

		g := &OrphanGuard{
			baseDir:     baseDir,
			supdMountNS: childInode - 1, // 模拟与子进程处于不同 mount namespace
			mountNSOwners: map[uint64]MountNSOwner{
				childInode: {
					Kind:        "service",
					ServiceName: "ns-svc",
					ExtName:     "",
					SystemName:  "deb12",
				},
			},
		}
		got := g.attributeOrphanLocked(&RawProc{PID: pid}, nil)
		if got.source != "mount_ns" || got.originKind != "service" || got.originService != "ns-svc" || got.virtualSystem != "deb12" {
			t.Fatalf("dim1 attribution = %+v, want source=mount_ns originKind=service originService=ns-svc virtualSystem=deb12", got)
		}
	})

	// 2. 维度 2：/proc/<pid>/environ 四条优先级分支（令 supdMountNS == childInode 跳过维度 1）
	t.Run("dim2_environ_all_branches", func(t *testing.T) {
		newEnvGuard := func(pid int) *OrphanGuard {
			return &OrphanGuard{
				baseDir:       baseDir,
				supdMountNS:   ReadMountNSInode(pid),
				mountNSOwners: map[uint64]MountNSOwner{},
			}
		}

		// 2a: SUPD_ORIGIN=extension:*
		t.Run("origin_extension", func(t *testing.T) {
			cmd := spawnAttrProbeProc(t, neutralDir, []string{
				"PATH=/bin:/usr/bin",
				"SUPD_ORIGIN=extension:backup",
				"SUPD_SERVICE=web",
				"SUPD_VIRTUAL_SYSTEM=deb12",
			})
			g := newEnvGuard(cmd.Process.Pid)
			got := g.attributeOrphanLocked(&RawProc{PID: cmd.Process.Pid}, nil)
			if got.source != "env" || got.originKind != "extension" || got.originExt != "backup" || got.originService != "web" || got.virtualSystem != "deb12" {
				t.Fatalf("dim2a attribution = %+v, want source=env kind=extension ext=backup svc=web sys=deb12", got)
			}
		})

		// 2b: SUPD_ORIGIN=service:* + services map 回填 SystemName
		t.Run("origin_service_backfills_system", func(t *testing.T) {
			cmd := spawnAttrProbeProc(t, neutralDir, []string{
				"PATH=/bin:/usr/bin",
				"SUPD_ORIGIN=service:api",
			})
			g := newEnvGuard(cmd.Process.Pid)
			services := map[string]ServiceMeta{
				"api": {Name: "api", SystemName: "sys-a"},
			}
			got := g.attributeOrphanLocked(&RawProc{PID: cmd.Process.Pid}, services)
			if got.source != "env" || got.originKind != "service" || got.originService != "api" || got.virtualSystem != "sys-a" {
				t.Fatalf("dim2b attribution = %+v, want source=env kind=service svc=api sys=sys-a", got)
			}
		})

		// 2c: SUPD_EXTENSION 兜底（含未知 SUPD_ORIGIN 前缀回退）
		t.Run("fallback_supd_extension", func(t *testing.T) {
			cmd := spawnAttrProbeProc(t, neutralDir, []string{
				"PATH=/bin:/usr/bin",
				"SUPD_ORIGIN=other:ignored",
				"SUPD_EXTENSION=cron-ext",
				"SUPD_SERVICE=web",
			})
			g := newEnvGuard(cmd.Process.Pid)
			got := g.attributeOrphanLocked(&RawProc{PID: cmd.Process.Pid}, nil)
			if got.source != "env" || got.originKind != "extension" || got.originExt != "cron-ext" || got.originService != "web" {
				t.Fatalf("dim2c attribution = %+v, want source=env kind=extension ext=cron-ext svc=web", got)
			}
		})

		// 2d: SUPD_SERVICE 兜底
		t.Run("fallback_supd_service", func(t *testing.T) {
			cmd := spawnAttrProbeProc(t, neutralDir, []string{
				"PATH=/bin:/usr/bin",
				"SUPD_SERVICE=worker",
			})
			g := newEnvGuard(cmd.Process.Pid)
			got := g.attributeOrphanLocked(&RawProc{PID: cmd.Process.Pid}, nil)
			if got.source != "env" || got.originKind != "service" || got.originService != "worker" {
				t.Fatalf("dim2d attribution = %+v, want source=env kind=service svc=worker", got)
			}
		})
	})

	// 3. 维度 4（cwd 回退）：无 SUPD_* 且非隔离 mountinfo 时按 /proc/<pid>/cwd 前缀归因并回填 SystemName
	t.Run("dim4_cwd_prefix_fallback_and_backfill", func(t *testing.T) {
		svcSubDir := filepath.Join(baseDir, "services", "cwd-svc", "work")
		if err := os.MkdirAll(svcSubDir, 0755); err != nil {
			t.Fatal(err)
		}
		cmd := spawnAttrProbeProc(t, svcSubDir, []string{"PATH=/bin:/usr/bin"})
		g := &OrphanGuard{
			baseDir:       baseDir,
			supdMountNS:   ReadMountNSInode(cmd.Process.Pid),
			mountNSOwners: map[uint64]MountNSOwner{},
		}
		services := map[string]ServiceMeta{
			"cwd-svc": {Name: "cwd-svc", SystemName: "sys-cwd"},
		}
		got := g.attributeOrphanLocked(&RawProc{PID: cmd.Process.Pid}, services)
		if got.source != "cwd" || got.originKind != "service" || got.originService != "cwd-svc" || got.virtualSystem != "sys-cwd" {
			t.Fatalf("dim4 cwd attribution = %+v, want source=cwd kind=service svc=cwd-svc sys=sys-cwd", got)
		}
	})

	// 4. 维度 4（exe 回退）：cwd 不在 services/ 下，但 exe 位于 services/<svc>/...
	t.Run("dim4_exe_prefix_fallback", func(t *testing.T) {
		sleepBin, err := exec.LookPath("sleep")
		if err != nil {
			t.Skipf("sleep binary not found: %v", err)
		}
		exeDst := filepath.Join(baseDir, "services", "exe-svc", "bin", "sleep")
		if err := os.MkdirAll(filepath.Dir(exeDst), 0755); err != nil {
			t.Fatal(err)
		}
		srcFile, err := os.Open(sleepBin)
		if err != nil {
			t.Skipf("cannot open sleep binary: %v", err)
		}
		dstFile, err := os.OpenFile(exeDst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
		if err != nil {
			_ = srcFile.Close()
			t.Fatal(err)
		}
		_, copyErr := io.Copy(dstFile, srcFile)
		_ = srcFile.Close()
		closeErr := dstFile.Close()
		if copyErr != nil || closeErr != nil {
			t.Fatalf("copy sleep binary failed: copy=%v close=%v", copyErr, closeErr)
		}

		cmd := exec.Command(exeDst, "30")
		cmd.Dir = neutralDir
		cmd.Env = []string{"PATH=/bin:/usr/bin"}
		if err := cmd.Start(); err != nil {
			t.Skipf("temp dir may be noexec, skipping exe fallback probe: %v", err)
		}
		t.Cleanup(func() {
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			_ = cmd.Wait()
		})
		waitProcExecReady(t, cmd.Process.Pid)

		g := &OrphanGuard{
			baseDir:       baseDir,
			supdMountNS:   ReadMountNSInode(cmd.Process.Pid),
			mountNSOwners: map[uint64]MountNSOwner{},
		}
		services := map[string]ServiceMeta{
			"exe-svc": {Name: "exe-svc", SystemName: "sys-exe"},
		}
		got := g.attributeOrphanLocked(&RawProc{PID: cmd.Process.Pid}, services)
		if got.source != "cwd" || got.originKind != "service" || got.originService != "exe-svc" || got.virtualSystem != "sys-exe" {
			t.Fatalf("dim4 exe attribution = %+v, want source=cwd kind=service svc=exe-svc sys=sys-exe", got)
		}
	})

	// 5. 全维度未命中回退 unknown
	t.Run("all_dimensions_miss_returns_unknown", func(t *testing.T) {
		cmd := spawnAttrProbeProc(t, neutralDir, []string{"PATH=/bin:/usr/bin"})
		g := &OrphanGuard{
			baseDir:       baseDir,
			supdMountNS:   ReadMountNSInode(cmd.Process.Pid),
			mountNSOwners: map[uint64]MountNSOwner{},
		}
		got := g.attributeOrphanLocked(&RawProc{PID: cmd.Process.Pid}, nil)
		if got.originKind != "unknown" || got.originService != "" || got.originExt != "" || got.source != "" {
			t.Fatalf("unknown fallback = %+v, want originKind=unknown and empty service/ext/source", got)
		}
	})
}

func TestOrphanAttribution_ProcVerifyAndHelpers_L0101(t *testing.T) {
	pageSize := uint64(os.Getpagesize())

	// 1. 存活进程：真实 StartTimeTicks / 兼容 0 / 篡改防 PID 复用 / 不存在 PID
	t.Run("verify_proc_key_and_alive_on_running_process", func(t *testing.T) {
		cmd := spawnAttrProbeProc(t, t.TempDir(), []string{"PATH=/bin:/usr/bin"})
		pid := cmd.Process.Pid
		rp, err := parseProcStat(pid, pageSize)
		if err != nil {
			t.Fatalf("parseProcStat(%d) failed: %v", pid, err)
		}

		realKey := ProcKey{PID: pid, StartTimeTicks: rp.StartTimeTicks}
		if !verifyProcKey(realKey, pageSize) {
			t.Fatalf("verifyProcKey(%+v) = false, want true", realKey)
		}
		if !verifyProcAliveAndNotZombie(realKey, pageSize) {
			t.Fatalf("verifyProcAliveAndNotZombie(%+v) = false, want true", realKey)
		}

		compatKey := ProcKey{PID: pid, StartTimeTicks: 0}
		if !verifyProcKey(compatKey, pageSize) || !verifyProcAliveAndNotZombie(compatKey, pageSize) {
			t.Fatalf("compat StartTimeTicks=0 should return true for running proc")
		}

		reusedKey := ProcKey{PID: pid, StartTimeTicks: rp.StartTimeTicks + 999}
		if verifyProcKey(reusedKey, pageSize) {
			t.Fatalf("verifyProcKey should reject mismatched StartTimeTicks")
		}
		if verifyProcAliveAndNotZombie(reusedKey, pageSize) {
			t.Fatalf("verifyProcAliveAndNotZombie should reject mismatched StartTimeTicks")
		}

		missingKey := ProcKey{PID: 999999999, StartTimeTicks: 1}
		if verifyProcKey(missingKey, pageSize) || verifyProcAliveAndNotZombie(missingKey, pageSize) {
			t.Fatalf("missing PID 999999999 should return false")
		}
	})

	// 2. 僵尸态拒绝：进程退出但父进程未 Wait 时，verifyProcAliveAndNotZombie 必须返回 false
	t.Run("verify_proc_alive_rejects_zombie", func(t *testing.T) {
		cmd := exec.Command("/bin/sh", "-c", "exit 0")
		if err := cmd.Start(); err != nil {
			t.Fatalf("start short-lived child failed: %v", err)
		}
		reaped := false
		t.Cleanup(func() {
			if !reaped {
				_ = cmd.Wait()
			}
		})

		pid := cmd.Process.Pid
		var zombieStat *RawProc
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			rp, err := parseProcStat(pid, pageSize)
			if err == nil && rp.State == "Z" {
				zombieStat = rp
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if zombieStat == nil {
			t.Fatalf("child PID %d did not reach zombie state Z within 2s", pid)
		}

		zKey := ProcKey{PID: pid, StartTimeTicks: zombieStat.StartTimeTicks}
		if verifyProcAliveAndNotZombie(zKey, pageSize) {
			t.Fatalf("verifyProcAliveAndNotZombie should return false for zombie PID %d", pid)
		}
		if !verifyProcKey(zKey, pageSize) {
			t.Fatalf("verifyProcKey should still identify un-reaped zombie PID %d by StartTimeTicks", pid)
		}

		// 彻底回收僵尸，随后 verifyProcKey 也必须返回 false
		_ = cmd.Wait()
		reaped = true
		if verifyProcKey(zKey, pageSize) {
			t.Fatalf("verifyProcKey should return false after Wait() reaps PID %d", pid)
		}
	})

	// 3. 边界工具函数：parseMountInfoOrigin / readProcSupdEnv / readProcSymlink / collectTreePIDsList / errString
	t.Run("helper_boundaries", func(t *testing.T) {
		if sys, svc := parseMountInfoOrigin(999999999); sys != "" || svc != "" {
			t.Fatalf("parseMountInfoOrigin(missing) = (%q, %q), want empty", sys, svc)
		}
		// 对当前进程调用不 panic
		_, _ = parseMountInfoOrigin(os.Getpid())

		if env := readProcSupdEnv(999999999); env != nil {
			t.Fatalf("readProcSupdEnv(missing) = %v, want nil", env)
		}
		if link := readProcSymlink(999999999, "cwd"); link != "" {
			t.Fatalf("readProcSymlink(missing) = %q, want empty", link)
		}
		if link := readProcSymlink(os.Getpid(), "cwd"); link == "" {
			t.Fatalf("readProcSymlink(self, cwd) should return non-empty path")
		}

		pids := collectTreePIDsList([]OrphanProcessTree{{PID: 101}, {PID: 202}, {PID: 303}})
		if len(pids) != 3 || pids[0] != 101 || pids[1] != 202 || pids[2] != 303 {
			t.Fatalf("collectTreePIDsList = %v, want [101 202 303]", pids)
		}
		if got := errString(nil); got != "" {
			t.Fatalf("errString(nil) = %q, want empty", got)
		}
		if got := errString(errors.New("boom")); got != "boom" {
			t.Fatalf("errString(boom) = %q, want boom", got)
		}
	})
}
