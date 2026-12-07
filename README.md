# minigo

[![CI](https://github.com/amlun/minigo/actions/workflows/ci.yml/badge.svg)](https://github.com/amlun/minigo/actions/workflows/ci.yml)
[![Go 1.23+](https://img.shields.io/badge/Go-1.23%2B-00ADD8?logo=go&logoColor=white)](go.mod)
[![OpenAPI 3.0.3](https://img.shields.io/badge/OpenAPI-3.0.3-6BA539?logo=openapiinitiative&logoColor=white)](docs/CAPABILITIES.md#openapi-与调试)
[![Docker Compose 2.20+](https://img.shields.io/badge/Docker%20Compose-2.20%2B-2496ED?logo=docker&logoColor=white)](compose.yaml)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)

基于 Gin、Bun 和 PostgreSQL 的 Go API 工程模板，按 Clean Architecture / DDD 分层。提供 JWT 登录、事务上下文、统一错误响应、分页查询、请求追踪和限流工具，并内置可选的 OpenAPI、完整笔记 CRUD、私有文件存储、内存/Redis 缓存、Refresh Token 会话和 Prometheus 指标。

默认开放登录、存活检查和就绪检查，并注册需要认证的当前用户查询、资料修改、改密接口。其余模块通过配置启用。Docker Compose 完整演示会开启所有示例，详见 [可选能力与完整示例](docs/CAPABILITIES.md)。用户注册仍作为业务处理器保留，需由派生应用决定开放策略。

## 基于模板开发

先用 GitHub 的模板功能或复制仓库创建自己的工程。当前模块名是 `minigo`；需要改名时，执行 `go mod edit -module example.com/your/app`，将 Go 源码中 import 的 `minigo/` 前缀统一替换为 `example.com/your/app/`，再运行 `go mod tidy` 和 `make check`。

用户、手机号登录、`user/admin` 角色和对象存储代码用于演示分层及扩展方式。派生项目可替换这些示例模型；新增接口在 [路由定义](internal/interfaces/http/router.go) 注册。有状态会话和 Redis 都是可选能力；多实例共享限流仍需在网关或业务层接入。

## 快速开始

最少操作的本地演示需要 Docker 和 Docker Compose 2.20+：

```bash
make dev-app           # PostgreSQL + 应用，缓存和会话使用内存
# make dev-app-redis    # 或启用 Redis 缓存与会话
curl -fsS http://localhost:8808/api/ready
```

访问 `http://localhost:8808/docs/` 调试接口，演示账号为 `13800138000 / password123`。完整演示默认登录返回 `data.access_token` 与 `data.refresh_token`；将 Access Token 填入 Authorize 后即可使用笔记和文件接口。`make dev-down` 停止环境并保留数据卷。数据库初始化只在新卷首次启动时执行；[详细步骤与 curl 示例](docs/CAPABILITIES.md) 包括宿主机开发、端口覆盖和 Redis 切换。

手动运行需要 Go 1.23+、PostgreSQL 12+。先在项目根目录执行：

```bash
go mod download
cp .env.example .env
```

若默认依赖源不可达，可以只对本次命令使用镜像：

```bash
GOPROXY=https://goproxy.cn,direct go mod download
```

示例配置使用开发模式；编辑 [.env.example](.env.example) 对应的本地配置，至少确认数据库连接：

```env
ENV=dev
PORT=8808
DB_DSN=postgres://postgres:postgres@localhost:5432/dbname?sslmode=disable
JWT_SECRET=dev_secret_change_me
JWT_EXPIRE_DURATION=24h
```

创建数据库并通过迁移命令应用初始结构：

```bash
psql -U postgres -c 'CREATE DATABASE dbname;'
make migration
make run
```

迁移文件按名字顺序执行并记录版本；查看状态或回滚最近执行的一个迁移（该文件须提供 Down），详见[数据库迁移指南](docs/MIGRATIONS.md)。现有数据库初次接入前需先核对结构并显式 baseline，工具不会自动跳过已有表。

启动会校验配置并在限定时间内连接数据库。缺少连接串、生产 JWT 密钥不合格、端口或时间配置错误时会直接报告原因，不会启动一个无法登录的服务。

```bash
curl -i http://localhost:8808/api/health
curl -i http://localhost:8808/api/ready
```

数据库初始没有用户。仅用于本地试跑时，可通过 PostgreSQL 的可选 `pgcrypto` 扩展创建下面的演示用户（扩展安装需要数据库权限）：

```sql
CREATE EXTENSION IF NOT EXISTS pgcrypto;
INSERT INTO users (id, name, phone, password, status)
VALUES (1, 'demo', '13800138000', crypt('password123', gen_salt('bf', 10)), 0);
```

然后测试登录；业务环境应通过用户服务创建实际账号：

```bash
curl -i http://localhost:8808/api/auth/login \
  -H 'Content-Type: application/json' \
  -d '{"phone":"13800138000","password":"password123"}'
```

## API 与响应

| 接口 | 用途 | 返回状态 |
| --- | --- | --- |
| `GET /api/health` | 进程存活检查 | `200` |
| `GET /api/ready` | 限时检查数据库连接，供流量就绪与部署检查使用 | `200` / `503` |
| `POST /api/auth/login` | 手机号和密码登录 | `200` / `400` / `401` / `429` / `500` |
| `GET /api/auth/me` | 查询当前用户，需要 Bearer Token | `200` / `401` / `404` / `500` |
| `PUT /api/auth/profile` | 更新当前用户资料，需要认证 | `200` / `400` / `401` / `500` |
| `PUT /api/auth/password` | 修改当前用户密码，需要认证 | `200` / `400` / `401` / `500` |

默认 JWT 模式登录成功的 `data` 是 JWT 字符串：

```json
{"success":true,"code":"SUCCESS","message":"成功","data":"eyJ..."}
```

设置 `SESSION_ENABLED=true` 后登录改为返回 Access/Refresh Token 对象，并开放刷新与退出接口；受保护路由同时检查会话撤销、账号状态和密码版本。其余可选 API 包括 `/api/notes` CRUD、`/api/files` 上传/下载/删除、`/metrics` 和 `/docs/`。所有开关、认证模式切换和请求示例见 [能力说明](docs/CAPABILITIES.md)。

校验失败、认证失败和系统故障使用对应 HTTP 错误码与统一 JSON。未知接口为 `404`，不支持的方法为 `405`，超出请求体上限为 `413`。旧的 `response.ErrorCode` 保留 HTTP 200 行为以兼容显式调用；新错误响应使用 `ErrorWithStatus` 或 `HandleError`。

每个响应携带 `X-Request-ID`。客户端可传入不超过 128 字节、仅含字母、数字、`-_.:` 的 ID；不合格的值会被替换。访问日志包含相同的 ID，服务和仓储可从请求上下文读取。

登录默认每个 IP 初始 10 次额度，每 6 秒恢复一次额度。达到上限返回 `429` 与 `Retry-After`。这是进程内限流，多副本部署需要在网关或共享存储层增加统一限流。

## 配置

环境变量优先于本地环境文件和可选配置文件，显式空值也会覆盖文件中的配置（例如清空可信代理列表）。配置文件支持 YAML、JSON、TOML，格式错误会中止启动。可直接参考 [.env.example](.env.example)。

数据库 URL 支持 `postgres://`、`postgresql://`，也保留驱动的默认主机和 Unix Socket 形式，例如 `unix://dbname/var/run/postgresql/.s.PGSQL.5432?sslmode=disable`。

HTTP 读取、写入、空闲超时及连接寿命允许设置 `0s`，遵循标准库语义：读写超时和连接寿命不设限；读取请求头和空闲超时为零时会回退到读取超时。流式接口可按需设置 `HTTP_WRITE_TIMEOUT=0s`。启动连接、就绪检查、退出等待、登录额度恢复间隔仍要求正值。

| 配置 | 说明 | 默认值 |
| --- | --- | --- |
| `ENV` | `dev` / `prod` | `prod` |
| `PORT` | 监听端口 | `8808` |
| `DB_DSN` | PostgreSQL URL，必须提供 | 无 |
| `LOG_LEVEL` | `debug` / `info` / `warn` / `error` | `info` |
| `JWT_SECRET` | 生产至少 32 字节，拒绝示例占位符 | 仅开发可用的占位符 |
| `JWT_EXPIRE_DURATION` | Token 有效期，至少 1 秒 | `1h` |
| `DB_CONNECT_TIMEOUT` | 启动连接等待时间 | `5s` |
| `DB_HEALTH_TIMEOUT` | 就绪检查等待时间 | `2s` |
| `DB_MAX_OPEN_CONNS` / `DB_MAX_IDLE_CONNS` | 最大连接数 / 空闲连接数 | `25` / `25` |
| `DB_CONN_MAX_LIFETIME` / `DB_CONN_MAX_IDLE_TIME` | 连接寿命 / 空闲寿命 | `30m` / `5m` |
| `HTTP_READ_HEADER_TIMEOUT` | 读取请求头超时 | `5s` |
| `HTTP_READ_TIMEOUT` / `HTTP_WRITE_TIMEOUT` | 读取请求 / 写入响应超时 | `15s` / `15s` |
| `HTTP_IDLE_TIMEOUT` | Keep-alive 空闲超时 | `60s` |
| `HTTP_SHUTDOWN_TIMEOUT` | 优雅退出等待时间 | `10s` |
| `HTTP_MAX_BODY_BYTES` | 请求体最大字节数，覆盖分块请求 | `1048576` |
| `CORS_ALLOWED_ORIGINS` | 逗号分隔的完整 Origin | 空；开发允许任意 Origin，生产不启用跨域 |
| `TRUSTED_PROXIES` | 逗号分隔的可信代理 IP / CIDR | 空，忽略转发 IP 头 |
| `LOGIN_RATE_LIMIT_CAPACITY` | 单 IP 初始登录额度 | `10` |
| `LOGIN_RATE_LIMIT_INTERVAL` | 恢复一个登录额度的时间 | `6s` |
| `SNOWFLAKE_NODE_ID` | 多实例需分配不同的 0–1023 节点号 | `1` |

可选模块的配置表和行为见 [功能开关](docs/CAPABILITIES.md#功能开关)。普通运行默认不连接 Redis、不创建上传目录、不启用文档/示例/指标。启用文件模块时需同时提高请求体上限；生产启用指标时需配置独立采集密钥。

生产部署至少设置：

```env
ENV=prod
JWT_SECRET=<使用 openssl rand -hex 32 生成随机密钥>
DB_DSN=postgres://<实际连接信息>
CORS_ALLOWED_ORIGINS=https://app.example.com
# 如果流量来自反向代理，仅填写实际受信任的地址：
TRUSTED_PROXIES=127.0.0.1/32
```

跨域响应暴露请求 ID 和重试等待头，并设置 `Vary: Origin`。开启凭据时，显式 `*` 会回显请求 Origin；生产建议列出实际前端域名。

## 开发与验证

```bash
make run         # 开发运行
make build       # 编译到 build/minigo
make test        # 单元与回归测试，不依赖运行中的 PostgreSQL
make vet         # 静态检查
make check       # test + vet
make test-race   # 竞态检查，需要本机 C 工具链
make fmt         # 格式化
make tidy        # 整理依赖
make migration          # 应用待执行的数据库迁移（也可 make migrate）
make migration-status   # 查看迁移状态
make migration-rollback # 回滚最近执行的一个迁移（须有 Down）
```

回归测试覆盖 JWT、会话旋转/重放/撤销、用户密码、笔记服务/SQL/HTTP、文件隔离与限量、内存/Redis 缓存、配置、指标和 HTTP 异常处理。默认测试不依赖外部服务；Redis 使用 miniredis。`make test-integration` 通过显式 `MINIGO_TEST_DB_DSN` 连接真实 PostgreSQL，并只创建/清理随机 schema；提供 `MINIGO_TEST_REDIS_URL` 可额外验证真实 Redis。完整命令见 [集成验证](docs/CAPABILITIES.md#验证与复用)。

可单独运行微基准；模板审查、兼容性说明与实测数据见 [审查记录](docs/REVIEW.md)。[持续集成](.github/workflows/ci.yml) 在 Go 1.23.x 和 stable 上执行测试、vet、race 和构建，并配置 PostgreSQL/Redis 集成验证及 Compose 配置检查。

```bash
go test ./internal/interfaces/middleware ./pkg/validator \
  -run '^$' -bench 'Benchmark(TokenBucketAllow|RateLimiterManagerAllow|IsIP)$' -benchmem
```

## 分层与扩展

```text
cmd/server/                  应用入口、连接池、HTTP 生命周期
cmd/migrate/                 数据库迁移、版本状态与单步回滚
internal/domain/             实体、仓储接口、领域错误和服务
internal/application/        用例编排
internal/infrastructure/     Bun 仓储、事务、配置、JWT、日志、存储
internal/interfaces/         HTTP 路由、处理器、DTO、中间件、响应
pkg/                         查询过滤器、校验器、工具函数
migrations/                  SQL 迁移
```

添加接口时，定义实体和仓储、编写应用服务、DTO 与处理器，最后在 [路由定义](internal/interfaces/http/router.go) 中注册。详细示例见 [功能说明](docs/FEATURES.md) 和 [工程指南](CLAUDE.md)。

```go
var req dto.PageSortRequest
if !middleware.ValidateAndBindQuery(c, &req) {
    return
}
qb := query.NewQueryBuilder().
    Like("name", keyword).
    Order("created_at", true).
    Paginate(req.GetPage(), req.GetPageSize())
q := qb.Apply(db.NewSelect().Model(&users))
if err := q.Scan(c.Request.Context()); err != nil {
    middleware.HandleError(c, err)
    return
}
response.Ok(c, users)
```

查询列名由 Bun 引用与转义，运算符通过白名单验证。对外开放的筛选和排序字段仍应使用业务白名单限制；列名参数应当是字段名，SQL 表达式请显式使用 Bun 原生 API。空 `IN` 返回空结果，分页大小默认 10、最大 100，偏移量边界会被检查。

事务中通过上下文传播同一 DB/Tx：

```go
err := txManager.InTx(ctx, func(txCtx context.Context) error {
    user, err := userRepo.GetForUpdate(txCtx, userID)
    if err != nil {
        return err
    }
    user.Name = "new name"
    return userRepo.Update(txCtx, user)
})
```

`BunUserRepository.Update` 更新完整的可变用户状态，应先读取用户再修改字段；空密码会被拒绝。直接使用 Bun 的 `Column/Set` 做局部更新时，无需加载密码。修改密码使用 `user.SetPassword(plaintext)` 并检查错误；已加载的哈希在资料更新时保持原值。密码不能超过 bcrypt 的 72 字节上限，超限会返回验证错误。

JWT 接受应用定义的非空角色，`RequireRoleMiddleware("editor", "admin")` 按路由声明允许的角色。当前示例用户没有角色字段，登录签发普通 `user` 角色；派生项目引入角色模型后，应从可信存储读取角色再签发 token。

## 部署

```bash
make build
bash ./deploy.sh start
bash ./deploy.sh status
bash ./deploy.sh health-check
bash ./deploy.sh stop
```

[部署脚本](deploy.sh) 默认使用本项目目录、`build/minigo`、PID 文件及日志文件。支持 `APP_HOME`、`APP_BINARY`、`APP_PID`、`APP_OUT`、`APP_PORT`、`APP_START_TIMEOUT`、`APP_STOP_TIMEOUT` 环境变量。自定义路径请使用绝对路径；如果只在本地环境文件中修改端口，运行脚本时也传入 `APP_PORT`。

脚本拒绝在已被占用的端口启动新实例，等待 `/api/ready` 时同时核对新进程 PID；停止时只向 PID 文件中且命令匹配的进程发送 SIGTERM。服务停止接收新连接后等待进行中的请求完成；超时会关闭连接。脚本停止等待时间应大于 `HTTP_SHUTDOWN_TIMEOUT`。

## 许可证

MIT，见 [LICENSE](LICENSE)。
