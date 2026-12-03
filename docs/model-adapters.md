# 模型与图片适配

入站消息和历史统一保存文字、图片引用。私聊和群聊共享 `internal/llmcontent`，不判断模型型号或供应商。`internal/modeladapter` 在每次模型调用前，根据实际的 `request.Model` 构造请求；ReAct、工具执行和投递流程不用包含供应商分支。准备请求时复制消息与图片对象，不会修改原始历史。

当前支持 OpenAI 兼容的 Chat Completions 协议，图片使用 `content` 数组内的 `image_url` 块，来源可为 HTTP(S) URL 或 Base64 图片 data URL。暂不转换到 Responses 或 Anthropic 协议，也不自动上传 Files API 文件。

OneBot 返回的图片 URL 可能是公网地址，也可能是 `http://127.0.0.1:3001/file/...` 这样的本机地址。私聊和群聊共用请求准备流程：对 `localhost`、`.localhost`、回环 IP、内网 IP 和链路本地 IP 的 HTTP(S) 图片，由机器人本机读取，按实际图片字节识别 MIME 类型，再转换成 `data:image/...;base64,...` 发给模型。公网 URL 和现有 data URL 保持原样；不会读取任意磁盘路径。IPv4、IPv6 均可识别。

本地下载超时为 10 秒，单张上限 10 MiB，并随当前轮取消而终止。允许最多两次本地重定向；同一请求中的重复图片只下载一次。HTTP 错误、非图片响应、超大图片会使请求准备失败，错误包含消息和图片位置；不把不可访问的本地地址继续发给远端模型。文本模型不会触发图片下载。历史与消息入库仍保留原始引用，只有发给模型及写入请求审计的副本包含 Base64 数据。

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
