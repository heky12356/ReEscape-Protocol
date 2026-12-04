# 快速开始

使用容器部署可直接阅读 [Docker 与 Compose 部署](./docker.md)，宿主机无需安装 Go 和 Node.js。下面介绍本地开发方式。

## 环境要求

- Go `1.23.6` 或更高版本
- Node.js `20.19` 或更高版本（公开文档构建使用 VitePress 2）
- 可用的 OneBot WebSocket 服务端
- 一个 OpenAI-compatible AI 接口

## 初始化配置

```powershell
Copy-Item .env.example .env
Copy-Item config\ai_profiles.example.json config\ai_profiles.json
```

至少确认 `HOSTADD`、`WsPort`、`HttpPort`、`Token` 和 `TARGETID`。生产环境应设置随机的 `ADMIN_API_KEY`，并将管理后台限制在可信来源：

```env
ADMIN_LISTEN_HOST=127.0.0.1
ADMIN_API_KEY=请替换为随机长密钥
ADMIN_CORS_ORIGINS=https://admin.example.com
ADMIN_COOKIE_SECURE=true
```

`ADMIN_API_KEY` 是后端明文配置，只用于登录校验；它不会进入前端构建产物或浏览器存储。浏览器登录成功后使用有效期 8 小时的 HttpOnly 会话 Cookie，后端重启后需要重新登录。开发环境没有 HTTPS 时可使用 `ADMIN_COOKIE_SECURE=false`，并把 `ADMIN_CORS_ORIGINS` 改成实际前端地址。

不要提交 `.env`、`config/ai_profiles.json` 或任何真实 API key。

## 安装和启动

```powershell
go mod download
Set-Location web
npm ci
npm run build
Set-Location ..
go run ./cmd/bot
```

默认管理后台地址为 `http://127.0.0.1:8088`。启动后可检查 `/healthz`、`/readyz` 和 `/metrics`。

生产环境建议通过 HTTPS 反向代理暴露管理后台，Go 服务只监听 `127.0.0.1:8088`。完整 Nginx 配置见[管理后台部署](./security.md#管理后台部署)，包含事件 WebSocket Upgrade、日志 SSE 和 ZIP 上传大小设置。

生产 CORS 只配置 `https://admin.example.com` 这类明确来源，不要使用 `*`。防火墙也不应直接开放后端 `8088`。

## 开发前端

```powershell
Set-Location web
npm run dev
```

前端开发服务器默认运行在 `http://localhost:5173`，并将 `/api` 请求代理到后端管理服务。

## 查询与数据运维

登录后，“会话与状态”提供 SQLite 状态和聊天分页，“事件诊断”提供两种后端的实时事件与断线补发。“数据运维”提供 SQLite 整库导出、旧 ZIP 上传预检查和持久化任务记录。控制台 AI 配置页可添加群号、配置后台学习和自主参与；会话页可查看摘要、完整历史和 LLM 请求 JSON。预检查完成不表示已恢复，实际恢复需要停止机器人后使用 datactl；操作和保留策略见[运维与数据查询](./operations.md)。
