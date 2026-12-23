# agy-quota

开源、零侵入、单二进制的 **Antigravity (AGY) 拼车额度透明监控与限流校准工具**（MIT 协议）。

专为「**1 个 Google One Ultra 20x 账号由多人熟人自由拼车，按在车人数动态均摊额度**」的场景打造：输入高熵拼车码一键上车、不限人数自由加入、进主页一步绑定拼车 Google 邮箱、多车完全隔离、双池进度条与真实限流容量标定。

---

## v0.3.1 核心特性

- **拼车码一键上车（不限人数自由拼车，多车完全隔离）**：
  - 首次启动自动生成高熵站长口令 `AGY_QUOTA_OWNER_KEY`（`agy_own_...`）与默认拼车车队的高熵拼车码（`AGY-XXXX-XXXX-XXXX`，60 bit 熵、剔除 `0/O/1/I` 防输错），**仅打印一次、数据库仅存 SHA-256 哈希**。
  - 网站打开即「输入拼车码上车」：首次上车填昵称即可加入车队（首位自动成为车主 `captain`）并获发独立设备 Token（`agy_dev_...`）；**几人车均可自由上车**（2 人各 50%、4 人各 25%、5 人各 20% 按在车权重实时动态均摊），不再自动满员锁车；车主/站长可随时手动锁车作为安全兜底；老队友换手机/电脑可直接「以队友身份只读进入看板」，不占新名额。
  - **仅站长（Owner）可创建新车队**，不同车队的成员、用量、限流、单价与池容量按 `carpool_id` 严格隔离；服务端 `v0.3.1` 与已发布的 `v0.3.0` 客户端完全兼容。
- **进主页醒目引导绑定拼车 Google 邮箱**：
  - 车队未绑定 `bound_accounts` 时，进入主页顶部即展示不可忽略的醒目引导横幅，车主/站长可直接内嵌输入拼车 Google 邮箱并开启严格模式一键保存；保存后所有在线队友的采集器 15 秒内自动同步，仅统计绑定账号并自动跳过本机其他个人账号。
- **单二进制，两种模式，零侵入隐私脱敏**：
  - 同一份 Go 可执行文件（零 CGO、纯 Go SQLite、`embed.FS` 内嵌前端），既可运行团队中心服务端（`agy-quota serve`），也可运行本机采集器（`agy-quota agent`）。
  - **仅读取并上传脱敏后的计费元数据**（会话哈希 16 位 hex、步骤序号、时间戳、模型 ID、Token 数与脱敏限流类型），绝不读取对话正文、思维链、代码路径或非拼车私人邮箱。
- **全面安全防入侵加固**：
  - **零明文落库 + 恒定时间比对**：拼车码、站长口令、设备 Token 与会话 Cookie 均使用 `crypto/rand` 生成，数据库仅存 SHA-256 哈希并以 `crypto/subtle.ConstantTimeCompare` 校验；本地采集器仅存独立 `agy_dev_...` 设备 Token，绝不落盘拼车码明文。
  - **可信代理感知的真实 IP 限流**：通过 `AGY_QUOTA_TRUST_PROXY`（默认 `127.0.0.1,::1`）防御伪造 `X-Forwarded-For` / `X-Real-IP` / `CF-Connecting-IP`；试拼车码/登录 15 分钟内失败 5 次自动封禁该 IP 15 分钟（`429` + `Retry-After`），并叠加全局突发限流与内存定期清理。
  - **严格安全头 + CSRF + 权限隔离 + 防 DoS**：全站启用无内联脚本的严格 `Content-Security-Policy`、`X-Frame-Options: DENY`、`X-Content-Type-Options: nosniff`、`Referrer-Policy: no-referrer`、`Permissions-Policy`；Session Cookie 强制 `HttpOnly` + `SameSite=Strict` + HTTPS 自动 `Secure`；所有 Cookie 写请求校验同源 `Origin/Referer` 与 `X-Requested-With: agy-quota`；HTTP 请求体限流（普通 JSON ≤ 64 KiB、上报 ≤ 1 MiB 且单批 ≤ 500 条）与完整服务端超时；SQLite 文件权限 `0600`。
- **双池分离 + 动态改价重算 + 撞限流 20x 校准**：
  - 自动区分 **Gemini 池** 与 **Claude & GPT 池**，支持 **5 小时**、**7 天滚动**、**今日（东八区）**、**近 30 天** 视图与 **动态均摊基准线**；支持自动 429 采集与一键撞限流校准。

---

## 30 秒快速上手

### 1. 下载预编译二进制（推荐）或从源码编译

前往 [GitHub Releases](https://github.com/robinkit/agy-quota/releases/latest) 下载对应平台的单文件二进制（Windows `amd64`、macOS `arm64`/`amd64`、Linux `amd64`/`arm64`）：

- **macOS 首次运行提示**：首次运行前赋予执行权限并解除隔离属性（Apple Silicon 示例）：

```bash
chmod +x ./agy-quota-darwin-arm64 && xattr -d com.apple.quarantine ./agy-quota-darwin-arm64
```

从源码编译或打包 5 平台发布包：

```powershell
# Windows PowerShell（打包 5 平台到 dist/）
.\scripts\build-release.ps1 -Version 0.3.1
```

```bash
# macOS / Linux
VERSION=0.3.1 ./scripts/build-release.sh
```

### 2. 启动团队服务端（1 台 VPS 或内网机）

```bash
./agy-quota serve --addr 127.0.0.1:8096 --db ./data/agy-quota.db
```

- 首次启动会自动初始化 **站长口令 `AGY_QUOTA_OWNER_KEY`** 与 **默认车队拼车码 `AGY-XXXX-XXXX-XXXX`**，并仅在日志中打印一次。
- 将拼车码发给同车队友（不限人数）：
  1. 首位在网页端输入拼车码并填写昵称上车的队友自动成为 **车主（`captain`）**，进入主页后在顶部醒目横幅一步绑定车队共用的 Google One Ultra 邮箱即可开始记账。
  2. 站长随时可点首屏底部「站长入口」用站长口令登录，创建多辆独立车队、切换查看、手动锁车、重设拼车码或重置队友设备 Token。

### 3. 启动成员本机采集器（拼车码一键上车）

```bash
./agy-quota agent
```

- 打开本机看板 `http://127.0.0.1:17890`。
- 在右侧 **「拼车码一键上车」** 填写服务端地址、拼车码与自己的昵称，点击 **「一键上车」** 即可自动占座并获取专属 `agy_dev_...` 设备 Token 持久化保存到 `~/.agy-quota/config.json`（本地不存拼车码明文，自动同步车队绑定的拼车 Google 邮箱）。
- 换电脑或车主重置 Token 后，可在折叠的「高级」入口直接粘贴新的 `agy_dev_...` 设备 Token。

---

## 服务端 Docker / 1Panel 非 root 加固部署

仓库内置的 `Dockerfile` 与 `docker-compose.yml` 已默认落实容器最小权限加固：

- **非 root 用户运行**：镜像内建 UID `10001` 的 `agy` 用户运行服务。
- **容器安全参数**：`read_only: true`、`tmpfs: [/tmp]`、`cap_drop: [ALL]`、`security_opt: [no-new-privileges:true]`、`mem_limit: 128m`。
- **仅监听回环地址**：端口仅映射至宿主机 `127.0.0.1:8096`，推荐由 1Panel OpenResty/Nginx 统一提供 HTTPS 反向代理。

首次启动前确保挂载目录归属 UID `10001`：

```bash
mkdir -p ./data && chown -R 10001:10001 ./data
docker compose up -d --build
docker compose logs -f agy-quota
```

> 若反向代理与容器通过 Docker 内网网桥互通，可在 `docker-compose.yml` 中把 `AGY_QUOTA_TRUST_PROXY` 设为 `127.0.0.1,::1,172.16.0.0/12`，以便正确提取真实客户端 IP 与 HTTPS 标志。

---

## 客户端默认扫描目录与开机自启

采集器以**只读方式**扫描以下跨平台目录（支持在网页配置 `extra_dirs` 追加）：

| 来源 | 默认扫描路径 |
| --- | --- |
| Antigravity 桌面端 | `~/.gemini/antigravity/brain/*/.system_generated/logs/transcript.jsonl` |
| Antigravity CLI | `~/.gemini/antigravity-cli/brain/*/.system_generated/logs/transcript.jsonl` |
| Orca 托管会话（Windows） | `%APPDATA%\orca\agy-sessions\*\brain\*\.system_generated\logs\transcript.jsonl` |
| Orca 托管会话（macOS） | `~/Library/Application Support/orca/agy-sessions/*/brain/*/.system_generated/logs/transcript.jsonl` |
| Orca 托管会话（Linux） | `~/.config/orca/agy-sessions/*/brain/*/.system_generated/logs/transcript.jsonl` |

```bash
# 跨平台开机自启（Windows schtasks / macOS LaunchAgents / Linux systemd --user）
agy-quota autostart install
agy-quota autostart status
agy-quota autostart uninstall
```

---

## 开源协议

本项目基于 [MIT License](./LICENSE) 开源。
