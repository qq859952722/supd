# supd 历史反模式清单（M0~M7）

> **文档性质**：从 v0.3.1～v0.4.4 多轮审计中反复复发的缺陷母题，共 8 类（M0~M7）。
> 每类给出**根因、本轮实例、可执行检出命令、CI 守卫、修复纪律**。
>
> **使用方式**：
> - 修复任何 bug 前，先读对应母题的「检出」命令，跑一遍确认同模式是否还有别处（`AGENTS.md` §4.1 第 3 条强制；若环境未安装 `rg`，可等价使用 `grep -rn`）。
> - 新增功能/重构时，读「禁止」小节，避免引入新实例。
> - 本清单只收**能检出、能守住**的模式；纯风格偏好不收入。
>
> **维护规则**：
> - 新增母题须附**实测过的检出命令**（不能凭想象写 grep）。
> - 某母题不再复发（CI 守卫已覆盖且连续 2 轮审计零新增）时，标注「已由守卫固化」并保留，不删除（删了就没法回头查）。
> - 与 `docs/devlog/deviations.md` 的关系：偏差台账记录「人工确认接受的现状」；本清单记录「不该再犯的错」。二者不重叠。

**最近更新**：2026-12-31（v0.4.4 三轮审计后 / 新增 M6、M7，仅增治理清单未改业务源码）

---

## M0（元原因）治理条款与报告形态阻止单点收敛

**根因**：修复规范要求「最小化修改、不重构无关部分」，而问题报告只给 `file:line`、不含「同模式全仓清单」与「收敛方案」。二者叠加后，修复者被结构性引导去**打补丁**：只改报告点名的那一行，不去看同模式的其它 8 处（那被视为「无关代码」+「趁机重构」）。

**为什么这是元原因**：M1~M5 之所以每轮复现，不是因为问题难修，而是因为**修复制度不允许根治**。

**v0.3.8 实例**：`deviations.md` 里 **7 条「维护期暂缓」中的 3 条**（DEV-029/033/034）明确以 §4.3 作为暂缓理由；审计方案的问题卡片模板**没有**「同模式全仓清单」字段。

**已落地的对策**（2026-12-27）：
1. `AGENTS.md` §4.1 新增第 3 步「同模式排查与对齐（强制）」。
2. `AGENTS.md` §4.3「禁止趁机重构」增设**单点收敛义务**例外（≥3 处分散实现或两处行为不一致时必须收敛；不收敛须登记偏差）。
3. `tmp/audit_plan.md` v4.1 问题卡片模板新增 3 字段：`同模式全仓清单` / `根因收敛方案` / `回归守护测试`；新增「根因条目」独立报告章节。

**检出**（人工，无自动化）：
```bash
# 修一个 bug 前，把它所属语义的所有实现点列出来（示例：确认弹窗）
rg -n 'variant="danger".*mutate\(\)' web/src/
# 示例：写配置文件的所有入口
rg -n --glob '!*_test.go' 'atomicWriteFile|os\.WriteFile' internal/
```

---

## M1 单一事实源缺失（SSOT）

**根因**：同一语义有多份手写副本，没有任何机制强制它们一致。新入口出现时不会自动继承旧入口的守卫。

**v0.3.8 实例（45 项中约 19 项属此类）**：

| 语义 | 实现点 | 问题 ID |
|---|---|---|
| 运行身份能力 | Dockerfile `USER supd` / compose `user:"0:0"` / README `--user 0:0` / `run.go` 无自检 | 🟠R-03-01 + 🟡A-13-01 |
| `autostart` 是否落盘 | `service_yaml_merge.go:103-108` `delete` / `service_handler.go:529-530` 无守卫 | 🟡D-07-01 |
| 运行结果账本 | `Executor.runResults` / `TaskHistory.runs` | 🟡EX-MAIN-01 |
| 危险操作确认 | `ServiceDetail.tsx` 有弹窗 / `ServiceTable.tsx`、`ServiceCard.tsx` 无 | 🟡E-09-01 |
| sentinel 比较方式 | 8 处 `==` vs `errors.Is` | 🟡C-02-S1 |
| 错误链包装 | `discovery.go:204,208` `%v` vs `%w` | 🟡C-02-S2 |
| 写配置原子性 | `atomicWriteFile`(api 包) vs `os.WriteFile`(cli 包) | 🔵R-02-01 |
| YAML 安全解析 | `safeParse` vs `service_yaml_merge.go:98` AST 绕过 | 🔵H-01-NOTE-01 |
| CLI `Args` 校验 | 3 个命令缺 / 其余 34 个有 | 🟡F-07-S1/S2 |

**历史同款**：v0.3.7 R4 已点名「路径发现规则 4 份、身份校验 5 份、日志器生命周期 4 份」。

**检出**：
```bash
# ① 错误归因靠文本匹配（应 errors.Is + 哨兵）
rg -n --glob '!*_test.go' 'Contains\((err|errMsg)\.Error\(\)|Contains\(errMsg' internal/
# 当前命中：store/commands.go:552（SQLite 驱动串，唯一可接受）、api/service_ops.go:87,89、api/guard_handler.go:177
# CI 守卫：internal/api/audit_guards_test.go（棘轮，只降不升）

# ② sentinel 用 == 直接比较。需要三轮过滤：排除 err == nil（正常存在性判断）、
#    排除 io.EOF / bufio.ErrBufferFull（标准库文档明确许可的读取循环写法）。
rg -n --glob '!*_test.go' 'err *== *[A-Za-z_.]+' internal/ \
  | rg -v '== nil|== io\.EOF|== bufio\.ErrBufferFull'
# 当前应为 0 命中（C-02-S1 的 8 处全部属上述两类豁免）。命中即需逐一评估是否应改 errors.Is。

# ③ 错误链用 %v 丢失
rg -n --glob '!*_test.go' 'fmt\.Errorf\([^)]*%v[^)]*err' internal/

# ④ 非原子写（同语义应用 atomicWriteFile）
rg -l --glob '!*_test.go' 'os\.WriteFile' internal
# 当前：cli/init.go（首启创建，可接受）、cli/run_reload.go:461（探针）、cli/sys.go:173,218（🔵R-02-01）

# ⑤ 同一注释语义的重复实现点（以"共用同一份规则"为线索）
for kw in shouldSkipDir isManagedYAMLFile atomicWriteFile; do
  echo "== $kw"; rg -l "$kw" internal/ web/src/ 2>/dev/null
done
```

**修复纪律**：见 `AGENTS.md` §4.3 单点收敛义务。收敛优先「减法」（删冗余实现）而非「加抽象层」。

---

## M2 点状修复未做同层扫荡

**根因**：修 A 处时没有搜同文件/同模块的 B 处；而正确实现往往就在旁边。

**v0.3.8 实例**：
- 🔴 `ExtensionDetail.tsx:1209` 吞错 —— 正确实现就在**同一路由族**的 `ServiceDetail.tsx:335-355`（仅 404 返空 + `throw err` + 禁保存）。
- 🟡 `ServiceTable.tsx:88` / `ServiceCard.tsx:147` force-stop 无确认 —— 正确实现在 `ServiceDetail.tsx:1825-1843`（Dialog）。

**历史同款**（v0.3.7 R4 #2）：修了 `stopServiceLocked` 的 `RUnlock` 却没搜同文件其它 `sm.Transition`（漏 `ForceStopService`）。

**检出**：
```bash
# 修某个模式前，先列同模式全部出现点，逐个判定「应该像谁」
rg -n '<模式>' <同目录/同包/同路由族>
```
**纪律**：若已存在正确参照实现 → **照它抄**，不得就地发明局部修法（`AGENTS.md` §4.1 第 3 条）。

---

## M3 错误降级为「可写回的中性默认值」

**反模式三段式**：`catch/err → 返回空值 → 该空值可被写回持久化`。

**v0.3.8 唯一的 🔴**：
- `ExtensionDetail.tsx:1204-1212` `catch { return { content: '' } }` 吞掉 401/500/网络错误；
- `:1284-1287` 保存无读取失败门禁；
- E1 实测：`env-test-ext/env.yaml` 294 字节（含 `EXT_PASSWORD: secret123`）→ 点保存 → `len=0`，不可恢复（规格 §2.11.5 无自动快照）。
- **对照页 `ServiceDetail.tsx:335-355` 已有正确实现**（仅 404 返空 + 其余 `throw`，且 `:1305-1313` 渲染「读取失败已禁用保存」+ 重试按钮）。

**同族（非 🔴 但同母题）**：
- 🟡 E-01-S1（9 处子查询缺 error 态）：失败一律伪装为空 → 用户看到「暂无数据」而非「加载失败」。
- 🟡 E-08-B：网络错误下卡片永久停在「执行中」（用中性态掩盖故障）。

**为什么逃过多轮审计**：`catch` 写法本身「看起来很规范」（有错误处理）。判级必须以**实测后果**为准（数据丢失 → 🔴）。

**三问判据**（`AGENTS.md` §4.3 已固化）：
1. 这个默认值会被写回持久化吗？
2. 它与「真实的空」如何区分？
3. 失败信息去哪了？

**检出**：
```bash
# 前端：catch 块内直接 return 默认值
rg -n -U --glob '*.tsx' --glob '*.ts' 'catch\s*(\([^)]*\))?\s*\{\s*\n\s*return\s' web/src/
# CI 守卫：web/src/lib/audit-guards.test.ts（棘轮，含逐条豁免理由）

# 后端：错误分支返回零值后是否进入写盘路径
rg -n -A3 'if err != nil \{' internal/api/*.go | rg -n 'return|Marshal|Write'
```

---

## M4 两端契约只核一边

**根因**：前端消费的字段与后端实际返回的字段缺乏可达性校验。两个子型：
- **形状不符**（v0.3.7 R4 #1）：`PUT /api/files` 422 的 `{saved:false,errors:[...]}` 顶层无 `error`/`code` → `api-client` 直接抛 → 行内标红为死代码。**已修**：`file-validation.ts` + `apiPutFile()`。
- **可达性缺失**（v0.3.8 🟠 E-08-A）：前端 `BottomDrawer` 实现了 60s 淡出/失败展示/日志入口，全部依赖终态；但取数端 `App.tsx:264` 传 `include_recent=false`，后端 `task_handler.go:72-80` 丢弃全部终态 → **已有功能被一个参数切断**。单端静态审读永远看不出。**已修**：`App.tsx` 改 `true`（守卫要求删除豁免条目）。

**检出**：
```bash
# 取数端参数 vs 消费端字段（以规格明文参数为锚点）
rg -n 'include_recent' web/src/ internal/
rg -n '<某字段名>' web/src/ | rg 'data\?\.'   # 消费点
rg -n '<某字段名>' internal/api/*.go          # 生产点
# CI 守卫：web/src/lib/audit-guards.test.ts 的 E-08-A 用例（棘轮）
```

**纪律**：判「通过」前必须核对**两端契约可达性**——外加「依赖字段 ⊂ API 返回字段」的断言测试。

---

## M5 规格明文条款无实现锚点

**根因**：审计方案子项颗粒度粗于规格条款（如 `E-08` 只要求「三态与骨架」、`A-13` 只要求「PID1/身份权限」），于是「某个参数取什么值」「某个对话框是否存在」这类明文条款无处落地。

**v0.3.8 三个 🟠 全属此类**（都不是规格模糊，而是明确写了没做）：

| 条款 | 规格位置 | 实现 |
|---|---|---|
| 浮窗 `include_recent=true` | `:2859`（§4.4） | `App.tsx:264` `false` |
| 强制 kill 需确认弹窗 | `:2813`（§4.1） | 两处按钮直调 mutate |
| 非 root 启动需受限能力警告 | `:3055`（§8.5） | `run.go` 无 `Geteuid()!=0` 分支 |

**检出**：
```bash
# 把规格里的"参数值/存在性"条文逐条 grep（示例）
rg -n 'include_recent=true' docs/需求规格说明_v1.7.md   # 找到条文
rg -n 'include_recent' web/src/ internal/                # 对照实现
```
**纪律**：`R-03` 等交付类子项的「方法」已补 3 条必检锚点（v4.1）。新增规格条款时同步补锚点。

---

## M6 语言零值/浅拷贝与边界解析负向陷阱

**根因**：依赖语言隐式零值或字符串前缀近似匹配表达关键业务语义，导致“合法空值/零值”与“未配置/越界/截断”混为一谈，甚至把既有修复静默抵消。

**v0.4.4 典型实例**：
- **空切片拷贝变 `nil`**：`append([]T(nil), emptySlice...)` 在源切片为空时返回 `nil`，静默抵消 `[]T{}` 初始化导致 JSON 序列化为 `null`（多处配置/守卫响应命中）。
- **路径前缀/包含误判**：`strings.HasPrefix(cleanTarget, cleanBase)` 缺分隔符导致 `/base-evil` 命中 `/base`；`strings.Contains`/`pathContainsComponent` 遇同名合法目录或祖先路径误判归属。
- **流式读取未检 `Err()` 或截断未对齐**：`bufio.NewScanner` 默认 64KB 缓冲未检 `scanner.Err()` 导致长行静默截断；下游行协议解析漏跳过截断标记引发误报刷屏。
- **批量清理跳过单条释放钩子**：批量删除内存记录未复用单条淘汰的外部资源清理回调，造成磁盘文件永久残留。

**检出（已在本仓实测验证）**：
```bash
# ① 查找可能把空切片变成 nil 的浅拷贝（逐条核对是否流入 JSON 响应）
grep -rnE --exclude='*_test.go' 'append\(\[\][A-Za-z0-9_.*]+\(nil\)' internal/

# ② 查找字符串前缀式路径包含校验（应统一收口到 filepath.Rel + 精确分段判定）
grep -rnE --exclude='*_test.go' 'strings\.HasPrefix\(.*(Dir|Path|rel|base|Base)' internal/

# ③ 核查所有 bufio.NewScanner 是否显式检查 scanner.Err() 且按场景配置了 Buffer
grep -rn --exclude='*_test.go' 'bufio\.NewScanner' internal/
```

**修复纪律**：
- 禁止用 `append([]T(nil), ...)` 拷贝对外 JSON 切片，统一经非 nil 拷贝 helper；
- 当 `0` / `""` 同时承担合法配置值与未设置语义时，用 `*T` 或显式 presence 标记区分；
- 路径包含与归属判定一律经 `filepath.Rel(baseDir, path)` + 精确路径段层级；
- `bufio.Scanner` 必查 `scanner.Err()` 并按协议/系统文件上限设 `Buffer`；批删与单删共用资源清理钩子。

---

## M7 Context 域错配、嵌套超时倒置与在途态提前摘除

**根因**：异步任务、关机排空与并发替换链路涉及多个不同起点的超时与取消信号，若混用 Context 域、未预留强杀/回滚收尾余量，或在旧实例尚未真正退出前即移除追踪条目，就会在边界时序下产生双进程重叠、跳过强杀、任务失联或饿死后续关机步骤。

**v0.4.4 典型实例**：
- **入口取消信号直传在途任务**：把收到停机信号立即取消的根 `ctx` 注入需在关机排空期等待的异步任务，令排空等待形同虚设；或前置非核心停机步骤持总预算阻塞，饿死核心停服步骤。
- **双计时器错位与外层超时截断内层强杀**：外层等待超时小于或早于内层「优雅等待 → 强杀」链条，导致内层在优雅期被外层 `ctx.Done()` 打断，跳过强杀与审计逻辑；或等待旧任务使用 `context.Background()` 忽略上层取消。
- **子 `WithCancel` 漏 `defer cancel()`**：派生自长寿命父 `ctx` 的子取消函数在正常路径未释放，每次执行泄漏子节点。
- **在途态提前移出或按名覆写**：发出取消信号瞬间即删除运行记录，或热重建按业务名覆盖仍在运行的退役实例，导致三连重入跳过等待及全局等待/孤儿守护失联。

**检出（已在本仓实测验证）**：
```bash
# ① 排查在并发/等待/资源采集中脱离父生命周期的 context.Background() 超时
grep -rn --exclude='*_test.go' 'context\.WithTimeout(context\.Background()' internal/

# ② 逐条核对派生自长寿命父 ctx 的 WithCancel 是否在所有返回路径保证 cancel()
grep -rn --exclude='*_test.go' 'context\.WithCancel(' internal/
```

**修复纪律**：遵循 `AGENTS.md` §4.5 #10～#11——显式分离入口中断域与在途排空域；嵌套超时按 `parentDeadline - finalizeMargin` 裁剪优雅期；在途任务在真实终态回收前保留 `canceling` / 指针主键退役表；每处 `WithCancel` 必须成对 `defer cancel()`。

---

## 守卫固化状态一览（2026-12-31 更新）

| 母题 | 守卫 | 类型 | 当前豁免存量 |
|---|---|---|---|
| M1 错误文本匹配 | `internal/api/audit_guards_test.go` `TestAuditGuard_ErrorTextMatchingRatchet` | AST 棘轮 | **0 处**（已清零） |
| M1/C-02 裸 http.Error | `internal/api/audit_guards_test.go` `TestAuditGuard_NoBareHTTPError` | AST 棘轮 | **0 处** |
| M3 catch 吞错 | `web/src/lib/audit-guards.test.ts` M3 用例 | 源码扫描棘轮 | 6 文件 7 处（均为只读/内存/localStorage 不可写盘项） |
| M2 force-stop 无确认 | `web/src/lib/audit-guards.test.ts` M2 用例 | 源码扫描棘轮 | **0 处**（已清零） |
| M4 字段可达性 | `web/src/lib/audit-guards.test.ts` E-08-A 用例 | 源码扫描棘轮 | **0 处**（已清零） |
| 主题对比度 | `web/src/styles/contrast.test.ts` | 数值校验 | **0 处** |
| M6 负向零值/浅拷贝/路径边界 | 待随 v0.4.4 整改批次补齐不变量单测与守卫 | 单测 / 守卫 | 待建设 |
| M7 Context 域/嵌套超时/在途守恒 | 待随 v0.4.4 整改批次补齐顽固进程与竞态单测 | 行为单测 + `-race` | 待建设 |

> **棘轮机制说明**：守卫内置豁免清单（allowlist），每条写明原因与审计 ID。
> - 新增违规 → 失败（禁止新增）
> - 违规减少 → 也失败（强制下调/删除清单，防止修好了还留后门）
> - 禁止整体跳过或删除守卫（`AGENTS.md` §4.3 已固化）
