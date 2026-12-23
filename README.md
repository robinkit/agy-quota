# agy-quota

开源、零侵入、单二进制的 **Antigravity (AGY) Google 家庭组拼车额度透明监控与限流校准工具**（MIT 协议）。

专为「**Google One Ultra 20x 家庭组多人各自用自己的 Google 邮箱共享同一配额池，按在车人数动态均摊额度**」的场景打造：看板统一在云端网页查看，成员本机只需放一份 **3 行 JSON 配置文件** 即可后台静默自动采集上报，**零本地端口占用、零本地网页、极低内存开销**。

---

## v0.5.0 核心特性

- **极简 3 参数纯配置文件客户端（零端口、纯后台）**：
  - 彻底移除本机 Web 服务与端口监听，客户端化身为极简、静默、零端口占用的后台采集器；团队与个人额度看板统一在云端网页查看。
  - 用户只需填写一份 3 参数 `agy-quota.json`（服务端域名 + 拼车码 + 个人 Google 邮箱），支持放在可执行文件同目录绿色即用（查找优先级：`--config` > `AGY_QUOTA_CONFIG` > 程序同目录 `agy-quota.json` > 当前目录 `agy-quota.json` > `~/.agy-quota/config.json`）。
  - 首次运行若未检测到配置文件，自动生成 3 参数模板并打印填写指引；修改配置里的邮箱、拼车码或域名后，后台自动检测变更、重新绑定并重评过滤队列，秒级生效。
  - **配置与运行态分离**：自动换取的独立设备凭据仅存放在内部状态文件 `~/.agy-quota/state.json`（权限 `0600`，绝不存拼车码明文），绝不污染用户手工编写的 3 参数配置文件；同时平滑向下兼容旧版 `config.json`。
  - **随手终端诊断与自动轮转日志**：提供 `agy-quota status` 只读排查配置、绑定、本机识别邮箱与本地同步统计；后台日志同时写入 `~/.agy-quota/agent.log` 并按单文件 5 MiB 自动轮转。
- **纯家庭组模型：「拼车码 + 个人 Google 邮箱」原生多设备合并**：
  - **拼车码**（`AGY-XXXX-XXXX-XXXX`，60 bit 熵、剔除 `0/O/1/I` 防输错）：将家庭组成员聚在同一车队看板，按在车权重动态均摊，保留车主/站长手动锁车与重设拼车码能力。
  - **个人 Google 邮箱**（同车队唯一）：同一个人在公司 Windows、家里 macOS、Linux 服务器填相同 3 参数，服务端自动为每台设备签发独立凭据并把用量合并到同一名下，互不踢下线；本机自动只统计该邮箱的调用，切到其他个人号/免费号自动跳过不上报。
- **全面安全加固 & 零侵入隐私脱敏**：
  - **仅读取并上传脱敏后的计费元数据**（会话哈希 16 位 hex、步骤序号、时间戳、模型 ID、Token 数与脱敏限流类型），绝不读取对话正文、思维链、代码路径或非目标账号邮箱。
  - **服务端防入侵**：所有密钥/拼车码/凭据数据库仅存 SHA-256 哈希并以恒定时间比对；可信代理感知的真实 IP 登录限流（15 分钟失败 5 次封禁 15 分钟）；严格 CSP / CSRF / `SameSite=Strict` + `HttpOnly` Cookie / 请求体限流 / 多车隔离 / SQLite `0600` 权限。
- **双池分离 + 动态改价重算 + 撞限流 20x 校准**：
  - 自动区分 **Gemini 池** 与 **Claude & GPT 池**，支持 **5 小时**、**7 天滚动**、**今日（东八区）**、**近 30 天** 视图与一键撞限流校准。

---

## 30 秒快速上手（队友客户端）

### 1. 下载对应平台单文件二进制

前往 [GitHub Releases](https://github.com/robinkit/agy-quota/releases/latest) 下载（Windows `amd64`、macOS `arm64`/`amd64`、Linux `amd64`/`arm64`）：

- **macOS 首次运行提示**：赋予执行权限并解除隔离属性（Apple Silicon 示例）：

```bash
chmod +x ./agy-quota-darwin-arm64 && xattr -d com.apple.quarantine ./agy-quota-darwin-arm64
```

### 2. 在程序同目录新建 `agy-quota.json`（仅 3 行！）

```json
{
  "server_url": "https://quota.ucuu.de",
  "carpool_code": "AGY-XXXX-XXXX-XXXX",
  "email": "your-email@gmail.com"
}
```

> 容错提示：`server_url` 只填裸域名（如 `quota.ucuu.de`）会自动补全 `https://`；`carpool_code` 自动去空格转大写；`email` 自动转小写。也可以直接用命令一键生成：
>
> ```bash
> ./agy-quota init --server https://quota.ucuu.de --code AGY-XXXX-XXXX-XXXX --email your-email@gmail.com
> ```

### 3. 启动后台静默采集器（并按需开启开机自启）

```bash
# 前台/后台运行采集器（零本地端口占用，日志同步写入 ~/.agy-quota/agent.log）
./agy-quota agent

# 随时只读查看配置、绑定状态、本机 AGY 登录邮箱与同步统计
./agy-quota status

# 跨平台开机自启（Windows 计划任务 / 启动目录静默 .vbs、macOS LaunchAgents、Linux systemd --user）
./agy-quota autostart install
./agy-quota autostart status
./agy-quota autostart uninstall
```

打开云端看板网页（例如 `https://quota.ucuu.de`），输入拼车码并绑定自己的 Google 邮箱，即可实时查看全队与个人配额进度！

---

## 团队服务端部署

### 直接运行单二进制

```bash
./agy-quota serve --addr 127.0.0.1:8096 --db ./data/agy-quota.db
```

- 首次启动会自动初始化 **站长口令 `AGY_QUOTA_OWNER_KEY`** 与 **默认车队拼车码 `AGY-XXXX-XXXX-XXXX`**，仅在日志打印一次。
- 首位进入车队并绑定邮箱的成员自动成为车主 `captain`；站长可从首屏底部「站长入口」登录管理多辆独立车队。

### Docker / 1Panel 非 root 加固部署

仓库内置的 `Dockerfile` 与 `docker-compose.yml` 默认落实容器最小权限加固（非 root UID `10001`、`read_only: true`、`cap_drop: [ALL]`、`no-new-privileges:true`、`mem_limit: 128m`、仅映射宿主机 `127.0.0.1:8096`）：

```bash
mkdir -p ./data && chown -R 10001:10001 ./data
docker compose up -d --build
docker compose logs -f agy-quota
```

> 若反向代理与容器通过 Docker 内网网桥互通，可在 `docker-compose.yml` 中把 `AGY_QUOTA_TRUST_PROXY` 设为 `127.0.0.1,::1,172.16.0.0/12`，以便正确提取真实客户端 IP 与 HTTPS 标志。

### 从源码打包 5 平台发布二进制

```powershell
# Windows PowerShell（打包 5 平台到 dist/）
.\scripts\build-release.ps1 -Version 0.5.0
```

```bash
# macOS / Linux
VERSION=0.5.0 ./scripts/build-release.sh
```

---

## 客户端默认只读扫描目录

采集器以**只读方式**扫描以下跨平台目录（如需追加目录，可在 `agy-quota.json` 中可选添加 `"extra_dirs": ["/path/to/dir"]`）：

| 来源 | 默认扫描路径 |
| --- | --- |
| Antigravity 桌面端 | `~/.gemini/antigravity/brain/*/.system_generated/logs/transcript.jsonl` |
| Antigravity CLI | `~/.gemini/antigravity-cli/brain/*/.system_generated/logs/transcript.jsonl` |
| Orca 托管会话（Windows） | `%APPDATA%\orca\agy-sessions\*\brain\*\.system_generated\logs\transcript.jsonl` |
| Orca 托管会话（macOS） | `~/Library/Application Support/orca/agy-sessions/*/brain/*/.system_generated/logs/transcript.jsonl` |
| Orca 托管会话（Linux） | `~/.config/orca/agy-sessions/*/brain/*/.system_generated/logs/transcript.jsonl` |

---

## 开源协议

本项目基于 [MIT License](./LICENSE) 开源。
