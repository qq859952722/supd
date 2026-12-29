# supd 扩展配置与规范指南 (meta.yaml & run.sh)

本参考文档包含 `meta.yaml` 的完整字段定义、4 种触发器类型配置、14 个 `SUPD_*` 环境变量、stdout 通讯协议规范及检查清单。

---

## 1. 扩展目录结构与位置

- **全局扩展**：`<baseDir>/extensions/<ext-name>/`（跨服务通用）
- **服务级扩展**：`<baseDir>/services/<svc>/extensions/<ext-name>/`（绑定特定服务）

```
<ext-name>/
├── meta.yaml          # 必需：扩展配置与触发器元数据（亦兼容 meta.yml，由 ResolveExtensionMetaPath 统一解析）
├── README.md          # 必需：中文开发维护手册
├── <entry>            # 必需：meta.yaml entry 指向的相对路径，如 run.sh/run.js
├── env.yaml           # 可选：扩展专属环境变量（需包含 env: 包装层）；属受管 YAML，写入/上传/移动均严格校验
├── data/              # 可选：需随扩展分发的资源；扩展打包不会默认排除
└── <辅助资源/代码>     # 可选：随扩展一同执行或打包
```

### 1.1 README.md 规范

每个全局或服务级扩展目录**必须**包含中文 `README.md`，用于让后续开发者不阅读全部脚本即可理解扩展用途、执行边界和维护入口。新建扩展时创建；修改 action、触发器、运行逻辑、外部接口、协议、下载来源、环境变量或部署要求时同步更新。

至少包含以下一级标题：

1. `# 扩展概述`：名称、当前版本、全局/服务级范围、一句话用途和适用场景。
2. `# 触发方式与 Actions`：列出 trigger、action、并发策略、超时、运行身份和副作用。
3. `# 运行逻辑`：按步骤说明 `SUPD_ACTION` 分支、输入、处理、输出、临时文件及失败/回滚路径；复杂流程可用 Mermaid。
4. `# 配置与环境变量`：说明自定义变量及使用到的 `SUPD_*` 变量，不写敏感值。
5. `# 开发与外部资源`：记录上游仓库/API、官方下载 URL 或生成规则、版本和架构映射、校验方式；涉及协议或格式转换时记录协议版本、关键字段、单位/编码、转换规则及简短示例。没有外部依赖时明确写“无”。
6. `# 部署与特别注意事项`：记录 runtime、依赖工具、架构/libc、权限、CWD/路径基准、网络和已验证的部署坑点。
7. `# 验证与故障排查`：给出校验、手动触发、结果查询、日志定位及典型错误识别方法。
8. `# 变更记录`：按 `YYYY-MM-DD | 版本（可选） | 修改内容 | 影响/验证` 倒序记录有意义的修改。

README 应维护当前有效结论，不堆积已完成待办或冗长尝试过程；失效内容直接修正或删除。下载链接优先使用官方稳定入口/生成规则，不记录临时签名 URL。不得包含真实密码、token、私钥、Cookie、内网敏感地址或运行期敏感数据。

---

## 2. meta.yaml 完整字段参考

**原始 YAML 必填字段**：`name`、`version`、`entry`。`timeout_seconds` 省略或为 `0` 时加载器填充 `600`；`runtime` 可选，省略时直接执行 `entry`。

> **`version` 格式校验**：必须匹配正则 `^[0-9]+\.[0-9]+\.[0-9]+$`（三段数字，与服务相同）。
>
> **`entry` 路径安全校验**：禁止包含 `..`、shell 元字符（`;` `|` `&` `$` `` ` `` `(` `)` `{` `}` `\n` `\r`）以及冗余路径分隔符；`filepath.Clean(entry) == entry` 必须成立。

| 字段 | 类型 | 默认值 | 说明与约束 |
|---|---|---|---|
| `name` | string | 必填 | 扩展名称，必须匹配 `^[a-z][a-z0-9-]*$` 且与目录名一致 |
| `version` | string | 必填 | 扩展版本号，必须匹配 `^[0-9]+\.[0-9]+\.[0-9]+$`（如 `"1.0.0"`） |
| `description` | string | `""` | 扩展功能描述 |
| `enabled` | bool | `true` | 是否启用该扩展 |
| `runtime` | string | `""` | 可选运行时别名（内置仅 `bash`, `sh`；`python3`、`node` 需在运行时配置中提供，其余自定义别名同理）；非空时由解释器执行 entry |
| `entry` | string | 必填 | 入口文件相对扩展自身目录（`meta.yaml` 所在目录）的路径（如 `run.sh` / `run.js`）；也支持绝对路径；`runtime` 为空时须具备执行权限，非空时只要求文件可读 |
| `timeout_seconds` | int | `600` | 单次运行超时时限；省略/`0` 时加载器填充 600，生效值须 > 0 且不超过 `settings.extension_hard_limit_seconds`（默认 1800） |
| `run_as` | string | `""` | 运行身份（User 模式）：`root` / `<用户名>` / 空（服务级扩展继承服务身份，全局扩展继承 supd 用户）。与 `run_as_uid` 互斥 |
| `run_as_uid` | int | `0` | 直接指定 uid（UID 模式，与 `run_as` 互斥，不查 /etc/passwd，适用于 NAS 固定 uid 服务）；`0`=未设置 |
| `run_as_gid` | int | `0` | 直接指定 gid（UID 模式下可选，`0`=等于 `run_as_uid`） |
| `run_as_groups` | list[int] | `[]` | 补充组 gid 列表（UID 模式下可选） |
| `inherit_service_env` | bool | `true` | 服务级扩展默认继承所属服务的虚拟系统与挂载视图（并重写 `SUPD_SERVICE_DIR` 为 `/opt/<svc>`）；如需调用外层 `runtime` 请显式设为 `false` |
| `system` | string | `""` | 显式绑定虚拟系统名（覆盖继承设置，与外层 `runtime` 互斥） |
| `mounts` | list[string] | `[]` | 额外虚拟路径映射（短语法 `src:dst[:ro|rw]`） |
| `concurrency` | string | `"replace"` | 并发控制策略：`replace` / `serialize` / `parallel` / `debounce:Ns`（N 为 1-3600 的整数秒） |
| `ui.show_logs` | bool | `true` | 前端 UI 是否实时展示日志 |
| `ui.button_style` | string | `"default"` | 前端按钮样式：`primary` / `default` / `danger` |
| `ui.icon` | string | `""` | 前端图标名称 |
| `actions` | list[struct] | `[]` | 扩展导出的 Action 动作列表，含 `id`（必填、唯一）、`label`（必填）、`button_style`（可选，默认继承 `ui.button_style`）。**有 actions 时 `triggers.on_demand` 默认 true** |
| `triggers` | struct | nil | 触发器配置 |

> **启动期运行时保障（自 v0.1.2）**：系统在服务与扩展启动前已完成 `config.yaml` 声明运行时及扫描运行时的预加载，因此在 `pre_start` 阶段（`supd_lifecycle` 与 `service_lifecycle`）即可直接使用 `runtime: tjs` 等配置运行时。

> **作用域与命名空间隔离**：全局扩展与服务级扩展允许同名，服务级扩展在 API/CLI 中必须显式指定 `?service=<svc>`（或 `--service <svc>`），全局写/运行端点拒绝越权操作服务级扩展。扩展启用或继承虚拟系统时自动注入只读 `SUPD_VIRTUAL_SYSTEM=<sys>`；失败重试记录附带只读 `retry_attempt` 字段标识重试序号。

> **actions 字段约束**：
> - `actions[].id` 必填，且在整个 actions 列表中唯一（重复 id 校验报错）。
> - `actions[].label` 必填（不能为空字符串）。
> - `actions[].button_style` 可选，默认继承 `ui.button_style` 的值；空字符串允许（默认值填充前）。
> - `actions[].icon` 字段**在代码中不存在**（YAML 写入会被静默忽略）。如需为单个 action 配置不同图标，请在 `ui.icon` 中设置扩展级图标。

> **`actions[].operations` 字段**：可选字符串数组，操作 ID 匹配 `^[a-z][a-z0-9-]*$`；同一扩展内（action 集合展平后）重复 ID 为配置错误（`extension_validate.go` 校验）；**全局扩展** action 的 operations 注册操作按钮（进入操作中心"操作"页）；**服务扩展** action 的 operations 绑定响应指定操作（不生成按钮，仅在操作的服务阶段按所属服务执行一次）。不同全局扩展注册同 ID 时合并取"稳定排序第一项"并 warning（`operation_registry.go`）。运行详情见 `references/05_env_spec.md` §4 与示例 `examples/11-operation-global-ext/`、`examples/12-operation-responder-ext/`。

> **身份配置说明**（§2.2.13）：
> - **User 模式**（`run_as`）：通过用户名查找，值为 `root` / `<用户名>` / `service` / 空；启用或继承虚拟系统时延迟至 `pivot_root` 切根后查询虚拟系统内 `/etc/passwd` 与 `/etc/group`（§2.16.3），不查询宿主机用户库。
> - **UID 模式**（`run_as_uid`/`run_as_gid`/`run_as_groups`）：直接指定数字，不查 `/etc/passwd`。`run_as_gid=0` 表示等于 `run_as_uid`。
> - **互斥**：`run_as` 与 `run_as_uid` 不能同时指定，配置校验报错。
> - **继承规则**：`run_as`/`run_as_uid` 为空时，服务级扩展继承所属服务的身份，全局扩展继承 supd 启动用户。
> - **非 root 语义（宽松警告）**：supd 非 root 启动时，`run_as`/`run_as_uid` 指定其他用户仅**记录警告并降级为当前用户**运行（区别于服务的严格拒绝）。

---

## 3. 4 种触发器类型配置示例

```yaml
# 1. on_demand — 手动触发（UI 按钮或 API 调用）
#    - enabled: false 的扩展不可通过 API/CLI/WebUI 执行（返回 400）
#    - POST /api/extensions/<name>/run 支持可选 timeout_seconds（正整数，<= 全局硬上限，仅本次生效）
#    - dry_run=true 会真实执行一次（保留 4 层 env 合并与 TempEnv），但不落盘运行日志且不记入运行历史
#    - CLI: supd ext list/show 默认表格输出，传 -o json 输出 JSON；supd orphans clean --all 非交互需加 --yes
triggers:
  on_demand: true

# 2. on_schedule — cron 定时任务 (标准 5 段：分[0-59] 时[0-23] 日[1-31] 月[1-12/JAN-DEC] 周[0-6/SUN-SAT])
#    cron 表达式由 robfig/cron/v3 ParseStandard 校验（支持 ?，周字段 0-6 拒绝 7），调度固定使用 Asia/Shanghai (UTC+8) 时区
triggers:
  on_schedule:
    - cron: "0 */5 * * *"
      action: ping
      # 可选：失败重试配置（规格 §2.2.3 / REQ-D-004）
      retry_on_failure:
        max_retries: 3          # 失败后最大重试次数（每次重试生成新 run_id）
        interval_minutes: 5     # 重试间隔（分钟）

# 3. service_lifecycle — 服务生命周期事件
# 事件类型限定为: pre_start | post_ready | on_failure | pre_stop
triggers:
  service_lifecycle:
    - event: post_ready
      action: on-ready
    - event: on_failure
      action: on-fail
    - event: pre_stop
      action: on-stop

# 4. supd_lifecycle — supd 系统生命周期事件
# 事件类型限定为: pre_start | post_ready | pre_shutdown
triggers:
  supd_lifecycle:
    - event: pre_start
      action: on-startup
    - event: post_ready
      action: on-ready
    - event: pre_shutdown
      action: on-shutdown
```

> **触发器 action 引用校验**：`on_schedule[].action`、`service_lifecycle[].action`、`supd_lifecycle[].action` 必须引用 `actions[]` 中已定义的 `id`；未定义则校验报错。
>
> **on_demand 默认值**：当 `actions` 非空且未显式设置 `triggers.on_demand` 时，`on_demand` 默认为 `true`。
>
> **提示**：服务级扩展自动由目录位置关联到所属服务，`meta.yaml` 中无需也不解析 `service` 字段（YAML 解析器静默忽略）。
>
> **supd_lifecycle 触发时序区别**：
> - `pre_start`：在启动流程 Step 9 触发，**严格早于**任何 `autostart: true` 服务的拉起（Step 10）。系统初始化类扩展（如根据 `ALLID` 自动创建用户/组、全局目录与初始权限治理等）**必须监听 `pre_start`**，若误设为 `post_ready` 则自启服务拉起时依赖的用户或初始状态尚未就绪，会导致服务因用户不存在而启动失败（`RUNTIME_USER_NOT_FOUND`）。
> - `post_ready`：在所有 `autostart: true` 服务进入终态（ready 或 failed）后触发。适合就绪通知、系统健康广播等后续处理。
> - `pre_shutdown`：在关机流程最开始触发，用于执行关闭前数据同步或外部资源清理。

---

## 3.5 并发策略行为详解 (concurrency)

`concurrency` 字段控制同一 action 多次触发时的执行行为（§2.2.7）：

| 策略 | 行为 | 适用场景 |
|---|---|---|
| `replace` | 取消前任务（SIGTERM → 5s → SIGKILL），启动新任务 | 默认值；适合"只关心最新结果"的场景 |
| `serialize` | 排队执行，前任务终态后执行下一任务；FIFO 队列上限 16 | 串行化操作，避免并发冲突（如配置写入） |
| `parallel` | 并行执行，不限数量 | 无副作用的并行任务 |
| `debounce:Ns` | trailing debounce，N 秒内无新触发后执行最后一次 | 合并高频触发（N 为 1-3600 整数，单位秒） |

### serialize 队列满行为（§2.2.7）

- 队列固定最多 **16 个待执行任务**（`maxSerializeQueue`）。
- 超过上限的新触发立即以 `failed` 结束，`result_msg="serialize queue full"`。
- 该 `failed` 记录会写入任务历史（runs），包含完整的 `extension_name`/`action_id`/`started_at` 等元数据，可通过 `GET /api/extensions/runs` 查询；对于 `on_schedule` 触发且配置了 `retry_on_failure` 的扩展，同样会进入失败重试判断。
- 扩展开发者无需特殊处理；队列满是 supd 的自动限流，防止高频触发下 pending 无限堆积。

> **on_demand 异步执行模式**：`POST /api/extensions/{name}/run` 立即返回 `state=running` 和 `run_id`，扩展在后台 goroutine 中执行。最终结果（success/failed）通过 `GET /api/extensions/runs/{runID}` 或 `GET /api/extensions/runs` 查询。

---

## 4. 14 个 `SUPD_*` 环境变量

扩展进程启动时，系统按场景自动注入以下 14 个环境变量（并非所有变量在所有场景都注入，见下表"适用场景"）：

| 环境变量名 | 类型 | 适用场景 | 说明与含义 |
|---|---|---|---|
| `SUPD_EVENT` | string | 所有扩展 | 触发事件类型（`on_demand` / `on_schedule` / `service_lifecycle` / `supd_lifecycle`） |
| `SUPD_TRIGGER_SOURCE` | string | 所有扩展 | 触发源标识（`webui` / `cli` / `schedule` / `service_lifecycle` / `supd_lifecycle`；HTTP 请求头 `X-Supd-Trigger-Source` 仅接受 `webui` / `cli`，其余值回落为空，`schedule`/`lifecycle` 仅内部注入） |
| `SUPD_TRIGGER_TIME` | string | 所有扩展 | 触发时间戳，RFC3339 格式，**固定 CST +08:00 时区**（如 `2026-07-30T15:30:00+08:00`） |
| `SUPD_TRIGGER_USER` | string | 所有扩展 | 触发用户（API 认证用户或 `system`） |
| `SUPD_RUN_ID` | string | 所有扩展 | 本次扩展运行的唯一任务 ID（任务历史主键） |
| `SUPD_EXTENSION_NAME` | string | 所有扩展 | 当前扩展名称 |
| `SUPD_ACTION` | string | 所有扩展 | 当前执行的 Action ID；扩展通过此变量区分动作分支（不再用命令行参数） |
| `SUPD_PHASE` | string | 仅 lifecycle 触发 | 执行阶段：`pre_start` / `post_ready` / `on_failure` / `pre_stop` / `pre_shutdown` |
| `SUPD_SERVICE` | string | 仅 service_lifecycle | 触发生命周期事件的服务名；全局扩展在 service_lifecycle 触发时也注入 |
| `SUPD_SERVICE_PID` | string | 仅 service_lifecycle | 关联服务的当前进程 PID；`pre_start` 阶段为空字符串（进程尚未启动），`on_failure` 时为退出前 PID |
| `SUPD_SERVICE_DIR` | string | 仅服务级扩展 | 关联服务的工作目录绝对路径；自 v0.1.3 起引擎保证在所有生命周期阶段（`pre_start` / `post_ready` / `on_failure` / `pre_stop`）均自动提取注入 |
| `SUPD_SERVICE_EXIT_CODE` | int | 仅 on_failure | 关联服务退出码（数字） |
| `SUPD_SERVICE_SIGNAL` | int | 仅 on_failure | 关联服务退出信号（数字，0 表示正常退出而非信号致死） |
| `SUPD_SERVICE_RESTART_COUNT` | int | 仅 on_failure | 关联服务的当前已重启次数（数字） |

> **script_tmp 临时目录**：supd 为每个扩展创建 `<baseDir>/script_tmp/<service>+<ext>`（服务级）或 `<baseDir>/script_tmp/global+<ext>`（全局）子目录供扩展写入临时文件（不自动清理）。该目录**不通过环境变量暴露**，扩展按绝对路径 `<baseDir>/script_tmp/<dir>` 直接写入；应优先使用此目录而非 `/tmp`，不得把运行期临时文件写回扩展代码目录。
>
> **注入顺序**：`os.Environ()` → 4 层 env.yaml 合并 → `SUPD_*` 上下文变量（后者可覆盖同名系统变量）。

---

## 5. stdout 通讯协议与终态判定

扩展脚本输出到标准输出 (stdout) 时，supd 实时捕获并解析协议行：

```bash
#!/bin/bash
# 1. 进度上报 (0 - 100)
echo '::progress:: 50 "正在处理中..."'

# 2. 结果上报 (success / warning / error)
echo '::result:: success "数据同步完成"'

# 3. 通知上报（信息/success/warning/error，写入通知中心持久化 Topic）
echo '::notify:: info "开始执行"'
echo '::notify:: warning "发现 2 个可用更新"'
echo '::notify:: success "完成"'

# 4. 普通标准输出日志
echo '正常打印执行日志'
```

### 协议格式规范

- **`::progress:: <0-100> "<message>"`**：百分比必须为 0-100 整数，消息必须用双引号包裹；终态结果 `RunResult.Progress` 会回填最后一次解析到的进度值（扩展终态事件 `extension_completed` / `extension_failed` / `extension_canceled` / `extension_timeout` 载荷均附带 `terminal_state`，其中 `killed` 归入 `extension_canceled` 并以 `terminal_state: "killed"` 区分）。
- **`::result:: <success|warning|error> "<message>"`**：状态严格三选一，消息必须用双引号包裹。
- **`::notify:: <info|success|warning|error> "<content>"`**：通知中心唯一协议（设计稿 §六.1），仅从 stdout 解析；来源（服务/扩展/action/run_id）由 supd 侧填充，脚本不可伪造，写入操作关联 Topic 或默认服务 Topic。content 所见即所得（首尾双引号内原样保留，不做转义还原）；单行总长超过 **8KB**（8192 字节）不生成通知，整体按截断普通日志处理。
- **`::result::` 多次输出**：以最后一次为准（一个 run 内允许多次输出 result，最终态用最后一条）。
- **消息内双引号转义（仅 `::progress::`/`::result::`）**：消息内容中的双引号需转义为 `\"`（如 `::result:: success "say \"hello\""`）。`::notify::` 的 content **所见即所得、不做转义还原**，请勿写入 `\"`（会按字面保留）。
- **行长限制**：单行超过 **8KB**（8192 字节）会被截断并按普通日志处理，不再尝试解析协议。
- **未识别的 `::xxx::` 前缀**：按普通日志处理。
- **stderr**：全部按普通日志处理，不解析协议（`::notify::` 写 stderr 也不会生成通知）。

> 操作/通知中心相关：`::notify::` 与 5 个 `SUPD_OPERATION_*` 变量详见 `references/05_env_spec.md` §4；示例见 `examples/11-operation-global-ext/`、`examples/12-operation-responder-ext/`。

### 任务终态判定优先级

`timeout` / `killed` / `canceled` > `::result::` 协议判定 > `exit code` 退出码（0 成功，非 0 失败）。

> `::result:: warning` 视为成功完成（带告警），不计入失败统计，不触发 `retry_on_failure`。

---

## 6. meta.yaml 检查清单

- [ ] 扩展目录包含中文 `README.md`，覆盖 §1.1 的 8 个一级标题；action/触发器/协议/外部资源/部署变更已同步并追加变更记录，且不含敏感数据
- [ ] `name` 匹配 `^[a-z][a-z0-9-]*$` 且与所在目录名完全一致
- [ ] `version` 匹配 `^[0-9]+\.[0-9]+\.[0-9]+$`（三段数字，如 `1.0.0`）
- [ ] `entry` 为相对扩展自身目录的路径或绝对路径且文件存在（无独立 `..` 路径段、无 shell 元字符、无冗余分隔符）；`runtime` 为空时已具备执行权限
- [ ] `timeout_seconds` > 0 且不超过 config.yaml 生效的硬上限（默认 1800）
- [ ] 需要解释器时配置合适的 `runtime` 别名（内置 `bash`/`sh`，或显式配置的别名如 `tjs`/自定义；`python3`、`node` 需在运行时配置中提供）；直接执行入口时可省略
- [ ] 触发器 `service_lifecycle.event` 仅使用 `pre_start`/`post_ready`/`on_failure`/`pre_stop`
- [ ] 触发器 `supd_lifecycle.event` 仅使用 `pre_start`/`post_ready`/`pre_shutdown`
- [ ] `actions[].id` 唯一（重复 id 校验报错）；`actions[].label` 必填（非空字符串）
- [ ] `actions[].button_style` ∈ `{primary, default, danger}`（如未填则继承 `ui.button_style`）
- [ ] `ui.button_style` ∈ `{primary, default, danger}`
- [ ] `on_schedule` 的 `cron` 表达式格式正确（标准 5 段：分 时 日 月 周；配置阶段校验）
- [ ] `on_schedule[].action`、`service_lifecycle[].action`、`supd_lifecycle[].action` 均引用 `actions[]` 中已定义的 `id`
- [ ] `concurrency` 策略符合规范（`debounce:Ns` 中 N 为 1-3600 的整数秒，不支持毫秒 `ms`）
- [ ] 若包含 `env.yaml`，必须使用 `env:` 包装层格式
- [ ] `run_as`（User 模式）与 `run_as_uid`（UID 模式）不能同时指定（互斥校验）
- [ ] UID 模式下 `run_as_uid` > 0、`run_as_gid` >= 0（0=等于 uid）、`run_as_groups` 元素均 > 0
- [ ] 服务私有扩展默认 `inherit_service_env: true`，所属服务启用 `system` 时自动继承虚拟系统与挂载视图且 `SUPD_SERVICE_DIR` 自动指向 `/opt/<svc>`；若需使用外层 `runtime`（如 `tjs`）或独立指定 `system`/`mounts`，必须显式设置 `inherit_service_env: false`
