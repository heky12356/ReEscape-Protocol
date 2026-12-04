# 架构概览

消息主链路如下：

```text
OneBot event
  -> internal/app receiver
  -> inbound aggregate / dedupe / filter / normalize
  -> state + memory + prompt sections
  -> internal/agent ReAct runtime
  -> internal/tools registry / executor
  -> internal/connect outbound send
```

## 主要模块

- `internal/app`：应用装配、生命周期和连接监督
- `internal/connect`：OneBot WebSocket/API 连接与发送
- `internal/inbound`：消息聚合、去重、过滤和标准化
- `internal/agent`：ReAct 循环、上下文、预算、trace 和结果归一
- `internal/llmcontent`：统一文字和图片引用；`internal/modeladapter`：按实际模型和覆盖规则构造请求，在 `internal/llm` 的请求审计与 provider 调用之前执行。
- `internal/tools`：工具注册、schema、执行和权限策略
- `internal/state`、`internal/memory`：会话状态、对话历史和长期记忆
- `internal/config`：环境变量、AI profile、角色和 prompt 组合
- `internal/admin`：配置、日志、健康检查和指标接口
- `web`：管理后台前端

SQLite 的 `snapshots` 保留 Manager 的完整状态快照；Session/Intent/OpenLoop 与聊天消息是派生读模型，Delivery 来源于事实事件。schema 6 继续使用 `conversation_messages` 按会话与序号索引，消息分页独立于完整 Session payload；`conversation_revisions` 记录单个会话聊天内容版本。重复保存不重复消息，删除会话会清理派生聊天。

运行时使用一个 writer goroutine、独立的单连接写库句柄和最多 4 个连接的只读池。`Persistence.Database()` 只允许查询；消息、事件、请求审计、产物、管理任务和快照通过 `Write` / `ExecWrite` 提交。writer 队列默认容纳 256 项，待处理数据按 32 MiB 预算背压；单个超大任务独占该预算。所有连接在创建时配置 busy timeout 与外键，读连接额外设置只读限制。

私聊入站历史、轮次结束后的历史、群消息与游标、事件及其派生 Delivery、模型审计和工具产物等待实际提交后返回。普通运行日志入队后异步写库；记忆等普通状态先在内存更新，按 2 秒窗口合并快照，失败后继续重试。同一 Manager 的快照生成与提交串行化，避免旧快照覆盖新状态。正常退出按“取消并等待业务和管理请求 → 等待事件观察钩子 → 最终快照 → 排空 writer → 关闭数据库并释放锁”执行；刷盘失败向上返回，进程以失败状态退出。强制结束或断电仍可能丢失未提交的内存更新。

WebUI 的“会话与状态”先读取活动 Persistence 能力，再查询分类列表、概要、详情和消息页；请求切换与卸载会取消旧查询，401 接入现有登录失效流程。聊天只展示已保存的 user/assistant 事实，默认不加载远端附件或展开原始 payload。file 后端提供明确的能力提示，继续使用原持久化方式。

“数据运维”连接同一活动实例的 TransferManager，统一列出导出、上传预检查和 SQLite 备份任务。Manager 串行保留一个工作槽，后台任务有阶段、结果报告、取消与临时文件清理；任务记录保存在 SQLite，列表最多加载 100 条，成功产物按部署策略保留。浏览器只保存已知 Job ID，轮询不会重复创建任务，大文件交由浏览器下载。在线恢复入口明确拒绝覆盖，实际恢复仍由独立 datactl 在停机后持锁执行。

ReAct Runtime 是消息处理的唯一主链路。关闭 `ENABLE_REACT_AGENT` 时，系统会明确报告运行时不可用，不会静默回退到旧 handler 路径。

## 新消息与回复更新

目标用户的有效消息在进入聚合前按会话去重并分配递增版本号，同时取消旧轮的生成和未发送片段。聚合窗口只决定何时开始下一次生成；正在生成的请求不会原地追加消息，而是取消后使用最新上下文重新请求。已记录的用户消息保留一次，旧模型请求延迟返回时，其结果会被丢弃。

同一会话的新消息登记与最终 WebSocket 写出通过会话锁排序。发送队列中的消息仍可取消，出队写出前会检查 context 和版本；成功写出给 OneBot 即视为客户已收到。新消息不会抹掉已写出的片段，只会取消剩余片段。OneBot 回执用于记录消息 ID 和明确的失败；回执缺失不撤销成功写出，也不自动重发该片段。

处理器同步完成入站登记、revision 分配、完整用户历史追加和固定的接收顺序，再启动模型 generation。不同私聊 session 可以同时生成；私聊新消息取消同 session 的旧 generation。群聊明确 @ 使用持久化成员队列，同群不同成员共享 session 但使用独立历史与摘要快照并发生成，同成员串行，短时间补充合并；完成后仅在投递阶段使用群级锁。后台摘要独立执行，通过版本和前缀检查提交。即使供应商忽略取消并在之后返回旧结果，revision、会话锁和 `WriteUserReply` 提交门禁也会阻止旧回复进入历史或发送。AI 上游请求另受 `AI_MAX_CONCURRENCY` 优先调度器和 RPM 桶共同限制，0 表示不限制模型并发；后台任务有独立上限并为回复保留容量。

处理器按版本结束用户轮次，旧轮结束不会清除后续消息的 pending 标记。被新消息取代的生成记录为 `user_turn_superseded`，不作为模型故障处理。

## 事件与扩展 Hook

`internal/eventlog` 保存事实事件，并通过统一关联字段连接一次请求的各个阶段：

- `request_id`、`turn_id`、`session_id`：请求和会话上下文
- `intent_id`、`delivery_id`：主动任务和真实投递结果
- `tool_name`、`tool_call_id`、`tool_provider`、`tool_origin`、`tool_version`、`provider`、`model`：工具及模型来源

旧事件中的 `tool` 字段仍可读取，新事件同时写入 `tool_name`。投递关联字段位于事件顶层，`data` 只保留业务细节。

事件存储和扩展通知通过 `HookedStore` 分层：blocking Hook 在事实写入前串行执行，可以返回错误阻止写入；observe Hook 在写入成功后异步执行，超时、错误和 panic 会被隔离，不会改变事实日志。

HTTP 历史与事件 WebSocket 共用 `ReplayStore`：file 在锁内、SQLite 在读取事务内确定窗口、事件和扫描检查点，再统一应用关联筛选。筛选不阻塞 cursor 前进，事件批完成后发送 checkpoint；下一次连接从最后应用的 cursor 继续。服务实例 ID、保留窗口 gap 和 cursor reset 明确区分历史缺失与正常序号空洞。

WebUI 事件页先建立近期基线，再接流；客户端按精确字符串 cursor 去重，列表最多保留 500 条。暂停、切换筛选、卸载会清理连接与定时器，重连前再次验证 HTTP 认证，已打开的 WS 也会重新检查会话有效性。事件读取不会执行投递、工具或恢复操作。

观测指标通过 Prometheus 文本接口暴露。工具指标包含 `tool`、`provider`、`origin` 和结果标签，并记录调用次数与耗时；AI 指标按请求类型和模型记录成功/失败与耗时；Delivery 指标记录投递状态、主动触达维度和每个消息单元的结果。

模型调用经过 `internal/llm` 的 ModelTask、Provider 和 Orchestrator 边界。Agent 使用 `reply` 任务生成回复，请求前的阈值压缩使用 `memory` 任务及 `AI_MEMORY_MODEL`；`planner` 仍预留独立配置 `AI_PLANNER_MODEL`，未配置时回退到 `AI_MODEL`。完整对话、可续接工作摘要、每轮自动召回与独立表达学习层的边界见 [记忆设计](./memory.md)。

Tool Call 与 Tool Result 在发送给模型前、收到模型响应后和执行结果落地前进行关联校验，拒绝孤儿结果、重复或乱序 call ID。模型调用失败会生成脱敏 `FailureSnapshot` 和 `llm_request_failed` 事件；快照只保留结构与摘要哈希，`ReplayRequest` 生成占位请求，不会自动调用 Provider 或触发消息投递。

群接入使用 GroupChatManager：先同步保存原始观察，再以独立并发槽推进参与判断和表达学习，两个游标使用定向 SQLite 更新，避免旧快照互相回写。群 session 以群号隔离，成员公开事实按作者保存；完整请求审计与运行日志也写入 SQLite。请求构造和数据范围见[群聊与人格学习](./group-chat.md)。
