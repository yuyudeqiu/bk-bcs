# 本地部署 DocumentDB + PostgreSQL

用 Docker Compose v2 和 OpenSSL 即可启动一个单机实例。镜像内含 PostgreSQL 17、DocumentDB 扩展和 Mongo 兼容网关。示例只绑定本机，使用同一开发账号读写和复制，关闭客户端 TLS，仅用于隔离联调。

## 1. 启动并开启逻辑复制

使用同目录的 [compose.documentdb.yaml](compose.documentdb.yaml)。从仓库根目录进入 `docs/features/bcs-storage` 后执行以下命令。首次生成的密码需自行保管，已有卷请先导出原来的 `DOCDB_PASSWORD`。端口冲突时提前设置 `DOCDB_MONGO_PORT` 和 `DOCDB_PG_PORT`。

```bash
export DOCDB_PASSWORD="${DOCDB_PASSWORD:-$(openssl rand -hex 18)}"
dc() { docker compose -p bcs-docdb-demo -f compose.documentdb.yaml "$@"; }
admin_sql() {
  dc exec -T docdb psql -X -h 127.0.0.1 -p 9712 -U documentdb -d postgres -v ON_ERROR_STOP=1
}
dc up -d --wait
admin_sql <<'SQL'
ALTER SYSTEM SET wal_level = 'logical';
ALTER SYSTEM SET max_replication_slots = 16;
ALTER SYSTEM SET max_wal_senders = 16;
ALTER SYSTEM SET max_slot_wal_keep_size = '2GB';
ALTER ROLE docuser LOGIN REPLICATION;
SQL
dc restart docdb
dc up -d --wait
```

## 2. 准备示例集合

同一终端继续执行。先建集合，再查出底层表名。下例只发布 `demo.items`，只为这张表开启完整旧行记录。

```bash
admin_sql <<'SQL'
SHOW wal_level;
SELECT documentdb_api.create_collection('demo','items')
WHERE NOT EXISTS (SELECT 1 FROM documentdb_api_catalog.collections
                  WHERE database_name='demo' AND collection_name='items');
SELECT 'CREATE PUBLICATION demo_pub'
WHERE NOT EXISTS (SELECT 1 FROM pg_publication WHERE pubname='demo_pub') \gexec
SELECT format('ALTER TABLE documentdb_data.documents_%s REPLICA IDENTITY FULL', collection_id)
FROM documentdb_api_catalog.collections
WHERE database_name='demo' AND collection_name='items' \gexec
SELECT format('ALTER PUBLICATION demo_pub ADD TABLE documentdb_data.documents_%s', collection_id)
FROM documentdb_api_catalog.collections
WHERE database_name='demo' AND collection_name='items'
  AND NOT EXISTS (SELECT 1 FROM pg_publication_tables WHERE pubname='demo_pub'
                  AND schemaname='documentdb_data' AND tablename='documents_' || collection_id) \gexec
SELECT tablename FROM pg_publication_tables WHERE pubname='demo_pub';
SQL
export MONGO_URI="mongodb://docuser:${DOCDB_PASSWORD}@127.0.0.1:${DOCDB_MONGO_PORT:-10260}/demo?authSource=admin&directConnection=true"
export PG_DSN="postgres://docuser:${DOCDB_PASSWORD}@127.0.0.1:${DOCDB_PG_PORT:-9712}/postgres?sslmode=disable"
```

预期看到 `logical` 和 `documents_<编号>`。应用从环境读取以上两个地址。日常用 `dc down` 停止并保留卷，使用原密码和 `dc up -d --wait` 再启动。新建或重建业务集合后，按需重新配置发布和 FULL。

## 3. 验证订阅

启动[最小订阅示例](documentdb-changestream.md#32-最小订阅示例)，另一个终端用同一组连接变量执行以下命令（需要 mongosh）。

```bash
mongosh "$MONGO_URI" --quiet --eval '
  const id = db.items.insertOne({x: 1}).insertedId
  db.items.updateOne({_id: id}, {$set: {x: 2}})
  db.items.deleteOne({_id: id})
'
```

预期依次收到 insert、update、delete。可用以下 SQL 检查槽是否活跃，并在有写入时重复观察确认位置。

```bash
admin_sql <<'SQL'
SELECT slot_name, active, wal_status, confirmed_flush_lsn FROM pg_replication_slots;
SQL
```

## Kubernetes 部署选择

DocumentDB 官方 Operator 的 Helm Chart `1.2.2` 要求 Kubernetes ≥ 1.32，dev86 为 1.23.17，无法直接安装该版本。可用 `helm show chart oci://ghcr.io/documentdb/documentdb-operator --version 1.2.2` 核对。

旧集群可先用单副本 StatefulSet、PVC、Secret 和两个 ClusterIP Service，启动时配置逻辑复制，集合创建后再用 Job 初始化发布。dev86 默认存储类需预建 PV。共享环境需分离业务与复制账号，限制 PG 端口来源，启用 TLS，配置日志轮转和磁盘告警。单副本不提供高可用。
