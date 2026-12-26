# supd 需求偏差记录

> 记录实现与需求原文不一致的情况，供人工确认。
> 当前状态：无活动偏差。下表为"已确认"偏差台账（DEV-009 / DEV-010 为节点 01 同步新增，其余历史编号见 `AGENTS.md` 第五节；已修复或已转规格的历史条目不在此列）。

---

## 已确认偏差

| 编号 | 描述 | 决策来源 | 状态 |
|---|---|---|---|
| **DEV-003** | `ProcessManager`/`EventRingBuffer`/`TaskHistory` 等高频内存结构使用 `sync.Mutex`/`sync.RWMutex`（合理例外） | 人工确认（见 `AGENTS.md` §五） | 已确认 |
| **DEV-004** | `internal/api/interfaces.go` 拆分定义 13 个细粒度接口（符合 Go 惯用法；全包 `internal/api` 非测试代码共 25 个 `type ... interface` 定义：13 个位于 `interfaces.go`，4 个位于 `file_gate.go`，8 个分散于 `server.go`/provider/handler，含 `log_handler.go:83` 函数局部接口） | 人工确认（见 `AGENTS.md` §五；v0.3.7 源码核验勘误） | 已确认 |
| **DEV-005** | 服务级扩展默认 `run_as` 与显式 `run_as: service` 均等价于继承服务身份 | 人工确认（见 `AGENTS.md` §五） | 已确认 |
| **DEV-008** | API 端点 106 个 vs 初版规格 65 个（含操作中心/通知中心/虚拟系统/孤儿与空间防爆盘等 v0.2–v0.3 演进端点，及 `/api/health/`、`/api/auth/verify/` 尾斜杠兼容路由） | 人工确认（见 `AGENTS.md` §五） | 已确认 |
| **DEV-009** | 数据库约束变更：解除"禁止引入数据库"约束，改为仅允许 SQLite（`modernc.org/sqlite` 纯 Go）用于通知中心/操作中心持久化（`<baseDir>/data/supd.db`，**不开放脚本访问**）；仍禁止其他数据库（Bolt/Badger 等）与 SSE/WebSocket | 设计稿 v5 + 用户确认 | 已确认 |
| **DEV-010** | 导航变更：顶部导航 7 Tab → 8 Tab → 10 Tab（含操作/通知/进程治理）+ 顶栏通知铃铛（位于全局搜索与用户菜单之间，仅红点无数字，保持"不使用徽标数字"约束） | 设计稿用户确认项 | 已确认 |
| **DEV-011** | `StorageGuard`（`A-15-1`）边界：对「已完成基线首扫 → 停机期间外部写入超配额 → 重启后无新写入」路径，为坚守 NAS 低唤醒休眠原则不自动周期重扫，需手动 refresh 或写入达到自适应阈值触发 | v0.3.4 复审与评审确认（2026-12-22） | 已确认 |
| **DEV-012** | `GET /api/services/{name}/logs/search`（`D-05-3`）按规格实现保留，当前前端与 CLI 暂未直接调用 | v0.3.4 三轮审计确认（2026-12-22） | 已确认 |
| **DEV-013** | `IsDiskFull`（`G-01-1`）在降级路径调用 `Statfs`（主日志写入路径已用内存计数缓存，无热路径性能瓶颈） | v0.3.4 三轮审计确认（2026-12-22） | 已确认 |
| **DEV-014** | `internal/config/` 保持按领域拆分的 20 个文件结构（`J-02`），不合并为单文件以维持可维护性 | v0.3.4 三轮审计确认（2026-12-22） | 已确认 |
| **DEV-015** | 前端 zustand（`auth`/`editor` UI 状态）与 React Query 缓存各司其职（`J-03`），不强行合并 | v0.3.4 三轮审计确认（2026-12-22） | 已确认 |
| **DEV-016** | `ServiceLogger.LogPath()` 生产路径无直接调用方，但为测试套件与诊断读取保留（共 10 处测试引用） | v0.3.4 三轮审计确认（2026-12-22） | 已确认 |
| **DEV-017** | 服务级扩展绑定虚拟系统时条件注入 `SUPD_VIRTUAL_SYSTEM`（已同步 Skill `05_env_spec.md`） | v0.3.5 审计裁决（2026-12-23） | 已确认 |
| **DEV-018** | 虚拟系统为文件视图隔离而非多租户强沙箱：不引入 PID Namespace（保留共享 PID/信号/孤儿治理，接受 `/proc/<supd>/root` 边界）、不强制 `MS_NOSUID`/`no_new_privs`、`readonly_host_system` 对 6 种内核虚拟 FS 告警放行（HD-3/HD-4/HD-6） | 用户裁决（2026-12-23） | 已确认 |
| **DEV-019** | `orphan_guard.ignore_commands` 维持精确 `comm` 匹配语义（不回退子串关键字，防误豁免，HD-5/A-14-2） | 用户裁决（2026-12-23） | 已确认 |
| **DEV-020** | 事件 HTTP API 与 `events.log` 统一沿用 `{time, type, payload}` 格式（不破既有前端与测试，HD-10/P-03-01） | 用户裁决（2026-12-23） | 已确认 |
| **DEV-021** | CLI `validate` 与 `sys` 子命令全部维持本地直操工作目录（HD-12） | 用户裁决（2026-12-23） | 已确认 |
| **DEV-022** | `IsDiskFull`（`DEV-013`）仅豁免热路径性能语义，不豁免磁盘满缓冲正确性（`G-01-01` 已于 2026-12-23 通过 `FlushChecked` 保留失败行收口） | v0.3.5 审计收口与复核（2026-12-23） | 已确认 |
| **DEV-023** | 校验错误仅提供 `Field` 字段定位，不反查 YAML AST 行号（`C-03-2`） | v0.3.5 审计复核（2026-12-23） | 已确认 |
| **DEV-024** | `proc_snapshot.go` 中 `force=true` 另起扫描不与在途扫描单飞合并，以保证 `SIGSTOP` 冻结后的因果线性一致性（`G-06-1`） | v0.3.5 审计复核（2026-12-23） | 已确认 |
| **DEV-025** | 文件编辑器保持常驻侧栏且不引入 `useBlocker` 路由拦截；依赖 `E-04-03` 内存态与 `beforeunload` 提示（`E-04-05`） | v0.3.5 审计复核（2026-12-23） | 已确认 |
| **DEV-026** | 后端系统资源 API 不新增 `load_average` 字段，前端不强加该指标展示（`E-01-02`） | v0.3.5 审计复核（2026-12-23） | 已确认 |
| **DEV-027** | `E-09-06` 全站硬编码中文迁入 `web/src/lib/i18n.ts`（20+ 组件约 2.1 万字机械字符串替换）分阶段作为独立专项 PR 实施，不在维护期修复批次中混改 | v0.3.5 第三轮复审（2026-12-23；v0.3.7 补注体量口径） | 已确认 |
| **DEV-028** | `K-06-1`：`config.yaml` 加载已拦截显式 `0`；API `PUT /api/settings` 因 `commitCandidateLocked` 在 `ValidateConfig` 前调用 `SetDefaults`，维护期暂不改写入口校验逻辑以防扩大 Settings 指针化影响面（已更正此前“反序列化不可区分”的错误理由：`ApplySettingsJSON` 先 clone 基线再 unmarshal，省略与显式 `0` 实际可区分） | v0.3.5 第三轮复审（2026-12-23） | 已确认 |
| **DEV-029** | `O-01-001`（🔵 维护期暂缓）：`internal/logging/logger.go` 保持直接引用 `internal/notification` 处理 `::notify::`；当前无循环依赖且无运行故障，维护期遵循 `AGENTS.md §4.3` 不做跨包重构，留待后续架构清理专项 | v0.3.5 六轮验收收口（2026-12-23） | 已确认 |
| **DEV-030** | `O-03-001`（🔵 维护期暂缓）：全仓 `slog.Warn` 占比偏高及中英日志文案混用属历史风格问题，不影响功能与可观测性主流程，维护期不做大规模日志级别/文案批量改写 | v0.3.5 六轮验收收口（2026-12-23） | 已确认 |
| **DEV-031** | `I-03-001`（🔵 维护期暂缓）：前端展示层部分样式/小组件存在重复（不含对比度/可读性缺陷，`E-06-01` 已通过 `contrast.test.ts` 修复），维护期遵循 `AGENTS.md §4.3` 不做纯抽象重构，避免扩大 UI 回归面 | v0.3.5 六轮验收收口（2026-12-23；v0.3.7 明确排除对比度） | 已确认 |
| **DEV-032** | `L-03-001`（🟡 维护期暂缓）：测试文件中遗留的 `time.Sleep`（实测 144 行，生产代码 0 行；已修复 `shutdown_test.go:310-321` 为 channel 同步）当前全量 `-race` 零竞态、零 flake，维护期不批量重写既有单测，新增测试优先使用条件轮询/channel 同步 | v0.3.5 六轮验收收口（2026-12-23；v0.3.7 复核更新为 144 行） | 已确认 |
| **DEV-033** | `F-07-02`（🟡 维护期暂缓）：`settings_provider.go` 写回 `config.yaml` 维持 `yaml.Marshal(cfg)`，暂不引入 AST 局部写回以防破坏字段校验与热重载一致性 | v0.3.5 六轮验收收口（2026-12-23） | 已确认 |
| **DEV-034** | `M-04-001`（🟡 维护期暂缓）：`internal/cli/run.go` `runRun` 等高圈复杂度函数无功能缺陷，维护期遵循 `AGENTS.md §4.3` 禁止趁机重构，待有真实业务改动触及时再局部拆分 | v0.3.5 六轮验收收口（2026-12-23） | 已确认 |
| **DEV-035** | `R-03-003`（🟡 部分豁免）：`build-push.yml`/`ci.yml` 并发组、权限与 Actions 版本均已统一；`scripts/build-wolfi-rootfs.sh` 为按需手动构建滚动发行版 Wolfi RootFS 的辅助脚本，默认保留 `cgr.dev/chainguard/wolfi-base:latest` 并提供 `WOLFI_BASE_IMAGE` 环境变量支持按需固定 digest，避免硬编码过期 digest 导致 `apk` 签名失效 | v0.3.5 六轮验收收口（2026-12-23） | 已确认 |
| **DEV-036** | `J-03-02`（🟡 维护期暂缓）：不引入全局统一轮询调度器、不强改各查询默认 `staleTime`；已通过 `web/src/lib/query-keys.ts` 渐进收口核心 queryKey 与 `services-list` 10s 轮询间隔 | v0.3.7 审计裁决 §9 #5（2026-12-25） | 已确认 |
