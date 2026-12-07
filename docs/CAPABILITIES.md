# 可选能力与完整示例

minigo 复用现有 Gin 中间件、统一响应、JWT、Bun 仓储、事务上下文、分页和错误转换，提供一条可运行的业务开发链路。初始化 SQL 用于新 Compose 数据卷的引导；数据库版本变更由独立迁移命令显式管理，服务启动时不会自动应用迁移。新数据库、已有数据库 baseline 和回滚规则见[数据库迁移指南](MIGRATIONS.md)。

## 运行本地环境

需要 Docker Engine 和 Docker Compose 2.20+。在项目根目录执行：

```bash
# PostgreSQL + 应用；缓存、会话使用内存
make dev-app

# 或使用 PostgreSQL + Redis + 应用；缓存和会话跨实例共享
make dev-app-redis

curl -fsS http://localhost:8808/api/ready
```

这两种完整启动方式都启用文档、笔记、文件、会话和指标。应用绑定本机 `8808`，PostgreSQL 绑定本机 `5432`；Redis 模式额外绑定本机 `6379`。端口冲突时可设置 `APP_PORT`、`POSTGRES_PORT`、`REDIS_PORT`。容器内应用仍监听 `8808`，数据库连接使用服务名。

只启动依赖、在宿主机运行 Go：

```bash
cp .env.example .env
make dev-up                 # PostgreSQL
# make dev-redis-up          # PostgreSQL + Redis

DOCS_ENABLED=true EXAMPLE_NOTES_ENABLED=true \
FILES_ENABLED=true HTTP_MAX_BODY_BYTES=10485760 \
SESSION_ENABLED=true CACHE_DRIVER=memory METRICS_ENABLED=true \
make run
```

宿主机使用 Redis 时，额外设置 `CACHE_DRIVER=redis SESSION_STORE=redis`，并在本地配置中确认 `REDIS_URL`。启动应用时会检查所有启用的依赖；Redis 模式会先限时 Ping，连不上就停止启动，`/api/ready` 也检查 Redis。

[Compose 配置](../compose.yaml) 仅在新 PostgreSQL 数据卷第一次启动时顺序执行 [用户表初始化](../migrations/001_init.sql)、[笔记表初始化](../examples/notes/schema.sql)、[演示账号](../docker/demo.sql) 和 [迁移历史 baseline](../docker/migrations.sql)。该 baseline 将 `001_init.sql` 记为已执行，避免后续迁移命令重跑建表 SQL。演示账号为 `13800138000 / password123`，只用于本地开发。已有数据卷不会重复执行初始化脚本；已有数据库接入迁移工具前需核对实际结构并按[迁移指南](MIGRATIONS.md)显式登记 baseline；缺少笔记表时仍需手动应用示例表 SQL；HTTP 应用本身不会在启动时修改表结构。

```bash
make dev-logs
make dev-down               # 停止环境，保留命名数据卷和上传文件
```

从内存切换到 Redis 后重新执行对应启动命令即可。内存中的旧会话不会迁移，客户端需要重新登录。上传文件保存在独立命名卷，容器内以普通用户运行。

## 功能开关

可选模块在普通 `make run` 下默认关闭；完整 Compose 演示显式启用。配置清单见 [.env.example](../.env.example)。

| 配置 | 默认值 | 行为 |
| --- | --- | --- |
| `DOCS_ENABLED` | `false` | 提供 `/docs/` 和 `/openapi.json` |
| `EXAMPLE_NOTES_ENABLED` | `false` | 注册当前用户的笔记 CRUD，需要示例表 |
| `FILES_ENABLED` | `false` | 注册私有文件上传、下载和删除 |
| `FILES_LOCAL_DIR` | `./data/uploads` | 本地存储目录；目录及祖先路径不能经过符号链接 |
| `FILES_MAX_BYTES` | `8388608` | 单文件上限 8 MiB |
| `FILES_ALLOWED_TYPES` | PNG、JPEG、PDF、纯文本 | 逗号分隔的 MIME 类型，按内容识别 |
| `CACHE_DRIVER` | `none` | `none` / `memory` / `redis` |
| `CACHE_MEMORY_ENTRIES` / `CACHE_MEMORY_BYTES` | `1024` / `16777216` | 内存缓存条数和 key/value 总字节上限 |
| `SESSION_ENABLED` | `false` | 启用有状态会话和 Refresh Token，改变登录响应结构 |
| `SESSION_STORE` | `memory` | `memory` / `redis` |
| `SESSION_MEMORY_CAPACITY` | `10000` | 单进程活动会话上限；满时返回服务不可用 |
| `SESSION_ACCESS_TTL` | `15m` | Access Token 生命周期，至少 1 秒 |
| `SESSION_REFRESH_TTL` | `168h` | 会话绝对生命周期，必须大于 Access TTL |
| `REDIS_URL` | 空 | 启用任一 Redis 实现时必须配置；示例环境文件提供本机 URL |
| `REDIS_TIMEOUT` | `2s` | Redis 连接与操作等待上限 |
| `REDIS_PREFIX` | `minigo:` | 派生应用应使用独立前缀 |
| `METRICS_ENABLED` | `false` | 注册 `/metrics` |
| `METRICS_TOKEN` | 空 | 独立采集令牌；生产启用指标时至少 16 字节 |

上传时，`HTTP_MAX_BODY_BYTES` 必须比 `FILES_MAX_BYTES` 至少大 64 KiB，为 multipart 留出空间；例如 8 MiB 文件配 10 MiB 请求体。处理器另将 multipart 开销限制在 1 MiB 内，实际请求上限取这两层限制中较小者。配置冲突会阻止启动。

## OpenAPI 与调试

访问 `http://localhost:8808/docs/`，点击 Authorize 填入登录后的 Access Token，即可调用受保护接口；原始 [OpenAPI 3.0.3 契约](../internal/interfaces/http/apidocs/openapi.json) 随二进制嵌入，也可以从 `/openapi.json` 下载。运行时文档按实际启用的模块过滤路径，并区分无状态 JWT 登录字符串和会话登录对象。

契约包含请求体、路径与查询参数、分页结构、Bearer 认证、响应状态、错误示例、请求 ID 和限流重试头。文件下载与指标返回原始内容，其余业务接口使用统一 JSON 响应。

文档 UI 从固定版本 CDN 加载 Swagger UI，离线时仍可下载嵌入的 JSON，导入本地 OpenAPI 工具。文档默认关闭，部署时按需启用。新增路由时同时维护契约；[文档测试](../internal/interfaces/http/apidocs/docs_test.go) 检查引用和模块组合，[应用接线测试](../internal/interfaces/http/application_test.go) 检查文档路径均有真实路由。

## 完整笔记 CRUD

[Note 实体](../internal/domain/entity/note.go)、[仓储接口](../internal/domain/repository/note_repository.go)、[Bun 仓储](../internal/infrastructure/repository/note_repository.go)、[应用服务](../internal/application/service/note_service.go)、[DTO](../internal/interfaces/dto/note.go) 和 [处理器](../internal/interfaces/http/handlers/note_handler.go) 展示完整分层。更新用例复用 `tx.Manager`，通过上下文传入同一事务，并用 `SELECT ... FOR UPDATE` 锁定当前行。

| 接口 | 用途 |
| --- | --- |
| `POST /api/notes` | 创建 |
| `GET /api/notes` | 分页、关键词和完成状态筛选 |
| `GET /api/notes/:id` | 详情 |
| `PATCH /api/notes/:id` | 部分更新 |
| `DELETE /api/notes/:id` | 软删除 |

每次读取和写入都同时限制当前登录用户和笔记 ID。不存在、已删除、属于其他用户统一返回 404。相同用户的未删除笔记标题唯一，重复返回 409；软删除后可以重用标题。客户端不能通过请求体指定或改变 owner。ID 以十进制 JSON 字符串传输，避免 JavaScript 精度损失。

标题去除首尾空白后为 1–200 个字符，正文最多 10000 个字符，不允许空字符。PATCH 省略字段保持原值，`completed=false`、`content=""` 是有效更新；空对象或已知字段传 `null` 返回 400。

登录并复制返回的 `data.access_token`（默认 JWT 模式则复制整个 `data` 字符串）：

```bash
curl -sS http://localhost:8808/api/auth/login \
  -H 'Content-Type: application/json' \
  -d '{"phone":"13800138000","password":"password123"}'

export TOKEN='<登录返回的 Access Token>'

curl -sS http://localhost:8808/api/notes \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"title":"first note","content":"hello","completed":true}'

# 将创建响应中的 data.id 填入 NOTE_ID
export NOTE_ID='<笔记 ID>'
curl -sS "http://localhost:8808/api/notes/$NOTE_ID" -H "Authorization: Bearer $TOKEN"

curl -sS -X PATCH "http://localhost:8808/api/notes/$NOTE_ID" \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"completed":false,"content":""}'

curl -sS 'http://localhost:8808/api/notes?page=1&pageSize=10&keyword=first&completed=false&sortBy=createdAt&sortOrder=desc' \
  -H "Authorization: Bearer $TOKEN"

curl -sS -X DELETE "http://localhost:8808/api/notes/$NOTE_ID" -H "Authorization: Bearer $TOKEN"
```

关键词最长 200 个字符，`%`、`_` 和反斜杠作为字面量匹配。排序字段白名单为 `id`、`title`、`completed`、`created_at`、`updated_at`，也支持 `createdAt` / `updatedAt`；方向为 `asc` / `desc`。默认按创建时间降序，并追加唯一 ID 排序。分页默认 1/10、每页最多 100，复用现有分页溢出保护。

示例的普通访问使用注册时传入的认证中间件。派生应用可复用已有角色中间件限制一组路由，例如：

```go
admin := api.Group("/admin", authenticate, middleware.RequireRoleMiddleware("admin"))
admin.GET("/example", adminHandler)
```

角色必须从可信账号数据签发。当前示例登录固定签发 `user`，不会提供自行提升为管理员的接口。

## 文件上传和替换存储

```bash
curl -sS http://localhost:8808/api/files \
  -H "Authorization: Bearer $TOKEN" -F 'file=@./README.md'

export FILE_KEY='<上传返回的 data.key>'
curl -fsS "http://localhost:8808/api/files/$FILE_KEY" \
  -H "Authorization: Bearer $TOKEN" -o downloaded-file
curl -sS -X DELETE "http://localhost:8808/api/files/$FILE_KEY" \
  -H "Authorization: Bearer $TOKEN"
```

只接受一个名为 `file` 的 multipart part。默认检查实际内容的 MIME 类型，不信任扩展名和客户端 Content-Type；空文件、非法文件名及畸形 multipart 返回 400，超限返回 413，类型不允许返回 415。下载带 `attachment` 和 `nosniff`，需要当前用户认证，不能通过公开静态目录绕过鉴权。

[存储接口](../internal/domain/storage/store.go) 的 `Put/Open/Delete` 都要求 owner ID。[本地实现](../internal/infrastructure/storage/local.go) 生成 128 位随机 key、按用户分目录，流式限量写入私有临时文件，在成功完成后发布。元数据与内容保存在同一对象内，目录和文件使用 0700/0600 权限。失败、取消、第二个 part、截断或超长尾随请求会清理对象。本地实现使用固定目录描述符和 no-follow 操作，拒绝符号链接与硬链接；Linux、macOS 和列出的 BSD 平台可用，其他平台需要提供替换实现。

切换对象存储时实现同一个接口，并用 `BuildRouterWithOptions` 的 `RouterOptions.Files` 注入：

```go
router := httpx.BuildRouterWithOptions(db, httpx.RouterOptions{Files: objectStore})
```

传入的后端必须执行用户隔离、内容校验、大小限制、完整消费输入，并清理失败的写入。`Open` 返回的 reader 由处理器关闭；自定义后端或 Redis 等其他资源由构造它的调用者在 HTTP 停止后关闭。标准可执行程序使用 `NewApplication` 统一创建和释放资源，替换生产后端时可在该组合入口接入。

已有 [OSS 签名组件](../internal/infrastructure/oss/oss_service.go) 和 [路径/URL 辅助组件](../internal/infrastructure/file/file_service.go) 保留给现有调用者。它们不具备完整读写、限量和隔离语义，不能直接充当新接口实现；签名逻辑可在对象存储适配器中复用。模板没有绑定某个云服务 SDK。

## 可选缓存

[Cache 接口](../pkg/cache/cache.go) 只暴露 `Get/Set/Delete`，数据为 `[]byte`；Set 的 TTL 必须为正值，默认单个 value 上限 1 MiB、key 最长 1024 字节。内存实现有 TTL、LRU、条数与字节容量限制，读写复制字节，避免共享数据被修改；Redis 实现有独立命名空间、限时操作及读取上限。

`NewApplication` 将配置选择的缓存暴露为 `Application.Cache`，关闭时释放共享 Redis 客户端；`CACHE_DRIVER=none` 时值为 nil。缓存不会自动接管认证或用户资料，业务服务按构造参数接收它。参见 [可运行缓存示例](../pkg/cache/example_test.go)。

```go
loader, err := cache.NewLoader(app.Cache, cache.LoaderOptions{Timeout: 2 * time.Second})
if err != nil {
    return err
}
key := fmt.Sprintf("catalog:v1:owner:%d:item:%d", ownerID, itemID)
value, err := loader.Get(ctx, key, time.Minute, func(loadCtx context.Context) ([]byte, error) {
    item, err := repository.Get(loadCtx, ownerID, itemID)
    if err != nil {
        return nil, err
    }
    return json.Marshal(item)
})
```

[Loader](../pkg/cache/loader.go) 复用 `singleflight`，同一进程同一 key 的并发缺失请求共享一次回源；仅 `ErrMiss` 回源，其他缓存错误按原样返回，错误结果不会缓存。共享任务有独立超时，单个调用方取消只停止自己的等待。key 必须包含租户、用户和数据版本等完整身份，回调必须遵守它的共享 context。默认最多 128 个回源任务、每 key 1024 个等待者，超限返回 `ErrBusy`。

写入数据库成功并提交事务后，调用 `cache.Delete(ctx, key)` 失效对应缓存，失败时交给业务的重试或降级策略。该简单模式不保证并发读写时的强一致性，正在进行的回源可能再次写入旧值；要求更强一致性时使用版本化 key 或业务级协调。模板的笔记示例直接读取数据库，保持权限与事务行为清晰。

多个实例通过 Redis 共享缓存，但回源合并只发生在各自进程内。自建 Redis 客户端时应启用 `ContextTimeoutEnabled`、配置有限连接/读写/连接池等待超时，并由创建方关闭客户端。模板的缓存和会话共用一个应用级 Redis 客户端，使用不同前缀。

## Refresh Token 会话认证

默认 `SESSION_ENABLED=false`，登录响应保持 `data` 为 JWT 字符串；按 `JWT_EXPIRE_DURATION` 到期，无刷新/退出接口。已有无状态 JWT 的使用方式保持兼容。

启用后，登录返回：

```json
{
  "success": true,
  "code": "SUCCESS",
  "message": "成功",
  "data": {
    "access_token": "eyJ...",
    "refresh_token": "...",
    "token_type": "Bearer",
    "expires_in": 900,
    "refresh_expires_in": 604799
  }
}
```

剩余秒数按实际签发时间取整，可能比配置 TTL 少一秒。客户端用 Access Token 调用业务接口；刷新时无需 Access Token：

```bash
curl -sS http://localhost:8808/api/auth/refresh \
  -H 'Content-Type: application/json' -d '{"refresh_token":"<当前 Refresh Token>"}'

curl -sS -X POST http://localhost:8808/api/auth/logout \
  -H "Authorization: Bearer $TOKEN"
```

每次成功刷新必须原子替换客户端保存的 Refresh Token。服务端只存随机秘密的 SHA-256 摘要，内存锁或 Redis Lua 保证原子轮换。旧 Token 重放会撤销整条会话，撤销后该会话所有 Access Token 即刻被拒绝。客户端应串行刷新；多个并发刷新也会被视为重放。刷新不会延长会话的绝对到期时间。

所有受保护路由在会话模式检查 SID、撤销状态、最新用户状态和密码摘要。登出后立即拒绝访问；改密、停用、软删除或账号不存在时，当前及其他会话在下一次请求/刷新时失效。数据库或会话存储临时故障返回 503，拒绝放行且不伪装成密码错误。账号权限数据没有被缓存。

内存会话仅适合单实例；重启会丢失。多实例使用 Redis，并为所有实例配置同一 JWT 密钥和 Redis 命名空间。启用会话模式后，无 SID 的旧 JWT 不再被受保护路由接受，用户需要重新登录；切换认证模式应作为明确的部署与客户端协议变更。

## Prometheus 运行指标

启用 `METRICS_ENABLED=true` 后，抓取 `/metrics`。生产必须设置独立的 `METRICS_TOKEN`；它不使用登录 JWT。示例抓取配置：

```yaml
scrape_configs:
  - job_name: minigo
    metrics_path: /metrics
    authorization:
      type: Bearer
      credentials_file: /etc/prometheus/minigo-metrics-token
    static_configs:
      - targets: ["minigo:8808"]
```

[指标实现](../internal/infrastructure/metrics/metrics.go) 为每个应用创建独立 registry，包含 Go/runtime、进程、数据库连接池和 HTTP 指标：

| 指标 | 含义 |
| --- | --- |
| `minigo_http_requests_total{route,method,status}` | 请求量与状态；可以计算错误率 |
| `minigo_http_request_duration_seconds` | 延迟直方图 |
| `minigo_http_rate_limited_total{route}` | 返回 429 的请求数 |
| `go_sql_*` | 数据库连接数、空闲、等待、关闭统计 |
| `go_*` / `process_*` | Go 运行时与进程状态 |

标签使用路由模板，例如 `/api/notes/:id`；未知路径统一标为 `unmatched`，非标准 HTTP 方法统一标为 `OTHER`。不会把具体 URL、用户、token 或请求 ID 写入标签。`/metrics` 抓取本身不计入业务请求指标。

示例 PromQL：

```promql
# 每秒 5xx 比例
sum(rate(minigo_http_requests_total{status=~"5.."}[5m]))
/ sum(rate(minigo_http_requests_total[5m]))

# p95 请求耗时
histogram_quantile(0.95,
  sum by (le) (rate(minigo_http_request_duration_seconds_bucket[5m])))
```

## 验证与复用

```bash
make check                  # 测试 + vet；默认不依赖外部服务
make test-race               # 全量竞态检测
make build

# 真实 PostgreSQL，测试只创建/清理随机 schema
MINIGO_TEST_DB_DSN='postgres://postgres:postgres@localhost:5432/dbname?sslmode=disable' \
make test-integration

# 再验证 Redis 会话跨应用撤销和实际缓存
MINIGO_TEST_DB_DSN='postgres://postgres:postgres@localhost:5432/dbname?sslmode=disable' \
MINIGO_TEST_REDIS_URL='redis://localhost:6379/0' \
make test-integration
```

测试账号与表只创建于临时 schema，需要数据库账号拥有创建 schema 权限；Redis 测试使用随机前缀和有界 TTL。默认 Redis 单元测试使用 miniredis，不依赖运行中的 Redis。集成测试显式启用却缺少数据库 DSN 会失败，未提供真实 Redis URL 时只跳过真实 Redis 分支。

[HTTP 集成测试](../internal/interfaces/http/integration_test.go) 覆盖三种认证/存储组合：默认 JWT、内存会话与缓存、Redis 会话与缓存。链路包含登录、用户查询、笔记 CRUD/冲突/越权/软删除、文件上传/下载/删除、Refresh Token 轮换和重放、登出跨实例撤销、改密失效与指标抓取。[仓储集成测试](../internal/infrastructure/repository/note_integration_test.go) 验证 PostgreSQL 特有的索引、ILIKE 和真实事务回滚。
