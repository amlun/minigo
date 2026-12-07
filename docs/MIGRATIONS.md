# 数据库迁移

minigo 提供 PostgreSQL SQL 迁移命令，用于按序执行带版本记录的数据库变更。HTTP 服务不会在启动时自动迁移；请在部署阶段显式执行迁移，再启动服务。该命令只依赖 PostgreSQL 连接配置，不要求 JWT 密钥、HTTP 端口或 Redis。

## 配置与命令

迁移命令通过 `config.Load()` 读取环境变量和项目 `.env` 中的 `DB_DSN`、`DB_CONNECT_TIMEOUT`。`DB_DSN` 支持 `postgres://`、`postgresql://` 和 PostgreSQL Unix socket URL；连接等待时间由正值的 `DB_CONNECT_TIMEOUT` 限制。迁移历史表位于 PostgreSQL 当前 `search_path` 的 `current_schema()`，执行前请确认连接指向预期的 schema。单次迁移操作另有总超时，包含等待其他迁移进程所持 advisory lock 的时间。

```bash
# 初始化 .env 并确认 DB_DSN 指向目标数据库
cp .env.example .env

# 默认目录 migrations，默认操作 up
make migration

# 查看状态；应用过的、待执行的以及本地缺失的文件都会列出
make migration-status

# 回滚最近成功执行的一个迁移（该文件必须提供 Down）
make migration-rollback
```

Make 目标也提供同义名称：`make migrate`、`make migrate-status`、`make migrate-rollback`。目录与总超时可通过 Make 变量覆盖：

```bash
MIGRATIONS_DIR=./db/migrations MIGRATION_TIMEOUT=10m make migration
MIGRATIONS_DIR=./db/migrations make migration-status
```

默认值分别是 `MIGRATIONS_DIR=migrations` 和 `MIGRATION_TIMEOUT=5m`。CLI 语法为 `go run ./cmd/migrate [up|migrate|status|rollback] [--dir migrations] [--timeout 5m]`；参数 `--dir`、`--timeout` 可放在命令前后：

```bash
go run ./cmd/migrate
go run ./cmd/migrate status
go run ./cmd/migrate --dir ./db/migrations --timeout 10m status
go run ./cmd/migrate rollback --timeout 10m --dir ./db/migrations
```

不写子命令等同于 `up`，`migrate` 是 `up` 的别名。`status` 若发现历史表尚不存在，会先创建空的 `schema_migrations` 表；随后显示 `applied`、`pending`，并显示数据库记录了但当前目录缺少源文件的 `missing` 版本。出现 missing 时，`up` 和 `rollback` 都会拒绝继续；请先恢复原文件，不要删除历史记录来绕过保护。

## 编写迁移文件

工具只读取指定目录的直接子项，按文件名的字典序执行所有普通 `.sql` 文件。文件名就是历史版本标识，创建后应保持不变；建议使用递增前缀，例如 `002_add_status.sql`。历史记录按文件名判断是否执行，不计算 SQL 内容校验和；已应用文件不要改写，后续变更应新增文件。纯 SQL 文件完整内容就是 Up 操作，因此既有 [初始用户表 SQL](../migrations/001_init.sql) 无需加标记。

需要提供可回退操作时，用独占一整行的标记分隔 Up 与 Down：

```sql
-- +migrate Up
ALTER TABLE users ADD COLUMN nickname TEXT;

-- +migrate Down
ALTER TABLE users DROP COLUMN nickname;
```

标记必须精确为 `-- +migrate Up` 和 `-- +migrate Down`，先 Up 后 Down；每个最多出现一次。标记前不能有可执行 SQL。注释、字符串和函数体里的相似文本不会被当作标记。空 Up、空 Down、非法顺序和不支持的标记都会报错；带 Down 标记的文件必须包含可执行 Down SQL。每个 Up 或 Down 在单独事务中执行，并与版本记录的增删一起提交；不要在文件中自行写 `BEGIN`、`COMMIT`、`ROLLBACK` 等事务控制语句，也不要使用 psql 元命令。

迁移命令通过同一数据库会话上的 PostgreSQL advisory lock 串行化执行；等待锁的时间计入 `--timeout`。每个 Up/Down 事务开始时恢复命令最初的 `search_path`，文件内的路径变更不会影响下一个文件；其他临时参数也应使用 `SET LOCAL`，避免留下会话状态。每个迁移独立提交：如果一个文件失败，该文件及其历史记录会回滚，之前成功提交的文件仍然保留。再次运行会跳过已记录的版本。文件中只能使用允许在事务内执行的 SQL；`CREATE INDEX CONCURRENTLY`、`VACUUM`、`CREATE DATABASE` 等操作需单独安排，不支持关闭迁移事务。

`rollback` 只执行按 `applied_at` 最近、同时间按版本名排序最后的一项迁移的 Down，并在同一事务中删除该版本记录。没有历史时会报告无事可回退；最近版本没有非空 Down 时会报错且保持数据库历史不变，不会跳过该版本去回退更早的迁移。现有 `001_init.sql` 是纯 SQL，没有 Down，因此不能通过此命令回退。

## 新数据库、Compose 与已有数据库

在一个全新的空数据库上，先建库，再运行 `make migration`；工具会执行 `001_init.sql` 并记录版本。接着可启动 HTTP 服务：

```bash
psql -U postgres -c 'CREATE DATABASE dbname;'
make migration
make run
```

全新 Docker Compose 数据卷首次初始化时，PostgreSQL 镜像按顺序执行用户表、笔记示例表和演示账号 SQL，最后由 `docker/migrations.sql` 创建历史表并登记 `001_init.sql`。这避免迁移工具在已初始化的 `users` 表上再次执行初始建表脚本。笔记示例表仍由独立的 `examples/notes/schema.sql` 初始化，不属于版本化迁移目录。

PostgreSQL 镜像的初始化脚本只对新数据卷执行。升级 minigo 或 Compose 配置不会自动给已有数据卷创建迁移历史表；如果已有数据库是通过旧版 Compose 或手工执行 `001_init.sql` 初始化的，首次使用迁移工具前必须先核对数据库结构。

仅在确认目标数据库已完整应用 `migrations/001_init.sql` 且结构与该文件一致时，才可将其 baseline 登记为已应用。可在目标数据库执行：

```sql
BEGIN;
CREATE TABLE IF NOT EXISTS schema_migrations (
    version TEXT NOT NULL PRIMARY KEY,
    applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
INSERT INTO schema_migrations (version) VALUES ('001_init.sql')
ON CONFLICT (version) DO NOTHING;
COMMIT;
```

这段 SQL 只写入迁移历史，不会检查或创建 `users` 表。若无法确认 `001_init.sql` 已完整应用，切勿登记 baseline；先备份并检查实际表结构，再制定显式的数据修复或迁移方案。迁移命令不会因表已存在而自动将版本标为 applied，也不会替已有数据库自动补做 baseline。

## 安全与运维建议

- 对生产数据库先做可恢复备份，在相同 PostgreSQL 主版本的副本上预演；执行期间会持有会话级 advisory lock。
- 迁移文件一旦在任何环境成功应用，就不要原地改写或删除；新增变更使用新文件名。
- `status` 可以用于部署前检查，但会在首次使用时建立空的历史表；它不会修复缺少的历史版本。
- 运行 `rollback` 前检查对应 Down 的数据影响。Down 是应用编写者提供的 SQL，并不保证能恢复已丢失的数据。
- Compose 新卷的 `004_migrations.sql` 只登记 `001_init.sql`。笔记示例 SQL 和演示账号不在迁移历史内；已有数据卷若缺少笔记表，仍需按需显式执行 `examples/notes/schema.sql`。
