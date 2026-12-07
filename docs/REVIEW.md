# minigo 模板审查与复用说明

minigo 为派生应用提供 Go API 开发基础。本次审查聚焦默认行为、公共工具和可复制的开发流程；用户、手机号登录和角色常量是示例模型。下述原始审查未升级依赖版本；后续可选能力补充使用了 Redis 与 Prometheus 客户端，最终行为和验证见文末及 [能力说明](CAPABILITIES.md)。

## 已修复的问题

| 优先级 | 原问题及触发方式 | 当前行为与实现 |
| --- | --- | --- |
| P1 | 用户读取后修改资料，更新钩子再次 bcrypt 已保存的哈希，导致原密码失效 | 通过实例级写入/扫描钩子区分已保存哈希与新明文；增加可返回错误的 `SetPassword`，批量写入逐用户处理。见 [用户实体](../internal/domain/entity/user.go) 和 [Bun 仓储回归测试](../internal/infrastructure/repository/user_repository_test.go) |
| P1 | bcrypt 超长输入的错误被忽略；创建用户时哈希在数据库事务中执行 | 拒绝空密码和超过 72 字节的输入；创建用户先完成哈希再进入事务，减少连接占用。见 [用户服务](../internal/application/service/user_service.go) |
| P1 | 生产配置可继续使用公开的 JWT 占位密钥，解析时不强制过期时间及有效身份 | 生产要求至少 32 字节且非占位密钥；解析仅接受 HS256，要求正用户 ID、非空角色、`iat`、`exp`，验证有效时间。见 [配置](../internal/infrastructure/config/config.go) 和 [JWT](../internal/infrastructure/auth/jwt.go) |
| P1 | 登录与改密把数据库故障误报为用户不存在，并可能对 nil 用户操作 | 仅将真实不存在映射为用户错误；保留系统故障 cause；统一错误账号/密码的登录响应；拒绝停用和删除用户登录。见 [认证服务](../internal/application/service/auth_service.go) 和 [用户服务](../internal/application/service/user_service.go) |
| P1 | 查询过滤器直接拼接列名与运算符，外部字段传入后可能改变 SQL 结构 | 列名使用 `bun.Ident`，运算符使用白名单；非法运算符使查询明确失败。空 `IN` 生成恒假条件，防止忽略条件后返回全表。见 [过滤器](../pkg/query/filter.go) |
| P1 | 分页乘法可溢出；即便 Go int 未溢出，Bun 内部 int32 转换仍可能丢失或回绕 OFFSET | DTO 和过滤器统一检查当前 Bun 的 int32 边界，极值饱和到 2147483647；测试直接断言最终 SQL。见 [分页 DTO](../internal/interfaces/dto/pagination.go) 和 [SQL 边界测试](../pkg/query/filter_test.go) |
| P1 | 限流清理无锁读取桶时间；自定义限流器状态无界；无效速率可导致除零 | 同步访问桶状态，限制 10000 个独立 key，超额 key 共用溢出桶；长 key 哈希后存储；每次增量检查一项，移除后台清理协程。无效参数拒绝请求。见 [限流器](../internal/interfaces/middleware/rate_limiter.go) |
| P1 | 登录未接入限流，Gin 默认信任转发 IP 可使后续按 IP 限流被绕过 | 登录接入可配置限流，默认初始 10 次、每 6 秒恢复一个额度；明确配置可信代理后才读取转发 IP。429 包含 `Retry-After`。见 [路由](../internal/interfaces/http/router.go) |
| P1 | HTTP 没有读取/写入等超时和请求体上限；退出未等待进行中的请求 | 使用显式 `http.Server` 配置超时；默认请求体上限 1 MiB，支持分块请求；SIGINT/SIGTERM 触发限定时间内优雅退出。见 [入口](../cmd/server/main.go)、[生命周期测试](../cmd/server/main_test.go) 和 [请求体限制](../internal/interfaces/middleware/body_limit.go) |
| P1 | 数据库创建句柄即视为连接成功；连接池没有显式上限 | 启动限时 Ping，失败时清理资源并停止启动；设置连接数、空闲数和连接寿命；新增 `/api/ready`，数据库不可用返回 503。见 [入口](../cmd/server/main.go) 和 [路由](../internal/interfaces/http/router.go) |
| P1 | 未知错误直接作为响应正文；数据库详情、JSON 绑定错误可能包含敏感值 | 客户端接收稳定的通用系统错误；数据库日志记录 SQLSTATE/错误类型，绑定错误不记录原始输入；登录响应禁止缓存。见 [响应](../internal/interfaces/response/response.go)、[仓储错误转换](../internal/infrastructure/repository/errors.go) 和 [认证处理器](../internal/interfaces/http/handlers/auth_handler.go) |
| P2 | 两层 recovery 使 panic 被内层默认处理，统一 JSON 被绕过 | 仅保留自定义恢复，记录一次结构化堆栈并返回统一 500；404/405 同样使用 JSON。见 [路由](../internal/interfaces/http/router.go) |
| P2 | 参数绑定失败仍返回 HTTP 200，通用验证没有中止后续处理 | 校验错误返回 400 并 Abort，超大请求返回 413；保留显式调用 `ErrorCode` 的旧语义。见 [验证辅助](../internal/interfaces/middleware/validation_helper.go) |
| P2 | 请求 ID 未进入访问日志，跨域客户端无法读取追踪头；ID 可任意增长 | 校验 ID 字符和长度，传播到请求上下文；访问日志携带 ID；CORS 允许传入并暴露追踪/重试头，设置缓存的 Origin 差异。见 [追踪](../internal/interfaces/middleware/request_id.go) 和 [CORS](../internal/interfaces/middleware/cors.go) |
| P2 | IPv4 正则接受 `999.999.999.999`，不支持 IPv6；密码长度按字节计数 | 使用标准库地址解析，密码最短长度按字符计数。见 [验证器](../pkg/validator/validator.go) |
| P2 | 构建产物名称、部署目录、健康路径互不匹配；停止脚本按名称搜索并反复 SIGKILL | 统一构建产物为 `build/minigo`；脚本默认项目目录，使用 PID 文件并核对命令；通过 `/api/ready` 检查启动，以 SIGTERM 停止并限时等待。见 [Makefile](../Makefile) 和 [部署脚本](../deploy.sh) |

配置、启动、演示账号、部署和接口范围已在 [README](../README.md) 与 [配置示例](../.env.example) 中说明。另新增 [GitHub Actions](../.github/workflows/ci.yml)，在 Go 1.23.x 和 stable 上执行测试、vet、race 和构建；远端工作流尚未运行。

## 验证结果

本机为 macOS arm64、Apple M5 Pro，Go 1.27.3。以下检查全部通过：

- `make check`：全量测试（CGO 关闭）与 `go vet ./...`。
- `make test-race`：全量竞态检查（CGO 开启），包括并发 Allow/Reset/Cleanup。
- `make build`：关闭 CGO 编译服务二进制。
- `bash -n deploy.sh`、`gofmt -l cmd internal pkg`、`git diff --check`。
- 实际二进制启动冒烟：无效配置退出并同时指出 DB/JWT 配置；数据库不可达时退出，日志不暴露测试密码。
- HTTP 回归：panic JSON、404/405、存活/未就绪、分块大请求、跨域预检、伪造转发 IP 无法刷新登录额度。
- Bun 回归：扫描后更新保持哈希、显式改密只哈希一次、批量插入、唯一约束错误和系统错误传播。
- 生命周期回归：停机等待进行中的请求正常返回。

最初审查新增 17 个回归/基准测试文件。该阶段数据库测试使用标准库驱动替身配合真实 Bun 构造/扫描流程，当时尚未准备可用的 PostgreSQL/Docker 工具，因此未运行真实数据库迁移和端到端数据库负载测试；后续真实 PostgreSQL 验证见文末。部署脚本另通过占用端口不覆盖 PID、新进程启动失败不误报就绪的冒烟检查；完整生产进程管理仍应在目标环境验证。

## 性能实测

同一进程配置下执行 `-benchmem -count=3`，表内为三次结果中位数，单位 ns/op：

| 微基准 | 原实现 | 当前实现 | 当前分配 |
| --- | ---: | ---: | ---: |
| 合法 IPv4 校验 `192.168.100.200` | 109.5 | 13.31 | 0 B / 0 alloc |
| 单个令牌桶 Allow | 33.76 | 35.71 | 0 B / 0 alloc |
| 限流管理器，1 个已存在 key | — | 80.76 | 0 B / 0 alloc |
| 限流管理器，1000 个已存在 key | — | 79.51 | 0 B / 0 alloc |
| 限流管理器，10000 个已存在 key | — | 83.17 | 0 B / 0 alloc |

合法 IPv4 校验约快 8.2 倍。单桶增加最近活动时间等准确性处理后约增加 5.8% 耗时；限流的主要改进是并发正确、状态内存有界、补令牌准确、无需后台清理。非法 IP 的标准库错误路径测得 48 B / 1 alloc，并非所有输入都零分配。

这些结果不代表真实 HTTP 吞吐，也没有证明数据库查询延迟下降。连接池默认 25 个连接应按目标 PostgreSQL 容量及实际负载调优。

复现：

```bash
go test ./internal/interfaces/middleware ./pkg/validator \
  -run '^$' -bench 'Benchmark(TokenBucketAllow|RateLimiterManagerAllow|IsIP)$' \
  -benchmem -count=3
```

## 行为兼容性

- 生产启动必须显式提供数据库 URL 和合格 JWT 密钥；原隐式数据库、公开密钥不再可用。
- JWT 必须有 `iat`、`exp`，且仅接受 HS256；外部手工签发的旧 token 需要重新签发。非正 TTL 不再静默替换成 24 小时，配置有效期至少为 1 秒。
- 参数绑定错误变为 HTTP 400，登录失败为 401；客户端应同时处理 HTTP 状态及业务码。
- 生产跨域来源和可信代理均需显式配置；请求体默认限制 1 MiB。
- 列名参数只表示标识符，复杂 SQL 表达式应使用 Bun 原生 API；非法运算符报查询错误，空 IN 为零结果。
- `BcryptPassword` 现在返回 error；需要保存或传递该方法函数值的代码要调整相应签名。常规密码修改推荐调用 `SetPassword` 并检查错误。

## 模板复用复审

按派生项目复用场景，进一步修正并补充了回归验证：

- JWT 和 `RequireRoleMiddleware` 接受应用定义的非空角色；权限由路由传入的角色列表控制，`user/admin` 仅为示例。
- Bun `Column/Set` 局部更新无需加载密码；完整用户仓储更新拒绝空密码，防止清空已有哈希。
- 通用 `Where` 的 `IN/NOT IN` 为 `bun.In` 值补齐 SQL 括号。
- 数据库配置保留驱动支持的默认主机和 Unix Socket URL；HTTP 及连接寿命参数保留标准库零值语义。
- 显式空环境变量可以清空配置文件中的代理和跨域列表。
- 部署启动先检查端口占用，并在等待就绪时核对新进程 PID，防止误认旧实例。

## 派生应用按需扩展

这些能力由业务需求和部署方式决定，并非模板默认缺陷：

- **会话策略：** 现已提供可选的 Refresh Token、轮换/重放检测及撤销存储；按业务决定是否启用，见 [会话认证说明](CAPABILITIES.md#refresh-token-会话认证)。默认 JWT 模式保持兼容。
- **共享限流：** 进程内限流适用于单实例示例；多副本可在网关或共享存储实现统一策略。
- **数据库集成验证：** 默认测试不要求运行数据库；已提供真实 PostgreSQL/Redis 的可选集成测试，按 [验证命令](CAPABILITIES.md#验证与复用) 接入目标环境后，可进一步补充负载验证。
- **游标分页：** OFFSET 边界已有保护；大数据量列表可改为稳定排序和游标分页。
- **架构接口：** 当前实体使用 Bun 标签和钩子，适用于 Bun 技术栈；需要切换基础设施时再提取 TokenIssuer、TransactionManager 等接口。

## 可选能力交付复验

已补齐 [能力说明](CAPABILITIES.md) 中的七项实现：随二进制嵌入的 OpenAPI、完整笔记 CRUD、Docker Compose 本地环境、私有文件存储、内存/Redis 缓存、Refresh Token 会话及 Prometheus 指标。该阶段尚未引入迁移命令；后续已补充独立的版本管理与回滚工具，见下方迁移复验及 [迁移指南](MIGRATIONS.md)。HTTP 启动仍不会自动修改表结构；示例表和演示数据使用独立初始化 SQL。

本机复验环境为 macOS arm64、Go 1.27.3，真实依赖使用隔离的 PostgreSQL 18.7 和 Redis 8.12.1。完成并通过：

- `make check`、`make test-race`、`make build`。
- `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build`：验证容器目标平台编译。
- `make test-integration`（显式设置 PostgreSQL DSN 和 Redis URL）：笔记仓储事务/索引/查询，以及 JWT、内存会话、Redis 会话三种 HTTP 组合。
- 完整业务链路：登录、当前用户、笔记 CRUD/冲突/越权/软删除、文件上传/下载/删除、缓存回源和失效、刷新轮换与旧令牌重放、跨应用实例登出撤销、改密失效、指标认证和抓取。
- 最终可执行文件实际监听冒烟：数据库与 Redis 就绪检查、嵌入文档、可选路由鉴权、Prometheus 抓取。
- `gofmt -l`、`git diff --check`、文档本地链接检查，以及 Compose/CI YAML 解析与初始化路径校验。

新增 19 个测试文件，并扩充 JWT、配置等现有测试。真实数据库测试只创建/删除随机 schema，验证后不存在残余测试 schema；临时数据库、Redis 和应用进程均在验证完成后停止。

本机没有 Docker 命令，因此尚未实际构建/运行 Docker 镜像或 Compose 栈。CI 已配置 PostgreSQL 16/Redis 7 集成验证、Compose 配置检查与完整演示镜像构建/启动；这些新增远端步骤尚未运行。Swagger UI 从固定版本 CDN 加载，离线时可使用嵌入 JSON。

## 数据库迁移复验

新增独立的 [迁移命令](../cmd/migrate/main.go) 和 [迁移执行器](../internal/infrastructure/migration/runner.go)，复用配置与 pgdriver，未增加依赖。`make migration` / `make migrate` 执行待应用版本，另有状态与单步回滚入口。逐文件事务将 SQL 与历史记录一同提交，会话级 advisory lock 串行化同一 schema 的迁移，取消或结束时丢弃专用数据库连接以释放锁。

已在 macOS arm64、Go 1.27.3、隔离 PostgreSQL 18.7 上验证：

- `make check`、`make test-race`、`make build` 通过；最终超时错误修正后再次通过 `make check`，并将迁移命令与真实数据库测试在 `-race -count=3` 下重复验证通过。
- `make test-integration` 已包含迁移包，与仓储和 HTTP 的 PostgreSQL 集成测试一起通过。本轮未设置 Redis URL，真实 Redis 分支跳过；Redis 的既有验证见上节。
- 真实迁移覆盖顺序/幂等、美元引用函数与多语句、Up 失败、Down 失败、历史写入失败的事务原子性、缺失历史源文件、无 Down、并发去重、锁等待超时及主动取消。
- 原始 `001_init.sql` 可在空 schema 执行；直接初始化后应用 Compose baseline，再运行迁移不会重复建表。单独构建的迁移二进制已冒烟验证帮助、状态、重复执行，以及初始无 Down 版本的拒绝回滚行为；`make migration` 也在隔离空库上实际运行成功。
- 迁移命令在 JWT 密钥为空、HTTP 端口不合法时仍可正常执行，数据库配置错误输出不包含 DSN 凭据。迁移工具本机构建及 Linux amd64 交叉编译通过；文档本地链接、初始化文件路径、Go 格式与 `git diff --check` 通过。

新 Compose 卷在初始化完成后登记 `001_init.sql`；旧卷需要按 [迁移指南](MIGRATIONS.md) 核对结构并显式 baseline。本轮验证了 SQL 衔接，未在 Docker 中实际运行 Compose。

### 提交前独立复核

独立复核发现并修复两项问题，均先用回归测试复现：

- 初次 PostgreSQL 握手或 Ping 阻塞时，取消命令原本要等待连接超时。现在拨号成功后即注册命令取消回调以关闭连接，保留可识别的取消错误；测试分别模拟阻塞握手与阻塞 Ping。
- 前一迁移的会话级 `SET search_path` 原本会影响下一文件，可能将后续表建入临时 schema，却仍记录为已应用。现在每个 Up/Down 事务都恢复命令开始时的完整 `search_path`；真实 PostgreSQL 回归确认后续表保留在原 schema。

最终 `make check`、`make test-race`、`make test-integration`、服务与迁移二进制构建均通过；命令测试与迁移集成测试在 `-race -count=3` 下通过。构建后的 CLI 在隔离空库完成帮助、状态、首次执行、幂等、无 Down 拒绝回滚及可逆 Up/Down 冒烟验证。初始 `001_init.sql` 保持原有内容，回滚说明已明确为最近执行的一个版本必须提供 Down。
