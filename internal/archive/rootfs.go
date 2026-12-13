package archive

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// ExtractRootFSArchive 流式解压虚拟系统 rootfs 归档（支持 .tar/.tar.gz/.tgz/.tar.xz/.txz/.tar.zst/.tzst），
// 保留文件权限与软链接，并拦截路径穿越。
func ExtractRootFSArchive(archivePath, destDir string) error {
	lower := strings.ToLower(archivePath)
	// .tar.xz / .tar.zst 优先使用系统 tar 命令
	if strings.HasSuffix(lower, ".tar.xz") || strings.HasSuffix(lower, ".txz") ||
		strings.HasSuffix(lower, ".tar.zst") || strings.HasSuffix(lower, ".tzst") {
		tarBin, err := exec.LookPath("tar")
		if err != nil {
			return fmt.Errorf("解压 %s 需要系统 tar 工具: %w", archivePath, err)
		}
		c := exec.Command(tarBin, "-xf", archivePath, "-C", destDir)
		if out, err := c.CombinedOutput(); err != nil {
			return fmt.Errorf("tar 解压失败: %w (%s)", err, strings.TrimSpace(string(out)))
		}
		return nil
	}

	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()

	var reader io.Reader = f
	if strings.HasSuffix(lower, ".gz") || strings.HasSuffix(lower, ".tgz") {
		gzr, err := gzip.NewReader(f)
		if err != nil {
			return err
		}
		defer gzr.Close()
		reader = gzr
	}

	tr := tar.NewReader(reader)
	absDest, err := filepath.Abs(destDir)
	if err != nil {
		return err
	}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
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

		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, hdr.FileInfo().Mode().Perm()); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
				return err
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, hdr.FileInfo().Mode().Perm())
			if err != nil {
				return err
			}
			if _, err := io.Copy(out, tr); err != nil {
				_ = out.Close()
				return err
			}
			if err := out.Close(); err != nil {
				return err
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
			linkTarget := filepath.Join(absDest, strings.TrimPrefix(filepath.Clean(hdr.Linkname), "/"))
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
func DetectRootFSOS(rootfsDir string) (osID, osPrettyName string) {
	candidates := []string{
		filepath.Join(rootfsDir, "etc", "os-release"),
		filepath.Join(rootfsDir, "usr", "lib", "os-release"),
	}
	var f *os.File
	var err error
	for _, p := range candidates {
		f, err = os.Open(p)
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
