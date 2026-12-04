# 模型与图片适配

入站消息和历史统一保存文字、图片引用。私聊和群聊共享 `internal/llmcontent`，不判断模型型号或供应商。`internal/modeladapter` 在每次模型调用前，根据实际的 `request.Model` 构造请求；ReAct、工具执行和投递流程不用包含供应商分支。准备请求时复制消息与图片对象，不会修改原始历史。

当前支持 OpenAI 兼容的 Chat Completions 协议，图片使用 `content` 数组内的 `image_url` 块，来源可为 HTTP(S) URL 或 Base64 图片 data URL。暂不转换到 Responses 或 Anthropic 协议，也不自动上传 Files API 文件。

OneBot 返回的图片 URL 可能是公网地址，也可能是 `http://127.0.0.1:3001/file/...` 这样的本机地址。私聊、群聊和历史图片共用请求准备流程：对 `localhost`、`.localhost`、回环 IP、内网 IP 和链路本地 IP 的 HTTP(S) 图片，下载前映射到 `ONEBOT_IMAGE_BASE_URL`，保留原路径及查询参数；基础地址可以带反向代理路径前缀。未设置专用地址时，沿用 WS 主机和端口，`ws/wss` 转为 `http/https`，去除 WS 路径；旧配置回退到 `http://HOSTADD:WsPort`。所有 HTTP(S) 图片（包括公网 CDN）都由机器人下载，并根据实际字节识别 MIME 类型，处理后转换成 `data:image/...;base64,...` 发给模型。公网 CDN 地址不应用 OneBot 地址映射；已有 Base64 图片 data URL 也经过相同的格式检查和 GIF 转换。不会读取任意磁盘路径。IPv4、IPv6 均可识别。

每张最多尝试 3 次（含首次），单次默认 3 秒，整次模型请求的图片处理总预算默认 10 秒，包含下载、格式处理和重试等待；可通过 `ONEBOT_IMAGE_ATTEMPT_TIMEOUT_MS` 和 `ONEBOT_IMAGE_TOTAL_TIMEOUT_MS` 调整。临时下载故障及 HTTP 408、429、5xx 可以重试，其他 HTTP 错误、非图片响应、单张超过 10 MiB 或重定向违规直接降级，解码和转换失败不会重复下载。最多允许两次重定向：本地图片可在本地网络内跳转，公网图片可在公网 HTTP(S) 地址间跳转，不允许两类地址跨界跳转（域名的公网/内网判断不解析 DNS）。当前轮取消时立即终止，并保留取消语义。

GIF 在发送模型前合成为一张静态 PNG：超过 5 帧时按第一轮播放时间均匀取最多 5 个采样点，落在同一帧的重复采样合并；不超过 5 帧时保留全部实际帧。未设置或为零的帧延时按 100 毫秒计算。先按透明度及 disposal 规则合成完整画面，再按顺序排成最多三列两行，每格标注序号和相对秒数。附加文字明确说明这是时间采样拼图，不代表完整连续动画。单帧 GIF 同样转成静态 PNG。

GIF 转换有独立的 2 秒预算，并受剩余单次及整轮预算约束。解码前检查 GIF 块流：画布每边不超过 4096、画布不超过 8 Mi 像素、最多 256 个源帧，累计帧像素不超过 64 Mi，源帧数乘画布像素不超过 128 Mi。每格图片等比例缩小至最长边 512，不放大原图，拼图最大 1568 × 1096；输入（包括 Base64 解码后）及输出均不超过 10 MiB。超限、损坏和转换失败均使用文字占位，保留其他内容继续请求。

下载、格式处理失败或预算耗尽时，将对应图片块替换为 `[用户发送了一张图片，但暂时无法读取其内容]`，保留文字、其他成功图片及原顺序，继续构造模型请求。相同图片在当前请求中共用成功或失败结果；并发请求共用同一在途下载和处理。失败结果默认冷却 5 分钟（`ONEBOT_IMAGE_FAILURE_COOLDOWN_MS`），期满后重新尝试；取消整个请求不会留下失败冷却。缓存仅保存在当前进程内，最多 2048 项，不长期存储成功图片字节或原始签名 URL。预算耗尽后尚未开始处理的图片不会加入全局失败缓存。修改映射目标或下载参数后使用新的缓存键。

文本模型不会触发图片下载。历史与消息入库仍保留原始引用，只有发给模型及写入请求审计的副本包含 Base64 数据或失败占位，因此历史图片也会应用最新映射并在冷却后恢复。

## 自动识别

- `deepseek-flash`、`deepseek-v4-flash`、`deepseek-v4-flash-vision-exp`、`deepseek-v4.1-flash` 及这些系列的 `-版本后缀` 自动启用图片输入。
- 大小写不敏感，支持命名空间，例如 `deepseek-ai/DeepSeek-V4.1-Flash`。发给网关的模型 ID 保持原样。
- 其他 DeepSeek 型号（例如 Pro、V3、R1、`deepseek-chat`、`deepseek-reasoner`）默认使用文本输入；可通过规则为网关部署覆盖。
- 未识别的模型使用通用 OpenAI 兼容适配，其图片开关继承 `ENABLE_VISION_INPUT`。

官方依据（2026-12-03 查阅）：[图像理解](https://api-docs.deepseek.com/zh-cn/guides/vision/)、[模型细节与旧别名](https://api-docs.deepseek.com/zh-cn/quick_start/pricing/)。DeepSeek 文档目前声明 Flash 支持图像、Pro 不支持；第三方网关的实际部署可使用下面的规则修正。

## 配置覆盖

控制台“AI 配置 → 模型适配规则”可编辑，随当前 AI profile 保存。也可以直接在 `AI_CONFIG_FILE` 指定的 profile JSON 内添加 `aiModelAdapters`：

```json
{
  "active": "default",
  "profiles": {
    "default": {
      "aiBaseUrl": "https://example.com/v1",
      "aiModel": "custom-vision",
      "aiKey": "your_api_key",
      "aiModelAdapters": [
        {"model": "custom-vision", "adapter": "deepseek", "imageInput": true},
        {"model": "deepseek-ai/DeepSeek-V4.1-Flash", "imageInput": false},
        {"model": "legacy-*", "adapter": "openai", "imageInput": true}
      ]
    }
  }
}
```

`model` 必填，支持精确型号和 `*`、`?` 等 glob 模式。优先级为完整模型 ID 精确匹配、去掉命名空间后的型号精确匹配、通配规则；同级使用最先出现的规则。匹配不区分大小写。规则仅选择一条，不叠加多条规则的字段。

`adapter` 可为 `auto`（默认）、`deepseek` 或 `openai`。`imageInput` 是可选布尔值：省略表示沿用自动判断，`true` 强制带图，`false` 强制文本输入。自定义网关别名需要启用图片时，应明确设置 `imageInput: true`。空数组表示全部恢复自动识别。未知适配器和非法匹配表达式会被配置校验拒绝。

回复、记忆和规划模型分别使用本次实际的 model 匹配，所以回复模型能看图不会导致文本记忆模型收到图片块。文本输入时，图片位置保留文字占位；开启 `ENABLE_IMAGE_OCR_FALLBACK` 后，仅为当前回复模型未启用视觉时请求 OneBot OCR。原始图片引用仍留在历史中，之后切换为视觉模型可以继续使用。

请求审计发生在适配之后，控制台看到的请求 JSON 与交给 provider 的请求一致。
