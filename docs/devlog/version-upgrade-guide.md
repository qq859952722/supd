# supd 版本升级指南

> 本文档记录 supd 的版本管理架构与升级流程。后续发版时只需按本指南执行，无需重新分析代码。

---

## 一、版本管理架构

supd 的版本号通过 **ldflags 编译时注入**，源码中不硬编码版本号。

### 注入链路

```
git tag v0.0.3
    │
    ├── CI（release.yml）从 tag 名提取版本 → -ldflags "-X main.version=v0.0.3"
    │       └── 同时注入 Dockerfile ARG VERSION=v0.0.3
    │
    ├── Makefile 通过 git describe 自动推导 → -ldflags "-X main.version=$(VERSION)"
    │
    └── 源码默认值 version = "dev"（未被 ldflags 覆盖时显示）
```

### 关键文件（无需修改）

| 文件 | 作用 | 默认值 | 是否需改 |
|------|------|--------|----------|
| `cmd/supd/main.go:14` | 版本变量定义 | `version = "dev"` | ❌ 永远不改 |
| `internal/cli/version.go:14` | CLI 包版本变量 | `Version = "dev"` | ❌ 永远不改 |
| `internal/cli/version.go:34` | `SetVersionInfo(v, bt)` | 由 main 调用注入 | ❌ 永远不改 |
| `Dockerfile:17` | Docker 构建 ARG | `ARG VERSION=dev` | ❌ 永远不改 |
| `Makefile:5` | 本地构建版本推导 | `git describe --tags` | ❌ 永远不改 |
| `.github/workflows/release.yml` | CI 版本提取 | 从 `${GITHUB_REF_NAME}` 提取 | ❌ 永远不改 |

### 唯一需手动修改的文件

| 文件 | 行 | 内容 | 说明 |
|------|----|------|------|
| `README.md` | ~246 | `docker pull ghcr.io/.../supd:vX.Y.Z` | Docker 镜像拉取示例 |
| `README.md` | ~305 | `| 当前版本 | \`vX.Y.Z\` |` | 项目状态表 |

> **测试文件 `internal/api/adapters_test.go` 中的 `"0.0.2-test"` 是测试夹具字符串（验证版本透传），不是版本引用，不需要修改。**

---

## 二、升级流程（每次发版执行）

### Step 1: 更新 README.md

```bash
# 将旧版本号替换为新版本号（仅 2 处）
# 例如 v0.0.2 → v0.0.3
sed -i 's/supd:v0\.0\.2/supd:v0.0.3/' README.md
sed -i 's/当前版本 | `v0\.0\.2`/当前版本 | `v0.0.3`/' README.md
```

或手动编辑 `README.md`：
1. `docker pull ghcr.io/qq859952722/supd:v0.0.3`（Docker 镜像示例）
2. `| 当前版本 | \`v0.0.3\` |`（项目状态表）

### Step 2: 验证构建

```bash
go build ./...
go vet ./...
go test ./... -count=1

# 验证版本注入（本地）
go build -ldflags "-X main.version=0.0.3" -o /tmp/supd-test ./cmd/supd/
/tmp/supd-test version
# 应输出: supd 0.0.3
rm /tmp/supd-test
```

### Step 3: 提交变更

```bash
git add README.md
git commit -m "release: vX.Y.Z — <简述本次变更>"
```

### Step 4: 创建并推送 tag（触发 CI 构建）

```bash
# 创建 annotated tag
git tag -a vX.Y.Z -m "supd vX.Y.Z"

# 推送到远程（自动触发 release.yml 工作流）
git push origin vX.Y.Z
```

### Step 5: 确认 CI 构建

```bash
# 查看 workflow 运行状态
gh run list --limit 3

# 或监控特定 run
gh run watch
```

CI 会自动完成：
1. 编译双架构 tjs（amd64 + arm64）
2. 构建双平台二进制（linux-amd64 + linux-arm64）
3. 构建双架构 Docker 镜像并推送到 GHCR
4. 创建多架构 manifest（`vX.Y.Z` + `latest`）
5. 生成 GitHub Release（含二进制 + checksums + 自动变更记录）

### Step 6: 更新开发日志

在 `docs/devlog/session-notes.md` 末尾追加版本升级记录。

---

## 三、预发布版本

预发布版本（如 `v0.0.3-beta`、`v1.0.0-rc.1`）流程相同：

```bash
git tag -a v0.0.3-beta -m "supd v0.0.3-beta"
git push origin v0.0.3-beta
```

CI 会自动识别预发布（tag 含 `-`），GitHub Release 标记为 prerelease，**不更新 `latest` Docker tag**。

---

## 四、版本号规范

遵循 [Semantic Versioning](https://semver.org/lang/zh-CN/)：

| 版本类型 | 格式 | 何时使用 | 示例 |
|----------|------|----------|------|
| 正式版 | `vMAJOR.MINOR.PATCH` | 正式发布 | `v0.0.3` |
| 预发布 | `vMAJOR.MINOR.PATCH-LABEL` | 测试/候选 | `v0.0.3-beta`、`v1.0.0-rc.1` |

- **PATCH**（0.0.X）：bug 修复、小改进，向后兼容
- **MINOR**（0.X.0）：新功能，向后兼容
- **MAJOR**（X.0.0）：破坏性变更

> 当前处于 0.x.x 阶段，任何变更都可能不向后兼容，但仍遵循 semver 格式。

---

## 五、常见问题

### Q: 为什么不在源码中写死版本号？
A: ldflags 注入是 Go 社区标准实践。源码默认值为 `"dev"`，CI/Docker/Makefile 通过 ldflags 覆盖。好处是：单一真相源（git tag），无需修改源码。

### Q: 忘记改 README 就推了 tag 怎么办？
A: README 版本号仅影响文档展示，不影响构建产物。可以在下个 commit 补改，或创建新 tag。

### Q: 如何本地验证版本注入？
A: `go build -ldflags "-X main.version=0.0.3" -o /tmp/supd ./cmd/supd/ && /tmp/supd version`

### Q: CI 构建失败怎么办？
A: `gh run view <run-id> --log-failed` 查看失败日志，修复后重新推送 tag（需先删除旧 tag）：
```bash
git tag -d vX.Y.Z                    # 删除本地 tag
git push origin :refs/tags/vX.Y.Z    # 删除远程 tag
# 修复后重新创建并推送
git tag -a vX.Y.Z -m "supd vX.Y.Z"
git push origin vX.Y.Z
```

---

## 六、变更记录

| 日期 | 版本 | 变更 |
|------|------|------|
| 2026-07-22 | v0.0.5 | 修复 Docker 首次启动时 config.yaml 缺失导致退出（run 命令自动检测并调用 init） |
| 2026-07-22 | v0.0.4 | 3 项规格偏差修复（script readiness env 继承 / on_failure SUPD_SERVICE_PID 注入 / cronScheduler.Stop 超时）+ Dropbear SSH 集成 + 服务进程 env.yaml 加载修复 |
| 2026-07-22 | v0.0.3 | tjs 运行时接入默认配置 + Docker 工具集 + auto-create-users 扩展 + user 字段接入进程启动修复 |
| 2026-07-21 | v0.0.2 | 端口迁移 7979、init 示例、script readiness 修复 |
| 2026-07-21 | v0.0.1 | 首次发布 |
| 2026-07-24 | v0.0.20 | transmission-updater run.js 7 项 bug 修复（含 3 项 tjs 运行时发现：readDir DirHandle / isDirectory getter / --version stderr）+ 新增代码审计与运行测试全通过 |
| 2026-07-24 | v0.0.21 | M-04-001/TD-003 supervisor 重构闭环：抽取共享 `internal/core/supervisor.go`（SupervisorCallbacks 依赖注入）+ 审计（圈复杂度最高单函数 43→19）+ 7 场景真实运行测试全通过；修复 3 处 ctx/error 硬伤与 P1（EventRestartAllowed→Abort 静默返回）；无新增 bug |
| 2026-07-26 | v0.0.29 | auto-create-users UID-GID 迁移修复：find -prune 语义显式化、UID/GID 输入校验、BusyBox adduser -G 组名参数、UID/组属主分别迁移及失败传播、扩展超时 300s |
| 2026-07-26 | v0.0.30 | 修复 `autostart: false` 服务初始状态未置为 `down` 导致首页持续显示"过渡中"的 BUG（对齐规格 §2.8.1） |
| 2026-07-26 | v0.0.31 | Docker 镜像增加 shadow 标准用户管理工具，优化 auto-create-users 扩展优先使用 usermod/groupmod，并在启动时向控制台与日志输出 ALLID 和全局 env 示例 |
| 2026-07-26 | v0.0.32 | 修复 GHCR `latest` 发布竞争：仅仓库最高稳定语义版本可更新共享标签，旧标签补推不再覆盖最新镜像 |
| 2026-07-26 | v0.0.33 | 修复 GitHub Latest Release 发布竞争：创建 Release 时禁止自动抢占，仅仓库最高稳定语义版本可显式标记为 Latest |
| 2026-07-26 | v0.0.34 | 服务详情页基本信息与元数据补充（显示名称、版本号与描述，补充 i18n 支持） |
| 2026-07-28 | v0.0.35 | R-01/R-02 资源采集降级路径修复（NSpid 精确映射 + 完整 CPU/内存指标）；R-03/R-05 transmission-updater 改用 curl 流式落盘 + 按需依赖校验 + 严格架构识别；R-08 buildStopConfigs nil 防御 |
| 2026-07-28 | v0.0.36 | 服务打包支持多 profile 规则文件（`package.<name>.yaml`，命名规范区分迁移/共享等场景）；前端导出对话框支持默认导出与按规则文件导出；Skill 优化：新增 `bin/`+`data/` 目录规范、`tjs.open` 流式下载代码段、二进制更新扩展示例（check-update/update/force-update） |
| 2026-07-28 | v0.0.37 | 审计修复 `10-binary-updater-ext` 与 `transmission-updater` 运行时缺陷：`tjs.args[2]`→`tjs.env.SUPD_ACTION`、`Buffer.concat`→`TextDecoder` 累加、`proc.wait()` 返回值改用 `exit_status` 字段、`getArch()` 改为 async 并支持 aarch64；28 项运行状态测试全通过（D/A/B/C/E 五组） |
| 2026-07-28 | v0.0.38 | 扩展运行时参数重构：删除 Action.Args，统一 SUPD_ACTION；新增临时 env 参数编辑与保存语义；修复 CLI 请求字段、服务级 env_path 和未知 action 静默回退；Skill 强制服务 README 规范 |
| 2026-07-29 | v0.0.39 | supd 启动信息摘要（Startup Banner）：两段式打印（Bootstrap 后静态摘要 + HTTP 绑定后实际监听地址+可访问 URL 枚举）；改造 `api.Server.Start` 为 `net.Listen`+`Serve`+`addrReady` 回调；双通道输出（stdout+slog）；IPv4/IPv6 双栈地址枚举；post_ready 扩展改为异步执行避免阻塞启动摘要 |
| 2026-07-30 | v0.0.40 | 审计整改 A～H 批次全量落地：修复 serialize 队列满的 failed 记录因 `StartedAt` 零值被 `TaskHistory.lazyCleanupLocked` 误删（F2-001，dispatcher 统一补全 result 元数据）；diagnostic 字段白名单脱敏；HTTP Server Start/Stop 数据竞态修复；Bootstrap.Cleanup 资源回收；skill 更新（02_extension_spec 并发策略详解、SKILL.md serialize 队列上限 16） |
| 2026-07-30 | v0.0.41 | `clear-failed` 状态重置由 `pending` 改为 `down`（规格 §2.8.1 允许 down/pending，选择 down 避免无上游依赖服务永久卡在 pending"等待中"假象）；`handleClearFailedService` 用 `errors.As` 识别 `*ServiceError`，非 failed 状态返回 `400 INVALID_REQUEST`（原误返 500）；skill 同步更新（01_service_spec §4.1 状态机 clear-failed 说明、04_online_dev_guide §3.2 补全 clear-failed/force-stop/signal API） |
| 2026-08-03 | v0.0.42 | 修复多服务同名扩展查找竞态：`GetExtension(name)` 遍历 `Discovery.Services`（Go map 随机序）多服务同名扩展时返回项不确定，导致 `handleRunServiceExtension`/`handleGetServiceExtension` 偶发 404，且 `UpdateExtension`/`DeleteExtension`/`SaveExtensionEnv`/`RunExtension`/`GetExtensionStatus` 可能静默误操作到错误服务的扩展（写错 meta.yaml / 删错目录 / 写错 env）。接口新增 `GetExtensionForService(service, name)` 按服务作用域精确查找；5 个 provider 方法 + 2 个 handler 改用；service="" 退化为 GetExtension 语义（导入预览兼容）；7 个新测试含 80 请求 handler 压测 + 数据不串扰回归；go test/race/pnpm build 全通过 |
| 2026-08-31 | v0.0.47 | 修复扩展工作目录与相对 entry 解析根被 v0.0.44 错误改为 baseDir/服务根的问题；同步运行时、导入导出校验、规格、Skill、示例与测试；完成全链路审计，Go build/vet/test、race、版本注入和示例校验全部通过 |
| 2026-08-31 | v0.0.48 | 优化 Alpine/Debian 镜像层结构：使用 `COPY --link --chmod` 分离 supd/tjs 二进制层，更新 supd 时复用基础系统与运行时层；兼容现有 GitHub Actions Buildx workflow，未执行本地构建 |
| 2026-08-31 | v0.0.49 | 增强正式发布和手动构建 workflow 的 tjs 编译缓存 key，绑定缓存 schema、基础镜像/libc、架构和 `TJS_VERSION`，避免构建环境变化时误复用旧产物；未执行本地构建 |
| 2026-08-31 | v0.0.50 | 新增固定 `tjs-cache` prerelease 资产缓存：按 Alpine/Debian、amd64/arm64、`TJS_VERSION` 和 schema 复用 tjs，未命中时编译并上传；清理任务按 `TJS_VERSION` 保留最近 5 个版本；未执行本地构建 |
| 2026-08-31 | v0.0.51 | 完善固定 `tjs-cache` Release 复用链路：Actions Cache 未命中时下载 Release asset，缓存命中但 Release 缺少资产时补上传；自动发布与手动构建共用并发保护和五版本清理；未执行本地构建 |
| 2026-08-31 | v0.0.52 | 修复 `build-push.yml` 的 `build-alpine` 和 `build-debian` 重复声明 job-level `if` 导致 GitHub Actions 调度前解析失败、workflow 列表显示异常的问题；未执行本地构建 |
| 2026-08-31 | v0.0.53 | 修复 tjs 固定 Release 资产未按目标名称上传，导致缓存始终无法命中的问题；改为上传实际命名资产并增加上传后校验，同时清理旧的无平台信息 `tjs` 资产；未执行本地构建 |
| 2026-08-31 | v0.0.54 | 无代码变更的验证性发布，用于确认 tjs Release 缓存复用链路生效（tag 触发后应命中 `tjs-cache` 资产并跳过编译）；未执行本地构建 |
| 2026-09-10 | v0.1.0 | 操作中心 + 通知中心（MINOR）：SQLite 持久化（`modernc.org/sqlite` 纯 Go，`<baseDir>/data/supd.db`）、`::notify::` stdout 通知协议、两阶段 OperationRunner（全局顺序→服务有界并行 4）、操作注册/触发/执行历史 API、通知 Topic/已读/删除/changes 长轮询 API、并发 tracker 服务维度隔离、stdout 排水安全读取、8 Tab + 操作中心/通知中心页面 + 铃铛红点；DB 迁移 v2（默认 Topic 唯一索引）；示例扩展 11/12 |
| 2026-09-10 | v0.1.1 | 操作中心/通知中心全面审计缺陷修复（PATCH）：幂等 get/put 合并临界区（TOCTOU）、并发幂等唯一 execution、MarkReadToLast 原子推进游标、retention 排序改正（保留最新 200 条）+ 软删 Topic 物理清理、执行中强杀重启 `interrupted_at` 落库、responders 空值 `[]`、操作历史失败状态正确展示、铃铛红点即时消除/无滞留、danger 确认参数防丢、前端 URL query 双向联动、长轮询超限 503 保护、服务阶段 `SUPD_SERVICE/SUPD_SERVICE_DIR` 注入、Topic 按 closed_at 保留；Skill 示例 11/12 与 validate_dev.py 校验修复 |
| 2026-09-10 | v0.1.2 | 修复启动阶段生命周期扩展运行时未提前注册缺陷（PATCH）：修复 `run.go` 在 `bootstrap.Run` 之前未向执行调度器注入 `cfg.Runtimes` 与 `preDiscovery.Runtimes` 的时序倒置 Bug，解决服务与系统启动前（`pre_start` 阶段）执行的生命周期扩展无法识别 `tjs` 等配置/扫描运行时的缺陷；补充自定义运行时生命周期钩子集成回归测试；构建产物嵌入最新前端 |
| 2026-09-10 | v0.1.3 | 补充服务级扩展 SUPD_SERVICE_DIR 注入（PATCH）：修复 Dispatcher 在调度服务生命周期事件扩展时未计算并注入 `SUPD_SERVICE_DIR` 环境变量的缺陷，对齐规格 §2.2.5；补充生命周期环境变量集成回归测试；构建产物嵌入最新前端 |
| 2026-09-14 | v0.1.4 | 运行时与环境日志优化（PATCH）：内置 runtime 收敛为 bash/sh（移除 python3/node，消除 190 容器误报 WARN）；`runtimes/` 自动发现严格化（仅顶层普通文件/文件 symlink + 执行位 + ELF 可执行/合法 shebang，排除 WASM/.so/普通文本/点前缀临时文件）；上传改为临时文件+fsync+rename 原子写入且分类错误映射 400；`env.yaml` 缺失静默、存在但加载失败才 WARN；watcher 白名单补 `runtimes`；不可用 runtime WARN 进程内去重；前端去 builtin 兜底；规格/Skill 同步 |
| 2026-12-13 | v0.2.0 | 虚拟系统与虚拟路径隔离（MINOR）：新增正交双层 Mount Namespace 隔离（`systems/` 独立持久化 Linux 根文件系统 + `service.yaml` `mounts`/`readonly_host_system`），`CLONE_NEWNS` + `pivot_root` + `re-exec` 无外部依赖执行；`command`/`readiness.check` 支持字符串与数组双格式；自动 `/opt/<svc>` 挂载与默认 `workdir`；服务私有扩展默认 `inherit_service_env: true` 且 `SUPD_SERVICE_DIR=/opt/<svc>`；新增 `/api/systems` 6 端点（含流式导入 `POST /api/systems/import` 与 `os-release` 探测）、`supd sys` CLI、顶层「虚拟系统」页面、独立「虚拟系统/虚拟路径」表单区块与可视化路径映射编辑器；Release 工作流新增预置清华源 Debian 12 Slim RootFS 双架构压缩包；规格 v1.6 与 Skill 同步 |
| 2026-12-14 | v0.2.1 | 双引擎全量审计三轮深度整改（PATCH）：修复运行期轮换 Token 后 `POST /api/auth/verify` 仍校验旧 Token 锁死登录（`D-02-001`）、`ActionTracker.applyDebounce` 热重载切换策略 TOCTOU nil panic（`B-05-001`）、PID 1 `ZombieReaper` 抢收扩展子进程（新增全局受管 PID 注册表 `A-13-001`）、`Server.UpdateConfig` 统一刷新全部 provider（`D-EX-001`/`J-01-001`）、`Dispatcher.globalEnvFiles` 与 `CoreServiceOperator` 并发竞态（`B-06-001`/`B-06-002`）、`OperationRunner`/`runReadinessCheck` 取消传播（`A-09-001`/`A-EX-001`）、`StateMachine.ResetTo` 串行化与幂等 `Close`（`B-EX-001`）；修复热重载分类漏检字段与动态认证误报、`/api/reload` `error_details: []`、YAML 自定义 Tag 拒绝、NUL 字节前置拦截、前端路由懒加载消除 629KB 告警、清理废弃 `actions[].args` 与死代码 `rewindableReader`；全量 16 包 `-race`、隔离测试 3/3、前端 60/60、Skill 12 示例与实机动态 E2E 全绿 |
| 2026-12-16 | v0.2.2 | 18 类 100 项全面审计全量整改（PATCH）：修复共享 `DiscoveryResult.Systems` 跨锁 Data Race（`B-06-001`）、`StartProcess`/`StartIsolatedProcess` 改用显式 `os.Pipe()` 消除 `cmd.Wait()` 并发关闭管道致短脚本输出丢失（`L-03-001`/`M-02-1`）、`supd import`/`status`/`runtimes`/`getAPIClient`/`token` CLI 全链路修复（`R-04-1`/`P-02-01`～`04`）、`CronScheduler`/`CronTrigger` 多服务作用域隔离与无锁读修复（`A-05-001`/`B-04-001`）、`bootstrap` 就绪器失败杀进程组（`C-04-01`）、`PUT /api/services/{name}` 补全校验与 `?service=` 扩展精准路由（`D-07-01`/`F-EX-01`/`N-03-01`）、`/proc` 采集去阻塞与防膨胀（`G-06-01`/`02`）、挂载软链与 rootfs 探测安全加固（`H-06-01`/`R-02-1`）、清理 `init_examples.go` 死代码实现 `staticcheck` 0 警告、前端暗色主题变体与 WCAG 对比度/浮窗/过时重启提示修复、CI/Release 与 Skill 文档同步；全量 15 包 `-race`、`go vet`/`staticcheck` 0 警告、前端 60/60、Skill 12 示例与实机动态 E2E 全绿 |
| 2026-12-16 | v0.3.0 | 容器孤儿进程治理、多进程资源统计重构与零唤醒目录防爆盘（MINOR）：新增 `internal/guard` 引擎（容器多信号自动识别、`docker exec` `PPID=0` 豁免、事件驱动+60s/10s 自适应巡检、Mount NS Inode + `SUPD_ORIGIN` 血缘溯源、3s 双次确认、默认 `reap_residual` 自动清理与 `cleanup_on_service_stop` 连带清扫、资源熔断与 `SIGSTOP` 防 fork 逃逸查杀、关机收尾清扫）；单遍 `/proc` 快照引擎重构多进程整树 CPU 与 `smaps_rollup` PSS 物理分摊内存统计及 Cgroup 内存限额视图；零空转唤醒目录空间防爆盘（`Statfs` + `/proc/io` 写增量触发 + 同设备 `Blocks*512` 有界扫描 + `Deleted-but-Open` 句柄泄露检测 + 可选超限停服）；修复 `os.Pipe()` 孤儿继承致扩展死锁与 `ServiceLogger` 泄漏、补齐 `readiness_script`/`rootfs` `managedPID` 注册、虚拟系统 `/tmp` `tmpfs_size_mb` 默认 512MB 防 OOM、`RLIMIT_NOFILE` 提升与 `docker-compose.yml` `shm_size: 512m`；新增 6 个 API 端点、顶层 `/orphans`「进程治理」页面、多页联动与 `supd orphans` CLI；规格与 Skill 同步 |
| 2026-12-16 | v0.3.1 | 需求规格说明书升级 v1.7 与服务表单补齐（PATCH）：将 `docs/需求规格说明_v1.6.md` 去补丁化整合升级为 `v1.7` 并同步全仓库文档引用；补齐服务配置表单（`ServiceForm.tsx`）与 API（`GET/POST/PUT /api/services`）对 `max_dir_size_mb`、`on_disk_exceeded`、`orphan_policy` 的可视化控件与全链路透传；逐项修正规格 10 处审查偏差，全量构建与测试验证通过 |
| 2026-12-20 | v0.3.2 | 125 项全面审计 P0/P1/P2 全量修复与 Go 1.26.12 升级（PATCH）：全量落地审计整改（`atomic_write.go` 原子写与 `0600` 权限、`ExtensionProvider`/`SettingsProvider`/热重载并发竞态消除、404/405 收敛 26 码红线、服务级扩展 `?service=` 作用域隔离、`RestartConfig *int` 与外部信号重启/崩溃 `post_start` 钩子、护卫引擎锁解耦与只读快照、扩展 10MB 日志硬截断与 `retry_attempt`、CLI `202/204/503` 与 `logs` 游标解码、前端 `yaml@2.9.0` 无损读写/Web UI Token 轮换/Orphans 治理加固与语义变量）；Go 工具链升级至 `1.26.12`（`govulncheck` 0 漏洞），LXC RootFS 构建补 `SHA256SUMS` 校验；全量 16 包 `-race`、前端 61 测、12 Skill 示例与 9 项实机 E2E 全绿 |
| 2026-12-21 | v0.3.3 | 132 项全面审计三阶段全量修复、大文件拆分重构与 CI 门禁加固（PATCH）：修复全部 6 项 🔴 运行态阻断缺陷（`ReapOrphans` 双实例误杀与 `supd.pid` `flock` 单实例锁、扩展超时+取消永久阻塞、服务停机 `logger.Wait()` 无超时持锁挂死、`max_upload_size_mb` 全端点动态生效、`ParseMultipartForm` `/tmp` 永久泄漏与启动清理、运行中扩展删除返回 409）；修复 `EX-2` 共享 `StateMachines`/`RestartEngines` 单锁统一、`H-06-1/2` 挂载软链禁区二次校验与 `/proc/self/mountinfo` 递归只读 remount、`A-13-2/3` 隔离非 root 拒绝与 ZombieReaper 抢收屏障、`A-02-1/2/3` 重启锚点/正退避/溢出保护、`G-05-1/3` 多环剔除与依赖终态检查、`A-03-2/3/4/5`/`A-04-1`/`A-05-1/3`/`A-10-1/3`/`C-05-1` 扩展协议/并发/CLI 触发源/真实 `dry_run`/严格 5 段 cron/中断 Topic 关闭与日志淘汰、`A-08-1/3/4`/`A-12-1/2`/`INV-6-1/2`/`H-01-1` watcher 与多文档 YAML 拒绝、`G-01-2` `supd.log` 轮转与动态 `log_level`、`D-02-3`/`D-03-2`/`D-04-1/2`/`D-07-1/4`/`F-07-1/2/3/4`/`N-04-1`/`X-08`/`A-14-2/3`/`G-06-1` API/CLI/护卫全量加固；拆分重构 `orphan_guard.go`（3 文件）、`cli/run.go`（2 文件）、`config/validate.go`（6 域校验函数），新增 `guard` 单测与 `.github/workflows/ci.yml`；同步规格 v1.7、偏差台账、README 与前端优化；全量静态审计 0 警告 0 漏洞、16/16 包 `-race` 全绿、隔离 4/4、前端 61/61、Skill 12 示例与 6 项 🔴 实机动态 E2E 全部 PASS |
| 2026-12-21 | v0.3.4 | v0.3.3 四轮复审缺陷收口（PATCH）：修复 `classifyServiceChange` 对 `Config=nil` 的 SIGSEGV（损坏 `service.yaml` 触发 watcher 热重载即崩溃）、`ignore_commands` 通配符导致的升级启动阻断（改为启动期 Warn + `supd validate` 严格拒绝）、`D-07-2` 改用 `ConcurrencyManager` 覆盖 cron/lifecycle/on_demand 全触发路径、`EX-2` 关机侧共享 `StateMachines` 锁、`A-13-1/X-2` 用 `reapProcessBounded` 真正 `Wait()` 回收僵尸、`K-04-1` `TimeoutOmitted`（手写 YAML 与 API 创建/更新全路径不固化 600，全局默认超时真正生效）、`log_max_*` 运行期 `SetRotation`、`shutdown_grace` 读取最新值、`A-14-3` 已删服务豁免快照、`D-03-2` 日志头部截断+精确游标+`has_more`、`D-05-1` 空切片、`E-03-2` signals/package JSON 契约、`A-03-4` `SUPD_VIRTUAL_SYSTEM` 清空前置、`H-01-1`/`A-12-1` 误伤、`N-04-1` 列表 `config_errors` UI、`A-14-2` 仅信 comm、`A-08-1/A-08-4`、`A-10-3`、`D-03-2` 等；新增 12 个回归单测与 CI `staticcheck`+`-race` 门禁；全量 16/16 包 `-race`（0 竞态）、71 项实机动态 E2E、12/12 Skill 示例全绿 |
| 2026-12-22 | v0.3.5 | v0.3.4 基线 107 项只读审计四轮复审问题全量收口（PATCH）：修复 4 🔴（损坏服务 `start` nil panic 500、`DiscoveryResult.Systems` DATA RACE、目录防爆盘 `on_disk_exceeded:stop` 低唤醒失效、`DELETE`/`MOVE /api/files` 顶层目录被清空）、9 🟠（`enabled:false` 扩展仍执行、`Idempotency-Key` 未绑 `operationID`、`validate` 污染全局扩展硬上限、`pre_shutdown` 扩展关机残留、`supd start --all` 不跳 `autostart:false`、`changes` 等待时长、`diagnostic` 空数组为 `null`、错误响应回显绝对路径、前端依赖高危漏洞）；`WP2-04` 试运行 `timeout_seconds` 全栈、`NewServiceLoggerWithEnabled` 禁用态懒创建（不建目录/0 字节文件/空转协程）、`D-02-1` 尾斜杠路由、`E-10` 弹窗 a11y（`useEscapeKey` 全局层级栈）、`OBS-01` `logging.enabled:false` 兜底路径、端点计数同步 106 与 `TestRouteCount` 精确断言；前端 `react-router`/`zod v4`/`vite`/`dompurify` 升级与 `pnpm audit` 高危归零；全量 16/16 包单测、前端 66/66、`staticcheck` 0 警告、Skill 12 示例全绿 |
| 2026-12-23 | v0.3.6 | v0.3.5 基线 107 项全量审计与六轮验收收口（PATCH）：修复 1 🔴（`ServiceDetail` `key={name}` 根治跨服务配置串写）与 22 🟠（`supd logs` 尾页游标修复、`LogWriter.writeDirect` + `RotatingLogWriter.Close`/静默恢复 `diskBuffer` 排空根治磁盘满丢日志、`StorageGuard` 稀疏文件/硬链接去重与预算校准、`CleanupForSystem` 尊重 `!t.Ignored`、手动停止后 `runSupervisor` 持锁复检防复活与清理僵尸/fd/`managedPID`、挂载 symlink source 逃逸防护、`watcher` 嵌套 symlink 监听、隔离路径 `env` 去重、`/config` 校验对称、`timeout_seconds` 透传、事件落盘 `events.log`、系统导入原子事务、镜像非 root 文档对齐、前端 YAML 无损序列化/`useExtensionRunLog` 节流退避/schema 补全/表单失败防假成功/WCAG 对比度提升等）及全部合理 🟡/🔵；登记 `DEV-027`～`DEV-035`；`build-wolfi-rootfs.sh` 支持 `WOLFI_BASE_IMAGE` 覆盖；全量 16/16 包单测、前端 80/80、`staticcheck` 0 警告、Skill 12 示例全绿 |
| 2026-12-24 | v0.3.7 | v0.3.6 基线 83 项审计全量修复、三次深审结构性根治与依赖升级（PATCH）：落地 R1（`RotatingLogWriter` 单锁层次与 `flushAndBufferLocked()` 根治 AB-BA 死锁及轮转 ENOSPC 丢缓冲）、R2（`shutdown` 补 `sharedStateMu.RLock()` 与预算到期必强杀）、R4（重启隔离 fail-closed 并清理资源，`buildIsolatedCmd` 内聚 `ctx.Done() != nil` 成对 `CommandContext`+`cmd.Cancel` 根治 `non-nil Cancel` 回归）、`OrphanGuard` `stopping bool` 消除 `burstWG` 竞态、`ExtensionMeta.IsEnabled()`/`ResolveExtensionMetaPath()` 单一真相源全仓收口（含服务级 cron 注册/列表与导入预览 `meta.yml`）、`GetRetryAttemptsForService` 消除旧键回退、全入口 `ValidateEnv`/`ValidateExtensionForScope`/`StrictUnmarshal`/`TimeoutOmitted` 部分更新深拷贝与 413 映射、前端修复与 WCAG 暗色三级字提亮；升级 `chi/v5 v5.5.0`/`yaml/v4 v4.0.0`/`sqlite v1.64.0`/`vitest 4.1.12`、Dockerfile `alpine:3.21`+`pnpm@11.29.1`+`HEALTHCHECK`、CI 硬化；全量 16/16 包单测、受影响包 `-race`、`unshare -rm` 5/5、前端 80/80、`staticcheck`/`govulncheck` 0 警告 0 漏洞 |
| 2026-12-26 | v0.3.8 | v0.3.7 基线全量审计修复方案（v3.3）实施与 R1–R5 多轮独立对抗深审全量收口（PATCH）：引入 `ServiceRuntime` 与 `ServiceLogHub` 单一真相源根治双 writer 丢日志/管道 FD 泄漏/热重载 SM 漏事件/`Bootstrap.Cleanup` 漏关日志器、`ForceStopService` 锁序与超时异步回收按 `*core.Process` 去重守卫、`startServiceLocked`/`bootstrap` 状态转移校验与失败回滚、`StorageGuard` 中途取消不提交残缺缓存、`OrphanGuard` `lastServicePolicy` 无条件刷新与 `recomputeTreeIgnoreStateLocked` 统一、`file_gate` 抽取 `matchGlobalExtensionPath`（`safeResolve`+最长前缀+祖先保护+自定义 `extension_dirs` 全门禁）、`cli/validate` 复用 `watch` 单一目录过滤器与单文件相对路径校验；前端打通 `/api/files` 422 `FileWriteResponse` 跨层契约（`apiPutFile` + `EditorTabs` 行内标红）、抽 `identity-validation.ts` 统一 4 表单并解耦 `ExtensionDetail` 页面级可视化草稿与编辑模式、`robfig/cron` 对齐与下次执行预览、静态对比度/查询键/danger 文本色守卫、启用 `.test.tsx` 新增 jsdom 组件交互测试及 `Makefile` `verify-embed` 原子内嵌校验；三轮独立对抗审计收敛至 0🔴/0🟠，全量门禁全绿 |
| 2026-12-28 | v0.4.0 | v0.3.8 全面审计修复、多轮质量复审回归收口与真实运行/Chrome 159 UI 实测发版（MINOR）：彻底修复 3 项 🔴（`B-03-01` `TaskHistory.Add` 值拷贝消除指针别名 DATA RACE、`H-06-01` `:ro` 业务挂载递归只读 remount、`A-15-01` 扫描根不可用/symlink 与空目录区分不覆零不落盘）与全部 9 项 🟠（`A-01-1` `CompleteReadiness`、`A-05-01/03` cron 按 schedule 隔离与成功归零、`A-11-01`、`G-06-01`、`A-06-1` HD-2、`A-06-4`、`A-08-5` 2s `maxLatency`、`C-02-01` 503 `SERVICE_BUSY`、`D-06-01`）；收口修复质量审计发现的 `R-N1`～`R-N7`（含 `ActionTracker.MarkRetired` 退役回收与持锁 TOCTOU 修复、`Dispatcher.BuildMergedEnv` 复用、`withTriggerMetaFromRequest` 白名单、`-v<version>` 导出名、500ms SIGKILL 等待、前端错误码单一映射）与 B10～B13 剩余项（`D-06-02/03` 哨兵错误、`A-08-2` watcher 禁用事件、`EX-WP2-03` 按实际删除推进 `GlobalSeq`、`N-EX-01`）；新增 8 个回归测试，登记 `DEV-039`；全量 `go vet`/`staticcheck`/17 包单测/`extension -race`/`unshare -rm`/前端 `tsc`+19 文件 Vitest+`build`+`verify-embed`、隔离真实运行 E2E 与真实 Chrome 159 13/13 UI 实测全绿 |
| 2026-12-30 | v0.4.1 | v0.4.0 深度专项审计 2🔴+16🟠 全量收口发版（PATCH）：修复 `D-07-01`（损坏/越界扩展更新 Fail-Closed 与 Sink 全量校验）与 `F-01-01`（前端 `extension-scope.ts` SSOT、`EnvTab`/`EnvParamsDrawer` 跨作用域串写与 M1/M3 棘轮）；Batch 1.1–1.2 收口 `A-10-01`/`C-05-01`/`H-06-01`（Store 业务 404 豁免与状态发布顺序、`TaskKilled` 事件映射、虚拟系统 rootfs Fail-Closed 终审收敛）；Batch 2.1–2.3 收口 `A-03-01`/`G-06-01`/`A-11-01`/`A-06-01`/`A-06-02`/`A-08-01`/`A-05-01`/`A-14-01`（隔离 User 切根解析与双视图宿主机工作目录、`PATH` last-wins、`meta.yaml/yml` SSOT、`PendingChange.Seq` 防并发误清、外部 `extension_dirs` fsnotify 监控、定时扩展 `schedule` 维度重试隔离、孤儿治理关机取消与有限并发清扫）；Batch 3.1–3.2 收口 `B-01-01`/`B-01-02`/`B-EX-01`/`A-07-01`（`UnregisterIfMatch`/`GetAlive`/`ActivePID`/`DetachLogger`/`CompleteReadinessGuarded`、两段式无阻塞 Readiness 失败与 Supervisor 终态/退避注销、`OrphanGuard`/`StorageGuard` 活进程终审、移除无活进程 `pre_stop`）；Batch 4.1 收口 `E-03-01`/`E-09-02`/`E-EX-01`/`E-09-01`（`ConcurrencySelect` 3 表单收敛、`StopAllConfirmDialog`/`ForceStopConfirmDialog` 统一与 M2 守卫花括号+注释强化、`Events` 长轮询重试控制流重构与 `OverviewTab` 端到端测试）；全仓 `go vet`/`staticcheck` 0 警告、17/17 包 `-race`、`unshare -rm TestIsolation` 5/5、前端 `tsc --strict`+26 文件 153/153 单测与 `make build verify-embed` 全绿 |
| 2026-12-30 | v0.4.2 | Stage 1～Stage 5（`Batch Y1.1`～`Batch Y5.2`）深度整改与仓库卫生全量收口发版（PATCH）：Y1.1–Y1.3 收口 `ActionTracker` debounce 指针归属与防死锁、`NotifyChecker` 锁对称、`TryAppendToOperationTopic` 迟到丢弃哨兵、`OperationRegistry` 切片深拷贝、`archive.resolvePathInRootFS` 沙箱解析、`ConfigSettingsProvider` 快照广播与指针深拷贝、`SafeParseNode` YAML 限流、`PopulateMemoryStats` 热路径、日志时间过滤下沉、`isAPIRoutePath` 拦截未知 API 与 401 绕过；Y2.1–Y2.3 收口 `depWarnDedup` 进程级分桶、四类热重载 `nil` 守卫与仅删 meta 回填、`ValidateAll` 三阶段防刷屏、ELF `.so` 上传拦截、`validateEnvKeyValue`/系统名 `<=64` 字符对称、`validateOptionalEnvFile` 脱敏及 26 个 JSON 端点请求体限流与 413 单一事实源收敛（AST 棘轮 0 豁免）；Y3.1–Y3.2 收口扩展/服务导入预览作用域、`handleStopAllServices` 7 态跳过与 `supd stop --all`、`supd export --extension -s`、CLI 离线校验前置与 `orphans kill` 退出码；Y4.1–Y4.4 收口 `Settings`/`Systems` 数值草稿与 Hash 定位/XHR 401、共享 `ExtensionLogDialog`、`getTaskStatusMeta`、具名写封装 `silent=true`、清零全部原生 `window.confirm` 与零原生弹窗棘轮、4 文件 6 处子查询 `isError`/重试、`invalidateAfterReload` 与主题语义变量/WCAG 双向棘轮；Y5.1 补齐低覆盖路径定向测试与 `-race` 压测（0 生产代码改动）；Y5.2 统一默认 `root` 容器示例与 `Node.js 24+`、`release.yml`/`build-push.yml` 顶层只读权限与 `ALPINE_VERSION=3.21` 缓存键、`build-debian-slim-rootfs.sh` 合并 `trap`、规格 §2.4.3 同步、移除 `.workbuddy/` 6 个跟踪文件并加入忽略清单；全仓 `go vet`/`staticcheck` 0 警告、`unshare -rm TestIsolation`、前端 39/39（207/207）、`make all`（`verify-embed`）与 17/17 Go 包 `-race` 全绿 |
| 2026-12-30 | v0.4.3 | Monaco 编辑器本地化打包与仪表盘版本双前缀修复（PATCH）：`MonacoEditor.tsx` 显式引入本地 `monaco-editor` 与 `editor`/`json`/`yaml` Worker 并调用 `loader.config({ monaco })`，彻底移除 `@monaco-editor/react` 默认 `cdn.jsdelivr.net` 公网拉取（独立懒加载 chunk `~997KB gzip`，主包体积零增长）；修复 `SystemResources.tsx` 运行时间卡片 `vv0.4.2` 双 `v` 前缀；补齐 `ExtensionDetail.overview-tab.test.tsx` 与 `audit-v035-regressions.test.ts` 的 `MonacoEditor` mock，前端 39/39 全绿 |
| 2026-12-30 | v0.4.4 | 修复 `monaco-editor@0.55.1` 与 `monaco-yaml@5.5.1` Worker 兼容性（PATCH）：`MonacoEditor.tsx` 桥接 `monaco.editor.createWebWorker` 将 `yaml`/`yml` 请求转交本地 `yaml.worker`（解决 `Missing requestHandler or method` 5 项控制台报错）；浏览器实测 `/files` 打开 `service.yaml` 零 CDN 请求、`yaml.worker` HTTP 200、0 控制台错误 |





