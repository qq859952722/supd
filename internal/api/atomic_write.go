package api

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
)

// atomicWriteFile 原子写文件：同目录创建 .supd-tmp-* 临时文件 → 设置权限 → 写入 → fsync → rename → 目录 fsync。
// 临时文件名前缀 .supd-tmp- 会被 watcher.forwardEvents 过滤，避免触发半写误重载。
func atomicWriteFile(path string, content []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("create parent directory: %w", err)
	}

	tmp, err := os.CreateTemp(dir, ".supd-tmp-*")
	if err != nil {
		return fmt.Errorf("create temporary file: %w", err)
	}
	tmpPath := tmp.Name()
	closed := false
	defer func() {
		if !closed {
			_ = tmp.Close()
		}
		_ = os.Remove(tmpPath)
	}()

	if err := tmp.Chmod(perm); err != nil {
		return fmt.Errorf("set temporary file permissions: %w", err)
	}
	if _, err := tmp.Write(content); err != nil {
		return fmt.Errorf("write temporary file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		return fmt.Errorf("sync temporary file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		closed = true
		return fmt.Errorf("close temporary file: %w", err)
	}
	closed = true
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("replace target file: %w", err)
	}

	if d, err := os.Open(dir); err == nil {
		if serr := d.Sync(); serr != nil {
			slog.Warn("directory fsync failed (ignored on some filesystems)", "dir", dir, "error", serr)
		}
		if cerr := d.Close(); cerr != nil {
			slog.Warn("directory close failed after atomic write", "dir", dir, "error", cerr)
		}
	}
	return nil
}
