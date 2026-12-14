# P2Portal

P2Portal 是一个无需注册的 P2P 文件传输工具。发送端和接收端通过 6 位验证码配对，优先使用 PeerJS 建立直连；直连不可用时切换到自部署的 WebSocket 中继服务。中继服务只转发文件分片，不存储文件内容。

## 功能

- 6 位数字验证码配对，发送端房号由中继服务分配
- PeerJS P2P 直连
- WebSocket 中继兜底，协议 v2 二进制分片（64 KiB/片）
- 签名票据准入、单次票据防重放、每 IP 令牌桶与失败退避
- 有界发送队列与慢消费者断开，ping/pong 心跳与读写超时
- 分片 ACK 位图、断线续传、CRC32 校验
- SQLite 传输历史与统计查询，前端内置「传输历史」面板
- Prometheus 指标、结构化 JSON 日志、存活/就绪分离
- Docker Compose 一键部署

## 项目结构

```text
.
├── client/                  # React + TypeScript + Vite 前端
├── relay-server/            # Go 中继服务
│   ├── server/              # 房间、连接、票据、限流、续传、HTTP API
│   └── store/               # SQLite 传输历史
├── deploy/grafana/          # Grafana 面板 JSON
├── scripts/loadtest.mjs     # 并发房间压测脚本
├── docker-compose.yml
└── .env.example
```

## 本地开发

### 1. 启动中继服务

中继服务要求两个必填密钥；没有提供时会直接退出，避免使用随机密钥导致重启后票据失效。

PowerShell：

```powershell
cd relay-server
$env:RELAY_TICKET_SECRET = "dev-ticket-secret-change-me"
$env:RELAY_IP_HASH_SALT = "dev-ip-salt-change-me"
$env:RELAY_ALLOWED_ORIGINS = "http://localhost:5173"
$env:RELAY_DB_PATH = "relay.db"
go run .
```

Bash：

```bash
cd relay-server
RELAY_TICKET_SECRET=dev-ticket-secret-change-me \
RELAY_IP_HASH_SALT=dev-ip-salt-change-me \
RELAY_ALLOWED_ORIGINS=http://localhost:5173 \
RELAY_DB_PATH=relay.db \
go run .
```

默认监听：

- 业务/WebSocket：`http://localhost:8080`、`ws://localhost:8080/ws`
- 指标：`http://localhost:9090/metrics`

### 2. 启动前端

```bash
cd client
npm ci
npm run dev
```

在 `client/.env` 或页面设置中配置中继地址（仓库默认留空，避免提交公网地址）：

```env
VITE_RELAY_SERVER_URL=ws://localhost:8080
```

常用命令：

```bash
npm run dev      # 开发服务器
npm run build    # 类型检查 + 生产构建
npm run lint     # ESLint
npm run preview  # 预览生产构建
```

### 3. 使用流程

1. 发送端点击「发送文件」并选择文件。前端会先向中继服务申请房号与发送端票据，再开始 P2P 尝试。
2. 将 6 位验证码发给接收端。
3. 接收端输入验证码。若 15 秒内无法建立 P2P，会提示切换到中继模式。
4. 中继模式下接收端自动换取自己的票据并连接；发送端使用预留票据。
5. 传输过程中接收端按批次回 ACK；断线重连后通过位图只补发缺失分片。
6. 首页「传输历史」可查看最近的中继传输记录与统计。

> 如果中继服务不可用，发送端会回退到本地生成的 6 位码继续尝试 P2P；此时无法使用中继兜底。

## Docker Compose 部署

1. 准备环境变量：

```bash
cp .env.example .env
```

编辑 `.env`，至少设置：

```env
RELAY_TICKET_SECRET=<长随机字符串>
RELAY_IP_HASH_SALT=<另一个长随机字符串>
RELAY_ALLOWED_ORIGINS=http://localhost:8080
VITE_RELAY_SERVER_URL=ws://localhost:8081
```

可用 `openssl rand -base64 48` 生成密钥。两个密钥至少 16 字节；`.env.example` 中的占位值会被服务端拒绝，必须替换。

2. 构建并启动：

```bash
docker compose up -d --build
```

3. 访问：

- 前端：`http://localhost:8080`
- 中继 WebSocket：`ws://localhost:8081/ws`
- 指标：`http://localhost:9090/metrics`
- 健康检查：`http://localhost:8081/healthz`、`http://localhost:8081/readyz`

SQLite 数据保存在命名卷 `relay-data` 中。更新镜像不会丢失历史记录；`docker compose down -v` 会删除历史。

生产环境建议在 Nginx/Caddy 后使用 HTTPS，并将前端构建参数改成 `wss://...`，同时把 `RELAY_ALLOWED_ORIGINS` 设置为实际页面 origin。

## CI/CD（GitHub Actions → GHCR → 阿里云服务器）

推送到 `master` 后，`.github/workflows/ci.yml` 在测试通过后自动执行部署，也可在 Actions 页面手动 `workflow_dispatch`：

1. 构建前端与 `relay-server` 两个 Docker 镜像，推送到 GitHub Container Registry（`ghcr.io/ctasse/p2portal-client`、`ghcr.io/ctasse/p2portal-relay-server`，标签为 `latest` 与 commit SHA）。
2. 通过 SSH 把 `docker-compose.yml` 上传到服务器部署目录（默认 `/opt/p2portal`），执行 `docker compose pull && docker compose up -d --remove-orphans`，并用 `/readyz` 和前端首页做健康检查。

仓库 Secrets / Variables（Settings → Secrets and variables → Actions）：

| 名称 | 类型 | 说明 |
| --- | --- | --- |
| `SSH_PRIVATE_KEY` | Secret（必填） | 登录服务器的私钥内容（对应本机 `ssh aliyun` 使用的密钥） |
| `DEPLOY_HOST` | Secret（必填） | 服务器地址（域名或 IP） |
| `DEPLOY_USER` | Secret（必填） | SSH 登录用户，如 `root` |
| `DEPLOY_PATH` | Secret（必填） | 服务器部署目录，如 `/opt/p2portal` |
| `VITE_RELAY_SERVER_URL` | Secret（必填） | 前端镜像构建参数，如 `ws://<服务器地址>:8081`；启用 HTTPS 后改成 `wss://...` |

所有部署地址与密钥都通过 GitHub Secrets 注入，仓库文件中不包含服务器 IP 或任何密钥。

服务器部署目录的 `.env` 需一次性准备（不提交到仓库、不打进镜像），至少包含 `RELAY_TICKET_SECRET`、`RELAY_IP_HASH_SALT` 和 `RELAY_ALLOWED_ORIGINS`。部署命令不会使用 `down -v`，`relay-data` 卷中的 SQLite 历史在更新容器时保持不变。

## 配置

### 中继服务环境变量

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `RELAY_PORT` | `8080` | 业务与 WebSocket 端口 |
| `RELAY_METRICS_PORT` | `9090` | Prometheus 指标端口 |
| `RELAY_MAX_TRANSFER_SIZE` | `104857600` | 单次中继传输字节上限（100 MiB） |
| `RELAY_TICKET_SECRET` | 无（必填） | 准入票据与续传票据的 HMAC 密钥 |
| `RELAY_IP_HASH_SALT` | 无（必填） | IP 哈希盐，历史记录不保存明文 IP |
| `RELAY_ALLOWED_ORIGINS` | 空 | WebSocket/API 允许的 Origin，逗号分隔；为空时放行并在启动日志中 WARN |
| `RELAY_SEND_QUEUE` | `256` | 每条连接的有界发送队列容量 |
| `RELAY_IP_RATE_RPS` | `5` | 每 IP 令牌桶速率 |
| `RELAY_IP_RATE_BURST` | `10` | 每 IP 令牌桶突发量 |
| `RELAY_IP_MAX_CONNS` | `8` | 每 IP 并发 WebSocket 上限 |
| `RELAY_FAIL_BAN_THRESHOLD` | `5` | 连续失败多少次后触发指数退避封禁 |
| `RELAY_ROOM_TTL` | `5m` | 房间无活动回收时间 |
| `RELAY_TRANSFER_TTL` | `10m` | 续传状态无活动回收时间 |
| `RELAY_DB_PATH` | `relay.db` | SQLite 路径；容器内使用 `/data/relay.db` |
| `RELAY_LOG_LEVEL` | `info` | `debug` / `info` / `warn` / `error` |

### 前端构建变量

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `VITE_SIGNALING_SERVER` | `0.peerjs.com` | PeerJS 信令服务器 |
| `VITE_SIGNALING_PORT` | `443` | PeerJS 端口 |
| `VITE_SIGNALING_SECURE` | `true` | 是否使用 WSS |
| `VITE_SIGNALING_PATH` | `/` | PeerJS 路径 |
| `VITE_RELAY_SERVER_URL` | 空 | 中继基地址，如 `ws://localhost:8080` 或 `wss://relay.example.com` |

设置面板中的中继/信令配置保存在浏览器 `localStorage`（键 `p2portal_settings`），会覆盖构建时默认值。Vite 变量在构建时注入；Docker Compose 通过 build args 传入 `VITE_RELAY_SERVER_URL`。

## HTTP / WebSocket API

### 准入

```http
POST /api/v1/rooms
201 {"roomCode":"482913","role":"sender","ticket":"...","expiresAt":"...","protocol":2}
```

```http
POST /api/v1/rooms/{roomCode}/tickets
Content-Type: application/json
{"role":"receiver"}

200 {"roomCode":"482913","role":"receiver","ticket":"...","expiresAt":"...","protocol":2}
```

票据载荷为 `transfer/room/exp` 的 HMAC-SHA256；连接票据带 `jti` 且只能消费一次。票据 TTL 默认 10 分钟。

### WebSocket

```text
GET /ws?room=482913&role=sender|receiver&protocol=2&ticket=<ticket>
```

- 角色冲突返回 HTTP 409，票据无效/过期/重放返回 401，房号不存在返回 404。
- `protocol=1` 兼容旧 JSON 分片；新前端使用 `protocol=2` 二进制分片。
- 服务端按帧类型处理：控制帧 JSON，数据帧只解析 36 字节头并转发，不解码 payload。

### 传输历史

```text
GET /api/v1/transfers?status=complete&from=2026-01-01T00:00:00Z&to=...&limit=50&cursor=<opaque>
GET /api/v1/transfers/{id}
GET /api/v1/stats/summary?window=24h
```

`window` 支持 Go duration（`1h`、`24h`）或 `all`。分页使用 `(started_at, id)` 复合游标，不使用 offset。

### 健康与指标

```text
GET /healthz   # 进程存活
GET /readyz    # 票据密钥已加载且 SQLite 可 Ping
GET /health    # 兼容旧部署，等价于存活检查
GET :9090/metrics
```

### 协议 v2 数据帧

固定 36 字节网络字节序头：

```text
0 ver(2) | 1 type(1=data) | 2 flags | 3 reserved
4  transferId(16B UUID)
20 chunkIndex(uint32)
24 totalChunks(uint32)
28 payloadLen(uint32)
32 crc32(uint32, IEEE, payload only)
36 payload...
```

- `flags` bit0 表示续传补发。
- 接收端 CRC 校验失败丢弃该片；重连后通过 `RESUME_REQUEST` / `RESUME_STATE` 补发。
- 服务端以接收端 `FILE_ACK` 的累计位图为唯一权威，不缓存文件分片。

## 测试与验收

```bash
cd relay-server
gofmt -l main.go server store
go vet ./...
go test ./...
go test -race ./...      # 需要 CGO 与 C 编译器
go test -fuzz=FuzzParseDataFrame ./server
```

Go 依赖已放在项目内 `relay-server/vendor/`（该目录被 git 忽略以免仓库膨胀），因此本地构建和 Docker 构建都可以离线使用 vendor；没有 vendor 时 Dockerfile 会回退到 `go mod download`。

```bash
cd client
npm run lint
npm run build
```

当前仓库包含：

- 票据签发/过期/篡改/重放/房间角色错配测试
- 令牌桶、失败退避与每 IP 并发上限测试
- 位图、CRC、二进制帧解析表驱动与 fuzz 测试
- 真实 HTTP + 双 WebSocket 集成测试：正常传输、超限关闭、慢消费者、断线续传
- `goleak` 断言关键测试无残留 goroutine
- SQLite 生命周期、游标分页、失败原因统计测试

如果本机没有 C 编译器，`-race` 会提示需要 cgo；CI 的 Ubuntu runner 会执行该检查。

无第三方依赖的并发房间压测脚本（Node 22+）：

```bash
RELAY_HTTP=http://127.0.0.1:8080 \
RELAY_WS=ws://127.0.0.1:8080 \
ROOMS=25 CONCURRENCY=5 \
node scripts/loadtest.mjs
```

运行期间可同时观察 `:9090/metrics` 或导入 Grafana 面板。

## 可观测性

Prometheus 指标包括：

```text
relay_active_rooms
relay_active_connections{role}
relay_bytes_relayed_total{direction}
relay_messages_total{type}
relay_room_join_failures_total{reason}
relay_rate_limited_total
relay_slow_consumer_disconnects_total
relay_transfer_duration_seconds
relay_transfer_size_bytes
relay_resume_requests_total
```

`deploy/grafana/dashboard.json` 可直接导入 Grafana（数据源 UID 默认 `prometheus`）。面板覆盖活跃房间/连接、速率限制、慢消费者、转发带宽、失败原因、消息类型、P95 传输耗时。

## 安全与限制

- 不存储文件内容；中继只在双方连接期间转发分片。
- SQLite 只保存传输元数据，发送方 IP 仅保存加盐哈希。
- 公网部署必须设置强随机 `RELAY_TICKET_SECRET` 与 `RELAY_IP_HASH_SALT`，并配置 `RELAY_ALLOWED_ORIGINS`。
- 当前不包含多实例房间路由、端到端加密、账号体系或离线投递/网盘能力。
- 单文件 P2P 上限 500 MiB；中继上限由 `RELAY_MAX_TRANSFER_SIZE` 控制，前端软限制为 100 MiB。
- 浏览器 HTTPS 页面不能连接明文 `ws://`，请使用 `wss://` 反向代理。
- 反向代理后所有连接可能表现为代理 IP；如需按真实客户端 IP 限流，应在受信代理层正确传递并解析 `X-Forwarded-For`（当前版本直接使用 `RemoteAddr`）。
