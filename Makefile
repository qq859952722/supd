# supd Makefile
# REQ-C-015: 版本注入、前端构建嵌入

BINARY     := supd
VERSION    ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
BUILD_TIME := $(shell date -u +%Y%m%d)
LDFLAGS    := -ldflags "-X main.version=$(VERSION) -X main.buildTime=$(BUILD_TIME)"

.PHONY: all build dev test test-race vet lint clean web cover cover-web verify-embed

## 生产构建：先编译前端，再 go build 嵌入
all: web build verify-embed

## 仅编译 Go（跳过前端，用于开发/CI）
build:
	@test -d web/dist || (echo "错误: web/dist 不存在，请先执行 'make web' 或 'make all' 构建前端" >&2; exit 1)
	go build -tags '!dev' $(LDFLAGS) -o $(BINARY) ./cmd/supd/

## 校验二进制内嵌前端与 web/dist 一致（防止先 go build 后 pnpm build 的产物陈旧回归）
verify-embed:
	@test -x ./$(BINARY) || (echo "错误: $(BINARY) 不存在，请先 make build" >&2; exit 1)
	@embedded=$$(strings -a ./$(BINARY) | grep -oE 'index-[A-Za-z0-9_-]+\.js' | sort -u); \
	 dist=$$(grep -oE 'index-[A-Za-z0-9_-]+\.js' web/dist/index.html | sort -u); \
	 if [ "$$embedded" != "$$dist" ]; then \
	   echo "错误: 二进制内嵌前端陈旧 — embedded=$$embedded dist=$$dist（请重新 make all）" >&2; exit 1; \
	 fi; \
	 echo "内嵌前端一致: $$dist"

## 开发模式：不嵌入前端（使用 dev tag）
dev:
	go run -tags dev ./cmd/supd/ run

## 测试
test:
	go test ./...

## 竞态测试
test-race:
	go test -race -count=1 ./...

## 静态检查
vet:
	go vet ./...

## Lint（go vet + 可选 staticcheck）
lint:
	go vet ./...
	@if command -v staticcheck >/dev/null 2>&1; then staticcheck ./...; else echo "staticcheck 未安装，已跳过"; fi

## 前端构建
web:
	cd web && pnpm install --frozen-lockfile && pnpm build

## 清理
clean:
	rm -f $(BINARY)
	rm -rf web/dist

## 覆盖率：生成 cover.out 与 HTML 报告（观测用，不设备阈值）
cover:
	go test ./... -coverprofile=cover.out
	@echo "--- 总覆盖率 ---"
	go tool cover -func=cover.out | tail -1
	go tool cover -html=cover.out -o cover.html
	@echo "HTML 报告已生成: cover.html"

## 前端覆盖率（需要 pnpm install 完成）
cover-web:
	cd web && pnpm test -- --coverage

