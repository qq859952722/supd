package guard

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func (g *OrphanGuard) attributeOrphanLocked(root *RawProc, services map[string]ServiceMeta) attrCacheEntry {
	res := attrCacheEntry{originKind: "unknown"}

	// 维度 1: Mount Namespace Inode 精确匹配（抗 clearenv + setsid）
	if inode := ReadMountNSInode(root.PID); inode != 0 && inode != g.supdMountNS {
		if owner, ok := g.mountNSOwners[inode]; ok {
			res.originKind = owner.Kind
			res.originService = owner.ServiceName
			res.originExt = owner.ExtName
			res.virtualSystem = owner.SystemName
			res.source = "mount_ns"
			return res
		}
	}

	// 维度 2: /proc/<pid>/environ 中的 SUPD_ORIGIN / SUPD_VIRTUAL_SYSTEM / SUPD_EXTENSION / SUPD_SERVICE
	if envMap := readProcSupdEnv(root.PID); len(envMap) > 0 {
		if vs := envMap["SUPD_VIRTUAL_SYSTEM"]; vs != "" {
			res.virtualSystem = vs
		}
		if origin := envMap["SUPD_ORIGIN"]; origin != "" {
			if strings.HasPrefix(origin, "extension:") {
				res.originKind = "extension"
				res.originExt = strings.TrimPrefix(origin, "extension:")
				res.originService = envMap["SUPD_SERVICE"]
				res.source = "env"
				return res
			}
			if strings.HasPrefix(origin, "service:") {
				res.originKind = "service"
				res.originService = strings.TrimPrefix(origin, "service:")
				if res.virtualSystem == "" {
					if sm, ok := services[res.originService]; ok {
						res.virtualSystem = sm.SystemName
					}
				}
				res.source = "env"
				return res
			}
		}
		if ext := envMap["SUPD_EXTENSION"]; ext != "" {
			res.originKind = "extension"
			res.originExt = ext
			res.originService = envMap["SUPD_SERVICE"]
			res.source = "env"
			return res
		}
		if svc := envMap["SUPD_SERVICE"]; svc != "" {
			res.originKind = "service"
			res.originService = svc
			res.source = "env"
			return res
		}
	}

	// 维度 3: /proc/<pid>/mountinfo 无状态解析虚拟系统 rootfs 与 /opt/<svc>
	if sysName, svcName := parseMountInfoOrigin(root.PID); sysName != "" || svcName != "" {
		res.virtualSystem = sysName
		if svcName != "" {
			res.originKind = "service"
			res.originService = svcName
		}
		res.source = "mountinfo"
		return res
	}

	// 维度 4: /proc/<pid>/cwd 或 exe 路径前缀匹配 services/<svc>
	if g.baseDir != "" {
		svcPrefix := filepath.Join(g.baseDir, "services") + string(filepath.Separator)
		for _, p := range []string{readProcSymlink(root.PID, "cwd"), readProcSymlink(root.PID, "exe")} {
			if strings.HasPrefix(p, svcPrefix) {
				rest := strings.TrimPrefix(p, svcPrefix)
				if svcName, _, _ := strings.Cut(rest, string(filepath.Separator)); svcName != "" {
					res.originKind = "service"
					res.originService = svcName
					if sm, ok := services[svcName]; ok {
						res.virtualSystem = sm.SystemName
					}
					res.source = "cwd"
					return res
				}
			}
		}
	}

	return res
}

func verifyProcKey(tk ProcKey, pageSize uint64) bool {
	rp, err := parseProcStat(tk.PID, pageSize)
	if err != nil {
		return false
	}
	return tk.StartTimeTicks == 0 || rp.StartTimeTicks == tk.StartTimeTicks
}

func verifyProcAliveAndNotZombie(tk ProcKey, pageSize uint64) bool {
	rp, err := parseProcStat(tk.PID, pageSize)
	if err != nil || rp.State == "Z" {
		return false
	}
	return tk.StartTimeTicks == 0 || rp.StartTimeTicks == tk.StartTimeTicks
}

func matchesIgnoreCommand(comm, cmdline string, patterns []string) bool {
	if len(patterns) == 0 {
		return false
	}
	cmdBase := comm
	if fields := strings.Fields(cmdline); len(fields) > 0 {
		if b := filepath.Base(fields[0]); b != "" && b != "." && b != "/" {
			cmdBase = b
		}
	}
	for _, pat := range patterns {
		p := strings.TrimSpace(pat)
		// A-14-2 修复：拒绝通配符与路径分隔符，改为精确命令名匹配，防止 "*" 全量豁免所有孤儿进程
		if p == "" || strings.ContainsAny(p, "*?[]/\\ \t") {
			continue
		}
		if p == comm || p == cmdBase {
			return true
		}
	}
	return false
}

func readProcSupdEnv(pid int) map[string]string {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
	if err != nil || len(data) == 0 {
		return nil
	}
	out := make(map[string]string)
	for _, entry := range strings.Split(string(data), "\x00") {
		if !strings.HasPrefix(entry, "SUPD_") {
			continue
		}
		if k, v, ok := strings.Cut(entry, "="); ok {
			out[k] = v
		}
	}
	return out
}

func parseMountInfoOrigin(pid int) (sysName, svcName string) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/mountinfo", pid))
	if err != nil {
		return "", ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		rootField := fields[3]
		mountPoint := fields[4]
		if sysName == "" && strings.Contains(rootField, "/systems/") && strings.HasSuffix(rootField, "/rootfs") {
			idx := strings.Index(rootField, "/systems/")
			rest := rootField[idx+len("/systems/"):]
			if name, _, ok := strings.Cut(rest, "/"); ok && name != "" {
				sysName = name
			}
		}
		if svcName == "" && strings.HasPrefix(mountPoint, "/opt/") && !strings.HasPrefix(mountPoint, "/opt/.supd-ext/") {
			rest := strings.TrimPrefix(mountPoint, "/opt/")
			if name, _, _ := strings.Cut(rest, "/"); name != "" {
				svcName = name
			}
		}
	}
	return sysName, svcName
}

func readProcSymlink(pid int, name string) string {
	target, err := os.Readlink(fmt.Sprintf("/proc/%d/%s", pid, name))
	if err != nil {
		return ""
	}
	return target
}

func collectTreePIDsList(trees []OrphanProcessTree) []int {
	pids := make([]int, 0, len(trees))
	for _, t := range trees {
		pids = append(pids, t.PID)
	}
	return pids
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
