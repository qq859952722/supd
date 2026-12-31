# supd 项目全面审计方案（v4.2）

> **文档性质**：可执行审计任务清单 + 发散式探索框架。每项任务指定角色、文件、方法、验收标准。
> **核心原则**：**清单是底线，不是上限**；**证据优先，宁缺毋滥**——每条结论必须可复核，每个高危问题必须经过反证与复现。
> **审计范围**：`internal/`（全部 16 个 Go 包）+ `cmd/` + `web/src/`（含 `types/`、`router.tsx`）+ `scripts/` + `Dockerfile*` / `docker-compose.yml` / `Makefile` + `.github/workflows/` + `.trae/skills/supd-service-extension-dev/`
> **规格基准**：`docs/需求规格说明_v1.7.md`（业务规则唯一权威来源）+ `AGENTS.md`（§3.1 枚举、§3.2 数值锁定表、§3.3 架构约束、§4.1~§4.3 修复纪律）
> **只读约束**：审计阶段只允许写入 `tmp/audit/` 与仓库外的 `/tmp/supd-audit-*`（端到端测试副本），详见「执行规范」。

---

## 审计总览

| 类别 | 审计域 | 子项数 | 权重 |
|---|---|---:|---:|
| A | 后端逻辑正确性 | 15 | 20 |
| B | 并发安全与竞态 | 6 | 10 |
| C | 错误处理完整性 | 5 | 6 |
| D | API 层审计 | 7 | 7 |
| E | 前端 UI/UX 质量 | 10 | 7 |
| F | 前后端 / CLI 一致性 | 7 | 8 |
| G | 性能与资源管理 | 6 | 6 |
| H | 安全性审计 | 7 | 10 |
| I | 死代码与冗余 | 4 | 2 |
| J | 过度设计识别 | 3 | 1 |
| K | 配置与校验完整性 | 6 | 5 |
| L | 测试覆盖质量 | 5 | 5 |
| M | 通用工具链扫描 | 5 | 2 |
| N | 端到端功能验证 | 6 | 3 |
| O | 架构整体性评估 | 5 | 1 |
| P | 用户体验与可用性通用评估 | 3 | 1 |
| Q | 可维护性与文档评估 | 3 | 1 |
| R | 发散探索、崩溃一致性与构建交付 | 4 | 5 |
| **合计** | | **107** | **100** |

---

## 执行流程（Phase 0～4，强制）

```mermaid
flowchart LR
  P0["Phase 0 基线快照与共享原始输出"] --> P1["Phase 1 分包并行审计"]
  P1 --> P2["Phase 2 交叉核验 反证 去重"]
  P2 --> P3["Phase 3 评分"]
  P3 --> P4["Phase 4 汇总报告"]
```

### Phase 0：基线快照（单人串行，约 15～30 分钟）

所有输出写入 `tmp/audit/raw/`，后续各类审计**只引用、不重复运行**（避免结果不一致与时间浪费）：

| 文件 | 命令 | 被引用方 |
|---|---|---|
| `00_baseline.txt` | `git rev-parse HEAD`、`git status --short`、`go version`、`node -v`、`pnpm -v`、`git ls-files \| wc -l` | 报告头 |
| `01_build.txt` | `go build ./...`、`go vet ./...` | M-01 |
| `02_test.txt` | `go test ./... -count=1` | L 类 |
| `03_race.txt` | `go test -race -count=3 -timeout 20m ./...`（单次共享运行；失败包再单独 `-count=10` 复现并追加） | B 类、L-03、M-02 |
| `04_cover.txt` | `go test ./... -coverprofile=tmp/audit/raw/cover.out` + `go tool cover -func=...` | L-01 |
| `05_staticcheck.txt` | `staticcheck ./...` | I-01、M-01 |
| `06_errcheck.txt` | `errcheck ./...` | C-01、M-01 |
| `07_govulncheck.txt` | `govulncheck ./...` | M-03 |
| `08_gocyclo.txt` | `gocyclo -over 15 ./internal ./cmd` | M-04 |
| `09_web.txt` | `(cd web && pnpm build && pnpm test && pnpm exec tsc --noEmit --strict)` | E 类、M-05 |
| `10_pnpm_audit.txt` | `(cd web && pnpm audit)` | M-03 |
| `11_routes.txt` | 从 `internal/api/server.go` `setupRoutes()` 枚举 方法+路径+handler | D-01、F 类、N-01 |
| `12_files.txt` | `git ls-files` 过滤生成物/锁文件/二进制后的**零盲区文件矩阵**（文件 → 负责子项） | R-04 |

> [!IMPORTANT]
> 工具不可用（未安装/无网络，如 `deadcode`、`jscpd`、`golangci-lint`）时，在对应 raw 文件写明「未执行：原因」，**禁止臆造输出**；可用 `go run <pkg>@<version>` 替代的需记录实际版本。

### Phase 1：分包并行审计

单个执行者无法在一个上下文内精读全部 107 项，推荐按「文件所有权」分为 8 个工作包并行（子代理/多人），每包输出到 `tmp/audit/results/`：

| 工作包 | 覆盖子项 | 主要文件域 |
|---|---|---|
| WP1 核心监督 | A-01/02/07/13、B-01、C-04、G-05 | `internal/core/`、`internal/system/`、`internal/identity/` |
| WP2 扩展与操作 | A-03/04/05/09/10、B-03/05、C-05 | `internal/extension/`、`internal/notification/`、`internal/stream/`、`internal/store/` |
| WP3 隔离与守护 | A-11/14/15、H-06/07、G-06、K-06 | `internal/nsenter/`、`internal/guard/`、`internal/core/launcher.go` |
| WP4 配置与热重载 | A-06/08/12、K-01～K-05、C-03 | `internal/config/`、`internal/watch/` |
| WP5 API 与安全 | B-02/04/06、C-02、D-01～D-07、H-01～H-05、G-01/02 | `internal/api/`、`internal/archive/`、`internal/logging/`、`internal/errors/` |
| WP6 前端 | E-01～E-10、F-01～F-06、G-03、I-02、J-03 | `web/src/` |
| WP7 CLI 与端到端 | F-07、N-01～N-06、P-01～P-03 | `internal/cli/`、`cmd/`、运行实例 |
| WP8 横向与交付 | C-01、G-04、I-01/03/04、J-01/02、L-01～L-05、M-01～M-05、O-01～O-05、Q-01～Q-03、R-01～R-04 | 全仓库 + Phase 0 原始输出 |

- 每个工作包**必须**同时执行「双引擎」中的发散动作，并在结果文件中填写「清单外发散发现」。
- 跨包问题（如 CLI↔API、前端↔后端）由发现方记录，并在 `关联` 字段标注另一包的子项 ID。
- **横切矩阵对齐核查（v4.2 强制，防纵向分包隧道视野）**：除按文件纵向核验外，须对核心横切轴逐格核对一致性，任何空白或不一致单元格均强制出单：
  1. **身份执行矩阵**：（原生服务 / 隔离服务 / 全局扩展 / 服务扩展 / 脚本就绪检查）×（宿主机 / 纯挂载 / 虚拟系统）×（root / 非 root）；
  2. **任务入口矩阵**：（`on_demand` / `dry_run` / `on_schedule` / `service_lifecycle` / `supd_lifecycle` / `operation`）×（并发控制 / 运行中实时可见 / 进度与日志 / 在线取消 / 临时目录 / 通知与主日志 / 关机上下文）；
  3. **文件与导入门禁矩阵**：（读 / 写 / 建文件 / 建目录 / 删 / 移动源与目标 / 快照回滚 / 导入预览与确认）×（白名单 / 运行态锁 / 作用域与存在性 / 原子回滚）；
  4. **配置热更新入口矩阵**：（文件 watcher / SIGHUP / `POST /api/reload` / `PUT /api/settings` / `PUT /api/settings/runtimes`）×（各子系统配置同步、守护进程与注册表刷新）；
  5. **关机阶段与超时嵌套矩阵**：各关机步骤的 Context 域（入口中断 vs 在途排空 vs 总预算）及子超时是否预留收尾余量（防外层截断内层强杀/回滚）。

### Phase 2：交叉核验、反证与去重（独立执行者，不得由原发现者自检）

1. **高危复核**：所有 🔴/🟠 问题由另一执行者独立按「复现方法」重放；无法复现且无法给出 E2 代码路径证据的，降级或剔除并记入「误报剔除记录」。
2. **反证尝试**：对每个 🔴/🟠 主动寻找「已有防护」（上层校验、锁、事务、调用方保证、测试），找到即降级/剔除。
3. **根因去重**：同一根因只保留**一个主 ID**（取最贴近根因的子项），其余出现处改为 `关联：<主ID>`，**不重复扣分**。
4. **规格冲突分流**：问题本质是「规格不明确/规格与实现矛盾/需要业务取舍」的，移入「需人工裁决」清单（对应 `AGENTS.md` §4.2），**不计分**，修复阶段需人工确认后记入 `docs/devlog/blockers.md`。
5. **已知偏差过滤**：已在 `docs/devlog/deviations.md` 登记且人工确认可接受的偏差（DEV-003/004/005/008 等）不得重复作为问题计分，仅可在其登记内容已过时时提出「偏差台账需更新」。
6. **偏差到期复检**：`deviations.md` 每条「已确认」偏差必须核查是否仍成立——
   - 核验登记理由是否仍与当前代码一致（如「生产零调用方」需重新检索确认）；
   - 标「维护期暂缓」且仅以「禁止重构」为由、但已被 `AGENTS.md` §4.3 单点收敛义务覆盖的条目，不再豁免，升为问题候选；
   - 建议为偏差补全「复查触发」条件（版本里程碑 / 触碰文件 / 到期日）。
7. **剔除前邻域反查与合并独立性门禁（v4.2 强制）**：
   - 将候选项判为误报/归档前，必须复查同一函数上下邻域及同层兄弟入口，确认不存在「原报症状不准、但相邻边界藏有更严重真缺陷」的情况；
   - 将问题 B 合并入主问题 A 前，必须验证「彻底修完 A 后，B 是否 100% 自动消失」；只要 B 存在独立触发路径，禁止合并。
8. **规格先搜与生产调用可达性核验（v4.2 强制）**：
   - 声明「规格未定义 / 缺失条款」前，必须全文检索 `docs/需求规格说明_v1.7.md` 相关关键词确认无既有条款；
   - 主问题定位前必须核实目标函数的生产调用可达性；若为 0 生产调用的辅助/遗留函数，须顺业务语义追溯真正暴露给用户的生产链路。
9. **修法对抗预演（Fix Red-Teaming）五问与时间轴对齐（v4.2 强制）**：
   - 对每条 🔴/🟠 及涉及锁/并发/超时的 🟡 修复建议，交付前强制过五问：① 目标结构体有无锁、新加锁会否引发竞态或反转锁序？② 新超时是否小于下游优雅等待窗口而跳过强杀/回滚？③ 连续触发 2～3 次（三连替换/二次删建）数据结构是否仍成立？④ 会否击穿合法零值/空态或既有测试夹具？⑤ 全仓同语义兄弟点位是否已扫齐？
   - 凡涉及多组件协作的取消、超时、关机或重试问题，必须核对外层触发点 → 内层感知点 → 优雅等待 → 强杀/回收 → 状态释放的完整**时间轴与时钟起点**，禁止仅凭字面存在等待语句即判安全。

### Phase 3：评分

按「打分体系」确定性规则逐子项计算，形成 `tmp/audit/results/score.md`（逐项列出扣分依据与问题 ID）。

**强制要求**：
- 计分脚本必须**落盘**到 `tmp/audit/results/`（如 `rescore_final.py`）并可直接复跑，禁止仅留在临时目录。
- 每次评级或计数变更后必须**重跑脚本并覆盖 `score.md`**。
- `score.md` 末尾必须附**合并台账**：逐一列出「关联不计分」与「同型并入主问题」的行，与报告 §6.1/§6.2 表行数一致。

### Phase 4：汇总报告

按「审计报告规范」输出 `tmp/audit/审计报告.md`。

**报告自洽性脚本门禁（交付前强制）**：

```bash
python3 tmp/audit/results/report_selfcheck_gate.py tmp/audit/审计报告.md   # 必须 PASS
```

脚本检查 6 项：
1. 类别表四色合计 == 合计行声明；
2. 18 类得分之和 == 声明总分（±0.01）；
3. §6.1/§6.2 表行数 == 声明主问题数 + 关联行 + 并入行；
4. 无残留旧分数或旧计数；
5. 正文「按类要点」分数与表格逐类一致；
6. **机械集合守恒（v4.2）**：原始 `findings.json` 全部 ID + 变异测试未捕获项 == 报告保留集 ∪ 剔除/归档集，且保留集与剔除集交集为空、索引表/正文表/批次表三处集合完全一致。
> 门禁 FAIL 时**禁止交付**；报告须包含「交付后更正记录」小节。

### 审计结束后的清理

审计报告交付并完成修复闭环后，`tmp/audit/` 下全部过程文件（`raw/`、`results/`、`审计报告.md`）可整体删除；有长期价值的结论按 `AGENTS.md` 第六节归档至 `docs/devlog/notes/YYYY-MM-DD.md`。`tmp/` 不纳入版本控制。

---

## 审计哲学：双引擎机制（严谨清单 × 发散探索）

纯清单审计容易陷入「隧道视野」——只看清单点名的文件，却放过新增模块交互、隐含假设、崩溃中间态与清单未预见的边界。本方案强制**双引擎驱动**。

### 引擎一：确定性清单（严谨下限）

- 对 A～R 类 107 项逐项核实，逐条对照规格 v1.7 与 `AGENTS.md` 硬约束。
- 每个「通过」结论必须附带核实过的 `文件:行号` 或 Phase 0 原始输出引用，禁止主观推断。

### 引擎二：发散式探索（发现未知缺陷）

所有执行者在执行任意类别时**必须同步**执行以下四项发散动作：

1. **全量文件零盲区门禁**：以 `raw/12_files.txt` 为准，未被 A～Q 显式点名的源码/脚本/配置文件自动划入 R-04，严禁出现「没人看的文件」。
2. **反假设不变量攻击**：站在破坏者视角追问「什么输入/时序/故障能打破以下 13 条核心不变量」：
   1. **状态机单调合法性**：服务/任务是否可能进入规格外状态、卡死中间态或非法跳转？
   2. **挂载与根文件系统隔离不逃逸**：虚拟系统/虚拟路径能否反向污染宿主挂载、越界访问敏感路径或绕过 `readonly`？
   3. **身份降权不可绕过**：服务/扩展/隔离进程是否在任何分支下以非预期高权限或错误用户执行？
   4. **持久化与幂等零撕裂**：高并发、SQLite 写满/损坏或中途重启时，是否出现重复执行、孤儿记录、游标倒退或错误淘汰？
   5. **关机预算与进程清理零残留**：单一 `shutdown_grace_seconds` 是否被突破？是否残留僵尸/孤儿/过期 PID 文件？
   6. **热重载原子无中断**：配置错误、目录瞬断、部分写入或并发重载时，是否破坏运行中服务或导致状态错乱？
   7. **安全边界不可穿透**：认证中间件、文件白名单、`rootfs/` 禁区、YAML 安全解析、archive 解压、命令参数构造是否存在绕过链？
   8. **前端全状态韧性**：空库首屏、空集合/错误/断网重连、快速连点、SPA 前进后退刷新、弹窗带参确认时，UI 是否崩溃、丢参或死循环？
   9. **构建交付与运行时一致性**：前端产物嵌入、Docker 镜像/Capability/USER/rootfs 脚本/Release 流水线是否与代码假设一致？
   10. **架构红线零越界**：SQLite 仅用于通知/操作中心且不向脚本开放？无 SSE/WebSocket？无规格外配置字段/事件类型/错误码/枚举成员？
   11. **守护引擎不误伤**：孤儿治理/防爆盘/PID 文件清理是否可能对受管进程、`docker exec` 会话、supd 自身、PID 复用进程发送信号，或误停正常服务？
   12. **降级默认值不可写回（母题 M3）**：任何 `catch`/`err != nil` 分支返回的中性默认值（空串/空列表/零值/空对象），是否可能进入持久化写入路径？它与「真实的空」如何区分？失败信息去哪了？
       *判据*：读失败降级为空且允许保存覆盖真实数据 = 🔴。必须追踪默认值是否流入写盘路径。
   13. **UI 依赖字段可达（母题 M4）**：前端消费字段/参数是否 ⊂ 该端点实际返回/接受的范围？
       *判据*：前端逻辑依赖字段 X 而取数端未请求/未返回 X = 🟠。必须两端对照核验。
3. **高发缺陷嗅探库（全库横向排查）**：将下列 30 类模式在全代码库横向排查：

   **A. 基础并发、I/O 与前端状态模式**
   - **Go nil slice → JSON `null`**：空列表未初始化为 `make([]T, 0)`，前端 `.map`/`.some` 白屏。
   - **查改分离 TOCTOU**：幂等键、已读游标、文件检查与写入、并发计数未在同一临界区/事务内完成。
   - **闭包/指针捕获旧状态**：React 回调捕获 stale state，或 Go goroutine 持有旧配置指针。
   - **排序/淘汰方向反转**：`ORDER BY ASC/DESC` 错误导致误删最新数据。
   - **流式/顺序假设错误**：multipart 字段顺序假设、>8KB stdout 行无排水、大文件未流式限流。
   - **Linux 内核与文件系统陷阱**：remount 丢失原 mount flags、usrmerge 符号链接被破坏、跨文件系统 `os.Rename` 触发 `EXDEV`、共享库被误判为可执行 ELF。
   - **初始化/销毁时序错位**：组件未注册即触发钩子、热重载后旧 goroutine/timer 未停。
   - **前端状态同步漏网**：URL query 残留、Query 失效前缀遗漏、长轮询未走 silent 路径、弹窗确认绕过校验。
   - **静默吞错**：`env.yaml` 缺失 vs 语法错混淆、重复 React key、外部脚本返回字段差异。

   **B. 跨入口、契约与交付模式**
   - **多入口校验不对称**：同一实体经 `POST`/`PUT`/文件编辑器保存/热重载/`supd validate`/导入多个入口写入，校验强度不一致。
   - **作用域键缺失导致同名碰撞**：以扩展名/动作名为 key 而缺少 `serviceName`/scope。
   - **共享可变结构跨组件持有**：多个 Provider/Operator 持有同一 map/slice 指针并在各自的锁下读写。
   - **管道读取与 `Wait()` 时序**：`cmd.Wait()` 在 stdout/stderr 读取 goroutine 排空前执行，导致短命进程输出丢失。
   - **CLI 契约漂移**：CLI 硬编码地址/端口/token、读取已改名字段、协议不匹配或读写错误端点。
   - **零值不可覆盖**：用 `int != 0` 判断「是否设置」导致无法显式覆盖为 0，应使用指针或显式 presence。
   - **失败分支资源未回收**：启动成功后的后续步骤失败转 `failed` 却未杀进程组/关闭 fd。
   - **Handler 内阻塞与 goroutine 放大**：HTTP handler 内同步 `time.Sleep`、对每个条目起 goroutine + `time.After`。
   - **UI 文案与实际行为不符**：过时的「需重启生效」提示、暗色变体 `dark:` 未绑定实际主题选择器（`data-theme`）。
   - **交付默认值与功能前提冲突**：镜像默认 `USER` 非 root 与 `run_as`/Mount Namespace/文档快速启动命令矛盾。

   **C. 反模式深度嗅探（M2 / M3 / M5）**
   - **catch → 默认值 → 可写回（M3）**：`catch`/`err != nil` 分支返回空值且流入 `Marshal`/`Write`/`PUT`/`mutate` 路径。检出见 `docs/devlog/anti-patterns.md` M3。
   - **参数级规格条款未实现/取反（M5）**：规格明文的「某参数 = 某值」「某对话框存在」未落地；须检索规格参数值逐个对照实现。
   - **修复未同层扫荡（M2）**：修复一处却未排查同文件/同路由族的兄弟实现。检出见 `docs/devlog/anti-patterns.md` M2。

   **D. 生命周期域、锁分级与语言级负向陷阱（v4.2 新增，M6 / M7）**
   - **入口中断 `ctx` 误传在途任务（M7）**：停机信号 `ctx` 直传给需排空的异步任务，或前置停机步骤阻塞耗尽总预算饿死后续停服。
   - **嵌套超时倒置截断强杀（M7）**：外层 `WithTimeout` 短于或早于内层优雅期，致 `ctx.Done()` 提前返回跳过强杀/回滚，或等待分支用 `context.Background()` 脱离取消。
   - **在途态提前摘除与同名覆盖退役（M7）**：发出 cancel 即删除运行态记录，或热重建按业务 key 覆盖仍在运行的旧实例（应分离指针主键退役表）。
   - **长寿命 `WithCancel` 漏 `defer cancel()`（M7）**：正常返回路径未释放子 context 导致父节点持续泄漏。
   - **只读共享快照原地懒写 & 锁内重 I/O**：无锁共享配置/注册表被读路径就地修改触发竞态；或后台扫描在状态主锁内执行重 I/O 且未以两级锁提交重算并发变更。
   - **`append([]T(nil), ...)` 抵消空切片初始化（M6）**：浅拷贝把空切片变回 `nil`，使 JSON 重新序列化为 `null`。
   - **路径前缀/组件包含误判（M6）**：`HasPrefix` 缺路径分隔符或 `Contains` 误判同名合法子目录（应统一 `filepath.Rel` 分段校验）。
   - **流式 `Scanner` 漏 `Err()` / 批删漏 `onEvict`（M6）**：`bufio.Scanner` 默认 64KB 截断且未检 `Err()`；批量清空内存历史未联动调用外部资源清理钩子。
4. **强制「清单外发散发现（Exploratory Findings）」**：每个结果文件必须包含该章节；清单外发现与清单内发现**同等记录、同等扣分、同等阻断发布**。若无发现，须写明主动探索了哪些路径及证据。

---

## 第 A 类：后端逻辑正确性（20 分 / 15 项）

> **角色**：资深 Go 后端工程师，对照规格 v1.7 逐条核验，不接受「大体正确」。
> **方式**：阅读每个点名文件的每个函数，记录每处与规格的偏差。

### A-01：状态机转移规则完整性

**文件**：`internal/core/state.go`、`internal/core/state_machine.go`、`internal/core/state_test.go`、`internal/core/state_machine_test.go`

**方法**：
1. 将规格 §2.1.1 的 **11 条转移规则（展开为 17 条有向边）** 制成表格（含 `starting→starting`、`up/ready/starting→down`（on-failure 下 exit 0）等易漏边）。
2. 逐边定位代码实现（`文件:行号`）；反向检查是否存在规格外转移（规格外转移 = 🔴）。
3. 非法转移调用的返回：明确 error 还是静默忽略。
4. `failed` 的进入路径（starting 阶段不可重启、运行中达到 `max_retries`、readiness 超时）各有独立测试。
5. 核对 on-failure 触发条件：手动停止（SIGTERM/SIGINT）不算 failure。

**验收**：17 条边全部有代码对应；无规格外转移；非法转移返回明确错误；`failed` 各进入路径均有测试。

### A-02：重启策略

**文件**：`internal/core/restart.go`、`internal/core/restart_test.go`、`internal/core/restart_max_retries_test.go`、`internal/core/supervisor.go`、`internal/config/defaults.go`

**方法**：
1. 对照 §2.1.5：`policy`（always/on-failure/never）、`backoff_ms=1000`、`max_backoff_ms=30000`、`multiplier=2`、`max_retries=0（无限）`、`reset_after_seconds=300`。
2. 退避公式 `min(backoff_ms * multiplier^retries, max_backoff_ms)` 与溢出保护。
3. 计数器重置锚点：进入 up 或 ready 后 N 秒（无 readiness 时以 up 为锚点）。
4. 全局 `defaults.restart` 与服务级覆盖合并：服务能否**显式覆盖为 0**（零值不可覆盖嗅探）。
5. `never` 退出只更新状态不重启；`max_retries` 耗尽准确进入 `failed`。

**验收**：所有默认值与规格一致；退避与重置有测试；显式 0 覆盖行为正确。

### A-03：扩展执行流程（环境变量、stdout 协议、dry_run、虚拟系统继承）

**文件**：`internal/extension/executor.go`、`internal/extension/run_context.go`、`internal/extension/dispatcher.go`、`internal/stream/drain_reader.go`、`internal/api/service_operator.go`

**方法**：
1. 对照 §2.2.5 扩展执行模型逐步追踪 `executor.go`。
2. 制作全部 `SUPD_*` 环境变量核对表（基础变量、服务级 `SUPD_SERVICE`/`SUPD_SERVICE_DIR`、操作中心 `SUPD_OPERATION_*`、守护血缘 `SUPD_ORIGIN`/`SUPD_VIRTUAL_SYSTEM`），确认拼写、注入条件与值；对照 §2.2.4 层级合并顺序。
3. §2.2.6 `::progress::`/`::result::`/`::notify::` 解析完整性；>8KB 超长行经 `drain_reader.go` 排水不阻塞子进程。
4. **管道时序**：确认所有 stdout/stderr 读取 goroutine 排空后才调用 `cmd.Wait()`（v3.0 已修复项回归核验）。
5. `dry_run=true`：不 fork、日志/任务记录行为与规格一致。
6. 服务私有扩展 `inherit_service_env`（默认 true）+ 服务绑定 `system`：`SUPD_SERVICE_DIR` 重写为 `/opt/<svc>`、workDir 映射为 `/opt/<svc>/extensions/<ext>`；`false` 时回退宿主目录（§2.16.3）。
7. 退出清理顺序：日志刷新 → 读取 goroutine 退出 → 任务状态更新 → 资源释放。

**验收**：环境变量核对表完整；超长行/格式错误容错；管道时序正确；虚拟系统映射与 dry_run 有测试。

### A-04：并发策略四种模式

**文件**：`internal/extension/concurrency.go`、`internal/extension/debounce.go`、`internal/extension/concurrency_test.go`

**方法**（§2.2.7）：
1. **replace**：旧任务终止后新任务才启动；旧任务终止失败的处理；旧任务终态（`killed` vs `canceled`）与 §2.2.10 定义一致。
2. **serialize**：排队而非丢弃；等待中任务状态为 `pending`。
3. **parallel**：无并发限制时的资源风险评估。
4. **debounce:Ns**：N 解析（负数/非数字/零）、新触发重置计时器。
5. 取消/中止的状态标记与规格一致。

**验收**：四种策略各有「正常 + 边界 + 取消」测试；非法 N 有明确错误。

> 并发安全（竞态、Timer.Reset）归 B-05，本项只审行为语义。

### A-05：触发器调度顺序与作用域

**文件**：`internal/extension/dispatcher.go`、`trigger_lifecycle.go`、`trigger_cron.go`、`trigger_on_demand.go`、`trigger_supd_lifecycle.go`、`cron_scheduler.go`、`internal/core/bootstrap.go`、`internal/core/shutdown.go`

**方法**：
1. §2.2.12：以服务为粒度、先全局后服务级、目录字母序串行。
2. `service_lifecycle` 事件集合与 §2.2.3 完全一致；`supd_lifecycle` 的 `pre_start`/`post_ready`/`pre_shutdown` 调用点逐一追踪。
3. cron：字段数（5/6）、时区（服务器本地/UTC）与规格及 UI 标注一致。
4. **作用域键**：Cron 调度键、重试上下文、任务历史、跳转路由是否包含 `serviceName`，多服务同名扩展不碰撞（v3.0 已修复项回归核验）。
5. 多触发器同时触发同一扩展时并发策略的隔离。

**验收**：字母序串行有多服务多扩展测试；三个钩子可追踪；多服务同名扩展零碰撞并有测试。

### A-06：配置热重载六类分类

**文件**：`internal/watch/reload.go`、`internal/watch/reload_classifier.go`、`internal/watch/reload_test.go`、`internal/watch/reload_integration_test.go`

**方法**：
1. 代码六类（`immediate`/`need_restart`/`next_start`/`next_run`/`need_supd_restart`/`no_impact`）对照 §2.4.3 表**逐行**映射，包括 v1.7 新增行：`system.yaml` 字段（需重启绑定服务）、`max_dir_size_mb`/`on_disk_exceeded`/`orphan_policy`（立即）、`settings.orphan_guard`/`storage_guard`（立即）、`auth_*`/`local_networks`（立即）。
2. **反向检查**：`ServiceConfig`/`ExtensionMeta`/`GlobalConfig`/`SystemConfig` 全部字段是否都被分类器覆盖（漏字段 = 改了不生效或误判）。
3. 「无变化」判断依据（内容 vs mtime）；500ms 防抖窗口内多文件变化合并。
4. `starting` 期间变更标记「待生效」，稳定后应用；配置错误时保留旧配置并有用户可见通知。

**验收**：分类表逐行有代码与测试；无漏分类字段；错误配置不破坏运行态。

### A-07：停止流程与超时保障

**文件**：`internal/core/stop.go`、`internal/core/shutdown.go`、`internal/core/stop_test.go`、`internal/core/stop_boundary_test.go`、`internal/core/shutdown_test.go`

**方法**：
1. 对照 §2.1.4 七步：`stopping` → `pre_stop` 扩展（字母序串行）→ SIGTERM 进程组 → 等待 `grace_seconds`(10) → SIGKILL → `down` → 手动停止不触发 on_failure。
2. `timeout_seconds`(60) 覆盖 `pre_stop` + SIGTERM 等待全过程，超时直接 SIGKILL。
3. 默认值定义位置与 `AGENTS.md` §3.2 一致。
4. 全局关机按依赖图**反向拓扑序**停止（§2.1.2、§2.8.1）。

**验收**：七步可逐行追踪；总时限受约束；反序停止有依赖链测试。

### A-08：文件发现、fsnotify 防抖与目录排除

**文件**：`internal/watch/discovery.go`、`discovery_test.go`、`discovery_preserved_data_test.go`、`watcher.go`、`debounce.go`、`watch.go`、`system_watch_test.go`

**方法**：
1. 对照 §2.4.1 核对 `config.yaml`、服务、扩展、`runtimes/`、`systems/` 发现规则。
2. 黑名单 `data/bin/logs/history/cache/tmp/temp/run` 与 `systems/<name>/rootfs/` 彻底跳过（不注册 watcher、不触发重载）。
3. symlink 支持与循环保护。
4. 防抖严格 500ms（§2.4.2）。
5. inotify 失败/句柄耗尽时的日志与降级。

**验收**：发现规则、黑名单、`rootfs/` 跳过各有测试；500ms 可追踪；监听失败不崩溃。

### A-09：操作中心两阶段执行与 RunGateway

**文件**：`internal/extension/operation_registry.go`、`operation_runner.go`、`run_gateway.go`

**方法**（§2.15）：
1. 全局扩展 `actions[].operations` 与服务扩展响应者的收集、去重、作用域解析（多服务同名扩展不串线）。
2. 两阶段：全局顺序 → 服务有界并行（上限 **4**）；失败隔离。
3. `runResults` 容量 **500** 淘汰策略；服务阶段注入 `SUPD_SERVICE`/`SUPD_SERVICE_DIR`。
4. `TriggerSource`/`TriggerUser` 固定 `webui`；`dry_run` 与超时在两阶段中的传播。

**验收**：并发 4 与容量 500 有代码与测试；注入无串线。

### A-10：通知协议与 SQLite 持久化

**文件**：`internal/notification/protocol.go`、`router.go`、`internal/store/store.go`、`migrations.go`、`commands.go`、`queries.go`、`retention.go`、`writer.go`

**方法**：
1. `protocol.go`：8KB 行长、转义、等级仅 `info/success/warning/error`、仅解析 stdout。
2. `router.go`：来源字段由系统上下文绑定，脚本不可伪造；守护告警以 `system_resource_warning` 入库（§2.15）。
3. WAL、版本化迁移、执行历史 30 天/200 条（保留最新）、Topic 30 天/单 Topic 500 条、软删 Topic 超期物理清理。
4. `RecoverInterruptedExecutions` 标记 `interrupted`；删除执行记录事务内级联删除 Run 快照且不影响 Topic。
5. 磁盘只读/写失败时降级；SQLite 不对脚本开放。

**验收**：协议与保留上限全部与规格一致；淘汰方向与软删清理有回归测试。

### A-11：虚拟系统与 Mount Namespace 隔离引擎

**文件**：`internal/nsenter/spec.go`、`enter_linux.go`、`enter_other.go`、`internal/core/launcher.go`、`process_isolated_linux.go`、`process_isolated_other.go`、`cmd/supd/main.go`

**方法**：
1. `main.go` 顶部 `__enter-ns` 拦截在日志/全局状态初始化前执行；失败退出码清晰。
2. 隔离流程：`CLONE_NEWNS` + 递归 `MS_PRIVATE` + 绑定 `/proc`、`/dev`、独立 tmpfs `/tmp`、按需只读绑定 `resolv.conf`/`hosts`/`localtime` + `pivot_root` + 保留原 mount flags 的 remount + 延迟降权 + `syscall.Exec`（§2.16.3）。
3. §2.16.1 **四种组合模式**（原生/仅虚拟路径/仅虚拟系统/叠加）各自路径；挂载覆盖顺序「系统级 < 默认 `/opt/<svc>` < 服务级」。
4. `launcher.go`：`displayCommand` 与 `/proc/<pid>/cmdline` 匹配、`extraFiles` 保持 `fd=3`、剥离外层 `PATH`、相对 `rw` 源目录自动创建。
5. 环境变量 4 层合并与 `PATH` 兜底（§2.16.3）。

**验收**：四种模式均有真实 Namespace 集成测试或清晰平台降级测试；`fd_notify`/PID 文件/进程组信号/隔离 `script` readiness 在隔离下有效。

### A-12：运行时严格识别、WARN 去重与 env 缺失静默

**文件**：`internal/config/runtime_candidate.go`、`runtime_dedup.go`、`runtime_resolve.go`、`internal/watch/discovery.go`、`internal/extension/dispatcher.go`

**方法**：
1. 内置 runtime 仅 `bash`/`sh`（§2.5.2）；三层来源优先级（§2.5.1）。
2. 严格分类器：顶层普通文件/有效 symlink + 可执行位 + ELF 可执行（排除 `.so`、WASM）或合法 shebang（≤255B）；排除点前缀与目录。
3. `config.yaml` 显式配置逃生通道保留宽松校验。
4. WARN 按 `source+alias+path+reason` 去重，恢复后刷新；缓存无无限增长。
5. 可选 `env.yaml` 缺失全链路静默；存在但解析/权限失败才 WARN。

**验收**：共享库、WASM、点前缀负例测试齐全；缺失零 WARN、非法正常 WARN。

### A-13：PID 1、PID 文件孤儿清理、身份权限与单一关机预算

**文件**：`internal/core/pid1.go`、`pidfile.go`、`credential.go`、`internal/identity/identity.go`、`internal/extension/run_as.go`、`internal/system/signal.go`、`internal/core/shutdown.go`、`internal/cli/run.go`

**方法**：
1. PID 1/Subreaper（§2.1.9）：`PR_SET_CHILD_SUBREAPER` + `SIGCHLD` 循环 `Wait4(-1, WNOHANG)` + 兜底 ticker；`--no-pid1` 语义；**与 OrphanGuard 的回收协同**不重复/不抢占 `Wait4`（受管进程退出码不被 reaper 吞掉）。
2. PID 文件扫描清理前经 `/proc/<pid>/cmdline`（含 `displayCommand`）核验，防 PID 复用误杀。
3. 身份（§2.2.13）：User/UID 模式互斥；继承链（服务空→supd；服务级扩展空→服务；全局扩展空→supd，即使由 `service_lifecycle` 触发）；非 root 下服务严格拒绝 vs 扩展宽松警告；目标 UID=当前 UID 返回 nil credential。
4. 单一 `shutdown_grace_seconds` 贯穿 cron stop → 扩展等待 → OrphanGuard 收尾 → GracefulShutdown → HTTP Stop，无叠加超时（§2.8.1）。

**验收**：PID 复用防误杀、继承链、非 root 语义、单一预算均逐行核实并有测试。

### A-14：容器孤儿进程治理（Orphan Guard）【v4.0 新增】

**文件**：`internal/guard/env_detect.go`、`internal/guard/orphan_guard.go`、`internal/guard/proc_snapshot.go`、`internal/guard/guard_test.go`、`internal/api/guard_handler.go`、`internal/cli/orphans.go`、`internal/core/process_manager.go`

**方法**（§2.17.1）：
1. **环境探测**：`/.dockerenv`、`/run/.containerenv`、cgroup v1/v2、overlay rootfs、PID 1 多信号判定；`mode: auto/enabled/disabled` 语义；宿主机默认休眠；内存限额与 `/dev/shm` 采集。
2. **豁免**：`PPID == 0`（`docker exec` 会话）、全局受管 PID 注册表、`orphan_policy: ignore` 的服务、临时忽略（`pid + start_time_ticks`）与持久化命令白名单。
3. **双次确认**：`(pid, start_time_ticks)` 两次一致（默认 `confirm_seconds: 3`）才判定，防 PID 复用与瞬时子进程误判。
4. **四维血缘**优先级：Mount NS inode → `SUPD_ORIGIN`/`SUPD_VIRTUAL_SYSTEM` → `mountinfo` → `cwd`；三类风险 `residual_stopped`/`escaped_running`/`unattributed` 划分正确。
5. **清理策略**：`scan_interval_seconds: 0` 事件驱动 + 60s/10s 自适应；`auto_action: reap_residual` 宽限后 `SIGSTOP → SIGTERM → kill_timeout → SIGKILL`；被 SIGSTOP 的进程在中途失败时是否会被遗留在停止态（必须 `SIGCONT` 或最终 SIGKILL）。
6. 服务停机、虚拟系统删除、关机收尾时的连带清扫；资源熔断阈值（内存/存活时长/数量）。
7. 告警复用 `system_resource_warning` 与通知中心 Topic，**未新增事件类型、错误码或数据库表**（`AGENTS.md` §3.1/§3.3）。
8. API/CLI：`GET /api/system/orphans`（`?refresh=true`）、`POST .../kill`（`targets` / `scope: residual|all` / `force`）、`POST|DELETE .../ignore` 与 `supd orphans list|kill|clean` 行为一致。

**验收**：豁免、双次确认、血缘分类、清理信号序列均有单测；无新增枚举；任何分支都不会向受管进程/supd 自身/豁免进程发信号（与 H-07 交叉核验）。

### A-15：目录空间防爆盘（Storage Guard）【v4.0 新增】

**文件**：`internal/guard/storage_guard.go`、`internal/guard/proc_snapshot.go`、`internal/guard/guard_test.go`、`internal/api/guard_handler.go`、`internal/api/resource_handler.go`

**方法**（§2.17.3）：
1. **低唤醒**：日常只 `Statfs` 分区水位 + `/proc/<pid>/io` 写字节增量（默认 100MB）与最小重扫间隔（默认 15m）触发扫描；确认无周期性全目录遍历。
2. **有界单飞扫描**：同一目录同一时刻只有一个扫描；上限 100,000 inode / 3s；`Blocks * 512` 统计物理占用；Top 3 子目录；不跟随 symlink、不跨挂载点（防扫描宿主大盘或 `rootfs/`）。
3. **缓存**：`<baseDir>/.supd/storage_cache.json` 原子写入（临时文件 + rename）、损坏/版本不符时安全重建。
4. **超限处置**：`default_service_quota_mb` 与服务级 `max_dir_size_mb`（0=继承/不限）；`disk_warn_percent`/`disk_critical_percent` 告警；`on_disk_exceeded: stop` 自动停服走正常停止流程（A-07）且不触发重启风暴（停后不被 restart policy 拉起）。
5. 告警去重/节流，避免每次巡检重复写通知。

**验收**：触发条件、扫描上限、原子缓存、`stop` 处置均有测试；无周期全量遍历。

---

## 第 B 类：并发安全与竞态（10 分 / 6 项）

> **角色**：并发系统专家，精通 Go 内存模型。
> **方式**：引用 `raw/03_race.txt`，对共享状态逐一追踪访问路径；**不重复运行全量 race**，仅针对疑点包定向复现。

### B-01：ProcessManager 与受管 PID 注册表

**文件**：`internal/core/process_manager.go`、`internal/core/process.go`、`internal/guard/orphan_guard.go`（受管 PID 读取侧）

**方法**：制作「字段 → 保护锁 → 读写点」映射表；RWMutex 读写锁使用正确；持锁期间无阻塞调用（`Kill`、`/proc` 读取、网络）；OrphanGuard 读取受管 PID 集合时的快照一致性（不会在注册前一瞬把新进程判为孤儿）。

**验收**：映射表完整；race 零警告；持锁无阻塞 I/O；注册/判定无竞态窗口。

### B-02：EventRingBuffer 与长轮询等待

**文件**：`internal/api/longpoll.go`、`internal/api/longpoll_test.go`、`internal/api/longpoll_integration_test.go`

**方法**：存储结构与写入计数的并发访问；满 200 条覆盖写；等待机制（`sync.Cond`/channel、Broadcast/Signal）语义；多客户端游标独立；request context 取消时立即唤醒退出。

**验收**：race 零警告；200 条覆盖写有并发测试。

### B-03：TaskHistory 并发

**文件**：`internal/extension/task_history.go`、`internal/extension/task_manager.go`

**方法**：写入/查询并发；`UpdateProgress` 与 API 读取并发；惰性清理幂等；`running` → 终态原子性。

**验收**：race 零警告；`UpdateProgress` 并发专项测试。

### B-04：Goroutine 生命周期与泄漏

**文件**：全部含 `go func` 的非测试文件（`grep -rn 'go func' internal/ cmd/` 枚举），重点 `executor.go`、`bootstrap.go`、`longpoll.go`、`cron_scheduler.go`、`drain_reader.go`、`store/writer.go`、`operation_runner.go`、`guard/*.go`、`resource_collector.go`

**方法**：逐个记录退出条件（ctx.Done / channel close / return）；进程意外死亡或超长行时读取 goroutine 能退出；长轮询断开即清理；cron、store writer、guard 巡检在热重载/关机时排空退出；`time.After` 在循环中的 timer 泄漏；必要时用 `runtime.NumGoroutine()` 或 `goleak` 思路验证。

**验收**：每个 `go func` 有退出路径清单；无 goroutine/timer 泄漏。

### B-05：ConcurrencyManager 状态一致性与 Timer 使用

**文件**：`internal/extension/concurrency.go`、`internal/extension/debounce.go`、`internal/extension/concurrency_test.go`

**方法**：replace 旧进程终止前新任务是否已启动（双进程窗口）；serialize 队列关闭安全；`time.Timer.Reset` 用法（Go 1.23+ 语义下仍需确认 Stop/drain 模式与实际 Go 版本一致）；热重载时旧管理器清理；关机期间行为。

**验收**：race 零警告；Timer 用法与工具链版本匹配；热重载清理完整。

### B-06：共享配置快照、SQLite 单写者与 Provider 并发

**文件**：`internal/store/writer.go`、`internal/store/commands.go`、`internal/api/operation_provider.go`、`internal/api/system_provider.go`、`internal/api/service_operator.go`、`internal/api/system_env_handler.go`、`internal/config/runtime_dedup.go`、`internal/guard/*.go`（配置热更新读取）

**方法**：
1. 有界写队列背压/超时、关闭排空顺序、`MarkReadToLast` 原子游标。
2. 相同 `Idempotency-Key` 30 并发下查重与创建同一临界区。
3. **共享可变结构**：`DiscoveryResult`（`Systems`/`Services` 等 map）是否所有读写方共用同一把锁或 copy-on-write 快照替换（v3.0 🔴 回归核验）；全仓搜索其他被多个组件持有的 map/slice 指针。
4. guard 配置/阈值热更新的原子替换。
5. 定向复现：`go test -race -count=10 ./internal/store/... ./internal/api/... ./internal/guard/...`（仅疑点包）。

**验收**：并发幂等、原子游标、共享快照、guard 配置热更新均零竞态并有测试。

---

## 第 C 类：错误处理完整性（6 分 / 5 项）

> **角色**：防御性编程专家，假设每个操作都可能失败。

### C-01：Go 错误丢弃

**文件**：所有非测试 `.go` 文件 + `raw/06_errcheck.txt`

**方法**：对 errcheck 每条命中及 `grep -rn '_ = ' internal/ cmd/` 结果分类（安全忽略/不应忽略）；写入路径 `Close`/`Sync` 错误不得静默丢弃；goroutine 内只 log 不上报导致功能静默失败的情况。

**验收**：每处命中有分类结论；写路径 Close 错误不丢弃。

### C-02：HTTP API 错误响应一致性

**文件**：`internal/api/errors.go`、所有 `*_handler.go`、`internal/errors/codes.go`、`internal/errors/http_mapping.go`

**方法**：列出错误 helper；查找绕过 helper 的 `http.Error`/裸 `json.Encode`；**26 个错误码 → HTTP 状态码**与规格 §5.4 逐一比对（含 `SYSTEM_NOT_FOUND`/`SYSTEM_EXISTS`/`SYSTEM_IN_USE`/`ISOLATION_UNSUPPORTED`(422)）；状态码语义（长轮询超限 503 `SERVICE_BUSY`、被引用 409）。

**验收**：统一 helper；26 码映射完整一致。（500 响应内容泄露归 H-04）

### C-03：配置解析与校验错误质量

**文件**：`internal/config/` 全部、`internal/api/file_handler.go`（保存校验）

**方法**：解析错误含文件名与行列号（§2.11.8 错误响应含位置信息）；`yaml_safe.go` 超限错误告知具体限制；类型不匹配可定位字段路径；校验错误指向字段与规则；热重载失败有用户可见日志/事件。

**验收**：解析错误含位置；校验错误精确到字段；热重载失败可见。

### C-04：进程启动与监控错误处理

**文件**：`internal/core/process.go`、`internal/core/bootstrap.go`、`internal/core/supervisor.go`、`internal/core/readiness*.go`

**方法**：`Start()` 失败迁移 `failed` 并清理 fd；立即退出不被误判为运行；四类 readiness 超时后进程被杀、状态更新；**启动后任一后续步骤失败**（readiness checker 创建、PID 文件写入、隔离准备）都会杀进程组并释放资源；重启循环中 log fd/pipe 不累积泄漏（`/proc/<pid>/fd` 验证）。

**验收**：所有失败路径有状态迁移与资源回收；无 fd 泄漏。

### C-05：扩展执行错误与任务状态完整性

**文件**：`internal/extension/executor.go`、`task.go`、`failure_handler.go`

**方法**：**5 种任务终态**（success/failed/timeout/canceled/killed）进入路径表（另 2 种非终态 pending/running）；非零退出码记录；超时（默认 600s/硬上限 1800s）SIGKILL 并 Wait 回收；`killed` vs `canceled` 语义与 §2.2.10 一致；§2.2.11 失败处理一致。

**验收**：终态路径表完整；超时无僵尸；killed/canceled 区分明确。

---

## 第 D 类：API 层审计（7 分 / 7 项）

> **角色**：API 设计评审师，对照规格 §2.6（风格、状态码、长轮询、端点清单、白名单）。

### D-01：路由注册完整性与多余端点

**文件**：`internal/api/server.go` + `raw/11_routes.txt`

**方法**：完整路由清单（规格 §2.6.5 当前声明 **106 个**）与规格逐条对照，数量或路径不一致即记录；对每个端点标注前端/CLI 调用方（`api-client.ts`、`internal/cli/`）；无调用方的端点评估保留价值与安全面；GET 无写副作用；路径命名一致。若 `deviations.md` DEV-008 登记数量已过时，记为「偏差台账需更新」。

**验收**：清单与规格一致或差异全部登记；无 GET 写副作用。

### D-02：认证中间件完整性

**文件**：`internal/api/middleware.go`、`auth_handler.go`、`auth_provider.go`、`server.go`

**方法**：三种模式逐一追踪；`local_skip` 内网判定（§2.7.2）是否只看对端 IP、是否信任 `X-Forwarded-For`；IPv6 回环与 IPv4-mapped 地址；每个非公开端点都在中间件作用域内（含静态资源与 `/api/health` 的公开边界）；`DynamicAuthMiddleware` 热更新后立即生效且无并发撕裂。

**验收**：无漏网端点；IPv6/映射地址有测试；动态切换生效。（Token 生成/比较/存储归 H-05）

### D-03：长轮询并发限制

**文件**：`internal/api/longpoll.go`、`notification_handler.go`、`longpoll_test.go`

**方法**：全局 50 / 单客户端 5 计数器原子性与 TOCTOU；正常/超时/panic 断开均减计数；超限 503 `SERVICE_BUSY`；`/api/events/poll` 与 `/api/notifications/changes` 是否共享上限（以 §2.6.4 为准）；客户端识别方式。

**验收**：无 TOCTOU；所有断开路径减计数且有测试；状态码正确。

### D-04：文件 API 行为契约

**文件**：`internal/api/file_handler.go`、`file_provider.go`、`history_handler.go`、`upload.go`

**方法**：保存前按文件名严格校验（`strictValidateByFileName`，含 `system.yaml`）；历史版本 50 个淘汰（§2.11.5）；不自动保存策略；大小限制在流式读取层实施；写入原子性（临时文件 + rename）。

**验收**：校验、历史、原子写、流式限制均核实。（路径穿越攻击向量归 H-03）

### D-05：Provider 数据转换与空切片序列化

**文件**：`internal/api/adapters.go`、`internal/api/*_provider.go`、`service_ops.go`、`service_history.go`、`resource_handler.go`、`guard_handler.go`

**方法**：转换函数字段对照、单位转换、nil guard、枚举 `default` 分支；**所有数组字段空时序列化为 `[]`**（含 `warnings`、`topics`、`responders`、`mounts`、`services`、`processes`、`escaped_orphans` 等）。

**验收**：核心转换有对照与 nil guard 记录；无 `null` 数组。

### D-06：上传/导出/导入与运行时原子上传

**文件**：`internal/api/upload.go`、`export_handler.go`、`runtime_provider.go`、`system_handler.go`、`internal/archive/`

**方法**：100MB 限制在 `http.MaxBytesReader`（multipart 解析前）；导出包结构与 §2.12.2 一致；导入流程 §2.12.5（预览/确认协议）；`POST /api/systems/import` 兼容任意 multipart 字段顺序、失败清理临时文件；runtime 上传 `.supd-tmp-*` + fsync + rename、分类失败 400；并发导入互不干扰。

**验收**：限制位置正确；导入失败零残留；协议与规格一致。（zip slip/符号链接逃逸归 H-03）

### D-07：操作中心、通知中心、虚拟系统与服务写入契约

**文件**：`internal/api/operation_handler.go`、`operation_provider.go`、`notification_handler.go`、`notification_provider.go`、`system_handler.go`、`system_provider.go`、`system_env_handler.go`、`service_handler.go`

**方法**：
1. 操作：`Idempotency-Key` 10 分钟 TTL 与重放、KV 透传、`dry_run`、无响应者 `responders: []`。
2. 通知：Topic 列表/详情/已读游标/软删后 404/清空、`changes` 的 epoch 与 seq 语义。
3. 虚拟系统：CRUD、clone、env；无命令执行类 Web API；删除被引用系统 409。
4. **多入口校验对称**：`POST /api/services`、`PUT /api/services/{name}`、文件编辑器保存、导入、热重载加载 对同一字段使用同一校验函数（`system`/`runtime` 互斥、`readonly_host_system`、`mounts`、守护字段）。

**验收**：幂等、软删、409、多入口校验对称均有测试。

---

## 第 E 类：前端 UI/UX 质量（7 分 / 10 项）

> **角色**：资深前端工程师兼 UX 设计师。
> **方式**：逐文件阅读组件，评估 loading/error/empty 三态、交互与视觉反馈；设计基准为规格 §2.9（含 §2.9.12 设计系统）、§2.10、§2.11、§4。

### E-01：页面三态与骨架屏

**文件**：`web/src/pages/*.tsx`（**13 个**：Dashboard/Services/ServiceDetail/Extensions/ExtensionDetail/Operations/Notifications/Systems/CronTasks/Events/Files/Settings/Orphans）、`components/ui/Skeleton.tsx`

**方法**：每页 isLoading/isError/empty 三态矩阵；详情页子块独立加载；轮询刷新不重现骨架屏；骨架形状避免布局抖动。

**验收**：13 页三态矩阵完整；轮询不闪骨架。

### E-02：错误反馈机制

**文件**：所有页面、`components/ui/Toast.tsx`、`TaskToast.tsx`、`components/ErrorBoundary.tsx`、`lib/error-utils.ts`、`lib/i18n.ts`

**方法**：所有 `useMutation` 有 `onError`（清单）；错误码转中文可理解提示；长轮询断开走 silent 路径无 toast 风暴并有降级提示；ErrorBoundary 覆盖层级。

**验收**：mutation 清单全覆盖；断网有专门提示。

### E-03：表单交互

**文件**：`components/service/ServiceForm.tsx`、`EnvEditor.tsx`、`components/common/MountListEditor.tsx`、`components/extension/OperationsTagInput.tsx`、`pages/Systems.tsx`、`pages/Settings.tsx`、`pages/Operations.tsx`、`pages/Notifications.tsx`

**方法**：字段校验覆盖 §2.10.2/§2.10.3 约束（含 v1.7「空间配额与孤儿治理」折叠区：`max_dir_size_mb`/`on_disk_exceeded`/`orphan_policy`）；命令引号分词往返无损；runtime 无前端硬编码兜底；重复标签 key 唯一；danger 确认完整透传 KV；幂等键 `onSettled` 清理；URL query 双向同步；防重复提交；取消/重置恢复。

**验收**：字段校验核对表；上述交互逐项核实。

### E-04：Monaco YAML 编辑器

**文件**：`components/editor/MonacoEditor.tsx`、`EditorTabs.tsx`、`stores/editor.ts`

**方法**：主题联动；8 标签上限友好提示；未保存标记；路由切换后从 store 恢复；YAML 校验与位置高亮（§2.11.7/§2.11.8）；离开页面未保存提醒。

**验收**：主题联动、上限提示、内容保留均通过。

### E-05：响应式布局与长文本

**文件**：`styles/`、所有页面

**方法**：min-width 保护；长文本截断 + Tooltip；大数据量日志/历史分页或虚拟滚动；BottomDrawer 小窗口不遮挡关键操作；1280px 无横向滚动。

**验收**：截断与 Tooltip 全覆盖；大表有分页/虚拟滚动。

### E-06：主题系统一致性

**文件**：`lib/theme.tsx`、`styles/globals.css`、`components/ui/`（12 个基础组件）、业务组件、`IconPicker.tsx`/`IconRenderer.tsx`

**方法**：硬编码颜色清单；`dark:` 变体是否绑定实际主题选择器（`data-theme`）；7 种服务状态色在两主题下对比度 ≥ 4.5:1；次级文本色对比度；Monaco 主题联动。

**验收**：无未登记硬编码色；对比度达 WCAG AA。

### E-07：全局搜索（Ctrl+K）

**文件**：`components/GlobalSearch.tsx`、`App.tsx`

**方法**：根组件注册；与 Monaco/浏览器快捷键冲突处理；搜索范围按规格；方向键/Enter/Esc/Tab；结果跳转正确（服务级同名扩展跳转到正确作用域）。

**验收**：全页面可触发；键盘可完成全部操作。

### E-08：底部任务浮窗

**文件**：`components/BottomDrawer.tsx`、`components/ui/TaskToast.tsx`

**方法**：对照 §4.4：数据来源与刷新频率；多任务上限与溢出；进度展示；完成后消失时机与过渡；失败原因可见与详情/日志入口；展开高度上限。

**验收**：不无限堆叠；失败信息可见可跳转。

### E-09：前端全功能覆盖与操作人性化

**文件**：`web/src/pages/`、`components/`、`stores/`、`hooks/`

**方法**：后端可变参数与功能在前端有入口或注明不支持原因；§4.1/§4.2 边界操作与 §4.3「执行」按钮统一语义；高危操作二次确认；长操作 loading；连贯流程上下文保留。

**验收**：功能覆盖对照表；危险操作统一确认。

### E-10：进程治理页与守护设置【v4.0 新增】

**文件**：`pages/Orphans.tsx`、`pages/Settings.tsx`（orphan_guard/storage_guard 区块）、`components/service/ProcessTree.tsx`、`components/dashboard/SystemResources.tsx`、`StatusBar.tsx`、`types/guard.ts`、`router.tsx`

**方法**：`/orphans` 页面三态；风险分类展示与筛选；kill（单个/residual/all/force）均有确认且 `all`/`force` 有醒目危险提示；忽略/白名单增删；`refresh` 节流防连点；宿主机休眠态有说明而非空白；`memory_metric` pss/rss 标注；`deleted_open_mb` 展示；`types/guard.ts` 与后端字段一致（与 F-02 交叉）。

**验收**：危险操作确认完整；休眠/不支持态有说明；类型与后端一致。

---

## 第 F 类：前后端 / CLI 一致性（8 分 / 7 项）

> **角色**：全栈集成工程师，逐端点比对数据结构。

### F-01：请求结构一致性

**文件**：`web/src/lib/api-client.ts`、`web/src/types/*.ts`、页面 API 调用、对应 handler

**方法**：每个 POST/PUT 请求体 ↔ 后端结构体逐字段（名称、类型、必填）；后端接受但前端从不发送的字段（功能盲区）；前端发送但后端忽略的字段。

**验收**：POST/PUT 对照表；无遗漏关键字段。

### F-02：响应结构一致性

**文件**：`web/src/types/*.ts`、`api-client.ts`、`internal/api/adapters.go`、各 provider/handler

**方法**：前端期望而后端不返回的字段；TS `?:` 与 `omitempty` 对应；枚举 union 覆盖后端全部值（含 `interrupted`、`memory_metric`、孤儿风险三类）。

**验收**：无访问 undefined 风险清单；枚举一致。

### F-03：服务状态展示一致性

**文件**：前端状态组件、`internal/core/state.go`

**方法**：7 种状态视觉映射表；`failed` 有清除入口（`clear-failed`）；标签文本与后端值一致；「待生效」提示（§2.4.3）。

**验收**：映射表完整；清除入口存在。

### F-04：扩展任务状态展示一致性

**文件**：前端任务组件、`internal/extension/task.go`

**方法**：7 种任务状态映射；`killed` 与 `canceled` 视觉区分；进度呈现；时间时区格式。

**验收**：映射表完整；killed/canceled 可区分。

### F-05：Cron 配置与展示一致性

**文件**：`web/src/pages/CronTasks.tsx`、`internal/api/cron_handler.go`、`cron_provider.go`

**方法**：下次执行时间由后端计算；表达式校验；状态对应；时区标注；服务级同名扩展的 cron 条目可区分。

**验收**：后端计算下次时间；时区无歧义。

### F-06：Settings 前后端一致性

**文件**：`web/src/pages/Settings.tsx`、`internal/api/settings_handler.go`、`settings_provider.go`

**方法**：每个配置项 ↔ 后端字段对照（含 orphan_guard/storage_guard）；PUT/PATCH 语义；**生效提示与 §2.4.3 一致**（只有 `http_listen`/`extension_dirs` 需重启 supd）；切换 `always_token` 防锁死；保存失败回滚显示。

**验收**：对照表完整；提示文案与实际生效语义一致；有防锁死流程。

### F-07：CLI ↔ API 契约一致性【v4.0 新增】

**文件**：`internal/cli/`（`client.go`、`root.go`、`status.go`、`start.go`、`stop.go`、`restart.go`、`signal.go`、`logs.go`、`ext.go`、`export.go`、`import.go`、`token.go`、`reload.go`、`runtimes.go`、`sys.go`、`orphans.go`、`validate.go`）、对应 handler、规格 §2.13

**方法**：
1. 命令清单与 §2.13.2 逐条比对（缺失/多余/参数不一致）。
2. 每个调用 API 的命令：HTTP 方法、路径、Content-Type（JSON vs `multipart/form-data`）、请求字段、响应字段解析与后端**逐字段**比对；对照 `raw/11_routes.txt`。
3. 客户端构造：地址/端口来自 `--config`/`--workdir` 解析的 `http_listen`，而非硬编码；`always_token` 模式下 token 来源；`local_skip` 与远程场景。
4. 错误响应解析：结构化错误码转为可读输出并返回非 0 退出码。
5. 读-改-写类命令（如 runtimes install/remove）是否使用正确端点且不覆盖其他配置。

**验收**：命令 ↔ 端点对照表；协议/字段/端点零不一致；自定义端口与 `always_token` 下可用。

---

## 第 G 类：性能与资源管理（6 分 / 6 项）

> **角色**：性能工程师，关注 CPU/内存/FD/goroutine/唤醒次数。

### G-01：日志写入性能与磁盘满降级

**文件**：`internal/logging/logger.go`、`writer.go`、`disk_check.go`、`rotate.go`、`catchall.go`、`search.go`

**方法**：缓冲写入；轮转条件与轮转期间连续性；磁盘满 catchall 缓冲大小与满后行为；多服务写锁独立；1000 行搜索为流式读取（§2.1.7）；扩展运行日志 10MB 上限（§2.2.16）。

**验收**：搜索流式；磁盘满不阻塞业务；上限值一致。

### G-02：长轮询内存与连接管理

**文件**：`internal/api/longpoll.go`、`notification_handler.go`

**方法**：单连接开销估算；200 条缓冲固定开销；服务端超时上限；同客户端重复建连处理；50 连接总内存估算。

**验收**：有服务端超时；估算数值记录在案。

### G-03：前端轮询策略

**文件**：`web/src/App.tsx`、`lib/api-client.ts`、`lib/query-client.ts`、`hooks/useNotificationChanges.ts`、各页 `useQuery`

**方法**：长轮询与短轮询现状（严禁引入 SSE/WebSocket）；全部 `refetchInterval` 清单；页面隐藏时暂停/降频；路由切换取消订阅；失效前缀完整（含 `operation-execution`、`notification-topics-bell`、orphans/resources）。

**验收**：轮询清单；隐藏页降频；路由切换取消。

### G-04：内存分配热点

**文件**：`internal/api/adapters.go`、`internal/extension/executor.go`、`internal/core/bootstrap.go`、`internal/guard/proc_snapshot.go`

**方法**：高频 adapter 临时分配；env 切片构建；日志读取 buffer 复用；对已有 benchmark 运行 `go test -run=^$ -bench=. -benchmem`（无 benchmark 则记录并给出建议，不强制新写）。

**验收**：记录 alloc/op 基准或「无 benchmark」结论；>10KB/op 热点给出建议。

### G-05：依赖图算法复杂度

**文件**：`internal/core/dependency.go`、`dependency_test.go`、`dependency_integration_test.go`

**方法**：拓扑排序算法与 O(V+E)；自引用与多级循环检测并在 WebUI 提示循环路径（§2.1.2）；依赖状态变化自动重算；热重载重建开销；50 服务基准。

**验收**：O(V+E)；自引用/多级循环有测试；50 服务 < 10ms。

### G-06：单遍 `/proc` 快照、PSS 与资源采集【v4.0 重写】

**文件**：`internal/guard/proc_snapshot.go`、`internal/api/resource_collector.go`、`resource_handler.go`、`port_collector.go`

**方法**（§2.17.2）：
1. 单遍遍历 `/proc` 获取进程树/CPU 差值/线程数/僵尸数/FD 数/`io` 写入量，结果缓存 **2s** 且 API 与守护引擎共享同一快照（无重复遍历）。
2. `smaps_rollup` PSS 缓存 **5s**；不可读回退 RSS 并正确标记 `memory_metric`。
3. `(deleted)` FD 聚合 `deleted_open_mb`/`deleted_open_files` 开销可控。
4. **Handler 内无同步 `time.Sleep`**；无「每进程一个 goroutine + `time.After`」放大（v3.0 回归核验）；采集有 context deadline。
5. 进程已退出时快速失败；单飞（并发请求不触发多次全量遍历）。
6. 实测 100 进程场景 `GET` 资源/进程接口响应时间。

**验收**：缓存 TTL 与规格一致；单飞共享；响应 < 200ms（记录实测值）。

---

## 第 H 类：安全性审计（10 分 / 7 项）

> **角色**：应用安全工程师，假设调用者恶意，对所有外部输入威胁建模。

### H-01：YAML 解析安全

**文件**：`internal/config/yaml_safe.go`、`yaml_safe_test.go`

**方法**：深度限制（100）在解析阶段生效；别名展开限制（50）防 YAML bomb；构造 101 层与 bomb 用例；危险类型标签拒绝；所有 YAML 入口（文件加载、API 保存、导入、热重载）都走安全解析（§2.14.2）。

**验收**：超限在解析阶段拒绝；bomb 内存 < 100MB；全入口统一。

### H-02：命令注入

**文件**：`internal/core/process.go`、`launcher.go`、`command.go`、`internal/config/command.go`、`internal/nsenter/enter_linux.go`、`internal/extension/executor.go`、`internal/core/readiness_script.go`、`internal/guard/orphan_guard.go`

**方法**：枚举全部 `exec.Command`/`syscall.Exec`，查找 `sh -c` 拼接；`CommandArgs` POSIX 分词后 argv 直传；扩展 `entry`/runtime 拼接方式；KV 参数/服务名进入 env 时不被二次解析；readiness 脚本路径约束；进程组 `Setpgid`。

**验收**：无 `sh -c "$userInput"`；argv 直传。

### H-03：路径穿越综合审计（唯一负责项）

**文件**：`internal/api/path_whitelist.go`、`path_whitelist_test.go`、`file_handler.go`、`security.go`、`internal/archive/archive.go`、`internal/archive/rootfs.go`、`internal/config/mount.go`

**方法**：
1. 攻击向量逐一构造（单测或真实请求）：`../`、`%2F`/`%2e` 编码、双重编码 `%252F`、`....//`、绝对路径、null byte、`systems/<name>/rootfs/` 越界、`baseDir` 根本身的层级判定。
2. symlink：`Lstat` vs `Stat`、`EvalSymlinks` 后再判白名单；中间目录 symlink。
3. archive：zip slip、越界 symlink/hardlink、设备文件、超大解压比。
4. `<baseDir>/data/supd.db`、`.supd/`（pids、storage_cache.json）不可经文件 API 读写覆盖。
5. 所有接受路径参数的端点均经白名单（含 runtime 上传、系统导入、日志读取）。

**验收**：全部向量被拦截且有测试；archive 逃逸测试通过；敏感内部文件不可访问。

### H-04：信息泄露（唯一负责项）

**文件**：所有 handler、`internal/api/errors.go`、`internal/logging/`、`export_handler.go`

**方法**：panic 恢复后响应无堆栈；500 响应无内部绝对路径/SQL/系统错误原文；日志无 token/密码；导出包是否包含 `auth_token` 明文；404 vs 403 不必要区分。

**验收**：500 无内部信息；日志无凭据；导出敏感信息有处理策略。

### H-05：Token 生命周期（唯一负责项）

**文件**：`internal/cli/token.go`、`internal/api/middleware.go`、`auth_handler.go`、`internal/config/config.go`、`components/settings/TokenManager.tsx`

**方法**：`crypto/rand` 且 ≥128 bit；存储方式与规格 §2.7.3 一致；`subtle.ConstantTimeCompare`；传输方式；前端存储位置（localStorage 风险说明）；token 轮换后旧 token 与已建立长轮询的撤销窗口；token 不入日志。

**验收**：随机源、常数时间比较、日志零出现。

### H-06：Mount Namespace / pivot_root 隔离逃逸

**文件**：`internal/nsenter/enter_linux.go`、`spec.go`、`internal/config/mount.go`、`internal/core/launcher.go`

**方法**：递归 `MS_PRIVATE` 先于任何挂载；旧根 `MNT_DETACH` 卸载；remount 保留 `nosuid/nodev/noexec`；`readonly_host_system` 仅处理非 symlink 真实目录；target 禁区 `/`、`/proc`、`/dev`、`/sys` 及子路径；source 相对路径 `..` 逃逸与 symlink 逃逸（`EvalSymlinks`）；降权在 exec 前完成；`__enter-ns` 只接受受控规格输入（不可由外部参数注入任意挂载）。

**验收**：逐行核实；禁区与 readonly 有负例单测与真实 Namespace 验证。

### H-07：进程清理误杀防护【v4.0 新增】

**文件**：`internal/guard/orphan_guard.go`、`internal/core/pidfile.go`、`internal/core/pid1.go`、`internal/core/stop.go`、`internal/api/guard_handler.go`、`internal/cli/orphans.go`

**方法**：
1. 枚举全部 `syscall.Kill`/`unix.Kill`/`Process.Signal` 调用点，逐个确认目标 PID 来源与校验：负 PID（进程组）是否可能为 0/-1/supd 自身进程组；PID 复用（`start_time_ticks`）核验。
2. `POST /api/system/orphans/kill` 的 `targets` 是否只能命中**当前快照中已判定为孤儿**的进程，不能借此杀任意 PID（含受管服务、supd、PID 1、豁免进程）。
3. `scope: all` + `force` 的权限与确认要求；`ignore` 白名单持久化写入的原子性与注入风险。
4. `SIGSTOP` 后异常路径不会遗留停止态进程。

**验收**：每个信号发送点有校验证据；API 无法杀任意 PID；有负例测试。

---

## 第 I 类：死代码与冗余（2 分 / 4 项）

> **角色**：代码质量工程师。

### I-01：Go 未使用代码

**文件**：`raw/05_staticcheck.txt`（U1000）+ 可用时 `deadcode -test ./...`

**方法**：逐条确认 U1000 是否真死代码（排除 build tag、反射、测试专用）；空骨架文件；测试中未使用 helper。

**验收**：死代码清单与处置意见。

### I-02：前端未使用代码

**文件**：`web/src/**`、`web/package.json`

**方法**：`lib/utils.ts`、`components/ui/*` 各导出的引用情况；`lib/i18n.ts` 未使用 key；未被 import 的依赖；`types/` 中未使用类型。

**验收**：未使用 export/key/依赖清单。

### I-03：重复代码

**文件**：全部代码

**方法**：adapter 重复转换；handler 参数提取重复；`trigger_*.go` 公共逻辑；前端数据获取模式；可用时 `jscpd`（不可用则人工抽取 >20 行重复块并说明方法）。

**验收**：>20 行重复块清单与抽象建议。

### I-04：过时与误导性注释（唯一负责项）

**文件**：所有 `.go`、`.ts`、`.tsx`

**方法**：`TODO/FIXME/HACK/XXX` 处置状态；引用开发阶段 `Task X.X` 与旧规格版本（`v1.6` 等）的注释；注释描述与实现不符（重点复杂函数 Top10）；「临时」方案是否仍临时。

**验收**：每条有处置意见。

---

## 第 J 类：过度设计识别（1 分 / 3 项）

> **角色**：务实工程师，评估抽象与规模匹配度。

### J-01：接口抽象层必要性

**文件**：`internal/api/interfaces.go`

**方法**：以**实际**接口数量为准（DEV-004 登记为 13 个，若已变化需记录）；每个接口实现者数量、mock 使用、方法数；合并建议。

**验收**：每个接口存在理由清单。

### J-02：配置结构复杂度

**文件**：`internal/config/`（当前 20 个非测试文件）

**方法**：嵌套层级；`defaults.go` 组织；各 `*_validate.go` 可合并性；文件拆分合理性。

**验收**：可合并建议与嵌套深度评估。

### J-03：前端状态管理复杂度

**文件**：`web/src/stores/auth.ts`、`editor.ts`、`hooks/useNotificationChanges.ts`、`hooks/useServiceActions.ts`

**方法**：全局共享必要性；Query 缓存与 zustand 数据重叠；可降级为局部 state 的状态。

**验收**：重叠清单与简化建议。

---

## 第 K 类：配置与校验完整性（5 分 / 6 项）

> **角色**：配置系统专家。**注意**：任何「建议新增字段」都违反 `AGENTS.md` §3.3，只能作为「需人工裁决」。

### K-01：服务配置字段校验

**文件**：`internal/config/service.go`、`service_validate.go`、`validate.go`、`service_test.go`

**方法**：`ServiceConfig` 全字段（含嵌套与 v1.7 新增守护字段）制成清单并标注校验状态；`name` 长度/字符集（`/` 对 chi 路由的影响）；`command` 空字符串与 `[""]`；`depends_on` 自引用与不存在服务的处理时机。

**验收**：字段校验清单完整；非法 name 被拒绝。

### K-02：扩展配置字段校验

**文件**：`internal/config/extension.go`、`extension_validate.go`、`extension_test.go`

**方法**：`ExtensionMeta` 全字段清单；`actions[].id` 与 `operations` 唯一性与字符集；cron 表达式在加载时校验；`button_style` 枚举；`timeout` ≤ 1800；`ValidateExtensionForScope`、`inherit_service_env`、`system`/`mounts` 在全局 vs 服务级的约束。

**验收**：唯一性、cron、timeout 上限、作用域约束均在加载阶段生效。

### K-03：运行时配置校验

**文件**：`internal/config/runtime.go`、`runtime_validate.go`、`runtime_resolve.go`

**方法**：binary 存在性与可执行性校验时机；循环别名检测；三层来源优先级（§2.5.1）；§2.5.7 可用性校验语义。

**验收**：循环别名有清晰错误；校验时机与规格一致。

### K-04：全局配置校验

**文件**：`internal/config/config.go`、`defaults.go`、`config_test.go`

**方法**：`auth_mode` 枚举；`log_dir`/workdir 启动验证；默认值填充顺序；配置文件缺失行为；§2.3.1 所有 `settings.*` 字段（含 `orphan_guard`/`storage_guard`）都有默认值且与规格一致。

**验收**：非法枚举拒绝；默认值逐项一致。

### K-05：虚拟系统、命令格式与 MountSpec 校验

**文件**：`internal/config/system.go`、`mount.go`、`command.go`、`service_validate.go`

**方法**：`SystemConfig` name/rootfs/env 校验；MountSpec 短语法、禁区、`..` 逃逸、同文件重复 target、跨层覆盖、`rootfs/opt/<svc>` 非空警告、单文件 `rw` 警告（§2.16.2）；`CommandArgs` 空命令/未闭合引号/双格式；`system` 与 `runtime`、`readonly_host_system` 与 `system` 互斥；引用不存在系统的提示。

**验收**：上述约束均有校验与单测。

### K-06：守护配置校验【v4.0 新增】

**文件**：`internal/config/config.go`、`defaults.go`、`service.go`、`service_validate.go`、`validate.go`

**方法**：`settings.orphan_guard`（`mode`、`confirm_seconds`、`scan_interval_seconds`、`auto_action`、`kill_timeout`、熔断阈值、白名单）与 `settings.storage_guard`（`default_service_quota_mb`、`disk_warn_percent`/`disk_critical_percent`、写增量与重扫间隔）的范围/枚举/相互关系（warn < critical、百分比 0～100、负数）；服务级 `max_dir_size_mb` ≥ 0、`on_disk_exceeded` ∈ {alert, stop}、`orphan_policy` ∈ {inherit, ignore}；字段集合与 §2.3.1/§2.3.2 完全一致（无规格外字段）。

**验收**：非法值在加载阶段拒绝并定位字段；字段集合零越界。

---

## 第 L 类：测试覆盖质量（5 分 / 5 项）

> **角色**：测试工程师，关注有效性而非数字。

### L-01：关键路径测试有效性

**文件**：`raw/04_cover.txt` + 所有 `*_test.go`

**方法**：低覆盖文件排序；重点评估 `state_machine.go`、`launcher.go`、`enter_linux.go`、`concurrency.go`、`operation_runner.go`、`store/`、`notification/`、`reload_classifier.go`、`runtime_candidate.go`、`path_whitelist.go`、**`guard/`（orphan_guard 1600+ 行仅一个测试文件）**、`internal/cli/`；未覆盖代码是否关键路径；是否存在只为覆盖率而无断言的测试。

**验收**：关键文件覆盖率记录；state_machine/concurrency/path_whitelist ≥ 80%；guard/cli 补测建议。

### L-02：边界值测试

**文件**：含上限值的测试

**方法**：对 `AGENTS.md` §3.2 全部 **18 项**数值逐项检查「上限值通过 + 上限+1 被拒/淘汰」两个用例，并补充 v1.7 守护常量（扫描 100,000 inode/3s、快照 2s/PSS 5s 缓存、`confirm_seconds`）。

**验收**：边界用例矩阵（数值 → 测试名 / 缺失）。

### L-03：竞态与并发测试设计

**文件**：并发相关测试 + `raw/03_race.txt`

**方法**：引用 race 原始输出（失败包已在 Phase 0 以 `-count=10` 复现）；并发测试同步方式（WaitGroup/channel，而非 `time.Sleep` 等待）；依赖 sleep 的易抖测试清单；并发触发扩展/状态机/debounce/replace 场景。

**验收**：race 零警告；易抖测试清单与改进建议。

**变异测试**：至少对 **3 个关键防护**做变异证伪——人为注入缺陷后测试**必须变红**，注入后还原并确认工作区无残留。优先选「并发中途取消」「写盘守卫」「棘轮守卫」等易写成永绿断言的防护（现有守卫清单见 `docs/devlog/anti-patterns.md`）。

### L-04：集成测试现状

**文件**：`internal/api/server_test.go`、`lifecycle_integration_test.go`、`longpoll_integration_test.go`、`internal/watch/reload_integration_test.go`、`internal/core/dependency_integration_test.go`、`internal/cli/*_test.go`

**方法**：现有集成测试清单；三种认证模式；服务全生命周期；热重载端到端；长轮询端到端；**CLI 对真实 HTTP 服务的契约测试**；缺失项按「价值 × 难度」排序。

**验收**：覆盖清单与缺失优先级列表。

### L-05：Namespace、SQLite 与环境注入集成测试

**文件**：`internal/core/isolation_linux_test.go`、`internal/store/*_test.go`、`internal/extension/lifecycle_trigger_integration_test.go`、`internal/guard/guard_test.go`

**方法**：`unshare -rm go test -v -run TestIsolation ./internal/core/...` 能否运行及覆盖四种组合模式、`fd_notify`+PID 文件+隔离 script+超时强杀；SQLite WAL/并发幂等/原子游标/中断恢复/淘汰与软删；`SUPD_SERVICE_DIR` 两种模式真实验证；guard 在非容器环境下的可测试性（探测注入/伪 `/proc`）。

**验收**：均有可重复执行的集成测试并通过，或记录不可执行原因。

---

## 第 M 类：通用工具链扫描（2 分 / 5 项）

> **角色**：代码质量工程师，无偏见全量扫描。**M 类是工具原始输出的唯一责任方**，其他类别引用其结果。

### M-01：静态分析

**输入**：`raw/01_build.txt`、`05_staticcheck.txt`、`06_errcheck.txt`

**方法**：`go vet` 零警告为硬性要求；staticcheck 每条给出「修复/豁免+理由」；errcheck 风险分级（与 C-01 共享结论，不重复计分）。

### M-02：竞态检测

**输入**：`raw/03_race.txt`

**方法**：记录每包耗时、失败、超时、panic；竞态追溯到共享变量与访问点（具体问题归 B 类计分，M-02 仅在 B 类未覆盖时计分）。

### M-03：依赖安全与版本

**输入**：`raw/07_govulncheck.txt`、`10_pnpm_audit.txt`、`go.mod`、`web/package.json`

**方法**：`go list -m -u all` 可升级依赖；govulncheck **区分「代码可达」与「仅模块引用」**；Go 工具链版本（`go.mod` `go`/`toolchain` 指令与 CI、Dockerfile 一致）；`replace` 指令；预发布依赖；`pnpm audit` 高危项。

**评估**：可达的 CVSS ≥ 7.0 漏洞必须记录为 🟠 及以上。

### M-04：代码复杂度

**输入**：`raw/08_gocyclo.txt`

**方法**：圈复杂度 >20 重点关注；非测试文件 >500 行清单（如 `orphan_guard.go`）；>100 行函数；嵌套 >4 层；区分合理业务复杂度与技术债。

### M-05：前端构建质量

**输入**：`raw/09_web.txt`、`web/dist/`

**方法**：构建 warning；chunk 体积（>500KB 未压缩关注，注意 Phase 0 构建产生的 `web/dist/` 已在 `.gitignore` 中，只读审计阶段**严禁**执行 `go build -o supd` 覆盖工作区现有二进制）；`tsc --noEmit --strict` 零错误；`pnpm test` 结果；意外的大型库全量引入。（项目未配置 ESLint/`lint` 脚本，记录现状即可，不作为扣分项）

---

## 第 N 类：端到端功能验证（3 分 / 6 项）

> **角色**：QA 工程师，从最终用户视角验证真实运行实例。
> **环境准备（强制隔离，禁止污染仓库 `test_workdir/`）**：
> ```bash
> go build -o /tmp/supd-audit-bin ./cmd/supd
> rm -rf /tmp/supd-audit-wd && cp -a test_workdir /tmp/supd-audit-wd
> # 修改 /tmp/supd-audit-wd/config.yaml 的 settings.http_listen 为空闲端口（如 127.0.0.1:17979）
> SUPD_LOG_DIR=/tmp/supd-audit-logs /tmp/supd-audit-bin --workdir /tmp/supd-audit-wd run --no-pid1
> ```
> 结束后停止实例并确认无残留进程（`pgrep -af supd-audit`）。

### N-01：核心 API 端点

**方法**：基于 `raw/11_routes.txt` 对每个端点发送合法请求；再发送空 body、畸形 JSON、超长字段、特殊字符（`<>'"&\0`）；所有 4xx 有结构化错误体；500 无堆栈；无 panic 断连。

### N-02：服务生命周期

**方法**：API 创建服务 → 启动直到 up/ready（记录耗时）→ 停止观察 stopping→down → 删除并确认日志/进程清理 → 不存在命令进入 `failed` 且有可读原因 → PUT 写入非法配置被拒绝（多入口校验对称）。

### N-03：扩展系统

**方法**：触发扩展立即 `running`；轮询至终态；历史含时间/退出码/截断提示；`dry_run` 无副作用；`timeout=2` 扩展 2s±1s 进入 `timeout`；`meta.yaml` 缺失/损坏时返回恰当状态码而非 200 错误体。

### N-04：热重载

**方法**：修改服务配置 → 500ms 防抖后自动重载（日志/事件为证）→ 新配置生效 → 写入语法错误被拒且旧配置继续运行并有通知 → `POST /api/reload` 与自动重载一致 → 修改「需重启」字段显示待生效。

### N-05：长轮询与通知变更

**方法**：`/api/events/poll?since=0` 与 `/api/notifications/changes` 保持连接；触发状态变化与 `::notify::` 及时返回（<100ms）；第 6 个单客户端连接与第 51 个全局连接返回 503 `SERVICE_BUSY`；断开重连后 `since`/`seq`/`epoch` 正确推进。

### N-06：CLI 端到端冒烟【v4.0 新增】

**方法**：对运行实例（**自定义端口** + 分别在 `none` 与 `always_token` 模式下）逐一执行 §2.13.2 全部子命令：`status`、`start/stop/restart/signal`、`logs`、`ext`、`export`→`import`（往返）、`token`、`reload`、`runtimes list/install/remove`（执行后确认其他 settings 未被清空）、`sys list/import/clone/rm/shell`、`orphans list/kill/clean`、`validate`；记录输出正确性与退出码。

**评估维度**：全部命令在自定义端口与 token 模式下可用；输出字段非空且正确；失败退出码非 0。

---

## 第 O 类：架构整体性评估（1 分 / 5 项）

> **角色**：系统架构师。

### O-01：包依赖关系

**方法**：`go list -f '{{.ImportPath}}: {{.Imports}}' ./internal/...` 构建依赖图；分层方向（cli/api → core/extension/guard → config/errors/system）；新包 `guard` 是否反向依赖 `api`/`cli`；上帝包识别。

### O-02：错误处理模式一致性

**方法**：`%w` 包装、sentinel、自定义类型的使用约定；`internal/errors` 错误码是否被绕过；前端统一错误拦截层。

### O-03：日志记录模式一致性

**方法**：日志调用分布、级别使用、结构化程度、错误日志上下文充分性。（敏感信息归 H-04）

### O-04：命名规范一致性

**方法**：Go 导出命名与包名；React 组件/hook/工具函数命名；API JSON 字段 snake_case 与 URL 风格；`Get` 前缀函数无副作用。

### O-05：硬编码值全局审查

**方法**：`AGENTS.md` §3.2 全部 **18 项**数值逐项定位定义处（常量/配置），确认与规格一致且未散落重复；v1.7 守护常量同样定位；前端超时/URL 硬编码。

---

## 第 P 类：用户体验与可用性通用评估（1 分 / 3 项）

> **角色**：不了解内部实现的 UX 研究员。

### P-01：错误信息友好性

**方法**：26 个错误码消息可理解且有操作建议；CLI 失败输出说明原因与恢复步骤；前端 toast 中文且有针对性；循环依赖/语法错误/扩展超时/认证失败/隔离不支持等场景；同一错误在 API/CLI/UI 描述一致。

### P-02：CLI 可用性

**方法**：每个子命令 `--help` 完整（参数、示例、副作用）；缺参提示；边界参数；退出码约定；`supd validate` 覆盖服务/扩展/全局/虚拟系统/MountSpec 冲突/单文件 `rw` 警告/守护字段且输出指向问题。（契约正确性归 F-07/N-06）

### P-03：系统可观测性

**方法**：关键操作有日志；14 种事件类型覆盖用户关心的变化；Dashboard 反映真实健康度（含守护告警、磁盘水位）；服务持续崩溃/扩展失败/孤儿堆积时用户 5 分钟内能定位原因。

---

## 第 Q 类：可维护性与文档评估（1 分 / 3 项）

> **角色**：技术写作工程师 + 新接手工程师。

### Q-01：代码自文档化

**方法**：导出 API 文档注释覆盖率（`go doc` 抽查各包）；复杂函数（>50 行）目的/参数/副作用说明；复杂算法（状态机/拓扑/并发策略/血缘溯源）可理解性。（过时/误导注释归 I-04）

### Q-02：测试可读性

**方法**：测试命名反映场景；table-driven；断言含 got/want；setup/teardown 清理（`t.TempDir`、`t.Cleanup`）；新增用例的便利性。

### Q-03：Skill / README / 规格一致性

**文件**：`.trae/skills/supd-service-extension-dev/`（`SKILL.md`、`references/*`、`examples/*`、`scripts/validate_dev.py`）、`README.md`、`docs/devlog/deviations.md`

**方法**：对照 `AGENTS.md` §4.4 核查 Skill 与规格 v1.7 及代码契约一致（虚拟系统、操作/通知中心、runtime 收敛 bash/sh、守护字段 `max_dir_size_mb`/`on_disk_exceeded`/`orphan_policy`）；运行 `python3 .trae/skills/supd-service-extension-dev/scripts/validate_dev.py` 遍历全部官方示例（0 error/0 warning）；README 快速启动命令与 Dockerfile/compose 一致；`deviations.md` 中数量类描述（如 DEV-008 端点数）是否过时。

**评估**：Skill 与规格/代码 100% 一致；示例全部通过。

---

## 第 R 类：发散探索、崩溃一致性与构建交付（5 分 / 4 项）

> **角色**：首席红队工程师 + 混沌工程专家，不受既定文件列表约束。

### R-01：跨模块不变量与红队反假设攻击

**范围**：`cli` ↔ `api` ↔ `core` ↔ `nsenter` ↔ `extension` ↔ `store` ↔ `watch` ↔ `guard` ↔ `web/src`

**方法**：
1. 逐条针对 **13 条核心不变量**构造反例并沿真实调用链验证，给出「可破坏（缺陷 ID）/不可破坏（阻断证据）」结论。
2. 重点交界：热重载 × 运行中服务/扩展/操作执行；虚拟系统变更 × 运行中隔离服务/导入导出/扩展继承；认证切换/Token 轮换 × 已建立长轮询；**OrphanGuard × 服务重启窗口**（旧进程组退出与新进程注册之间）；**StorageGuard 停服 × restart policy**；前端多页签并发编辑同一服务/文件；**（v4.1）降级默认值 × 写回路径**（不变量 12：构造一次读失败，确认保存被禁用）；**（v4.1）前端消费字段 × 端点返回范围**（不变量 13：逐个详情页核对依赖字段是否可达）。

**评估**：13 条不变量全部有攻防结论与证据。

### R-02：崩溃一致性、半途故障与环境退化

**方法**：
1. 在配置写入、文件上传、tar.gz/rootfs 导入、SQLite 写入、操作执行、服务启停、`storage_cache.json` 写入、`ignore` 白名单持久化的中途插入 `SIGKILL` 假设，检查重启后半截文件/临时目录/死锁/孤儿进程。
2. `EXDEV`（`/tmp` 与 `<baseDir>` 不同挂载）、`ENOSPC`、`EROFS` 下日志/SQLite/上传/导出/热重载/防爆盘缓存的退化行为。
3. 非特权容器、缺 `CAP_SYS_ADMIN`/`CAP_SYS_PTRACE`、只读 `/proc`、PID namespace、`smaps_rollup` 不可读时的降级与提示。
4. 超大文件树、海量历史、崩溃重启风暴、恶意超长输出。

**评估**：关键写路径原子或可恢复；能力缺失时有可读提示而非 panic/静默。

### R-03：容器镜像、构建脚本、发布流水线与前端嵌入

**范围**：`Dockerfile`、`Dockerfile.debian`、`docker-compose.yml`、`.dockerignore`、`scripts/build-debian-slim-rootfs.sh`、`scripts/build-wolfi-rootfs.sh`、`.github/workflows/{build-push,coverage,release,rootfs-release}.yml`、`Makefile`、`web/embed.go`、`internal/cli/webfs_embed.go`、`webfs_dev.go`

**方法**：
1. 镜像：基础镜像、默认 `USER` 与 `run_as`/Mount Namespace/文档快速启动命令一致性；`cap_add`（`SYS_ADMIN`、`SYS_PTRACE`）；VOLUME 覆盖 `data/supd.db`+WAL 与 `.supd/`；PID 1 约定。
2. 脚本：`set -eu`（注意 `/bin/sh` 无 `pipefail`）、多架构、临时产物清理、下载校验（checksum）。
3. 流水线：Go/Node 版本与 `go.mod`/本地一致；`ldflags` 版本注入；rootfs 独立发布与主发布的产物命名/引用一致；权限最小化（`permissions:`）与第三方 Action 版本固定。
4. `Makefile` 构建顺序确保嵌入最新 `web/dist`；`lint` 目标依赖未安装的 `golangci-lint` 等不可用目标；SPA fallback 与 MIME。

**必检锚点（母题 M5）**——逐条给出「一致 / 不一致 + 证据」：
1. **镜像默认 `USER` ↔ 文档启动命令一致性**：对照 `Dockerfile`/`Dockerfile.debian` 的 `USER`、`docker-compose.yml` 的 `user:`、`README.md` 的 `--user` 参数与规格 §2795 推荐值，并核查规格 §8.5 非 root 受限能力启动警告是否实现。
2. **`make all` 顺序 ↔ 内嵌哈希一致性**：确保 `pnpm build` 早于 `go build`，且 `web/dist/index-*.js` 与二进制内嵌 hash 一致（`make verify-embed`）。
3. **CI Go/Node 版本 ↔ `go.mod` 一致性**：核对各 workflow 的 `go-version`（推荐 `go-version-file: go.mod`）与 `go.mod` 一致。

**评估**：交付链路与源码运行时假设一致；无静默忽略错误或缺失权限/持久卷；3 条必检锚点全部有明确结论。

### R-04：自由探索与「未知的未知」

**范围**：全仓库，以 `raw/12_files.txt` 零盲区矩阵为准

**方法**：
1. 精读矩阵中未被 A～Q 点名的全部源码/脚本/配置文件。
2. 用「高发缺陷嗅探库」A、B、C 三组共 **22 类**模式全库横向扫荡。
3. 以「资深架构师首次接手并部署到生产」视角提出至少 3 个深层质疑并追踪求证（内存缓慢增长、跨平台 build tag 遗漏、时区/夏令时、浏览器刷新/后退/多开、长期运行后 SQLite/缓存文件膨胀等）。
4. 记录新发现（`[R-04-序号]`）与「深挖后确认安全」的反证记录。

**评估**：零盲区覆盖率 100%；有深度的独立发现或高质量反证。

---

## 执行规范（强制要求）

### 证据等级（Evidence Tiers）

所有审计结论（无论「发现问题」还是「核验通过」）必须绑定以下三类可复核证据之一，**禁止无证据断言**：

| 等级 | 名称 | 定义与要求 |
|---|---|---|
| **E1** | 动态实证 | 实际执行的测试、工具扫描、curl/CLI 请求或复现脚本输出（引用 `tmp/audit/raw/*.txt` 或内联真实输出） |
| **E2** | 代码路径精读 | 完整的调用链追踪（`入口文件:行号` → `中间层:行号` → `落点:行号`），明确标注条件分支与状态变化 |
| **E3** | 规格/契约比对 | 精确对照 `docs/需求规格说明_v1.7.md` 具体章节/表格行或 `AGENTS.md` 硬约束表，并附代码对应位置 |

> **硬性门槛**：🔴 严重与 🟠 重要问题必须具备 **E1 动态实证**，或具备 **完整的 E2 调用链 + 明确的触发输入/时序**（经 Phase 2 反证确认无上层防护）。仅凭「看起来可能」的主观推测一律剔除。

---

### 问题评级体系（客观判据）

| 级别 | 客观判据（满足任一） | 典型示例 |
|---|---|---|
| 🔴 **严重** | ① 数据损坏/丢失/跨租户或跨作用域串写；② 安全边界可被绕过（认证绕过、路径穿越、命令注入、Mount Namespace 逃逸、误杀非孤儿进程）；③ 已复现的 Data Race / 死锁 / goroutine 失控暴涨 / 进程崩溃（panic）；④ 核心主链路或 CLI 子命令 100% 不可用；⑤ 违反 `AGENTS.md` §3.1～§3.3 硬约束（私自新增枚举/配置字段/事件类型/数据库表） | 跨锁并发读写共享 map、`supd import` 协议完全不匹配、越界读写 `rootfs/` 或宿主机敏感文件、孤儿清理误杀受管进程 |
| 🟠 **重要** | ① 特定边界/并发时序下功能异常、状态卡死或输出丢失；② 资源泄漏（FD、Timer、Goroutine、临时文件、子进程组未清理）；③ 多入口校验不对称导致非法配置可落盘；④ 前端白屏、关键交互失效、错误状态隐藏或主题对比度严重不达标；⑤ 明显性能退化（如 HTTP handler 同步 sleep、O(N) goroutine 放大、破坏低唤醒设计） | 就绪检查器创建失败漏杀进程组、`PUT` 更新漏调校验、短命脚本管道排空竞态、前端浮窗隐藏失败原因 |
| 🟡 **改进** | ① 错误提示不够精确（缺字段名/行号/操作引导）或过时 UI 文案；② 边界校验不严密但有底层兜底不致崩溃；③ 关键路径单测/边界测试缺失；④ 死代码、`staticcheck` 警告、文档/Skill 描述滞后 | 校验未拦截 `[""]` 空命令首元素、Settings 过时重启提示、未使用 helper、Skill 示例描述滞后 |
| 🔵 **建议** | ① 代码结构简化、重复逻辑提取；② 非热点路径微小内存/性能优化；③ 注释润色、测试可读性提升（不影响正确性与安全性） | 提取 handler 公共参数解析、合并小文件、补充 benchmark |

---

### 根因去重与分流规则

1. **单一主 ID 原则**：同一根因在多个审计视角被发现时（例如 CLI 协议不匹配同时在 F-07、N-06、P-02、R-01 暴露），Phase 2 必须将其归并至**最贴近代码根因的唯一主子项 ID**，其余子项仅标注 `关联：<主ID>`，**严禁在多处重复扣分**。
2. **同类批量问题合并**：同一模式在多处重复出现（如多个响应结构体的空切片未初始化为 `[]`），若属于同一模块/层，合并为 1 条问题并列出全部精确 `文件:行号` 清单；若跨不同模块且影响等级不同，按模块分别记录。
3. **规格疑点分流（不计分）**：凡涉及「规格 v1.7 未定义」「规格前后表述疑似冲突」或「修复需引入新配置字段/改业务规则」的事项，**禁止作为代码缺陷扣分**，统一归入报告的 `## 需人工裁决事项（规格疑点）`，遵循 `AGENTS.md` §4.2 交由人工确认。
4. **已知偏差豁免（不计分）**：`docs/devlog/deviations.md` 中已确认接受的偏差不扣分；若代码演进使偏差描述失准（如路由总数变化），单列于「偏差台账同步建议」。

---

### 问题记录格式（强制模板）

```markdown
#### [子项ID-序号] 问题标题

- **评级**：🔴 严重 / 🟠 重要 / 🟡 改进 / 🔵 建议
- **证据等级**：E1（动态实证） / E2（代码路径） / E3（规格比对）
- **位置**：`文件路径:行号`（多处时逐一列出，精确到行）
- **关联子项**：无 / `X-XX`（跨包发现时填写，仅主 ID 计分）
- **问题描述**：当前代码实际行为 vs 规格 v1.7 / 预期正确行为
- **复现/验证证据**：具体命令、请求报文、测试名或完整调用链（附输出摘要或 `raw/` 引用）
- **反证核查**：已检查哪些上层调用/锁/校验，确认不存在既有防护
- **实际影响**：导致的具体后果（安全风险/数据错误/资源泄漏/用户体验受损）

- **同模式全仓清单**：本问题所属缺陷模式在全仓的全部出现点（附检索命令与命中数，逐条标 `已修 / 待修 / 无需修`）
- **根因收敛方案**：同一语义存在 ≥3 处分散或两处不一致时，指定收敛到的单一事实源（参照 `AGENTS.md` §4.3）
- **回归守护测试**：防止复发的测试文件路径 + 测试名（优先复用现有棘轮守卫）；修复完成后须同步下调/删除守卫豁免清单条目
- **最小化修复建议**：遵循 `AGENTS.md` §4.1/§4.3 的最小改动方案（含必要的减法式单点收敛，且须通过 Phase 2「修法对抗预演五问」验证无锁/超时/重入/零值与夹具陷阱）
```

---

### 审计输出目录与文件约定

所有审计过程与结果统一收纳于 `tmp/audit/`（保持 `tmp/` 根目录整洁）：

```text
tmp/
├── audit_plan.md                      # 本审计方案（v4.2，长期保留）
└── audit/                             # 单次审计过程与产出目录（审计闭环后可整体 rm -rf tmp/audit）
    ├── raw/                           # Phase 0 共享基线与工具链原始输出（00_baseline.txt ~ 12_files.txt）
    ├── results/                       # Phase 1~3 分包结果与评分明细
    │   ├── WP1_core_supervisor.md
    │   ├── WP2_extension_operation.md
    │   ├── WP3_isolation_guard.md
    │   ├── WP4_config_watch.md
    │   ├── WP5_api_security.md
    │   ├── WP6_frontend.md
    │   ├── WP7_cli_e2e.md
    │   ├── WP8_cross_delivery.md
    │   └── score.md                   # Phase 3 逐子项确定性计分表与去重/剔除台账
    └── 审计报告.md                     # Phase 4 最终唯一汇总报告
```

> 若按单类别（A～R）而非按 WP1～WP8 组织执行，结果文件可命名为 `tmp/audit/results/audit_results_<类别>_<简称>.md`，但仍须产出 `score.md` 与 `审计报告.md`。

### 分包/分类结果文件头模板

```markdown
# 审计结果：[WP编号 / 类别] — [名称]

## 执行信息
- **审计日期**：YYYY-MM-DD
- **代码基准**：`<git commit hash>`
- **覆盖子项**：[列出本文件负责的全部子项 ID]
- **精读文件清单**：[列出实际逐行阅读的文件数与路径]
- **引用的 Phase 0 原始输出 / 额外执行命令**：[列出 `raw/*.txt` 及定向验证命令]

## 结果摘要
- **去重后主问题数**：N（🔴 N / 🟠 N / 🟡 N / 🔵 N；其中清单内 N，清单外发散 N）
- **跨包关联项（不在此处计分）**：N
- **需人工裁决项**：N
- **关键结论**：（2～3 句话概括核心质量判断）

## 逐子项核验记录

### [子项ID]：[子项名称]
- **已核实内容与证据**：[必须列出核实过的 `文件:行号`、对照的规格章节及 E1/E2/E3 证据]
- **发现的问题**：[无 / 按强制模板列出 `[子项ID-序号]`]

## 清单外发散发现（Exploratory Findings）【必填】
- **主动探索路径**：[说明针对哪些横切矩阵、跨模块边界、未点名文件或 30 类历史高发嗅探模式做了深挖]
- **发散发现问题**：[无（附安全反证证据） / 按强制模板以 `[类别-EX-序号]` 记录并同等计分]
```

---

### 严格禁止行为（只读隔离红线）

在**纯审计阶段**（用户未明确下达「开始修复」指令前），执行审计的 Agent 必须严格遵守：

1. **严禁修改任何受控仓库文件**：包括但不限于 `internal/`、`cmd/`、`web/`、`scripts/`、`.github/`、`.trae/`、`docs/`（含 `docs/devlog/session-notes.md` 与 `notes/`）、`go.mod`、`package.json`、`Dockerfile*`、`Makefile`、`README.md`。
2. **严禁污染仓库内 `test_workdir/`**：N 类端到端验证必须在 `/tmp/supd-audit-*` 隔离副本与独立端口上运行，测试完毕必须停止进程并清理 `/tmp/supd-audit-*`。
3. **唯一允许写入路径**：仓库内仅限 `tmp/audit/`；仓库外仅限 `/tmp/supd-audit-*` 临时目录。
4. **严禁抽样代替全量、推断代替精读**：点名文件必须完整阅读；未执行的工具/测试必须如实标注原因，严禁伪造命令输出或覆盖率数字。
5. **严禁省略发散章节**：任何结果文件缺少 `## 清单外发散发现` 或未核对零盲区文件矩阵，视为该工作包未完成。

---

## 打分体系（确定性可复现计分）

> 满分 **100 分**，18 个类别共 **107 个子项**。采用**确定性固定扣分比例**，消除区间主观裁量，确保不同执行者对同一问题集算出完全一致的分数。

### 分值分配表

| 类别 | 审计域 | 权重分 | 子项数 | 单子项满分（权重/子项数） |
|---|---|---:|---:|---:|
| A | 后端逻辑正确性 | 20.0 | 15 | 1.3333 |
| B | 并发安全与竞态 | 10.0 | 6 | 1.6667 |
| C | 错误处理完整性 | 6.0 | 5 | 1.2000 |
| D | API 层审计 | 7.0 | 7 | 1.0000 |
| E | 前端 UI/UX 质量 | 7.0 | 10 | 0.7000 |
| F | 前后端 / CLI 一致性 | 8.0 | 7 | 1.1429 |
| G | 性能与资源管理 | 6.0 | 6 | 1.0000 |
| H | 安全性审计 | 10.0 | 7 | 1.4286 |
| I | 死代码与冗余 | 2.0 | 4 | 0.5000 |
| J | 过度设计识别 | 1.0 | 3 | 0.3333 |
| K | 配置与校验完整性 | 5.0 | 6 | 0.8333 |
| L | 测试覆盖质量 | 5.0 | 5 | 1.0000 |
| M | 通用工具链扫描 | 2.0 | 5 | 0.4000 |
| N | 端到端功能验证 | 3.0 | 6 | 0.5000 |
| O | 架构整体性评估 | 1.0 | 5 | 0.2000 |
| P | 用户体验与可用性通用评估 | 1.0 | 3 | 0.3333 |
| Q | 可维护性与文档评估 | 1.0 | 3 | 0.3333 |
| R | 发散探索、崩溃一致性与构建交付 | 5.0 | 4 | 1.2500 |
| **合计** | | **100.0** | **107** | — |

### 确定性单项扣分公式

设某类别权重为 $W$，子项数为 $K$，单子项满分为 $S = W / K$。对每个子项（经 Phase 2 去重后仅计**主 ID** 问题）：

1. **单问题基准扣分率**：
   - 🔴 严重：**100%**（该子项得 `0` 分）
   - 🟠 重要：**65%**（扣 $0.65 \times S$）
   - 🟡 改进：**25%**（扣 $0.25 \times S$）
   - 🔵 建议：**5%**（扣 $0.05 \times S$）
2. **同子项多问题叠加规则**：
   - 取该子项内最严重问题的基准扣分率 $r_{\max}$，其余每个问题按各自基准扣分率的 **30%** 叠加：
     $$\text{子项扣分率} = \min\left(1.0,\; r_{\max} + \sum_{i \neq \max} 0.30 \times r_i\right)$$
   - 子项得分 $= S \times (1 - \text{子项扣分率})$。
3. **清单外发散发现（`[X-EX-序号]`）计分规则**：
   - 若发散发现本质上属于某既有子项的未列举边界，归入该子项按上述公式计分；
   - 若完全超出该类所有既有子项范围，直接从该类别汇总分中按固定比例扣减：每个 🔴 扣 $0.50 \times W$（并触发下方熔断上限）、每个 🟠 扣 $0.15 \times W$、每个 🟡 扣 $0.05 \times W$、每个 🔵 扣 $0.01 \times W$（扣至 `0` 为止）。
4. **严重问题类别熔断上限**：
   - 若某类别存在 ≥ 1 个 🔴 严重问题（含 `X-EX`），该类别最终得分上限封顶为 **$0.30 \times W$**（取「实际计算得分」与「$0.30 \times W$」的较小值）。
   - **全局发布阻断门禁**：只要全项目存在 ≥ 1 个 🔴 严重问题，无论总分多少，最终评级最高不得超过 **🟡 一般（需修复阻塞项后方可发布）**。
5. **精度约定**：计算过程保留 4 位小数，各类别最终得分与总分四舍五入保留 **2 位小数**。

### 总分等级

| 总分范围 | 等级 | 发布门禁含义 |
|---|---|---|
| 90.00 – 100.00（且 🔴 = 0, 🟠 = 0） | ⭐ **优秀** | 生产就绪，可直接发布，仅含少量改进或优化建议 |
| 80.00 – 89.99（且 🔴 = 0） | 🟢 **良好** | 核心稳健，建议评估或修复 🟠 重要问题后发布 |
| 70.00 – 79.99（或总分 ≥ 80 但存在 🔴） | 🟡 **一般** | 存在明显缺陷或阻塞项，发布前必须完成 🔴 与关键 🟠 修复 |
| 60.00 – 69.99 | 🟠 **较差** | 存在较多重要/严重问题，需系统性整改与回归验证 |
| < 60.00 | 🔴 **不及格** | 存在重大质量或安全风险，禁止发布，须全面修复后重审 |

---

## 审计报告规范（`tmp/audit/审计报告.md`）

### 报告编写准则

- **主报告聚焦决策与全局视图，不粘贴冗长原始日志**：`审计报告.md` 必须完整列出**全部 🔴 严重与 🟠 重要问题的完整卡片**，以及**全部 🟡/🔵 问题的精简汇总表**（含编号、精确 `文件:行号`、一句话简述与所在结果文件链接），既保证主报告自包含、可读性高，又避免 2000+ 行巨型单文件爆掉上下文。
- **真实可追溯**：报告头必须记录实际 `git rev-parse HEAD`、Go/Node 版本与审计日期。
- **闭环视角**：必须包含「历史高危问题回归核验」小节，明确确认过往审计暴露的高发根因（跨锁 map、管道排空时序、CLI 协议、多入口校验、作用域键碰撞等）在新代码（尤其 `internal/guard` 与 `Orphans.tsx`）中是否零复发。

### 审计报告标准结构模板

```markdown
# supd 项目全面审计报告

- **审计日期**：YYYY-MM-DD
- **方案版本**：`tmp/audit_plan.md` v4.2（双引擎：18 类 107 项确定性清单 × 横切矩阵与发散探索）
- **规格基准**：`docs/需求规格说明_v1.7.md` + `AGENTS.md`
- **代码基准**：git commit `<hash>`（`<tag/version>`），工作区只读验证通过
- **工具链环境**：Go `<version>` / Node `<version>` / pnpm `<version>`

---

## 一、执行摘要

[3～5 句话概括整体工程水位、最突出的架构亮点、发现的核心风险点以及是否满足发布门禁]

---

## 二、总分：XX.XX / 100 分（[等级]）

| 类别 | 审计域 | 子项数 | 权重 | 得分 | 主问题数（🔴/🟠/🟡/🔵） | 详情链接 |
|---|---|---:|---:|---:|---|---|
| A | 后端逻辑正确性 | 15 | 20.00 | XX.XX | 0/0/0/0 | [结果文件](...) |
| B | 并发安全与竞态 | 6 | 10.00 | XX.XX | 0/0/0/0 | [结果文件](...) |
| C | 错误处理完整性 | 5 | 6.00 | XX.XX | 0/0/0/0 | [结果文件](...) |
| D | API 层审计 | 7 | 7.00 | XX.XX | 0/0/0/0 | [结果文件](...) |
| E | 前端 UI/UX 质量 | 10 | 7.00 | XX.XX | 0/0/0/0 | [结果文件](...) |
| F | 前后端 / CLI 一致性 | 7 | 8.00 | XX.XX | 0/0/0/0 | [结果文件](...) |
| G | 性能与资源管理 | 6 | 6.00 | XX.XX | 0/0/0/0 | [结果文件](...) |
| H | 安全性审计 | 7 | 10.00 | XX.XX | 0/0/0/0 | [结果文件](...) |
| I | 死代码与冗余 | 4 | 2.00 | XX.XX | 0/0/0/0 | [结果文件](...) |
| J | 过度设计识别 | 3 | 1.00 | XX.XX | 0/0/0/0 | [结果文件](...) |
| K | 配置与校验完整性 | 6 | 5.00 | XX.XX | 0/0/0/0 | [结果文件](...) |
| L | 测试覆盖质量 | 5 | 5.00 | XX.XX | 0/0/0/0 | [结果文件](...) |
| M | 通用工具链扫描 | 5 | 2.00 | XX.XX | 0/0/0/0 | [结果文件](...) |
| N | 端到端功能验证 | 6 | 3.00 | XX.XX | 0/0/0/0 | [结果文件](...) |
| O | 架构整体性评估 | 5 | 1.00 | XX.XX | 0/0/0/0 | [结果文件](...) |
| P | 用户体验与可用性通用评估 | 3 | 1.00 | XX.XX | 0/0/0/0 | [结果文件](...) |
| Q | 可维护性与文档评估 | 3 | 1.00 | XX.XX | 0/0/0/0 | [结果文件](...) |
| R | 发散探索、崩溃一致性与构建交付 | 4 | 5.00 | XX.XX | 0/0/0/0 | [结果文件](...) |
| **合计** | | **107** | **100.00** | **XX.XX** | **🔴N / 🟠N / 🟡N / 🔵N（共 N 项）** | [score.md](...) |

---

## 三、全量零盲区覆盖、13 条不变量攻防与历史回归核验

### 3.1 零盲区文件覆盖统计
- 仓库受跟踪非生成文件总数：N 个 → 已审计覆盖：N 个（**100%**，矩阵见 `raw/12_files.txt`）
- 清单外发散发现总数：N 个（🔴 N / 🟠 N / 🟡 N / 🔵 N）

### 3.2 13 条核心系统不变量攻防结论
1. 状态机单调合法性：[通过 / 被打破（问题 ID）+ 关键证据]
2. 挂载与根文件系统隔离不逃逸：[...]
3. 身份降权不可绕过：[...]
4. 持久化与幂等零撕裂：[...]
5. 关机预算与进程清理零残留：[...]
6. 热重载原子无中断：[...]
7. 安全边界不可穿透：[...]
8. 前端全状态韧性：[...]
9. 构建交付与运行时一致性：[...]
10. 架构红线零越界：[...]
11. 守护引擎不误伤：[...]
12. **降级默认值不可写回**（v4.1）：[通过 / 被打破（问题 ID）+ 读失败后保存是否被禁用的实测证据]
13. **UI 依赖字段可达**（v4.1）：[通过 / 被打破 + 前端消费字段与该端点实际返回范围的对照]

### 3.3 历史高发缺陷模式回归核验（重点关注新增模块）
- [逐条简述多入口校验、跨锁共享状态、管道排空时序、CLI 协议与动态配置、作用域键隔离、nil slice 序列化等在新老模块中的回归检查结论]

### 3.4 根因条目（v4.2 更新，不计子项分）
- 按 M0～M7 八类母题聚合本轮根因问题，列全部出现点与收敛方案。
- 格式见「八·补、根因条目」；与 §5/§6 的问题卡片双向索引（母题 ↔ 问题 ID）。

---

## 四、各类审计摘要与关键指标

[按 A～R 类逐类给出得分、Phase 0 工具链实测指标（如 build/vet/race/staticcheck/cover/pnpm build/E2E 结果）及扣分要点]

---

## 五、高优先级问题详情（🔴 严重 & 🟠 重要）

### 5.1 🔴 严重问题（N 个）
[完整粘贴每个 🔴 问题的标准记录卡片]

### 5.2 🟠 重要问题（N 个）
[完整粘贴每个 🟠 问题的标准记录卡片]

---

## 六、改进与建议汇总表（🟡 改进 & 🔵 建议）

### 6.1 🟡 改进问题（N 个）
| 编号 | 位置 | 证据 | 简述 | 修复建议摘要 |
|---|---|---|---|---|

### 6.2 🔵 建议问题（N 个）
| 编号 | 位置 | 证据 | 简述 | 优化方向 |
|---|---|---|---|---|

---

## 七、需人工裁决事项、偏差台账同步与误报剔除记录

### 7.1 需人工裁决事项（规格疑点，不计分）
- [无 / 列出规格未明确或存在冲突的事项及可选方案]

### 7.2 已知偏差台账（`deviations.md`）同步建议
- [无 / 指出已过时的偏差描述]

### 7.3 Phase 2 交叉核验剔除/降级记录（透明度台账）
- [记录在 Phase 2 因发现上层防护、重复根因或无法复现而被剔除/归并的候选项及原因]

---

## 八、分阶段修复路线图

1. **立即修复（阻塞发布：全部 🔴 与核心安全/数据正确性 🟠）**
2. **近期修复（功能体验与资源治理：其余 🟠 与高价值 🟡）**
3. **排期改进（技术债务与测试加固：其余 🟡 与 🔵）**

---

## 八·补、根因条目（v4.2 更新，不计子项分但必须填写）

> **目的**：对治母题 M0——修复者只看得见 `file:line` 就只会打补丁。
> 本节把「同一母题的分散问题」聚合成**根因条目**，每条给出全部出现点与收敛方案，供修复阶段按根因批量处理，而不是逐个打补丁。

**固定收录 8 类母题**（详见 `docs/devlog/anti-patterns.md`）：

| 母题 | 名称 | 本轮问题数 | 收敛方向 | 守护 |
|---|---|---:|---|---|
| M0 | 治理条款阻止收敛 | （元原因，不计数） | AGENTS §4.1/§4.3 + 本方案模板 3 字段 | — |
| M1 | 单一事实源缺失（SSOT） | [N] | 单点收敛（1 helper/表/账本） | 棘轮守卫 |
| M2 | 点状修复未同层扫荡 | [N] | 照正确参照实现对齐 | 棘轮守卫 |
| M3 | 错误降级为可写回默认值 | [N] | 仅 404 返空 + 读取失败禁保存 | `audit-guards.test.ts` M3 |
| M4 | 两端契约只核一边 | [N] | 契约可达性断言 | `audit-guards.test.ts` E-08-A |
| M5 | 规格明文条款无实现锚点 | [N] | 参数级锚点入 R-03/相应子项 | 规格对照清单 |
| M6 | 语言零值/浅拷贝与边界解析负向陷阱 | [N] | 非 nil 拷贝/`filepath.Rel`/`Scanner.Err`/批删共享清理钩子 | 单测 + 守卫 |
| M7 | Context 域错配/嵌套超时倒置/在途态失联 | [N] | Context 域分离/`finalizeMargin` 裁剪/`canceling` 与指针退役表 | 行为单测 + `-race` |

**每条根因条目必须包含**：
1. **全部出现点清单**（`文件:行号` + 当前状态）；
2. **关联问题 ID**（聚合了哪些卡片）；
3. **收敛方案**（落到哪个单一事实源）与**工作量估计**；
4. **回归守护测试**（路径 + 测试名）；
5. **是否需人工裁决**（涉及规格取舍时按 §4.2 停下）。

---

## 九、审计结论
[综合质量评价与发布建议]

### 9.1 交付后更正记录
- 本次交付前是否发生过分数/计数/结论更正？逐条列出：原值 → 更正后值 → 原因 → 复算依据；无则写「无」。
```

---

*审计方案版本：v4.2（对齐规格 `v1.7`；18 类 107 项 100 分 + 5 横切矩阵 + 修法对抗预演）*
