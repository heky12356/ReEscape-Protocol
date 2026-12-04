# Docker 与 Compose 部署

镜像包含 Go 机器人、管理前端和 `datactl`。Compose 默认仅启动机器人，OneBot 使用已有服务。宿主机只需要 Docker Engine / Docker Desktop 和 Compose v2，无需安装 Go 或 Node.js。

## 首次启动

在项目根目录执行：

```sh
docker compose run --build --rm --no-deps bot init
```

该命令构建镜像，并在宿主机初始化以下目录。已有文件不会被覆盖，普通启动也只补齐缺失文件：

```text
deploy/
  config/
    runtime.env                # 连接、功能开关、管理员密钥、路径
    ai_profiles.json           # 模型、API key、生成参数
    character/default.json     # 默认角色，可替换或新增角色卡
    skills/                    # 自定义 Skills
  data/
    runtime.sqlite             # 程序启动后创建，包含私聊和群聊数据
    runtime.sqlite-wal         # SQLite 运行期间可能存在
    runtime.sqlite-shm
    backups/
    images/                    # 图片素材；索引在同目录 index.json
```

编辑 `deploy/config/runtime.env`：

```env
ONEBOT_WS_URL=ws://host.docker.internal:3001/
Token=实际的OneBot访问令牌
TARGETID=实际的目标用户QQ号
ONEBOT_OFFLINE_NOTIFY_USER_ID=接收下线通知的私聊QQ号
ADMIN_API_KEY=自行生成的随机长密钥
ADMIN_CORS_ORIGINS=http://127.0.0.1:8088,http://localhost:8088
```

再编辑 `deploy/config/ai_profiles.json` 中的 `aiBaseUrl`、`aiModel`、`aiKey` 和 `aiTimeout`。模板中的模型与 key 仅为占位，必须替换为实际配置。容器使用自己的挂载配置，不会读取仓库根目录的个人 `.env`、角色或模型配置。

```sh
docker compose up -d --build
docker compose logs -f --tail=100 bot
docker compose ps
```

打开 `http://127.0.0.1:8088`，使用配置的管理员密钥登录。后台保存的模型、角色和运行配置直接写入挂载目录，重新创建容器后仍然保留。直接编辑配置文件后执行 `docker compose restart bot`。

默认关闭主动触达与 Web Tools，模型写工具也默认关闭；需要时在后台或配置中启用。模板保留 ReAct 整轮 10 分钟、群聊参与判断 120 秒的预算；单次模型超时由 profile 的 `aiTimeout` 决定。

## OneBot 与其他网络服务

容器内 `127.0.0.1` 指容器自身，不能直接访问宿主机上的 OneBot、模型代理或搜索服务。

- **OneBot 在宿主机**：使用 `ws://host.docker.internal:3001/`，路径按接入端实际配置填写。Compose 配置了 `host-gateway` 映射以兼容 Linux Engine。接入端需要监听容器能够访问的宿主机地址，并允许相应网络访问；只绑定宿主机回环地址的服务在 Linux 上通常无法通过网关访问。
- **OneBot 在另一台服务器**：直接填该服务的可访问地址，如 `wss://bot.example.com/onebot/ws`。
- **OneBot 在其他容器**：让双方加入同一个 Docker 网络，使用服务名，如 `ws://onebot:3001/`。可以通过 Compose override 添加外部网络；首版不捆绑 OneBot 镜像、账号或登录流程。

图片服务可以通过 `ONEBOT_IMAGE_BASE_URL` 单独指定。该地址需要在机器人容器内可访问；跨容器部署时，OneBot 返回的本地文件路径不能直接读取，需由 HTTP 图片服务提供，或者另行挂载相应图片目录。其他网络及重试配置见[配置参考](./configuration.md)。

## 目录、端口与权限

Compose 使用 bind mount，将 `deploy/config` 挂载到 `/app/config`，`deploy/data` 挂载到 `/app/data`。SQLite 数据库、WAL/SHM、备份和图片放在同一个数据目录中。SQLite 目录应位于宿主机本地磁盘，运行中的数据库不要放在跨主机共享目录。

可通过 Compose 插值变量改变宿主机路径、监听地址和端口。`REE_HTTP_BIND` 默认是 `0.0.0.0`，会允许从其他主机访问管理后台；只允许本机访问时设为 `127.0.0.1`。Linux/macOS 示例：

```sh
REE_HTTP_BIND=127.0.0.1 REE_HTTP_PORT=18088 REE_CONFIG_DIR=/srv/reescape/config REE_DATA_DIR=/srv/reescape/data docker compose up -d --build
```

PowerShell 示例：

```powershell
$env:REE_HTTP_BIND = '127.0.0.1'
$env:REE_HTTP_PORT = '18088'
$env:REE_CONFIG_DIR = 'D:/reescape/config'
$env:REE_DATA_DIR = 'D:/reescape/data'
docker compose up -d --build
```

每次管理该 Compose 项目时使用相同的目录变量；也可写入单独的 Compose 插值文件，再始终通过 `docker compose --env-file 文件名 ...` 操作。它与程序读取的 `runtime.env` 用途不同。更换宿主机端口或通过公网地址访问时同步修改 `ADMIN_CORS_ORIGINS`。容器内固定监听 `0.0.0.0:8088`，由镜像环境变量提供，避免挂载配置覆盖后导致映射或健康检查失效。

入口脚本短暂以 root 创建并调整两个挂载根目录的所有者，然后以 UID/GID `10001:10001` 初始化配置和启动程序；已有文件不递归更改权限。Linux 上导入原有配置或数据时，需要让该 UID 能读取和写入这些文件。对专门用于本项目的目录，可在停机后执行：

```sh
docker compose stop bot
docker compose run --rm --no-deps --user 0 --entrypoint chown bot -R 10001:10001 /app/config /app/data
```

管理端口默认发布到所有宿主机网卡，方便通过服务器公网地址访问。公网部署应在云防火墙中只放行实际使用的端口，并在宿主机配置 HTTPS 反向代理、设置实际 CORS 来源和 `ADMIN_COOKIE_SECURE=true`。只允许本机访问时设置 `REE_HTTP_BIND=127.0.0.1`。代理的事件 WebSocket、日志 SSE 和上传设置见[管理后台部署](./security.md#管理后台部署)。

## 健康检查与退出

镜像使用 `/healthz` 检查 HTTP 进程是否存活。`/readyz` 还会检查 OneBot 连接和 SQLite 状态；OneBot 断线时返回未就绪，程序会自行重连。Docker 标记 `unhealthy` 本身不会触发重启，`restart: unless-stopped` 处理进程退出。

```sh
docker compose exec bot wget -q -O - http://127.0.0.1:8088/healthz
docker compose exec bot wget -q -O - http://127.0.0.1:8088/readyz
docker compose stop bot
```

入口脚本最终通过 `exec` 启动 Go 程序，使其直接接收 SIGTERM。Compose 最多等待 60 秒：程序先取消业务请求、等待处理结束，再提交最终快照、排空单 writer 队列并关闭 SQLite。该时间与模型整轮预算独立；`SHUTDOWN_TIMEOUT_MS` 仅控制应用内部 HTTP 优雅关闭等待。超过 Compose 等待时间仍未退出时 Docker 会强制终止，如有大量维护任务可适当增大 `stop_grace_period`。

运行日志保存在 SQLite，并输出到容器标准输出；Compose 对标准输出日志按每份 10 MB、最多 3 份轮转。默认不创建 `logs` 文件夹。

## 备份、恢复与升级

运行中可在管理后台导出 SQLite 整库备份。离线 CLI 示例：

```sh
docker compose stop bot
docker compose run --rm --no-deps bot datactl backup-sqlite \
  --data-dir /app/data --sqlite-path /app/data/runtime.sqlite \
  --output /app/data/backups/manual.sqlite
docker compose run --rm --no-deps bot datactl validate-sqlite \
  --source /app/data/backups/manual.sqlite
docker compose start bot
```

备份文件在宿主机 `deploy/data/backups/manual.sqlite`。重复备份应使用新的文件名。恢复同样先停机：

```sh
docker compose stop bot
docker compose run --rm --no-deps bot datactl restore-sqlite \
  --data-dir /app/data --sqlite-path /app/data/runtime.sqlite \
  --backup-dir /app/data/backups --source /app/data/backups/manual.sqlite
docker compose start bot
```

`datactl` 不读取 `runtime.env`，所以命令中显式传入路径；若调整了数据库路径，需要同步改命令。不要在程序仍运行时单独复制 `runtime.sqlite` 而忽略 WAL。完整备份还应单独保留 `deploy/config` 和图片素材，数据库备份不包含这些文件。

从本地部署迁移时，先停止原进程，复制整个数据目录及所需配置、角色、Skills 和图片，调整 `runtime.env` 为容器路径并确认文件权限。不要让容器和宿主机进程同时打开同一个数据库。

升级时先备份，然后执行：

```sh
git pull
docker compose up -d --build
```

初始化不会覆盖已有配置；新版本模板中的新选项需要按需补入。`docker compose down` 只移除容器和网络，bind mount 的宿主机目录仍然保留。

## 单独使用镜像与验证

不使用 Compose 时，可以先构建镜像：

```sh
docker build -t reescape-protocol:local .
docker run --rm -v reescape-config:/app/config -v reescape-data:/app/data reescape-protocol:local init
docker run -d --name reescape --restart unless-stopped \
  --stop-timeout 60 -p 127.0.0.1:8088:8088 \
  --add-host host.docker.internal:host-gateway \
  -v reescape-config:/app/config -v reescape-data:/app/data reescape-protocol:local
```

该示例使用 named volumes，启动前通过临时容器或 `docker cp` 编辑其中的模型、连接与管理员配置。Compose 的宿主机目录挂载更适合直接编辑。

镜像采用 Node.js 24、Go 1 的官方维护标签和 Alpine 3 多阶段构建，Go 二进制使用 `CGO_ENABLED=0`；SQLite 使用项目已有的纯 Go 驱动。`GO_VERSION`、`NODE_VERSION`、`ALPINE_VERSION` 构建参数允许部署者指定具体版本，正式发布时可进一步固定镜像 digest。构建上下文使用允许列表，个人 `.env`、模型配置、角色、Skills、运行数据和本机 `node_modules` 均不会传给构建器。

构建需要 BuildKit（Docker Engine 23+ 默认启用）。如果无法直连 Docker Hub，可将 `REE_IMAGE_REGISTRY` 设为可信镜像服务的官方镜像命名空间，例如 `registry.example.com/dockerhub/library`，再执行 Compose 构建；直接 `docker build` 时对应参数为 `--build-arg IMAGE_REGISTRY=命名空间`。该选项只改变基础镜像来源，不会把本地配置传入构建过程。

开发者可执行容器集成检查：

```sh
sh deploy/smoke-test.sh reescape-protocol:local
```

检查使用独立临时 volumes，验证初始化不覆盖配置、管理前端、非 root 主进程、SQLite 备份、正常退出及重启，并在结束时清理临时资源。
