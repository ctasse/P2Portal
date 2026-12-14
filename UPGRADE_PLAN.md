# P2Portal 后端升级计划（至第二层）

范围：从当前无状态中继出发，完成「连接正确性 + 准入鉴权 + 可观测性」（第一层）与「断点续传 + 传输历史」（第二层）。
不在本文范围内：多实例路由、端到端加密、自建信令与 TURN（第三层，另行规划）。

---

## 0. 目标

1. 修掉现有中继的并发与资源泄漏缺陷，使其在压测下行为可预期。
2. 把「6 位房号即唯一秘密」升级为带签名的准入票据，并具备抗枚举能力。
3. 让服务可观测：指标、结构化日志、健康与就绪分离。
4. 引入传输状态：分片级断点续传、持久化的传输历史与统计查询。

---

## 1. 现状缺陷清单（本计划要消灭的对象）

| 编号 | 位置 | 问题 | 对应阶段 |
|---|---|---|---|
| D1 | `room.go` 写路径 | 同一 `*websocket.Conn` 被多 goroutine 并发写（`Join` 写 `PEER_JOINED`、对端 `readLoop` defer 写 `PEER_LEFT`） | 1.1 |
| D2 | `hub.go` `CleanupStaleRooms` | 只从 map 删除房间，不关闭连接，导致 goroutine 泄漏与同房号配对错乱 | 1.1 |
| D3 | `main.go` | 无 `SetReadLimit`、无 ping/pong、无读写 deadline | 1.1 |
| D4 | `room.go` 超限分支 | 超限只丢片并 `continue`，不通知对端、不终止 | 1.4 |
| D5 | `transfer.go` | `Cleanup()` 定义后从未调用 | 1.4 |
| D6 | `main.go` `/ws` | 无鉴权、无限流，房号可暴力枚举 | 1.2 |
| D7 | `room.go` 转发 | 无背压，慢消费者会拖垮房间；写阻塞无超时 | 1.1 |
| D8 | `chunking.ts` | 整个文件读入内存并全量 base64 | 2.1 |

---

## 第一层：把现有中继做对

### 1.1 连接模型重写

**新增 `server/conn.go`**，把「一条 WebSocket 连接」封装成单写者模型：

```go
type Conn struct {
    ws        *websocket.Conn
    send      chan []byte      // 有界队列，容量来自配置（默认 256）
    closeOnce sync.Once
    room      *Room
    role      string
    id        string           // 连接级唯一 ID，用于日志与指标
}

func (c *Conn) writePump()  // 唯一写者：消费 send + ticker 发 ping；所有写带 WriteWait
func (c *Conn) readPump()   // SetReadLimit、SetReadDeadline、PongHandler 续期
func (c *Conn) enqueue(b []byte) bool  // 非阻塞入队，队列满返回 false
func (c *Conn) Close(code int, reason string)
```

要点：

- **单写者不变量**：任何地方都不再直接 `ws.WriteJSON`，一律 `enqueue`。这消除 D1。
- **常量**：`readLimit = 1 << 20`（控制帧上限，分片走二进制帧后单独放宽）、`writeWait = 10s`、`pongWait = 60s`、`pingPeriod = 45s`。
- **背压策略（D7）**：`enqueue` 满时**不阻塞**，直接判定慢消费者，关闭该连接并累加 `relay_slow_consumer_disconnects_total`。阻塞式背压会把发送端的读循环一起卡住，等于让攻击者用一个慢连接拖垮整个房间。
- **清理即断连（D2）**：`Room.Close()` 负责关闭两条连接并从 Hub 摘除；`CleanupStaleRooms` 改为调用它，而不是只 `delete(map)`。
- **所有权收敛**：连接生命周期只由 `Room` 与 `Hub` 持有，读写协程的退出路径统一走 `defer room.leave(c)`。

**改动的文件**：`server/conn.go`（新增）、`server/room.go`（重写转发与退出路径）、`server/hub.go`（房间清理语义）、`main.go`（升级参数与常量）。

**验收**：`go test -race ./...` 通过；用 `goleak` 在测试里断言房间清理后无残留 goroutine；`TestSlowConsumer` 构造不读消息的接收端，断言其在队列打满后被断开且另一端收到 `PEER_LEFT`。

### 1.2 房间准入与限流

**新增 `server/ticket.go` 与 `server/ratelimit.go`。**

票据签发：

```
POST /api/v1/rooms
→ 201 {"roomCode":"482913","ticket":"<base64url>","expiresAt":"..."}
```

- 票据载荷：`room | role | exp | jti`，`HMAC-SHA256(serverSecret, payload)`，整体 base64url 编码。
- `jti` 单次有效：内存中用 `map[string]time.Time` 记录已消费票据，后台定期清理过期项。接收端票据单次消费，避免同一票据被重放。
- 服务端密钥从环境变量 `RELAY_TICKET_SECRET` 注入，未配置时启动即报错退出（不允许随机密钥，否则多实例/重启后票据全失效）。

连接握手改为：

```
GET /ws?room=482913&role=receiver&ticket=<ticket>
```

校验顺序：票据签名 → 票据未过期 → room/role 与票据一致 → jti 未消费 → 限流桶放行 → Origin 白名单 → 升级。任一失败返回对应 HTTP 状态码并累加 `relay_room_join_failures_total{reason}`。

限流：

- **每 IP 令牌桶**（`golang.org/x/time/rate`）：握手请求默认 5 次/秒、突发 10。
- **失败退避**：同一 IP 票据校验失败累计达阈值（默认 5 次）后，按指数退避临时拒绝该 IP（15s → 30s → 60s，上限 5 分钟），并累加 `relay_rate_limited_total`。这是抵抗 10⁶ 房号枚举的关键。
- **每 IP 并发连接上限**（默认 8），防止单 IP 占满文件描述符。
- **Origin 白名单**：`RELAY_ALLOWED_ORIGINS` 逗号分隔；为空时保持当前放行行为并在启动日志里打 WARN。

**前端配套**：`PeerContext` 在创建发送端 Peer 前先调 `POST /api/v1/rooms` 拿房号与票据；接收端输入 6 位码后换取自己的票据再连中继。房号由服务端分配，不再由前端 `generateCode()` 随机生成——服务端可以保证不与活跃房间冲突，省掉前端的 `MAX_COLLISION_RETRIES` 重试逻辑。

**验收**：单测覆盖票据签发/过期/篡改/重放/room-role 错配；限流单测断言桶耗尽后返回 429；集成测试里用错误票据连 6 次，断言第 6 次被拒。

### 1.3 可观测性

- **指标**（`github.com/prometheus/client_golang`），单独监听 `METRICS_PORT`（默认 9090），不暴露在业务端口：
  - `relay_active_rooms`、`relay_active_connections{role}`
  - `relay_bytes_relayed_total{direction}`、`relay_messages_total{type}`
  - `relay_room_join_failures_total{reason}`、`relay_rate_limited_total`
  - `relay_slow_consumer_disconnects_total`
  - `relay_transfer_duration_seconds`（直方图）、`relay_transfer_size_bytes`（直方图）
- **结构化日志**：`log/slog` JSON handler，每条日志携带 `conn_id`、`room`、`role`；房间与传输的关键生命周期事件各一条。
- **健康检查拆分**：`/healthz` 只表示进程存活；`/readyz` 检查存储可用性与票据密钥已加载，用于容器编排的流量摘除。
- **Grafana 面板**：仓库内附 `deploy/grafana/dashboard.json`，compose 里可选挂载。

**验收**：`curl :9090/metrics` 能看到上述全部指标；一次完整中继传输后，`relay_bytes_relayed_total` 增量与实际文件大小一致（考虑协议开销的误差范围）。

### 1.4 超限终止与传输生命周期

- 超限时向**双方**发送 `TRANSFER_LIMIT_EXCEEDED{transferId, limit, received}`，随后关闭该 transfer 的后续分片转发（不再静默丢片）。
- 传输结束（完成 / 出错 / 房间解散）时调用 `TransferTracker.Cleanup(transferId)`，并在日志里记录最终字节数。
- `TransferTracker` 改为每房间一把锁的细粒度结构，房间销毁时整体释放。

**验收**：构造超过 `RELAY_MAX_TRANSFER_SIZE` 的传输，断言双方都收到终止消息且连接在限定时间内关闭。

---

## 第二层：让它有状态

### 2.1 协议 v2 与流式分片

**目标**：去掉 base64 的 33% 膨胀，并让前端内存占用从 O(文件大小) 降到 O(单片)。

控制帧保持 JSON（`ROOM_JOINED` / `PEER_JOINED` / `PEER_LEFT` / `ERROR` / `FILE_INFO` / `FILE_ACK` / `FILE_ERROR` / `TRANSFER_LIMIT_EXCEEDED` / 新增的续传帧）。

数据帧改为二进制，固定 36 字节头（网络字节序）：

```
 0      1      2      3      4                 20        24            28            32            36
 +------+------+------+------+-----------------+---------+-------------+-------------+-------------+---------+
 | ver  | type | flags| rsv  | transferId(16B) | chunkIdx| totalChunks | payloadLen  | crc32       | payload |
 +------+------+------+------+-----------------+---------+-------------+-------------+-------------+---------+
```

- `ver = 2`，`type = 0x01` 表示数据片；`flags` 的 bit0 标记「续传补发」。
- `transferId` 用 UUID 的 16 字节原始形式，不再走字符串。
- `crc32`（IEEE）覆盖 payload，接收端校验失败即发 `FILE_ERROR{transferId, chunkIndex}` 请求重传该片。

**服务端**：`readPump` 按帧类型分流——控制帧走 JSON 解码，数据帧只做**头部解析 + 长度校验 + 限额累计**后原样转发，不解码 payload。注意限额必须按 `payloadLen` 累加，而不是按帧总长。

**前端**：`chunkFile()` 改为生成器 `chunkFileStream(file, transferId, chunkSize)`，内部用 `file.slice(start, end).arrayBuffer()` 逐片读取，发送循环改为 `for await`。发送端不再持有整份数据；接收端改为把每片解码后直接写入预分配的 `Uint8Array(fileSize)`，不再用 `Map<number, string>` 缓存全部 base64 字符串。`reassembleFile()` 的两次拷贝（base64 → 二进制 → 结果数组）合并为一次。

**兼容性**：握手阶段带 `?protocol=2`，服务端不支持时返回 426；前端保留 v1 发送路径一个版本周期。

**验收**：500MB 文件传输过程中，浏览器 JS Heap 峰值不随文件大小线性增长（DevTools 采样对比）；同一文件 v1 与 v2 传输的实际网络字节数比值约 1.33。

### 2.2 断点续传

**新增 `server/resume.go`**。

服务端为每个 `transferId` 维护状态：

```go
type Transfer struct {
    ID        [16]byte
    Room      string
    FileName  string
    FileSize  int64
    Total     uint32
    Acks      *Bitmap        // 已确认送达的分片位图
    Token     string         // 续传凭据，HMAC(transferId|room|exp)
    UpdatedAt time.Time
}
```

- 位图用 `[]uint64` 按 64 片一组；500MB / 12KB ≈ 42667 片 ≈ 667 个 word，内存可忽略。
- 位图的权威来源是**接收端的 `FILE_ACK`**（携带 `chunkIndex` 或区间），中继只在转发 ACK 时更新，服务端本身不缓存任何分片数据。
- 接收端断线重连后发 `RESUME_REQUEST{transferId, token}`，中继回 `RESUME_STATE{transferId, have: <base64 位图>, totalChunks}`；发送端据此只补发缺失片。
- 状态 TTL：传输无活动超过 10 分钟即回收（与房间清理周期对齐）。
- 续传凭据绑定 room，跨房间使用无效。

**关键取舍**：中继**不缓存分片**，因此断线期间已发出但未 ACK 的片必须由发送端重发。这样中继的内存占用与文件大小无关，代价是发送端需要保留文件句柄（浏览器里 `File` 对象天然可重复 slice，无额外成本）。

**验收**：集成测试中在传输到一半时强制断开接收端，重连后断言：已 ACK 的分片不被重发、最终文件 SHA-256 与源文件一致、续传凭据过期后被拒绝。

### 2.3 传输历史与审计

**新增 `server/store/`，选型定为 SQLite**（`modernc.org/sqlite`，纯 Go 实现、无 cgo，容器镜像不需要额外动态库）。接口层仍抽象为 `Store`，保留后续换 Postgres 的余地，但本计划不实现第二套驱动。

落地要点：

- 打开时设 `PRAGMA journal_mode=WAL`、`PRAGMA synchronous=NORMAL`、`PRAGMA busy_timeout=5000`。WAL 让读不阻塞写，历史查询不会拖慢传输中的进度写入。
- `db.SetMaxOpenConns(1)`：SQLite 单写者，连接池开大于 1 只会得到 `database is locked`。读多写少场景下可考虑读写分离成两个 `*sql.DB`（一个只读、一个单写），第一版不做。
- 建表用内嵌 SQL 迁移（`embed` + 版本号表 `schema_version`），不引入 golang-migrate 这类外部依赖。
- 进度更新按批提交（每 N 片或每 200ms），避免每片一次事务。
- 容器内库文件落在挂载卷（`RELAY_DB_PATH`），否则重启即丢历史。

```sql
CREATE TABLE transfers (
    id              TEXT PRIMARY KEY,          -- transferId
    room_code       TEXT NOT NULL,
    file_name       TEXT NOT NULL,
    file_size       INTEGER NOT NULL,
    mime_type       TEXT NOT NULL DEFAULT '',
    total_chunks    INTEGER NOT NULL,
    bytes_relayed   INTEGER NOT NULL DEFAULT 0,
    chunks_acked    INTEGER NOT NULL DEFAULT 0,
    transport       TEXT NOT NULL,             -- 'relay'
    status          TEXT NOT NULL,             -- 'active' | 'complete' | 'failed' | 'aborted'
    error           TEXT,
    checksum_sha256 TEXT,
    sender_ip_hash  TEXT,                      -- 加盐哈希，不存明文
    started_at      INTEGER NOT NULL,          -- unix millis
    finished_at     INTEGER
);
CREATE INDEX idx_transfers_started ON transfers(started_at DESC);
CREATE INDEX idx_transfers_status  ON transfers(status, started_at DESC);
```

**API**：

```
GET /api/v1/transfers?status=&from=&to=&limit=50&cursor=<opaque>
GET /api/v1/transfers/{id}
GET /api/v1/stats/summary?window=24h
```

- 分页用游标（`started_at + id` 复合键）而不是 offset，避免深翻页退化。
- 统计返回：传输次数、成功率、字节总量、P50/P95 耗时、失败原因分布。
- 写入时机：传输开始时插入 `active`，每 N 片批量更新进度，结束时定稿。批量写避免每片一次 IO。
- IP 只存加盐哈希（盐从环境变量注入），满足最小留存原则。

**前端**：新增「传输历史」入口，展示列表与统计。

**验收**：完成一次中继传输后，`GET /api/v1/transfers` 能查到该记录且 `bytes_relayed` 与实际一致；`limit=1` 连续翻页能取全且无重复。

### 2.4 离线投递（可选，待确认）

> **决策点**：此前评审中曾明确建议不做服务端暂存，理由是它会把项目从「P2P 工具」变成「网盘」，破坏核心叙事并引入对象 GC 与滥用治理。这一项是否纳入，需要先确认口径。若不做，第二层以 2.1–2.3 收尾。

若纳入，涉及：

- 依赖 MinIO（S3 兼容）或本地文件系统抽象 `BlobStore`。
- 分片上传 API：`POST /api/v1/drops`（创建）、`PUT /api/v1/drops/{id}/chunks/{n}`、`POST /api/v1/drops/{id}/complete`。
- 取件码：6 位、绑定 drop、单次或限次有效，失败同样走 1.2 的退避限流。
- 下载走 HTTP `Range`，支持断点。
- 后台 sweeper 按 TTL 清理对象并释放配额；未完成的分片上传超过阈值即回收。
- 配额账本：单 drop 大小上限、单 IP 存储总量上限、全局容量上限。

---

## 3. 前端配套改动汇总

| 文件 | 改动 |
|---|---|
| `utils/chunking.ts` | `chunkFile` 改为流式生成器；接收端直接写入预分配缓冲区 |
| `utils/fileTransfer.ts` | 二进制帧编解码、CRC 校验、续传位图维护 |
| `context/PeerContext.tsx` | 握手前换取票据；`?protocol=2`；续传握手 |
| `hooks/useFileTransfer.ts` | 发送循环改为 `for await`；ACK 驱动的重发与窗口控制 |
| `types/index.ts` | 新增 v2 协议类型与续传帧类型 |
| 新增 `components/HistoryView.tsx` | 传输历史与统计面板 |
| `components/SettingsPanel.tsx` | 票据/协议版本相关提示 |

---

## 4. 配置

新增环境变量（`docker-compose.yml` 同步）：

```
RELAY_PORT=8080
RELAY_METRICS_PORT=9090
RELAY_MAX_TRANSFER_SIZE=104857600
RELAY_TICKET_SECRET=<必填>
RELAY_ALLOWED_ORIGINS=https://example.com
RELAY_SEND_QUEUE=256
RELAY_IP_RATE_RPS=5
RELAY_IP_MAX_CONNS=8
RELAY_FAIL_BAN_THRESHOLD=5
RELAY_ROOM_TTL=5m
RELAY_TRANSFER_TTL=10m
RELAY_DB_PATH=/data/relay.db
RELAY_IP_HASH_SALT=<必填>
```

同时把 `client/.env` 里硬编码的公网中继地址改为构建参数注入，不再随仓库提交。

---

## 5. 测试与验收

- **单测**：票据签发与校验、令牌桶与退避、位图、CRC、限额累计、帧解析（表驱动）。
- **竞态**：`go test -race ./...` 作为 CI 必过项。
- **泄漏**：关键测试用 `goleak` 断言无残留 goroutine。
- **集成**：起真实 HTTP 服务，两个 WebSocket 客户端对拍——正常传输、超限、断线续传、慢消费者、票据重放。
- **Fuzz**：`go test -fuzz` 针对二进制帧解析器，断言任意输入不 panic、不越界。
- **压测**：用 `k6` 或自写脚本测 N 个并发房间的吞吐与 P95 延迟，产出 Grafana 截图。
- **CI**：GitHub Actions 跑 build / vet / test / race / lint（`golangci-lint`）。

## 6. 明确不做

- 不做账号体系：票据已经覆盖「谁能在什么时候进哪个房间」，账号会破坏「无需注册」的产品定位。
- 不做中继侧分片缓存：见 2.2 的取舍说明。
- 不做多实例路由与 E2E 加密：属第三层，本计划不包含。
