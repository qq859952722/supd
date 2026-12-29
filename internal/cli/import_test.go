package cli

import (
	"archive/tar"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
)

func writeCLIImportTarGz(t *testing.T, files map[string]string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "bundle.tar.gz")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	gw := gzip.NewWriter(f)
	tw := tar.NewWriter(gw)
	for name, body := range files {
		hdr := &tar.Header{Name: name, Mode: 0o644, Size: int64(len(body))}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestDetectArchiveIsExtension_MetaYml_A0601 验证 A-06-01 CLI 兄弟入口：
// 仅含 meta.yml 的扩展归档能被 supd import 自动嗅探识别为扩展包；同时含 service.yaml 时仍判为服务包。
func TestDetectArchiveIsExtension_MetaYml_A0601(t *testing.T) {
	extArchive := writeCLIImportTarGz(t, map[string]string{
		"demo/meta.yml": "name: demo\nversion: 1.0.0\nentry: run.sh\n",
		"demo/run.sh":   "#!/bin/sh\n",
	})
	if !detectArchiveIsExtension(extArchive) {
		t.Fatalf("detectArchiveIsExtension(%q) = false, want true for meta.yml extension archive", extArchive)
	}

	svcArchive := writeCLIImportTarGz(t, map[string]string{
		"service.yaml":                "name: web\n",
		"extensions/hook/meta.yml":    "name: hook\n",
	})
	if detectArchiveIsExtension(svcArchive) {
		t.Fatalf("detectArchiveIsExtension(%q) = true, want false when service.yaml is present", svcArchive)
	}
}
