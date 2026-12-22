# agy-quota

开源、零侵入、单二进制的 **Antigravity (AGY) 拼车额度透明监控与限流校准工具**（MIT 协议）。

专为「**1 个 Google One Ultra 20x 账号由 4 位熟人拼车，每人平分 5x（25%）额度**」的场景打造：把原本不透明的消耗转化为可对账的等值美元、双池进度条与真实限流容量标定。

---

## 核心特性

- **单二进制，两种模式**：同一份 Go 可执行文件（零 CGO、纯 Go SQLite、`embed.FS` 内嵌前端），既可作为团队中心服务端（`agy-quota serve`），也可作为本机采集器（`agy-quota agent`）。
- **零侵入 AGY、严格隐私脱敏**：
  - 绝不修改 Antigravity 任何配置、绝不挂代理、绝不触碰 Google 登录凭据。
  - **仅读取并上传脱敏后的计费元数据**（会话哈希 16 位 hex、步骤序号、时间戳、模型 ID、Input / Cache Read / Output Token 数，以及脱敏后的限流事件类型）。
  - **绝对不读取、不存储、不上传**任何对话正文 `content`、思维链 `thinking`、工具调用 `tool_calls`、代码路径或项目名称。
- **双池分离 + 动态改价重算**：
  - 自动区分 **Gemini 池** 与 **Claude & GPT 池**。
  - 内置社区共识默认等值单价表（USD / 1M tokens），支持精确匹配 + 最长前缀匹配；管理员可在 Web 后台热修改/新增单价，**改价后历史统计立即按新价格重算**。
- **每人一行专属 Token（人机合一）**：
  - 数据库只存 SHA-256 哈希，不存明文。
  - 网页登录与采集器上报共用同一条 Token，支持管理员新增/禁用/重置成员 Token。
- **4 个时间视图 & 5x 公平分摊进度**：
  - 支持 **5 小时滚动**、**7 天滚动**、**今日（东八区）**、**近 30 天**，按成员 `share_weight` 动态画出 **25% 均摊基准线**与个人 5x 上限进度条（绿 `<80%` / 黄 `80%-100%` / 红 `>100%`）。
- **撞限流自动 + 手动校准 20x 池子**：
  - 任意成员撞限流时点击看板顶部 **「刚刚撞限流了（校准 20x 池子）」**，或直接一键采纳采集器自动上报的 429 事件快照，用全队真实消耗自动标定 5h / 7d 池子容量基准。
- **本地离线缓存 + 个人号暂停开关**：
  - 客户端本地自带 SQLite 断点续传缓存，断网不丢数据。
  - 支持纯本地运行，并提供一键 **「暂停上报（个人号模式）」** 开关，切回个人号期间的新记录标记为跳过，恢复上报后也不会误算进拼车账本。

---

## 30 秒快速上手

### 1. 从源码编译（零前端构建依赖）

```bash
go build -o agy-quota ./cmd/agy-quota
```

或运行跨平台发布脚本一次性打包 Windows / macOS / Linux 共 5 个目标二进制到 `dist/`：

```powershell
# Windows PowerShell
.\scripts\build-release.ps1
```

```bash
# macOS / Linux
./scripts/build-release.sh
```

### 2. 启动团队服务端（1 台 VPS 或内网机）

```bash
./agy-quota serve --addr 127.0.0.1:8096 --db ./data/agy-quota.db
```

- 首次启动会自动初始化管理员账号，若未设置 `AGY_QUOTA_ADMIN_TOKEN`，会在终端**仅打印一次**随机生成的 `agy_adm_...` Token。
- 打开 `http://127.0.0.1:8096`，粘贴管理员 Token 登录，在右上角 **「管理设置」** 中为另外 3 位拼车伙伴创建成员并分发各自的一次性 `agy_mem_...` Token。

### 3. 启动成员本机采集器（Windows / macOS / Linux）

```bash
./agy-quota agent
```

- 打开本机看板 `http://127.0.0.1:17890`。
- 不填远端地址即为**纯本地模式**；填入团队服务端地址与自己的 `agy_mem_...` Token 并点击保存，即可开始每 15 秒增量同步，并在同一页面查看全队 4 人对比看板。

---

## 服务端 Docker / 1Panel 部署

仓库内置 `Dockerfile` 与 `docker-compose.yml`（默认仅绑定宿主机 `127.0.0.1:8096`，数据卷挂 `/data`，推荐在 1Panel 中通过 OpenResty/Nginx 配置 HTTPS 反向代理）：

```bash
docker compose up -d --build
docker compose logs -f agy-quota
```

首次启动日志会打印自动生成的管理员 Token；如需预设固定管理员 Token，可在 `docker-compose.yml` 中配置 `AGY_QUOTA_ADMIN_TOKEN`。

---

## 客户端默认扫描目录与开机自启

采集器会自动以**只读方式**扫描以下跨平台目录（并支持在网页配置 `extra_dirs` 追加目录）：

| 来源 | 默认扫描路径 |
| --- | --- |
| Antigravity 桌面端 | `~/.gemini/antigravity/brain/*/.system_generated/logs/transcript.jsonl` |
| Antigravity CLI | `~/.gemini/antigravity-cli/brain/*/.system_generated/logs/transcript.jsonl` |
| Orca 托管会话（Windows） | `%APPDATA%\orca\agy-sessions\*\brain\*\.system_generated\logs\transcript.jsonl` |
| Orca 托管会话（macOS） | `~/Library/Application Support/orca/agy-sessions/*/brain/*/.system_generated/logs/transcript.jsonl` |
| Orca 托管会话（Linux） | `~/.config/orca/agy-sessions/*/brain/*/.system_generated/logs/transcript.jsonl` |

### 跨平台开机自启

```bash
# 安装开机自启（Windows: schtasks 计划任务 / macOS: LaunchAgents plist / Linux: systemd --user）
agy-quota autostart install

# 查看状态
agy-quota autostart status

# 卸载开机自启
agy-quota autostart uninstall
```

---

## 如何做 20x 池子限流校准？

1. 初始部署时，系统为 **Gemini 池**（5h `$60` / 7d `$400`）和 **Claude & GPT 池**（5h `$40` / 7d `$250`）提供参考估算值，并在卡片上提示「参考估算 · 撞限流后点击校准更准」。
2. 当团队中任意成员在使用 AGY 时真正撞到限流：
   - **自动采集方式**：采集器若从 `transcript.jsonl` 扫到 `429 / RESOURCE_EXHAUSTED / quota / rate limit` 错误，会自动上报一条脱敏限流事件，看板时间线会高亮提示并给出 **「采纳为 5h 基准 / 采纳为 7d 基准」** 按钮。
   - **手动一键校准**：任意成员点击顶部 **「刚刚撞限流了（校准 20x 池子）」**，选择池子与窗口（5h 短窗或 7d 周限流），服务端会立刻抓取那一刻全队在该窗口的真实等值总消耗入库，并可一键采纳为最新 20x 容量基准。
3. 经过 1–2 次真实限流样本校准后，所有人的 5x 上限进度条即可高度贴近真实可用容量。

---

## 开源协议

本项目基于 [MIT License](./LICENSE) 开源。
