# 配置参考

运行配置来自 `.env`、`config/ai_profiles.json` 和 `config/character/*.json` 三类文件。

## 连接和运行

- `ONEBOT_WS_URL`：可选的 OneBot 11 完整 WebSocket 地址，优先于 `HOSTADD`、`WsPort`。例如 `ws://127.0.0.1:3001/`；具体路径以接入端的正向 WebSocket 配置为准。留空时继续连接 `ws://HOSTADD:WsPort/ws`。支持 `ws://`、`wss://` 和自定义路径，鉴权使用独立的 `Token`，URL 不接受用户信息、查询参数或片段。
- `HOSTADD`、`WsPort`：未设置 `ONEBOT_WS_URL` 时使用的兼容连接参数
- `ONEBOT_IMAGE_BASE_URL`：可选的 HTTP(S) 图片服务基础地址，例如 `https://bot.example.com` 或 `https://bot.example.com/images`。本地和内网图片下载前映射到该地址，保留图片路径及查询参数；公网 CDN 图片不改写。留空时使用 `ONEBOT_WS_URL` 的主机和端口，`ws` 转 `http`、`wss` 转 `https`，不继承 WS 路径；未配置完整 WS 地址时使用 `http://HOSTADD:WsPort`。该 HTTP 地址必须实际提供图片服务，只有 WS 转发并不足够。下载该图片服务上的图片时会携带 `Authorization: Bearer <Token>`；公网 CDN 图片不会携带这个 Token。
- `ONEBOT_IMAGE_ATTEMPT_TIMEOUT_MS`：单次图片下载超时，默认 `3000` 毫秒，每张最多尝试 3 次（含首次）。临时网络故障及 HTTP 408、429、5xx 可以重试，其他 HTTP 错误、非图片和超限图片直接降级。
- `ONEBOT_IMAGE_TOTAL_TIMEOUT_MS`：每次模型请求中所有图片下载、GIF 转换及重试等待的总预算，默认 `10000` 毫秒。公网 URL 和 Base64 图片也会进行格式处理，GIF 按时间采样最多 5 帧，拼成带序号和秒数的静态 PNG；转换独立上限 2 秒，具体尺寸及解码限制见 [模型与图片适配](model-adapters.md)。预算耗尽或处理失败后，未完成的图片用文字占位，继续发送其余内容。
- `ONEBOT_IMAGE_FAILURE_COOLDOWN_MS`：失败图片冷却时间，默认 `300000` 毫秒。冷却期间不重复下载，期满后恢复尝试。缓存仅在进程内保存，最多保留 2048 项；修改图片地址或下载参数后使用新的缓存键。图片地址和下载参数支持配置重载，清空专用地址可恢复 WS 地址推导。
- `HttpPort`：本项目管理服务端口，与 QQ 接入端的 HTTP 端口无关
- `Token`：OneBot access token，通过 `Authorization: Bearer ...` 发送
- `TARGETID`：机器人主要响应的目标会话
- `DATA_DIR`、`LOG_LEVEL`、`LOG_FORMAT`：数据目录及控制台日志配置；`LOG_DIR` 仅供文件日志兼容路径使用，SQLite 运行时日志保存在数据库中。
- `ONEBOT_RECONNECT_INITIAL_MS`、`ONEBOT_RECONNECT_MAX_MS`：断线重连退避范围
- `ONEBOT_HEARTBEAT_INTERVAL_MS`、`ONEBOT_READ_TIMEOUT_MS`：连接保活参数
- `ONEBOT_OFFLINE_NOTIFY_USER_ID`：可选。Heartbeat 的 `online` 或 `good` 变为 false 时，向该私聊 QQ 用户发送一次通知；恢复后再次异常会重新通知，同一异常区间不会重复发送。留空关闭。
- `ONEBOT_FORWARD_ID_FIELD`：`get_forward_msg` 的 ID 参数名，可选 `auto`、`id`、`message_id`。默认 `auto`，先按入站 `forward` 段实际携带的字段请求，失败后自动兼容另一个字段。
- `ONEBOT_FORWARD_MAX_DEPTH`：嵌套转发的最大展开层级，默认 `3`；超过层级后使用文字占位。
- `ONEBOT_FORWARD_MAX_NODES`：单条入站消息最多展开的转发节点数，默认 `100`；达到上限后保留已展开内容并添加省略提示。
- `ONEBOT_FORWARD_MAX_TEXT_CHARS`：单条消息展开后的转发文本上限，默认 `8000` 个字符；超长内容截断，图片仍受独立数量上限保护。
- `ONEBOT_FORWARD_CONCURRENCY`：最多同时执行的转发展开任务数，默认 `4`。超过并发数的任务进入内存队列等待，不会按队列长度丢弃；队列等待时间不计入任务超时。
- `ONEBOT_FORWARD_TIMEOUT_MS`：每个转发展开任务从 worker 开始执行后的总预算，默认 `10000` 毫秒。`get_forward_msg` 请求及其 ID 字段兼容重试共用该预算。

OneBot 的 WebSocket 已断开时，当前连接无法发送 QQ 私聊消息；该配置用于 WebSocket 仍存活但 heartbeat 报告账号或健康状态异常的检测。通知由独立 worker 异步发送，不阻塞事件接收循环。

展开工作与 WebSocket 事件读取解耦：接收器持续读取并派发 API 回执，转发任务由固定数量 worker 执行。即使后到的普通消息先具备处理条件，也会等待前一条转发消息完成，再按原始到达顺序进入群聊观察或私聊消息管线。群聊与私聊使用同一套展开流程；接口失败或收到接口拒绝时降级为文字占位。修改这些转发配置后，在下一次连接建立或重启时生效。

修改连接地址或 Token 后重启机器人；配置重载本身不会立即切换已经建立的 WebSocket。接入端应提供同时支持 API 与事件的 OneBot 11 正向 WebSocket，并使用数组消息格式；如有相应开关，关闭自己发送的消息和离线消息上报。

## AI 和角色

`AI_CONFIG_FILE` 指向 profile 文件，`AI_PROFILE` 选择 active profile。profile 中维护 `aiBaseUrl`、`aiModel`、`aiKey`、温度、token 上限、超时、每分钟请求上限和 `aiMaxConcurrency` 同时在途请求上限。环境变量 `AI_MAX_CONCURRENCY` 默认 `10`，旧 profile 缺少该字段时自动使用默认值；显式配置 `aiMaxConcurrency: 0` 表示不限制并发。已有 profile 中的显式值保持不变，且优先于环境变量。

- `AI_BACKGROUND_MAX_CONCURRENCY`：学习、参与判断和后台摘要共用的模型并发上限，默认 `1`，`0` 表示不单独限制；全局上限大于 1 时后台最多占满前 N−1 个名额，为回复保留至少一个。等待中的回复优先获得空闲名额，已发出的请求不会被抢占。
- `GROUP_REPLY_CONCURRENCY`：每群明确 @ / 引用回复的并发任务数，默认 `10`，`0` 不限制。全局模型并发限制与 RPM 限流仍然生效。
- `GROUP_REPLY_MERGE_WINDOW_MS`：同成员连续补充的合并窗口，默认 `1000` 毫秒；待处理任务静默满该窗口后可领取，`0` 关闭合并。已经运行的任务不改写，新的明确 @ 或窗口内补充进入该成员的下一轮。

上述三个调度配置支持通过环境文件重载。所有并发上限接受非负整数，没有程序固定的最大值。

`CHARACTER` 选择 `config/character/<name>.json`。角色文件负责身份、语气、边界和示例回复，不承担工具权限策略。

图片输入按实际调用的模型自动匹配，首先支持 DeepSeek。profile 的 `aiModelAdapters` 可按完整型号或通配模式覆盖适配器与图片开关；`ENABLE_VISION_INPUT` 仅作为未识别型号的兼容默认值。控制台“模型适配规则”可保存并热重载，具体示例与优先级见 [模型与图片适配](model-adapters.md)。

## ReAct Agent

```env
ENABLE_REACT_AGENT=true
REACT_MAX_STEPS=4
REACT_TOOL_TIMEOUT_MS=3000
REACT_ALLOW_WRITE_TOOLS=false
REACT_TRACE_MODE=basic
REACT_TOTAL_TIMEOUT_MS=600000
GROUP_DECISION_TIMEOUT_MS=120000
```

`REACT_ALLOW_WRITE_TOOLS=false` 时，记忆、好感和主动触达等写工具不会暴露给模型。开启前应先在测试会话中验证副作用。

`REACT_TOTAL_TIMEOUT_MS` 默认 10 分钟，是整轮共享预算，包含上下文准备、多次模型请求、重试和工具执行。单次模型请求超时由当前 AI profile 的 `aiTimeout` 指定（秒）；已有 profile 会覆盖 `.env` 中的 `AI_TIMEOUT`。整轮预算应为多次调用留出余量，预算耗尽仍会取消当前请求。

`GROUP_DECISION_TIMEOUT_MS` 默认 120 秒，控制群聊是否参与的判断流程。每次模型请求同时受 profile 的 `aiTimeout` 限制，以先到期的超时为准。这两个环境变量都支持通过管理后台重载配置；ReAct 新预算在重建 runtime 后用于后续轮次，进行中的轮次保留原预算。直接修改 `.env` 后重启生效。

Skills 默认从 `./config/skills` 加载，可通过 `ENABLE_SKILLS`、`SKILL_DIRS` 和 `SKILL_RESOURCE_MAX_BYTES` 调整。

## Web Tools

`ENABLE_WEB_TOOLS=false` 时不注册 `web_search` 和 `web_fetch`。启用 Tavily 或自建 SearXNG 时，请将 API key 和 endpoint 只放入本地环境变量，不要写入仓库。

## 安全边界

管理服务默认监听 `127.0.0.1`。浏览器管理后台通过后端配置的单个 `ADMIN_API_KEY` 登录，不使用用户名体系或密码哈希。这个密钥按当前设计保留为后端明文配置，只能放在服务器 `.env`、进程环境或部署平台的私有 Secret 中，不得放进 `VITE_*` 变量、前端静态文件、配置响应和日志。

```env
ADMIN_LISTEN_HOST=127.0.0.1
ADMIN_API_KEY=请替换为随机长密钥
ADMIN_CORS_ORIGINS=https://admin.example.com
ADMIN_COOKIE_SECURE=true
```

登录成功后后端签发 `admin_session` HttpOnly、SameSite=Lax Cookie，会话默认有效期 8 小时并保存在进程内存中。服务重启或 `ADMIN_API_KEY` 轮换后，已有会话失效。CLI 等兼容客户端仍可使用 `Authorization: Bearer <ADMIN_API_KEY>`，浏览器主流程不再保存 Bearer 密钥。

登录失败按客户端 IP 限流；短时间连续失败会暂时返回 `429`。管理写请求会校验 `Origin`，CORS 只允许显式配置的来源，不能配置 `*`。生产环境应通过 HTTPS 反向代理暴露管理后台，并确保实际数据库所在目录和备份目录具备所需写权限。

开发环境使用 HTTP 时可设置 `ADMIN_COOKIE_SECURE=false`；浏览器通过 HTTPS 访问时（包括 TLS 在反向代理终止）必须设置 `ADMIN_COOKIE_SECURE=true`。

## 运行时重载

管理后台更新配置后会执行一次事务式重载：系统先读取环境变量、AI profile、角色和 Skill 配置，构造候选配置并完成范围校验；全部通过后才替换运行中的配置。解析失败、校验失败、角色或 Skill 加载失败时，旧配置和旧 Skill 索引保持不变。

每次成功重载都会递增配置版本，并记录更新时间和变更作用域。作用域包括 `bot`、`model`、`skill`、`logging`、`runtime` 和 `storage`，可在管理后台配置响应的 `configVersion`、`configUpdatedAt` 和 `configReloadScopes` 字段中查看。

配置 callback 在候选配置完成校验后执行，并带有本次版本和变更作用域；callback 失败会使本次重载回滚。callback 不应执行长时间阻塞操作，也不应把密钥写入日志。

## 持久化配置与重启

```env
PERSISTENCE_BACKEND=sqlite
DATA_DIR=./data
SQLITE_PATH=./data/runtime.sqlite
SQLITE_BACKUP_DIR=./data/backups
SQLITE_BUSY_TIMEOUT_MS=5000
```

机器人运行时固定使用 SQLite，旧配置中的 file 选择在启动时升级为 sqlite。数据库路径、数据目录和超时在启动时建立活动 Store，修改这些设置需要重启；运行时尝试切换后端会拒绝重载。

运行时写入统一经过单 writer，查询使用独立只读连接池；私聊、群聊均使用这一存储边界。`/readyz` 检查实际数据库、后台写入错误和数据库目录，不再检查或创建 `LOG_DIR`。正常退出会等待业务收尾和写队列排空；`SHUTDOWN_TIMEOUT_MS` 用于 HTTP 优雅关闭等待，不能用固定睡眠替代最终提交。

启动时自动导入 DATA_DIR 中已知的旧 JSON 快照（数据库已存在的同名记录优先），保留原文件供核对，之后仅写数据库。需要显式创建新库的离线迁移仍可使用 `datactl migrate-json`。群观察、学习和人格范围由控制台设置保存到 `GROUP_CHAT_CONFIG`；跨话题冷却使用 `cooldownSeconds`，同线程短续话窗口使用 `threadFollowupWindowSeconds`。详见[群聊与人格学习](./group-chat.md)。

`SQLITE_BACKUP_DIR` 用于异步整库备份产物；普通 ZIP 导出不包含该目录。数据库路径无论在 DATA_DIR 内外，均通过独立锁保护；DATA_DIR 也有运行锁。运行中的机器人会拒绝离线迁移或恢复，最后刷盘和数据库关闭后才释放锁。

恢复使用离线 CLI，不支持运行中热替换数据库或通过上传接口直接覆盖快照。`datactl` 不读取 `.env`，应显式传入匹配的 `--data-dir`、`--sqlite-path`，文件恢复还需传入自定义 `--backup-dir`。

认证的 `/api/admin/persistence` 返回实际运行后端、schema 与查询能力，前端应据此判断可用功能；完整契约见[运维与数据查询](./operations.md)。
