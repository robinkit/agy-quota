# agy-quota

开源、零侵入、单二进制的 **Antigravity (AGY) Google 家庭组拼车额度透明监控与限流校准工具**（MIT 协议）。

专为「**Google One Ultra 20x 家庭组多人各自用自己的 Google 邮箱共享同一配额池，按在车人数动态均摊额度**」的场景打造：输入高熵拼车码进入车队主页、绑定自己的 Google 邮箱即可认领身份与多设备自动合并统计、本机采集器自动仅统计该邮箱用量、双池进度条与真实限流容量标定。

---

## v0.4.0 核心特性

- **纯家庭组极简模型：「拼车码 + 个人 Google 邮箱」一身两用，告别手动复制 Token**：
  - **拼车码**（`AGY-XXXX-XXXX-XXXX`，60 bit 熵、剔除 `0/O/1/I` 防输错）：把同一个 Google 家庭组的所有成员聚在同一个车队看板里（不限人数、按在车权重实时动态均摊，保留站长/车主手动锁车安全防线）；首次启动自动生成高熵站长口令 `AGY_QUOTA_OWNER_KEY` 与默认车队拼车码，**仅打印一次、数据库仅存 SHA-256 哈希**。
  - **成员自己的 Google 邮箱**（`members.email`，同车队唯一）：
    1. **唯一身份 + 原生多设备合并**：同一个人在公司 Win、家里 Mac、Linux 服务器只需填「同一个拼车码 + 自己的 Google 邮箱」，服务端通过 `member_tokens` 为每台设备静默签发独立设备凭据（**绝不踢掉已有设备，也无需用户手动复制任何 `agy_dev_...` Token**），多台电脑用量自动合并到同一名下并天然幂等去重。
    2. **本机自动只统计这个邮箱**：本机采集器自动以自己的绑定邮箱作为过滤白名单（默认开启严格过滤模式），切到其他个人号/免费号自动跳过不上报，绝不泄露其他账号邮箱。
  - **昵称改为网页可选备注**：未填时默认取邮箱 `@` 前缀，成员在网页看板上随时可点「修改昵称备注」，修改备注完全不影响邮箱身份、多设备归属与历史额度统计。
  - **无损兼容迁移**：启动自动迁移 `members.email` 与 `member_tokens` 表，向下兼容既有单设备 `members.device_token_hash` 存量数据；管理后台禁用/移出成员或吊销设备时，同步清空该成员名下全部设备 Token 并轮换主凭据，确保所有设备立刻失效。
- **单二进制，两种模式，零侵入隐私脱敏**：
  - 同一份 Go 可执行文件（零 CGO、纯 Go SQLite、`embed.FS` 内嵌前端），既可运行团队中心服务端（`agy-quota serve`），也可运行本机采集器（`agy-quota agent`）。
  - **仅读取并上传脱敏后的计费元数据**（会话哈希 16 位 hex、步骤序号、时间戳、模型 ID、Token 数与脱敏限流类型），绝不读取对话正文、思维链、代码路径或非目标账号邮箱。
- **全面安全防入侵加固**：
  - **零明文落库 + 恒定时间比对**：拼车码、站长口令、设备凭据与会话 Cookie 均使用 `crypto/rand` 生成，数据库仅存 SHA-256 哈希并以 `crypto/subtle.ConstantTimeCompare` 校验；本地采集器仅保存独立设备 Token，绝不落盘拼车码明文。
  - **可信代理感知的真实 IP 限流**：通过 `AGY_QUOTA_TRUST_PROXY`（默认 `127.0.0.1,::1`）防御伪造 `X-Forwarded-For` / `X-Real-IP` / `CF-Connecting-IP`；试拼车码/登录 15 分钟内失败 5 次自动封禁该 IP 15 分钟（`429` + `Retry-After`）。
  - **严格安全头 + CSRF + 多车严格隔离 + 防 DoS**：全站启用无内联脚本的严格 `Content-Security-Policy`（`script-src 'self'`）、`X-Frame-Options: DENY`、`X-Content-Type-Options: nosniff`、`Referrer-Policy: no-referrer`、`Permissions-Policy`；Session Cookie 强制 `HttpOnly` + `SameSite=Strict` + HTTPS 自动 `Secure`；所有 Cookie 写请求校验同源 `Origin/Referer` 与 `X-Requested-With: agy-quota`；HTTP 请求体限流（普通 JSON ≤ 64 KiB、上报 ≤ 1 MiB 且单批 ≤ 500 条）；**仅站长口令可创建新车队**，不同车队按 `carpool_id` 严格隔离；SQLite 文件权限 `0600`。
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
.\scripts\build-release.ps1 -Version 0.4.0
```

```bash
# macOS / Linux
VERSION=0.4.0 ./scripts/build-release.sh
```

### 2. 启动团队服务端（1 台 VPS 或内网机）

```bash
./agy-quota serve --addr 127.0.0.1:8096 --db ./data/agy-quota.db
```

- 首次启动会自动初始化 **站长口令 `AGY_QUOTA_OWNER_KEY`** 与 **默认车队拼车码 `AGY-XXXX-XXXX-XXXX`**，并仅在日志中打印一次。
- 将拼车码发给 Google 家庭组成员（不限人数）：
  1. 打开网站首屏输入拼车码进入车队主页，在页面顶部输入**自己的家庭组 Google 邮箱**（及可选显示昵称备注）即可一键绑定身份（首位绑定的成员自动成为车主 `captain`；老成员输入同一个邮箱自动回到自己视角，不会重复建人）。
  2. 进入后可在顶部或自己的成员卡片随时点击 **「修改昵称备注」**，不影响邮箱身份与历史额度。
  3. 站长随时可点首屏底部「站长入口」用站长口令登录，创建多辆独立车队、切换查看、调整严格过滤模式、手动锁车、重设拼车码或吊销成员全部设备凭据。

### 3. 启动成员本机采集器（拼车码 + 邮箱一键上车）

```bash
./agy-quota agent
```

- 打开本机看板 `http://127.0.0.1:17890`。
- 在右侧 **「拼车码一键上车」** 填写 **服务端地址 + 拼车码 + 我的 Google 邮箱**（外加可选备注昵称），点击 **「一键上车」**：
  - 采集器会自动获取独立设备凭据持久化至 `~/.agy-quota/config.json`（本地不存拼车码明文）；
  - 自动仅统计本机 AGY 登录为该邮箱的调用，切到其他个人号自动跳过不上报；
  - 在公司、家里等多台电脑填相同的拼车码和邮箱，用量会自动合并到同一名下且互不踢下线。
- 纯本地离线模式或紧急手动填入设备凭据，可展开折叠的「高级：手动输入设备 Token / 扫描目录与本地覆盖」。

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
