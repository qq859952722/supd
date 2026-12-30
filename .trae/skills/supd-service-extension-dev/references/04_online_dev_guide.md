# supd 在线开发指南（SSH + HTTP API 混合方案）

本参考文档包含在 NAS 或远程容器环境中，基于 SSH (Dropbear) 与 HTTP API 开展无本地 Go 源码在线开发的架构、CLI 命令、HTTP API 端点对照表与 Dropbear SSH 服务配置。

---

## 1. 在线开发架构

```
开发者 / 智能 IDE（Trae / Cursor / VS Code）
    ├── SSH/SFTP ──→ NAS 上的 supd 容器（端口 2222，文件编辑）
    └── HTTP API ──→ NAS 上的 supd:7979（服务/扩展控制 + 文件操作）
```

- **SSH/SFTP**：用于远程文件编辑、代码补全、YAML 高亮与代码同步。
- **HTTP API**：用于管理服务与扩展生命周期（创建、启动、停止、触发、日志查看、导出导入）。

---

## 2. supd CLI 命令

容器内 `supd` 二进制支持以下子命令（本地开发也可用）：

| 命令 | 说明 |
|---|---|
| `supd init` | 初始化 `<baseDir>`，生成默认 `config.yaml` 与 `env/00-base.yaml`（`services/` 与 `extensions/` 保持为空），可用 `--dry-run` 预览、`--force` 覆盖 |
| `supd run` | 启动 supd 主进程（默认行为；不带子命令时等同 `supd run`） |
| `supd run --log-level debug` | 以 debug 日志级别启动 |
| `supd run --no-pid1` | 禁用 PID 1 子进程回收（**Docker 容器内禁用**，仅用于调试） |
| `supd run --workdir <path>` | 指定工作目录 |
| `supd validate [path] [-o json]` | 校验 `config.yaml` 以及工作区下的服务、扩展（支持 `meta.yaml`/`meta.yml` 与软链扩展目录，校验 `name` 与目录名一致）、虚拟系统（`systems/`，拒绝危险 `rootfs` 软链逃逸）与挂载冲突/单文件 `rw` 警告 |
| `supd sys list/import/clone/rm/shell` | 管理虚拟系统 RootFS：列举、导入 tar 归档（支持 `--description`）、克隆、删除（`-f`）或进入交互维护 Shell |
| `supd orphans [list\|kill <pid>\|clean]` | 容器进程治理：查看环境与脱管进程树（`--refresh`）、终止指定进程树（`-f`，目标 PID 不在当前孤儿列表或单目标查杀失败时返回非 0 退出码）、批量清理（默认 `scope=residual` 仅清理已停服务残留，`--all` 即 `scope=all` 清理全部未豁免进程树，`-f` 强制 SIGKILL，无孤儿时幂等返回 0） |
| `supd token generate/show/verify` | Token 管理；`token show` 默认掩码，`--reveal` 显示明文；`token verify` 本地拒空 token 并先检连通性 |
| `supd runtimes list` | 列出已注册运行时（含 source/available） |
| `supd runtimes install <name> <path>` | 注册运行时别名（写入 `config.yaml` 的 `runtimes` 映射；支持绝对路径或相对 `<baseDir>` 的路径，不下载二进制） |
| `supd runtimes remove <name>` | 移除运行时别名（从 `config.yaml` 删除映射，不删除二进制文件） |

> 启动常用：`SUPD_LOG_DIR=/tmp/supd-logs ./supd --workdir test_workdir run`

---

## 3. Dropbear SSH 服务配置

容器内置 Dropbear SSH 服务器，端口 2222。Dropbear 可作为 supd 管理的**普通服务**按需配置部署（`services/dropbear-ssh/`）。

- **默认设置**：`autostart: false`（默认关闭，通过 Web UI 或 API 显式启动）。
- **运行身份**：`user: root`（需 root 权限处理 host key 生成与用户登录切换；非 root 时 dropbear 启动失败）。
- **就绪检测**：`tcp_check` 端口 2222。
- **host key**：由 `dropbear -R` 在首次启动时动态生成（每容器独立，避免镜像硬编码共享密钥）。
- **认证模式**：由 `services/dropbear-ssh/env.yaml` 中的 `SSH_PUBLIC_KEY` 环境变量控制。

### 认证配置 (services/dropbear-ssh/env.yaml)

```yaml
# dropbear-ssh 服务私有环境变量
# 规格 §2.2.4: 此文件由 supd 注入到 dropbear-ssh 服务进程环境
# 修改后需重启 dropbear-ssh 服务生效

env:
  # SSH_PUBLIC_KEY — SSH 公钥内容
  # 留空（默认）→ 空白密码免认证模式（dropbear -B，仅内网可信场景）
  # 填入公钥  → 公钥认证模式（dropbear -s 禁用密码登录）
  # 多个公钥用换行分隔；支持 ssh-ed25519/ssh-rsa/ecdsa-sha2-nistp256 等格式
  SSH_PUBLIC_KEY:
    value: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAI... your@email"
    hint: "SSH 公钥内容，留空=空白密码免认证，填入=公钥认证"

  # DROPBEAR_PORT — dropbear 监听端口（默认 2222，避开宿主机 22）
  DROPBEAR_PORT:
    value: "2222"
    hint: "dropbear 监听端口"
```

修改 `env.yaml` 后重启 `dropbear-ssh` 服务生效：

```bash
curl -X POST "$API/services/dropbear-ssh/stop"
curl -X POST "$API/services/dropbear-ssh/start"
```

> 启动 dropbear-ssh 必须以 root 运行 supd（或 `run_as: root`）；非 root 环境下 `run.sh` 会主动 `exit 1` 报错。`run.sh` 同时会自动为 `supd` 与 `root` 用户写入 `authorized_keys` 或清空密码。

### 3.1 SSH 客户端空密码连接（推荐运维通道）

dropbear-ssh 配置了 `-B` 选项允许空密码登录。当 root 密码为空（`passwd -S root` 显示 `NP`）时，客户端通过 `SSH_ASKPASS` 注入空密码即可无交互登录，**不依赖 sshpass**，**不修改 ssh 服务配置**。

#### 前置条件

1. **dropbear-ssh 已启动**：默认 `autostart: false`，需通过 API 或 Web UI 启动（封装脚本会自动处理）
2. **root 空密码**：容器内执行 `passwd -d root` 清空密码（状态变为 `NP`）
   - **首次或容器重启后**需执行一次：`docker exec <容器名> passwd -d root`
   - `/etc/shadow` 在容器 overlay 文件系统，重启会恢复
   - 验证：`passwd -S root` 输出 `root NP ...`

#### 连接方式 A：封装脚本（推荐）

使用 skill 自带的 `scripts/remote_ssh.sh`，自动处理 askpass 创建 + dropbear 启动：

```bash
# 交互式 shell
./.trae/skills/supd-service-extension-dev/scripts/remote_ssh.sh

# 执行单条命令
./.trae/skills/supd-service-extension-dev/scripts/remote_ssh.sh 'ls /etc/supd/services/'

# SFTP 上传文件
./.trae/skills/supd-service-extension-dev/scripts/remote_ssh.sh -f <本地文件> <远程路径>

# SFTP 下载文件
./.trae/skills/supd-service-extension-dev/scripts/remote_ssh.sh -g <远程路径> <本地文件>

# 连接其他实例（覆盖环境变量）
REMOTE_HOST=192.168.1.100 ./scripts/remote_ssh.sh 'supd status'
```

#### 连接方式 B：手动 SSH 命令

```bash
# 1. 创建 askpass 脚本（输出空密码）
cat > /tmp/ssh-askpass-empty.sh << 'EOF'
#!/bin/sh
echo ""
EOF
chmod +x /tmp/ssh-askpass-empty.sh

# 2. 确保 dropbear-ssh 已启动
curl -s -X POST http://192.168.31.188:7979/api/services/dropbear-ssh/start

# 3. SSH 连接（空密码注入）
SSH_ASKPASS=/tmp/ssh-askpass-empty.sh SSH_ASKPASS_REQUIRE=force setsid -w ssh \
  -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
  -o LogLevel=ERROR -o PreferredAuthentications=password -o PubkeyAuthentication=no \
  -o NumberOfPasswordPrompts=1 \
  -p 2222 root@192.168.31.188 'whoami; hostname'
```

#### 连接验证

连接成功时输出（远程主机名 `inas`）：

```
root
inas
```

#### 运维操作示例

SSH 连通后，后续服务优化**优先用 SSH** 而非 HTTP API（更高效，可批量操作）：

```bash
# 查看服务目录结构
remote_ssh.sh 'ls /etc/supd/services/smartdns/config/'

# 编辑配置文件（cat 查看 + sed 替换 + 写回）
remote_ssh.sh 'sed -i "s|/etc/supd/services/smartdns/rules/|config/rules/|g" /etc/supd/services/smartdns/config/smartdns.conf'

# 重启服务（仍走 HTTP API，因为 supd CLI 不在容器 PATH）
remote_ssh.sh 'curl -s -X POST http://localhost:7979/api/services/smartdns/restart'

# 检查服务状态（远程容器无 python3，用 grep 提取字段）
remote_ssh.sh 'curl -s http://localhost:7979/api/services/smartdns | grep -o "\"status\":\"[^\"]*\""'
```

#### 注意事项

- **不修改 ssh 服务配置**：仅依赖现有 `-B` 空密码模式，不改 `service.yaml` / `env.yaml`
- **仅内网可信场景**：空密码无认证，仅适用于内网；用完可 `curl -X POST .../dropbear-ssh/stop` 关闭
- **容器重启恢复**：`/etc/shadow` 在 overlay，重启后 root 密码恢复，需重新 `passwd -d root`
- **用完关闭**：dropbear-ssh 默认 `autostart: false`，调试完可停止服务
- **远程无 python3**：容器内仅含 busybox + curl，JSON 解析用 `grep -o` 提取字段，避免依赖 python3

### 3.2 smartdns 配置路径基准差异（重要）

smartdns 的 `smartdns.conf` 中不同指令的**相对路径基准不同**，配置时必须区分，否则会触发 `file not readable` / `plugin not exists` 启动失败：

| 指令类型 | 基准目录 | 示例 | 解析结果 |
|---|---|---|---|
| `cache-file` | 配置文件所在目录（`config/`） | `cache-file smartdns.cache` | `<svc>/config/smartdns.cache` |
| `domain-set -file` | 配置文件所在目录（`config/`） | `domain-set -file rules/cn_domain.txt` | `<svc>/config/rules/cn_domain.txt` |
| `ip-set -file` | 配置文件所在目录（`config/`） | `ip-set -file rules/china_ip.txt` | `<svc>/config/rules/china_ip.txt` |
| `plugin` | 配置文件所在目录（`config/`） | `plugin ../bin/smartdns_ui.so` | `<svc>/bin/smartdns_ui.so` |
| `conf-file` | 配置文件所在目录（`config/`） | `conf-file extra.conf` | `<svc>/config/extra.conf` |

> service.yaml 未设 `workdir` 时，smartdns 进程 CWD = 服务根目录（`<svc>/`）。
> 配置文件路径由 `command` 的 `-c config/smartdns.conf` 参数指定，故配置文件位于 `<svc>/config/smartdns.conf`。
> **注意**：`cache-file` 的基准是配置文件所在目录（`config/`），不是进程 CWD。若写 `cache-file config/smartdns.cache` 会解析为 `<svc>/config/config/smartdns.cache`（双重 config），实测 smartdns 会实际写入该错误路径。

#### 目录结构（推荐）

```
services/smartdns/
├── service.yaml          # command: [bin/smartdns, -c, config/smartdns.conf, -f]
├── bin/
│   ├── smartdns
│   └── smartdns_ui.so    # plugin 引用：../bin/smartdns_ui.so（基准=config/）
└── config/
    ├── smartdns.conf     # 主配置
    ├── smartdns.cache    # cache-file 引用：smartdns.cache（基准=config/）
    └── rules/            # domain-set/ip-set 引用：rules/xxx.txt（基准=config/）
        ├── cn_domain.txt
        ├── gfw_domain.txt
        └── china_ip.txt
```

#### 常见错误

- ❌ `domain-set -file config/rules/cn_domain.txt` → 解析为 `config/config/rules/...`（双重 config）
- ❌ `plugin bin/smartdns_ui.so` → 解析为 `config/bin/smartdns_ui.so`（不存在）
- ❌ `cache-file config/smartdns.cache` → 解析为 `config/config/smartdns.cache`（双重 config，smartdns 会实际写入错误路径）

#### 域名匹配语义（受控实验实证，2026-09-01）

smartdns `domain-set -type list` 文件**每行一个裸域名即可，裸域名 = 后缀匹配（自身 + 任意深度子域）**，Loyalsoldier direct/proxy-list 的裸域名格式可直接使用，**不要做格式转换**：

| 规则行写法 | 匹配根域 | 匹配子域 | 说明 |
|---|---|---|---|
| `example.com` | ✅ | ✅（任意深度） | **推荐**（源码 `_config_setup_domain_key` bare 分支 "suffix match"） |
| `-.example.com` | ✅ | ❌ | 仅根域自身 |
| `*.example.com` | ❌ | ✅ | 仅子域 |
| `+.example.com` | ❌ | ❌ | **无效**：smartdns 不支持 `+.` 前缀（dnsmasq/mosdns 风格），整行被当字面域名永不命中 |

> 官方文档仅说明"一个域名一行"，未写匹配语义；以上为 address 直返受控实验（四种格式对照）实测结论。
> 排障提醒：单域名空响应优先排查 gfw 组上游健康度与 NODATA 负缓存（`config/smartdns.cache` 持久化了空结果，删除后重启），不要先怀疑域名格式。

#### update-gfw-china 扩展

规则文件由 `services/smartdns/extensions/update-gfw-china` 扩展生成，写入 `config/rules/` 目录：

- `cn_domain.txt` — 中国域名列表（direct-list，约 11 万条）
- `gfw_domain.txt` — GFW 域名列表（proxy-list，约 2.6 万条）
- `china_ip.txt` — 中国 IP v4+v6 列表（约 4189+1605 条）

扩展 `run.js` 通过 `SUPD_SERVICE_DIR` 环境变量定位服务根目录，输出到 `${SVCDIR}/config/rules/`，与 smartdns.conf 的 `rules/xxx.txt` 引用路径一致。`meta.yaml` 的 `timeout_seconds: 300`（全量下载 13 万+条规则，网络慢时 120s 会超时）。

---

## 4. HTTP API 端点完整对照表

### 4.1 基础与认证

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/health`（兼容 `/api/health/`） | 健康检查（返回 `{"status":"ok"}`） |
| POST | `/api/auth/verify`（兼容 `/api/auth/verify/`） | 认证令牌校验 |

### 4.2 文件操作 API（`/api/files`）

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/files/tree?path=<rel>` | 浏览目录树 |
| GET | `/api/files?path=<rel>` | 读取文件内容 |
| PUT | `/api/files?path=<rel>` | 写入文件（query: `path=<rel>`，body: `{content}`，自动保留 50 版本历史；受管 YAML 执行实体存在性、状态守卫与严格 schema 校验） |
| POST | `/api/files` | 创建文件 |
| DELETE | `/api/files?path=<rel>` | 删除文件（允许删除 `services/` 下普通文件，受管服务目录须走服务生命周期门禁） |
| POST | `/api/files/move` | 移动/重命名文件（覆盖受管配置时执行严格校验并限制最大读取 10MB） |
| POST | `/api/files/upload?path=<rel>` | 上传文件/二进制（multipart，受管配置校验限制最大 10MB） |
| GET | `/api/files/history?path=<rel>` | 文件历史版本列表 |
| POST | `/api/files/rollback` | 回滚文件到指定历史版本 |
| POST | `/api/files/validate` | 校验 YAML 语法 |
| POST | `/api/files/snapshot` | 创建文件快照 |

### 4.3 服务管理 API（`/api/services`）

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/services` | 列出所有服务 |
| POST | `/api/services` | 创建新服务 |
| POST | `/api/services/import` | 导入服务包（上传 tar.gz） |
| POST | `/api/services/import/confirm` | 确认导入（处理冲突） |
| POST | `/api/services/start` | 批量启动所有服务 |
| POST | `/api/services/stop` | 批量停止所有运行中服务（跳过 `down`/`failed`/`pending`，返回 `{stopped, failed, skipped}`） |
| GET | `/api/services/{name}` | 获取服务详情 |
| PUT | `/api/services/{name}` | 更新服务 |
| DELETE | `/api/services/{name}` | 删除服务 |
| POST | `/api/services/{name}/start` | 启动服务 |
| POST | `/api/services/{name}/stop` | 停止服务 |
| POST | `/api/services/{name}/restart` | 重启服务 |
| POST | `/api/services/{name}/signal` | 发送自定义信号（body: `{"signal":"HUP"}`） |
| POST | `/api/services/{name}/force-stop` | 强制停止服务（SIGKILL） |
| POST | `/api/services/{name}/clear-failed` | 清除 `failed` 状态，重置为 `down`（非 failed 状态调用返回 `400 INVALID_REQUEST`；重置后需显式 `start` 启动，不触发下游依赖唤醒） |
| PUT | `/api/services/{name}/config` | 更新 service.yaml 配置 |
| PUT | `/api/services/{name}/env` | 保存服务 env.yaml |
| GET | `/api/services/{name}/logs` | 查看服务日志 |
| GET | `/api/services/{name}/logs/search` | 搜索服务日志（上限 1000 行） |
| GET | `/api/services/{name}/resources` | 服务整树资源快照（CPU / PSS 优先内存 / RSS / FD / 僵尸数 / 已删句柄 / 脱管孤儿 / 目录配额 / 端口） |
| GET | `/api/services/{name}/processes` | 服务进程树与关联脱管孤儿详情（返回 `{processes, escaped_orphans}`） |
| GET | `/api/services/{name}/history` | 服务状态变更历史 |
| GET | `/api/services/{name}/deaths` | 服务死亡记录 |
| GET | `/api/services/{name}/export?profile=<name>` | 导出服务包（可选 profile） |
| GET | `/api/services/{name}/export-profiles` | 列出可用 profile |

> **v0.3.7 契约同步**：
> - `POST /api/services` 在依赖缺失或 `runtime` 不可解析时返回 `201 Created` 并附可选 `warnings: string[]`（不再静默忽略或返回 200）。
> - `PUT /api/services/{name}` 按顶层字段存在性执行 YAML AST 合并（省略字段保留原值与注释，传入嵌套块整块替换，并执行省略守卫的互斥字段清理）；如需全文覆盖原始 YAML 请使用 `PUT /api/files?path=services/<name>/service.yaml`。
> - `DELETE /api/services/{name}` 持服务生命周期锁检查无运行中/排队扩展（忽略历史终态记录）后删除目录并保留 `data/`。
> - 虚拟系统 `rootfs` 禁止直接传入或经叶/父目录软链解析到 `/`、`/etc`（精确匹配，保留 `/etc/supd` 默认工作目录）或 `/proc`、`/sys`、`/dev` 及其子树，断链/循环软链及非目录均 Fail-Closed 拦截（覆盖配置发现/校验、服务启动、隔离扩展执行、API 导入/克隆、`supd sys shell/clone/import` 及 `nsenter` 终审落点）。
> - 服务列表与详情响应均包含 `pending_changes` 字段，供 WebUI 展示“待重启生效”提示。
> - `GET /api/settings` 与 `POST /api/reload` 响应包含只读 `pending_restart_fields: string[]`（需重启生效的 supd 自身配置项）。
> - `GET /api/extensions/runs/{run_id}/logs` 响应包含只读 `truncated: bool`（标识 10MB 日志截断）。
>
> **v0.4.0 契约同步**：
> - `POST /api/extensions/{name}/run` 的 `X-Supd-Trigger-Source` 请求头白名单收紧为仅接受 `webui` / `cli`（其他值回落为空，`schedule`/`lifecycle` 仅由内部路径注入）。
> - `POST /api/services/{name}/start` 在服务处于 `stopping` 或生命周期锁忙时立即返回 `503 SERVICE_BUSY`。
> - `GET /api/services/{name}/export` 与 `GET /api/extensions/{name}/export` 的 `Content-Disposition` 文件名附带 `-v<version>`（缺失版本时回退 `<name>.tar.gz`）。
> - `POST /api/systems/import` 拒绝重复 `file` multipart 字段（返回 `400` 并清理临时文件）。
> - `supd export` 未指定 `-o/--output` 时在错误提示中给出示例命令；导出服务级扩展支持 `--extension -s/--service <svc>`（非 `--extension` 传 `-s` 报错拦截）；`supd import --extension -s/--service <svc>` 预览与确认双阶段均透传目标服务作用域；`supd stop --all` 直连 `POST /api/services/stop` 批量停止并跳过 `down`/`failed`/`pending`；`supd status` 表格模式同步输出版本与服务地址。

### 4.4 服务级扩展 API（`/api/services/{name}/extensions`）

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/services/{name}/extensions` | 列出服务级扩展 |
| POST | `/api/services/{name}/extensions` | 创建服务级扩展 |
| GET | `/api/services/{name}/extensions/{ext}` | 获取扩展详情 |
| PUT | `/api/services/{name}/extensions/{ext}` | 更新扩展 |
| DELETE | `/api/services/{name}/extensions/{ext}` | 删除扩展 |
| PUT | `/api/services/{name}/extensions/{ext}/env` | 保存扩展 env.yaml |
| POST | `/api/services/{name}/extensions/{ext}/run` | 手动触发服务级扩展 |

### 4.5 全局扩展 API（`/api/extensions`）

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/extensions` | 列出全局扩展 |
| POST | `/api/extensions` | 创建全局扩展 |
| POST | `/api/extensions/import` | 导入扩展包预览（上传 tar.gz，可选 `service` 表单字段按目标服务作用域查重，未传仅查全局扩展） |
| POST | `/api/extensions/import/confirm` | 确认导入 |
| GET | `/api/extensions/{name}` | 获取扩展详情 |
| PUT | `/api/extensions/{name}` | 更新扩展 |
| DELETE | `/api/extensions/{name}` | 删除扩展 |
| PUT | `/api/extensions/{name}/env` | 保存扩展 env.yaml |
| POST | `/api/extensions/{name}/run` | 手动触发扩展（异步，立即返回 `state=running` 和 `run_id`） |
| GET | `/api/extensions/{name}/status` | 获取扩展运行状态 |
| GET | `/api/extensions/{name}/export` | 导出扩展包 |

### 4.6 扩展运行历史 API（`/api/extensions/runs`）

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/extensions/runs` | 列出运行历史（支持过滤） |
| DELETE | `/api/extensions/runs` | 清空运行历史 |
| GET | `/api/extensions/runs/{runID}` | 查看运行状态与结果 |
| GET | `/api/extensions/runs/{runID}/logs` | 查看运行输出日志 |
| DELETE | `/api/extensions/runs/{runID}/logs` | 删除运行日志 |
| POST | `/api/extensions/runs/{runID}/cancel` | 取消运行中的任务 |

### 4.7 其他 API

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/cron` | 列出定时任务 |
| GET | `/api/cron/history` | 定时任务执行历史 |
| GET | `/api/events` | 事件流长轮询（全局并发 50 / 单客户端 5） |
| GET | `/api/settings` | 获取全局设置 |
| PUT | `/api/settings` | 更新全局设置 |
| GET | `/api/settings/env` | 获取全局 env 配置 |
| PUT | `/api/settings/env` | 更新全局 env 配置 |
| GET | `/api/settings/runtimes` | 获取运行时配置 |
| PUT | `/api/settings/runtimes` | 更新运行时配置 |
| GET | `/api/runtimes` | 列出已注册运行时 |
| POST | `/api/runtimes/upload` | 上传运行时二进制 |
| DELETE | `/api/runtimes/{name}` | 删除运行时 |
| GET | `/api/system/status` | 系统状态 |
| GET | `/api/system/diagnostic` | 诊断信息（脱敏） |
| GET | `/api/system/events/recent` | 最近 200 条事件 |
| POST | `/api/reload` | 触发热重载 |

### 4.8 操作中心 API（v0.1.0 新增 5 个 + 2026-09-10 补充删除 2 个）

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/operations` | 列出操作卡片（含上次执行摘要） |
| GET | `/api/operations/{id}` | 单操作详情（注册者/响应者/warning） |
| POST | `/api/operations/{id}/run` | 触发操作（body `{"params": <object>}`，可选 `Idempotency-Key` 请求头，10 分钟内幂等） |
| GET | `/api/operation-executions` | 操作执行历史（分页） |
| GET | `/api/operation-executions/{id}` | 执行详情（runs 快照 + 关联 Topic） |
| DELETE | `/api/operation-executions/{id}` | 删除单条执行记录（run 级联；关联通知 Topic 不受影响） |
| DELETE | `/api/operation-executions` | 清空全部执行记录 |

### 4.9 通知中心 API（v0.1.0 新增，7 个）

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/notifications/topics` | Topic 列表（筛选 kind/unread/level/source_type/service_name；响应含顶层 `store_error`） |
| GET | `/api/notifications/topics/{id}` | Topic 详情（通知 seq 正序分页；`?seq=<since>` 游标） |
| POST | `/api/notifications/topics/{id}/read` | 标记已读（`read_seq=last_seq`） |
| POST | `/api/notifications/read-all` | 全部已读 |
| DELETE | `/api/notifications/topics/{id}` | 删除 Topic（软删） |
| DELETE | `/api/notifications/topics` | 清空全部 Topic（软删） |
| GET | `/api/notifications/changes?epoch=<uuid>&since=<seq>&wait=30` | changes 长轮询（全局并发 50 / 单客户端 5，epoch 不符返回 reload） |

> **注意**：不存在任何通知写入 API（`POST /api/notifications` 被明确否定）；通知唯一写入面是服务/扩展 stdout 的 `::notify::` 协议。

### 4.10 虚拟系统 API（v0.2.0 新增，6 个）

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/systems` | 列出所有虚拟系统（含 OS 识别、`tmpfs_size_mb`、空间占用、绑定服务与 `orphan_count` 统计） |
| GET | `/api/systems/{name}` | 获取单个虚拟系统配置详情 |
| PUT | `/api/systems/{name}` | 更新虚拟系统配置（`system.yaml`，含 `tmpfs_size_mb`） |
| DELETE | `/api/systems/{name}` | 删除虚拟系统（若被服务引用则返回 409 `SYSTEM_IN_USE`） |
| POST | `/api/systems/{name}/clone` | 克隆已有虚拟系统 |
| POST | `/api/systems/import` | 流式上传 RootFS 压缩包创建虚拟系统 |

### 4.11 容器孤儿治理与目录防爆盘 API（v0.3.0 新增，6 个）

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/system/orphans` | 获取容器环境探测、自适应巡检状态、孤儿进程树列表、`Deleted-but-Open` 泄露与审计日志（支持 `?refresh=true`） |
| POST | `/api/system/orphans/kill` | 终止指定孤儿进程树（`targets`）或按范围清理（`scope: "residual" \| "all"`，可选 `force: true`） |
| POST | `/api/system/orphans/ignore` | 添加临时忽略（`pid` + `start_time_ticks`）或持久化命令白名单（`command`）；豁免优先级统一为 `temp > command_whitelist > service_policy` |
| DELETE | `/api/system/orphans/ignore` | 移除临时忽略或持久化白名单规则（并按 `temp > command_whitelist > service_policy` 重算剩余豁免） |
| GET | `/api/system/storage` | 获取分区零 I/O 水位与各服务目录物理块占用、Top 3 子目录、配额状态 |
| POST | `/api/system/storage/refresh` | 立即刷新指定服务或全部服务的目录空间快照 |

---

## 5. 8 步在线开发工作流示例

```bash
API="http://<NAS-IP>:7979/api"

# 1. 创建服务
curl -X POST "$API/services" -H "Content-Type: application/json" -d '{
  "name": "demo-app",
  "version": "1.0.0",
  "command": ["python3", "app.py"],
  "readiness": {"type": "http_check", "url": "http://127.0.0.1:8080/health", "expected_status": 200}
}'

# 2. 上传服务启动代码
curl -X POST "$API/files/upload?path=services/demo-app/app.py" -F "file=@./app.py"

# 3. 启动服务
curl -X POST "$API/services/demo-app/start"

# 4. 创建服务级扩展（关联由目录位置决定）
curl -X POST "$API/services/demo-app/extensions" -H "Content-Type: application/json" -d '{
  "name": "check-health",
  "version": "1.0.0",
  "runtime": "bash",
  "entry": "run.sh",
  "timeout_seconds": 30,
  "triggers": {"on_demand": true}
}'

# 5. 上传扩展入口脚本
curl -X POST "$API/files/upload?path=services/demo-app/extensions/check-health/run.sh" -F "file=@./run.sh"

# 6. 触发扩展并查看日志（on_demand 异步执行）
RUN_ID=$(curl -s -X POST "$API/services/demo-app/extensions/check-health/run" | jq -r .run_id)
curl "$API/extensions/runs/$RUN_ID"
curl "$API/extensions/runs/$RUN_ID/logs"

# 7. 修改 env.yaml 后重启服务生效
curl -X PUT "$API/services/demo-app/env" -H "Content-Type: application/json" -d '{
  "env": {"PORT": {"value": "8080", "hint": "服务监听端口"}}
}'
curl -X POST "$API/services/demo-app/restart"

# 8. 导出服务包（按 profile）
curl -o demo-app.tar.gz "$API/services/demo-app/export?profile=migrate"
```

> **认证模式**：默认 `local_skip`（局域网免认证）；如设为 `always_token`，除 `/api/health` 与 `/api/auth/verify` 外的所有 API 请求均需携带 `Authorization: Bearer <token>` 头。
