# supd 服务配置与规范指南 (service.yaml)

本参考文档包含 `service.yaml` 的完整字段定义、就绪检测类型、7 状态机转移规则及检查清单。

---

## 1. 服务目录结构

服务根目录中，**控制面文件**（`service.yaml`、`env.yaml`、`extensions/`、`package.*.yaml`）与**业务载荷**（`bin/`、`data/`）严格分离。业务载荷只允许放在 `bin/` 和 `data/` 两个目录中，不得在根目录散落二进制、配置或临时文件。

```
<baseDir>/services/<service-name>/
├── service.yaml              # 必需：服务元数据与配置
├── README.md                 # 必需：中文服务说明与运维指引，不得包含敏感信息
├── env.yaml                  # 可选：服务专属环境变量（必须使用 env: 包装层）
├── bin/                      # 必需：版本化、可替换的程序载荷
│   ├── <service-binary>      #   服务主程序（command 应直接指向 ./bin/<binary>）
│   └── share/                #   可选：随版本发布的只读资源（如 WebUI 模板）
├── data/                     # 可选：实例私有、升级必须保留的数据；允许按业务增加子目录
│   ├── config/               #   推荐分类：用户配置（迁移导出时包含，共享导出时排除）
│   ├── state/                #   推荐分类：运行状态（导出时排除）
│   ├── cache/                #   推荐分类：可再生成缓存（导出时排除）
│   ├── certs/                #   推荐分类：服务私有证书
│   └── web/                  #   推荐分类：用户可修改或运行期下载的 WebUI
├── extensions/               # 可选：服务级扩展
│   └── <ext-name>/
│       ├── meta.yaml
│       └── run.sh / run.js
├── package.default.yaml      # 可选：默认导出规则（不存在时使用内置规则：排除 data/）
├── package.migrate.yaml      # 可选：迁移导出规则（含 data/config，排除 data/cache 和 data/state）
└── package.share.yaml        # 可选：共享导出规则（仅 bin/ 和 extensions/）
```

### 1.1 README.md 规范

每个服务根目录**必须**包含中文 `README.md`。它是面向后续开发者和运维人员的入口维护手册，不是配置字段的机械复述；内容应简短、可验证，并与当前实现同步。新建服务时创建，修改服务行为、依赖、二进制、协议、配置、路径或部署方式时同步更新。

至少应以一级标题覆盖以下内容：

1. `# 服务概述`：名称、当前版本、一句话用途、适用场景及上游项目。
2. `# 运行逻辑`：用简短步骤说明入口命令、主要处理链路、输入输出、关键文件和与外部组件的交互；复杂流程可用 Mermaid。
3. `# 目录结构与权限边界`：说明 `bin/`、`data/`、配置和扩展目录的职责、读写方及属主要求。
4. `# 启动方式与就绪检测`：记录实际 command、workdir、运行身份、必要前置条件和 readiness 判定。
5. `# 配置与环境变量`：列出变量名称、用途、默认/示例值和生效方式；敏感变量只写名称与用途。
6. `# 开发与上游资源`：记录上游仓库、官方发布页或二进制下载 URL 规则、版本/架构映射、校验方式、libc 要求；涉及协议、格式或数据转换时说明来源格式、目标格式和关键规则。没有外部资源时明确写“无”。
7. `# 服务级扩展与 Actions`：列出扩展、action、触发方式及副作用；没有时明确说明。
8. `# 数据持久化与升级更新`：说明持久化位置、下载/替换流程、升级保留项、迁移、回滚及版本核验。
9. `# 部署与特别注意事项`：记录实际部署中易踩坑点，例如架构/libc、端口、权限、挂载、路径基准、首次初始化和依赖工具；只保留当前仍有效的结论。
10. `# 常用运维操作`：给出启动、停止、重启、状态检查、日志定位和故障初查方式。
11. `# 安全与备份注意事项`：说明最小权限、敏感数据保护、备份范围与恢复验证。
12. `# 变更记录`：按 `YYYY-MM-DD | 版本（可选） | 修改内容 | 影响/验证` 倒序记录有意义的变更；同日相关修改可合并一条，不记录无实质影响的格式调整。

维护要求：

- README 中的版本、命令、路径、action、下载地址规则和部署结论必须与当前文件一致；失效内容应直接修正或删除，不能长期保留已完成事项清单。
- 下载链接优先记录官方稳定入口或 URL 生成规则，不记录短期签名 URL；必须注明资产命名、CPU 架构映射及校验和来源。
- 协议/转换逻辑只记录后续维护必需的信息：协议版本、关键字段、单位/编码、容错边界和转换前后示例，避免粘贴整段实现。
- 故障过程只沉淀最终根因、识别方法和有效处理方式，不记录冗长尝试过程。
- README **不得**包含真实密码、token、私钥、Cookie、内网敏感地址或任何运行期敏感数据。

### 1.2 bin/ 与 data/ 的边界

| 文件类型 | 目录 | 原因 |
|---|---|---|
| 主二进制、辅助二进制 | `bin/` | 随版本替换 |
| 随二进制发布的只读资源 | `bin/share/` | 与程序版本绑定 |
| 用户编辑配置 | `data/config/` | 升级必须保留 |
| 运行期状态、数据库 | `data/state/` | 实例数据 |
| 可再生成缓存 | `data/cache/` | 升级可丢弃 |
| 用户私有证书 | `data/certs/` | 不导出 |
| 用户安装/在线更新的 WebUI | `data/web/` | 不应被导入升级覆盖 |
| 临时下载包、解压目录 | 系统临时目录（`tjs.tmpDir`） | 成功或失败后均清理 |
| 服务日志 | supd 日志目录 | 不放入服务目录 |

### 1.3 权限隔离

```
service.yaml、README.md、env.yaml、extensions/、package.*.yaml   管理员/supd 所有
bin/                                                    root 或 supd 所有，服务用户只读和执行
data/                                                   服务运行用户所有，可读写
```

- 更新扩展只修改 `bin/`。
- 服务进程只写 `data/`。
- 如需调整属主，只处理 `data/`，**禁止** `chown -R <serviceDir>`（会让服务用户获得修改 `bin/` 和扩展脚本的权限）。
- `bin/` 目录 `0755`，二进制 `0755`。

### 1.4 command 指向

`command` 应直接指向 `./bin/<binary>`，不增加只做转发的 `start.sh`。如需指定配置目录，通过命令行参数指向 `./data/config/`。

```yaml
# ✅ 推荐
command:
  - ./bin/my-daemon
  - --config
  - ./data/config/app.conf

# ❌ 避免：start.sh 包装
command: [./start.sh]
```

### 1.5 可更新性评估

开发服务时应明确标注是否支持二进制手动更新：

- **支持手动二进制更新**：存在稳定版本来源、可识别架构资产、二进制支持非交互安装。此时增加服务级 TJS 更新扩展（参考 `examples/10-binary-updater-ext/`）。
- **不支持**：二进制由系统包管理器维护、下载页需浏览器交互、安装修改系统依赖等。
- **暂不确定**：需要用户提供更新源/版本规则。

### 1.6 打包导出规则

服务支持多份打包规则文件（`package.<profile>.yaml`），详见需求规格说明 §2.12.2。

- **profile 名称**：`<profile>` 必须匹配 `^[a-z][a-z0-9-]*$`；`default` 始终可选用，其他名称只有对应文件存在时才可用。
- **默认导出优先级**：`package.default.yaml` → `service.yaml` 内的 `package:` → 内置规则（`default: include` 且排除 `data/`）。
- **命名 profile**：指定非 `default` 名称时，必须存在 `package.<name>.yaml`，不会回退到 `service.yaml` 或内置规则。
- **规则语义**：`default` 仅允许 `include`/`exclude`；`default: include` 使用 `exclude`，`default: exclude` 使用 `include`。无论 profile 如何配置，`service.yaml` 强制包含，`*.bak`、`*.tmp`、`*.log`、`.cache/` 强制排除。
- **典型用途**：迁移 profile 可包含配置而排除运行状态，共享 profile 可只包含程序和扩展；具体包含项由文件内容决定，文件名本身不附带隐式行为。

### 1.7 二进制 libc 兼容性门禁

安装、导入或更新服务二进制前，必须先确认架构与 libc 要求：

```bash
uname -m
cat /etc/os-release
file ./bin/<binary>
readelf -l ./bin/<binary> 2>/dev/null | grep 'interpreter'
ldd ./bin/<binary> 2>&1
```

判定规则：

- 动态加载器为 `/lib64/ld-linux-*.so.*` 或 `/lib/ld-linux-*.so.*`，或错误包含 `GLIBC_* not found`：二进制依赖 **glibc**。
- 动态加载器为 `/lib/ld-musl-*.so.1`：二进制依赖 **musl**。
- `file` 显示 `statically linked`：通常不依赖容器 libc，但仍需核对架构并实际执行版本命令。

若当前环境是 Alpine/musl，却确认二进制依赖 glibc：

1. **立即停止本次安装、更新和兼容性排障**，不要继续写入服务目录或启动服务。
2. **禁止**安装 `glibc`、`gcompat`、`libc6-compat` 等兼容层，也禁止使用第三方 glibc 安装脚本、手工复制动态加载器或建立伪兼容软链接。
3. 提醒用户将 supd 容器切换为官方 Debian 变体：最新版本使用 `ghcr.io/qq859952722/supd:debian`，固定版本使用 `ghcr.io/qq859952722/supd:vX.Y.Z-debian`。
4. 切换镜像后重新执行 `file`/`ldd` 和版本命令；缺少普通共享库时再通过 Debian 自定义镜像的 `apt-get` 安装对应运行库。

Debian 适配现状：项目已有 `Dockerfile.debian`（Debian Bookworm Slim）、amd64/arm64 构建与 multi-arch manifest、Debian/glibc 编译的 tjs，以及 `debian`/`vX.Y.Z-debian` GHCR 标签。Debian 镜像不是 Alpine 兼容层，而是独立的 glibc 运行环境。

### 1.8 反向场景：musl 二进制运行于 Debian/glibc 底包

musl 链接的二进制**并非不能用于 Debian 底包**：Debian 默认不带 musl 解释器，因此刚切换底包时无法直接启动，但补齐 musl 解释器与同源 musl 共享库后即可正常运行（smartdns 实战已验证）。不要因为底包是 Debian 而拒绝安装 musl 服务；以下内容是**启用路径**而非禁令。

切换底包（容器重建）后，musl 链接的既有服务默认不可直接启动。两类典型症状（二进制文件本身存在且完整）：

| 症状 | 根因 | 判定 |
|---|---|---|
| `fork/exec /etc/supd/services/.../bin/<bin>: no such file or directory` | ELF 解释器 `/lib/ld-musl-*.so.1` 缺失，`execve` 返回 ENOENT（经典假象：文件明明存在） | `file ./bin/<bin>` 显示 `interpreter /lib/ld-musl-...`，但底包内无该文件 |
| `fork/exec .../bin/<bin>: permission denied` (EACCES) | 二进制虽有 `+x`，但其指定的动态链接解释器（PT_INTERP，如私有 musl `ld-musl-*.so.1` 或 `libc.so`）缺少可执行权限（仅 `0644`） | Linux 内核要求主程序与其动态解释器均必须具备 `+x`；对解释器执行 `chmod 755` 即可修复 |
| `Error relocating .../bin/<bin>: SSL_CTX_ctrl: symbol not found`（大量 `*_not_found`） | 解释器已通，但 musl loader 误加载了 glibc 版同名共享库（如系统 `libssl.so.3`），符号布局不匹配 | 错误行前缀是 `Error relocating` 而非 `Error loading shared library` |

处理规则（按优先级）：

1. **首选：换用服务官方发布的 glibc 或静态链接构建**，使二进制与底包 libc 一致。官方同时提供多种 libc 构建时（如 smartdns 的 `linux-all` / `openwrt` / 静态 `x86_64` 资产），优先选择与底包匹配者。
2. **静态链接二进制**可直接在任意底包运行（仍需核对架构）；但注意 musl 静态主程序**无法 `dlopen` musl 动态插件**（如 smartdns + smartdns_ui.so），需插件的服务不要单独换静态主程序。
3. **兜底：保留 musl 二进制并自建 musl 运行时**（仅当官方无 glibc 构建时）：
   - `apt-get update && apt-get install -y musl`；Debian 的 musl 包只提供 `/usr/lib/x86_64-linux-musl/libc.so`，**不会自动创建** `/lib/ld-musl-x86-64.so.1`，需手工 `ln -sf /usr/lib/x86_64-linux-musl/libc.so /lib/ld-musl-x86-64.so.1`。
   - 共享库依赖（如 musl 版 `libssl.so.3`/`libcrypto.so.3`/`libgcc_s.so.1`）必须取自**与二进制同源构建的官方包**（如官方 tar.gz 自带的 `lib/` 目录），放入服务私有目录（如 `bin/lib/`）；若二进制带 `RPATH=$ORIGIN/lib` 可自动生效，否则通过服务 `env.yaml` 注入 `LD_LIBRARY_PATH=/etc/supd/services/<svc>/bin/lib`。
   - 禁止把 glibc 版系统库（`/usr/lib/x86_64-linux-gnu/` 下）混入 musl loader 搜索路径。
4. musl loader 默认只搜索 `/lib:/usr/lib`（或 `/etc/ld-musl-x86_64.path` 指定列表），**不会**自动搜索 `/usr/lib/x86_64-linux-gnu`；而 Debian 的 musl 包携带的 path 配置可能兜底命中系统 glibc 库，这正是 `relocating` 错误的来源，必须用 `LD_LIBRARY_PATH`/`RPATH` 显式锁定 musl 版库。

实战案例（2026-09-01，smartdns Release48.2 @ Debian 底包）：

- 症状一：`fork/exec /etc/supd/services/smartdns/bin/smartdns: no such file or directory`，但文件树确认二进制存在（678904 字节）→ 解释器缺失。
- 通过一次性扩展安装 `musl` 包并补符号链接后，症状二出现：`Error relocating ... SSL_CTX_ctrl: symbol not found` → musl loader 命中 glibc 版 libssl。
- 最终修复：从官方 `x86_64-linux-all.tar.gz` 提取同源 musl 版 `libssl.so.3`/`libcrypto.so.3`/`libgcc_s.so.1` 放入 `bin/lib/`，二进制 `RPATH($ORIGIN/lib)` 自动命中，服务恢复 `ready`（无需 env 注入，也无需换二进制/插件）。
- 切底包（容器重建）后需按上述步骤重跑修复（musl 解释器符号链接与 `bin/lib/` 是否留存取决于挂载策略）；此类初始化不要求自动化（alpine-init 不做底包感知改造，用户确认），排障时按本节步骤手工执行即可。

---

## 2. service.yaml 完整字段参考

**必填字段**：`name`、`version`、`command`

> **`version` 格式校验**：需求规格 §2.3.2 要求匹配 `^[0-9]+\.[0-9]+\.[0-9]+$`（三段数字，如 `"1.0.0"`、`"0.0.41"`），`validate_dev.py` 会拒绝不符合的配置。当前 Go `ValidateService` 仅检查非空，尚未落实该格式校验；不要依赖这一实现缺口。

> **`runtime` 别名前置**（可选）：设置时将 runtime 别名解析为绝对路径并前置到 command（如 `runtime: python3` + `command: [run.py]` → `[/usr/bin/python3, run.py]`）；省略时 command 数组本身即为完整命令。
>
> **内置 runtime 别名**（三层优先级：`config.yaml runtimes` > `runtimes/` 扫描 > 内置）：
>
> | 别名 | 解析路径 | 说明 |
> |---|---|---|
> | `bash` | `/bin/bash` | 内置默认 |
> | `sh` | `/bin/sh` | 内置默认 |
> | `tjs` | 由 Dockerfile 安装到 `/usr/local/bin/tjs` | 通过 scan 注册，详见 `06_tjs_runtime_guide.md` |
>
> 注：`python3`、`node` 不再内置（极简容器默认不预装，避免误报不可用警告）；如需使用，请在 `config.yaml` 的 `runtimes:` 段声明，或将可执行文件放入 `runtimes/` 由扫描发现。以 `python`（无 `3`）作为别名时同样需显式声明。`runtimes/` 自动扫描只接受顶层直接子项中"普通文件（或有效文件符号链接）+ 可执行位 + Linux ELF 可执行文件/合法 shebang"的候选，WASM、`.so`、普通数据文件、点前缀文件（含 `.supd-tmp-*`）不注册；复杂运行时请把完整环境放子目录、仅在顶层暴露可执行入口。

| 字段 | 类型 | 默认值 | 说明与约束 |
|---|---|---|---|
| `name` | string | 必填 | 服务名称，必须匹配 `^[a-z][a-z0-9-]*$` 且与目录名一致 |
| `version` | string | 必填 | 服务版本号，必须匹配 `^[0-9]+\.[0-9]+\.[0-9]+$`（如 `"1.0.0"`） |
| `description` | string | `""` | 服务描述 |
| `icon` | string | `"box"` | 图标名称，使用前端 IconPicker |
| `autostart` | bool | `true` | supd 启动时是否自动拉起服务；`autostart: false` 时服务初始状态为 `down` |
| `command` | list[string] | 必填 | 启动命令与参数数组（至少 1 个元素）；`command[0]` 为绝对路径时直接使用，为含路径分隔符的相对路径时基于服务根解析，`python3` 等裸命令保留 PATH 查找 |
| `runtime` | string | `""` | 运行时别名（可选），设置时前置到 command（见上表）；`config.yaml` 中 runtime 路径支持绝对路径和基于 `<baseDir>` 的相对路径 |
| `user` | string | `""` | 运行用户（User 模式）；留空则继承 supd 启动用户。与 `uid` 互斥 |
| `group` | string | `""` | 运行组（User 模式下可选，覆盖主组 gid，保留补充组）；留空则同 user |
| `uid` | int | `0` | 直接指定 uid（UID 模式，与 `user` 互斥，不查 /etc/passwd，适用于 NAS 固定 uid 服务）；`0`=未设置 |
| `gid` | int | `0` | 直接指定 gid（UID 模式下可选，`0`=等于 uid） |
| `groups` | list[int] | `[]` | 补充组 gid 列表（UID 模式下可选） |
| `workdir` | string | `""` | 工作目录；支持绝对路径和基于服务根的相对路径，空值默认服务根目录 |
| `depends_on` | list[string] | `[]` | 依赖的服务名称列表；不能包含自身 |
| `tags` | list[string] | `[]` | 服务分类标签，如 `["web", "demo"]` |
| `readiness` | struct | nil | 就绪检测配置 |
| `restart` | struct | nil | 重启策略配置 |
| `stop` | struct | nil | 停止策略配置（grace_seconds: 10, timeout_seconds: 60） |
| `logging` | struct | nil | 日志配置（enabled: true, max_size_mb: 10, max_files: 5） |
| `signals` | struct | nil | 自定义信号配置 |
| `package` | struct | nil | 打包导出配置 (include / exclude / default) |

> **身份配置说明**（§2.2.13）：
> - **User 模式**（`user`/`group`）：通过用户名查找 uid/gid/补充组，依赖 `/etc/passwd`。`group` 可选覆盖主组 gid（保留补充组不变）。
> - **UID 模式**（`uid`/`gid`/`groups`）：直接指定数字，不查 `/etc/passwd`，适用于 NAS 固定 uid 等场景。`gid=0` 表示等于 `uid`。
> - **互斥**：两种模式不能同时指定，配置校验报错。
> - **非 root 语义（严格拒绝）**：supd 非 root 启动时，`user`/`uid` 必须等于当前用户或留空，否则**服务拒绝启动**（返回 `ErrRuntimeUserNotFound` / HTTP 422）。
> - **跨发行版身份最佳实践（推荐 UID 模式）**：在多容器或跨底包（Alpine / Debian）运行服务时，若使用 User 模式指定系统用户（如 `nobody`），易因底层组名差异（Debian 的 nobody 组名为 `nogroup`，Alpine 为 `nobody`）导致 `chown` 抛错 `invalid group`。此时强烈推荐使用 **UID 模式**（如 `uid: 10000`, `gid: 10000`），不依赖任何系统 `/etc/passwd` 和 `/etc/group`，权限修复脚本中统一使用数字 `chown -R 10000:10000`，具备天然的跨发行版一致性。

---

## 3. 子配置段详解

### 3.1 就绪检测 (`readiness`)
支持 4 种类型（锁定不可新增）。`interval_seconds` 与 `timeout_seconds` 为所有类型共用字段，默认值 `1s` / `5s`，必须为正整数。

#### A. `http_check`
通过发送 HTTP GET 请求检测就绪：
```yaml
readiness:
  type: http_check
  url: "http://127.0.0.1:8080/health"  # 必填
  expected_status: 200  # 默认 200
  interval_seconds: 1   # 默认 1 秒
  timeout_seconds: 5    # 默认 5 秒
```

#### B. `tcp_check`
通过 TCP 端口连接检测就绪：
```yaml
readiness:
  type: tcp_check
  port: 8080            # 必填正整数
  interval_seconds: 1   # 默认 1 秒
  timeout_seconds: 5    # 默认 5 秒
```

#### C. `fd_notify`
通过 systemd 风格 fd 通知检测就绪（supd 通过 extraFiles 将管道写端传给子进程 fd 3）：
```yaml
readiness:
  type: fd_notify
  fd: 3                 # 必填正整数
  interval_seconds: 1   # 默认 1 秒
  timeout_seconds: 5    # 默认 5 秒
```

#### D. `script` (注意：脚本命令键名为 `check`)
通过执行自定义脚本检测就绪（继承服务环境变量及工作目录， exit 0 为就绪）：
```yaml
readiness:
  type: script
  check:                # 注意：必须为 check 数组，不能写 command；至少 1 个元素
    - bash
    - check_ready.sh
  interval_seconds: 2   # 默认 1 秒
  timeout_seconds: 15   # 默认 5 秒
```

> **script 类型说明**：`check` 由 ProcessManager 通过 `exec.Command` 直接执行（不经 shell），因此 `check[0]` 中的 `..` 不会被 shell 展开。若 `check[0]` 为相对路径，exec 以服务工作目录为 CWD 解析，仍受 baseDir 边界约束。

### 3.2 重启策略 (`restart`)
```yaml
restart:
  policy: on-failure       # always | on-failure | never（必填，校验枚举）
  backoff_ms: 1000         # 初始退避毫秒数，默认 1000（非负）
  max_backoff_ms: 30000    # 最大退避上限，默认 30000（30 秒，非负，须 >= backoff_ms）
  multiplier: 2            # 退避倍增系数，默认 2（非负）
  max_retries: 0           # 最大尝试次数，默认 0=不限制（非负）
  reset_after_seconds: 300 # 稳定运行指定秒数后重置计数，默认 300（非负）
```

> **重要**：`restart` 段在 `service.yaml` 中**无内置默认值填充**（service 层只校验合法性）。上述默认值是 `config.yaml` 的 `defaults.restart` 全局默认值，当服务未配置 `restart` 段时使用全局默认。若服务显式配置 `restart:`，则未填字段为对应类型的零值（如 `max_retries: 0` 表示不限制）。

### 3.3 停止策略 (`stop`)
```yaml
stop:
  grace_seconds: 10        # SIGTERM 优雅退出等待预算，默认 10（须 > 0）
  timeout_seconds: 60      # 整个停止流程超时预算，默认 60（须 > 0，应 >= grace_seconds）
```
> `stop` 段触发时会先执行扩展的 `pre_stop` 钩子，总时长受 `timeout_seconds` 控制；超时后强制 SIGKILL。`grace_seconds` 是 SIGTERM 后等待进程退出的预算。

### 3.4 虚拟系统与虚拟路径隔离 (`system` / `mounts` / `readonly_host_system`)
- `command` 与 `readiness.check` 同时支持 POSIX shell-word 字符串格式（如 `command: bun run server.ts`）与 YAML 数组格式（均直接 `exec`，不经过 `/bin/sh -c`）。
- `system`: 绑定 `<baseDir>/systems/<name>/` 虚拟系统，与外层 `runtime` 互斥；启用后自动挂载 `services/<svc>` 到虚拟系统内 `/opt/<svc>:rw`，`workdir` 缺省为 `/opt/<svc>`。
- `mounts`: 服务私有路径映射列表，语法 `<source>:<target>[:ro|rw]`（默认 `rw`；相对源路径基于服务目录且禁止 `..` 逃逸；目标禁止 `/`、`/proc`、`/dev`、`/sys` 及其子路径；`:ro` 会递归 remount 子挂载为只读；相对 `rw` 源目录自动创建时不再跳过含 `.` 的路径名）；叠加优先级为系统级 `mounts` < 默认 `/opt/<svc>` < 服务级 `mounts`。
- `readonly_host_system`: 仅未配置 `system` 且**至少配置 1 条 `mounts`** 时可用（无 `mounts` 时校验将拒绝），将外层系统目录 remount 为只读防止污染容器镜像层。
- 依赖 Linux `CAP_SYS_ADMIN`（`docker-compose.yml` 需配置 `cap_add: [SYS_ADMIN]`）；维护虚拟系统使用 `supd sys import/list/clone/rm/shell` 或 Web UI 顶层菜单「虚拟系统」（支持上传 RootFS 压缩包与复制已有系统）。
- **最佳实践**：
  1. 单静态二进制无需隔离，保持 `system` 与 `mounts` 留空（零开销原生 `fork+exec`）。
  2. 多文件程序或 glibc/Node/Python/Bun 生态绑定 `system`（如 `debian12-slim`），把硬编码配置/数据路径通过 `mounts` 映射到 `./config`、`./data`（相对服务目录的 `rw` 源目录首次启动自动创建）。
  3. 跨虚拟系统文件权限统一优先使用数字 `uid`/`gid` 模式，不依赖各虚拟系统 `/etc/passwd` 用户名对齐。
  4. 服务私有扩展若需调用外层 `runtime: tjs`，必须在扩展 `meta.yaml` 显式设置 `inherit_service_env: false`。

### 3.5 日志配置 (`logging`)
```yaml
logging:
  enabled: true            # 是否开启日志记录 (默认 true)
  max_size_mb: 10          # 单个日志文件上限 (默认 10MB，须 > 0)
  max_files: 5             # 轮转文件保留个数 (默认 5 个，须 > 0)
```
> 服务日志写入 `<logDir>/<service>/` 目录，由 supd 进程管理；服务进程的 stdout/stderr 被重定向到日志文件。`logging.enabled: false` 启动时采用懒创建策略，不创建目录与 0 字节 `current` 文件，仅排水并解析 stdout `::notify::`；热重载启用后首次写入按最新轮转参数落盘。
> **stdout 通知协议**：服务进程的 **stdout** 同样支持 `::notify:: <info|success|warning|error> "<content>"`（与扩展一致，stderr 不解析），解析出的通知自动归入该服务默认通知 Topic；协议行上限 8KB，超长行按截断普通日志处理。详见 `references/02_extension_spec.md` §5 与 `05_env_spec.md` §4。

### 3.5 自定义信号 (`signals`)
```yaml
signals:
  reload: HUP              # 配置重载信号
  rotate_logs: USR1        # 日志轮转信号
  graceful_quit: QUIT      # 优雅退出信号
```
> **允许的信号**（8 种）：`HUP`, `INT`, `QUIT`, `USR1`, `USR2`, `PIPE`, `ALRM`, `CHLD`  
> **禁止的信号**（9 种，由 supd 框架独占保留）：`TERM`, `KILL`, `STOP`, `CONT`, `SEGV`, `ABRT`, `BUS`, `FPE`, `ILL`  
> 信号值大小写不敏感（内部转大写后校验）。空字符串跳过该字段校验。

---

## 4. 服务 7 状态机

```
pending → starting → up → ready → stopping → down
                       ↘ failed ↗
```

- `pending`: 初始化排队（依赖未就绪）。
- `starting`: 正在启动进程（含退避重试等待）。
- `up`: 进程 PID 已派生，正在进行就绪检测（无 readiness 配置时为终态）。
- `ready`: 就绪检测通过。
- `stopping`: 收到停止信号，执行 pre_stop 钩子与进程优雅退出。
- `down`: 进程已退出并清理完毕（不再自动重启）。
- `failed`: 永久失败，不再自动重启（启动超时、达到 `max_retries` 或进程异常崩溃且 restart 策略不允许重启）。

### 4.0 状态转移规则（11 条）

| # | From | Event | To | 触发条件 |
|---|---|---|---|---|
| 1 | pending | depends_ready | starting | 所有 `depends_on` 服务进入 `ready` |
| 2 | starting | process_started | up | 进程派生成功 |
| 3 | up | readiness_passed | ready | readiness 检测通过 |
| 4 | up/ready/starting | stop_requested | stopping | 用户 stop / restart |
| 5 | up/ready | restart_allowed | starting | 进程死亡且 `restart.policy` 允许，退避后重启 |
| 6 | up/ready | max_retries | failed | 进程死亡且达到 `max_retries` |
| 6 | up/ready | readiness_timeout | failed | readiness 检测超时 |
| 7 | starting | restart_allowed | starting | starting 阶段进程退出且允许重启 |
| 8 | starting | max_retries/readiness_timeout | failed | starting 阶段不允许继续重启 |
| 9 | stopping | process_exited / backoff_abort | down | 进程退出 / 退避等待中被停止 |
| 10 | down/failed | manual_start | starting | 用户手动 `start` |
| 11 | up/ready/starting | normal_exit | down | `on-failure` 策略下进程 exit 0 时不重启 |

> **自动重启不经过 `down`**：`up → starting`（规则 5/7）直接退避重启，状态机不经过 `down`。`on-failure` 策略下，非 supd 主动停机（未处于 `stopping` 状态）收到的外部信号（含外部 `SIGTERM`/`SIGINT`）亦视为异常退出并触发重启；崩溃重启成功后同样触发 `service_lifecycle` 的 `post_start` 钩子。仅 `stop_requested` 或正常退出（exit 0）后才到 `down`。

### 4.1 clear-failed 操作（failed → down）

`POST /api/services/{name}/clear-failed` 清除 `failed` 状态，**重置为 `down`**（规格 §2.8.1 允许 down/pending，实现选择 down）。

- **前置条件**：服务当前状态必须为 `failed`；否则返回 `400 INVALID_REQUEST`（错误码 `ErrInvalidRequest`）。
- **目标状态选择理由**：
  - `pending → starting` 仅由 `depends_ready`（依赖就绪）或 bootstrap 推进；`clear-failed` 不触发依赖图重算，无上游依赖的服务会永久卡在 `pending`（表现为"等待中"假象）。
  - `down` 可由用户通过 `manual_start` 直接启动（状态机规则 `StateDown → StateStarting`），语义明确。
- **不触发下游唤醒**：`clear-failed` 调用 `ResetTo(StateDown)` 绕过状态机转移规则（不发布 `service_ready` 事件，仅发布 `admin_reset` 事件）；不调用 `OnServiceDependable`，不会唤醒依赖该服务的下游服务。
- **后续操作**：重置为 `down` 后，需显式调用 `POST /api/services/{name}/start` 启动服务。

---

## 5. service.yaml 检查清单

- [ ] `name` 匹配 `^[a-z][a-z0-9-]*$` 且与所在目录名完全一致（运行时发现阶段亦严格校验 `name == dirName`，不匹配将记入扫描错误并跳过加载）
- [ ] `version` 匹配 `^[0-9]+\.[0-9]+\.[0-9]+$`（三段数字，如 `1.0.0`）
- [ ] 服务根目录包含中文 `README.md`，覆盖 §1.1 的 12 个一级标题；行为/依赖/协议/部署变更已同步并追加变更记录，且不含敏感数据
- [ ] `command` 为非空字符串数组（至少 1 个元素），相对路径处于服务目录内
- [ ] `workdir` 如设置可为绝对路径或相对服务根的路径；已确认目标目录在运行时存在
- [ ] `readiness` 类型在 `fd_notify`/`tcp_check`/`http_check`/`script` 内
- [ ] `readiness.type: script` 时，配置键名为 `check:` 而不是 `command:`，且至少 1 个元素
- [ ] `readiness.type: fd_notify` 时，配置包含必填正整数 `fd:`
- [ ] `readiness.type: tcp_check` 时，配置包含必填正整数 `port:`
- [ ] `readiness.type: http_check` 时，配置包含必填 `url:`
- [ ] `readiness.interval_seconds` 与 `timeout_seconds` 均为正整数
- [ ] `restart.policy` ∈ `{always, on-failure, never}`；`max_backoff_ms >= backoff_ms`
- [ ] `stop.grace_seconds` 与 `stop.timeout_seconds` 均为正整数
- [ ] `logging.max_size_mb` 与 `logging.max_files` 均为正整数
- [ ] `signals` 中没有使用 `TERM`/`KILL` 等禁用的框架保留信号；只使用 8 种允许信号
- [ ] `depends_on` 未包含服务自身的名称（自引用拦截）
- [ ] `user`（User 模式）与 `uid`（UID 模式）不能同时指定（互斥校验）
- [ ] UID 模式下 `uid` > 0、`gid` >= 0（0=等于 uid）、`groups` 元素均 > 0（防负数回绕）
- [ ] `package.default` ∈ `{include, exclude}`（若设置）


---

## v0.3.0 增量字段与进程/空间治理契约

- `service.yaml` 新增可选字段（均支持热重载立即生效）：
  - `max_dir_size_mb`：服务目录真实物理块（`Blocks*512`）空间配额（MB，0=继承全局或不限）
  - `on_disk_exceeded`：超配额动作，`alert`（默认，发通知并列出 Top 3 占盘子目录）或 `stop`（优雅停服防爆盘）
  - 配置变更热重载会立即唤醒 StorageGuard 重评配额策略；空闲无新写入的服务不会触发周期性全盘重扫，仅对已从 Discovery 移除的服务清理内存缓存；支持顶层符号链接服务目录解析扫描，且扫描失败时保留旧值（不覆写为 `0` 或误触发停服）。
  - `orphan_policy`：`inherit`（默认遵循全局 `orphan_guard`）或 `ignore`（豁免运行期脱管辅助进程）
- `system.yaml` 新增可选字段：
  - `tmpfs_size_mb`：虚拟系统隔离 `/tmp` tmpfs 内存上限（MB，默认 `512`，防写 `/tmp` 引发物理内存 OOM）；`env` 键/值禁止包含 NUL 字节。
- 服务进程默认自动注入只读血缘变量 `SUPD_ORIGIN=service:<name>`（启用虚拟系统时附带 `SUPD_VIRTUAL_SYSTEM=<sys>`），扩展进程自动覆盖为 `SUPD_ORIGIN=extension:<name>`。
