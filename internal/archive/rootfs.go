package archive

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const (
	// MaxRootFSExtractBytes 单次 RootFS 解压允许的最大总字节数（4 GiB，防 tar/gzip bomb）
	MaxRootFSExtractBytes int64 = 4 << 30
	// MaxRootFSFiles 单次 RootFS 解压允许的最大条目数
	MaxRootFSFiles = 200000
)

// TrackChildPID 可选外部钩子：解压子进程（xz/zstd）启动后注册 PID，返回退出时的注销函数，
// 防止 PID 1 ZombieReaper 抢收及孤儿巡检器误判。
var TrackChildPID func(pid int) func()

// StartManagedCmd 可选外部钩子（A-13-3）：在 spawn 屏障内原子启动子进程并注册 PID。
var StartManagedCmd func(cmd *exec.Cmd) (func(), error)

// ExtractRootFSArchive 流式解压虚拟系统 rootfs 归档（支持 .tar/.tar.gz/.tgz/.tar.xz/.txz/.tar.zst/.tzst），
// 保留文件权限与软链接，统一在 Go 层校验路径穿越、软链接父目录穿透、硬链接越界与解压总大小上限。
func ExtractRootFSArchive(archivePath, destDir string) error {
	lower := strings.ToLower(archivePath)

	var reader io.Reader
	var cmd *exec.Cmd
	var cmdStdout io.ReadCloser
	var untrack func()

	switch {
	case strings.HasSuffix(lower, ".tar.xz") || strings.HasSuffix(lower, ".txz"):
		bin, err := exec.LookPath("xz")
		if err != nil {
			return fmt.Errorf("解压 %s 需要系统 xz 工具: %w", archivePath, err)
		}
		c := exec.Command(bin, "-dc", "--", archivePath)
		stdout, err := c.StdoutPipe()
		if err != nil {
			return fmt.Errorf("创建 xz 输出管道失败: %w", err)
		}
		if StartManagedCmd != nil {
			u, err := StartManagedCmd(c)
			if err != nil {
				return fmt.Errorf("启动 xz 解压失败: %w", err)
			}
			untrack = u
		} else {
			if err := c.Start(); err != nil {
				return fmt.Errorf("启动 xz 解压失败: %w", err)
			}
			if TrackChildPID != nil && c.Process != nil {
				untrack = TrackChildPID(c.Process.Pid)
			}
		}
		reader = stdout
		cmd = c
		cmdStdout = stdout
	case strings.HasSuffix(lower, ".tar.zst") || strings.HasSuffix(lower, ".tzst"):
		bin, err := exec.LookPath("zstd")
		if err != nil {
			return fmt.Errorf("解压 %s 需要系统 zstd 工具: %w", archivePath, err)
		}
		c := exec.Command(bin, "-dc", "--", archivePath)
		stdout, err := c.StdoutPipe()
		if err != nil {
			return fmt.Errorf("创建 zstd 输出管道失败: %w", err)
		}
		if StartManagedCmd != nil {
			u, err := StartManagedCmd(c)
			if err != nil {
				return fmt.Errorf("启动 zstd 解压失败: %w", err)
			}
			untrack = u
		} else {
			if err := c.Start(); err != nil {
				return fmt.Errorf("启动 zstd 解压失败: %w", err)
			}
			if TrackChildPID != nil && c.Process != nil {
				untrack = TrackChildPID(c.Process.Pid)
			}
		}
		reader = stdout
		cmd = c
		cmdStdout = stdout
	default:
		f, err := os.Open(archivePath)
		if err != nil {
			return err
		}
		defer f.Close()
		reader = f
		if strings.HasSuffix(lower, ".gz") || strings.HasSuffix(lower, ".tgz") {
			gzr, err := gzip.NewReader(f)
			if err != nil {
				return err
			}
			defer gzr.Close()
			reader = gzr
		}
	}

	extractErr := extractRootFSTarStream(reader, destDir)
	if cmd != nil {
		// C-04-001 修复：解压中途报错提前返回时，先关闭读端并终止解压子进程再 Wait，防止管道写满死锁
		if extractErr != nil {
			if cmdStdout != nil {
				_ = cmdStdout.Close()
			}
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
		}
		waitErr := cmd.Wait()
		if untrack != nil {
			untrack()
		}
		if extractErr == nil && waitErr != nil {
			return fmt.Errorf("归档解压子进程退出失败: %w", waitErr)
		}
	}
	return extractErr
}

// ensureNoSymlinkParent 检查 absDest 下 relDir 的每一级父目录均不是符号链接，防止 tar 前置软链接写穿透。
func ensureNoSymlinkParent(absDest, target string) error {
	rel, err := filepath.Rel(absDest, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("目标路径越界: %s", target)
	}
	if rel == "." {
		return nil
	}
	parts := strings.Split(rel, string(filepath.Separator))
	cur := absDest
	// 仅检查父目录链（不含最后一级自身，允许覆盖普通文件/重建符号链接）
	for _, part := range parts[:len(parts)-1] {
		if part == "" || part == "." {
			continue
		}
		cur = filepath.Join(cur, part)
		fi, err := os.Lstat(cur)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("拒绝通过符号链接父目录写入: %s", cur)
		}
	}
	return nil
}

func extractRootFSTarStream(reader io.Reader, destDir string) error {
	tr := tar.NewReader(reader)
	absDest, err := filepath.Abs(destDir)
	if err != nil {
		return err
	}
	var totalBytes int64
	var fileCount int

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		fileCount++
		if fileCount > MaxRootFSFiles {
			return fmt.Errorf("归档条目数超出安全上限 (%d)", MaxRootFSFiles)
		}

		cleanName := filepath.Clean(hdr.Name)
		if cleanName == "." || cleanName == "/" {
			continue
		}
		cleanName = strings.TrimPrefix(cleanName, "/")
		target := filepath.Join(absDest, cleanName)
		rel, err := filepath.Rel(absDest, target)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return fmt.Errorf("归档包含非法路径穿越项: %s", hdr.Name)
		}
		if err := ensureNoSymlinkParent(absDest, target); err != nil {
			return fmt.Errorf("归档项 %s 安全校验失败: %w", hdr.Name, err)
		}

		switch hdr.Typeflag {
		case tar.TypeDir:
			if fi, err := os.Lstat(target); err == nil && fi.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("拒绝覆盖符号链接为目录: %s", hdr.Name)
			}
			// R-02-2 修复：确保解压期目录对当前用户可写（至少 0700），避免非 root 解压 0555 目录后子文件写入失败
			dirPerm := hdr.FileInfo().Mode().Perm() | 0700
			if err := os.MkdirAll(target, dirPerm); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
				return err
			}
			if fi, err := os.Lstat(target); err == nil && fi.Mode()&os.ModeSymlink != 0 {
				_ = os.Remove(target)
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, hdr.FileInfo().Mode().Perm())
			if err != nil {
				return err
			}
			remaining := MaxRootFSExtractBytes - totalBytes
			n, copyErr := io.Copy(out, io.LimitReader(tr, remaining+1))
			closeErr := out.Close()
			if copyErr != nil {
				return copyErr
			}
			if closeErr != nil {
				return closeErr
			}
			totalBytes += n
			if totalBytes > MaxRootFSExtractBytes {
				return fmt.Errorf("归档解压体积超出安全上限 (%d bytes)", MaxRootFSExtractBytes)
			}
		case tar.TypeSymlink:
			if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
				return err
			}
			_ = os.Remove(target)
			if err := os.Symlink(hdr.Linkname, target); err != nil {
				return err
			}
		case tar.TypeLink:
			cleanLink := strings.TrimPrefix(filepath.Clean(hdr.Linkname), "/")
			linkTarget := filepath.Join(absDest, cleanLink)
			linkRel, err := filepath.Rel(absDest, linkTarget)
			if err != nil || linkRel == ".." || strings.HasPrefix(linkRel, ".."+string(filepath.Separator)) {
				return fmt.Errorf("归档硬链接目标越界: %s -> %s", hdr.Name, hdr.Linkname)
			}
			if err := ensureNoSymlinkParent(absDest, linkTarget); err != nil {
				return fmt.Errorf("归档硬链接父目录不安全: %s -> %s: %w", hdr.Name, hdr.Linkname, err)
			}
			if fi, err := os.Lstat(linkTarget); err == nil && fi.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("拒绝硬链接到符号链接: %s -> %s", hdr.Name, hdr.Linkname)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
				return err
			}
			_ = os.Remove(target)
			if err := os.Link(linkTarget, target); err != nil {
				return err
			}
		}
	}
	return nil
}

// DetectRootFSOS 从 rootfs/etc/os-release（或 usr/lib/os-release）解析发行版 ID 与 PRETTY_NAME。
// R-02-1 修复：在 rootfs 内安全解析相对/绝对符号链接，避免绝对 symlink 指向宿主机 /usr/lib/os-release。
func DetectRootFSOS(rootfsDir string) (osID, osPrettyName string) {
	absRoot, err := filepath.Abs(rootfsDir)
	if err != nil {
		return "", ""
	}
	absRoot = filepath.Clean(absRoot)
	relCandidates := []string{
		filepath.Join("etc", "os-release"),
		filepath.Join("usr", "lib", "os-release"),
	}
	var f *os.File
	for _, rel := range relCandidates {
		resolved, ok := resolvePathInRootFS(absRoot, rel, 8)
		if !ok {
			continue
		}
		f, err = os.Open(resolved)
		if err == nil {
			break
		}
	}
	if f == nil {
		return "", ""
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		switch k {
		case "ID":
			osID = v
		case "PRETTY_NAME":
			osPrettyName = v
		}
	}
	return osID, osPrettyName
}

// resolvePathInRootFS 在指定 rootfs 目录内安全解析符号链接，防止跳出 rootfs 访问宿主机文件。
func resolvePathInRootFS(absRoot, relPath string, maxDepth int) (string, bool) {
	curRel := strings.TrimPrefix(filepath.Clean(relPath), string(filepath.Separator))
	for depth := 0; depth <= maxDepth; depth++ {
		full := filepath.Join(absRoot, curRel)
		r, err := filepath.Rel(absRoot, full)
		if err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
			return "", false
		}
		fi, err := os.Lstat(full)
		if err != nil {
			return "", false
		}
		if fi.Mode()&os.ModeSymlink == 0 {
			return full, true
		}
		linkTarget, err := os.Readlink(full)
		if err != nil {
			return "", false
		}
		if filepath.IsAbs(linkTarget) {
			curRel = strings.TrimPrefix(filepath.Clean(linkTarget), string(filepath.Separator))
		} else {
			curRel = filepath.Clean(filepath.Join(filepath.Dir(curRel), linkTarget))
		}
	}
	return "", false
}
