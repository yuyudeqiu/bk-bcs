# Go 应用从 MongoDB 迁移到 DocumentDB + PostgreSQL 的适配方案

## 1. 方案概述

本文以 BCS 和 CMDB 为例，假设 DocumentDB 及其底层 PostgreSQL（PG）已部署。本地联调可先按[部署指南](documentdb-local.md)准备示例集合和发布。先在项目中搜索 `Watch(` 和 `$changeStream`，再检查是否有独立的数据同步组件。

### 1.1 普通读写

保留 Mongo Go Driver 和现有数据访问层，将连接地址切到 DocumentDB 的 Mongo 兼容网关。**只做增删改查的服务无需引入 `pgchangestream`**，重点验证连接、认证和实际使用的数据库操作。

### 1.2 变更订阅

目标网关不支持原生 `$changeStream` 时，将底层 Watch 替换为 `pgchangestream`。SDK 直连 PG，通过逻辑复制读取变更，并转换为 Go 事件。上层可以保留原有的事件分发、缓存更新和业务处理逻辑。

## 2. MongoDB 客户端适配

### 2.1 连接地址与数据库名称

两个入口必须指向同一份数据。以下端口和库名仅供示例，实际值以目标环境为准。

| 用途 | 连接示例 | 数据库 |
| --- | --- | --- |
| Mongo 读写、List | `mongodb://<网关地址>:10260/demo` | 业务逻辑库 `demo` |
| PG 变更订阅 | `postgres://<PG地址>:9712/postgres` | 底层物理库 `postgres` |

订阅 `demo.items` 时，PG 连接串使用 `/postgres`，SDK 仍调用 `Database("demo").Collection("items")`。两个入口分别配置凭据和 TLS。

### 2.2 副本集配置

当前示例中的网关不提供原 MongoDB 副本集拓扑。残留的副本集名可能让驱动一直找不到可用节点。迁移时检查三处。

- 配置文件中清空 `rsName` 或 `ReplicaSet`，同时检查模板是否会补回默认值。
- 从 Mongo URI 移除 `replicaSet=rs0` 等参数。
- 在 DocumentDB 模式下跳过副本集名必填校验和 `SetReplicaSet` 调用。仍需兼容 MongoDB 时保留原分支。

### 2.3 认证方式

CMDB 原配置未指定 `mechanism` 时默认使用 `SCRAM-SHA-1`，示例网关使用 `SCRAM-SHA-256`，需要显式配置。按账号实际所在的认证库设置 `authSource`，不要直接沿用原库参数。切换后分别验证 Mongo 读写和 PG 建立订阅。

### 2.4 索引及错误码兼容性

- **索引创建**。CMDB 迁移时遇到异步建索引，创建后立即列举可能得到不完整的结果。初始化脚本应支持重复执行，在限定时间内重查索引字段、顺序和唯一性。
- **错误处理**。保留 `mongo.IsDuplicateKeyError`，再按实际返回值补充判断。错误码 `85` 可能表示索引选项冲突，不能当作重复数据直接忽略。
- **业务回归**。按实际用法验证事务、`retryWrites`、复杂聚合及特殊索引，尤其要检查失败时的回滚与重试行为。

## 3. ChangeStream SDK 接入

### 3.1 引入依赖

示例使用 Go 1.27.4。确认可访问内部仓库，并将 `code.cwoa.net` 加入 `GOPRIVATE`。在项目模块目录执行以下命令。独立试跑可先在空目录执行 `go mod init example.com/docdb-demo`。

```bash
go mod edit -replace=github.com/rwynn/pgchangestream=code.cwoa.net/rd-fy22-canway-platform-products/monstache.git/pgchangestream@v0.0.0-20261130073908-b43ae4f70860
```

使用 BCS 和 CMDB 采用的 Mongo Go Driver v1 适配层时，改用下面这一条命令，同时指定两个模块。两种方式任选其一。

```bash
go mod edit \
  -replace=github.com/rwynn/pgchangestream=code.cwoa.net/rd-fy22-canway-platform-products/monstache.git/pgchangestream@v0.0.0-20261130073908-b43ae4f70860 \
  -replace=github.com/rwynn/pgchangestream/mongov1=code.cwoa.net/rd-fy22-canway-platform-products/monstache.git/pgchangestream/mongov1@v0.0.0-20261130095428-cdfb6f80527b
```

添加代码后执行 `go mod tidy`。以上版本与 [bcs-storage 的 go.mod](../../../bcs-services/bcs-storage/go.mod) 一致。引入 `mongov1` 后，BCS 的 Mongo Go Driver 从 v1.9.0 升至 v1.17.10，原生 Mongo 读写和 Watch 也需要回归。

### 3.2 最小订阅示例

确认 PG 已开启逻辑复制，环境变量 `PG_DSN` 指向可写主库，账号具备复制和建槽权限。示例假设发布 `demo_pub` 已包含 `demo.items` 对应的物理表，复制槽 `demo_items_reader` 由该消费者独占。

独立试跑时将示例保存为 `main.go`，运行 `go mod tidy` 和 `go run .`。通过 Mongo 网关依次插入、更新、删除同一条记录，应收到 insert、update、delete。接入业务时用实际处理逻辑替换打印，成功后再调用 `Ack`。

```go
package main

import (
    "context"
    "fmt"
    "log"
    "os"

    pg "github.com/rwynn/pgchangestream"
)

func main() {
    if err := watch(context.Background()); err != nil {
        log.Fatal(err)
    }
}

func watch(ctx context.Context) error {
    client, err := pg.ConnectConfig(ctx, pg.Config{
        DSN: os.Getenv("PG_DSN"), DocumentDB: true,
        Publication: "demo_pub", Slot: "demo_items_reader",
    })
    if err != nil { return err }
    defer client.Close()

    stream, err := client.Database("demo").Collection("items").Watch(ctx, nil,
        pg.WithAutoCreateSlot(true),
        pg.WithFullDocument(pg.UpdateLookup),
        pg.WithFullDocumentBeforeChange(pg.WhenAvailable),
    )
    if err != nil { return err }
    defer stream.Close(context.Background())

    for stream.Next(ctx) {
        var event pg.Event
        if err := stream.Decode(&event); err != nil { return err }
        fmt.Println(event.OperationType, event.DocumentKey, event.FullDocument)
        if err := stream.Ack(ctx); err != nil { return err }
    }
    return stream.Err()
}
```

### 3.3 SDK 能力限制

| 能力 | 接入时的处理 |
| --- | --- |
| 集合级与库级 Watch | 两者均支持。动态发现新增集合仅适用于 DocumentDB 的 `Database.Watch`，还需确认新表已纳入发布 |
| Pipeline | 支持 `$match`、`$project`、`$addFields`、`$unset`、`$replaceRoot`。逐条验证原过滤条件，不支持的阶段会报错 |
| 断点恢复 | 支持 SDK 自身的 Token，不能复用 MongoDB Token。`StartAtOperationTime` 会返回 `ErrStartAtUnsupported` |
| 读取选项 | `BatchSize` 不会使事件批量返回，`MaxAwaitTime` 仅影响 `TryNext` |
| 删除与结构变更 | 物理删除可能只有文档键。不要依赖 DDL 产生普通变更事件 |

## 4. 实际项目适配示例

### 4.1 BCS 在 WatchSource 中复用 mongov1

`bcs-storage` 已有 EventBus，只需替换底层事件来源。`storage/apiserver/resource.go` 按数据库配置段读取 `PGUrl`，非空时注入 `storage/watchbus/pg_source.go` 中的 `PGWatchSource`，留空时仍走原生 Mongo Watch。

[PGWatchSource](../../../bcs-services/bcs-storage/storage/watchbus/pg_source.go) 直接生成 `drivers.WatchEvent`，由 EventBus 按集合分发。多个订阅者共享同一个底层 Watch，最后一个订阅者退出时取消监听。

- **过滤条件**。开启 `IgnoreDeleteEvent` 后，用 `mongov1.FromPipeline` 转换排除 delete 的 `$match`。复制槽、自动确认、更新后全文和删除前镜像仍通过 PG SDK 选项设置。
- **字段转换**。用 `mongov1.Value` 转换 ObjectID、时间戳等标量。嵌套对象和数组保留 Go 的 `map[string]any` 和 `[]any`，避免 `watchMatch` 用 `reflect.DeepEqual` 比较时因类型不同而漏发事件。
- **事件映射**。insert 对应 Add，update 和 replace 对应 Update，update 保留字段差异。delete 对应 Delete，依次取删除前镜像、完整文档、文档键。集合名优先取 SDK 的命名空间，缺失时使用订阅的集合名。

BCS 当前 ODM 的集合名标签是 `ns.col`，而 `mongov1.Event` 输出 `ns.coll`。ODM 事件结构也缺少 `fullDocumentBeforeChange`。直接套用下节 CMDB 的整条 BSON 解码流程会丢失这些信息。

在原配置段保留 Mongo 认证信息，按实际环境替换以下示例值。

```ini
[mongodb/dynamic]
Addr = <DocumentDB 网关地址>:10260
Replicaset =
Database = demo
PGUrl = <PG_DSN>
PGDocumentDB = true
PGPublication = demo_pub
PGSlot = bcs_storage
PGAutoPrepare = false
```

示例已预先配置发布和物理表，因此关闭自动准备。默认开启时应用需要相应 DDL 权限。

### 4.2 CMDB 复用 Mongo Go Driver v1 接口

参考 `bk-cmdb` 的 `cw/canway-v3.14.x-pgchangestream` 分支。该分支的 `src/storage/stream/stream.go` 要求提供 `mongodb.pg.url`。缺少该配置时，事件流初始化失败。

```yaml
mongodb:
  host: "<DocumentDB 网关地址>"
  port: 10260
  database: cmdb
  mechanism: SCRAM-SHA-256
  rsName: ""
  pg:
    url: "<PG_DSN>"
    documentdb: true
    publication: cmdb_pub
    slot: cmdb_slot
```

`src/storage/stream/event/pg_backend.go` 使用 `mongov1.FromPipeline` 和 `mongov1.WatchOptions` 转换原有过滤条件与订阅选项，再用 `mongov1.Event` 将事件转回 BSON 文档，复用原解码逻辑。

**单独检查 `watch` 配置段。** cacheservice 还会用它创建 Mongo 客户端。该分支的 `local.NewMgo` 在 `rsName` 和该段的 `pg.url` 同时为空时会报错。若两段都走同一网关，需确认各自的 PG 配置均已传入，或调整该客户端的副本集校验。

## 5. 适配注意事项

### 5.1 集合初始化顺序

先执行数据迁移和集合初始化，再按集合配置发布，最后启动 Watch。集合尚未创建时，SDK 无法定位物理表。删除后重建同名集合，也要重新核对映射。

### 5.2 Publication 与 FULL

Publication 决定哪些表进入复制流。按业务集合选择表，避免用 `FOR ALL TABLES` 把内部管理表也纳入发布。仅对需要旧值或字段差异的订阅表开启 `REPLICA IDENTITY FULL`。

FULL 让 PG 记录完整旧行，但 SDK 未必返回删除前的文档。BCS 联调时物理删除只拿到 `_id`，按集群或租户字段过滤可能漏发删除。验收时应带实际业务条件测试，不能绕过租户过滤。

### 5.3 复制槽与 Ack

复制槽记录消费进度，同一时刻只能由一个消费者占用。SDK 默认手动确认。多副本独立消费时分别分配槽，持续写入时检查 `confirmed_flush_lsn` 是否推进。

BCS 每次底层 Watch 都用 `PGSlot` 前缀生成新槽，并开启自动确认。退出时会尝试删槽，异常断开后应排查遗留槽。自动确认不代表下游已经处理成功。

### 5.4 断线重连与数据恢复

需要续传时使用稳定的独占槽和匹配的 SDK Token，消费端按业务键和版本去重。槽已失效或切换来源时，先建立新 Watch 并缓冲增量，再 List 全量数据，按版本合并后对账。仅重新建立 Watch 可能漏掉中断期间的变更。

### 5.5 独立同步组件检查

逐个核对 Monstache 等独立组件的镜像、连接地址和订阅方式。主应用切换后，这些进程仍可能调用原生 `$changeStream`。若出现 `CommandNotSupported`，应停止无效重试并告警。上线前用一条实际变更核对下游缓存或搜索索引是否同步。

## 6. BCS 发布与验证

### 6.1 同标签更新

dev86 的 `bcs-system/bcs-storage` 使用 `linux/amd64` 单平台镜像，原 manifest 为 Docker V2 Schema 2。以下步骤适用于相同环境。先确认部署目标、镜像标签和拉取策略，避免覆盖其他人刚发布的版本。

1. 用 `skopeo inspect --raw` 获取原 manifest，核对其 SHA-256 与运行中 Pod 的 `imageID`。按摘要用 `skopeo copy --preserve-digests` 保存旧镜像，保留到验证结束。
2. 使用 `CGO_ENABLED=0 GOOS=linux GOARCH=amd64` 编译。此次基于旧镜像摘要，只替换 `/data/bcs/bcs-storage/bcs-storage`，保留原启动脚本和配置。Buildx 使用 `--platform linux/amd64 --provenance=false --sbom=false`。
3. 确认目标标签仍指向原摘要。用 `skopeo copy --format v2s2` 发布单平台镜像，回读并确认媒体类型为 `application/vnd.docker.distribution.manifest.v2+json`。记录新摘要。
4. 确认 `imagePullPolicy: Always`，再执行以下命令。检查新 Pod 的 `imageID` 与新摘要一致，容器内二进制的 SHA-256 与构建产物一致。

```bash
kubectl -n bcs-system rollout restart deployment/bcs-storage
kubectl -n bcs-system rollout status deployment/bcs-storage --timeout=180s
kubectl -n bcs-system get pods -l app.kubernetes.io/name=bcs-storage \
  -o custom-columns='NAME:.metadata.name,READY:.status.containerStatuses[0].ready,IMAGE:.status.containerStatuses[0].imageID'
kubectl -n bcs-system exec deployment/bcs-storage -c bcs-storage -- sha256sum /data/bcs/bcs-storage/bcs-storage
```

同标签回滚时，先确认标签未被后续发布覆盖，再用旧镜像备份恢复原摘要并重新滚动更新。单独执行 `rollout undo` 仍可能拉取同一标签下的新镜像。

### 6.2 dev86 验证记录（2026-12-15）

本次更新 `bcs-storage:dev` 后，新 Pod 就绪且无重启，启动日志确认 `dynamic` 和 `event` 两个库均启用了 pgchangestream，`PGAutoPrepare=false`。使用集群已有的 `bcs-storage-watch-soak` 脚本验证。

| 场景 | 实际时长 | 收到事件 | 结果 |
| --- | ---: | ---: | --- |
| dynamic/Pod | 36 秒 | 3 | 通过 |
| dynamic/Event | 40 秒 | 18 | 通过 |
| dynamic/Event 定时巡检 | 54 秒 | 26 | 通过 |

发布前建立的一条 dynamic/Event 连接计划运行 159 秒，在旧 Pod 退出期间运行到 95 秒即结束，巡检判定失败。上表验证了新建连接能收到事件。此次未验证中断期间的事件补偿、物理删除的租户过滤或原生 MongoDB 全量回归。
