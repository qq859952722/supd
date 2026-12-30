package config

// 严格运行时候选分类器（仅服务于 runtimes/ 自动发现与运行时上传）。
//
// 与 config.yaml.runtimes 显式配置的宽松校验（runtime_validate.go）不同，
// 本分类器只做"该文件能否作为运行时直接启动"的静态格式判定，用于从
// runtimes/ 目录中挑选正式候选，并把 WASM / shared object / 普通数据文件
// / 不可执行文件等在发现阶段就排除，避免误注册与误报 WARN。

import (
	"bytes"
	"debug/elf"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// MaxShebangLineLen shebang 首行最大长度（应用层契约，测试固定）。
// REQ 决策（见于变更方案）：首行（含 "#!"）最长 255 字节，
// 超过则以不可识别的数据文件拒绝。
const MaxShebangLineLen = 255

// maxRuntimeHeaderRead 读取文件头的最大字节数。
// 仅需判断 magic 与首个 shebang 行，不必读取整个文件。
const maxRuntimeHeaderRead = 4096

// wasmMagic WebAssembly 二进制文件 magic（\0asm）。
var wasmMagic = []byte{0x00, 0x61, 0x73, 0x6d}

// looksLikeSharedObjectName 判断文件名是否符合共享库命名习惯（*.so / *.so.*）。
// 仅应用于 ELF 分支，避免误伤名为 *.so 的合法 shebang 脚本（A-12-1 / A-12-02）。
func looksLikeSharedObjectName(name string) bool {
	base := filepath.Base(name)
	return strings.HasSuffix(base, ".so") || strings.Contains(base, ".so.")
}

// ClassifyRuntimeFile 判定 path 是否为可直接启动的运行时候选。
//
// 规则（按顺序）：
//  1. os.Stat 跟随 symlink，目标必须是普通文件
//     （目录/目录 symlink/悬空 symlink/FIFO/socket/device 一律拒绝）；
//  2. 必须具有执行位；
//  3. Linux ELF 可执行文件（ET_EXEC 或带 PT_INTERP/DF_1_PIE 等特征的 PIE）
//     或第一字节开始且首行 ≤ MaxShebangLineLen 的合法 shebang 脚本。
//
// 明确不做：不校验 ELF CPU 架构（架构不匹配在执行时由内核报错；
// 特殊架构需求走 config.yaml 显式配置逃生通道）；不执行目标文件探测。
func ClassifyRuntimeFile(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("stat runtime file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("runtime file %q is not a regular file", path)
	}
	if info.Mode().Perm()&0111 == 0 {
		return fmt.Errorf("runtime file %q is not executable", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open runtime file: %w", err)
	}
	defer f.Close()

	// 先读头部判定 magic（shebang/WASM 判定仅需头部）。
	header := make([]byte, maxRuntimeHeaderRead)
	n, _ := io.ReadFull(f, header)
	head := header[:n]

	if bytes.HasPrefix(head, []byte("\x7fELF")) {
		// A-12-1 / A-12-02：仅对 ELF 文件应用共享库命名排除（避免误伤名为 *.so 的合法 shebang 脚本，
		// 同时拦截带 PT_INTERP 与 +x 位的 libc.so.6）。
		if looksLikeSharedObjectName(path) {
			return fmt.Errorf("runtime file %q looks like a shared library", filepath.Base(path))
		}
		// ELF 判定需完整文件作 ReaderAt。
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return fmt.Errorf("seek runtime file: %w", err)
		}
		return classifyELFReader(f)
	}
	if isShebang(head) {
		return nil
	}
	if bytes.HasPrefix(head, wasmMagic) {
		return errors.New("wasm is not a directly startable runtime (provide a host launcher or place in subdirectory)")
	}
	return errors.New("not an executable file or script")
}

// ClassifyRuntimeUpload 判定指定文件名的上传内容是否为可直接启动的运行时内容（A-12-02）。
// 在 ELF 分支对称执行共享库命名排除（*.so / *.so.*），shebang 脚本分支不做 .so 命名拦截。
func ClassifyRuntimeUpload(name string, data []byte) error {
	return classifyRuntimeContent(name, data)
}

// ClassifyRuntimeBytes 判定上传内容是否为可直接启动的运行时内容。
// 与 ClassifyRuntimeFile 不同，数据已在内存中，无需检查执行位（调用方
// 负责设置文件权限）。保留无名重载以兼容既有调用。
func ClassifyRuntimeBytes(data []byte) error {
	return classifyRuntimeContent("", data)
}

// classifyRuntimeContent 判定上传字节是否为可直接启动的运行时内容。
func classifyRuntimeContent(name string, data []byte) error {
	if bytes.HasPrefix(data, []byte("\x7fELF")) {
		if name != "" && looksLikeSharedObjectName(name) {
			return fmt.Errorf("runtime file %q looks like a shared library", filepath.Base(name))
		}
		return classifyELFReader(bytes.NewReader(data))
	}
	if isShebang(data) {
		return nil
	}
	if bytes.HasPrefix(data, wasmMagic) {
		return errors.New("wasm is not a directly startable runtime (provide a host launcher or place in subdirectory)")
	}
	return errors.New("not an executable file or script")
}

// classifyELFReader 用 io.ReaderAt 判定 ELF 内容是否为可启动的可执行文件。
func classifyELFReader(r io.ReaderAt) error {
	f, err := elf.NewFile(r)
	if err != nil {
		return fmt.Errorf("invalid ELF: %w", err)
	}
	defer f.Close()

	switch f.Type {
	case elf.ET_EXEC:
		return nil
	case elf.ET_DYN:
		return classifyPIE(f)
	default:
		return fmt.Errorf("ELF type %v is not a startable program", f.Type)
	}
}

// isShebang 判定是否为合法 shebang 脚本。
// 要求 "#!" 出现在第一个字节，且首行长度 ≤ MaxShebangLineLen。
func isShebang(data []byte) bool {
	if len(data) < 2 {
		return false
	}
	if data[0] != '#' || data[1] != '!' {
		return false
	}
	// 找到首行行尾（允许单个结尾 \r，兼容 CRLF）。
	lineEnd := bytes.IndexByte(data, '\n')
	var line []byte
	if lineEnd < 0 {
		line = data
	} else {
		line = data[:lineEnd]
	}
	if len(line) > MaxShebangLineLen {
		return false
	}
	// 去掉行尾单个 \r。
	line = bytes.TrimSuffix(line, []byte{'\r'})
	// "#!" 之后必须有非空解释器；解释器不含 NUL（bytes.IndexByte 已排除换行，补查 NUL）。
	interp := bytes.TrimSpace(line[2:])
	if len(interp) == 0 {
		return false
	}
	if bytes.IndexByte(interp, 0x00) >= 0 {
		return false
	}
	return true
}

// classifyPIE 判定 ET_DYN 是否为 PIE 可执行文件而非 shared object。
//
// PIE 与 shared object 在 ELF 类型上都是 ET_DYN。可靠区分依据：
//  1. PT_INTERP 程序头：动态链接 PIE 的确定性信号（动态可执行几乎必有）；
//  2. 无 PT_INTERP 但存在 PT_DYNAMIC：有动态段却不引用解释器，几乎必为共享库；
//  3. 无动态段：静态 PIE，需有可执行 LOAD 段且非零入口。
//
// 注意：不依赖 DT_FLAGS_1&DF_1_PIE 作为接受信号——部分 glibc/musl 共享库
// 也会设置该标记，用它判断会把 libc.so.6 误判为可执行程序。
func classifyPIE(f *elf.File) error {
	// 信号 1：PT_INTERP（动态链接 PIE 的程序解释器段）。
	if hasProg(f, elf.PT_INTERP) {
		return nil
	}

	// 信号 2：无解释器但有动态段 → 共享库。
	if hasProg(f, elf.PT_DYNAMIC) {
		return errors.New("ELF has dynamic segment but no interpreter; treating as shared library")
	}

	// 信号 3：静态 PIE（无动态段）。
	return classifyStaticExecutable(f)
}

// hasProg 判断 f 是否存在指定类型的程序头。
func hasProg(f *elf.File, typ elf.ProgType) bool {
	for _, p := range f.Progs {
		if p.Type == typ {
			return true
		}
	}
	return false
}

// classifyStaticExecutable 判定无可执行 LOAD + 非零入口的 ELF 是否更像是可执行程序。
func classifyStaticExecutable(f *elf.File) error {
	entry := f.Entry
	if entry == 0 {
		return errors.New("dyn object has no entry and no PIE marker, treating as shared library")
	}
	for _, p := range f.Progs {
		if p.Type == elf.PT_LOAD && p.Flags&elf.PF_X != 0 {
			// 入口落在该可执行 LOAD 段范围（含溢出防护）。
			start := p.Vaddr
			// 文件加载范围：Vaddr..Vaddr+Memsz。
			end64 := uint64(start) + p.Memsz
			if p.Memsz != 0 && end64 >= uint64(start) && entry >= uint64(start) && entry < end64 {
				return nil
			}
		}
	}
	return errors.New("dyn object without startable executable segment, treating as shared library")
}
