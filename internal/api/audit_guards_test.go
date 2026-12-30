package api

// 审计守卫（audit_plan v4.1 / AGENTS.md §4.3）：
// 本文件是**只降不升**的棘轮（ratchet）。允许清单中的条目只能减少，
// 减少时必须同步修改 allowlist（测试会因清单与实际不符而失败，强制有意识变更）。
// 禁止整体跳过、禁止放宽断言——确需新增豁免须在下方写明原因并关联审计问题 ID。
//
// 覆盖两类历史反复修补模式：
//   - M1 单一事实源缺失：错误归因靠 strings.Contains(err.Error()) 文本匹配，
//     而非 errors.Is 哨兵比较（v0.3.8 C-02-01 🟠：workdir 不存在被误报为
//     "executable not found"，实测向用户显示错误根因）。
//   - C-02 HTTP 错误响应一致性：绕过 respondError helper 的裸 http.Error
//     （会丢失错误码与统一 JSON 结构）。

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// errorTextMatchAllowlist 错误文本匹配的现存豁免（只降不升）。当前应为 0。
var errorTextMatchAllowlist = map[string]struct {
	Max    int
	Reason string
}{}

// bareHTTPErrorAllowlist 裸 http.Error 的现存豁免（只降不升）。当前应为 0。
var bareHTTPErrorAllowlist = map[string]int{}

func isErrorMessageArg(e ast.Expr) bool {
	// 匹配 err.Error() 调用、strings.ToLower(err.Error()) 包装、或标识符 errMsg/errText
	switch v := e.(type) {
	case *ast.CallExpr:
		if sel, ok := v.Fun.(*ast.SelectorExpr); ok {
			if sel.Sel.Name == "Error" {
				if _, ok := sel.X.(*ast.Ident); ok {
					return true
				}
				if _, ok := sel.X.(*ast.StarExpr); ok {
					return true
				}
			}
			// 识别 strings.ToLower(err.Error()) / strings.ToUpper(...) / strings.TrimSpace(...)
			if len(v.Args) > 0 && isErrorMessageArg(v.Args[0]) {
				return true
			}
		}
		return false
	case *ast.Ident:
		name := strings.ToLower(v.Name)
		return strings.HasPrefix(name, "err") && (strings.HasSuffix(name, "msg") || strings.HasSuffix(name, "text") || strings.HasSuffix(name, "str"))
	}
	return false
}

func scanAPISources(t *testing.T) map[string]*ast.File {
	t.Helper()
	files := map[string]*ast.File{}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read package dir: %v", err)
	}
	fset := token.NewFileSet()
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		files[name] = f
	}
	if len(files) == 0 {
		t.Fatalf("no non-test .go sources found in %s", mustAbs(t))
	}
	return files
}

func mustAbs(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		return "?"
	}
	return filepath.ToSlash(wd)
}

// TestAuditGuard_ErrorTextMatchingRatchet 锁定「禁止用文本匹配判定错误类型」的存量上限。
func TestAuditGuard_ErrorTextMatchingRatchet(t *testing.T) {
	actual := map[string]int{}
	for name, f := range scanAPISources(t) {
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			switch sel.Sel.Name {
			case "Contains", "HasPrefix", "HasSuffix", "EqualFold":
			default:
				return true
			}
			pkg, ok := sel.X.(*ast.Ident)
			if !ok || pkg.Name != "strings" {
				return true
			}
			// 注意：strings.Contains(haystack, needle) 中 Args[0] 是被搜索的错误文本，
			// Args[1] 才是子串字面量。历史误写成检查 Args[1] 会导致守卫永远零命中。
			if len(call.Args) < 2 || !isErrorMessageArg(call.Args[0]) {
				return true
			}
			actual[name]++
			return true
		})
	}

	for name, count := range actual {
		allow, ok := errorTextMatchAllowlist[name]
		if !ok {
			t.Errorf("%s: 新增错误文本匹配 %d 处，禁止（应使用 errors.Is + 哨兵错误）；"+
				"确需豁免须在 errorTextMatchAllowlist 登记原因与审计 ID", name, count)
			continue
		}
		if count > allow.Max {
			t.Errorf("%s: 错误文本匹配 %d 处 > 允许上限 %d（%s）", name, count, allow.Max, allow.Reason)
		}
		// 收紧后必须同步删除/下调清单，防止「修好了但清单还在」导致后续再退化无人察觉
		if count < allow.Max {
			t.Errorf("%s: 错误文本匹配已降至 %d 处（上限 %d），请下调或删除 errorTextMatchAllowlist 条目（%s）",
				name, count, allow.Max, allow.Reason)
		}
	}
	for name, allow := range errorTextMatchAllowlist {
		if count, ok := actual[name]; !ok || count == 0 {
			t.Errorf("errorTextMatchAllowlist 中 %s 已无出现（上限 %d，%s）——请删除该条目",
				name, allow.Max, allow.Reason)
		}
	}
}

// TestAuditGuard_NoBareHTTPError 禁止绕过 respondError 的裸 http.Error。
func TestAuditGuard_NoBareHTTPError(t *testing.T) {
	actual := map[string]int{}
	for name, f := range scanAPISources(t) {
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Error" {
				return true
			}
			if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "http" {
				actual[name]++
			}
			return true
		})
	}
	for name, count := range actual {
		if allow, ok := bareHTTPErrorAllowlist[name]; !ok || count > allow {
			t.Errorf("%s: 裸 http.Error %d 处（允许 %d）——应使用 respondError 保持错误码与 JSON 结构统一",
				name, count, bareHTTPErrorAllowlist[name])
		}
	}
	for name, allow := range bareHTTPErrorAllowlist {
		if count := actual[name]; count < allow {
			t.Errorf("bareHTTPErrorAllowlist 中 %s 已降至 %d 处（上限 %d）——请下调或删除该条目", name, count, allow)
		}
	}
}

func containsRequestBodyExpr(e ast.Expr) bool {
	switch v := e.(type) {
	case *ast.SelectorExpr:
		if v.Sel.Name == "Body" {
			return true
		}
		return containsRequestBodyExpr(v.X)
	case *ast.CallExpr:
		for _, arg := range v.Args {
			if containsRequestBodyExpr(arg) {
				return true
			}
		}
	case *ast.ParenExpr:
		return containsRequestBodyExpr(v.X)
	}
	return false
}

// TestAuditGuard_NoRawRequestBodyJSONDecode 锁定 D-06-01 单一事实源：
// 除 errors.go 外，internal/api/ 中禁止任何非测试文件直接调用 json.NewDecoder(*.Body)（0 豁免），
// 防止新增端点漏加 MaxBytesReader 限流或漏做 413 FILE_TOO_LARGE 映射。
func TestAuditGuard_NoRawRequestBodyJSONDecode(t *testing.T) {
	for name, f := range scanAPISources(t) {
		if name == "errors.go" {
			continue
		}
		count := 0
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "NewDecoder" {
				return true
			}
			pkg, ok := sel.X.(*ast.Ident)
			if !ok || pkg.Name != "json" {
				return true
			}
			if len(call.Args) > 0 && containsRequestBodyExpr(call.Args[0]) {
				count++
			}
			return true
		})
		if count > 0 {
			t.Errorf("%s: 发现 %d 处裸 json.NewDecoder(*.Body) 调用（允许 0）——请统一改用 errors.go 的 decodeJSONBodyLimit / decodeJSONBodyWithRawLimit", name, count)
		}
	}
}
