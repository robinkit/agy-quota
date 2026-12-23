# agy-quota

开源的 **Antigravity (AGY) 家庭组 20x 拼车额度透明监控与共享池自动校准工具**（MIT 协议）。

> **单一开源仓库，三种安装方式任选，全员统一只需 3 个参数**（服务域名、拼车码、自己邮箱）。

---

## 核心特性（v0.5.1）

- **三合一单仓库**：一个仓库同时提供 **独立 Go 单二进制**（服务端 + 无头采集器）、**Orca 右侧栏插件** 与 **Magpie 页面插件**，三端共用同一套协议、3 参数语义与严格隐私脱敏规则。
- **官方 `agy usage --json` 共享池实时校准**：Google One Ultra 20x 家庭组所有成员共享同一个池子。任意客户端每 5 分钟以纯只读、短超时方式尝试执行 `agy usage --json`（并严格校验本机活跃 AGY CLI 邮箱与绑定邮箱一致，防止切换私人小号时污染拼车池），将官方真实剩余百分比与精确重置时间同步至服务端。
- **双池独立展示「官方参考额度 + 实时计算额度」**：
  - **Gemini 池**：默认官方参考额度 `5h = $600` / `7d = $2,400`；
  - **Claude & GPT 池**：默认官方参考额度 `5h = $25` / `7d = $50`；
  - 两池各自独立展示 **官方真实剩余百分比与重置时间**、**官方参考额度**（站长可自定义）与 **实时计算额度**（`当前官方周期内全车已上报总和 ÷ 官方已用%`，当官方已用 ≥ 1% 时自动反推）。若实测计算额度明显低于官方参考额度，一眼就能排查是否有队友尚未接入客户端。
- **极简网页交互**：打开云端网页只需输入 **拼车码** 即可直看全队汇总与所有成员卡片；在顶栏 **「我的身份」** 下拉框点选自己的邮箱即可高亮本人卡片、修改显示昵称备注或发起限流校准（Cookie `HttpOnly + SameSite=Lax` 持久记忆，刷新不丢失）。
- **零正文泄露 & 严格权限隔离**：仅提取脱敏 `session_hash`（`SHA-256(conversation_id)` 前 16 位小写十六进制）、`step_index`、模型名与 Token 计数，绝不读取对话正文、代码路径或任何 OAuth 凭据；建车、锁车、重设拼车码、管理成员/费率/参考额度严格受 `AGY_QUOTA_OWNER_KEY` 站长口令保护。

---

## 一、三种客户端安装方式（统一 3 参数）

所有客户端统一只需填写 **3 个参数**：

| 参数 | 说明 | 示例 |
| :--- | :--- | :--- |
| **服务域名** (`server_url` / `serverUrl`) | 拼车服务端地址（填裸域名自动补全 `https://`） | `quota.example.com` |
| **拼车码** (`carpool_code` / `carpoolCode`) | 站长发放的车队拼车码（自动去空格转大写） | `AGY-XXXX-XXXX-XXXX` |
| **自己邮箱** (`email`) | 你在 Google 家庭组里的邮箱（自动转小写，用于身份合并与本地严格过滤） | `alice@gmail.com` |

> 同一个邮箱在多台电脑（如公司机 + 家用机 + 笔记本）安装客户端，服务端会自动合并到同一名成员卡片下，互不踢号。

### 方式 1：独立 Go 单二进制（无头后台，零本地端口）

从 [GitHub Releases](https://github.com/robinkit/agy-quota/releases) 下载对应平台单文件可执行程序（Windows / macOS arm64 & amd64 / Linux amd64 & arm64），在同目录新建 `agy-quota.json`：

```json
{
  "server_url": "https://quota.example.com",
  "carpool_code": "AGY-XXXX-XXXX-XXXX",
  "email": "alice@gmail.com"
}
```

或使用命令一键生成并启动：

```bash
./agy-quota init --server https://quota.example.com --code AGY-XXXX-XXXX-XXXX --email alice@gmail.com
./agy-quota agent
```

常用运维命令：

```bash
./agy-quota status              # 只读查看绑定状态、本机识别邮箱与本地同步计数
./agy-quota autostart install   # 安装跨平台开机自启（Windows / macOS / Linux）
./agy-quota autostart status    # 查看开机自启状态
./agy-quota --version           # 查看版本号
```

### 方式 2：Orca 插件（右侧栏实时看板 + 后台常驻采集）

如果你使用 Orca IDE，一条命令即可直接从本仓库安装：

```bash
orca plugin install robinkit/agy-quota
```

在 Orca 右侧栏打开 **AGY Quota** 面板（或在 Orca 插件设置中）填入 3 个参数即可自动上车并持续静默上报。

### 方式 3：Magpie 插件（托盘常驻采集 + 内嵌全队看板）

如果你使用 Magpie，一条命令即可直接从本仓库安装：

```bash
magpie plugin add github:robinkit/agy-quota
```

在 Magpie 打开 **AGY 拼车额度** 页面（或通过 `magpie plugin options agy-quota`）填入 3 个参数即可无感上车。

---

## 二、云端看板使用流程

1. 浏览器打开你的拼车看板网址（例如 `https://quota.example.com`）。
2. 首屏输入 **拼车码**，直接进入车队总览页查看全队消耗、双池官方剩余水位与全部成员卡片。
3. 在页面顶栏 **「我的身份」** 下拉框中点选自己的邮箱：
   - 浏览器通过 `HttpOnly + SameSite=Lax` Cookie 持久记住你的身份，刷新不丢失；
   - 本人成员卡片将高亮显示「我」徽标，支持随时修改显示昵称备注或记录撞限流校准；
   - 切回「仅查看全队（未选身份）」即可清除选中身份。
4. **站长管理**：点击首屏底部的「站长入口」，使用服务端 `AGY_QUOTA_OWNER_KEY` 登录后可建新车队、锁车/解锁、重设拼车码、管理成员、自定义模型单价与两池官方参考额度。

---

## 三、共享池自动校准原理

1. **低频只读采集**：三端客户端每 5 分钟（及首次同步时）尝试以 10 秒超时执行只读命令 `agy usage --json`，绝不触碰任何凭据文件；若本机未安装 `agy` CLI 或命令超时/失败则静默跳过，不影响正常 Token 日志扫描。
2. **严格防串号保护**：客户端仅在从本机 AGY CLI 明文日志中确认当前活跃 CLI 账号邮箱与用户配置的 `email` 一致时，才附带上报官方白名单快照（`gemini-weekly` / `gemini-5h` / `3p-weekly` / `3p-5h`）。若检测不到 CLI 邮箱或切换到了私人小号，则自动不上报快照。
3. **周期精确对齐 & 自动反推**：
   - 服务端按 `(carpool_id, bucket_id)` 持久化最新官方快照，并自动丢弃 `observed_at` 早于库内记录的离线旧包。
   - 当官方快照新鲜（24 小时内且 `reset_time` 未过期）时，周池窗口自动对齐 `[reset_time - 7d, reset_time]`，5 小时池自动对齐 `[reset_time - 5h, reset_time]`。
   - 当官方已消耗 `≥ 1%` 且本周期全车已上报等效美元 `> 0` 时，服务端实时反推 `实时计算额度 = 全车已上报等效美元 ÷ 官方已用比例`，与「官方参考额度」并列呈现。
   - 若尚未收到任何队友的官方快照，自动优雅回落至静态参考额度并提示安装 `agy` CLI 即可开启实时校准。

---

## 四、服务端部署（Docker Compose）

```yaml
services:
  agy-quota:
    build: .
    container_name: agy-quota
    restart: unless-stopped
    ports:
      - "127.0.0.1:8096:8096"
    environment:
      - AGY_QUOTA_ADDR=0.0.0.0:8096
      - AGY_QUOTA_DB=/data/agy-quota.db
      - AGY_QUOTA_OWNER_KEY=请替换为高熵随机站长口令
      - AGY_QUOTA_TRUST_PROXY=127.0.0.1,::1,172.16.0.0/12
    volumes:
      - ./data:/data
```

启动并查看首次自动生成的默认车队拼车码：

```bash
docker compose up -d --build
docker compose logs -f agy-quota
```

> 建议通过 Nginx / Caddy / Cloudflare Tunnel 等反向代理提供 HTTPS 访问。服务端默认对 HTML 与静态资源返回 `Cache-Control: no-store, no-cache, must-revalidate` 与严格 CSP（`script-src 'self'`）、`X-Frame-Options: DENY`、`X-Content-Type-Options: nosniff`。

---

## 五、仓库结构与本地开发

```text
agy-quota/
├── cmd/agy-quota/         # Go 单二进制入口（serve / agent / init / status / autostart）
├── internal/              # Go 服务端、采集器、日志扫描、官方配额解析、SQLite 存储与单价表
├── web/static/            # 服务端内嵌 Web 看板（零外部 CDN）
├── orca-plugin.json       # Orca 插件清单（指向 plugins/orca/）
├── plugins/orca/          # Orca 右侧栏插件源码与测试（TypeScript）
├── package.json           # Magpie 插件清单（指向 plugins/magpie/）
├── plugins/magpie/        # Magpie 页面插件源码、静态页与测试（Node ESM）
└── scripts/               # 五平台无 CGO 发布构建脚本
```

### 运行全套测试与校验

```bash
# Go 服务端与采集器
go vet ./...
go test -count=1 ./...

# Magpie 插件
node --test plugins/magpie/test/*.test.mjs

# Orca 插件
orca plugin test .
orca plugin validate .
orca plugin check .
orca plugin release-entry . --json
```

### 构建五平台发布二进制

```powershell
# Windows PowerShell
.\scripts\build-release.ps1 -Version 0.5.1
```

---

## License

[MIT](./LICENSE)
