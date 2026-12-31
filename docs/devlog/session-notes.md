# supd 开发会话备忘（主索引）

> 跨会话上下文传递。Agent 新会话启动时首先阅读本文件（主索引）+ `blockers.md`。
> 历史日志已压缩归档至 `archive/notes-20260721-20260901-source.md`（**仅保留 supd 仓库源码/文档调整**；对 188/190 服务器的远程运维操作不记录于开发日志）。
> 业务规则唯一权威来源：`docs/需求规格说明_v1.7.md`。偏差台账见 `deviations.md`，阻断见 `blockers.md`。核心机制备忘见 `notes/core-mechanisms.md`。

---

## 一、项目状态

- **阶段**：维护/修复/测试阶段（57 Task 全部完成，8 阶段任务执行计划闭合）
- **质量水位**：⭐ 优秀，1000+ 单元测试通过（Go + 前端），零竞态；go vet 零警告
- **当前版本**：v0.4.4（Monaco 本地化打包 + `monaco-yaml` Worker 兼容桥接 + 仪表盘 `vv` 双前缀修复；版本升级见 `version-upgrade-guide.md`）

### 验证命令（每次改动后必跑）
```bash
go build ./... && go vet ./... && go test ./... -count=1   # 后端
cd web && pnpm build                                        # 前端（改前端后必须 go build 重新嵌入二进制）
SUPD_LOG_DIR=/tmp/supd-logs ./supd --workdir test_workdir run  # 服务启动（测试用）
```

---

## 二、核心机制摘要

> 详细备忘见 `notes/core-mechanisms.md`（涉及底层机制时按需读取）

- **生命周期**：`starting→up→ready`（唯一就绪路径）、`stopping→down`；自动重启不经过 down；`autostart:false` 初始为 `down`（§2.8.1）
- **环境变量**：4 层合并（os.Environ → 全局 env 文件 → 服务 env.yaml → 扩展 env.yaml）；`env.yaml` 必须含 `env:` 包装层；`enabled:false` 不注入
- **身份权限**：User 模式与 UID 模式互斥；服务 user/uid 空=继承 supd；服务级扩展空=继承服务身份；全局扩展空=继承 supd；服务严格拒绝/扩展宽松警告
- **关机**：单一 `shutdown_grace_seconds` 预算贯穿 cron stop / 扩展等待 / GracefulShutdown / HTTP Stop
- **PID1**：supd 自带 PR_SET_CHILD_SUBREAPER + SIGCHLD 回收；Docker 中禁用 `--no-pid1`；维护 PID 文件清理孤儿进程
- **前端嵌入**：`//go:embed dist` 在 `web/embed.go`，改前端后必须 `pnpm build` + `go build` 才能生效
- **watcher**：白名单只监控配置目录；黑名单 data/bin/logs/history/cache/tmp/temp/run；fsnotify 防抖 500ms
- **端口探测**：受管 PID 进程树 fd socket inode 精确匹配；Docker 部署需 `cap_add: SYS_PTRACE`
- **路径解析**：全局 env_files/extension_dirs/runtimes 基于 `<baseDir>`；服务 command[0]/workdir/script readiness check[0] 基于服务根；**扩展相对 entry 与进程 CWD 基于扩展自身目录（meta.yaml 所在目录）**；裸命令保留 PATH 查找；`BuildRegistryAt(baseDir, ...)` 统一解析 runtime 路径

---

## 三、已知偏差与待办

> **当前状态**：无活动阻断、无活动偏差、无剩余待办（`blockers.md` 与 `deviations.md` 均已清空；主文档外全部 A/B/C/D/E 清理项与 17 项代码待办已于 2026-12-29 全部闭环清零）。

---

## 四、关键决策

> 所有长期架构与产品边界决策均已合并入 `docs/需求规格说明_v1.7.md` 与 `AGENTS.md`，此处暂无独立待归并决策。

---

## 五、下次会话注意

- 改前端后必须 `pnpm build` + `go build` 重新嵌入二进制，否则看不到效果
- 前端所有 env 编辑器统一用 `web/src/lib/env-yaml` 共享工具
- Docker 镜像需重新构建才能包含 Dockerfile 变更
- tjs `proc.wait()` 返回 `{exit_status, term_signal}`（**不是** `exitCode`）；tjs 无 Buffer 全局；大文件下载必须流式读取（`arrayBuffer()` 会死锁）

---

## 六、会话历史索引

> 全部历史会话的源码调整详情见压缩归档 [archive/notes-20260721-20260901-source.md](file:///mnt/inas/dev/supd/docs/devlog/archive/notes-20260721-20260901-source.md)（按日期分段，含各版本变更与技术要点）。

| 阶段 | 主题 |
|------|------|
| 07-21 ~ 07-26（v0.0.1~v0.0.33） | Docker/tjs/CI 集成；script readiness/user 字段/服务 env.yaml/身份系统等重大修复；Skill 重构与 references 体系；supervisor 重构（M-04-001/TD-003）；测试覆盖率闭环；GHCR latest 回退修复 |
| 07-27 ~ 07-31（v0.0.34~v0.0.40） | R-01~R-09 技术改进闭环；规格一致性审计 A~H 批次整改；F2-001 serialize 队列满；clear-failed 改 down；热重载矩阵修正 |
| 08-02 ~ 08-05（v0.0.41~v0.0.46） | Skill 目录契约完善；v0.0.42 多服务同名扩展竞态；v0.0.43/44/45 路径统一三部曲；LogViewer 时间戳修复 |
| 08-31 ~ 09-01（v0.0.47~v0.0.54） | 扩展 CWD/entry 解析根回归修复；Dockerfile 镜像层增量更新；tjs Release 构建缓存全链路（v0.0.50~54）；Skill 底包 libc 双向门禁 |
| 09-08 | 操作中心与通知中心设计 | 完成 stdout-only、持久化通知、独立页面方案及三轮审计修订，注册方式改为全局扩展 action.operations，尚未实施 | [notes/2026-09-08.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-09-08.md) |
| 09-09 | 最终方案定稿（v4） | SQLite 持久化定稿；代码核实确认 DB 路径/TriggerUser/服务阶段并发/runResults 治理等 8 项；用户确认 8 Tab+顶栏铃铛、仅红点；全部待决事项关闭 | [notes/2026-09-09.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-09-09.md) |
| 09-09 | v5 三角色审计定稿 | v4 断言逐项代码复核全部为真；补执行历史保留（30 天/200 条）、Topic 有序关闭消竞态等 10 项细化；用户确认红点范围/混排列表/同页两区 | [notes/2026-09-09.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-09-09.md) |
| 09-09 | 节点 10 联调验收与发布收尾 | 操作+通知中心全链路 E2E（O1~O10+N1~N10+异常路径）通过，SQLite 落库证据；示例 11/12 交付、validate_dev.py operations 解析修复；质量门禁 5 命令全绿；§十三 8 项闭合（API 实测 90 端点）；Skill/规格"规划中→已实现"回填；release note 草稿（WAL/体积）| [notes/2026-09-09.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-09-09.md) |
| 09-10 | 操作中心与通知中心全面审计修复 | 修复长轮询超限 503/SERVICE_BUSY、服务扩展跨服务回退、Topic 按 closed_at 保留；补充作用域回归测试；build/vet/test/pnpm build 全部通过 | [notes/2026-09-10.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-09-10.md) |
| 09-10 | 实施收尾 + v0.1.0 发布 | 全部 10 节点实施完成；补充操作服务阶段 SUPD_SERVICE/SUPD_SERVICE_DIR 注入（RunGateway 按服务作用域解析）；清理 .workbuddy/skills 遗留副本；README/变更记录升 v0.1.0；本地提交 f234553 + tag v0.1.0（远程推送因网络不可达未完成，待网络恢复）| [notes/2026-09-09.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-09-09.md) |
| 09-10 | 第二轮全面审计（后端/前端/Skill） | 修复 12 项（🔴2：上轮幂等修复被误改为无锁直写 map、前端幂等键复用吞掉重触发；🟠3：retention 软删 Topic 永不清理、铃铛红点滞留、长轮询 toast 风暴；🟡7）；Skill 修复示例 11 printf 与 validate_dev.py 三处；验证 5 命令全绿 | [notes/2026-09-10.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-09-10.md) |
| 09-10 | 第四轮全面审计 + 运行状态测试 | 修复 15 项（🟠4：danger 确认丢参数、幂等键 stale 复用、MarkRead TOCTOU→原子 MarkReadToLast、responders null；🟡6/🔵5）；第五阶段运行状态测试 15 项全 PASS（API/浏览器/工具/生命周期）；build/vet/test/-race/pnpm build 全绿 | [notes/2026-09-10.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-09-10.md) |
| 09-10 | 第五轮全面审计与全矩阵实测 | 修复 pruneExecutions 排序致逆向淘汰最新执行、显式级联删除 operation_run、前端 URL query 双向联动与判空兜底；15 项全矩阵运行状态测试全绿；服务持续运行 | [notes/2026-09-10.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-09-10.md) |
| 09-10 | 第六轮全面审计与实例运行状态实测 | 修复操作历史表格失败展示误显"成功"（Issue 1）、通知中心 URL 参数残留（Issue 2）、OperationsTagInput 重复 key 警告（Issue 3）；制定运行状态测试方案并实机验收 7 项全 PASS；测试服务保持运行 | [notes/2026-09-10.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-09-10.md) |
| 09-10 | 最终审计 + 测试 + v0.1.1 发布 | 全量质量门禁通过（build/vet/test-race/pnpm build/version 注入/validate_dev.py 12 示例 0 err 0 warn）；抽查关键修复断言属实；README/升级指南/session-notes 升 v0.1.1；提交 + tag v0.1.1 | [notes/2026-09-10.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-09-10.md) |
| 09-10 | 第七轮全量后端钳口（92端点）审计与UX交互深测 | 全量排查 92 后端端点在前端的覆盖与 UX 美学；补齐 EditorTabs 校验、ExtensionLogDialog 清空/删日志、RecentEvents 长轮询滥用修复、formatUptime 杜绝 NaN；92 接口运行测试 100% 通过（92/92 PASS）；Playwright 截取 11 张页面与交互截图 | [notes/2026-09-10.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-09-10.md) |
| 09-10 | 第八轮操作中心UX深度优化、扩展跳转、响应者弹窗与底部防遮挡 | 卡片紧凑重构（高减近40%/4列网格）、直达全局扩展编辑页、透出操作ID与Action、响应者弹窗+直达服务扩展Tab（自动激活页签）、pb-20彻底解决底部遮挡；Playwright 23项端到端测试100% PASS | [notes/2026-09-10.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-09-10.md) |
| 09-10 | 第九轮修复启动期生命周期扩展运行时注册缺陷 + v0.1.2 发布 | 修复 `run.go` 在 `bootstrap.Run` 之前未向调度器提前注册配置与扫描运行时的缺陷，解决 pre_start 阶段自定义运行时 RUNTIME_NOT_FOUND；补充集成回归测试；升级发布 v0.1.2 | [notes/2026-09-10.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-09-10.md) |
| 09-10 | 第十轮服务级扩展 SUPD_SERVICE_DIR 注入增强与服务环境适配 + v0.1.3 发布 | 修复 Dispatcher 在调度服务生命周期事件扩展时未计算并注入 `SUPD_SERVICE_DIR` 环境变量的缺陷（对齐规格 §2.2.5 与 Skill 文档）；补充环境变量集成回归测试；构建产物嵌入最新前端；升级发布 v0.1.3 | [notes/2026-09-10.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-09-10.md) |
| 09-13 | 运行时与环境日志优化方案定稿 | 190 实例 WARN 归因后定稿：builtin 收敛 bash/sh、env.yaml 缺失全链路静默、runtimes/ 严格扫描（ELF/shebang 分类+点前缀排除）、上传原子化+400 映射、watcher 补 runtimes、WARN 去重、前端去 builtin 兜底；v1 方案经 12 项独立审计修正为 v2.0 落盘 `tmp/运行时与环境日志优化-最终实施方案.md`；**未修改源码**，实施待下发 | [notes/2026-09-13.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-09-13.md) |
| 09-13 | 运行时与环境日志优化-实施完成 | 按方案 §七 全量实施：新增分类器(`runtime_candidate.go`)+WARN 去重(`runtime_dedup.go`)、builtin 收敛 bash/sh、env 缺失静默、上传原子化+400、watcher 补 runtimes、前端去兜底、规格/Skill 同步；实现期修正 PIE 判定（PT_INTERP→PT_DYNAMIC→静态PIE，因 libc 带 INTERP+DF_1_PIE 会漏拒）；全量 build/vet/test/-race/pnpm/validate 12 示例全绿；重新编译 supd 嵌入前端 | [notes/2026-09-13.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-09-13.md) |
| 09-13 | 运行时优化-37项运行测试矩阵补齐 | 方案 §五 A~G 组 37 项真实实例运行测试全部执行通过：builtin 收敛/自动发现严格过滤(9)/config 逃生通道(3)/上传原子化(8)/env 缺失静默(6)/watcher 热更新(4)/WARN 去重(3)；证据 `tmp/运行时优化-运行测试记录-20260913.md`；e2e 实例已停无残留 | [notes/2026-09-13.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-09-13.md) |
| 09-14 | v0.1.4 发布 | 运行时与环境日志优化发布（PATCH）：质量门禁全绿 + 真实实例冒烟通过（builtin 收敛/严格扫描/wasm 400/env 静默/无残留 WARN）；README/version-upgrade-guide/session-notes 升 v0.1.4；提交 + push + tag v0.1.4 | [notes/2026-09-14.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-09-14.md) |
| 12-13 | 虚拟系统与虚拟路径隔离 | 评估并全量实施虚拟系统（`systems/`）与服务虚拟路径（`mounts`）Mount Namespace 隔离方案：新增 `nsenter`/`launcher`/`CommandArgs`/`MountSpec`/`SystemConfig`、扩展继承与 `SUPD_SERVICE_DIR` 重写、watcher 跳过 `rootfs/`、文件白名单边界、`/api/systems` 与 `supd sys` CLI、前端设置页与服务表单隔离区块；全量单测、真实 Linux `CLONE_NEWNS`+`pivot_root` 集成测试与实机 `supd` 运行态 E2E 全部 PASS | [notes/2026-12-13.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-13.md) |
| 12-14 | 双引擎全面审计、三轮整改与 v0.2.1 发布 | 升级 `tmp/audit_plan.md` 至 v3.0（18 类 100 项），完成三轮深度审计与全量 P0/P1/P2 修复（含 Token 轮换 `/api/auth/verify` 动态同步、`applyDebounce` 策略切换防 nil panic、PID 1 全局受管 PID 防抢收扩展、`Server.UpdateConfig` 统一刷新、热重载并发竞态消除与前端路由懒加载 0 warning）；全量 16 包 `-race`/隔离 3/3/前端 60/60/Skill 12 示例/实机动态 E2E 全绿；清理审计过程文件并发布 `v0.2.1` | [notes/2026-12-14.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-14.md) |
| 12-16 | 全面只读审计、全量整改与 v0.2.2 升级 | 按 `tmp/audit_plan.md` 执行 18 类 100 项只读审计（检出 2🔴/18🟠/54🟡/20🔵），逐项核实并全量修复：共享 `DiscoveryResult.Systems` 跨锁竞态、`os.Pipe()` 消除 `cmd.Wait()` 管道竞态、CLI（`import`/`status`/`runtimes`/`root`/`token`）全链路修复、`CronScheduler` 多服务隔离、`PUT /api/services` 校验、前端暗色主题与 `?service=` 路由、`staticcheck` 38→0 警告、CI/Skill 同步；全量 `-race`/静态审计/动态 E2E 全绿并升级至 `v0.2.2` | [notes/2026-12-16.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-16.md) |
| 12-16 | 容器孤儿治理、多进程 PSS 与目录防爆盘（v0.3.0） | 新增 `internal/guard`（容器自动识别、`docker exec` 豁免、事件+自适应巡检、Mount NS+`SUPD_ORIGIN` 溯源、默认 `reap_residual` 自动清理与停服连带清扫）、单遍 `/proc` PSS 资源统计重构、零唤醒目录防爆盘（`Statfs`+`/proc/io`+`Blocks*512`+已删句柄检测）；修复 `os.Pipe` 孤儿死锁与 `tmpfs` 512MB 上限；新增 `/orphans` 一级页与 `supd orphans` CLI；16 包 `-race`/静态审计/前端 60 测/实机 E2E 全绿并升级至 `v0.3.0` | [notes/2026-12-16.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-16.md) |
| 12-16 | 需求规格说明书升级至 v1.7（正文整合与去补丁化） | 将 `需求规格说明_v1.6.md` 升级整合为 `需求规格说明_v1.7.md` 并删除旧版：合并操作/通知中心、虚拟系统、v0.3.0 孤儿/存储守护等补丁内容至正文（新增 §2.17），修正 `auth_*` 热重载、10 Tab、104 API、CLI、技术栈与 16 个 `internal/` 目录冲突，删除补丁附录减少上下文占用，同步更新 `AGENTS.md`/`README.md`/`init.go` 等引用 | [notes/2026-12-16.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-16.md) |
| 12-20 | 125 项审计报告全量 P0/P1/P2 修复、Go 1.26.12 升级与 v0.3.2 发布 | 逐项核实审计报告并排除 2 项误报与重复项；全量落地 P0/P1/P2 修复（并发竞态、原子写 `0600`、26 码红线、CLI 202/204/503 与 `logs` 解码、服务级扩展 `?service=` 隔离、`RestartConfig *int`、外部信号重启与崩溃 `post_start`、护卫锁解耦与只读扫描、10MB 截断、前端 YAML 无损读写/Token 在线轮换/Orphans 治理与语义变量）；Go 升 `1.26.12` 使 `govulncheck` 0 漏洞；清理审计过程文件并发布 `v0.3.2` | [notes/2026-12-20.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-20.md) |
| 12-21 | v0.3.4 四轮复审全量收口 + 全量动态测试 + 发布 | | 复核二/三轮复审报告，修复 2 个 🔴 回归、`D-07-2`/`EX-2`、`runWG` 根除 flake、`reapProcessBounded` 真 `Wait()`、`TimeoutOmitted`（含手写 YAML 与 API 创建/更新全路径不固化 600）、Warn 去重/`SetRotation`/删服豁免快照/`D-03-2` 头部截断分页/列表 `config_errors` UI 与 CI `staticcheck`/`-race`；全部测试与实机 E2E 全绿（未提交/未发版） | [notes/2026-12-21.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-21.md) |
| 12-21 | **v0.3.4 基线全量审计（只读，18 类 107 项）** | 删除历史审计过程文件仅留 `tmp/audit_plan.md`；Phase 0 全工具链 + Phase 1 五工作包并行 + WP6/7/8 主审直查 + Phase 2 逐条独立复现 + 确定性计分：**63.18/100（🟠 较差），不发布**——4 🔴（`Systems` DATA RACE / 防爆盘 stop 失效 / 文件 API 清空整层 / 损坏服务启动 nil panic）、9 🟠（`enabled:false` 可执行 / 幂等键跨操作吞单 / validate 污染硬上限 / `pre_shutdown` 扩展残留 / `start --all` 不跳过 autostart / `changes` wait 30s / diagnostic null / 绝对路径回显 / 前端依赖漏洞）、🟡47 / 🔵6；未修改任何项目代码，报告见 `tmp/audit/审计报告.md` | [notes/2026-12-21.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-21.md) |
| 12-22 | **v0.3.4 审计报告独立复审与全量修复收口** | 逐项核实 66 项问题并剔除 16 项误报/有害/过度重构项；修复全部 4🔴 + 9🟠 + 32 合理🟡 + 1🔵（含 `bootstrap.go` 3 处漏报竞态、`WP2-01` 真根因、`WP1-EX-02` 关机时序、`StorageGuard` 低唤醒首扫、`WP2-04` 试运行自定义超时全栈、`ServiceLogger` 真热更新、前端 `react-router`/`zod v4`/`vite`/`dompurify` 升级及 `pnpm audit --audit-level=high` 归零、CI 硬化与规格/Skill 同步）；全量验收通过（未提交/未发版） | [notes/2026-12-22.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-22.md) |
| 12-22 | **v0.3.4 第二轮复审问题核实与彻底收口** | 核实 `OBS-01`/`OBS-02`/`K-01-1` 文案及 3 项回归测试缺口全部属实；新增 `NewServiceLoggerWithEnabled` 懒创建根治 `enabled:false` 0 字节文件与空转协程、删除死代码 `SetNoPID1`、精准化 `command[0]` 报错文案、补齐 4 个回归测试（含内核态 `PR_GET_CHILD_SUBREAPER` 子进程验证）；`build/vet/staticcheck`/`-race`/全量 `go test ./... -count=1` 全绿（未提交/未发版） | [notes/2026-12-22.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-22.md) |
| 12-22 | **v0.3.4 第三轮审计评估与四色问题彻底清零** | 逐项核实第三轮审计报告（澄清 3 项回归测试已存在与 `LogPath()` 有 10 处测试引用）；修复 `D-02-1`（`path.Clean`+尾斜杠路由）、`OBS-01` 兜底日志路径、`isBenignPipeErr`（`io.ErrClosedPipe`）、`E-10`（10 个前端文件弹窗 a11y + `useEscapeKey`）、`I-04`（14 文件节点编号注释清理）；登记 `DEV-012`～`DEV-016`；补齐 4 项回归测试；前端/静态/`-race`/16 包全量单测全绿并重建 `supd`（未提交/未发版） | [notes/2026-12-22.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-22.md) |
| 12-22 | **v0.3.4 第四轮审计收口与四色绝对归零** | 核实 `NEW5-01`（🟡 104→106 规格/Skill/`DEV-008`/断言同步）、`NEW5-02`（🔵 `useEscapeKey` 层级栈保护）、`NEW5-03`（🔵 5 项单测）全部属实并修复；前端 66/66 单测+build、`go build`/`supd` 重建/`vet`/`staticcheck`/`internal/api -race` 全绿；四色 🔴0/🟠0/🟡0/🔵0（未提交/未发版） | [notes/2026-12-22.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-22.md) |
| 12-22 | **v0.3.5 发版：v0.3.4 四轮审计收口成果提交与 PATCH 发布** | 将 12-22 四轮审计全量修复（4🔴+9🟠+合理🟡/🔵、`NewServiceLoggerWithEnabled`、`useEscapeKey` 层级栈、106 端点精确断言、前端依赖升级）提交 `main` 并打 tag `v0.3.5`；发布前门禁：`go build/vet/staticcheck` 0 警告、16/16 包 `go test ./... -count=1` 全 PASS、前端 `tsc --strict` + 66/66 单测 + `pnpm build`、`ldflags` 版本注入 `supd 0.3.5`、Skill 12 示例 `validate_dev.py` 0 err 0 warn | [notes/2026-12-22.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-22.md) |
| 12-23 | **v0.3.5 全量只读审计（18 类 107 项 Phase 0～4）** | 删除全部历史审计/复审过程文件仅留 `audit_plan.md`；Phase 0 采集 21 份原始输出（0 静态警告 / 16 包 `-race -count=3` 0 竞态 / govulncheck 可达 0 / 前端 66/66 / 覆盖 65.0% / 隔离 4/4 / 106 端点 / `pnpm audit` 官方源 0 high）；Phase 1 八工作包并行（omp 并发 ≤5）产出 4891 行；Phase 2 四路独立核验（确认 23 / 降级 6 / 合并 1 / 剔除 4）；Phase 3 主 agent 确定性计分 **72.90/100 🟡 一般**；Phase 4 出 289 行报告。**🔴1（`ServiceDetail` 跨服务配置串写）+ 🟠22（`supd logs` 过期数据、磁盘满日志静默丢弃、StorageGuard 稀疏/硬链接误报、`CleanupForSystem` 误杀豁免、停止后复活、`events.log` 未落盘、系统导入非事务、镜像非 root 与文档矛盾等）+ 🟡83 + 🔵20 = 126 条**，12 条人工裁决；**存在 🔴 阻塞发布**；全程未改代码（`git status` 空） | [notes/2026-12-23.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-23.md) |
| 12-23 | **审计修复复核评审报告评估与收口（含第三轮复审）** | 逐项核实第一/三轮复审报告；完成全部 P0/P1/P2 及除零调用 `E-06-02②` 外的暂缓项修复，第三轮复审发现的唯一实质缺陷 `G-01-01` 已通过 `LogWriter.writeDirect` 穿透 `bufio` 根治并补真实 `/dev/full` 集成测试；更正 `K-06-1` 技术理由并登记 `DEV-027`/`DEV-028`；同步规格 HD-1～HD-10 与补充说明；build/vet/`-race`（含 `/dev/full`）/前端 67 测+build/重建 `supd` 全绿 | [notes/2026-12-23.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-23.md) |
| 12-23 | **第四轮审计测试报告评估与全量收口（含前端专项 §5-4～§5-8）** | 修复 `A-07-1` 拒绝重启僵尸/fd/`managedPID` 泄漏、`E-05-01` `useExtensionRunLog` 节流与退避、`A-06-1` 保留日志文案、`E-03-01` `YAML.isSeq`、`E-EX-01` 单次扫描反转义、`E-03-02` `throw` 防假成功清表单、`E-04-04` schema 枚举/字段/`fileMatch`、`F-06-01` `<=` 判据及 `ci.yml` 动作版本；评估 `HD-7` 保留规格裁决；重构 4 项恒真测试并补齐 5 项 🟠（含 `A-03-EX-06` `buildExecContext` 接入守护）与前端单测；前端 72/72+build、重建 `./supd`、`vet`/`staticcheck` 0 警告、`-race` 与 16/16 包单测全绿 | [notes/2026-12-23.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-23.md) |
| 12-23 | **第六轮全面审计验收（只读）** | 三维度独立核验（门禁实跑 + overlay 探针 + 变异测试 + A/B 基线 + 真实实例 E2E）：门禁全绿（16/16 包、7 包 `-race` 0 竞态、前端 72/72+build 0 warning、A/B 54 yaml 判决一致）；🔴1/🟠22 全部实测生效（`F-07-01` 基线 495-499 vs 修复 1495-1499；`G-01-01` 保留 1000 行；`E-03-01`/`E-03-02`/`E-EX-01`/`E-04-04`/`E-06-01` 真实库复现）；变异测试 7 项守护有效。**新发现 1 项 🟠**：`RotatingLogWriter.Close()` 不写回 `diskBuffer`，「磁盘满→恢复→Close/静默」两条路径稳定丢 1000 行；**6 项 🟡 暂缓未登记偏差**（`O-01-001`/`O-03-001`/`I-03-001`/`L-03-001`/`F-07-02`/`M-04-001`）；`A-07-1` 持锁复检与 3 项前端断言缺守护；`D-05-01` 误报经复核成立。全程仓库零改动（130 项 md5 一致） | [notes/2026-12-23.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-23.md) |
| 12-23 | **第六轮审计验收报告评估与全量收口** | 逐项核实第六轮报告（澄清 `ci.yml` Actions 版本已在第四轮对齐）；根治 `RotatingLogWriter` `Close()`/静默恢复 `diskBuffer` 排空缺口并顺带消除 `rotate()` 丢回调与 `Close()` 锁内等 `flushDone` 潜在死锁；补 `A-07-1` 持锁复检双子测试与 `E-03-01`/`E-03-02`/`F-06-01` 前端 8 项断言；`deviations.md` 补登 `DEV-029`～`DEV-035`；`build-wolfi-rootfs.sh` 支持 `WOLFI_BASE_IMAGE` 覆盖；前端 80/80+build、重建 `./supd`、`vet`/`staticcheck` 0 警告、`-race` 与 16/16 包全量单测全绿 | [notes/2026-12-23.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-23.md) |
| 12-23 | **v0.3.6 发版：v0.3.5 六轮审计收口成果提交与 PATCH 发布** | 将 12-23 六轮审计全量修复（1🔴+22🟠+合理🟡/🔵、`RotatingLogWriter` `diskBuffer` 排空根治、`DEV-027`～`DEV-035` 偏差登记与回归测试）提交 `main` 并打 tag `v0.3.6` 推送 GitHub；发布前门禁：`go build/vet/staticcheck` 0 警告、16/16 包 `go test ./... -count=1` 全 PASS（2m16s）、前端 `tsc --strict` + 80/80 单测、`ldflags` 版本注入 `supd 0.3.6`、Skill 12 示例 `validate_dev.py` 0 err 0 warn | [notes/2026-12-23.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-23.md) |
| 12-24 | **v0.3.6 审计报告评审、全量修复收口与依赖升级** | 评审并修复 v0.3.6 基线审计全部 3🔴+20🟠 及大量 🟡/🔵；落地 R1（`RotatingLogWriter` 独占 `flushLoop` 根治 AB-BA 死锁）、R2（`shutdown` 补锁+超时必强杀）、R4（重启隔离 fail-closed+资源清理）、R3（`configUpdatedHook`+秒级保留期）；复审发现并收口 R-1～R-5（深拷贝、无锁覆写、CI `alpine:3.21`+`pnpm@11.29.1`、取消残留 supervisor、`url.Parse`）；升级 `chi/v5 v5.5.0`/`yaml/v4 v4.0.0`/`sqlite v1.64.0`/`vitest 4.1.12`；`staticcheck`/`govulncheck`/前端 80/80+build/`-race`/重建 `./supd` 全绿 | [notes/2026-12-24.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-24.md) |
| 12-24 | **v0.3.7 发布：三次深审漏项收口与正式发版** | 补齐服务级扩展 `run_reload.go`/`cron_provider.go` `IsEnabled()`、导入预览 `meta.yml` 及 `operation_registry.go`/`extension_handler.go` 统一写法；更新 `README.md`/`version-upgrade-guide.md`/`session-notes.md` 至 `v0.3.7`；提交 `main` 并打 tag `v0.3.7` 推送 GitHub | [notes/2026-12-24.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-24.md) |
| 12-24 | **v0.3.7 全量只读审计（v4.0 方案，18 类 107 项，含补漏）** | 删除全部过程文件仅留 `audit_plan.md`；62 项门禁全绿（16/16 包、7 包 -race 0 竞态、覆盖 64.3%、前端 80/80）；首版 5 包中断后按用户质疑**重跑三份缺口报告**（806/981/832 行）并强制增量落盘；逐条复现 **3🔴**（`D-04-01` 文件 API 删运行中服务整目录 / `R-01-01` `BuildRestartEngine(cfg,nil)` panic 杀死进程 / `G-01-EX-01` 日志双 writer 永久丢数据）**+ 18🟠**（补漏新增 `K-01` `depends_on` 与规格矛盾、`E-03-03` 表单静默删空参、`E-EX-03`/`E-06-01` 浅色对比度、`L-04` CLI 契约 0）；撤销 `F-06-01` 误报（亲核 `Settings.tsx:216` return 在两分支之外）、剔除 WP8 cron-CST 误报；归纳 **14 类结构性根因**（后端 10 + 前端 4）；脚本重算 **70.51 🟡**（🔴3/🟠18/🟡45/🔵31）；124 个 `文件:行号` 引用校验 0 越界；全程只读，受跟踪文件 0 改动 | [notes/2026-12-24.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-24.md) |
| 12-25 | **v0.3.7 审计修复方案（v3.3）实施、两轮对抗式深审与 4 切片彻底收口** | 完成 Phase 0→5 实施后经历两轮独立对抗式复审，按 4 个垂直切片彻底消除全部 12 项 🟠 High、14 项 🟡 Medium 与 6 项 🔵 Low（含热重载 SM 漏事件、正常 EOF 管道 FD 泄漏、`RunLogHub` 槽位泄漏、`RecordDeath` ms/s 单位、`OrphanGuard` 白名单失效、`mergeServiceYAMLAST` 零值拒单、`ShutdownCoordinator` 委托 `StopServiceLocked`、`file_gate` 删普通文件/TOCTOU、前端 `robfig/cron` 对齐/`G-03-02`/`F-04-01`/静态守卫）；补齐 FD/事件/关机/白名单/表单/静态规范不变量测试；全量门禁+Skill 12/12+`./supd` 真机 E2E 全部 PASS | [notes/2026-12-25.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-25.md) |
| 12-26 | **R4 审计 16 项（2🔴/6🟠/6🟡/2🔵）全量深彻修复 + 跨层契约/中途取消/R2 复审** | Phase 0 逐条亲自核实 R4 全部 16 项均属实；修复 2🔴（`/api/files` 422 `FileWriteResponse` 契约跨层断裂→新增 `file-validation.ts`+`apiPutFile`+4 入口接入行内标红；`StorageGuard` 中途取消仍提交残缺扫描→`ctx.Err()` 提交前守卫+取消不落盘+全仓透传 ctx）+6🟠（`Bootstrap.Cleanup` 经 `Runtime.CloseAllLoggers` 关日志器、`ForceStopService` 锁序、`startServiceLocked` 拒 stopping/检查 ok/回滚、`OrphanGuard` `lastServicePolicy` 无条件刷新、`file_gate` 补 `env.yaml`/`ExtensionDirs`/`moveDst`、新增 `identity-validation.ts` 统一 4 表单、原子构建 `verify-embed`）+6🟡（CloseLogger 去双重超时、`AcquireWithConfig` 消 TOCTOU、`cli/validate` 对齐 discovery/skip `.bak`/Abs、TaskToast `failed`、danger 文本色清零+静态守卫）+🔵；自查追加 `groups>0` 后端对齐、422 status 门限、validate 缺 manifest 报错、`EnvParamsDrawer` 漏网；新增 5 Go 测试文件+2 前端契约测试（变异测试验证 2 项守卫）；全量 17/17 包、116/116 前端、staticcheck 0、-race 0、内嵌哈希一致 | [notes/2026-12-26.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-26.md) |
| 12-26 | **R5 质量评审 + 三轮独立对抗审计-修复闭环（0🔴/0🟠收敛）** | 评审 R4 检出 2🟠/5🟡/2🔵 并完成 3 轮全新独立只读对抗审计-修复循环（R1 5🟠→R2 1🟠→R3 **0🔴/0🟠**）：`file_gate` 抽 `matchGlobalExtensionPath`（`safeResolve`+最长前缀+祖先保护+去 `switch` 遮蔽）；`cli/validate` 删除复制实现改复用 `watch.ResolveEntryDir`/`IsBackupDir`/`IsPreservedDataOnlyDir`；`ForceStopService` 按 `*core.Process` `sync.Map` 去重并把 `StateStopping->StateDown` 收进 `cur==targetProc` 守卫；`ExtensionDetail` 提升 `configVisualDraft`/`configEditMode` 根治切 UID 弹回/吞逗号/切 Tab 丢草稿与保存闪烁；`ServiceForm` 补 `errors.group`/`errors.groups` 渲染与 `parseOptionalID`/`parseGroups`；启用 `.test.tsx` 增 jsdom 交互回归测试；最终 `verify-embed`（`index-CxAI1C9y.js`）/`vet`/`staticcheck`/`-race`/118 前端测试全绿 | [notes/2026-12-26.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-26.md) |
| 12-27 | **v0.3.8 审计修复全量收口 + 守卫清零 + 规范与审计方案精简** | 评估治理层修改并补齐守卫漏检与路径错；分 4 批彻底修复全部 1🔴+3🟠+18🟡+4 高价值🔵（`EnvTab` 404-only+禁保存+`key`重挂载、`include_recent=true`、进程启动哨兵含 Linux ForkExec workdir 区分、`CapabilitiesFor`+非 root 警告+Dockerfile `USER root`、`autostart` SSOT、`errOrphanAlreadyKilling`、删 `Executor.runResults` 双轨、slog 结构化、CLI Args、3 项边界/pivot_root E2E 测试、`ForceStopConfirmDialog`、`TaskToast`/`GlobalSearch`/9 处三态与分页）；清理并强化双 CI 守卫（豁免清零）；精简 `AGENTS.md`/`audit_plan.md`；Go 17/17 包、`unshare -rm`、前端 19/19（123/123）、`verify-embed`（`index-CcAruTEd.js`）全绿 | [notes/2026-12-27.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-27.md) |
| 12-28 | **v0.3.8 全量只读审计（63.84 🟡 阻塞发布）+ 报告评估与根因/重构分析** | 先删历史 `tmp/audit/` 仅留 `audit_plan.md`；Phase 0 门禁全绿（build/vet/staticcheck 0 警告、17/17 包、`-race -count=3` 0 竞态、覆盖 64.6%、隔离 5/5、前端 123/123、106 路由/26 码）；Phase 1 WP1~WP5 omp 并发≤5 + WP6~WP8 主审直查；Phase 2 **主审独立 E1 复现 8 项**（B-03-01 `-race` / H-06-01 `unshare -rm` 嵌套挂载 / A-15-01 symlink 配额 / A-06-1 崩溃自愈 apply pending / A-06-4 删 service.yaml 静默停服 / A-08-5 防抖饥饿对照 / A-05-01 重试计数 1-2-3-0 / C-02-01 stopping 中 start 阻塞 7s 后 202）+ 自我证伪 3 项；Phase 3 脚本计分 **63.84（🔴3/🟠10/🟡51/🔵45=109 项）**，A/B/H 熔断封顶；三个 🔴 = 指针别名 Data Race、`:ro` 嵌套子挂载可写、扫描失败当 0 落盘致配额失效；Phase 4 报告 429 行 + 自洽门禁 5/5 PASS + 26 引用 0 越界；**评估文档**复核结论真实、相关性实测严格归链仅 **18/109=16.5%**（草稿曾高估 60% 已修正）、真根因为「生命周期 3 套实现（`.Transition()` 39 处仅 8 处门控）+ 失败/空类型不可区分」、重构仅覆盖 **8/109=7.3%**（3🔴 各 1~2 行可止血，P0→P3 约 6~7 天，P1/P2 前须先补回归测试）；全程只读（`git status` 61 项 md5 一致），并先推送 `832eac9` | [notes/2026-12-28.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-28.md) |
| 12-28 | **本轮审计修复质量全面评估（52.34 🟠 不可发布）** | 对象 `42deac0`/`a338f1a`/`b61048c`（56 文件） vs 基线 `2b79ffb`；逐项读码 109 项 + 17 项 E1 实测 + 4 项变异测试 + A/B 双 worktree 对照。**3 个 🔴 止血修复全部实测生效**（`B-03-01` `-race` 零竞态、`H-06-01` `unshare -rm` 嵌套子挂载 RO、`A-15-01` 不覆零不落盘）；但**新增 3 🟠 回归**（`R-N1` 非 root 隔离扩展无法启动、`R-N2` dry_run 丢 TempEnv/4 层 env、`R-N4` tracker 永久泄漏，前两项 A/B 证实基线 PASS→当前 FAIL）+ `R-N3`🟡（`A-03-02` 白名单 4 个规格外值）+ 3 项 🔵；**42 项未落地**（B12 全批 15 项 diff=0、`A-08-2` 全仓 0 处、12 项暂缓未登记台账）；已落地 57 项中仅 7 项有守护（方案点名 7 用例全缺，`A-05-01` 变异回滚仍 PASS）。门禁全绿但未暴露缺陷。产物 `tmp/audit/修复质量审计报告-2026-12-28.md` + `results/fix_quality_rescore.py`；工作区全程干净 | [notes/2026-12-28.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-28.md) |
| 12-28 | **v0.4.0 发布：回归收口 + 真实运行 E2E + Chrome 159 UI 13/13 实测全绿** | 完成 `R-N1`～`R-N7`、B10～B13 剩余项与 `concurrency.go` TOCTOU 收口，补 8 回归测试与 `DEV-039`；`2b79ffb` 基线 68 文件逐行核验 3🔴/9🟠 彻底修复；`go vet`/`staticcheck`/17 包单测/`extension -race`/前端 `tsc`+19 文件 Vitest+`build`+`verify-embed` 全绿；隔离 E2E（C-02-01/A-15-01/R-N2/R-N3/A-03-04/A-06-1/A-06-4/A-08-5/D-06-01~03/R-N7/notify/穿越）与真实 Chrome 159 CDP 13/13 UI 实测全绿；升级至 `v0.4.0` | [notes/2026-12-28.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-28.md) |
| 12-29 | **主文档外记录全面清零 + C-01～C-09 / E-01～E-08 全量收口** | 合并 `K-03-1` 至 `v1.7` §2.5.3，清空 `blockers.md`/`deviations.md` 并删除临时清理清单；逐项实施并静态审计+动态验证全部 17 项代码待办（显式 `0` 校验统一、YAML AST 无损写回、孤儿治理补发事件与内核存活时长、隔离扩展 MountNS 注册、隔离引擎单测覆盖 9.6%→45.7%、`sys rm` 联动、`validate` 列出文件清单、`runtime` 别名校验、删两处死代码、隐藏目录跳过统一、发现期 WARN 去重、`serialize` 全路径 `pending` 登记、`runtimeWarnDedup` 分桶、fallback `MemoryMetric: "rss"`） | [notes/2026-12-29.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-29.md) |
| 12-29 | **两项 🔴 缺陷评估与彻底修复（D-07-01 / F-01-01）** | 对照源码核验修复方案并补检 `testBuildMeta` 夹具缺口；后端 `handleUpdateExtension`/`handleUpdateServiceExtension` 与 `CoreExtensionProvider.UpdateExtension` Sink 落地 Fail-Closed 防线（404 优先于 422、清零 `ParseError`、保留 `ExtensionInfo.EnvPath` 原语义）；前端全量收敛 `lib/extension-scope.ts` SSOT（含 `App`/`BottomDrawer`/`CronTasks`/`Extensions`/`ExtensionTasks`/`Operations`），修复 `EnvTab` 跨作用域串写与列表缓存失效、`EnvParamsDrawer` M3 吞错与加载中切路径竞态，并固化 M1 棘轮守卫；后端 17/17 包+`-race`+`staticcheck` 与前端 21 文件 135/135+`verify-embed` 全绿 | [notes/2026-12-29.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-29.md) |
| 12-29 | **Batch 1.1（A-10-01 + C-05-01）评估与先红后绿修复** | `store.isExpectedBusinessError` 统一豁免 `errRunNotFound`/`ErrTopicNotFound` 且 `writer.execute` 保证状态提交 happens-before `c.result <- err`；同步修正 `TestNotifStoreErrorField`/`TestStoreErrorField` 反向固化夹具改用非法 `level` 触发 SQLite `CHECK` 错误；`dispatcher` 抽 `extensionEventTypeForState`（`TaskKilled`→`extension_canceled`、未知态 Fail-Closed→`extension_failed`）与 `buildExtensionTerminalEvent`（补 `TaskKilled` `payload.error`）并同步 Skill `02_extension_spec.md`；先红后绿验证，4 包 `-race`/`staticcheck`/`go build`/`go vet`/全量 17/17 包单测全绿 | [notes/2026-12-29.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-29.md) |
| 12-29 | **Batch 1.2（H-06-01：虚拟系统 rootfs Fail-Closed 终审收敛）** | `config/system.go` 新增 `ErrInvalidRootFS`/`checkAncestorSymlinks`/`ValidateRootFSPath`（精确禁 `/`、`/etc` 保留 `/etc/supd`，前缀禁 `/proc`、`/sys`、`/dev` 子树，全祖先与断链/循环/非目录 Fail-Closed），`ValidateRootFSSymlink` 复用同一 SSOT；`nsenter.setupVirtualSystemRoot` 终审落点及 `extension/executor`、`core/launcher`（含缓存快照 TOCTOU 防护且不改共享指针）、`cli/sys`（`shell`/`clone`/`import`）、`watch/discovery`、`cli/validate` 全面对齐并同步 Skill `04_online_dev_guide.md`；先红 6/6 后绿，7 包 `-race`/`staticcheck`/`unshare -rm` 隔离 E2E/17 包全量单测/Skill 12 示例全绿 | [notes/2026-12-29.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-29.md) |
| 12-29 | **Batch 2.1（A-03-01 + G-06-01 + A-11-01：虚拟系统隔离双视图一致性）** | 严控 5 生产文件：`extension/run_as.go` 抽 `EffectiveRunAsSpec` 与 `resolveIsolatedCredentialSpec`（虚拟系统 User 模式延迟至 `pivot_root` 后解析、非 root 切 uid/gid/groups 统一宽松告警降级、纯 `mounts` 透传 spec 修复 `uid=0,gid!=0` 被 `IsEmpty()` 吞掉、守住 R-N1）；`core/workdir.go` 新增 `ResolveHostWorkdir` 显式隔离宿主机视图并由 `resource_handler.go` 收敛单一 `fillServiceDiskStats`（补 `Bsize>0` 与防下溢）；`nsenter/enter_linux.go` 先 `dedupEnvLastWins` 再 last-wins `resolveExecBinary`；同步 Skill `02_extension_spec.md`；先红 4/4、3/3 变异反证（含 `/proc` 碰撞强化）、4 包 `-race`/`unshare -rm`（含 `CGO_ENABLED=0`）/`staticcheck`/17 包单测/Skill 12 示例全绿 | [notes/2026-12-29.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-29.md) |
| 12-29 | **Batch 2.2（A-06-01 + A-06-02 + A-08-01：热重载分类、待生效代次并发一致性与外部目录 fsnotify 监控）** | `config/extension.go` 建立 `ExtensionMetaFileNames`/`IsExtensionMetaFileName` SSOT，修复 `reload_classifier.go` `meta.yml` 失分类与同级 `env.yaml` 误判，并同层扫荡补齐 `extension_handler.go` 导入预览与 `cli/import.go` 归档嗅探；`watch/discovery.go`+`reload.go`+`cli/run_reload.go`+`api/service_operator.go` 落地 `PendingChange.Seq` 快照绑定与 `ClearPendingChangesIfOlderThan`（含 `MutateSystems`/`refreshDiscoveryMeta` COW 透传）；`watch/watcher.go` 抽取 `matchWatchRoot`/`shouldWatchExtRootDir`/`shouldSkipExtRootDir` 统一启动与运行期外部目录监控；先红 5/5、3/3 变异反证、5 包 `-race`/`staticcheck`/17 包单测/Skill 12 示例全绿 | [notes/2026-12-29.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-29.md) |
| 12-29 | **Batch 2.3（A-05-01 + A-14-01 + 🔵 A-14-EX-01：定时扩展重试链 `schedule` 隔离与孤儿治理关机取消）** | `extension/trigger_cron.go`+`cron_scheduler.go` 抽 `cronRetryKey`、`retryGen` 世代防复活（含首次 `jobFunc` 绑定 `jobGen`）与单锁 `handleResultForSchedule`，`executeRetry` 透传 `schedule`/`expectedGen` 并移除 `TaskSuccess` 过滤（严格 `max_retries` 次 + 成功后归零 + 多 schedule 隔离），`UnregisterSchedule` 全清 `@schedule` 键；`guard/orphan_guard.go` `Start` 派生 `runCtx/runCancel` 由 `Stop()` 主动取消并贯通 `runBurstScan`，`orphan_reap.go` `enforcePolicies` 切用 `killSingleOrphanTreeCtx`、`ShutdownSweep` 预留 500ms `killMargin` 并由 `executeBatchKillCtx` 有限并发（最多 8 worker）防止多孤儿串行耗尽预算，新增 `KillByRequestContext` 并全仓删除旧无 `ctx` 包装；先红 5/5、3/3 变异反证、`guard -race -count=5`/3 包 `-race`/`staticcheck`/17 包全量单测/Skill 12 示例全绿 | [notes/2026-12-29.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-29.md) |
| 12-29 | **Batch 3.1（`B-01-01`：进程归属原语 + Readiness 失败两段式无阻塞清理）** | 严控 6 生产文件：`process_manager.go` 新增 `UnregisterIfMatch`（叶子锁内删 PID 文件防竞态）与 `GetAlive`；`runtime.go` 新增 `DetachLogger`/`RegisterCancelFunc`/`DeleteCancelFuncIfMatch`；`lifecycle.go` 新增 `CompleteReadinessGuarded`（短锁归属校验+锁外回调）；`supervisor.go` 补 `ctx.Err() != nil` 提前退出与 `handleProcessExit` `ctx.Err() == nil` 守卫；`bootstrap.go` `startService` 在 `checkReadiness` 前释锁消除自死锁并重写两段式 `cleanupFailedReadiness`；`service_operator.go` 保留 `cancelFuncs` 兼容测试并增 `cancelTokens`、删除 `setCancelFunc`/`deleteCancelFuncOnly`、4 处无锁盲删全收口至两段式 `cleanupFailedReadiness`；先红 3/3、变异反证 2/2、`core`/`api` `-race -count=3` 0 竞态、`staticcheck` 0 警告、全仓 17/17 包单测全绿 | [notes/2026-12-29.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-29.md) |
| 12-29 | **Batch 3.2（`B-01-02` + `B-EX-01` + `A-07-01`：Supervisor 终态/退避注销与 `OrphanGuard` 活进程视图）** | `process_manager.go` 新增 `ActivePID` 并加固 `HasPID` 跳过已退进程；`supervisor.go` 全仓升级 `UnregisterProcess(name, proc) bool` + 新增 `DetachLogger`、`cleanupTerminalExit`（两段式终态清理）、`cleanupBeforeBackoff`（退避前注销+锁外关日志，含极简桩快路径）及非阻塞 `panic recover`；`bootstrap.go`/`runtime.go`/`state_provider.go` 3 处 `SetPIDProvider` 全切 `ActivePID`（收口 `B-EX-01`）；`runtime.go:StopServiceLocked` 删无活进程 `pre_stop` 并清理 `staleProc`（闭合 `A-07-01`）；`service_operator.go` 抽 `stopWithoutAliveProcessLocked`（防窄窗口卡死 `StateUp`）并修 `rebuildLogger` 优先读最新 `Discovery` 防止 `logging.enabled:false` 回弹；`cli/run.go` 抽 `buildGuardServices` 过滤非活跃态/已退进程 + `OnPreStop` 改 `GetAlive`；`orphan_guard.go`/`orphan_reap.go` 落地 `isServiceMetaActive` 终审 sink；先红 5/5、变异反证 2/2、4 包 `-race -count=3` 0 竞态、`staticcheck` 0 警告、全仓 17/17 包全绿 | [notes/2026-12-29.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-29.md) |
| 12-30 | **Batch 4.1（前端收口：`E-03-01` + `E-09-02` + `E-EX-01` + `E-09-01`）与 v0.4.1 发版** | 新建单一事实源 `ConcurrencySelect`（1..3600 正整数校验、不回弹 5、保留上次合法秒数）并收敛 `ExtensionDetail`/`Extensions`/`ServiceDetail` 3 处扩展并发表单（含 `ServiceDetail` 弹窗单测）；新建共享 `StopAllConfirmDialog`（遮罩不关闭、`isPending` 禁 Esc）收敛 `Services`/`QuickActions`，同步将 `ServiceDetail` 强杀弹窗收敛至 `ForceStopConfirmDialog`（对齐遮罩不关闭）并彻底收紧 `audit-guards.test.ts` M2 守卫（花括号+注释解析、覆盖带参箭头/防冒泡/方法引用，0 豁免）；重构 `Events.tsx` 为 `sleepAbortable`+`retryTick`+`hasReceivedFirstBatchRef` 并补齐暂停态「立即重试」恢复 `isStreaming`；导出 `OverviewTab` 补齐三层端到端作用域测试并通过变异反证；清理未跟踪 `core.4523`；`tsc --strict` 0 错、前端 26/26（153/153）、`make build verify-embed`（`index-DgMtSi8r.js`）、`vet`/`staticcheck`、`unshare -rm TestIsolation` 5/5 及全仓 17/17 包 `-race` 全绿；升级并发布 `v0.4.1` 推送 GitHub | [notes/2026-12-29.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-29.md) |
| 12-30 | **Batch Y1.1（`B-05-01` + `C-04-01` + `A-10-02` + `A-EX-01` + `A-13-01`）评估与先红后绿修复** | 严控 7 生产文件：`ActionTracker.applyDebounce`/`executeDebouncePending` 改 `*debouncePendingInfo` 指针归属+`parentCtx` 绑定+`defer cancel()`，运行中取消等待 `<-resultCh` 真实终态并根除同 `runID` 死锁与旧定时器跨代误吞；`NotifyChecker.WriterFd`/`CloseWriter` 补 `n.mu` 对称锁；`TryAppendToOperationTopic` 迟到丢弃改返 `errLateNotificationDropped` 并纳入 `isExpectedBusinessError`（零 `GlobalSeq` 误推/零唤醒/不误清 `store_unavailable` 且正常写入严格保序）；`OperationRegistry.cloneOperationInfo` 全切片 `slices.Clone` 切断 `r.globals` 别名污染；清理 `run.go:408` 重复 `BumpNoFileLimit` 与 `shutdown.go:422` 过期注释；补 4 文件 TDD 回归测试（含单 writer 屏障），先红 4/4 后绿、定向多轮 `-race`、`build`/`vet`/`staticcheck`、6 包 `-race` 与全仓 17/17 包单测全绿 | [notes/2026-12-30.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-30.md) |
| 12-30 | **Batch Y1.2（`H-03-01` + `H-07-EX-01` + `H-01-01` + `G-06-EX-01`）评估与先红后绿修复** | 严控 8 生产文件：`archive.resolvePathInRootFS` 重写为逐分量 `os.Lstat` 沙箱解析（阻断中间软链穿透宿主机、相对逃逸、环路及目录/FIFO）并加 `64KB` 读取上限与 `f.Stat()` 复验；`ConfigSettingsProvider` 新增 `notifyMu` 串行广播最新快照 + 单锁原子 `MutateOrphanIgnoreCommands`、`Server` 拆 `onSettingsCommitted` 跳过回写防并发倒退、`OrphanGuard` 拷贝 `IgnoreCommands` 切片、`cli/run.go` 切用单锁方法；`config.SafeParseNode` 导出并收口 `service_yaml_merge`/`settings_provider` 裸 `yaml.Unmarshal`；`handleServiceResources` 热路径切用 `guard.PopulateMemoryStats`；审计复核补齐 `cloneConfig`/`GetSettings`/`GetDefaults` `*bool`/`*int` 深拷贝根除 `Y12-AUD-01` 污染与 `DATA RACE`；先红后绿，多轮定向 `-race`、`build`/`vet`/`staticcheck ./...`、5 包 `-race` 与全仓 17/17 包全绿 | [notes/2026-12-30.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-30.md) |
| 12-30 | **Batch Y1.3（`G-01-01` + `D-EX-01` + `C-02-01`）评估与先红后绿修复** | 严控 7 生产文件：`logging.SearchParams.LineFilter` 与 `FileLogProvider.SearchServiceLogsFiltered` 将日志搜索时间窗口过滤下沉至流式扫描（不改 `LogProvider` 接口，经包内可选接口 `filteredLogSearchProvider` 接入并保留 Mock 回退，抽取 `extractLogLineTimestamp`/`matchesLogTimeRange` 单一事实源并支持 `RFC3339Nano`）；`static.go` 与 `middleware.go` 共用 `isAPIRoutePath`（`stdpath.Clean` 匹配 `/api` 与 `/api/*`，不误伤 `/api-docs`），`SetupStaticFiles` 拦截未知 API 返回共享 `writeNotFoundJSON`（404+`INVALID_REQUEST`）且 `DynamicAuthMiddleware` 同步拦截 `/api` 与 `//api/*` 认证绕过；修正 `errors.MsgRunNotFound` 为 `GET /api/extensions/runs`；先红后绿，多轮定向 `-race`、`build`/`vet`/`staticcheck ./...`、4 包 `-race` 与全仓 17/17 包全绿 | [notes/2026-12-30.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-30.md) |
| 12-30 | **Batch Y2.1 + Y2.2（热重载边界/去重 + 多入口校验对称性）评估与先红后绿修复（含审计复核 1🟡+2🔵 收口）** | 16 生产文件 + 11 测试文件全量收口 6 项 🟡 + 审计复核 `Y21-AUD-01`/`Y22-AUD-01`/`Y21-AUD-02`：`Discovery` 缺失依赖告警升为按 `filepath.Clean(baseDir)` 分桶进程级 `depWarnDedup`（锁外排序打日志、空桶回收）；`reload_classifier` 四类 `classify*Change` 补齐 `nil` 守卫、`PreserveOldConfigOnError` 补齐全局/服务级扩展仅删 `meta.yaml`/`meta.yml` 回填（值拷贝防污染 `oldResult`）、`CoreExtensionProvider.extEntryToInfo` 补齐保留旧 `Meta` 时暴露脱敏 `ParseError` 到 `ConfigErrors`（与服务/虚拟系统对称）并校准 `TestClassifyExtensionChange_NilMeta_R06Regression` 场景 3；`ValidateAll` 三阶段重排根治 `alias_cycle` 反复刷屏并对齐 `detectAliasCycles` 纯标记；`ClassifyRuntimeUpload` + `looksLikeSharedObjectName` 拦截 ELF `.so`/`.so.*`（保 `legit.so` shebang），`UploadRuntime`/`handleUploadRuntime` 前置 `ValidateRuntimeAlias` 且校验全过再建 `runtimes/`；`validateEnvKeyValue` 共享校验、虚拟系统名全仓 6 处收口 `<=64` 字符上限（含 `runSysShell`，保留 `DeleteSystem`/`runSysRm` 清理能力）与 `Discovery.validateSystemReferences` 补检扩展引用及 `se==nil` 防护；`validateOptionalEnvFile` 收口服务/扩展导入导出 `env.yaml` 校验并彻底脱敏 `stagingDir`；先红 12/12 后绿、`config`/`watch`/`cli`/`api` 4 包全量 3 轮 `-race`、`build`/`vet`/`staticcheck ./...` 与全仓 17/17 包全绿 | [notes/2026-12-30.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-30.md) |
| 12-30 | **Batch Y2.3（`D-06-01`：26 个 JSON 端点请求体限流与 413 映射单一事实源收敛）** | 10 生产文件 + 3 测试文件：`errors.go` 新增单一事实源 `decodeJSONBodyLimit`/`readLimitedBody`/`decodeJSONBodyWithRawLimit`（先判 `*http.MaxBytesError` 返 413 `FILE_TOO_LARGE` 再判 `io.EOF` 防超限纯空白误判空体）并彻底删除旧 `decodeJSONBody`/`decodeJSONBodyWithRaw`/`decodeGuardBody`；全仓 26 个 JSON 端点全部收敛、消除全部双层 `MaxBytesReader`，同步根治 `POST /api/files` 1MB 隐形截断 Bug（恢复至 `s.maxUploadBytes()`）；校准 `settings_handler_coverage_test.go` 旧 400 断言，新增 `body_limit_test.go` 全矩阵回归与 AST 棘轮 `TestAuditGuard_NoRawRequestBodyJSONDecode`（0 豁免）；先红后绿、`build`/`vet`/`staticcheck ./...`、`internal/api` 3 轮 `-race`（81.9s）与全仓 17/17 包全绿 | [notes/2026-12-30.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-30.md) |
| 12-30 | **Batch Y3.1（`F-07-01` + `F-07-EX-01` + `F-07-02`：CLI ↔ API 跨端契约对称与导入预览作用域收口）** | 6 生产文件 + 5 测试文件 + Skill 同步：`handleImportExtension` 支持 `service` 校验/作用域查重/回填且全局预览限定 `existing.Service == ""`（保留 `ValidateExtension` 兼容 WebUI 流程），同模式对齐 `handleImportService` 服务包内嵌扩展按 `resp.ServiceName` 作用域查重；`handleStopAllServices` 按 7 态白名单跳过 `down`/`failed`/`pending` 并返回 `skipped`，`supd stop --all` 收敛直调 `POST /api/services/stop`；`supd import` 双阶段透传 `service` 并补 `-s` 短标志，`supd export --extension` 补 `-s/--service` 并拦截非 `--extension` 误用；补齐真实 `CoreExtensionProvider` 端到端契约测试与 4 处既有 stop 测试改造；先红后绿、`build`/`vet`/`staticcheck ./...`、`api`/`cli` `-race`、前端 26/26（153 测）、Skill 12 示例与全仓 17/17 包全绿 | [notes/2026-12-30.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-30.md) |
| 12-30 | **Batch Y3.2（`P-01-01` + `P-02-01` + `P-02-02` + `P-02-03`：CLI 离线校验顺序、文案与退出码打磨 / Stage 3 收尾）** | 纯 `internal/cli` 7 生产文件 + 3 测试文件 + Skill 同步：`runTokenVerify` 前置空 token 拦截并补齐全仓 20 个 HTTP API 子命令唯一遗漏的 `CheckSupdRunning()`；同步 `initCmd.Long`/`Example`（`/etc/supd`、空 `services/`/`extensions/`）与 `createDefaultConfig` token 提示（`supd token show --reveal`）；`ext (list/show/run)`、`export`、`logs`、`import` 本地参数/输出格式/文件与非目录校验全量前置于 `CheckSupdRunning()`，`parseDuration` 改用 `strconv.Atoi` + `maxDurationDays` 拒绝 `<= 0`/畸形 `*d`/溢出；`runOrphansKill` 单 PID 未命中或失败收口返回非 0 错误（保并发跳过与 `orphans clean` 幂等）；先红后绿、`cli` `-race` & `-shuffle=on`、`build`/`vet`/`staticcheck ./...`、Skill 12 示例与 Stage 3 全仓 17/17 包 `-race`（2m25s）全绿 | [notes/2026-12-30.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-30.md) |
| 12-30 | **Batch Y4.1（`F-06-01` + `E-03-03` + `K-04-01` 前端防线：Settings 与 Systems 表单/锚点/文案/401 收口 + 复审 2 中等/3 轻微闭环）** | 严控 3 生产文件 + 2 新建测试文件：`Settings.tsx` 导出与 DOM 1:1 对齐的 `SETTINGS_SECTIONS`、补齐 13 区块 `id`、`useLocation()` Hash 滚动、防无滚动条误判触底高亮与 `programmaticScrollRef` 贴底防覆盖锁（`wheel`/`pointerdown`/`touchstart` 即时解锁）、对齐 `confirm_seconds=3`/`log_max_files=5`/`max_backoff_ms min=1` 及 `ignore_commands` 精确进程名文案、24 处数值输入收口 `numericDrafts` 非回弹（分离 `NaN` 空串展示防并发分裂）、不透明可关闭粘性错误条、无上限提示语病修正，并升级 `validateSettingsBeforeSave` 覆全 8 项通用正数禁 0（`K-04-01`）与守护/重启上下界；`TokenManager.tsx` 同步热重载生效文案；`Systems.tsx` 导出 `parseXhrErrorMessage` 复用 `ApiException`（含空体 401）、XHR 401 触发 `logout()` 且卸载主动 `abort()`，同层收敛 `EditVirtualSystemDrawer` `tmpfs_size_mb` 字符串草稿（含 `0→512` 对齐 `EffectiveTmpfsSizeMB()`）与 `16..65536` 校验；先红 11+5 全命中后绿，`tsc --strict`/`tsc -b` 0 错、Vitest 28/28（168/168）、`pnpm build` + `make build verify-embed`（`index-EraqkmQn.js`）与 `go vet` 全绿 | [notes/2026-12-30.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-30.md) |
| 12-30 | **Batch Y4.2（`J-03-01` + `F-04-01` + `E-02-01`：扩展日志弹窗收敛、状态统一映射与双 Toast 清理）** | 新建共享组件 `ExtensionLogDialog.tsx` 并精简 4 个既有文件：`Extensions.tsx` 与 `ServiceDetail.tsx` 两套扩展运行日志弹窗收敛为单一组件（补齐 `isError` 重试态、`formatRunTime` 安全格式化、同级 `<Dialog>` 二次确认零 `window.confirm`、`useEscapeKey(!confirmAction, onClose)` 分层关闭、`showDetailLink` 经 `getExtensionDetailPath` 构造与全量 `silent=true`，清理死代码 `ExtRunHistory`/`apiDelete`/`Eraser` 等）；`Extensions.tsx` 与 `ServiceDetail.tsx` `last_status` 全量切用 `getTaskStatusMeta()`；`api-client.ts` 6 个具名写函数与 `ExtensionDetail.tsx:1784` 补传 `silent=true` 根除双 toast 与后台标已读误弹窗；先红 8 断言全命中后绿，`tsc --strict`/`tsc -b` 0 错、Vitest 30/30（183/183）、`pnpm build` + `make build verify-embed`（`index-C2lXUZjG.js`）与 `go vet` 全绿 | [notes/2026-12-30.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-30.md) |
| 12-30 | **Batch Y4.3（`E-03-02` + `E-09-04`：高危确认弹窗统一、原生 `window.confirm` 清零与棘轮锁定）** | 严控 6 生产文件 + 守卫：`Operations.tsx` 移除卡片内联重复确认并收敛 3 处确认框至 `<Dialog>`（`confirmingOp` 快照、非法 JSON 先关窗再 `toast.error`、补 `deletingExec`/`clearingExecs` 并发锁，保持 `buildParams` M3 计数为 1）；`Settings.tsx`（`RuntimeSettings`）、`EditorTabs.tsx`（`pendingRollback` 快照防切标签串写）、`ProcessTree.tsx` 清零全仓最后 3 处 `window.confirm()`；`Notifications.tsx`（2 处+`deletingTopic`/`clearingAll` 并发锁）与 `Files.tsx`（删除确认）统一升级为 `<Dialog>`；`audit-guards.test.ts` 新增剥离注释与静态字符串的零原生 `confirm`/`alert`/`prompt` 棘轮守卫（0 豁免）；先红 7 文件 10 断言全命中后绿，`tsc --strict`/`tsc -b` 0 错、Vitest 35/35（194/194）、`pnpm build` + `make build verify-embed`（`index-CrEW8T2y.js`）与 `go vet` 全绿 | [notes/2026-12-30.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-30.md) |
| 12-30 | **Batch Y4.4（`E-01-01` + `G-03-01` + `I-02-01` + `E-06-01`：子查询 `isError` 补齐、重载缓存失效与主题语义收口 + 复审闭环 / Stage 4 收尾）** | 16 生产文件 + 8 测试/守卫文件收口 Stage 4 最终批次：`ServiceDetail.tsx`（`yamlContent` 加载/错误态禁编辑禁校验禁保存+Sink 防线、`yamlLoadPending` 收紧至 `!yamlError && !configInitialized` 根治 `ServiceForm` 1 帧提前空挂载、`historyData`/`deathsData` 独立错误态）、`ProcessTree.tsx`、`CronTasks.tsx`（`CronRunLogDialog`）与 `EditorTabs.tsx`（`versions`）全部补齐 `silent=true`、`isError` 横幅、`refetch` 重试及 `disabled={*Fetching}` 防连点；`query-keys.ts` 扩展 20 项 `QUERY_KEYS` 并导出 `RELOAD_INVALIDATION_KEYS`（25 前缀，含磁盘配置/文件树快照）与 `invalidateAfterReload`，统一 `Settings.tsx` `ReloadConfigButton` 与 `QuickActions.tsx` `rescanMutation` 热重载失效并全量绑定全部 20 项常量至外部消费组件，删除 `i18n.ts` 死键 `t.extension.run`；`MountListEditor.tsx`（`--color-accent-warning`/`--color-text-inverse`）与 `ProcessTree.tsx`（`--color-border-warning`）清零非 `dark:` 硬编码调色板类；`contrast.test.ts` 补齐深/浅 WCAG AA 校验与双向棘轮调色板守卫，`query-keys.test.ts` 锁定无死键与重载失效；先红后绿，`tsc --strict`/`tsc -b` 0 错、Vitest 39/39（207/207）、`make all`（`index-BZiqh3TM.js`）、`go vet` 与 17/17 Go 包 `go test ./... -count=1` 全绿 | [notes/2026-12-30.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-30.md) |
| 12-30 | **Batch Y5.1（`G-05-01` + `L-01-01`：核心低覆盖路径定向补测 / Stage 5 第 1 批）** | 严守 0 生产代码改动，新增/扩充 4 个测试文件：`dependency_coordinator_test.go`（`UpdateGraph`/`SetOnServiceDependable`/端到端联动与 `-race` 并发，均达 `100.0%`）；`import_handler_test.go`（`executeImportTransaction` symlink 保留/损坏与穿越回滚、`RecoverInterruptedImports` 服务级扩展+损坏 marker、`handleImportConfirm` 409/201+`SetReloadCallback`+warning/422 严格校验/400/413、`handleExportService`+`/export-profiles`，`handleImportConfirm` 达 `95.2%`）；新建 `orphan_attribution_test.go`（`sleep` 直启+`waitProcExecReady` 根治 Linux `forkExec`×`/proc/environ` 竞态，四维溯源含 `cwd`/`exe` + 僵尸态 `Z` 拒绝，`attributeOrphanLocked` `89.7%`、验证与辅助函数全 `100%`）；`cli/contract_test.go`（对接真实 `api.NewServer`+`OrphanGuard(Mode:"disabled")` 的 `list`/`kill`/`clean` 契约、非 TTY `--all` 门禁与表格截断/报错渲染，`runOrphansList` `97.2%`、`runOrphansKill` `94.4%`）；50 轮 guard `-race` 压测、4 包全量 `-race`+覆盖率门禁及 `build`/`vet` 全绿 | [notes/2026-12-30.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-30.md) |
| 12-30 | **Batch Y5.2（CI 工作流、构建脚本、规格同步与仓库卫生 / Stage 5 最终收尾）** | 0 生产业务代码改动，收口 6 项交付卫生项：`release.yml` 与 `README.md` 全面清理旧 `USER supd` / 冗余 `--user 0:0`（同模式补齐 `README` 额外 3 处）并升 `Node.js 24+`；`release.yml` 与 `build-push.yml` 补顶层 `permissions: { contents: read }` 并引入 `ALPINE_VERSION: "3.21"` / `ALPINE_CACHE_TAG: "alpine321"` 消除 `alpine320` 缓存键漂移；`scripts/build-debian-slim-rootfs.sh` unshare 分支补合并 `trap` 同时清理 `TMP_OUTPUT` 与 `WORK_TMP`；`docs/需求规格说明_v1.7.md` §2.4.3 精准拆分 `starting` 期 `needs_restart` 与 `immediate` 行为消除 M5 漂移；`.workbuddy/` 6 文件 `git rm -r --cached` 移出索引（本地保留）并加入 `.gitignore`/`.dockerignore`；Y5.2 专项+Skill 12 示例+Stage 5 最终全量门禁（`vet`/`staticcheck`/`unshare -rm`/前端 39 文件 207 测/`make all` `verify-embed`/17 包 `-race`）全部 PASS | [notes/2026-12-30.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-30.md) |
| 12-30 | **v0.4.2 发版：Stage 1～Stage 5（`Batch Y1.1`～`Y5.2`）全量收口与 PATCH 发布** | 更新 `README.md`、`version-upgrade-guide.md`、`session-notes.md` 至 `v0.4.2`；保留忽略目录 `tmp/audit/` 不入库；提交 `main` 并打 annotated tag `v0.4.2`，重跑 `make all` 注入干净版本 `v0.4.2` 后推送 GitHub（触发 Release CI） | [notes/2026-12-30.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-30.md) |
| 12-30 | **v0.4.3 发版：Monaco 本地化打包 + 仪表盘 `vv` 双前缀修复** | `MonacoEditor.tsx` 显式引入本地 `monaco-editor` 与 `editor`/`json`/`yaml` Worker 并调用 `loader.config({ monaco })`，彻底移除公网 `cdn.jsdelivr.net` 依赖；修复 `SystemResources.tsx` 运行时间卡片 `vv` 双前缀；补齐 2 个单测文件的 `MonacoEditor` mock；前端 39/39 全绿、`make all` 嵌入并推送 `v0.4.3` | [notes/2026-12-30.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-30.md) |
| 12-30 | **v0.4.4 发版：修复 `monaco-yaml` 与 `monaco-editor@0.55.1` Worker 兼容性** | 浏览器复验发现 `monaco-editor@0.55.1` 的 `editor.createWebWorker` 不再识别 `monaco-yaml@5.5.1` 传入的 `label`/`moduleId`/`createData`；在 `MonacoEditor.tsx` 桥接转交本地 `yaml.worker`，浏览器实测零 CDN、0 控制台错误、`yaml.worker` 200 OK；发布 `v0.4.4` 并推送 GitHub | [notes/2026-12-30.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-30.md) |
| 12-31 | **v0.4.4 审计三轮深度复核 + 通用治理规范/反模式库/审计方案 v4.2 升级（0 业务源码改动）** | 完成 `tmp/audit/审计报告_v0.4.4_复核修订版.md` 三轮一手源码复核与机械对账（原报 59 项精确对账 43 保留+16 剔除，加 12 新发现合计 55 项：🟠16/🟡37/🔵2，纠偏 6 处修复陷阱并锁定 4 主题 6 批次方案）；将提炼的通用方法论按职责合入 `AGENTS.md`（§4.3 减法收敛 + §4.5 #10～#12）、`docs/devlog/anti-patterns.md`（新增实测可检出母题 M6/M7）及 `tmp/audit_plan.md`（升 v4.2：横切矩阵双扫/邻域反查/修法对抗预演/机械集合守恒/D-01 106 修正）；刻意不向 `core-mechanisms.md` 或规格书写入未落地设计 | [notes/2026-12-31.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-31.md) |

---

## 七、最近会话重点（2026-12-31：v0.4.4 审计三轮深度复核 + 通用治理规范/反模式库/审计方案 v4.2 升级）

- **审计复核终版定稿（`tmp/audit/审计报告_v0.4.4_复核修订版.md`）**：完成原报 59 项全量一手源码与功能矩阵复核，机械校验 100% 集合守恒（43 保留 + 12 独立新发现 = 55 项，16 剔除/归档）；纠偏 6 处高危修复陷阱（`B-04-02` 3s 跳过 `SIGKILL`、`K-03-2` 无锁 Data Race、`A-03-02` 作用域误判、`B-05-01` 指针主键、`A-13-1`、`A-08-01`/`D-04-1` 夹具）；`C-04-1` 核实规格 §2.14.6 已有明文并转型为 PID 文件锁竞态；锁定 4 主题 Sink 收敛 + 档位 2 共 6 批次路线图。
- **治理文档按职能分层沉淀（0 业务源码改动）**：
  - `AGENTS.md`：仅写入模块无关通用原则（§4.3 减法收敛边界、§4.5 #9 补写入口/并行度下界/顽固对象测试、新增 §4.5 #10 Context 域隔离与嵌套超时收尾余量、#11 在途态守恒与对称锁/快照不可变、#12 多入口横切矩阵对齐与配对清理守恒）。
  - `docs/devlog/anti-patterns.md`：新增 M6（语言零值/浅拷贝与边界解析负向陷阱）与 M7（Context 域错配/嵌套超时倒置/在途态提前摘除），全部附本仓实测通过的 `grep -rnE` 检出命令。
  - `tmp/audit_plan.md`（v4.2）：新增 Phase 1 横切矩阵对齐核查、Phase 2 剔除前邻域反查/合并独立性/规格先搜与调用可达性/修法对抗预演五问、Phase 4 机械集合守恒校验、嗅探库 D 组（30 类）及 D-01 104→106 修正。
- **知识库防污染**：未将尚未实施的具体功能设计写入 `docs/devlog/notes/core-mechanisms.md` 或 `docs/需求规格说明_v1.7.md`，避免知识库与当前代码状态失真。

### 更早会话重点（2026-12-30：Batch Y5.2 CI 交付、规格同步与仓库卫生 / Stage 5 最终收尾）

- **方案评估与全仓同模式排查**：核实 `Batch_Y5.2_整改方案.md` 6 项均准确且遵守 0 业务代码改动约束；同模式排查额外发现 `README.md` 还有 3 处（L35-51 方式一 `init`/`run` 与 L308-323 Docker 部署）残留旧 `--user 0:0` 必选表述并同步收口；同时核验其余 3 份 workflow（`ci.yml`/`coverage.yml`/`rootfs-release.yml`）、`build-wolfi-rootfs.sh` 与 Skill `03_modification_matrix.md` 均无漂移或矛盾。
- **`R-03-01` + `R-03-02` + `R-EX-01`（`.github/workflows/release.yml`、`build-push.yml`、`README.md`）**：统一 `release.yml` Release Notes 与 `README.md` 全部 4 处容器示例为默认 `root` 运行（附 `--user supd` 降权说明），`README.md:73` 升至 `Node.js 24+ + pnpm`；两份发布 workflow 顶层补 `permissions: { contents: read }` 并引入统一 `ALPINE_VERSION: "3.21"` / `ALPINE_CACHE_TAG: "alpine321"` 联动缓存键与编译容器，不改动 `tjs-cache` 资产命名。
- **`R-03-03` + `A-06-05` + `R-EX-02`（`scripts/build-debian-slim-rootfs.sh`、`docs/需求规格说明_v1.7.md`、`.gitignore`、`.dockerignore`）**：unshare 分支追加合并 `trap 'rm -f "${TMP_OUTPUT}"; rm -rf "${WORK_TMP}"' EXIT` 防覆盖泄漏；规格 §2.4.3 明确 `starting` 期 `needs_restart` 标待生效、`immediate` 线程安全原地同步立即生效；`git rm -r --cached .workbuddy/` 移出 6 个本地工具记忆文件并加入双忽略清单（本地文件保留）。
- **专项校验与 Stage 5 最终发布级全量门禁全绿**：5 份 workflow 严格 YAML 解析与权限/缓存键断言 PASS、两份 rootfs 脚本 `bash -n` PASS、`.workbuddy` 未跟踪+命中 `.gitignore`+本地保留 PASS、Skill 12 示例 `validate_dev.py` 0 错 0 警、`go vet` & `staticcheck ./...` 0 警告、`unshare -rm TestIsolation` PASS、前端 `tsc --strict` + `tsc -b` + Vitest **39/39（207/207）** PASS、`make all`（`verify-embed`: `index-BZiqh3TM.js`）PASS、全仓 **17/17 Go 包 `go test -race -count=1 ./...`** 全部 PASS（0 DATA RACE）。

### 更早会话重点（2026-12-30：Batch Y5.1 核心低覆盖路径定向补测 / Stage 5 第 1 批）

- **方案评估与 3 处关键源码校准**：核实 `Batch_Y5.1_整改方案.md` 目标域精准、严格保持 **0 生产代码改动**；实作前对照源码修正 3 处陷阱：① `OrphanGuard` 仅识别 `Mode: "disabled"`（方案写 `"off"` 会滑落进 `auto` 导致容器 CI 断言失败）；② `Server.triggerReload()` 优先走 `SetReloadCallback`，否则强转 `*CoreWatchProvider`（改用 `SetReloadCallback` 对接真实回调契约）；③ `orphan_attribution_test.go` 改用 `exec.LookPath("sleep")` 直启消除 `/bin/sh` 孙进程残留，并新增 `waitProcExecReady` 轮询 `/proc/<pid>/environ` 非空，根治首轮 `-race` 捕获到的 Linux `forkExec` 与 `load_elf_binary` 跨核微秒竞态。
- **`G-05-01`（`internal/core/dependency_coordinator_test.go`）**：补齐 `UpdateGraph`（nil 接收者/切图/`nil` 图/已取消 `ctx`/并发 `-race`）、`Bootstrap.SetOnServiceDependable`（注入/替换/置空/并发 `-race`）与 `Bootstrap → DependencyCoordinator` 热重载端到端联动，关键函数覆盖率全部由 `0.0%` 升至 **`100.0%`**。
- **`L-01-01` A（`internal/api/import_handler_test.go`）**：补齐 `copyImportDir` symlink 保留、损坏包与路径穿越回滚、`RecoverInterruptedImports` 服务级扩展+损坏 marker、`handleImportConfirm` 全路径（409/201+保留 `data/`+reload+缺失虚拟系统 warning/422 严格校验含内嵌扩展作用域/400/1MB 真实 413 `FILE_TOO_LARGE`）以及 `handleExportService` / `handleListExportProfiles`（默认排除 `data/`、`profile=full`、无 `version` 文件名回退、404 边界），`handleImportConfirm` 达 **`95.2%`**、`handleExportService`/`handleListExportProfiles` 均 `>71%`。
- **`L-01-01` B（新建 `internal/guard/orphan_attribution_test.go`）**：补齐四维溯源优先级与回退链（`mount_ns` 覆盖 `environ`、`environ` 4 分支、`cwd` 与 `exe` 双前缀回退、`unknown` 兜底）及 `verifyProcKey`/`verifyProcAliveAndNotZombie`（含真实僵尸态 `Z` 拒绝与 `Wait` 回收）、辅助函数边界；`attributeOrphanLocked` 达 **`89.7%`**，其余核验与工具函数均 **`100.0%`**（`parseMountInfoOrigin` `63.2%`）。
- **`L-01-01` C（`internal/cli/contract_test.go`）**：补齐 `cli/orphans.go` 对接真实 `api.NewServer` + `guard.OrphanGuard(Mode: "disabled")` 的 `list`/`kill`/`clean` 端到端契约、非法 PID 离线拦截、非 TTY `--all` 缺 `--yes` 门禁、活跃态表格截断/空字段/`ignored(...)` 与 HTTP 500 异常分支；`runOrphansList` **`97.2%`**、`runOrphansKill` **`94.4%`**、`runOrphansClean` **`72.7%`**。
- **验证全绿（含复审 2 必修 + 1 加固闭环）**：修复 `dependency_coordinator_test.go` `SA1012`（改用 `var nilCtx context.Context`）、根除 `import_handler_test.go` 4 条漏写 `version` 假绿用例并补 `wantErrSubstr` 精确断言（第 5 条以 `system: deb12` 无 `runtime` 真实命中 `ValidateExtensionForScope(meta, true)`，`validateServiceImport` 升至 `85.7%`）、加固 `contract_test.go` 按列校验 `fields[3]/fields[4] == "-"` 与 `foundRow5678`；`staticcheck ./... && go vet ./...` 0 警告、4 包定向 3 轮 `-race`、`guard` 50 轮 `-race` 压测及 4 包全量 `-race` 覆盖率门禁全部 PASS，零残留子进程。

### 更早会话重点（2026-12-30：Batch Y4.4 子查询 `isError` 补齐、重载缓存失效与主题语义收口 + 复审闭环 / Stage 4 收尾）

- **方案评估与 4 处加固**：核实 `Batch_Y4.4_整改方案.md` 边界清晰（前置已确认 `EnvParamsDrawer.tsx` 已修复，聚焦剩余 4 文件 6 处子查询），实作补齐 4 项源码核查发现：① 将全部 20 个 `QUERY_KEYS` 常量绑定至外部消费组件，使 `query-keys.test.ts` 排除 `query-keys.ts` 自身做真死键校验；② `RELOAD_INVALIDATION_KEYS` 补齐 6 个磁盘配置/文件树快照前缀（`service-config-yaml`/`service-env-file`/`extension-config`/`extension-env`/`file-tree`/`files-tree-search`）并同步 `Orphans.tsx:142` 与 `ProcessTree.tsx:121`；③ `contrast.test.ts` 扩展调色板前缀至 `ring|from|to|via|divide|fill|stroke` 并双向锁定 `PALETTE_ALLOWLIST`（仅 `Systems.tsx` 5 处 Linux 发行版品牌点）；④ `ServiceDetail.tsx` 配置 Tab 回调补 Sink 护栏防绕过。
- **`E-01-01`（4 文件 6 处子查询）**：`ServiceDetail.tsx`（`yamlContent`/`historyData`/`deathsData`）、`ProcessTree.tsx`、`CronTasks.tsx`（`CronRunLogDialog`）、`EditorTabs.tsx`（`versions`）全部补齐 `silent=true`、`isError` 错误横幅、`refetch` 重试按钮及 `disabled={*Fetching}` 防连点（`yamlContent` 失败/加载期同步阻断可视化/YAML 编辑器及「校验/保存」）。
- **复审收口（1 中等 + 1 轻微）**：① 根治 `ServiceDetail.tsx` × `ServiceForm.tsx` 可视化编辑模式下 1 帧空窗导致 `<ServiceForm>` 以 `initial={undefined}` 提前空挂载的问题——`useEffect` 判据改 `typeof yamlContent === 'string'`、`yamlLoadPending` 改 `Boolean(service.config_path && !yamlError && !configInitialized)`、`<ServiceForm>` 补 `key={configInitialized ? 'visual-edit-ready' : 'visual-edit'}`、`handleVisualSave` 补 Sink 拦截，并在 `ServiceDetail.error-states.test.tsx` 补齐可视化模式重试回归用例；② 全部 6 处重试按钮补 `disabled={*Fetching}` 防连点。
- **`G-03-01` + `I-02-01`（`query-keys.ts`、`i18n.ts` 及 12 个消费文件）**：统一 `Settings.tsx` `ReloadConfigButton` 与 `QuickActions.tsx` `rescanMutation` 调用 `invalidateAfterReload(queryClient)`；删除死键 `t.extension.run`（保留 `t.operations.run`）；全部 20 项 `QUERY_KEYS` 在外部生产代码中均被实际引用。
- **`E-06-01`（`MountListEditor.tsx`、`ProcessTree.tsx`、`contrast.test.ts`）**：清除最后 2 处业务组件硬编码非 `dark:` 调色板类，新增深/浅 `--color-text-inverse` on `--color-accent-warning`（`>= 4.5`）断言与非 `dark:` 调色板棘轮守卫。
- **Stage 4 收尾全量验证全绿**：`tsc --noEmit --strict` & `tsc -b --noEmit` 0 错、Vitest **39/39 文件（207/207 用例）** PASS、`make all`（`pnpm build` + `go build` + `verify-embed`：`index-BZiqh3TM.js`）、`go vet ./...` 0 警告与 **17/17 Go 包 `go test ./... -count=1`** 全部 PASS。

### 更早会话重点（2026-12-30：Batch Y4.3 高危确认弹窗统一、原生 `window.confirm` 清零与棘轮锁定）

- **方案评估与 5 处加固**：核实 `Batch_Y4.3_整改方案.md` 边界清晰（零触碰 Y4.4 `ReloadConfigButton`/`versions isError`/`ProcessTree` `isError` 与调色板类），全仓扫描确认 3 处 `window.confirm` 与 6 处手写确认浮窗精确无遗漏，并补齐 `Operations.tsx` `deletingExec`/`clearingExecs` 并发防重入与 `confirmingOp` 快照、`RuntimeSettings` 精准行 spinner、`audit-guards.test.ts` 剥离注释与静态字符串（保留模板 `${...}`）的强化解析器。
- **`E-03-02`（`Operations.tsx`）**：移除卡片内联重复确认分支（根除非法 JSON 静默吞错），统一收敛 `confirmingOp`、`confirmDeleteExec`、`confirmClearExecs` 至 `@/components/ui/Dialog`，保持 `buildParams` 原样不变（M3 棘轮 `max: 1`）。
- **`E-09-04`（`Settings.tsx`、`EditorTabs.tsx`、`ProcessTree.tsx`、`Notifications.tsx`、`Files.tsx`、`audit-guards.test.ts`）**：清零全仓最后 3 处原生 `window.confirm()` 并统一 `Notifications`/`Files` 手写确认浮窗为 `<Dialog>`（模态遮罩、`role="dialog"`、`Escape` 关闭、提交中防双击/防关闭、`pendingRollback` 切标签快照隔离）；`audit-guards.test.ts` 固化零豁免原生 `confirm`/`alert`/`prompt` 棘轮与自检单测。
- **验证全绿**：先红 7 文件 10 断言精准复现；`tsc --noEmit --strict` & `tsc -b --noEmit` 0 错、Vitest 35/35 文件（194/194 用例，含 `audit-guards.test.ts` 与 `contrast.test.ts`）PASS、`pnpm build` + `make build verify-embed`（`index-CrEW8T2y.js`）与 `go vet ./...` 全绿。

### 更早会话重点（2026-12-30：Batch Y4.2 扩展日志弹窗收敛、状态统一映射与双 Toast 清理）

- **方案评估与 5 处加固**：核实 `Batch_Y4.2_整改方案.md` 边界清晰（零触碰 Y4.3/Y4.4 区域），全仓扫描确认范围准确，实作同步补齐 `formatRunTime` 防 `Invalid Date` 且兼容 M3 守卫、切换扩展复位状态与 `isMutating` 并发互斥、右侧 `isError` 错误态联动、清理 `ExtRunHistory`/`apiDelete` 死代码，并反证排除 `TaskToast.tsx:101` 与 `ServiceCard.tsx:190`。
- **`J-03-01`（`ExtensionLogDialog.tsx`、`Extensions.tsx`、`ServiceDetail.tsx`）**：抽取共享 `web/src/components/extension/ExtensionLogDialog.tsx`，统一查询键/增量流/`isError` 重试态/`showDetailLink`（`getExtensionDetailPath`）与同级渲染 `<Dialog>` 二次确认（零 `window.confirm`，`useEscapeKey(!confirmAction, onClose)` 防一次 Esc 关两层）；`Extensions.tsx` 净减 256 行、`ServiceDetail.tsx` 净减 230 行。
- **`F-04-01`（`Extensions.tsx`、`ServiceDetail.tsx`）**：两处扩展列表 `last_status` 清除手写三元映射与英文直出，统一复用 `getTaskStatusMeta()`（全仓 `last_status` 100% 收敛）。
- **`E-02-01`（`api-client.ts`、`ExtensionDetail.tsx`）**：`deleteOperationExecution`/`deleteAllOperationExecutions`/`markTopicRead`/`markAllRead`/`deleteTopic`/`clearAllTopics` 及 `ExtensionDetail.tsx:1784` 补传 `silent=true`，根除失败双 `toast.error` 与 `Notifications.tsx` 后台静默标已读误弹窗（`api-client.ts` 全部具名业务封装达 100% `silent=true`）。
- **验证全绿**：先红 4 文件 8 断言精准复现；`tsc --noEmit --strict` & `tsc -b --noEmit` 0 错、Vitest 30/30 文件（183/183 用例，含 `audit-guards.test.ts` 与 `contrast.test.ts`）PASS、`pnpm build` + `make build verify-embed`（`index-C2lXUZjG.js`）与 `go vet ./...` 全绿。

### 更早会话重点（2026-12-30：Batch Y4.1 Settings 与 Systems 表单/锚点/文案/401 收口及复审闭环）

- **方案评估与 6 处补充**：核实 `Batch_Y4.1_整改方案.md` 边界清晰（零触碰 Y4.3 `window.confirm` 与 Y4.4 `ReloadConfigButton`），并补齐 6 处源码核查发现（含同层收敛 `Systems.tsx` `tmpfs_size_mb`、`max_backoff_ms` 下界对齐 `validate.go`、无滚动条触底守卫、Hash 容错兼顾 M3 棘轮、XHR 卸载 `abort()` 与空体 401 中文映射、函数式 `setFormState`）。
- **`F-06-01`（`Settings.tsx`、`TokenManager.tsx`）**：导出 `SETTINGS_SECTIONS` 与 DOM 顺序严格一致并补齐 13 个区块 `id`；新增 `useLocation()` + `requestAnimationFrame` 响应 `/settings#orphan` 自动定位；对齐 `confirm_seconds=3`/`log_max_files=5` 兜底与 `ignore_commands` 不支持通配符文案；`TokenManager.tsx` 修正为 CLI 写入 `settings.auth_token` 热重载生效或执行 `supd reload`。
- **`E-03-03` + `K-04-01`（`Settings.tsx`、`Systems.tsx`）**：`Settings.tsx` 24 处数值输入切用 `numericDrafts` 消除退格清空回弹，初始化/`onSuccess`/`onError` 回滚均同步清空草稿；升级 `validateSettingsBeforeSave` 覆盖 8 项通用正数禁 0/NaN 及 `defaults.restart`/`orphan_guard`/`storage_guard` 全量上下界与白名单校验（对 `undefined` 保持宽松兼容既有单测）；`Systems.tsx` 导出 `parseXhrErrorMessage` 复用 `ApiException`，401 主动 `logout()` 并修复 `tmpfs_size_mb` 回弹。
- **复审收口（2 中等 + 3 轻微全闭环）**：① 粘性报错横幅外层套不透明 `bg-[var(--color-surface-primary)]`、新增关闭按钮并在输入/保存成功时自动清空；② `programmaticScrollRef` 防止贴底态点击「服务空间防爆盘」或 `/settings#orphan` 被异步 `scroll` 覆盖为「关于」，同时监听 `wheel`/`pointerdown`/`touchstart` 即时解锁手动滚动；③ `getNumericValue` 对 `NaN` 显式返 `''` 根除并发保存期视觉分裂；④ `checkIntRange` 修正无上限字段提示为 `必须 >= ${min}`；⑤ `EditVirtualSystemDrawer` 对 `tmpfs_size_mb: 0` 兜底 `512` 与后端 `EffectiveTmpfsSizeMB()` 对称。
- **验证全绿**：先红 11+5 精准复现；`tsc --noEmit --strict` & `tsc -b --noEmit` 0 错、Vitest 28/28 文件（168/168 用例，含 `audit-guards.test.ts` 与 `contrast.test.ts`）PASS、`pnpm build` + `make build verify-embed`（`index-EraqkmQn.js`）与 `go vet ./...` 全绿。

### 更早会话重点（2026-12-30：Batch Y3.2 CLI 离线校验顺序、文案与退出码打磨 / Stage 3 收尾）

- **方案核验与补全**：全仓核实 20 个 HTTP API 子命令（`sys.go:tryDeleteSystemViaRunningSupd` 属 best-effort 本地降级探测不适用阻断）与 3 处过时 `init` 文案，确认 `Batch_Y3.2_整改方案.md` 完备准确；实作顺带对 `extAction`/`exportOutput` 做 `TrimSpace` 拦截纯空白、在 `resetCommandGlobals` 补齐 `initForce`/`initDryRun`，并同步 Skill `04_online_dev_guide.md`。
- **`P-01-01`（`internal/cli/token.go`）**：`runTokenVerify` 前置 `strings.TrimSpace(token) == ""` 拦截并补齐 `client.CheckSupdRunning()`，supd 未运行时统一输出友好中文连接提示，杜绝底层 `dial tcp` 堆栈外泄。
- **`P-02-01`（`internal/cli/init.go`）**：`initCmd.Long`/`Example` 同步为默认工作目录 `/etc/supd` 且不创建示例服务/扩展；`createDefaultConfig` 提示修正为指引 `supd token show --reveal`。
- **`P-02-02`（`internal/cli/ext.go`、`export.go`、`logs.go`、`import.go`）**：`ext list`/`ext show` 的 `parseOutputFormat`、`ext run` 的 `--action`/`--env`、`export` 的 `-s`/`-o`、`logs` 的 `-n`/`--since`、`import` 的 `os.Stat` 与 `info.IsDir()` 全部前移至 `CheckSupdRunning()` 之前；`parseDuration` 改用 `strconv.Atoi` + `maxDurationDays` 根治 `<= 0` 放行、`fmt.Sscanf` `"1d_bad_d"` 前缀误匹配与天数乘法溢出。
- **`P-02-03`（`internal/cli/orphans.go`）**：`runOrphansKill` 在 `Requested==0 && len(Errors)==0` 时不打印 `0/0` 直接返回非 0 错误；在 `Killed==0 && len(Errors)>0` 时输出警告后返回错误；保持并发 `errOrphanAlreadyKilling` 与 `runOrphansClean` 批量 `0/0` 幂等返回 `nil`。
- **验证全绿**：先红精准复现全部 4 项问题；`go test -race -count=1 ./internal/cli/...`（1.324s）、`go test -shuffle=on -count=1 ./internal/cli/...`（0.177s）、`go build ./... && go vet ./... && staticcheck ./...` 0 警告、Stage 3 全仓 `go test -race -count=1 ./internal/...` 17/17 包（2m25s，0 竞态）与 Skill 12 示例 `validate_dev.py` 0 错 0 警全部 PASS。

### 更早会话重点（2026-12-30：Batch Y3.1 CLI ↔ API 跨端契约对称与导入预览作用域收口）

- **方案评估与 4 项补充**：确认 `Batch_Y3.1_整改方案.md` 根因与边界准确，并补齐源码核查发现的 4 项缺口——① 同模式修复 `export_handler.go` `handleImportService` 内嵌扩展跨作用域误判；② 同步改造方案漏列的 `TestStopAllServices_SkipsStopped` 与 `TestRunStop_AllSuccess`；③ `importCmd` 补 `-s` 短标志对齐 `ext`/`export` 并补全 `resetCommandGlobals`；④ 同步 Skill `04_online_dev_guide.md`。
- **`F-07-01`（`extension_handler.go`、`export_handler.go`、`cli/import.go`）**：`handleImportExtension` 对 `service` 做 `TrimSpace` 与 `isValidServiceName` 校验，非空走 `GetExtensionForService` 并回填 `Service` 字段，为空仅匹配 `existing.Service == ""` 全局扩展，保持 `ValidateExtension` 不破 WebUI 先传后选流程；`handleImportExtensionConfirm` 同步 `TrimSpace`；`handleImportService` 服务归档内嵌扩展查重改为 `GetExtensionForService(resp.ServiceName, meta.Name)`；`supd import` 预览与确认双阶段透传 `service` 并明确服务级覆盖提示。
- **`F-07-EX-01`（`service_ops.go`、`cli/stop.go`）**：`handleStopAllServices` 跳过 `down`/`failed`/`pending` 并返回 `{"stopped", "failed", "skipped"}`（保留 `starting`/`up`/`ready`/`stopping` 调 `StopService`）；`stopAllServices` 消除 N+1 改直调 `POST /api/services/stop`，与 `start --all` 及 WebUI 语义对称。
- **`F-07-02`（`cli/export.go`）**：新增 `-s/--service` 标志，配合 `--extension` 经 `url.QueryEscape` 拼接 `?service=`，未带 `--extension` 传 `-s` 直接报错拦截。
- **验证全绿**：先红精准复现全部缺陷；`go build ./... && go vet ./... && staticcheck ./...` 0 警告、`go test -race -count=1 ./internal/api/... ./internal/cli/...` 0 竞态、全仓 `go test ./... -count=1` 17/17 包 PASS（2m18s）、前端 26/26（153 测）PASS、Skill 12 示例 `validate_dev.py` 0 错 0 警。

### 更早会话重点（2026-12-30：Batch Y2.3 全仓 26 个 JSON 端点请求体限流与 413 映射单一事实源收敛）

- **单一事实源收口（`internal/api/errors.go`）**：删除旧 `decodeJSONBody`、`decodeJSONBodyWithRaw` 与 `guard_handler.go` 的冗余 `decodeGuardBody`，落地 3 个正交 helper——`decodeJSONBodyLimit`（流式解码防大文件双倍内存峰值）、`readLimitedBody`（供 `handleUpdateSettings` 保留单锁合并语义）、`decodeJSONBodyWithRawLimit`（供 5 处需原始字节做存在性检查的配置端点复用）；严格先判 `*http.MaxBytesError` 返 `413 FILE_TOO_LARGE`、再判 `io.EOF` 区分 `allowEmpty`，彻底消除超限纯空白误判与双层 `MaxBytesReader`。
- **全仓 26 端点收敛（9 个 handler 文件）**：补齐原 6 处无上限端点限流、6 处缺 413 映射、9 处旧 `decodeJSONBody*` 缺 413（同步根治 `POST /api/files` 被 `MaxConfigSize` 1MB 隐形截断的 Bug，恢复至 `s.maxUploadBytes()`），并统一收敛 5 处重复手写模板；全仓 0 残留旧函数调用。
- **回归测试与 AST 棘轮**：校准 `settings_handler_coverage_test.go` 旧 400 断言为 `413 FILE_TOO_LARGE`；新增 `body_limit_test.go`（25 端点超限 413 + 1.2MB 文件创建成功 + `allowEmpty` 正反边界）与 `audit_guards_test.go` `TestAuditGuard_NoRawRequestBodyJSONDecode`（0 豁免，递归检测嵌套包装）。
- **验证全绿**：先红精准命中全部缺陷与 14 处裸解码；`go build ./... && go vet ./... && staticcheck ./...` 0 警告、`go test -race -count=3 ./internal/api/...`（81.88s，0 竞态）与全仓 `go test ./... -count=1`（17/17 包）全部 PASS。

### 更早会话重点（2026-12-30：Batch Y2.1 + Y2.2 热重载边界/去重、多入口校验对称性及审计复核收口）

- **Batch Y2.1（`A-06-03` + `A-06-04` + `A-12-01`）**：
  - `internal/watch/discovery.go`：移除实例级 `warnMu`/`warnSeen`，改用按 `filepath.Clean(baseDir)` 分桶的包级 `depWarnDedup`（空桶自动回收、锁外排序输出 `slog.Warn`），覆盖热重载与 `GET /api/runtimes` 轮询每次新建 `Discovery` 的全路径。
  - `internal/watch/reload_classifier.go`、`internal/watch/reload.go`：补齐 `classifyExtensionChange`/`classifySystemChange` 双侧 `nil` 与 `classifyConfigChange` 单/双侧 `nil` 守卫（同步修正 `TestClassifyExtensionChange_NilMeta_R06Regression` 场景 3）；`PreserveOldConfigOnError` 补齐全局与服务级扩展“仅删 `meta.yaml`/`meta.yml`、目录仍在”的旧配置回填（值拷贝防污染 `oldResult`、nil map 防护、不误留真正删目录）。
  - `internal/config/runtime_validate.go`、`internal/config/runtime.go`：`ValidateAll` 重排为三阶段（先基础校验+`detectAliasCycles` 定终态 → 统一去重告警/清理 → 裁剪过期键），根治 `alias_cycle` 反复刷屏与叠打 `not_found`。
- **Batch Y2.2（`A-12-02` + `K-05-01` + `D-07-02`）**：
  - `internal/config/runtime_candidate.go`、`internal/api/runtime_provider.go`、`runtime_handler.go`：抽取 `looksLikeSharedObjectName` 单一事实源并新增 `ClassifyRuntimeUpload(name, data)`（仅 ELF 分支拦截 `.so`/`.so.*`，守住 `legit.so` shebang 契约）；`UploadRuntime` Sink 前置 `ValidateRuntimeAlias` 与 `ClassifyRuntimeUpload` 且校验全过后再建 `runtimes/`；`handleUploadRuntime` 将名称与别名校验前移至 `io.ReadAll` 之前；保持 `DeleteRuntime` 不收紧。
  - `internal/config/env.go`、`system.go`、`service_validate.go`、`extension_validate.go`、`internal/watch/discovery.go`、`internal/api/system_env_handler.go`、`internal/cli/sys.go`：抽取 `validateEnvKeyValue` 共享校验；全仓虚拟系统名收口 `<=64` 字符上限（`DeleteSystem`/`runSysRm` 保持放宽）；`Discovery.validateSystemReferences` 补齐全局与服务级扩展引用检查且不破坏 `ext.Meta`/`ParseError`。
  - `internal/api/export_handler.go`、`internal/api/extension_handler.go`：新增 `validateOptionalEnvFile`（普通文件 + `StrictUnmarshal` + `ValidateEnv` + 解包 `*os.PathError` 防泄路径）并接入 `validateServiceImport` 与 `validateExtensionForExport`，对内嵌扩展错误补前缀并脱敏 `stagingDir`。
- **审计复核收口（`Y21-AUD-01` + `Y22-AUD-01` + `Y21-AUD-02`）**：
  - `internal/api/extension_provider.go`：`extEntryToInfo` 在 `PreserveOldConfigOnError` 保留旧 `Meta != nil` 且 `extEntry.ParseError != ""` 时将脱敏 `ParseError` 追加至 `info.ConfigErrors`（并同步脱敏 `Meta == nil` 分支），与服务/虚拟系统展示层错误可见性对齐。
  - `internal/cli/sys.go`：`runSysShell` 前置名称校验对齐 `isValidSystemNameCLI`（64 字符上限）。
  - `internal/watch/discovery.go`、`discovery_test.go`、`internal/config/runtime_dedup_test.go`：`validateSystemReferences` 增 `result == nil` 与 `se == nil` 判空；去重测试补 `t.Cleanup` 清理包级 map。
- **验证全绿**：先红 12/12 精准复现；`go build ./... && go vet ./... && staticcheck ./...` 0 警告、`config`/`watch`/`cli`/`api` 4 包全量 3 轮 `-race` 0 竞态及全仓 `go test ./... -count=1`（17/17 包）全部 PASS。

### 更早会话重点（2026-12-30：Batch Y1.3 日志时间前置过滤、静态路由 API 404 边界与错误提示修正）

- **`G-01-01`（`internal/logging/search.go`、`internal/api/log_provider.go`、`log_handler.go`）**：`SearchParams` 新增 `LineFilter` 在关键字匹配后、计入 `TotalMatches`/`MaxLines` 前执行且完整保留 `ContextLines`；`FileLogProvider` 新增 `SearchServiceLogsFiltered`（`SearchServiceLogs` 委托），`handleSearchLogs` 通过包内可选接口 `filteredLogSearchProvider` 零破坏接入并保留 Mock 回退；抽 `extractLogLineTimestamp`/`matchesLogTimeRange` 单一事实源，`since`/`until` 支持 `RFC3339Nano` 且保持无时间戳续行放行与闭区间语义。
- **`D-EX-01`（`internal/api/static.go`、`server.go`、`middleware.go`）**：`server.go` 抽共享 `writeNotFoundJSON`（404 + `INVALID_REQUEST` 守 26 错误码红线）；`static.go` 新增 `isAPIRoutePath`（`stdpath.Clean` 精确匹配 `/api` 与 `/api/*`，不误伤 `/api-docs`）并在 `webFS.Open` 前拦截未知 API 请求禁止 SPA fallback 返回 200 HTML；`DynamicAuthMiddleware` 同步复用 `isAPIRoutePath`，封堵 `always_token` 模式下 `/api` 与 `//api/*` 绕过 401。
- **`C-02-01`（`internal/errors/codes.go`）**：修正 `MsgRunNotFound` 恢复建议路径为 `GET /api/extensions/runs`。
- **验证全绿**：先红复现命中；多轮定向 `-race`（`logging`/`api` 5 轮、`errors` 3 轮）、`go build ./... && go vet ./... && staticcheck ./...` 0 警告、4 包 `-race -count=1` 0 竞态与全仓 `go test -count=1 ./...`（17/17 包）全部通过。

### 更早会话重点（2026-12-30：Batch Y1.2 安全边界、白名单原子化与热路径优化）

- **`H-03-01`（`internal/archive/rootfs.go`）**：重写 `resolvePathInRootFS` 为逐分量 `os.Lstat` 沙箱解析（`resolvedParts` 栈 + `remaining` 队列 + `linksFollowed > maxDepth` 环路防护 + 绝对软链锚定 `absRoot` + 非末分量 `IsDir()` / 末分量 `IsRegular()`），并在 `DetectRootFSOS` 增加 `opened.Stat().Mode().IsRegular()` 复验与 `io.LimitReader(f, 64*1024)`，阻断中间目录软链穿透宿主机及 FIFO/超大文件 DoS，同时保留合法相对/绝对叶软链及根内中间软链。
- **`H-07-EX-01` + `Y12-AUD-01`（`internal/api/settings_provider.go`、`server.go`、`internal/guard/orphan_guard.go`、`internal/cli/run.go`）**：`ConfigSettingsProvider` 新增 `notifyMu`（锁序恒为 `notifyMu → mu`）串行广播最新已提交深拷贝快照并新增单锁原子 `MutateOrphanIgnoreCommands`（`SetConfig` 同步深拷贝）；`cloneConfig`/`GetSettings`/`UpdateSettings`/`GetDefaults`/`UpdateDefaults` 统一经 `cloneSettings`/`cloneDefaultRestart` 全量深拷贝 3 个 `*bool` 与 5 个 `*int`，彻底消除 `ApplySettingsJSON` 原地改写 `*bool` 导致的校验失败脏污染与 `StorageGuard` 并发 `DATA RACE`；`Server` 拆分 `applyConfigUpdate(cfg, updateSettingsProvider)` 使 `csp.OnConfigUpdated` 绑定 `onSettingsCommitted` 跳过回写 `settingsProvider` 彻底消除并发倒退；`OrphanGuard` 的 `NewOrphanGuard`/`UpdateConfig` 隔离拷贝 `IgnoreCommands` 切片；`cli/run.go` 优先切用单锁原子方法。
- **`H-01-01`（`internal/config/yaml_safe.go`、`internal/api/service_yaml_merge.go`、`settings_provider.go`）**：导出 `config.SafeParseNode` 复用 `safeParse` 五层安全防护，替换 `mergeServiceYAMLAST` 与 `mergeConfigYAMLAST` 两处裸 `yaml.Unmarshal` 并校验空文档/非 Mapping 节点回退干净重建。
- **`G-06-EX-01`（`internal/api/resource_handler.go`）**：`handleServiceResources` 轮询热路径改用 `guard.PopulateMemoryStats(&env)`，消除每次请求约 11 次静态环境探测冗余 syscall。
- **验证全绿**：先红复现命中；多轮定向 `-race`（`archive`/`config`/`api` 5 轮、`guard` 3 轮）、`go build ./... && go vet ./... && staticcheck ./...` 0 警告、5 包 `-race -count=1` 0 竞态与全仓 `go test ./... -count=1`（17/17 包）全部通过。

### 更早会话重点（2026-12-30：Batch Y1.1 后端 5 项并发/存储/深拷贝收口）

- **`B-05-01`（`internal/extension/concurrency.go`）**：`debouncePendingInfo` 显式持有 `parentCtx`；`applyDebounce` 取消分支改为按 `*debouncePendingInfo` 指针身份判归属（仍待防抖则原子摘除停表立返 `TaskCanceled`，否则阻塞 `<-resultCh` 等待运行中任务收尾真实终态），`executeDebouncePending(target)` 在 `t.mu` 内校验 `t.debouncePending == target` 并补 `defer cancel()`，根除运行中提前返回丢终态、同 `runID` 并发取消死锁与旧定时器跨代误吞。
- **`C-04-01`（`internal/core/readiness_notify.go`）**：为 `WriterFd()` 与 `CloseWriter()` 补齐 `n.mu` 叶子互斥锁，与 `Check()`/`Close()` 对称收口，消除并发读写 `n.writer` 数据竞态。
- **`A-10-02`（`internal/store/commands.go`、`store.go`）**：新增未导出哨兵 `errLateNotificationDropped` 纳入 `isExpectedBusinessError`，`TryAppendToOperationTopic` 去掉无用 `result` 通道并在 Topic 不存在或已关闭时返回该哨兵，保证迟到丢弃零 `GlobalSeq` 推进、零长轮询唤醒、不计故障且不误清真实 `store_unavailable`，同时保持正常写入 `recordSuccess → seq.Add(1) → signalChange` 严格保序。
- **`A-EX-01`（`internal/extension/operation_registry.go`）**：`cloneOperationInfo` 统一改用 `slices.Clone` 深拷贝 `Registrants`、`GlobalRefs`、`Responders`，切断 `info.GlobalRefs` 与 `r.globals[opID]` 底层数组别名对 `Snapshot()` 的跨字段污染。
- **`A-13-01`（`internal/cli/run.go`、`internal/core/shutdown.go`）**：删除 `run.go:408` 重复 `core.BumpNoFileLimit()` 调用（保留 L336 `bootstrap.Run` 前），修正 `shutdown.go:422` 过期注释与实现一致。
- **先红后绿与全量门禁全绿**：4 文件 TDD 回归测试（`A-10-02` 增单 writer 屏障防时序假绿）先红 4/4 后绿；定向多轮 `-race`、`go build`/`go vet`/`staticcheck` 0 警告、6 包 `-race -count=1` 与全仓 17/17 包 `go test ./... -count=1` 全 PASS。

### 更早会话重点（2026-12-30：Batch 4.1 前端收口 E-03-01 + E-09-02 + E-EX-01 + E-09-01）

- **`E-03-01` 并发策略单一事实源收敛（`web/src/components/common/ConcurrencySelect.tsx`、`ExtensionDetail.tsx`、`Extensions.tsx`、`ServiceDetail.tsx`）**：新增 `ConcurrencySelect`、`parseConcurrency` 与 `validateConcurrency`（对齐后端 `1..3600` 正整数校验，保留输入中间态与非法旧值不静默回弹 `5`，`lastValidSecondsRef` 仅在合法 debounce 态刷新）；3 处表单全部收敛并补齐切 YAML/保存/`buildCreateExtensionPayload`/创建按钮全路径拦截，同时补齐 `ServiceDetail.ext-dialog.test.tsx` 弹窗交互回归测试。
- **`E-09-02` 全部停止/强制停止二次确认与 M2 守卫加固（`web/src/components/service/StopAllConfirmDialog.tsx`、`ForceStopConfirmDialog.tsx`、`Services.tsx`、`QuickActions.tsx`、`ServiceDetail.tsx`、`web/src/lib/audit-guards.test.ts`）**：新增共享 `StopAllConfirmDialog` 并收敛 `Services`/`QuickActions`，同步将 `ServiceDetail` 手写 `showForceStopDialog` 收敛至 `ForceStopConfirmDialog`（统一遮罩不关闭，满足 §2.9.12）；修复并强化 M2 守卫（花括号+注释解析 `extractButtonOpeningTags` + 覆盖 `(e) => { e.stopPropagation(); ... }` 与方法引用，0 豁免且附绕过样例自检）。
- **`E-EX-01` 与 `E-09-01`（`web/src/pages/Events.tsx`、`ExtensionDetail.tsx`）**：`Events.tsx` 重构为 effect 级 `AbortController` + `sleepAbortable` + `retryTick` + `hasReceivedFirstBatchRef` 且「立即重试」同步置 `setIsStreaming(true)`（修复暂停态点击重试静默误显暂无事件）；导出 `OverviewTab` 补齐 `OverviewTab → EnvParamsDrawer → TaskToastProvider → apiPost` 端到端回归测试并通过删 `serviceName` 变异反证；清理工作区残留 1.5GB `core.4523` core dump。
- **全量门禁实跑全绿**：`tsc --noEmit --strict` 0 错、Vitest **26/26 文件（153/153 用例）PASS**、`pnpm build` + `make build verify-embed`（`index-DgMtSi8r.js`）、`go vet ./...` & `staticcheck ./...` 0 警告、`unshare -rm TestIsolation` 5/5 PASS、全仓 17/17 包 `go test -race -count=1 ./...` 0 竞态全 PASS。

### 更早会话重点（2026-12-29：Batch 3.2 B-01-02 + B-EX-01 + A-07-01 Supervisor 终态/退避注销与 OrphanGuard 活进程视图）

- **Supervisor 终态/退避两段式注销（`internal/core/process_manager.go`、`supervisor.go`、`bootstrap.go`）**：`ProcessManager` 新增 `ActivePID` 并加固 `HasPID` 过滤 `<-p.Done()` 已退进程；`SupervisorCallbacks.UnregisterProcess` 全仓升级为 `func(name string, proc *Process) bool`（委托 `UnregisterIfMatch`）并新增 `DetachLogger func(name string) func()`；新增 `cleanupTerminalExit` 与 `cleanupBeforeBackoff`（短锁归属注销+零阻塞摘除 logger，锁外关闭，兼顾 `LockRecheckPreventsResurrection` 桩测试），同步将 `panic recover` 重构为短锁解绑+锁外回收。
- **`B-EX-01`、`A-07-01` 与防回归收口（`internal/core/runtime.go`、`internal/api/state_provider.go`、`service_operator.go`）**：全仓 3 处 `SetPIDProvider` 统一改用 `pm.ActivePID(svcName)` 使终态/退避 `service_state` 事件携带 `pid: 0`；`ServiceRuntime.StopServiceLocked` 切用 `GetAlive`、清理残留 `staleProc`、区分 `EventBackoffAbort` 与 `EventProcessExited` 并删除无活进程 `pre_stop` 分支；`CoreServiceOperator` 抽 `detachLoggers` 与 `stopWithoutAliveProcessLocked` 覆盖退避期与死进程窄窗口（绝不卡死 `StateUp`、不触发 `pre_stop`），并修复 `rebuildLogger` 优先读最新 `Discovery` 快照的 `Logging.Enabled` 防止 `logging.enabled: false` 重启回弹。
- **`OrphanGuard` 三层活进程闭环（`internal/cli/run.go`、`internal/guard/orphan_guard.go`、`orphan_reap.go`）**：抽取纯函数 `buildGuardServices` 仅对活跃态且 `pm.GetAlive` 存活服务填充 `PID`/`PGID`/`MountNSInode`，`OnPreStop` 改用 `GetAlive`；`OrphanGuard` 新增 `isServiceMetaActive(sm)` 终审守卫收紧 `scanInternal` 3 处与 `findImmediateOrphans` 1 处。
- **验证与审计全绿**：先红 5/5 精准命中；旧 `UnregisterProcess(string)` 0 残留；变异反证 2/2 稳定抓红；同步收口审计检出的 `B32-AUD-01` 🟡（`stopWithoutAliveProcessLocked` 先 `EventStopRequested` 再 `cancelAndDelete` 消除漏触发 `OnAfterServiceStop` 竞态）、`B32-AUD-02` 🔵（退避注销后置 `activeProc = nil` 补齐 panic recover 收口边界）与 `B32-AUD-03` 🔵（`storage_guard.go` 3 处同步复用 `isServiceMetaActive`）及 2 项确定性先红后绿回归测试；`go build`/`go vet`/`staticcheck` 4 包 0 警告；`core`/`api`/`cli`/`guard` 4 包 `-race` 与全仓 `go test ./... -count=1` 17/17 包全 PASS。

### 更早会话重点（2026-12-29：Batch 3.1 B-01-01 进程归属原语 + Readiness 失败两段式无阻塞清理）

- **进程归属与非阻塞解绑原语（`internal/core/process_manager.go`、`runtime.go`、`lifecycle.go`）**：新增 `ProcessManager.UnregisterIfMatch`（在 `pm.mu` 叶子锁内执行轻量 `removePIDFile` 杜绝并发新 PID 文件被误删）与 `GetAlive`（兼容 `done==nil` 占位进程）；`ServiceRuntime` 新增 `DetachLogger`（`CloseLogger` 复用）、`RegisterCancelFunc` 与 `DeleteCancelFuncIfMatch`（同步适配 `SeedFromBootstrap` 与 `CommitSnapshot`）；`lifecycle.go` 新增 `CompleteReadinessGuarded`（短持 `LifecycleLocks` 校验归属并原子转 `ready` + `RecordStart`，解锁后再触发 `onDependable`/`onPostReady`）。
- **两段式 Readiness 失败清理与 4 陷阱根治（`internal/core/bootstrap.go`、`supervisor.go`、`internal/api/service_operator.go`）**：`Bootstrap.startService` 以 `sync.Once` 在进入 `checkReadiness` 前释放 `LifecycleLocks[name]` 消除自死锁与锁内长阻塞；`Bootstrap.cleanupFailedReadiness` 与新增 `CoreServiceOperator.cleanupFailedReadiness` 统一落位「Phase A 短锁 `UnregisterIfMatch` 门控 + 取消 ctx + 摘除 logger + 转 failed + 非阻塞 `KillProcessGroup` → Phase B 锁外有界回收 + `UnregisterManagedPID` + 去重关 logger」，覆盖全部 4 处无锁盲删路径；`supervisor.go` 补 `ctx.Err()` 守卫阻断旧世代延迟唤醒污染新世代状态机与误触发 `OnFailure`；`CoreServiceOperator` 保留 `cancelFuncs` 类型兼容既有单测并增同锁 `cancelTokens`，删除 `setCancelFunc`/`deleteCancelFuncOnly`，`superviseService` `defer` 按单调 `cancelToken` 归属清理。
- **验证与审计全绿**：先红 3/3 精准复现；`deleteCancelFuncOnly`/`setCancelFunc`/无锁 `ProcessMgr.Unregister(name)` 0 残留；变异反证 2/2 稳定抓红；同步收口审计检出的 `B31-AUD-01` 🟡（`Bootstrap.checkReadiness` 处理 `CompleteReadinessGuarded==false` 返回明确错误）、`B31-AUD-02` 🔵（两处 `proc != nil` / `procDone` 判空一致化）与 `B31-AUD-03` 🔵（补 `B31AUD01` 4 子用例与 `runReadinessCheck` 旧世代成功竞态单测）；`go build`/`go vet`/`staticcheck` 0 警告；`core`/`api` 全包 `-race -count=3` 与定向 3 轮 `-race` 0 竞态；全仓 `go test ./... -count=1` 17/17 包全 PASS。

### 更早会话重点（2026-12-29：Batch 2.3 A-05-01 + A-14-01 定时重试链隔离与孤儿治理关机取消）

- **A-05-01（`internal/extension/trigger_cron.go`、`cron_scheduler.go`）**：新增四维键 SSOT `cronRetryKey`、`GetRetryAttemptsForSchedule`、`retryGen` 世代号与单锁 `handleResultForSchedule`（消除双锁 TOCTOU、`safego.Run` 包裹重试 goroutine）；`AddJobForService` 同步捕获 `jobGen` 阻断首次在途 `jobFunc` 跨热重载复活僵尸重试链；`executeRetry` 透传 `schedule` 与 `expectedGen` 并移除 `TaskSuccess` 过滤，根治 `max_retries+1`、多 schedule 串扰与成功后滞留计数；`UnregisterSchedule` 对称清理全部 `@schedule` 键。
- **A-14-01 + 🔵 A-14-EX-01（`internal/guard/orphan_guard.go`、`orphan_reap.go`、`internal/api/guard_handler.go`）**：`Start` 派生 `runCtx/runCancel` 并在 `Stop()` 主动取消且贯通 `runBurstScan`；`enforcePolicies` 全量切用 `killSingleOrphanTreeCtx`（取消早退不写假审计不发通知，即时释放 `killingPIDs` 供 `ShutdownSweep` 接手；遇 `errOrphanAlreadyKilling` 静默跳过）；`killSingleOrphanTreeCtx` 在入口与 `SIGSTOP` 前二次校验 `ctx.Err()`；`ShutdownSweep` 预留 500ms `killMargin` 且 `executeBatchKillCtx` 采用有限并发（上限 8 worker）消除多孤儿串行耗尽预算；新增 `KillByRequestContext` 透传 HTTP `r.Context()` 并彻底删除 `killSingleOrphanTree` / `executeBatchKill` 无 `ctx` 旧包装。
- **验证与审计全绿**：先红 5/5 精准命中；旧无 `ctx` 包装与生产裸 `HandleResult` 0 残留；3/3 变异反证全抓红；`guard` 全包 `-race -count=5`（24.02s）5 轮零失败、3 包 `-race`（`guard`/`api`/`extension`）0 竞态、`go build`/`go vet`/`staticcheck` 4 包 0 警告、`go test ./... -count=1` 全仓 17/17 包全 PASS、Skill 12 示例 `validate_dev.py` 12/12 PASS。

### 更早会话重点（2026-12-29：Batch 2.2 A-06-01 + A-06-02 + A-08-01 热重载分类、待生效代次并发一致性与外部目录监控）

- **A-06-01（`meta.yaml`/`meta.yml` SSOT 与兄弟扫荡）**：`internal/config/extension.go` 新增 `ExtensionMetaFileNames` 与 `IsExtensionMetaFileName`；`internal/watch/reload_classifier.go` 改用 `IsExtensionMetaFileName` 与 `ResolveExtensionMetaPath`；同步补齐 `internal/api/extension_handler.go` 导入预览（同深度 `meta.yaml` 优先且字典序确定性）与 `internal/cli/import.go` 归档嗅探，并将 `export_handler.go`/`file_gate.go`/`file_handler.go`/`file_provider.go`/`cli/validate.go` 统一收敛至 SSOT。
- **A-06-02（待生效代次绑定与零 TOCTOU 清除）**：`DiscoveryResult` 新增并发安全 `pendingSeqs`（复用 `systemsMu`）；`ReloadManager` 新增 `PendingChange.Seq`、`CommitPendingChangesAndSnapshotSeqs`（同字段重复改也递增 `Seq`，无新增也返完整快照）与 `ClearPendingChangesIfOlderThan`；`run_reload.go` 发布前绑定代次戳、`service_operator.go` 同锁捕获 `disc.PendingSeq(name)` 并条件清除，`core/runtime.go`（`MutateSystems`）与 `api/extension_provider.go`（`refreshDiscoveryMeta`）COW 浅拷贝透传 `pendingSeqs`。
- **A-08-01（外部 `extension_dirs` fsnotify 监控统一）**：`internal/watch/watcher.go` 抽 `isDefaultExtRoot`（仅真实路径严格等于 `filepath.Join(realBaseDir, "extensions")` 才跳过，保护软链外指 `<baseDir>/extensions` 的启动与运行期监听）、`matchWatchRoot`（`baseDir` 优先破平局 + 全局最长前缀防父/等长目录遮蔽 `services/`）、`shouldWatchExtRootDir`/`shouldSkipExtRootDir` 与 `walkDirRecursive` 可配置 `skipDir`，统一启动期与运行期规则。
- **验证与审计全绿**：先红 5/5 精准命中；3/3 变异反证全抓红；5 包 `-race`（`config`/`watch`/`core`/`api`/`cli`）0 竞态、`go build`/`go vet`/`staticcheck` 5 包 0 警告、`go test ./... -count=1` 全仓 17/17 包全 PASS、Skill 12 示例 `validate_dev.py` 12/12 PASS。

### 更早会话重点（2026-12-29：Batch 2.1 A-03-01 + G-06-01 + A-11-01 虚拟系统隔离双视图一致性）

- **A-03-01（`internal/extension/run_as.go`、`executor.go`）**：抽取唯一继承事实源 `EffectiveRunAsSpec` 与可注入 `curUID/curGID` 的纯决策函数 `resolveIsolatedCredentialSpec`（同时优化原方案纯 `mounts` 分支，消除非 root 仅切 `gid`/`groups` 误入 `nsenter` 硬报错与 `ResolveRunAs` 直读 `os.Getuid()` 盲区）；虚拟系统 User 模式在 root 下延迟透传至 `nsenter` 切根后查虚拟系统 `/etc/passwd` 与 `/etc/group`，非 root 宽松告警降级为 `nil`，空 spec 恒返 `nil` 守住 R-N1，纯 `mounts` 透传 spec 修复 `user: root + group: <non-zero>` 被 `IsEmpty()` 吞掉缺陷。
- **G-06-01（`internal/core/workdir.go`、`internal/api/resource_handler.go`）**：新增 `core.ResolveHostWorkdir` 与进程视图 `core.ResolveWorkdir` 显式隔离（全仓 5 处进程视图调用不变）；`resource_handler.go` 收敛单一 `fillServiceDiskStats` 替换 `PID==0`/`PID>0` 双分支重复逻辑，补齐 `Bsize>0`、防下溢与自定义未建宿主机目录回退。
- **A-11-01（`internal/nsenter/enter_linux.go`）**：`run()` 将 `dedupEnvLastWins` 移至 `resolveExecBinary` 之前，且 `resolveExecBinary` 移除首个 `PATH=` 处的 `break` 实现纵深 last-wins 一致性；同步 `.trae/skills/supd-service-extension-dev/references/02_extension_spec.md`。
- **验证与审计全绿**：先红 4/4 精准命中；3/3 变异反证全抓红（变异反证驱动增补 `/proc` 宿主机路径碰撞断言）；`go test -race -count=1` 4 包（含 `extension` 137.2s）、`unshare -rm` `TestIsolation`+`TestExecutorPivotRoot`（含 `CGO_ENABLED=0`）、`go build`/`go vet`/`staticcheck` 4 包、`go test ./... -count=1`（17/17 包）及 Skill 12 示例 `validate_dev.py` 全部通过。

### 更早会话重点（2026-12-29：Batch 1.2 H-06-01 虚拟系统 rootfs Fail-Closed 终审收敛）

- **SSOT 收敛（`internal/config/system.go`）**：新增 `ErrInvalidRootFS`、`isForbiddenRootFSTarget`、`checkAncestorSymlinks`（向上遍历全部已存在祖先，防 `systems/evil -> /etc` + `ssl/rootfs` 等绕过）与 `ValidateRootFSPath`（严格 Fail-Closed 并返回规范真实路径，仅普通缺失返裸 `os.ErrNotExist`）；`ValidateRootFSSymlink` 直接委托 `ValidateRootFSPath`，严格保留 `/etc/supd` 默认工作目录、合法外部目录软链及普通未创建 rootfs 配置校验兼容性。
- **终审落点与全入口对齐**：`internal/nsenter/enter_linux.go`（`setupVirtualSystemRoot` Sink 强制校验并规范 `newRoot`）、`internal/extension/executor.go`（`buildExecContext`）、`internal/core/launcher.go`（双路径统一复验消除缓存快照 TOCTOU，且用局部变量避免并发写共享 `sysEntry`）、`internal/cli/sys.go`（抽 `buildSysShellSpec` + `runSysClone` 前后校验 + `runSysImport` 建目录前与解压后双校验）、`internal/api/system_env_handler.go`（补齐 `importSystemFromArchiveFile` 建目录前置校验，抽 `sanitizeSystemErr` 结合 `config.SanitizeBaseDir` 按 `raw`/`Abs`/`EvalSymlinks` 长度降序统一脱敏 `staging`/`BaseDir`，并同步脱敏 `buildItem` `ParseError` 及 `service_operator.go`/`launcher.go`/`executor.go`）、`internal/watch/discovery.go` & `internal/cli/validate.go`（`ValidateRootFSSymlink` 前置于 `os.Stat` 并补齐目录模式断链与真实 tar CLI 回归测试）、`.trae/skills/supd-service-extension-dev/references/04_online_dev_guide.md` 同步。
- **验证全绿**：先红 6/6 精准命中；`go build ./... && go vet ./...`、`staticcheck` 7 包、`go test -race -count=1` 全部 7 受影响包（含 `extension` 136.6s）、`unshare -rm` `TestIsolation` + `TestExecutorPivotRoot`、`go test ./... -count=1`（17/17 包）与 Skill 12 示例 `validate_dev.py` 全部通过。

### 更早会话重点（2026-12-29：Batch 1.1 A-10-01 与 C-05-01 评估与修复）

- **A-10-01（`internal/store`）**：`store.go` 抽 `isExpectedBusinessError(err)` 统一豁免 `errRunNotFound` 与 `ErrTopicNotFound`，避免连续 404 误置 `store_unavailable` 且不误清除真实故障态；`writer.go` 调整 `writer.execute` 先完成 `recordFailure`/`recordSuccess`/`seq.Add(1)`/`signalChange` 再发 `c.result <- err` 消除同步读取竞态；修正 `TestNotifStoreErrorField` 与 `TestStoreErrorField` 反向固化夹具改用非法 `level` 触发真实 SQLite `CHECK` 约束失败，并新增 Store/HTTP 回归测试。
- **C-05-01（`internal/extension`）**：`dispatcher.go` 抽 `extensionEventTypeForState` 与 `buildExtensionTerminalEvent`，将 `TaskKilled` 映射至 `"extension_canceled"`（保留 14 种锁定事件集与 `terminal_state: "killed"`，未知态 Fail-Closed 映射 `"extension_failed"`）并透出非空 `ResultMsg` 至 `payload["error"]`；同步更新 `.trae/skills/supd-service-extension-dev/references/02_extension_spec.md`；新增表驱动单测、载荷契约单测与真实 `kill -9 $$` 端到端回归测试。
- **验证全绿**：先红验证精准命中；`go test -race -count=1 ./internal/store/... ./internal/notification/... ./internal/api/... ./internal/extension/...`、`go build ./...`、`go vet ./...`、`staticcheck` 4 包、`go test ./... -count=1`（17/17 包）全部通过。

### 更早会话重点（2026-12-29：两项 🔴 缺陷 D-07-01 与 F-01-01 评估与修复）

- **🔴 D-07-01（后端）**：`handleUpdateExtension` 拦截 `existing.Meta == nil`（422）并移除 `Version != ""` 旁路；`handleUpdateServiceExtension` 补 `meta.Name != extName`（400）；`CoreExtensionProvider.UpdateExtension` Sink 兜底全量校验（404 优先于 422，均返 `*errors.ServiceError`），`refreshDiscoveryMeta` 清零 `ParseError`；补全 `ext-a` 与 `testBuildMeta` 夹具并新增磁盘零修改/Sink 回归测试。
- **🔴 F-01-01（前端）**：保持后端 `ExtensionInfo.EnvPath` 契约不变，新建 `web/src/lib/extension-scope.ts` SSOT 并完成全仓详情路由收口；`EnvTab` 切用 `getExtensionEnvPath` + `initializedPath === effectivePath` 防跨作用域串写并同步失效列表缓存，`OverviewTab` 损坏态禁用启停并向 `EnvParamsDrawer` 透传 `serviceName`；`EnvParamsDrawer` 修复 M3 吞错与加载中切路径串传旧 `entries` 竞态；`audit-guards.test.ts` 固化 M1 棘轮守卫（覆盖模板与字符串拼接）。
- **验证全绿**：`go test -race -count=1 ./internal/api/... ./internal/config/...`、`staticcheck ./internal/api/...`、`go build/vet/test ./... -count=1`（17/17 包）、`tsc --strict`、`pnpm test -- --run`（21 文件 135/135）、`pnpm build`、`make build verify-embed`（`index-DDDIPGZV.js`）全通过。

### 更早会话重点（2026-12-29：主文档外记录与 17 项代码待办全部清零）

- **文档收口**：合并 `K-03-1` 至 `docs/需求规格说明_v1.7.md` §2.5.3；清空 `blockers.md`/`deviations.md`，删除临时过程文件 `docs/devlog/文档清理评估清单.md`，全仓 0 活动阻断、0 活动偏差、0 剩余待办。
- **代码收口（17 项全部闭环）**：完成 C 类 9 项（`C-01`～`C-09`）与 E 类 8 项（`E-01`～`E-08`），均通过静态审计与动态/竞态测试。

### 更早会话重点（2026-12-28：v0.4.0 正式升级发版）

- **触发**：用户要求「以出审计报告时的代码版本为基础评估测试，并组织一次深入而全面的真实运行测试以及 UI 测试，通过后升级到 0.4.0」。
- **基线核验**：完成 `2b79ffb` 至当前工作区 68 个变更文件的逐行评估与回归修复（3🔴/9🟠 彻底修复，`concurrency.go` 补持锁 TOCTOU 检查）。
- **验证全绿**：`go vet ./...`、`staticcheck ./...`、17/17 包单测、`extension -race`（136.605s）、前端 `tsc --strict` + Vitest 19/19 + `pnpm build` + `make verify-embed`（`index-C7aXTIr3.js`）、隔离真实运行 E2E 全项通过、真实 Chrome 159 CDP UI 13/13 通过（0 异常、0 `console.error`、登录后 0 意外 HTTP >=400）。
- **版本升级**：已按 `version-upgrade-guide.md` 更新 `README.md` 与开发日志至 `v0.4.0`。

### 更早会话重点（2026-12-28：v0.3.8 全量只读审计 63.84/100 + 报告评估与根因/重构分析）

- **触发**：用户「删除审计报告等所有过程性文件仅保留审计方案，逐项深入审计测试（严禁泛泛而过），形成详细报告，不直接修改项目」；随后「先推送 github，再评估报告是否合理真实、分析问题相关性、评估根因、分析是否需要重构」。
- **推送（前置）**：工作区 61 项未提交改动（2026-12-27 修复收口 + 治理层固化）经全门禁（17/17 包、tsc 0 错、vitest 123/123、verify-embed 一致）后提交 `832eac9` 并推送 `1371d0d..832eac9`。
- **审计结论**：**63.84 / 100，🟡 一般，阻塞发布**；**🔴3 / 🟠10 / 🟡51 / 🔵45（109 项）**；A/B/H 三类因含 🔴 熔断封顶 `0.30·W`。
  - 🔴 `B-03-01`：`*RunResult` 指针别名 → HTTP `json.Marshal` 与 `UpdateProgress` 并发写（主审 `-race` 复现 `DATA RACE @ task_history.go:156`）
  - 🔴 `H-06-01`：`:ro` 业务挂载只 remount 顶层（`MS_REMOUNT` 忽略 `MS_REC`），嵌套子挂载仍 rw（主审 `unshare -rm` 复现写入成功）
  - 🔴 `A-15-01`：扫描失败/symlink 服务目录被当合法 0 **写入 storage_cache**，配额 1MB + `on_disk_exceeded: stop` 完全不触发（主审 overlay 复现）
- **Phase 2 主审独立 E1 复现 8 项**：上述 3 项 + `A-06-1`（崩溃自愈应用 pending 违反 HD-2，OLD=3→NEW=2）/ `A-06-4`（删 `service.yaml` 静默停服且 `errors:0`）/ `A-08-5`（10Hz 持续写入 6s 零重载，对照组 500ms 正常）/ `A-05-01`（`retryAttempts=[1 2 3 0]`）/ `C-02-01`（stopping 中 start 阻塞 7024ms 后 202，规格要求 409）。自我证伪 3 项（N-03-01 剔除、E-EX-01 计数修正、O-05-01 结论改写）。
- **报告评估**（`tmp/audit/评估与根因重构分析.md`）：结论**合理真实**（三个 🔴 逐路径复核成立；6 项未亲核 🟡 抽验一致；M3 类漏报反向扫描 11 候选全为带错误返回，无漏报）；仅 4 处表述需收紧（3 个 🔴 措辞强度 + A-13-1/G-06-01 台账补录），不影响评级。
- **相关性（脚本实测，修正草稿高估）**：严格同根因 **18/109=16.5%**（5 链）、广义同层 **45/109=41.3%**、**完全独立 64 项=58.7%**；强相关簇仅 2 个（生命周期三实现、run 账本缺失）。
- **根因**：真根因 `R2` 生命周期 3 套并行实现（`.Transition()` **39 处仅 8 处门控=21%**、副作用 **12 处**分散、`api` 引 `core` **52 符号**）+ `R3` 失败/空类型不可区分；M0~M5 为放大器；`R5` 验证缺口（`enter_linux.go` 9.6%）是 3🔴 存活原因。
- **重构结论**：需要但**仅覆盖 8/109=7.3%**；3🔴 各 1~2 行可先止血（`task_history.go:73` / `enter_linux.go:434` / storage 扫描返回 err）；必须做的仅 `core/lifecycle.go` 唯一执行器（2~3 天）+ `RunEpisode` 账本（1~1.5 天）；90 项（82.6%）纯点修/补测；总计 P0→P3 约 6~7 天，P1/P2 前须先补回归测试。
- **合规**：全程只读，`git status --porcelain` 首末均 61 项、md5 `9829bef7...` 一致；E2E 用 `/tmp/supd-audit-wd` + 端口 17979，实例已停、临时件已清；omp 5 实例权限审批逐条过目（全部 `/tmp` 隔离副本测试）。
- **详情**：[notes/2026-12-28.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-28.md)

### 更早会话重点（2026-12-27：v0.3.8 审计 + 反复修补根因治理层固化）

- **审计结论**：v0.3.8（`1371d0d`）**90.43 / 100，🟡 一般（阻塞发布）**；**1🔴 / 3🟠 / 18🟡 / 22🔵**（44 项主问题）。
  - 🔴 `E-04-01R`：`ExtensionDetail` EnvTab `catch { return {content:''} }` 吞掉全部错误 + 保存无门禁 → E1 实测 294 字节 `env.yaml`（含 `EXT_PASSWORD: secret123`）被清空为 0；对照页 `ServiceDetail.tsx:335-355` 已有正确实现（仅 404 返空 + `throw` + 禁保存）。
  - 🟠 `R-03-01` 镜像 `USER supd` vs compose/README `--user 0:0` 且缺 §8.5 非 root 受限警告；🟠 `E-08-A` 浮窗 `include_recent=false` 丢弃终态；🟠 `C-02-01` `strings.Contains(err.Error())` 把 workdir 缺失误报为 executable not found。
- **交付前自查事故（已披露）**：报告叙事段 11 处数字停留升级定级前（95.42/🟢 等）、`6.1/6.2` 声明数与表行数不符、`score.md` 停留初版 97.14、90.46 依赖已清理的 `/tmp/score.py` 不可复现。已落盘 `rescore_v38_final.py` 重算 **90.43** + `report_selfcheck_gate.py` 5 项门禁全 PASS，报告新增 §九「交付后更正记录」。
- **治理层固化（用户四点决策全批）**：
  1. `AGENTS.md`：§4.1 第 3 步「同模式排查与对齐（强制）」；§4.3 **单点收敛义务**例外（≥3 处分散或两处行为不一致必须收敛，含三道边界）+ **禁止静默降级为可写回默认值**（三问判据）+ **禁止放松审计守卫测试**。
  2. `docs/devlog/anti-patterns.md` 新建：M0（元原因：治理条款阻止收敛）/ M1（SSOT 缺失）/ M2（点状修复未同层扫荡）/ M3（降级为可写回默认值）/ M4（两端契约只核一边）/ M5（规格明文无实现锚点）；每条含**实测过的检出命令** + 守卫映射。
  3. `audit_plan.md` 升 **v4.1**（子项数与计分公式不变、分数与 v4.0 可比）：不变量 11→13；嗅探库 19→22 类；问题卡片 +3 字段（同模式全仓清单/根因收敛方案/回归守护测试）；新增「根因条目」章节（M0~M5）；R-03 +3 必检锚点；Phase2 +偏差到期复检；L-03 +变异测试；Phase3 计分脚本必须落盘；Phase4 +报告自洽性脚本门禁。
  4. **两个 CI 棘轮守卫**（只降不升 + 变异证伪双向验证）：`internal/api/audit_guards_test.go`（错误文本匹配 ratchet 3+1 处、裸 `http.Error` 0 处）；`web/src/lib/audit-guards.test.ts`（catch-return-default 8 处、force-stop 无确认 2 处、`include_recent=false` 1 处）。
- **验证**：`go build`/`vet` OK、`go test ./... -count=1` **17/17 包**、`tsc --noEmit` 0 错、前端 vitest **18 文件 121/121**、`pnpm build` 内嵌哈希一致、报告门禁 PASS。
- **未修复**：全部业务缺陷（1🔴+3🟠+18🟡）仍在，须按报告 §九 优先级修复；修复时守卫会强制删除对应豁免条目。
- **详情**：[notes/2026-12-27.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-27.md)


### 更早会话重点（2026-12-26：R4 审计 16 项全量深彻修复与对抗式复审）

- **触发**：用户提交第 4 轮独立对抗评审审计报告（R4，16 项），指令「反复修复-审查-再修复，每发现一项及以上高危就追加一轮审计，直到不再发现高危问题；修复要深彻，不打补丁造成反复回归」。
- **Phase 0**：主 agent 逐条读取真实源码复核，R4 全部 16 项**确认为真**（不采信报告自述）。
- **2 🔴**：
  - `/api/files` 的 422 `FileWriteResponse`（顶层无 error/code/message）被 api-client 吞没 → `EditorTabs` 行内标红成为 100% 死代码。**根治**：新增 `web/src/lib/file-validation.ts` 单一真相源，`api-client.ts` 仅对 422 识别 `{saved:false,errors[]}` 并保留 `details.errors`，新增 `apiPutFile`；`EditorTabs`/`ServiceDetail`/`ExtensionDetail`（两处）/`EnvParamsDrawer` 全部接入，422 时写入 Monaco marker 并提示行号。
  - `StorageGuard` 扫描中途 `ctx` 取消仍提交残缺 `sg.entries`/清零 `quotaAlerted`/落盘/可能误停服。**根治**：`scanAndEvaluateServiceCtx` 在 `sg.mu` 后检查 `ctx.Err()`，取消即不提交不落盘不停服；`RefreshServiceCtx` 取消不落盘且仅全量成功单次落盘；`tickCheck`/`reevaluatePoliciesOnWake` 透传 ctx；删除死代码包装。新增真实 30000 文件中途取消测试并**变异验证**。
- **6 🟠**：`Bootstrap.Cleanup` 经 `ServiceRuntime.CloseAllLoggers()` 关闭生产路径日志器（消除 FD/goroutine 泄漏）；`ForceStopService` RLock 先放再 Transition；`startServiceLocked` 拒 `StateStopping`+检查 `Transition` 返回+`EventProcessStarted` 失败回滚（注销/关 checker/杀进程组/排空管道/异步回收）；`OrphanGuard` `lastServicePolicy` 在任何优先级判断**前**无条件刷新（命中 temp/whitelist 时也刷新）；`isManagedYAMLFile` 补扩展 `env.yaml`、自定义 `ExtensionDirs`、`moveDst` 拦截；新增 `identity-validation.ts`（严格对齐后端 `maxUIDGID`/uid≥1/gid≥0/groups>0/孤立 gid 拒）供 4 表单复用；**原子构建**：`pnpm build`→`go build -tags '!dev'`→新增 `make verify-embed`（实测内嵌 `index-Cp8s996a.js` 一致）。
- **6 🟡 + 2 🔵**：`CloseLogger` 去掉外层 select 叠加的 1.5s 双重等待与未启动 750ms 空等；`ServiceLogHub.AcquireWithConfig` 原子应用配置消除 `SyncServiceConfig`+`Acquire` TOCTOU；`supd validate` 对齐 `discovery`（skip `.bak`/点前缀/悬空链接/越界逃逸 + 补缺 `service.yaml` 报错 + `Abs` 相对路径 + 分段 scope 判定）；`TaskToast` `resultState:'failed'`（`'error'` 非法）；`Systems`/`MountListEditor` 8 处 danger 文本色→`text-error` 并加静态守护；`CloneSystem` `os.Lstat`+脱敏、`ErrSystemExists` 断言、`MaxBytesError→413`、Skill `meta.yml` 注释。
- **自查追加**（超出 R4 清单的同类漏网）：`parseGroups` 收紧 groups≥1 对齐后端；422 识别加 `status===422` 门限；`validate` 补 `isPreservedDataOnlyDirAt`（仅 data/ 残留静默、其余缺 manifest 报错）；`EnvParamsDrawer` 属 `/api/files` 保存入口一并接入；`startServiceLocked` 回滚补 `deleteCancelFuncOnly`。
- **验证**：`go build/vet` 0 警告、`staticcheck` 0 警告、`go test ./... -count=1` **17/17 包 ok**、`-race`（guard/logging/core/api）0 竞态、前端 `tsc --noEmit` 0 错 + `vitest` **116/116 PASS**、原子构建内嵌一致、2 项变异测试确认守护有效。
- **R2 复审**：4 个只读审计子代理全程处于多轮工具调用（>55 分钟未产出终稿，`output.txt` 仅 31 字节中止标记），已全部 `TaskStop` 中止、结论未采信；主 agent 亲自逐行复核 4 切片全部改动（15 处 `sm.Transition` 调用点锁序、`SetRotation` 关闭后安全、nil cfg、Close 幂等、后端身份规则对齐、`validate` vs `discovery` skip 规则），无新 🔴/🟠。
- **详情**：[notes/2026-12-26.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-26.md)

### 更早会话重点（2026-12-25：v0.3.7 两轮对抗式深审与 4 切片系统性彻底收口）

- **触发**：用户要求再次对修复质量做三维度独立评审（覆盖度/彻底度/新引入问题），深入剖析反复修补又出问题的根因并给出系统方案，随后指令「开始执行」。
- **四切片彻底收口**：
  - **切片 1（Core / Logging / Watch）**：`ServiceRuntime.CommitSnapshot` 补 `bindStateMachineMeta`（`SetPublisher` + `SetPIDProvider` 使热重载新服务发布含 `pid` 的 `service_state`）；`ServiceLogger.Close` 抽取幂等 `closePipes()` 消除正常 EOF 管道 FD 泄漏；`NewServiceLoggerWithHub` 判空 `slot == nil` 防 `CloseAll` 并发 panic；`RunLogHub.SubscribeRun` 取消时清理未注册槽位消除内存泄漏；`RemoveService`/`CloseAll` 等待在途 `s.closing` 屏障；`RecordDeathHistory` 修正为秒级；`Bootstrap.superviseService` 动态读取快照且 `SpawnNextSupervisor` 返回 `newCtx`；`ShutdownCoordinator` 委托 `rt.StopServiceLocked`；`ReloadServiceEnv` 补 `CommitPendingChanges`；`orphanGuardRef` 改用 `atomic.Pointer`；`SetConfigUpdatedHook` 同步 `rt.UpdateConfig`；`OnServiceUnloaded` 清理旧 `ServiceLogger`。
  - **切片 2（API / Guard / Config / CLI）**：`OrphanGuard` 统一 `recomputeTreeIgnoreStateLocked`（`matchesIgnoreCommand` + `"command_whitelist"` + 清 `AutoReapInSeconds`）；`mergeServiceYAMLAST` 规则 5/6 识别零值/空值；`file_gate` `DELETE services/<entry>` 先 `os.Lstat` 放行普通文件与 404、`lockManagedServiceForFile` 消除 `service.yaml` 删/移 TOCTOU、`handleMoveFile` 加 10MB 读上限、`handleValidateFile` 透传 `validatedPath`；`CloneSystem` 改为前置软链校验 + `.staging-clone-*` 原子重命名；`guard_handler` 接入 `RefreshServiceCtx`；`OnFailure` 改传 `context.Background()`；`cli/validate.go`/`discovery.go`/`export_handler.go` 统一 `ValidateServiceInDir`、`ValidateRootFSSymlink` 与软链扩展目录支持。
  - **切片 3（Frontend & Static Guards）**：`Extensions.tsx` cron 校验严格对齐 `robfig/cron/v3`（`dow: 0-6` + `MON-FRI`/`JAN-DEC`/`?` + 计算真实下次执行时间）；修复 `QUERY_KEYS.ORPHANS_OVERVIEW`（`['system-orphans']`）与 `UserMenu` 孤岛键；补齐 `ExtensionDetail`/`ServiceDetail`/`Files` 全量缓存失效；`MonacoEditor` 补 `filename` 依赖与 `startCol` 夹紧、`EditorTabs` 批量关闭清 markers；`ServiceTable`/`ExtensionDetail`/`ServiceDetail`/`Extensions`/`TaskToast`/`Operations`/`CronTasks` 全量统一 `getTaskStatusMeta`；`contrast.test.ts` 扩展全 Tailwind 色板禁令 + `query-keys` / `cron` 静态守卫测试（95/95 PASS）。
  - **切片 4（Docs / Build / E2E）**：同步 `需求规格说明_v1.7.md`（§2.6.5/§2.9.1/§2.17.1）、`.trae/skills/supd-service-extension-dev/`（`PUT /api/files` 契约、`env.yaml` 热重载矩阵、`supd validate`/orphan/cron 规则）、`deviations.md`（`DEV-032` 144 行）、`session-notes.md` 与 `notes/2026-12-25.md`；清理 `tmp/audit/`；重建 `web/dist` 与 `./supd`；全量后端/前端/Skill 12/12/真机 E2E 验收通过。
  - **第三轮对抗复审收口**：根治 `NewServiceLoggerWithHub` 二次取 slot 泄漏与 `enabled=false` 绕过、`RemoveService` 并发文件竞态、Logger 统一归口 `ServiceRuntime` 并先排空再删槽、三条启动/重启路径 `Register` 前置于 `EventProcessStarted`、`CoreServiceOperator` 接动态 `GetLaunchContext`/`GetServiceEntry`、`CloneSystem` `0755`+`409`、`OrphanGuard` 读 `lastServicePolicy`、`StorageGuard` 全量刷新与扫描响应 `ctx`、`cli/validate.go` 与 `discovery.go` 对齐、`ServiceForm` 模式感知校验、`ExtensionDetail` 接入 UTC+8 Cron 校验/预览、`TaskToast` 互斥图标与 `EditorTabs` 自动清 marker。
- **详情**：[notes/2026-12-25.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-25.md)

### 更早会话重点（2026-12-24 追加：v0.3.7 全量只读审计 — 70.51/100 🟡，3 个 🔴 阻塞发布）

- **触发**：用户要求「删除审计报告等过程文件仅保留审计方案；逐项细致深入审计和测试（严禁泛泛而过、严禁仅抽查）；深入底层排查是否需更深度重构；审后复查报告真实性；且本次只生成报告、不修改项目」。
- **方法**：先删 `tmp/audit/`（raw/results/WP 报告全部）仅留 `tmp/audit_plan.md`；主 agent 亲自主导（7 个子代理中途全部 `TaskStop`，其落盘结论仅在主审逐条复现后才采信）；Phase 2 对每条 🔴/🟠 真实实例复现（隔离副本 + 独立端口 19701–19713）。
- **3 个 🔴（全 E1）**：`D-04-01` 文件 API `DELETE`/`upload`/`move` 绕过状态守卫与内容校验（`DELETE /api/files?path=services/victim` → 204 且整目录含 `data/` 消失、进程仍 up；官方端点同场景 409）；`R-01-01` 新发现——首次出现的损坏服务使热重载 `BuildRestartEngine(cfg, nil)` nil 解引用 → 整进程 panic（`bootstrap.go:803`）；`G-01-EX-01` 新发现——`services/<svc>/current` 双 writer，轮转后扩展日志落归档 inode、归档清理后永久丢失（派生 1MB 上限下 current 达 2097153 字节、`logging.enabled:false` 失效）。
- **13 个 🟠（均实测）**：autostart `::notify::` 丢弃 / 日志器 fd 泄漏（2→1）/ 关机丢 `killed by signal` / 配额热变更不复检 / `escaped_running` 不可达 / 状态机 goroutine 泄漏（50 轮 +50）/ `Discovery` DATA RACE / 空归档 `entries:null` / `Close()` 丢 diskBuffer / 文件 API 直读日志 / settings env 漏校验（PUT 200→GET 500）/ `stop --all` 读错字段 / PUT 省略 `autostart` 翻 true。
- **误报纠正**：`N-05-01` 事件长轮询 300ms 为测量口径误报（实测 0.0008s）；`N-EX-04` 残留系他包实例，不采信。
- **10 类结构性根因**（均判需重构）：生命周期双实现、关机第三实现、日志多写者、多入口校验不对称、env 校验散落、`Config=nil` 未统一、后台无 panic 隔离（全仓 `recover()` 仅 1 处）、孤儿候选集分散、`meta` 后缀硬编码（`supd validate` 跳过 `meta.yml`）、配额判定三处时点不一致。
- **补漏与复查（用户第 4/5 点）**：首版 5 包中断 → 重跑三份缺口报告（806/981/832 行）后 🟠13→18、🟡24→45、🔵6→31；脚本按方案公式两遍重算（57.28→75.20→**70.51**）；撤销 `F-06-01` 误报、`N-EX-05` 降为 `关联：F-07-01`、`A-11-01` 移入人工裁决；**124 个 `文件:行号` 引用校验 0 无法解析 / 0 越界**，数字断言亲核（`recover()` 1 处、`time.Sleep` 144、`%w` 312/666）。
- **门禁全绿**（与本轮缺陷并存，说明缺陷落在测试盲区）：build/vet/staticcheck 0 警告、govulncheck 0 漏洞、16/16 包 PASS、7 包 -race 0 竞态、覆盖 64.3%、前端 tsc 0 错 + 80/80、Skill 12/12。
- **9 项人工裁决已闭环（写入报告第九节）**：①docker exec 代码不动/重写规格（并更正审计「判据不成立」的误推断——活跃 exec 根 `PPID==0` 天然不命中，与 exec 退出后被收养的后台孤儿是两类）②日志保持计入配额 ③rootfs 允许+Warn+危险根硬拒 ④runtime 别名温和正则 `^[a-zA-Z0-9][a-zA-Z0-9._-]*$` ⑤services-list 统一 10s+抽常量、调度器/staleTime 登记偏差 ⑥`pending_changes` 进 `ServiceSummary` ⑦`always_token` 升 error+锚点（**不做一键生成**）⑧顶栏状态感知菜单含条件登出 ⑨事件 details 只增不删。
- **详情**：[notes/2026-12-24.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-24.md)

### 更早会话重点（2026-12-24：v0.3.6 审计全量修复、二次深审与结构性根治收口）

- **触发**：评审并全量修复 `tmp/audit/审计报告.md`（v0.3.6 基线 83 项），随后对修复质量进行全面只读深审与 `unshare -rm`/overlay 实测，并针对暴露的 1 项 🔴 回归与多处结构性缺口执行 Phase 1～3 彻底根治。
- **核心结构性重构**：
  - `buildIsolatedCmd` 内聚 `ctx.Done() != nil` 成对 `CommandContext` + `cmd.Cancel`（删除 `readiness_script.go` 外部赋值，彻底消除 `A-07-002` 🔴 回归）；
  - `OrphanGuard` 增加 `g.mu` 保护的 `stopping bool` + `runBurstScan(ctx)`，消除 `burstWG.Add` 与 `Stop()` `Wait()` 竞态；
  - `RotatingLogWriter` 抽取 `bufferFailedBytesLocked`/`flushAndBufferLocked` 并接入 `rotate()`，真实 `/dev/full` ENOSPC 零丢缓冲；
  - 新增 `ExtensionMeta.IsEnabled()` 与 `ResolveExtensionMetaPath(extDir)` 单一真相源，全仓收口 11 个文件裸判与 `meta.yml` 兼容（覆盖发现/导入/文件校验/热重载白名单）；
  - `CronTrigger.GetRetryAttemptsForService` 删除无前缀旧键回退；`ValidateEnv`/`ValidateExtensionForScope`/`StrictUnmarshal`/`TimeoutOmitted` 部分更新保护全入口收口。
- **验收结果（全部实跑全绿）**：`go build/vet/staticcheck/govulncheck` 0 警告 0 漏洞；`go test -count=1 ./...` 16/16 包全 PASS；`unshare -rm TestIsolation` + `TestBuildIsolatedCommandContext` 全 PASS（1.343s）；前端 `tsc --strict` + 80/80 + `pnpm build`（14.32s）全 PASS；三次深审补齐 `run_reload.go`/`cron_provider.go` 服务级 `IsEnabled()`、`export_handler.go` 预览 `meta.yml` 及 `operation_registry.go`/`extension_handler.go` 统一写法后，受影响包 `-race` 与 `./supd` 重建全绿。
- **详情**：见 [notes/2026-12-24.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-24.md)。

### 更早会话重点（2026-12-23：v0.3.6 发版 — v0.3.5 六轮审计收口成果提交与 PATCH 发布）

- **触发**：用户要求「升级0.0.1小版本号，推送github」。工作区持有 2026-12-23 六轮审计全量修复的 132 项未提交改动，本次整体提交并发布为 `v0.3.6`（PATCH）。
- **版本升级**：`README.md` 3 处（Docker 拉取示例 2 + 项目状态表 1）→ `v0.3.6`；`docs/devlog/version-upgrade-guide.md` 变更记录追加 `v0.3.6` 条目；本文件「当前版本」「审计状态」与索引表同步。
- **发布前门禁（全部实跑）**：`go build ./...` + `go vet ./...` + `staticcheck ./cmd/... ./internal/...`（0 警告）；`go test ./... -count=1` **16/16 包全 PASS（2m16s）**；前端 `npx tsc --noEmit --strict`（0 错）+ `pnpm test` **12 文件 80/80 PASS**；`go build -ldflags "-X main.version=0.3.6"` 版本注入输出 `supd 0.3.6`；Skill 12/12 示例 `validate_dev.py` **0 错误 0 警告**。
- **详情**：见 [notes/2026-12-23.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-23.md)。

### 更早会话重点（2026-12-23：第六轮审计验收报告评估与全量收口）

- **触发**：评估 `tmp/audit-verify/审计验收报告-第六轮.md` 属实性与合理性，并对属实问题进行全面彻底修复且不引入新问题。
- **评估结论**：`RotatingLogWriter` `diskBuffer` 排空缺口（🟠）、6 项维护期暂缓未登记 `deviations.md`（其中 3 项为 🔵、3 项为 🟡）、`A-07-1` 持锁复检与 3 项前端断言缺守护均**属实合理**；§八-4「`ci.yml` Actions 版本未对齐」为**过时项**（第四轮已对齐）。另在核查时额外发现 `rotate()` 重开 `LogWriter` 漏绑回调与 `Close()` 持 `r.mu` 等待 `<-w.flushDone` 的潜在死锁风险并一并根治。
- **核心修复**：
  - `internal/logging/writer.go` & `rotate.go`：新增 `onFlushTick`、`stopFlushLoop()` 与 `openWriter` 统一绑定；`Close()` 锁外停 `flushLoop` 后持锁 `drainDiskBufferLocked()` 再关文件；`onFlushTick` 用 `TryLock()` 无死锁排空静默恢复期缓冲；`disk_check_test.go` 新增 `TestRotatingLogWriter_CloseDrainsDiskBuffer` 与 `TestRotatingLogWriter_QuietRecoveryTickDrainsDiskBuffer`。
  - `internal/core/audit_v035_regression_test.go`：新增 `TestRunSupervisor_LockRecheckPreventsResurrection`（覆盖 `down` 状态与 `ctx` 取消双场景）。
  - `web/src/pages/{ExtensionDetail,Extensions,Settings}.tsx` + `audit-v035-regressions.test.ts`：零行为变更导出纯函数并新增 8 条前端回归断言（覆盖 `E-03-01`、`E-03-02` 真实 `QueryClient` mutation、`F-06-01`）。
  - `docs/devlog/deviations.md` 补登 `DEV-029`～`DEV-035`；`scripts/build-wolfi-rootfs.sh` 增加 `WOLFI_BASE_IMAGE` 覆盖。
- **验收（全部真实实跑全绿）**：前端 `tsc --strict` 0 错、`pnpm test` **80/80 PASS**、`pnpm build` 19.85s；`go build ./...` + 重建 `./supd` + `go vet` + `staticcheck` 0 警告；`internal/logging` & `internal/core` `-race` 0 竞态；全量 `go test ./... -count=1` **16/16 包全 PASS（2m16s）**。

### 更早会话重点（2026-12-23：第六轮全面审计验收 — 三维度独立核验，发现 1 项新回归 + 6 项登记缺口）

- **触发**：用户要求对新一轮审计报告的修复做全面审计与测试，三项重点：① 修复质量是否全面彻底、路径是否最佳；② 修复范围是否覆盖四色无遗漏；③ 是否引入新问题、防回归。
- **方法（全程只读，仓库零改动）**：门禁实跑 + `go test -overlay` 仓库外探针 7 组 + **变异测试**（回滚生产代码看测试是否真失败）+ A/B 基线二进制 + 真实实例 E2E + WCAG 实算 + 真实 `yaml`/`@tanstack/query-core` 复现。`git status` 首末均 130 项、md5 `fa8a875b…` 一致。
- **门禁（全绿）**：`go build`/`go vet`/`staticcheck` EXIT=0；`go test ./... -count=1` **16/16 包 ok**；7 包 `-race` **0 竞态**；前端 `tsc --strict` 0 错、`pnpm test` **72/72 PASS**、`pnpm build` 15.77s 0 warning；A/B 54 个 yaml `validate` **判决逐项一致**。
- **🔴/🟠 实证（22/22 生效）**：`E-04-01` `key={name}` 根治串写；`A-08-1` 5 探针全过（in-base symlink 嵌套捕获/运行期新建捕获/逃逸不监听/环不挂起/基线无回归）；`A-15-1/2/4` 稀疏 0/硬链接去重/预算不误触发；`F-07-01` **基线 495-499 vs 修复 1495-1499**；`G-01-01` 4000 行 ENOSPC 保留 1000 行、恢复保序、并发无死锁；`H-06-1` 拒逃逸且不误伤；`K-02-1` hard=400 三态全对；`P-03-01` `events.log` 落盘。前端：`E-03-01` 真实 yaml 旧 map=0/新保留 `enabled:false`+未知字段；`E-03-02` 真实 query-core `throw`→success=0 error=1；`E-EX-01` 10/10 往返；`E-04-04` 51 配置 0 未列键；`E-06-01` 2.43→7.35/5.36。
- **变异测试**：`H-07-1`/`K-02-1`/`A-07-1` 清理分支/`A-15-1`/`A-15-2`/`H-06-1`/`D-07-01` 回滚后均 **FAIL**（守护有效）；`A-07-1`「持锁复检」回滚仍 PASS（**无守护**）；`E-03-01`/`E-03-02`/`F-06-01` 仍无前端断言。
- **新发现（🟠）**：`internal/logging/rotate.go:175-182` `Close()` 不写回 `diskBuffer`，5s tick 成功路径亦不排空 → 「磁盘满→恢复→Close」与「磁盘满→恢复→长期无新日志」**稳定丢 1000 行**（探针 file=0；有写入时正常 1001 行）。基线同样不写回但缓冲恒空故不可见，属 `G-01-01` 修复后新暴露。建议 `Close()` 内 `FlushChecked`+`writeDirect` 排空（约 8 行）+ 补 2 测试。
- **四色覆盖**：🔴1/1、🟠22/22、🔵20/20 已处置；🟡 **77/83**——`O-01-001`、`O-03-001`、`I-03-001`、`L-03-001`、`F-07-02`、`M-04-001` 六项「维护期暂缓」**既未实施也未登记 `deviations.md`**（已核实反向依赖仍在、`slog.Warn` 170/261、142 处 `time.Sleep`、全量 `yaml.Marshal`、`run.go` 未拆分），属 `AGENTS.md §6` 流程缺口。
- **误报复核**：`D-05-01` 独立验证**确为误报**（`queries.go:171` `out := []TopicItem{}` 非 nil；provider 显式空切片；handler 有 nil 兜底）。
- **报告**：`tmp/audit-verify/审计验收报告-第六轮.md`（九章）。**遗留**：① `Close` 排空缺口；② 6 项偏差登记；③ `A-07-1` 持锁复检 + 3 项前端断言缺守护；④ `wolfi-base` digest 未固定。

### 更早会话重点（2026-12-23：v0.3.5 全量只读审计 — 18 类 107 项 Phase 0～4，72.90/100 阻塞发布）

- **触发**：用户要求「删除审计报告等过程文件，仅保留审计方案，然后根据审计方案逐项审计，严禁泛泛审查，要进行全面细致深入的审计和测试，不修改项目，生成详细的审计报告，控制 omp 并发在 5 个以内」。
- **范围与方法**：先删除 `tmp/audit/`（旧报告+raw+results 全部）与 `tmp/review-20261222/`（5 份历次复审报告），仅保留 `tmp/audit_plan.md`。按方案执行 Phase 0（主 agent 串行采集 21 份工具链原始输出）→ Phase 1（8 工作包 omp 并行，**并发严格 ≤5**）→ Phase 2（4 路独立交叉核验）→ Phase 3（主 agent 亲自确定性计分）→ Phase 4（汇总报告）。
- **结论**：**72.90 / 100（🟡 一般）**，🔴1 / 🟠22 / 🟡83 / 🔵20 = **126 条主问题**，另 12 条规格疑点待人工裁决。**存在 1 个 🔴 → 按方案全局限定最高 🟡、阻塞发布**。
- **唯一 🔴**：`E-04-01` — `ServiceDetail.tsx:239` 的 `configInitialized` 永不复位 + `:236` effect 依赖仅 `[searchParams]` + `router.tsx:44-46` 无 `key` → 从 `/services/a` 切到 `/services/b` 后配置编辑器仍显示 A 内容，保存写入 B 的 `config_path`（跨服务配置串写）。主 agent 与 Phase 2 独立确认。
- **核心 🟠（均经 Phase 2 复核，多项 E1 实测）**：`F-07-01` `supd logs` 把游标 API 当尾部快照（713 行实测返回 OLD-498~500、`--since` 空）；`G-01-01` 磁盘满日志静默丢弃（`wrote=100299 diskBuffer.Len=0`）；`A-15-1/2` 稀疏文件按逻辑大小/硬链接重复计费（可误停服）；`H-07-1` `CleanupForSystem` 缺 `!t.Ignored`；`A-07-1` 手动停止后 `resurrected ... while state=down`；`A-07-2` 总超时后等 `Background()` 无界阻塞；`H-06-1` symlink source 逃逸；`A-08-1` symlink 监听缺失；`A-03-EX-06` 隔离路径 env 不去重；`D-07-01` `/config` 校验不对称；`K-02-1` timeout 硬编码 600；`E-02-01/02`、`E-03-01`、`E-04-02`、`E-05-01`、`E-06-01`（2.43:1）、`E-10-01`、`P-03-01`（`events.log` 未落盘）、`R-02-001`（导入非事务 SIGKILL 残留 4770 文件）、`R-03-001`（镜像非 root vs 文档）。
- **方法论教训**：主 agent 曾建议将 WP2-EX-01（`groupByService` append 别名）升 🔴，**Phase 2 追全仓调用图后否决**（`findMatchingExtensions` 在 `service_lifecycle` 只匹配单服务 → 多服务分支不可达），降 🟡。**单探针可复现 ≠ 生产可达，评级必须追调用图**。另：主 agent 台账曾误记「WP1 引用 `stop.go:276-286`」，实为台账笔误（WP1 正确引用 `stop.go:128-138`）。
- **合规**：全程只读，`git status` 首末均为空；唯一例外 WP5 一次 `curl -o idem.$i` 误写仓库根（已移至 `/tmp` 并复查干净，WP5 报告如实披露）。omp 三次因上游超时触发 `cancel`+`-s` 续接（保留上下文），全部正常交付。
- **交付物**：`tmp/audit/审计报告.md`（289 行九章）、`tmp/audit/results/`（8 WP + 4 Phase2 + `score.md` + `MAIN_verification_ledger.md`）、`tmp/audit/raw/`（21 份）。
- **详情**：见 [notes/2026-12-23.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-23.md)。

### 更早会话重点（2026-12-22：v0.3.5 发版 — v0.3.4 四轮审计收口成果提交与 PATCH 发布）

- **触发**：用户要求「升级一个 0.0.1 小版本号推送 github」。工作区持有 2026-12-22 四轮审计全量修复的 98 项未提交改动（此前各轮均标注「未提交/未发版」），故本次为把这些已验收成果整体提交并发布为 `v0.3.5`（PATCH）。
- **版本升级**：`README.md` 3 处（Docker 拉取示例 2 + 项目状态表 1）→ `v0.3.5`；`docs/devlog/version-upgrade-guide.md` 变更记录追加 `v0.3.5` 条目；本文件「当前版本」与索引表同步。
- **发布前门禁（全部实跑）**：`go build ./...` + `go vet ./...` + `staticcheck ./cmd/... ./internal/...`（0 警告）；`go test ./... -count=1` **16/16 包全 PASS**（含 extension 134.6s / core 42.4s）；前端 `npx tsc --noEmit --strict`（0 错）+ `pnpm test` **66/66 PASS** + `pnpm build`（19.3s）；`go build -ldflags "-X main.version=0.3.5"` 版本注入输出 `supd 0.3.5`；Skill 12/12 示例 `validate_dev.py` **0 错误 0 警告**；`supd` 二进制重建 24MB 嵌入最新前端。
- **未完成项**：`pnpm audit --audit-level=high` 在本机不可执行——私有镜像源 `registry.npmmirror.com` 未实现 `/-/npm/v1/security/advisories/bulk` 端点（`ERR_PNPM_AUDIT_ENDPOINT_NOT_EXISTS`），依赖性安全状态沿用 12-22 会话已记录的「高危归零、仅剩 6 moderate」结论，本次未重复验证。
- **详情**：见 [notes/2026-12-22.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-22.md)。

### 更早会话重点（2026-12-22：v0.3.4 第四轮审计收口与四色绝对归零）

- **范围**：评估并修复 `tmp/review-20261222/审计报告-第四轮.md` 全部 3 项新增问题（`NEW5-01` 🟡、`NEW5-02` 🔵、`NEW5-03` 🔵）。
- **核心修复**：同步 106 端点（含 `/api/health/`、`/api/auth/verify/` 尾斜杠兼容路由）至 `docs/需求规格说明_v1.7.md §2.6.5`、`AGENTS.md`、`deviations.md DEV-008`、`server.go:357` 及 Skill 文档，并收紧 `TestRouteCount` 为精确 `!= 106`；将 `useEscapeKey.ts` 升级为单一全局监听器 + 挂载层级栈（零调用方改动）；新增 `useEscapeKey.test.ts`（5 项用例）。
- **验收**：前端 `tsc --strict` + 66/66 单测 + `pnpm build`（0 warning）、后端 `go build ./...` + `supd` 重建 + `go vet` + `staticcheck`（0 警告）+ `internal/api -race`（0 竞态，精确校验 106 路由）全绿。四色问题归零（🔴0/🟠0/🟡0/🔵0）。未提交/未发版。
- **详情**：见 [notes/2026-12-22.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-22.md)。

### 更早会话重点（2026-12-22：v0.3.4 第三轮审计评估与四色问题彻底清零）

- **范围**：逐项评估 `tmp/review-20261222/审计报告-第三轮.md`，修复全部属实残留问题并澄清报告中的 2 处过时/误报断言。
- **核心修复**：`D-02-1`（`middleware.go` `path.Clean` + `server.go` 显式注册 `GET /health/` 与 `POST /auth/verify/`）、`OBS-01` 兜底路径（`bootstrap.go`/`service_operator.go` `writeServiceLog` 尊重 `logging.enabled: false`）、`isBenignPipeErr` 补 `io.ErrClosedPipe`、`E-10`（新增 `useEscapeKey` 并为 10 个前端文件手写弹窗补齐 `role="dialog"`/`"alertdialog"`、`aria-modal`、`aria-label` 与 Escape 支持）、`I-04`（清理 Go 8 文件 + 前端 6 文件开发过程节点编号注释）、`deviations.md` 登记 `DEV-012`～`DEV-016`（含 `D-05-3`/`G-01-1`/`J-02`/`J-03`/`LogPath()`）；补齐 `D-02-1`、`OBS-01` 兜底（双路径）与 `isBenignPipeErr` 回归测试。
- **澄清**：报告称缺失的 `NEW-01`/`NEW-02`/`WP1-01` 回归测试实际已在仓库中；`LogPath()` 被 3 个测试文件引用 10 处，保留不删。
- **验收**：前端 `tsc --strict` + 61/61 单测 + `pnpm build`、后端 `go build ./...` + `supd` 重建 + `go vet` + `staticcheck`（0 警告）、受影响 6 包 `-race`（0 竞态）、全量 `go test ./... -count=1`（16/16 包，2m16s）全部通过。未提交/未发版。
- **详情**：见 [notes/2026-12-22.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-22.md)。

### 更早会话重点（2026-12-22：v0.3.4 第二轮复审问题核实与彻底收口）

- **范围**：评估并收口 `tmp/review-20261222/复审报告-第二轮.md` 全部属实问题（`OBS-01`、`OBS-02`、`K-01-1` 文案、`NEW-01`/`NEW-02`/`WP1-01` 回归测试缺口）。
- **核心修复**：`NewServiceLoggerWithEnabled` 实现 `logging.enabled: false` 懒创建（不建目录/0 字节文件/空转 `flushLoop`，仍解析 `::notify::`，热启用后按最新轮转参数落盘），`bootstrap.go`/`service_operator.go` 4 处启动与重启路径接入；删除死代码 `OrphanGuard.SetNoPID1`；修正 `service_validate.go:114` `command[0]` 校验文案；补齐 `TestServiceLogger_DisabledLazyOpen`、`TestRunValidate_ConfigExtensionHardLimit`、`TestBootstrap_UpdateServiceLoggersAndDisabledNoFile` 与 `TestOrphanGuard_NoPID1SkipsSubreaper`（干净子进程校验内核态 `PR_GET_CHILD_SUBREAPER == 0`）。
- **验收**：`go build ./...`、`go vet ./...`、`staticcheck ./cmd/... ./internal/...`、6 受影响包 `-race -count=1` 与全量 `go test ./... -count=1`（16/16 包）全部通过。未提交/未发版。
- **详情**：见 [notes/2026-12-22.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-22.md)。

### 更早会话重点（2026-12-22：v0.3.4 审计报告复审纠偏与全量修复收口）

- **范围**：逐项复审 `tmp/audit/审计报告.md`（66 项 + 10 项裁决），纠偏 7 处定位/漏报/根因偏差，剔除 16 项误报/有害/过度重构项，按用户裁决完成全部 **4🔴 + 9🟠 + 32 合理🟡 + 1🔵** 修复、文档与 Skill 同步及全量验收。
- **核心修复**：`C-04` 损坏服务不建状态机且 `start` 返 422；`B-06-1` 补 `bootstrap.go:493/873/908` 与 `export_handler.go:714` `SystemsSnapshot()`；`A-15-1` StorageGuard 一次性基线首扫 + 跨重启累计 + 小配额自适应 + 前端待扫描徽标；`D-04-1` 顶层目录 `DELETE`/`MOVE` 403 + `H-04-1` 400/500 绝对路径脱敏；`WP2-01` `enabled:false` 门控 + `WP2-08` 复合幂等键 + `K-04-3` `SetExtensionHardLimit` 移出 `ValidateConfig`；`WP1-EX-02/03` 关机超时 `KillAllRunning()` 与 `pre_stop` 透传 `totalCtx`；`WP2-04` 试运行 `timeout_seconds` 全栈补齐、`WP2-03` 不落盘不入历史、`WP2-06` `OnStart` 推进 `running`、`WP2-07` `TopicKindSystem`；`K-04-2` `ServiceLogger` 真热更新、`A-08-1/2` symlink 发现与 `SkipDir`、`A-11-1` `ST_RDONLY` 校验；`M-01`/`D-03-1`/`D-05-1/2`/`M-05`/`M-08`/`H-07-1`（`IoctlGetTermios` 真 TTY 检测）；`M-11` 前端依赖升级（`pnpm audit --audit-level=high` 归零）+ `E-06`/`I-02`/`M-09`/`R-03`。
- **详情**：见 [notes/2026-12-22.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-22.md)。

### 更早会话重点（2026-12-21 追加：v0.3.4 基线全量审计，只读未改码）

- **范围与方法**：按 `tmp/audit_plan.md` v4.0（18 类 107 项）对 `v0.3.4`（`f38b209`）执行只读审计。先删除历史审计/修复过程文件（`tmp/audit/` 全部）仅保留方案；Phase 0 采集 `go build/vet/staticcheck/govulncheck/gocyclo/errcheck/deadcode`、全量 `-race -count=3`、覆盖率、前端 `tsc+61 测试+build`、`unshare -rm` 隔离测试、`chi.Walk` 路由枚举、依赖可升级清单（`raw/00～18`）；Phase 1 五工作包并行 + WP6/7/8 由主审以浏览器/CLI/脚本直查覆盖；Phase 2 对每个 🔴/🟠 独立复现（overlay `-race`、真实实例、规格逐条对照）；Phase 3 逐子项计分。
- **结论**：**63.18/100（🟠 较差），不具发布条件**。
  - **4 🔴**：`B-06-1` `DiscoveryResult.Systems` 字段 DATA RACE（overlay 独立复现）；`A-15-1` 防爆盘 `on_disk_exceeded:stop` 在「历史填充 + 低新写入」永不触发（配额 1MB/实际 5MB，70s 仍 `up`，手动 refresh 才停）；`D-04-1` `DELETE /api/files?path=services` 204 清空 9 个服务目录、绕过「必须 down/failed」校验并删 `data/`；`C-04/WP1-EX-01` 热重载后新建损坏服务 `POST .../start` → nil panic 500（栈 `service_operator.go:224`）。
  - **9 🟠**（均可复现或规格明确违背）：`WP2-01` `enabled:false` 扩展仍执行（`DISABLED EXTENSION RAN`，违反 §2.2.14）；`WP2-08` `Idempotency-Key` 未绑 operationID（fail-demo 被 check-software 结果吞掉，从未执行）；`K-04-3` validate 纯校验经子目录同名 `config.yaml` 污染全局扩展硬上限（900s 立即被判 `<=601`）；`WP1-EX-02` `pre_shutdown` 扩展关机后残留（钩子 ctx 来自 graceCtx，来不及 5s SIGKILL；API 触发路径会被杀）；`M-01` `supd start --all` 不跳 `autostart:false`；`D-03-1` `changes` wait 30s vs 实测 events 60s；`D-05-1` 全新空工作区 diagnostic 4 数组为 null；`H-04-1` 文件 API 与 `start` 400 分支回显绝对路径；`M-11` `pnpm audit` 18 high + 1 critical。
  - 🟡47 / 🔵6（热重载漏分类 `ui.*`/`env_files`/`runtimes`/`system description`（实测生效但无提示）、服务 `logging` 标立即生效但需重启、`http_listen` 无格式校验、`command` 尾部空元素、symlink 服务目录静默消失、CLI 风格、i18n 死键、CI 硬化、`__pycache__` 入库 等）。
- **验证基线（全绿）**：build/vet/staticcheck 0 警告；`go test -race -count=3` 16/16 包 0 竞态；`govulncheck` 0 可达漏洞；前端 `tsc --strict` 0 错 + 61/61 测试 + build 0 warning；`unshare -rm` 隔离 4/4 PASS；Skill 12/12 示例 0 err/0 warn；`chi.Walk` 104 端点与规格一致；26 错误码逐码一致。
- **产物**：`tmp/audit/审计报告.md`（9 章，含 4🔴+9🟠 完整卡片、🟡/🔵 汇总、10 项人工裁决、误报剔除台账、修复路线图）+ `tmp/audit/results/`（WP1～WP5 + MAIN + PHASE2 + score）+ `tmp/audit/raw/`（21 份原始输出）+ `tmp/audit/patchtests/`（2 条补齐用例 + README）。**仓库 `git status` 全程干净（仅 devlog 归档改动）。**
- **补证（2026-12-22）**：定向 `-race -count=10` **6 包 × 10 轮全部 0 竞态**（core 421.6s / extension 1352.2s / api 155.3s / watch 96.5s / store 60.8s / guard 1.2s，`raw/19`、`raw/20`）；另以 overlay 实跑补齐 WP1 自述三处缺口——30 次重启循环 fd 15→15（delta=0）、11 个 ProcessManager 方法逐方法锁映射复核（持锁零阻塞 I/O）、`ReapOrphans` 两正向分支（owner 存活→跳过 / 确认孤儿→SIGKILL）新写用例均 PASS。补齐项均未改变结论（63.18/100），但把三项取证等级由 E2 提到 E1。
- **方法论教训**：曾以钟表时间（95～110 分钟未落盘）向 WP1/WP2 发「最后通牒」并要求「3-5 行 + 未完成标注」——**判断依据错误**（延迟主因是模型 API 往返，实测 WP1 16.6M token/163 调用、WP2 16.9M/115、WP4 64M/316），且**降低验收标准违背用户要求**。两包最终仍 7/7、8/8 子项齐备（侥幸未损）。后续应改为「按子项计数汇报进度」，永不因耗时降低审查标准。

### 更早会话重点（2026-12-21：v0.3.4 四轮复审全量收口、全量动态测试通过并发布）

- **四轮复审收口**：第三轮遗留的 API 路径 `TimeoutOmitted` 缺口已用双层防护补齐（`extension_handler.go` 4 处写路径记标记 + `marshalExtensionMetaYAML` 副本清零不固化 600），`ci.yml` 增加 `staticcheck` 与 `go test -race`；前几轮已修项（`classifyServiceChange` nil 守卫、`ignore_commands` 升级兼容、`D-07-2` 改 `ConcurrencyManager` 全路径、`EX-2` 关机侧共享锁、`reapProcessBounded` 真 `Wait()`、`log_max_*` `SetRotation`、`shutdown_grace` 读最新值、`A-14-3` 策略快照、`D-03-2` 头部截断分页、`D-05-1` 空切片、`E-03-2` JSON tag、`A-03-4` 清空前置、`H-01-1`/`A-12-1` 误伤、`N-04-1` 列表 UI、`A-14-2` 仅信 comm）全部在位且未回归。
- **全量动态测试（71 项 E2E 全 PASS）**：真实实例 `:18080` 覆盖 A~L 十二组——基础/系统状态/settings、服务生命周期（start/restart/stop/history/resources）、扩展（列表/详情/status 统计/on_demand/dry_run 不入历史）、任务历史、事件与通知（recent/events/topics/changes）、操作中心、文件与上传（树/读/validate/路径穿越 403/D-06-1 双端点 413）、设置与热重载（log_level/reload error_details/runtimes）、安全边界（服务名穿越/非法名/信号黑名单/白名单语义）、孤儿与存储守护、虚拟系统、CLI 契约（validate/status/orphans/version）。专项 🔴 复测：`A-13-EX-1` 双实例 flock 拒绝、`D-06-3` 40MB 上传 TMPDIR 零残留、`A-14-1` 脱管子进程 stop 261ms、`A-03-1` 超时+取消 1s 内终态且零残留、`D-07-2` cron 整分触发后删除 409、`EX-2` 8 并发 reload 零 panic、SIGTERM 优雅退出且端口释放、重启后服务/扩展/校验全部恢复。
- **Skill 与发布**：`validate_dev.py` 12/12 示例 0 错误 0 警告；`README.md`/`version-upgrade-guide.md`/`session-notes.md` 升级至 `v0.3.4`。
- **残留说明**：`A-14-5` guard 核心分支覆盖与 `coverage.yml` `touch` 占位仍为既知可延后项（非本轮回归）。

### 更早会话重点（2026-12-20：125 项审计报告全量 P0/P1/P2 修复、Go 1.26.12 升级与 v0.3.2 发布）

- **全量修复与裁决落地**：独立评估 `tmp/audit/审计报告.md` 125 项发现 + 18 项人工裁决，剔除误报（`A-02-2`/`M-05-1`）与重复项后，按用户确认的全部建议完成 P0/P1/P2 全量修复——涵盖后端并发安全（`ExtensionProvider`/`SettingsProvider`/热重载）、原子写与 `0600` 权限、26 码红线、服务级扩展作用域隔离、`RestartConfig *int` 与生命周期钩子、护卫引擎锁解耦与只读快照、扩展 10MB 截断与重试计数、CLI 202/204/503 与日志游标解码、前端无损 YAML 编辑/Web UI Token 轮换/Orphans 二次确认与语义主题变量、以及 Go `1.26.12` 升级与 LXC `SHA256SUMS` 校验。
- **验收与发布（v0.3.2）**：清理 `tmp/audit/`、`.workbuddy-ai/` 与残留 `api.test`（保留 `tmp/audit_plan.md`）；前端 `tsc --strict` + `vitest`（61/61 PASS）+ `pnpm build`、后端 `go build` + `go vet`（0 警告）+ `staticcheck`（0 警告）+ `govulncheck`（0 漏洞）、16/16 Go 包 `go test -race -count=1` 全 PASS、12/12 Skill 示例 `validate_dev.py` 全 PASS、实机 9/9 动态 E2E 全 PASS、版本注入验证 `supd 0.3.2`；同步 `README.md`/`version-upgrade-guide.md`/`session-notes.md` 升级至 `v0.3.2`，提交并推送 `main` 与标签 `v0.3.2` 至 GitHub。详情见 [notes/2026-12-20.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-20.md)。

### 更早会话重点（2026-12-16：需求规格说明书升级至 v1.7）

- **规格重构与正文整合**：将 `docs/需求规格说明_v1.6.md` 升级为 `docs/需求规格说明_v1.7.md` 并移除旧版，把散落的补丁标签（`v1.6 新增`/`D1~D10`/`7→8 Tab`）与文末补丁附录（决策备忘、修订记录、v0.3.0 增量附录、实现优先级）全部清理或合并入正文，在补全内容的同时精简篇幅减少上下文占用。
- **代码对齐修复与表单补齐**：修正 `auth_mode`/`auth_token`/`local_networks` 为立即生效、WebUI 统一为 10 Tab（含 `/orphans`）、API 端点清单对齐 104 个端点与 PSS/护卫响应结构、CLI 移除不存在的 `--daemon`/`--systemd`/`reload --service` 并补入 `supd orphans` 与 `--reveal`/`--description`、清理 §2.9.12 `shadcn/ui` 残留、技术栈与 16 个 `internal/` 包与 `go.mod` 完全一致；同时在前后端（`internal/api/service_handler.go`、`ServiceForm.tsx`、`Services.tsx`、`ServiceDetail.tsx`）补齐 `max_dir_size_mb`/`on_disk_exceeded`/`orphan_policy` 可视化表单控件与接口透传；在 `/mnt/inas/dev/toolchain` 统一通过 `mise` 安装 Go `1.25.14` 工具链并完成全量构建与 `-race` 测试。详情见 [notes/2026-12-16.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-16.md)。

### 更早会话重点（2026-12-16：容器孤儿进程治理、多进程 PSS 资源重构与低唤醒目录防爆盘 v0.3.0）

- **功能落地与存量加固**：新增 `internal/guard/`（`env_detect.go`/`proc_snapshot.go`/`orphan_guard.go`/`storage_guard.go`），实现多信号容器自动探测、事件驱动+60s/10s 自适应巡检、Mount NS Inode + `SUPD_ORIGIN` 血缘溯源、默认 `reap_residual` 自动清理 + `cleanup_on_service_stop` 连带清扫 + 关机收尾清扫、单遍 `/proc` 多进程整树 `smaps_rollup` PSS 物理内存统计与 Cgroup 限额视图、零空转唤醒目录空间防爆盘（`Statfs` + `/proc/io` 写触发 + `Blocks*512` 有界单飞扫描 + `Deleted-but-Open` 句柄泄露检测）；修复 `os.Pipe` 孤儿继承致扩展死锁与 `ServiceLogger` 泄漏、`readiness_script`/`rootfs` `managedPID` 补全、虚拟系统 `/tmp` `tmpfs_size_mb` 默认 512MB 防 OOM、Subreaper 与 `RLIMIT_NOFILE` 前置至 `bootstrap.Run` 前；新增 6 个 API、顶层 `/orphans`「进程治理」页与 `supd orphans` CLI。
- **验收与升级**：`go vet ./...`（0 警告）、`staticcheck ./...`（0 警告）、全量 16/16 Go 包 `go test -race ./... -count=1` 全绿（0 竞态）、`cd web && npx tsc --noEmit --strict && pnpm build && pnpm test`（60/60 PASS，0 warning）、`validate_dev.py` 12 示例 0 错误 0 警告、实机 `supd 0.3.0` 动态 E2E 全绿；升级至 **`v0.3.0`**。详情见 [notes/2026-12-16.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-16.md)。

### 更早会话重点（2026-12-16：18 类 100 项全面审计、全量整改与 v0.2.2 升级）

- **全量整改**：核实并修复本次审计发现的全部 🔴/🟠 及排期建议项——共享 `DiscoveryResult.Systems` 跨锁 Data Race（新增 `SystemsSnapshot`/`SetSystems`）、`StartProcess`/`StartIsolatedProcess` 改用显式 `os.Pipe()` 彻底解决 `cmd.Wait()` 提前关闭管道致短脚本输出丢失与 `-race` 偶发失败、CLI 全链路修复（`supd import` 改 `multipart/form-data`、`supd status` 读 `status` 并输出详情、`supd runtimes` 改用 `/api/settings/runtimes`、`getAPIClient` 读取 `config.yaml`、`token.go` 改 YAML 解析）、`CronScheduler`/`CronTrigger` 多服务作用域隔离与 `getEventPublisher()` 持锁读、`bootstrap` 就绪器失败杀进程组、`PUT /api/services/{name}` 补 `ValidateService`、`GET /api/extensions/{name}?service=` 消除同名串线、`N-03-01` 无效 `meta.yaml` 返 400、`/proc` 采集去 200ms 阻塞与 goroutine 膨胀、挂载 symlink 与 rootfs `os-release` 越界防护、清理 `init_examples.go` 死代码使 `staticcheck` 38→0 警告、前端 `@custom-variant dark` + WCAG 对比度 + `BottomDrawer`/过时重启提示修复、CI/Release 与 Skill 文档同步。
- **验收与升级**：`go vet ./...`（0 警告）、`staticcheck ./...`（0 警告）、`cd web && pnpm build && pnpm test && npx tsc --noEmit --strict`（60/60 PASS、0 warning）、`go build -o supd ./cmd/supd/`、全量 15 个 Go 包 `go test -race -count=1` 全绿、`validate_dev.py` 12 示例 0 错误 0 警告、实机动态 E2E 全绿；升级至 **`v0.2.2`**。详情见 [notes/2026-12-16.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-16.md)。

### 更早会话重点（2026-12-14：主会话第三轮双引擎复审、P0/P1/P2 全量整改与 v0.2.1 发布）

- **P0/P1/P2 全量整改**：修复运行期轮换 Token 后 `POST /api/auth/verify` 仍校验旧 Token 锁死登录（`D-02-001`）、`ActionTracker.applyDebounce` 热重载切走 `debounce` 时 TOCTOU nil panic（`B-05-001`）、PID 1 `ZombieReaper` 抢收扩展子进程（新增 `core.RegisterManagedPID`/`IsManagedPID`，`A-13-001`）、`Server.UpdateConfig` 通过 `configUpdater` 统一刷新全部 provider（`D-EX-001`/`J-01-001`）、`Dispatcher.globalEnvFiles` 与 `CoreServiceOperator` 并发读写竞态（`B-06-001`/`B-06-002`）、`OperationRunner`/`runReadinessCheck` 取消传播（`A-09-001`/`A-EX-001`）、`StateMachine.ResetTo` 串行化与幂等 `Close`（`B-EX-001`）；以及热重载分类器补全字段与动态认证归类、`/api/reload` 返回 `error_details: []`、YAML 非标准 Tag 拒绝、NUL 字节前置拦截、前端路由懒加载消除 629KB Vite 告警（`index.js` 降至 388KB）、清理废弃 `actions[].args` 与死代码 `rewindableReader`、`build-debian-slim-rootfs.sh` 原子输出。
- **验收与发版**：前端 `pnpm build`（0 warning）+ `tsc --strict` + `pnpm test`（60/60 PASS）、`go vet ./...`（0 警告）、`go build -o supd ./cmd/supd/`（24M）、`go test -race ./... -count=1`（16/16 包全 PASS 0 竞态）、`unshare -rm` 隔离测试（3/3 PASS）、`validate_dev.py`（12/12 PASS）、实机动态 E2E（Token 轮换验证 / reload `error_details: []` / SPA / SIGTERM exit 0）全部 PASS；已清理 `tmp/` 审计过程文件（仅保留 `tmp/audit_plan.md`），升级至 **`v0.2.1`** 并推送 GitHub。详情见 [notes/2026-12-14.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-14.md)。

### 更早会话重点（2026-12-14：主会话双引擎复审与 21 项全量修复验收）

- **二轮深审与全量修复（21 项：🔴2 / 🟠9 / 🟡7 / 🔵3）**：修复 `runGateway.SubmitRun` 无锁读 `g.discovery` Data Race、`ShutdownCoordinator` 动态同步与 `ListRunning()` 兜底清理运行期新建服务（消孤儿进程）、`ActionTracker.UpdatePolicy` 释放 `debouncePending` 防 goroutine 泄漏、`Executor.SetRuntimes` 加锁、`applyReload` 消除 `*result.Config` 无锁覆写、`ExtractRootFSArchive` `xz`/`zstd` 提前出错先 Kill 防 `Wait` 死锁、`nsenter` `/proc`/`/dev`/`/tmp` 走 `secureJoinInRoot`、`DynamicAuthMiddleware` 无条件挂载、Raw body 导入虚拟系统补 `triggerReload`、`discoverServices` 跳过仅含 `data/` 的已删服务残留目录、`ValidateUpload` 流式 `Seek` 防 OOM、API 创建服务统一 `ValidateService`、500 响应隐藏内部路径、虚拟系统磁盘占用缓存、`Files.tsx` 改 `apiUpload`、`Settings`/`Events`/`LogViewer`/`vite.config.ts`/`docker-compose.yml` 卫生清理。
- **验证**：`pnpm build && pnpm test && tsc --noEmit --strict`（60/60 PASS）、`go vet ./... && go build -o supd ./cmd/supd`（24M 嵌入最新前端）、`go test -race ./... -count=1`（16/16 包 PASS，0 竞态）、`unshare -rm` 隔离集成测试（3/3 PASS）、`validate_dev.py` 12 示例 0 错误、以及实机动态 E2E（非法版本 400 / 删服务保留 `data/` 后 reload 0 错误 / 运行期新建服务 SIGTERM 零孤儿）全部 PASS。详情见 [notes/2026-12-14.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-14.md)。

### 更早会话重点（2026-12-13：虚拟系统与虚拟路径隔离完整实施与运行态验证）

- **功能落地**：完整实现正交双层隔离——虚拟系统（`systems/<name>/system.yaml` + `rootfs/`）与服务虚拟路径（`service.yaml` 的 `system` / `readonly_host_system` / `mounts`），统一由 `CLONE_NEWNS` + `pivot_root(".", ".")` + `re-exec`（`/proc/self/exe __enter-ns`）驱动；`command` 与 `readiness.check` 同步支持 POSIX shell-word 字符串与数组双格式；绑定 `system` 后自动挂载 `services/<svc>` 到 `/opt/<svc>` 且默认 `workdir` 为 `/opt/<svc>`；服务私有扩展默认 `inherit_service_env: true` 并自动将 `SUPD_SERVICE_DIR` 重写为 `/opt/<svc>`。
- **核心模块**：`internal/nsenter/`、`internal/core/launcher.go`、`internal/config/{command,mount,system}.go`、`internal/api/system_env_handler.go`、`internal/cli/sys.go`、`web/src/components/settings/VirtualSystemsSection.tsx`、`web/src/components/service/ServiceForm.tsx`。
- **验证**：`pnpm build`、`go build -o supd ./cmd/supd`、`go vet ./...`、`go test ./... -count=1`、`unshare -rm` 下真实 Linux Namespace 集成测试与 `supd` 实机运行态 E2E 全部通过。详情见 [notes/2026-12-13.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-12-13.md)。

### 更早会话重点：v0.1.4 发布 — 运行时与环境日志优化（2026-09-14）

- **发布内容**：内置 runtime 收敛为 bash/sh（移除 python3/node，消除精简容器误报 WARN）；`runtimes/` 自动发现严格化（顶层普通文件/有效文件 symlink + 执行位 + ELF 可执行/合法 shebang，排除 WASM/.so/普通文本/点前缀临时文件，不做架构校验）；上传临时文件+fsync+rename 原子写入且分类错误映射 400 `INVALID_REQUEST`；`env.yaml` 缺失静默、存在但加载失败才 WARN；watcher 白名单补 `runtimes`；不可用 runtime WARN 进程内去重；前端去 builtin 兜底、新建扩展默认 runtime 空。
- **实现核心文件**：`internal/config/runtime_candidate.go`（严格分类器）+ `runtime_dedup.go`（WARN 去重）+ `internal/api/runtime_provider.go`（原子上传）+ `internal/watch/discovery.go`（严格扫描）+ `internal/extension/dispatcher.go`（env 缺失静默）。
- **Skill 同步复核（本轮补充）**：01_service_spec/06_tjs_runtime_guide 已完整同步；本轮再修 `02_extension_spec.md` 检查清单第240行（移除 python3/node 作为默认可用 runtime 举例）、SKILL.md 目录结构 `runtimes/` 注释（补充"仅顶层可执行 ELF/shebang，WASM/.so 放子目录"）。
- **发布验证**：质量门禁全绿（`go build/vet` 0 警告、`go test ./...` 14 包 PASS、`pnpm build` 通过）+ 真实实例冒烟通过（`/api/runtimes` 仅 bash/sh 且 `default=""`、无 python3/node；shebang scan 注册、x.wasm 不注册；上传 wasm→400、shebang→201 且 0755；主日志 0 条 python3/node WARN、0 条 `load env file failed`；仅 1 条 tjs WARN 来自 init 默认 config 声明、测试机未装所致）。README/version-upgrade-guide/session-notes 升 v0.1.4；提交 + push + tag v0.1.4。
- 详细发布记录见本表上方索引行。

### 更早会话重点：运行时与环境日志优化（2026-09-13）

- **背景**：190 实例 supd.log 周期性 WARN 归因——builtin `python3`/`node` 探测提示（90%）+ 可选 `env.yaml` 缺失提示（10%），均非致命；用户要求优化日志与 runtimes 识别。
- **已确认决策（用户批准）**：builtin 收敛为 bash/sh（移除 python3/node，config/runtimes/ 可显式提供）；可选 env 文件缺失全链路静默（扩展链路 `dispatcher.buildMergedEnv` 四加载点待修，服务链路已正确）；`runtimes/` 严格扫描（顶层直接子项 + 普通文件/有效文件 symlink + 执行位 + ELF 可执行或合法 shebang ≤255B + 点前缀排除，不做架构校验）；config 显式配置保留宽松校验逃生通道；上传保持 raw body 协议但增加严格分类 + `.supd-tmp-*` 临时文件原子落盘，`INVALID_REQUEST`(400) 不新增错误码，`RuntimeListResponse.Default` 改 `""`；watcher 白名单补 `runtimes`；WARN 按 source+alias+path+reason 进程内去重；前端删 builtin 兜底、新建扩展默认 runtime 改空。
- **独立审计修正（v1→v2）**：12 项核实，关键：🟠 存量缺陷并入——`discoverRuntimes` 不过滤点前缀文件（`.DS_Store`/`.supd-tmp-*` 会被注册为 alias）；`cli/init.go:208` 模板注释 builtin 清单错误；定死 ELF 不做架构校验、shebang 255 字节；核实 `respondProviderError`/`LoadEnv %w`/`handleNewDir` 复用白名单/错误码齐全/现有测试兼容。
- **交付物（设计）**：`tmp/运行时与环境日志优化-最终实施方案.md`（v2.0，含分阶段开发 + 代码审计方案 + 运行状态测试矩阵 + 质量门禁 + 智能 IDE 执行指令）。
- **实施完成（本轮）**：按方案 §七 全量落地。新增 `runtime_candidate.go`（严格分类：普通文件+执行位+ELF 可执行或合法 shebang，点前缀/目录/悬空symlink/wasm/.so 排除，不做架构校验，shebang ≤255B）与 `runtime_dedup.go`（进程内 WARN 去重，race 安全）；`discoverRuntimes` 严格过滤；`RegisterBuiltin` 收敛 bash/sh；`buildMergedEnv` 四加载点缺失 env 静默；上传原子化 + 分类失败 400；watcher 白名单补 `runtimes`；前端 ServiceForm/ServiceDetail 去硬编码兜底、新建扩展默认 runtime 空；规格 §2.5.2/§2.5.4 与 Skill 01/02/06 同步。**实现期修正**：PIE 判定收敛为 PT_INTERP→PT_DYNAMIC→静态PIE（libc.so.6 实测同时带 INTERP+DF_1_PIE 且可执行，旧三信号方案会漏拒共享库）。
- **验证**：`go build/vet` 0 警告；`go test ./... -count=1` 14 包全 PASS；`go test -race` 受影响 4 包 0 竞态；`pnpm build` 通过；`validate_dev.py` 12 示例 0 err 0 warn；`go build -o supd` 嵌入前端；禁改文件（go.mod/runtime.go/executor.go/interfaces.go/upload.go/run.go/internal/errors）diff 为空。
- **真实实例冒烟**（auth none, 127.0.0.1:18999）：`/api/runtimes` 仅 bash/sh 且 `default=""`、无 python3/node；runtimes/ 放 shebang/wasm/.DS_Store/子目录 → 仅 shebang 注册为 scan；上传 wasm/纯文本 → 400 INVALID_REQUEST（非 500）；上传合法 shebang → 201 落盘 0755；无 `.supd-tmp-*` 残留；无 env.yaml 服务启动 0 条 `load env file failed`；主日志无 `runtime is not available` WARN。
- **真实实例运行测试矩阵（本轮补充）**：方案 §五 A~G 组 **37 项全部执行通过**（真实实例 `/tmp/supd-runtime-e2e`，auth none，端口 18998）。代表性证据：A 组 builtin 仅 bash/sh 且无 python3/node；B 组 wasm/.so/文本/无+x/点前缀/目录类零注册零 WARN；C 组 config 逃生通道放行普通文本 runtime 由内核报 exec format error；D 组上传 wasm/.so/文本全 400 INVALID_REQUEST 且旧文件 sha 不变、并发读写无截断；E 组缺失 env 零 WARN 而非法 YAML/非缺失错误 WARN；F 组 runtimes 增删换热更新且已运行服务不重启；G 组 20 次轮询同一不可用 runtime 仅 1 条 WARN、改路径再告警、补文件后 available 且不再告警。证据归档：[运行时优化-运行测试记录-20260913.md](file:///mnt/inas/dev/supd/tmp/运行时优化-运行测试记录-20260913.md)。
- 详细记录：[notes/2026-09-13.md](file:///mnt/inas/dev/supd/docs/devlog/notes/2026-09-13.md)

### 更早会话重点：服务级扩展 SUPD_SERVICE_DIR 注入增强与 v0.1.3 发布（2026-09-10）

- **服务级扩展 SUPD_SERVICE_DIR 环境变量注入增强（规格与契约闭环）**：
  - **背景与根因**：根据《需求规格说明书 v1.6》§2.2.5 与 Skill 扩展开发规范，服务级扩展在被 `service_lifecycle` 事件触发执行时，引擎应当为其注入 `SUPD_SERVICE_DIR` 环境变量（指向关联服务的工作目录绝对路径）。此前 `internal/extension/dispatcher.go` 的 `executeForService` 函数在构造 `TriggerContext` 时遗漏了对 `ServiceDir` 的提取赋值，导致部分依赖该环境变量的服务级钩子在生命周期触发时读取为空。
  - **引擎增强落地**：在 `dispatcher.go` 中通过 `req.Discovery.Services[ext.ServiceName].ConfigPath` 的目录路径安全提取 `serviceDir`（并以 `filepath.Join(d.baseDir, "services", ext.ServiceName)` 兜底），赋值给 `TriggerContext.ServiceDir`，实现 `SUPD_SERVICE_DIR` 的自动化注入。
  - **集成回归验证**：在 `internal/extension/lifecycle_trigger_integration_test.go` 中补充断言，验证 `pre_start` 阶段扩展执行捕获的 `SUPD_SERVICE_DIR` 严格等于目标服务的绝对路径，测试全部 PASS。
- **全量测试门禁与质量闭环**：
  - **代码验证命令**：`go build ./...`、`go vet ./...` 0 警告；`go test ./... -count=1` 14 个测试包全部通过（PASS）；`go test -race ./internal/extension/...` 0 竞态。
  - **前端与二进制验证**：`cd web && pnpm build` 顺利通过；`go build ./...` 重新嵌入最新前端静态资源；本地 `ldflags` 版本注入测试输出 `supd 0.1.3`。
  - **Skill 扩展规范校验**：执行 `validate_dev.py` 遍历全部 12 个扩展示例，0 错误、0 警告。
- **v0.1.3 版本升级与发布**：
  - `README.md`、`docs/devlog/version-upgrade-guide.md`、`docs/devlog/session-notes.md` 同步升级至 `v0.1.3`。

### 更早会话重点：第七轮全量后端钳口（92端点）审计与UX交互深测

- **后端全量 92 端点覆盖与运行测试（100% PASS，`tmp/test_all_apis.py`）**：
  - 11 个功能组全部 92 个 API 端点逐一在真实运行实例进行实测，无模拟打桩（系统认证6/服务管理25/服务扩展7/全局扩展11/任务运行6/定时2/事件1/文件11/设置9/操作7/通知7 全部通过）。
- **前端钳口补齐与 UX 打磨**：
  - 文件编辑器语法校验（`EditorTabs.tsx` 引入校验按钮）。
  - 扩展运行任务与日志清理（`ExtensionLogDialog` 引入清空与删除日志）。
  - 事件流资源治理（`RecentEvents.tsx` 切换为轻量 `/api/system/events/recent` 端点）。
  - 服务运行时长防 NaN 保护（`formatUptime` 统一非空与 NaN 保护）。
- **Playwright 无头浏览器 E2E 交互与美学视觉验收**：10 大页面 11 张高精度截图归档。

### 更早会话重点：第六轮全面审计、3处缺陷修复与实例运行状态实测

- **审计与 3 处缺陷修复**：
  - 🟠 **Issue 1（操作历史表格失败状态误显"成功"）**：`web/src/pages/Operations.tsx` 执行历史表格仅判断 `ex.finished_at` 存在即展示绿色"成功"徽章（`finishedSuccess`），未检查 runs 中的失败状态。修复：引入 `hasFailed` 检查，当 finished 且存在失败 run 时正确呈现 `finishedFailed`（失败）红色 danger 徽章及 `XCircle` 图标。
  - 🟡 **Issue 2（通知中心 URL Query 参数残留）**：`web/src/pages/Notifications.tsx` 在用户折叠详情、删除单项或清空全部时未同步清除 URL 栏的 `?topic=<id>` 参数，导致刷新或后退仍旧定位旧/已删主题。修复：在 `handleExpand` 折叠、`handleDelete` 及 `handleClearAll` 中加入 `if (urlTopic) navigate('/notifications', { replace: true })`。
  - 🟡 **Issue 3（扩展配置 OperationsTagInput React Key 冲突）**：`web/src/components/extension/OperationsTagInput.tsx` 使用 `key={op}` 导致重复标签出现 key warning。修复：改为 `${op}-${index}` 复合 key 并按 index 过滤删除。
- **实例运行状态实测（7 项全部 PASS，`tmp/运行状态测试方案.md` 实测与 SQLite 证据）**：
  - **TC-01（DB & WAL）**：SQLite WAL 模式及 4 张核心表结构完整就绪。
  - **TC-02（并发幂等）**：30 并发高压触发相同 `Idempotency-Key`，全部返回 HTTP 200 且返回同一 `execution_id`，SQLite 中严格仅插入 1 条记录。
  - **TC-03（失败状态修复实测）**：触发 `fail-demo` 操作返回 exit code 2，后端记录 `state: "failed"`，前端表格准确展示红色"失败"徽标。
  - **TC-04（通知行协议与原子游标）**：行协议生成通知，调用 `/read` 推进原子游标至 `read_seq == last_seq == 2`，未读红点归零。
  - **TC-07（Skill 工具脚本）**：`validate_dev.py` 严格校验通过。
- **质量门禁与验证**：
  - `go build ./...`、`go vet ./...`、`go test ./... -count=1`（14 个包全部 PASS）。
  - `go test -race ./internal/api ./internal/store ./internal/extension`（高并发竞争检测全部 PASS，0 race）。
  - `cd web && pnpm build`（TypeScript 严格编译与 Vite 构建通过，0 错误）。
  - `go build -o supd ./cmd/supd`（嵌入最新构建产物）。
- **测试服务**：保持运行于 `http://localhost:8080`（工作目录 `test_workdir`），用户可直接通过浏览器访问检验效果。

### 更早会话重点：第五轮全面审计、核心缺陷修复与全矩阵运行状态实测

- **审计与修复**：
  - 🔴 **R5-01（严重逻辑缺陷）**：`internal/store/retention.go` 的 `pruneExecutions` 使用 `ORDER BY created_at ASC` 导致超出 200 条时错误淘汰最新的执行记录而保留最老的历史。修复为 `ORDER BY created_at DESC`，确保 FIFO 保留最新的 200 条执行；补充回归单测 `TestRetentionPruneOldestExecutions`。
  - 🟠 **R5-02（级联删除健全性）**：`commands.go` 中的 `DeleteExecution` 与 `DeleteAllExecutions` 在同一事务中显式增加 `DELETE FROM operation_run`，防止外键约束异常时产生孤儿运行记录。
  - 🟡 **R5-03（前端 URL 动态同步）**：`Operations.tsx` 与 `Notifications.tsx` 针对 URL query（`?execution=` 和 `?topic=`）增加 `useEffect` 动态监听，支持 SPA 内未卸载跳转并自动弹开详情抽屉；关闭抽屉或删除记录时同步清理 URL 参数。
  - 🟡 **R5-04（前端判空兜底）**：`OperationsTagInput.tsx` 增加 `value = []` 和 `list = value ?? []`，杜绝未定义情况下的渲染异常。
  - 🔵 **R5-05（Skill 引用修正）**：`05_env_spec.md` 修正对扩展规格章节的过时引用。
- **全矩阵运行状态实测（15项全部 PASS，真实运行实例与 SQLite 证据）**：
  - **R-01 200条保留容量淘汰方向实测**：写入 210 条执行记录（10 条历史 + 200 条最新），启动 retention 后老记录 10 条全部清理，最新 200 条完好无损，总数恰好 200。
  - **R-02 软删实测**：DELETE `/api/notifications/topics/{id}` 返回 200，SQLite 核实 `deleted_at` 准确置位且物理保留；GET 返回 404 `FILE_NOT_FOUND`。
  - **R-06 键值对参数全链路实测**：触发 `check-software` 携带 `params: {"target":"nginx"}`，通知 Topic 记录落地并准确展示参数。
  - **R-07/R-08 Danger 操作与参数防丢实测**：触发危险操作 `update-software`（`target=redis, force=true`），弹窗确认后 4 条通知全数入库，参数未丢失。
  - **R-09 手动删除与清空实测**：删除单个 execution 级联删除 `operation_run`，关联 Topic 保留；清空 executions 后所有 execution 归零，所有 Topic 完好保留。
  - **R-10 并发幂等测试**：30 并发发送携带相同 `Idempotency-Key` 的运行请求，全部返回 200 且返回同一 ExecutionID，SQLite 中仅创建 1 条执行记录。
  - **R-11 执行中重启的中断标记测试**：触发 6s 慢操作 `slow-demo`，执行中强杀 supd，重启后 `RecoverInterruptedExecutions` 准确将 `interrupted_at` 置为启动时间戳，API 返回 `state: interrupted`。
  - **R-12 长轮询 503 保护实测**：发起 5 个长轮询挂起请求，同一客户端第 6 个请求立即被拒并返回 503 `SERVICE_BUSY`。
  - **R-13/R-14 Skill 示例与工具校验**：`validate_dev.py` 对示例 11 与示例 12 进行全量静态与规则校验，0 error 0 warning；负例测试准确拦截 6 项非法配置。
  - **R-15 API 端点数核验**：通过 chi 路由表反射核实当前活跃端点总数为 92 个，与规格及 Skill 完全一致。
- **验证**：`go build ./...`、`go vet ./...`、`go test ./... -count=1`、`pnpm build` 全部通过。
- **测试服务**：保持运行于 `http://localhost:8080`，可直接通过浏览器或 curl 验证。

### 更早会话重点：第四轮全面审计 + 第五阶段运行状态测试

- **审计范围**：按 `tmp/audit_plan.md` 对操作中心+通知中心全部变更（含第三轮功能改进新代码）做第四轮审计；后端核心链路逐文件亲读，store 层/前端/Skill 由 3 个并行审计员逐文件通读；规格基准 v1.6。
- **发现并修复 R4-01～R4-15（🟠4/🟡6/🔵5）**，最重要 4 项 🟠：danger 确认按钮绕过 buildParams 致 KV 参数静默丢弃；幂等键 state 闭包捕获旧值复用（重触发被吞，R2-02 回归路径）；MarkRead get-then-mark TOCTOU（收起瞬间新通知到达红点不消）→ 新增 `store.MarkReadToLast` 原子命令 + `TestMarkReadToLastAtomic`；GET /api/operations/{id} 无响应者 responders null。
- **第五阶段运行状态测试 15 项全 PASS**（方案+证据见 `tmp/运行状态测试方案.md` 第五节）：API 层（30 并发幂等/MarkRead 原子 sqlite 实证/responders []/非法 notify 行 warning 日志）、浏览器（danger 带参 KV `params: {"target":"nginx"}` 落库、连续触发不吞、未读保留/收起消失/卸载兜底、JSON textarea placeholder、通知→执行对称跳转）、工具（示例 12 脱离 supd 运行、validate 0 错误、92 端点核对）、生命周期（执行中 SIGTERM → interrupted_at、重启 retention 无错）。
- **验证**：build/vet/test 全量/-race/pnpm build 全绿；二进制重编译嵌入。
- **运行态补充实测（R1~R9）**再发现并修复 **R8**：执行详情抽屉 `['operation-execution']` 不在 changes 失效列表（`UpdateRunState` 推进 GlobalSeq 时抽屉不随新写更新）→ `useNotificationChanges.ts` 补失效前缀；另删死代码键 `paramsPlaceholder`。详见 `notes/2026-09-10.md` 附节。
- 服务运行中（http://localhost:8080，后台 job `job-0eb80b16674d47dd886a702f503bb0b5`）。工作区含全部改动未提交；v0.1.0 远程推送仍待网络恢复。
- 教训：xargs `-I{}` 会替换 `-d '{}'` 请求体（测试命令坑，用 `-I@`）；新功能"最后一公里"（确认弹窗路径/闭包捕获/两步持久化竞态）是单测盲区高发区。

### 更早会话重点：审计修复 + 运行状态测试双层验证

- **背景**：按 `tmp/audit_plan.md` 全面审计操作/通知中心（代码+规格 v1.6+Skill）并修复；随后按用户要求对全部修复做**真实实例运行状态测试**。
- **代码审计修复（R2-01～R2-16）**：🔴2（上轮幂等修复被误改为无锁直写 map 可致进程崩溃；前端幂等键复用吞掉重触发）、🟠4（retention 软删 Topic 永不清理、铃铛红点滞留、长轮询 toast 风暴、示例 11 printf 失效+`${VAR:-{}}` bash 展开坑）、🟡7、🔵记录不修 2。
- **运行状态测试（`tmp/运行状态测试方案.md`，12 项全 PASS）又发现 3 个单测盲区缺陷并修复**：
  - **R2-19**：幂等 get/put 分离 TOCTOU——30 并发同 key 产生 21 个 Execution（第一轮"已修复"实际未落地）→ 查重+创建同一临界区 + 并发单测，重测唯一 execution=1。
  - **R2-17**：`warnings:null` 导致操作中心整页崩溃（浏览器实测）→ 后端 nil→`[]` + 前端 `?? []`。
  - **R2-18**：空库 topics 返回 null，铃铛 `.some()` 崩溃（**全新安装首开必现**）→ 空列表统一返回 `[]` + 前端判空。
- **测试覆盖面**：幂等并发/重放、Topic 删除+DB 软删核对、changes epoch+第 6 连接 503、缺省参数通知、执行中 SIGTERM→`interrupted_at` 落库（6s slow-demo 窗口）、重启后 retention 无错、连续触发不吞、红点即时消除、停机 70s 0 toast、重启恢复 OK、validate_dev.py 负例全捕获。
- **验证**：build/vet/test（含新增 `TestOperationRunIdempotencyConcurrent`）/pnpm build 全绿；二进制重编译嵌入；测试服务运行中（http://localhost:8080，test_workdir 含 slow-demo 测试操作）。
- **教训**："修复已落地"必须以运行实例行为为证据；null 序列化崩溃是 Go+TS 单测盲区。
- **遗留**：工作区含全部修复未提交；v0.1.0 远程推送待网络恢复。

### 更早会话重点：第二轮全面审计（后端/前端/Skill）

- **背景**：用户要求按 `tmp/audit_plan.md` 对操作中心+通知中心全部变更做全面审计（含规格 v1.6 一致性与 Skill 有效性），发现问题自行修复。上一轮（本日早些时候）已修复核心逻辑 3 项；本轮扩展至 API 层、前端 UI/UX、前后端一致性、Skill。
- **🔴 修复 2 项**：
  1. `operation_provider.go` 幂等写入被上轮修复误改为**无锁直写** `p.idem` map（并发请求可 fatal crash、进程退出），恢复 `idempotentPut`（互斥锁 + 过期清理）。教训：修复落地后需核对 diff 与声明一致。
  2. Operations 页幂等键永不清理，10 分钟 TTL 内重触发被后端幂等缓存命中而**静默吞掉**（新参数被忽略仍提示"已触发"）；改为 mutation `onSettled` 清除。
- **🟠 修复 3 项**：retention 软删除 Topic 及其通知**永不物理清理**（数据无限增长）→ 新增 `deleted_at` 超 30 天清理 + 回归测试 `TestRetentionDeletedTopicPurge`；已读/删除后铃铛红点滞留（`['notification-topics-bell']` 前缀不匹配、changes 不唤醒）→ Notifications 页 `invalidateAll()`；长轮询未走 silent 路径 → 宕机时 toast 风暴 → `apiLongPoll` 改 silent。
- **🟡 修复 7 项**：changes 注释 429→503 同步；retention 失败静默改 slog.Warn；validate_dev.py 提取正则过窄（`Check-Op`/`my_op` 静默漏检）+ 跨 action 重复/flow 形式漏报；02_extension_spec §5→§4 引用失效 + `::notify::` 转义规则范围矛盾；Operations/Notifications 补 loading/error 三态与专用文案；Registrants 补去重。
- **Skill 修复**：示例 11 run.sh printf 缺闭合引号（`::notify::` 演示失效）+ `set -u` 缺省保护；06_tjs_runtime_guide 加 supd.db 边界警示。
- **记录不修（🔵）**：run_gateway fired map 缓慢增长（家用速率极低）；GetExecution 吞错当 404（接口无 error 通道）。
- **验证**：`go build`/`go vet` 零警告、`go test ./... -count=1`、`go test -race ./internal/api ./internal/store ./internal/extension`、`pnpm build`、validate_dev.py 负例全捕获全部通过。
- **遗留**：工作区含两轮审计修复未提交；v0.1.0 远程推送仍待网络恢复。

### 更早会话重点：实施收尾 + v0.1.0 发布

- **背景**：承接 09-09 节点 10 完成态，用户批准"执行吧"后完成收尾与发布。
- **操作中心+通知中心 10 节点全部实施完成**（节点 01~10）：规格 v1.6/约束同步 → Phase 0（tracker 服务维度、stdout 排水+notify 协议、统一 RunGateway、runResults 有界）→ SQLite 存储层 → 操作注册+两阶段 Runner → 通知路由+API → 前端 8 Tab+操作/通知中心+铃铛红点 → 联调发布。质量门禁全绿（build/vet/test/-race/pnpm build），E2E O1~O10+N1~N10 通过。
- **本次收尾**：
  1. 补充操作服务阶段 `SUPD_SERVICE` 注入（`run_context.go`：OperationID 非空且 ServiceName 非空时注入，无 PID）；`RunGateway.SubmitRun` 对服务阶段 Run 按 `spec.ServiceName` 精确解析扩展（避免多服务同名扩展解析串线，使 SUPD_SERVICE_DIR 正确注入）；新增 `TestBuildSupdEnvServiceLifecycleUnchanged` 回归。
  2. 清理 `.workbuddy/skills/` 遗留副本（7 月过期、含旧"禁止引入数据库"表述、缺新示例 11/12，AGENTS 未引用）；保留 `expert-history.json` 与 `memory/`。
  3. 版本升级至 **v0.1.0**（MINOR，操作中心+通知中心）：README 两处版本号、`version-upgrade-guide.md` 变更记录追加；`-ldflags` 注入验证 `supd 0.1.0` 通过。
  4. 提交 `f234553` + 本地 tag `v0.1.0`；**远程推送因 github.com 不可达未完成**（`git ls-remote` 超时），待网络恢复后执行 `git push origin main && git push origin v0.1.0` 触发 CI 构建。
- 详细证据见 `docs/devlog/notes/2026-09-09.md`「09-10 实施收尾与发布」章节。

### 更早会话重点：节点 10 联调验收与发布收尾（2026-09-09）

- 执行开发计划**节点 10**（操作中心+通知中心联调/端到端验收/发布收尾），前置节点 01~09 全部完成。
- **10-1 示例**：新增 `examples/11-operation-global-ext/`（全局扩展，`actions[].operations` 注册多操作、演示 `SUPD_OPERATION_PARAMS` 与 `::notify::`）+ `examples/12-operation-responder-ext/`（服务扩展，operations 响应绑定）；`validate_dev.py` 修复 operations 内嵌列表被误判为 action 的切分 bug 并补充 operations ID/重复校验，旧示例回归通过。
- **10-2 E2E 矩阵**：真实启动 supd 于临时 workdir `/tmp/supd-e2e`，落库 SQLite（`<baseDir>/data/supd.db`，`sqlite3` 核实 notification_topic/notification/operation_execution/operation_run = 13/31/13/22）。O1~O10、N1~N10 全部实测通过（来源不可伪造、stderr 不生成通知、超长行不堵塞、changes epoch、并发不串、重启中断 `interrupted_at`、已读游标持久化、replace canceled）；N11/异常路径3(磁盘满)/Docker 双镜像/kill 强杀恢复等依赖环境项如实记录"由代码+单测确认/依赖发布环境"。
- **10-3 质量门禁**：`go build/vet/test/-race/pnpm build` 5 命令全绿（go test 含 extension 134s/core 41s/store；-race 零竞态；pnpm build 生成 Operations/Notifications/octagon-alert chunk）。
- **10-4 §十三 8 项闭合**：解除数据库禁令四处允许性表述就绪；operations/::notify::/5 个 SUPD_* 均有规格章节+测试在；App.tsx 实测 8 Tab、NotificationBell 仅红点；`server.go setupRoutes()` 实际注册 **90** 端点（新增 12 = 操作 5 + 通知 7，基线 78）；deviations DEV-009/010 在案。Skill（02_extension_spec/05_env_spec/SKILL.md）与规格 v1.6 "规划中→已实现" 回填完成。
- **10-5 发布收尾（仅文档）**：Dockerfile 确认 `/etc/supd` VOLUME 覆盖 `<baseDir>/data`（supd.db+WAL 持久化）；release note 草稿要点（WAL 备份策略、二进制体积增至约33MB）写入 2026-09-09 归档；**未**执行 git tag/push/GHCR，版本号待用户确认（基线 v0.0.54）。
- **发现项待决策**：操作服务阶段 `SUPD_SERVICE/SUPD_SERVICE_DIR` 不注入（示例已用默认值保护，是否补充注入属行为增强）；`.workbuddy/skills/` 历史技能副本（含旧数据库禁令）处置。
- 详细证据与修改文件清单见 `docs/devlog/notes/2026-09-09.md`「节点 10」章节。

### 更早会话重点：操作中心与通知中心 v5 审计定稿（2026-09-09）
- 操作注册方式已简化：不再使用独立全局配置；全局扩展 action 的 `operations` 字符串数组自动注册操作，服务扩展 action 使用同属性作为响应绑定。
- 操作严格分两阶段执行：全局扩展 action 按稳定顺序先执行，全部终态后再执行服务扩展；服务与扩展通信由脚本通过缓存文件自行控制。
- 通知内容仅接受受管服务/扩展 stdout 的 `::notify::`、`::notify-to::`，无 HTTP/UDS/共享内存/文件写入口；采用 UUIDv7 Topic、Topic seq、JSONL 持久化和已读游标。
- 三轮审计后定为“有条件通过”：实施前须完成并发 service 作用域、stdout 持续排水、统一 Run 生命周期、持久化一致性、Topic 异步生命周期和 runResults 无界增长等 Phase 0 修复。
- 当前仅完成设计和审计，尚未修改需求规格、Skill 或源码。

### 更早会话重点：Skill 文档同步（2026-09-01）

- `SKILL.md` 底包 libc 门禁改为双向（Alpine↔Debian）；`01_service_spec.md` 补充 musl 二进制运行于 Debian/glibc 底包的启用路径。

### 更早会话重点：tjs 固定 Release 构建缓存（v0.0.51–v0.0.54）

- 自动发布和手动镜像 workflow 共用固定 `tjs-cache` prerelease；Actions Cache 未命中时下载对应 Release asset，仍未命中才编译。
- 资产按 Alpine/Debian、amd64/arm64、`TJS_VERSION` 和 `TJS_CACHE_SCHEMA` 区分；按版本保留最近 5 个版本；同一并发组避免资产竞争；`push: false` 不写 Release。
- v0.0.53 修复 `gh release upload source#label` 未重命名资产的问题（上传真实命名文件 + 存在性校验）；v0.0.54 实测命中复用成功，并用 `tjs_version=v26.5.0` + `push=false` 手动 run 验证了"版本变更→未命中→真实编译→不上传污染缓存"全链路。

### 更早会话重点：扩展 CWD/entry 解析根回归修复

- v0.0.44 将扩展 CWD/相对 entry 解析根从扩展自身目录误改为服务根/baseDir，导致远程实例全部扩展启动失败；`buildWorkDir`/`RunExtension`/导出导入校验已恢复以扩展自身目录为根，规格/Skill/示例/测试同步。
