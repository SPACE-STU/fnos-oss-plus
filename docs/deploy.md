# 部署指南（Docker / 飞牛 fnOS）与二次开发改造说明

本仓库基于 [Contribuv/fnos-oss](https://github.com/Contribuv/fnos-oss) v1.0.44 做了架构拆分与二次开发。两种部署形态：

| 形态 | 管理端入口 | S3 API | 登录方式 |
| --- | --- | --- | --- |
| 飞牛 fnOS（.fpk） | 飞牛桌面应用图标，经统一网关 Unix Socket，**不新增端口** | `http://NAS_IP:9100` | 飞牛系统账号登录态（`X-Trim-*`），仅管理员可用 |
| Docker Compose | `http://HOST:9101/console/`（根路径 `/` 为官网宣传页） | `http://HOST:9100` | 本地管理员账号（首次启动随机密码写入 /data/initial-admin-password）；如由受信反向代理注入 `X-Trim-*` 也可免密 |

## 一、Docker 部署

```bash
mkdir -p data && sudo chown -R 1000:1000 data     # 容器内以 uid 1000 运行
docker compose up -d --build
docker logs fnos-oss | grep -i password           # 仅显示文件路径
sudo cat data/initial-admin-password              # 首次登录密码（0600）
```

- 浏览器打开 `http://HOST:9101/console/`，用 `admin` + 初始密码登录，建议立即在管理端修改密码（修改成功后 `initial-admin-password` 自动删除）；`http://HOST:9101/` 显示官网宣传页。后台路径可用 `OSS_ADMIN_PATH` 调整（默认 `/console`）。
- 首次登录成功后会话 Cookie `fnos_oss_session` 为 HMAC 签名、HttpOnly、SameSite=Lax、12 小时有效；所有写请求需带 `X-OSS-CSRF: 1` 且 Origin 与 Host 一致（前端已自动处理）。
- 默认 `OSS_AUTH_MODE=auto`：本地密码登录 + 来自可信来源的网关头。Docker 下未配置 `OSS_TRUSTED_PROXIES`，因此 TCP 直连只认本地登录。
- 可挂载宿主机目录作为文件桶：桶根只接受 `/volN` 卷路径（`internal/store/authz.go:25` 的 `FilterVolumeRoots`）。在 compose 的 `volumes` 加 `- /host/photos:/vol1/photos`，并设置环境变量 `TRIM_DATA_ACCESSIBLE_PATHS=/vol1/photos`（多个用冒号分隔），管理端建桶时填写 `/vol1/photos`。也可只使用默认的纯对象目录桶（不留空 `rootPath`）。

### 环境变量

| 变量 | 默认 | 说明 |
| --- | --- | --- |
| `OSS_DATA_DIR` | `/data` | 元数据库 `meta.db`、对象文件、临时文件、日志 |
| `OSS_PORT` | `9100` | S3 API 端口 |
| `OSS_ADMIN_LISTEN` | Docker `0.0.0.0:9101`；fnOS 为空 | 管理端 TCP 监听；fnOS 走 Unix Socket 时不设置 |
| `OSS_ADMIN_PATH` | `/console` | 管理后台路径前缀；`/` 始终为官网宣传页（飞牛网关前缀下仍直接打开管理台） |
| `OSS_AUTH_MODE` | `auto` | `auto`（本地+可信来源网关头）/ `local` / `gateway` / `proxy` |
| `OSS_ADMIN_USER` / `OSS_ADMIN_PASSWORD` | `admin` / 随机 | 首次初始化管理员；已初始化后以数据库为准 |
| `OSS_TRUSTED_PROXIES` | 空 | 允许携带 `X-Trim-*` 的代理 CIDR，逗号分隔 |
| `OSS_GATEWAY_PREFIX` | Docker `/`；fnOS `/app/fnos-oss` | 反代前缀，页面 base href 自动适配 |
| `OSS_REGION` / `OSS_LOG_LEVEL` | `us-east-1` / `info` | 区域名 / 日志级别 |
| `OSS_SOCKET` / `OSS_SOCKET_GROUP` | fnOS 包脚本指定 | 飞牛统一网关 Unix Socket 路径与属组（www-data） |
| `OSS_WEBDAV_LISTEN` | 空（不启用） | WebDAV 网关监听地址，例如 `0.0.0.0:9180`；账号为 S3 AccessKey，密码为 SecretKey，遵守密钥的桶范围和只读限制 |
| `OSS_SWIFT_LISTEN` | 空（不启用） | OpenStack Swift 兼容网关监听地址，例如 `0.0.0.0:9190`；`GET /auth/v1.0` 用 AccessKey/SecretKey 换 `X-Auth-Token`，支持容器/对象 GET/PUT/DELETE/HEAD 与列表 |
| `OSS_FTP_LISTEN` | 空（不启用） | FTP 网关监听地址，例如 `0.0.0.0:9121`；明文 FTP，账号为 S3 AccessKey/SecretKey，支持 PASV/EPSV、LIST/NLST、RETR/STOR、DELE、MKD/RMD（顶层目录=桶）、SIZE/MDTM，遵守只读与桶范围 |
| `OSS_FTP_PASV_ADDR` | 空 | FTP PASV 应答中通告的 IPv4（Docker/NAT 场景填宿主机可达地址；空则用控制连接本地地址） |
| `OSS_FTP_PASV_PORTS` | 空 | FTP 被动模式端口范围，如 `30000-30010`，需与 Docker 端口映射一致 |
| `OSS_SFTP_LISTEN` | 空（不启用） | SFTP（SSH）网关监听地址，例如 `0.0.0.0:9122`；密码为 S3 SecretKey，主机密钥启动时随机生成（客户端需信任临时主机密钥）；支持读写/删除/改名/列目录/Stat |
| `OSS_SHARD_LISTEN` | 空（不启用） | 多节点纠删码分片服务监听地址，例如 `0.0.0.0:9102`；配合设置页 `erasureMode=rs` 与 `erasureNodes`、`erasureToken` 使用，提供 `/shards/{id}/sN` 分片与 manifest 的 PUT/GET/HEAD/DELETE |

完整配置项见 `internal/config/config.go`（JSON 字段：`listen_host`、`port`、`admin_listen`、`admin_path`、`auth_mode`、`admin_user`、`admin_password`、`trusted_proxies`、`data_dir`、`gateway_prefix` 等）。

## 二、飞牛 fnOS 部署

```bash
./build.sh                      # 生成 fnos-oss_1.0.44_<arch>.fpk（需 fnpack；本地调试 --nosign）
# 或仅打包已编译二进制
go build -o /tmp/fnososs ./cmd/ossd && ./build.sh
```

- 安装 fpk 后在飞牛桌面点击 fnos-oss 图标：由 `pack/cmd/main` 启动，管理端监听 `$TRIM_APPDEST/app.sock`（0660，属组 www-data），管理端流量经飞牛统一网关进入，校验 `X-Trim-Username/Userid/Isadmin`，无需新增管理端口，也无需二次输入系统账号密码（直接复用飞牛登录态）。
- `OSS_AUTH_MODE` 在 fnOS 下保持默认 `auto` 或显式 `gateway`，socket 连接被识别为可信来源，即使不配置 `OSS_TRUSTED_PROXIES` 也免密。`/api/session` 返回 `via: "gateway"` 时前端不显示本地登录框。
- S3 API 仍监听 9100（安装向导 / 应用设置可改端口并自动重启）。**S3 端口不经过飞牛登录校验**，只应在可信局域网暴露；公网请用 HTTPS 反代 + IP 白名单。
- 数据目录 `$TRIM_PKGVAR/data`，升级/迁移时保留该目录（含 `meta.db`、`objects`、`keys`）即可。


### 公网反向代理示例（1Panel / OpenResty）

可用 1Panel 等面板将 HTTP 入口按子域反代到 fnos-oss。以下使用占位域名 `example.com` 与 `NAS_IP`：

- 在 `oss.json` 中按需配置内网监听（示例）：
  - `"admin_listen": "NAS_IP:9101"`（管理端 Web/API）
  - `"admin_path": "/console"`（管理后台路径，可自定义）
  - `"webdav_listen": "NAS_IP:9180"`
  - `"swift_listen": "NAS_IP:9190"`
  - 原有 `socket_path` 保留，飞牛桌面图标仍走 Unix Socket 网关免密并直接打开管理台（`/app/fnos-oss/` 或 `/app/fnos-oss/console/`）；管理端 TCP 访问走本地管理员登录（首次密码位于数据目录的 `initial-admin-password`，修改密码后自动删除）。
- 1Panel 站点（proxy 类型、HTTP 自动跳转 HTTPS）：
  - `example.com`、`www.example.com` → `http://NAS_IP:9101`
  - `s3.example.com` → `http://NAS_IP:9100`（S3 API，Host 保持原域名供 SigV4 校验）
  - `dav.example.com` → `http://NAS_IP:9180`（WebDAV）
  - `swift.example.com` → `http://NAS_IP:9190`（Swift）
- 反代参数：`client_max_body_size 0`、`proxy_request_buffering off`、`proxy_buffering off`、`proxy_connect_timeout 60s`、`proxy_send_timeout/proxy_read_timeout 3600s`；默认 `client_max_body_size 50m` 会限制对象上传，需要在站点单独放开。
- HTTPS：为站点申请证书并配置自动续期；续期后复制证书并重新加载 OpenResty。
- 验证：管理端登录、管理 API、S3 预签名上传下载、WebDAV 与 Swift 读写均能通过反代；可通过 `https://example.com/healthz` 检查连通性。

### 官网 fpk 下载

将公开的 fpk 文件放入数据目录的 `downloads/`（例如 Docker 的 `/data/downloads/`，飞牛数据目录下的 `data/downloads/`），官网下载按钮即可通过 `GET /download/<文件名>.fpk` 下载：

- `GET /download/fnos-oss_1.0.44_x86.fpk`
- `GET /download/fnos-oss_1.0.44_arm.fpk`

下载接口仅允许单层 `.fpk` 文件名，返回 `Content-Disposition: attachment` 与 `application/octet-stream`，不提供目录列表并拒绝路径穿越。

## 三、改造后的架构

```
cmd/ossd/main.go           启动、信号处理、HTTP 监听接线、生命周期清理 goroutine
internal/config            配置文件 + 环境变量
internal/store             bbolt 元数据 + 文件系统对象存储
  store.go / bucket.go / blob.go / multipart.go / keys.go / settings.go / stats.go
  auth.go                  管理员凭据、会话密钥、桶配额、生命周期
  root.go / authz.go       授权根校验、防路径穿越与符号链接
internal/s3                S3 协议（handler/bucket/list/object/multipart/errors）
internal/admin             管理端（admin.go + handlers_*.go 分文件；Auth 中间件）
internal/auth              本地账号密码（PBKDF2-HMAC-SHA256 21 万次）、HMAC 会话、CSRF、登录限速
internal/observability     /healthz /readyz /metrics 与请求指标中间件
internal/trimapi           飞牛开放 API（共享文件夹授权根）
internal/fnos / restore / logs / webui / version
```

### 安全模型

- 网关身份头只有在**Unix Socket 连接**、配置的 `OSS_TRUSTED_PROXIES` 或 `OSS_DEV` 回环开发模式下才被采信，普通 TCP 调用方伪造 `X-Trim-Isadmin: 1` 无效（`internal/auth/manager.go:gatewayAllowed`）。
- 本地登录：PBKDF2-HMAC-SHA256，210000 次迭代，随机盐；每 IP 10 次失败/10 分钟内锁定 5 分钟；修改密码后旧会话因签名版本变化立即失效。
- 敏感写接口（含删除对象、删桶、改密钥、恢复备份）均需管理员会话 + CSRF 头。
- 备份恢复、日志下载沿用上游实现；`initial-admin-password` 权限 0600，仅首次生成。

### 新增的 S3/管理能力

1. **桶配额**：管理端 `PATCH /api/buckets/{name}` 传 `{"quotaBytes": N}`（0 取消）。超限写入返回 S3 错误 `QuotaExceeded`（HTTP 400）；单次 PUT 与 CompleteMultipart 都会校验，已存在对象的覆盖写按增量计算。
2. **生命周期过期**：`{"lifecycleDays": N}`，后台每 10 分钟扫描并删除超过 N 天的对象（0 关闭）。
3. **可观测性**：管理端（Docker 9101，或 fnOS 经网关前缀）提供 `/healthz`（进程存活）、`/readyz`（元数据库可读）、`/metrics`（Prometheus 文本格式：`fnososs_s3_requests_total`、`fnososs_admin_requests_total`、`fnososs_http_requests_total{method,route,status}`、`fnososs_uploaded_bytes_total` 等）。
4. **管理端本地登录**：见上。`/api/session` 新增 `authenticated / via / authMode / loginEnabled / needsSetup` 字段。`POST /api/auth/password` 接受 `{"current":"旧密码","next":"新密码","username":"可选，新用户名"}`：校验旧密码后可同时修改管理员用户名与密码，旧会话因签名版本更新立即失效；登录页不再预填默认用户名。
5. **按前缀自适配**：`index.html` 的 `<base href>` 依据实际访问路径重写，同一二进制可挂 `/`（Docker）或 `/app/fnos-oss/`（飞牛）。
6. **版本控制（object versioning）**：`PATCH /api/buckets/{name}` 传 `{"versioning":"Enabled"|"Suspended"}`，对应 S3 `PUT/GET ?versioning`。启用后每次 PUT/Copy/Multipart 生成新版本并返回 `x-amz-version-id`；不带 versionId 的 DELETE 生成删除标记（DELETE 返回 204 与 `x-amz-delete-marker: true`），带 `?versionId=` 永久删除指定版本，删除当前版本自动回退到上一版本。支持 `GET/HEAD ?versionId`、`GET ?versions`（`ListObjectVersions`）、`CopyObject` 指定源版本、`DeleteObjects` 批量删除版本；历史版本计入桶配额；生命周期扫描清理过期版本。元数据存于 bbolt `versions` 桶，数据文件位于 `objects/<bucket>/v/...`。文件夹绑定的存储桶不支持版本控制（返回 501 NotImplemented）。
7. **对象锁 / WORM**：创建桶带 `x-amz-bucket-object-lock-enabled: true` 或在管理端开启 `objectLockEnabled` 后自动启用版本控制且不可关闭；支持 `PUT/GET ?object-lock`（默认保留模式 GOVERNANCE/COMPLIANCE 与天数）、`PUT/GET ?retention`（可按版本设置，GOVERNANCE 支持 `x-amz-bypass-governance-retention: true`，COMPLIANCE 不可缩短/绕过）、`PUT/GET ?legal-hold`（ON/OFF，持有时任何删除均被拒绝）。PUT/Copy/CreateMultipartUpload 支持 `x-amz-object-lock-mode / retain-until-date / legal-hold` 请求头并写入响应；受保护对象删除/缩短返回 403 AccessDenied。管理端新增 `GET /api/buckets/{name}/versions`、`POST /api/buckets/{name}/retention`、`POST /api/buckets/{name}/legal-hold`；桶详情页新增「版本与保护」弹窗（配额、生命周期、版本控制、对象锁默认保留）与「对象版本」列表（历史版本下载、设置保留、法务保留、永久删除版本）。

8. **SSE-S3 服务端加密**：PUT/Copy/CreateMultipartUpload 请求头 `x-amz-server-side-encryption: AES256` 即启用静态加密；对象文件以 `AES-256-CTR + HMAC-SHA256` 加密落盘，主密钥保存在元数据库 `meta` 的 `encryption/master`（每实例随机生成），读写透明加解密，GET/HEAD 返回 `x-amz-server-side-encryption: AES256`。文件夹绑定桶与外部 KMS/SSE-KMS 不支持（返回 501）。历史未加密对象保持原样。管理端暂未提供开关，直接走 S3 头。
9. **生命周期规则引擎**：S3 `PUT/GET/DELETE /{bucket}?lifecycle` 或管理端 `PATCH /api/buckets/{name}` 传 `{"lifecycleRules":[{"id":"...","prefix":"logs/","tags":{"tier":"tmp"},"expirationDays":30,"noncurrentVersionExpirationDays":7,"enabled":true}]}`；支持按前缀和全部标签过滤、当前对象过期、版本化桶的删除标记与非当前版本清理（受对象锁/法务保留保护的版本会被跳过）。后台每 10 分钟扫描一次，旧的 `lifecycleDays` 整桶规则保留兼容。
10. **审计日志与事件通知**：S3 写操作（建桶/上传/复制/删除/分段完成等）和管理端写操作写入 `<dataDir>/audit/audit-YYYYMMDD.jsonl`（0600），管理端 `GET /api/audit?limit=&bucket=` 与「审计日志」页面可查。设置页可配置 Webhook 回调地址列表与签名密钥（`PATCH /api/settings` 的 `eventWebhookUrls` / `eventWebhookSecret`）；写操作成功后异步 POST JSON 事件，带 `X-OSS-Event` 与 `X-OSS-Signature: sha256=hex(HMAC-SHA256(secret,payload))`，5 秒超时、失败只记日志。
11. **跨桶/跨实例多目标复制**：S3 `PUT/GET /{bucket}?replication` 或管理端 `GET/PUT /api/buckets/{name}/replication`（`{"enabled":true,"targetBucket":"dst","prefix":"docs/","deleteMarkerReplication":true,"targets":[...]}`）。PUT/Copy/CompleteMultipartUpload 成功后同步复制当前对象到所有启用且前缀匹配的目标（本地桶保留元数据、标签、SSE；远端 S3 用 SigV4 PUT/DELETE），DELETE 可按开关传播；支持多个目标、远端 endpoint/region/accessKey/secretKey（列表返回时 SecretKey 掩码，留空沿用旧值），配置错误返回 400；失败的复制任务进入 `replqueue` 后台重试。
12. **WebDAV 网关**：设置 `OSS_WEBDAV_LISTEN` 后启动（compose 映射 9180）。HTTP Basic 使用 S3 AccessKey/SecretKey，遵守密钥的桶范围与只读标记；支持 PROPFIND/GET/PUT/DELETE/MKCOL/MOVE/COPY 等，桶作为顶级目录，目录由对象前缀虚拟化。重命名是服务端复制后删除（非原子），单节点内存锁，仅建议作为内网挂载入口。
13. **Helm Chart**：`helm/fnos-oss/` 提供 Deployment/Service/PVC/Secret/Ingress 模板，`values.yaml` 可配镜像、存储、认证模式、可信代理、资源和 Ingress。**S3 与 admin 两个 Service 分开暴露，生产环境务必为 admin 配置 TLS 或内网访问**。

14. **SSE-KMS（本地密钥库 + 外部 KMS/HSM 信封加密）**：PUT/Copy/CreateMultipartUpload 支持 `x-amz-server-side-encryption: aws:kms` 与 `x-amz-server-side-encryption-aws-kms-key-id`（默认 `default`）。本地 KMS 主密钥记录在元数据库（`CreateKMSKey/ListKMSKeys/SetKMSKeyEnabled/DeleteKMSKey`，`default` 不可删除），对象数据用每个密钥独立派生密钥做 AES-256-CTR + HMAC-SHA256；禁用/不存在的密钥上传返回 400 `KMS.DisabledException`/`KMS.NotFoundException`；管理端 `GET/POST /api/kms/keys`、`PATCH/DELETE /api/kms/keys/{id}`。设置 `externalKmsEndpoint/externalKmsKeyId/externalKmsToken`（设置页或 `PATCH /api/settings`）后启用外部 KMS 信封模式：每个对象随机生成 32 字节 DEK，经外部 KMS `POST <endpoint>/encrypt` 包裹后存入对象元数据 `WrappedKey`，读取时 `POST <endpoint>/decrypt` 解包后再用 DEK 解密对象；请求外部 KMS 使用 Bearer Token 与 `X-OSS-KMS-Token` 头，兼容 `ciphertextBlob/ciphertext` 与 `plaintext/dataKeyPlaintext` 字段；外部 KMS 不可达或返回错误时上传失败返回 500。
15. **IAM 策略、角色、STS 与多租户**：`internal/store/iam.go` 提供 IAMPolicy/IAMUser/IAMRole 存储与 `PolicyAllows` 通配符策略评估（Action/Resource 支持 `*`/`?`）；S3 按 `s3ActionResource` 映射动作并在 `authorize` 校验策略，支持 `AssumeRole`/`GetCallerIdentity`（表单或查询串，`GetSessionToken` 返回 501）；角色临时凭证带 SessionToken 与过期时间，S3 鉴权读取 `X-Amz-Security-Token`。管理 API：`/api/iam/policies|users|roles|groups`、`/api/sts/assume`、`/api/tenants`；用户组（IAMGroup，`GET/POST /api/iam/groups`、`DELETE /api/iam/groups/{name}`，被用户引用时禁止删除），`PATCH /api/iam/users/{name}` 可改 `enabled/policies/groups`；创建密钥时 `iamUser` 字段按用户自身策略 + 所属组策略合并后签发（禁用用户拒绝），或 `policy` 字段传逗号分隔的策略名合并为 JSON 文档；管理端界面已不再展示「IAM 与策略」模块（用户、用户组、策略、角色入口与页面均已移除，密钥创建弹窗也不再关联 IAM 用户；自用场景无需这些界面）；以上管理 API 保留用于兼容，密钥创建仍支持 `tenant/policy/owner`，桶可设 `tenant`，ListBuckets/桶授权按租户隔离。
16. **OIDC 单点登录**：设置页或 `PATCH /api/settings` 配置 `oidcEnabled/oidcIssuer/oidcClientId/oidcClientSecret/oidcRedirectUrl/oidcScopes/oidcAdminGroups/oidcAdminEmails/oidcButtonLabel`；登录页显示 OIDC 按钮，走 `/api/auth/oidc/login` → 授权码回调 `/api/auth/oidc/callback`，发现文档、PKCE S256（`code_verifier` 临时 Cookie + `code_challenge`）、JWKS RS256/384/512 验签、iss/aud/exp/nonce 校验，按管理员组/邮箱判定管理员；会话 Cookie 与本地登录共用，写操作仍要求 CSRF 头。
17. **跨实例站点复制（多目标）**：`ReplicationConfig` 支持 `endpoint/region/accessKey/secretKey`；设置远端后 `ReplicateObject` 通过 SigV4 同步 PUT 到 `<endpoint>/<targetBucket>/<key>`（带 Content-Type 与 x-amz-meta-*），删除时按开关发送签名 DELETE；管理端 `GET/PUT /api/buckets/{name}/replication` 支持 `targets` 数组（多目标，每个目标可独立指定远端或本地桶、前缀、删除传播、凭证），返回时隐藏 SecretKey（留空沿用旧密钥）。同节点无远端时保持原跨桶复制行为；多目标写入失败分别进入 `replqueue` 持久重试。
18. **纠删码与自愈（2+1 XOR / 多节点 Reed-Solomon + bitrot 巡检）**：设置 `erasureParity: 1`（或 `PATCH /api/settings`）后，新增内部桶对象默认写入 2+1 XOR 分片（`<blob>.e0/.e1/.ep`，兼容旧版）；设置 `erasureMode: "rs"`（可配 `erasureDataShards/erasureParityShards`，默认 4+2，总和 ≤ 32，`erasureNodes` 为远端分片节点地址列表，`erasureToken` 为节点共享密钥）后，对象按 Reed-Solomon 切分并删除完整 blob，分片/清单写入本地 `shards/` 与各远端节点 HTTP `/shards/{id}/...`（`OSS_SHARD_LISTEN` 启动 `ServeShardHTTP`）。读取时校验每片 SHA-256、自动丢弃损坏/缺失分片并用任意数据片数量重建，必要时回退到远端节点；后台每 10 分钟 `HealErasure` 深度巡检并修复坏片/缺片后重写 manifest；管理端 `GET /api/erasure` 查看状态、`POST /api/erasure/heal` 手动触发。
19. **S3 Select**：`POST /{bucket}/{key}?select` 支持 `SelectObjectContent` XML 请求（CSV/JSON 输入、GZIP、SQL 投影/函数/WHERE/聚合/LIMIT），响应为 AWS event-stream 二进制帧（Records/Stats/End）；支持范围为本仓库自研 SQL 子集。
20. **OpenStack Swift 网关**：设置 `OSS_SWIFT_LISTEN` 后启动，`GET /auth/v1.0`（`X-Auth-User`/`X-Auth-Key`）返回 `X-Storage-Url`/`X-Auth-Token`；`/v1/AUTH_<account>/{container}/{object}` 支持容器/对象 GET/HEAD/PUT/DELETE 与账户/容器列表，遵守 S3 密钥的桶范围和只读标记；compose 映射 9190。

21. **FTP 网关**：`OSS_FTP_LISTEN` 启用纯 Go 实现的最小 FTP 服务器（`internal/ftp/ftp.go`）：USER/PASS 用 S3 AccessKey/SecretKey 认证（常量时间比较），PASV/EPSV 被动模式，支持 LIST/NLST、RETR/STOR、DELE、MKD/RMD（桶级目录）、SIZE/MDTM、CWD/PWD/CDUP；遵守密钥只读与桶范围。
22. **SFTP 网关**：`OSS_SFTP_LISTEN` 启用基于 `golang.org/x/crypto/ssh` + `github.com/pkg/sftp` 的 SFTP 服务器（`internal/sftp/sftp.go`）：密码认证、虚拟路径 `/<bucket>/<key>`、`/` 列允许的桶，支持读取、写入（临时文件落盘后提交）、删除、改名、Mkdir/Rmdir（桶级）、列目录与 Stat；主机密钥每次启动随机生成，适合内网调试/受控使用。
23. **复制持久队列与重试**：失败的跨桶/跨实例复制会写入 bbolt `replqueue` 表（相同 bucket/key/method 合并），后台每 30 秒 `ProcessReplicationQueue` 按指数退避（1s 起步、上限 5 分钟）重试；管理端 `GET /api/replication/jobs` 查看队列，`POST /api/replication/retry` 立即重试全部。
24. **SSE-C 客户自带密钥（含分片上传）**：PUT/Copy/CreateMultipartUpload 请求携带 `x-amz-server-side-encryption-customer-algorithm: AES256`、`-customer-key` 与 `-customer-key-MD5`（base64，校验 32 字节与 MD5）；密钥仅由请求派生 enc/mac 子密钥，不写入元数据库；对象以 `AES-256-CTR + HMAC-SHA256` 落盘，元数据记录 `sse: AES256-C`。GET/HEAD 必须再次提供相同头（缺失返回 400 `InvalidArgument`，密钥错误返回 403 `AccessDenied`）；CopyObject 需提供 `x-amz-copy-source-server-side-encryption-customer-*` 读取源与目标 SSE-C 头。分片上传（CreateMultipartUpload/UploadPart/CompleteMultipartUpload）同样要求携带客户密钥头：每个分片独立用客户密钥加密落盘，完成时由 `CompleteUploadWithKey` 逐片解密后合并并重新加密最终对象，响应返回 customer 算法与 key-MD5 头。SSE-C 对象不会被同节点/跨实例复制，WebDAV/FTP/SFTP 等非 S3 通道以及管理端 Web 预览不可读取（仅 S3 客户端可用）；元数据字段 `CustomerKey` 标记 `json:"-"` 永不持久化。
25. **多目标/断点续传复制**：`targets` 数组声明多个复制目标（本地桶或远端 S3，独立前缀、删除传播、凭证）；每个目标独立的临时文件，远端复制使用 SigV4 签名请求；失败的复制任务写入 `replqueue`，后台 30 秒轮询按指数退避重试并记录 `attempts/lastError/nextAttempt`，直至成功或目标移除；管理端 `/api/replication/jobs` 可查看与手动重试。
26. **策略条件评估（管理端界面已移除）**：管理端已移除「IAM 与策略」页面，策略可通过 `/api/iam/policies` 直接提交；后端 `PolicyAllowsWithContext` 支持 Deny 优先、块内 AND、值内 OR，Condition 支持 IpAddress/NotIpAddress/StringEquals/StringNotEquals/StringEqualsIgnoreCase/StringLike/StringNotLike/Bool，S3 鉴权提供源 IP、前缀、分隔符、max-keys、传输加密等上下文键。
27. **fpk 签名发布流程**：`build.sh` 识别 `SIGN_KEY`/`SIGN_CERT` 并在打包后自动调用 `tools/fixfpk -key -cert` 重写 `META-INF` 校验清单、RSA-SHA256 签名与开发者证书；也可对已构建的包执行 `SIGN_KEY=... SIGN_CERT=... ./tools/sign_fpk.sh dist/fnos-oss_1.0.44_*.fpk`；`tools/make_dev_cert.go` 生成自签证书仅供本地验证签名管线，正式上架需向飞牛申请开发者证书与私钥，并将 `.key/.crt` 放于构建机受限目录。未携带有效开发者证书的包在应用中心会显示 `signature_missing/unsigned` 并需要界面人工确认。
28. **文件夹桶：选择上级目录并自动创建桶目录**：新建存储桶时选择的目录作为上级目录，后端 `CreateBucketUnder` 在该目录下创建与桶同名的一级目录并绑定（例如选择 `/vol1/photos`、桶名 `photos` → `/vol1/photos/photos`）；同一上级目录可反复选择创建多个桶，已存在的普通子目录可复用，符号链接/普通文件/已绑定到其他桶的目录会被拒绝。前端新建弹窗从 `/api/shared-folders` 列出全部已授权目录供选择（也可手动输入已授权绝对路径或使用飞牛文件选择器）。应用用户需要对该上级目录具有写入权限（飞牛「应用设置 → 可访问文件」授予读写）。 飞牛原生的「选择存储目录」弹窗会把已授权目录置灰（已授权目录不会被列为可选），因此本应用点「选择目录」时先弹出应用内列表，列出 `/api/shared-folders` 返回的全部已授权目录（含 `oss-storage`）可直接选择；需要新增授权目录时点「授权新目录…」再调起飞牛原生选择器。
29. **授权目录浏览器、新建文件夹与直接绑定**：管理端新增 `GET /api/fs/list?path=...` 与 `POST /api/fs/mkdir {parent,name}`（仅限已授权根内，跳过符号链接，写操作走 CSRF 校验）；新建桶点「选择目录」打开应用内目录浏览器，可进入 `/vol1/photos` 等已授权目录、在其中新建文件夹（例如 `photos`）、再进入并「选择当前目录」或点文件夹右侧「选择」。勾选「自动创建同名子目录」时调用 `CreateBucketUnder`；不勾选时直接绑定所选已存在文件夹（`CreateBucketAt`，被其他桶占用返回 409）。飞牛原生选择器会置灰已授权目录，因此只有点「授权新目录…」时才调用它。
30. **官网首页与可配置管理后台路径**：`internal/webui/site/index.html` 为白色系产品官网，包含首屏产品示意、九项核心能力、三层架构图、使用场景、五类协议说明与 Docker/飞牛部署指引（不展示管理后台地址、个人域名与租户/团队文案），嵌入二进制并由公开根路径 `/` 提供；管理后台默认位于 `/console/`（`OSS_ADMIN_PATH` / `admin_path` 可改），静态资源 `<base href>` 按访问路径重写，管理 API 自动匹配该前缀；飞牛统一网关下 `/app/fnos-oss/` 仍直接进入管理台，`/app/fnos-oss/console/` 同样可用。

界面截图：

- 登录页：`docs/screenshots/login.png`
- 登录后概览（右上角「本地管理员」+ 退出）：`docs/screenshots/overview.png`
- 桶详情页对象版本列表（版本控制 + 对象锁状态）：`docs/screenshots/versions.png`
- 「版本与保护」设置弹窗（配额 / 生命周期 / 版本控制 / 对象锁默认保留）：`docs/screenshots/protection.png`

## 四、验证记录（本次）

- `go vet ./...`、`go build ./...` 通过；`go test ./...` 除上游既有 `internal/store` 的 `TestRootBucketRejectsReplacedRootSymlink`（容器 root 环境相关，未改动该模块）外全部通过。
- Docker 镜像构建成功；容器实跑验证：
  - `GET /healthz`、`/readyz` → 200
  - 未登录 `POST /api/buckets` 无 CSRF 头 → 403 `csrf_failed`
  - 初始密码登录 → 200，`/api/session` 返回 `authenticated=true, via=local, isAdmin=true`
  - 建桶 `demo`、设配额 1024 字节、预签名 PUT 100 字节 → 200、预签名 GET 下载 100 字节一致
  - 预签名 PUT 2000 字节 → HTTP 400 `QuotaExceeded`
  - `/metrics` 输出请求计数与状态码标签
- 新版镜像（含版本控制/对象锁）容器端到端验证（脚本 /tmp/fnososs-e2e.py，SigV4 直连 S3 + 管理端 Cookie/CSRF）：
  - 建桶后 PATCH versioning=Enabled + objectLockEnabled=true；两次 PUT 得到不同 `x-amz-version-id`；`GET ?versions` 列出 2 个版本
  - 指定 `?versionId` 读取旧版本内容一致；DELETE 生成删除标记（204 + `x-amz-delete-marker: true`），GET 返回 404 + 标记头
  - 删除 v2 版本后删除标记仍为最新（404）；再删除删除标记版本，GET 回退到 v1 且返回 v1 的 version-id
  - PUT 带 COMPLIANCE 保留头，DELETE 该版本返回 403；GET ?retention 返回 COMPLIANCE 与截止时间
  - LegalHold ON 后删除返回 403；管理端 `POST /api/buckets/ver/legal-hold` 关闭后成功；管理端设置 GOVERNANCE 保留成功
  - 桶列表返回 versioning/objectLock 字段，管理端版本列表页与「版本与保护」弹窗正确显示已启用状态（截图见上）
  - 配额 10 字节桶上传 100 字节返回 400 QuotaExceeded；`/metrics` 正常输出
- 版本控制/对象锁单元测试：`internal/store/versioning_store_test.go`（覆盖写、删除标记与恢复、历史版本回退、配额计入旧版本、COMPLIANCE/GOVERNANCE/法务保留、文件夹桶拒绝、生命周期清理旧版本）；`internal/s3/versioning_test.go`（S3 XML/头、ListObjectVersions、405/404 删除标记语义、保留与法务保留接口、对象锁配置）；均通过。`go test ./...` 仍仅剩上游既有的 `TestRootBucketRejectsReplacedRootSymlink`。
- 最终批增强容器端到端验证（SigV4 直连 S3 + 管理端 Cookie/CSRF，全新数据卷，容器端口 19100/19101/19102，`OSS_SHARD_LISTEN=0.0.0.0:9102`）：本地管理员登录、建 key/桶成功；PUT CSV 后 `POST /finalb/people.csv?select` 返回 AWS event-stream 帧且包含 `alice`、`records` 不含 `bob`；`PATCH /api/settings` 启用 `erasureMode=rs`（3+2、erasureNodes 指向自身分片端口、erasureToken 掩码显示已配置）后上传/读取 2300 字节 RS 对象一致，`GET /api/erasure` 返回 `mode=rs layout=reed-solomon 3+2 nodes=1`，`POST /api/erasure/heal` `repaired=0`；SSE-C 分片上传（两片 100000 字节，customer 头）后 GET 无密钥返回 400、带密钥 200 且内容一致；`/metrics` 200。`tools/make_dev_cert.go` 生成自签证书后 `tools/sign_fpk.sh` 对 fpk 实签输出 `fixed and signed`（仅验证签名管线，正式上架需飞牛开发者证书）。
- 最终批单元测试：internal/store `TestReedSolomonDistributedShardsAndBitrotHeal`、`TestReedSolomonLocalOnlyAndDeleteCleanup`、`TestExternalKMSEnvelopeEncryption`、`TestBucketReplicationMultipleTargets`、`TestReplicationQueueRetriesUntilSuccess` 与 internal/s3 `TestKMSKeyAndSSEAtRest`、`TestExternalKMS`、`TestBucketReplicationS3`、`TestSSECMultipartUpload` 等全部通过；`go test ./...` 仅剩上游既有 `TestRootBucketRejectsReplacedRootSymlink`。

## 五、对比 RustFS 仍需开发的能力（差距清单）

| 能力 | RustFS | 本仓库现状 | 状态/优先级 |
| --- | --- | --- | --- |
| 对象版本控制 / 对象锁 WORM | 支持 | 已实现（版本控制、删除标记、ListObjectVersions、GOVERNANCE/COMPLIANCE 保留、法务保留、默认保留；单机存储） | ✅ 已实现 |
| 桶配额 / 生命周期过期 | 支持 | 桶配额 + 整桶过期 + 前缀/标签规则、非当前版本过期 | ✅ 已实现 |
| 服务端加密 SSE-S3 / KMS / SSE-C | 支持 | SSE-S3（AES256）、SSE-KMS（本地密钥库 + 外部 KMS/HSM 信封加密，DEK 由外部 KMS wrap/unwrap，Token 认证）、SSE-C（PUT/GET/COPY/分片上传，密钥不落盘） | ✅ 已实现（外部 KMS 通过 HTTP 接入，SSE-C 不参与复制） |
| 监控 / 审计 / 事件通知 | 支持 | Prometheus metrics /healthz /readyz；JSONL 审计与查询 API、Webhook 事件（HMAC 签名） | ✅ 基础已实现；MQ（SQS/AMQP/NATS）未实现 |
| 跨桶/跨实例复制 | 支持 | 同节点跨桶/跨实例远端 S3 SigV4 推送（PUT/DELETE，前缀与删除开关）；多目标 targets 数组；bbolt 持久队列 + 30s 后台重试（指数退避≤5分钟）+ 管理端 /api/replication/jobs\|retry；大对象断点续传（分片级重传）尚未实现 | ✅ 多目标与持久重试已实现，⚠️ 大对象断点续传未实现 |
| WebDAV | 支持 | 已实现基础 WebDAV 网关（S3 密钥 Basic 认证、单节点） | ✅ 基础已实现 |
| K8s Helm | 支持 | 已提供 helm/fnos-oss Chart | ✅ 基础已实现 |
| 分布式纠删码/自动修复/多节点 | 支持 | 单节点 2+1 XOR 与多节点 Reed-Solomon（默认 4+2、可配 K/M ≤32、`erasureNodes`+`OSS_SHARD_LISTEN` 分片服务）纠删；元数据仍在本地 bbolt（非分布式元数据集群）；读取校验分片 SHA-256 自动重建；`HealErasure` 每 10 分钟深度巡检修复坏/缺片；管理 API 查看/手动修复 | ✅ 多节点纠删与 bitrot 巡检已实现，⚠️ 分布式元数据与自动扩缩容未实现 |
| 站点复制（跨实例） | 支持 | 远端 S3 SigV4 同步推送 PUT/DELETE（单规则、前缀、可选删除传播、密钥隐藏）；无复制队列/重试/断点续传 | ✅ 基础已实现，⚠️ 高级特性未实现 |
| IAM/STS 与多租户 | 支持 | IAM policy（通配符 Allow/Deny）、用户、角色、AssumeRole 临时凭证（SessionToken/过期）、租户字段与 ListBuckets/桶隔离；用户组已支持（策略合并、禁用用户拒发密钥）；IAM Condition 条件键已支持：IpAddress/NotIpAddress、StringEquals/StringNotEquals/StringEqualsIgnoreCase、StringLike/StringNotLike、Bool，S3 鉴权传入 aws:SourceIp、s3:prefix、s3:delimiter、s3:max-keys、aws:SecureTransport；显式 Deny 优先 | ✅ 基础已实现，⚠️ 高级 IAM 未实现 |
| OIDC / SSO / 多租户 | 支持 | OIDC 授权码 + PKCE S256 已实现、JWKS 校验、管理员组/邮箱映射；租户命名空间 | ✅ 基础 OIDC 已实现 |
| S3 Select | 支持 | 自研 CSV/JSON/GZIP + SQL 子集，event-stream 返回 | ✅ 基础已实现 |
| KMS / SSE-KMS | 支持 | 本地 KMS 密钥库 + aws:kms SSE；外部 KMS/HSM 信封加密（`/encrypt` `/decrypt`，DEK 包裹后存入对象元数据） | ✅ 本地与外部 KMS 信封均已实现 |
| FTP/SFTP/Swift API | 部分支持 | Swift v1 风格网关；FTP（明文、PASV、读写删列目录）；SFTP（SSH 密码认证、读写删改名列目录，随机主机密钥）；无 FTPS/SFTP 持久主机密钥管理 | ✅ 三者基础均已实现 |
| Web 控制台完整性（对象在线编辑、批量操作、用量图表） | 完整 | 已有概览/桶/密钥/设置/审计/文档、版本与保护、对象版本；缺在线编辑/批量/图表 | ⚠️ 部分 |
| 多架构镜像发布 / 已签名 fpk 上架 | 支持 | Dockerfile 多阶段、fpk 本地未签名（需证书/应用中心确认） | ⚠️ 待签名发布流程 |
| 客户端 SDK / 兼容性测试 | 多语言 | S3 标准兼容（rclone/AWS CLI 等） | ⚠️ 持续补齐测试 |

已完成（本仓库二次开发）：架构拆分、Docker/fnOS 部署、本地登录与飞牛免端口免密、桶配额、生命周期规则引擎、可观测性、版本控制、对象锁（WORM）、SSE-S3、SSE-KMS（本地 + 外部 KMS/HSM 信封）、SSE-C（含分片上传）、审计日志、Webhook 事件、同节点与跨实例多目标复制及持久重试队列、WebDAV/FTP/SFTP/Swift 网关、Helm Chart、S3 Select、IAM/STS/多租户/用户组/策略条件与可视化编辑、OIDC（PKCE）、2+1 XOR 与多节点 Reed-Solomon 纠删+bitrot 自愈、fpk 签名脚本。
尚未实现（与 RustFS 的剩余差距）：真正分布式元数据/自动扩缩容与集群成员管理、大对象复制分片级断点续传、MQ 事件通知（SQS/AMQP/NATS）、FTPS/SFTP 持久主机密钥、对象在线编辑/批量操作/用量图表、已用 fnOS 官方开发者证书签名上架（流程与脚本已备）、多语言 SDK 兼容性矩阵。

## 六、已知限制

- 配额在写入完成时校验，并发多请求可能短暂超限（写后检查，非预占）。
- 生命周期规则由后台每 10 分钟轮询清理，不保证秒级过期；受对象锁/法务保留保护的版本会被跳过，需人工处理；删除不进入回收站。
- `uploaded_bytes_total` 仅由管理端上传路径累加，S3 PUT 暂未计入。
- 单机 bbolt 元数据，不适合多实例同时写同一 data 目录。
- 版本控制/对象锁、SSE-S3/KMS、复制、WebDAV、FTP/SFTP/Swift、S3 Select 仅面向内部存储桶语义，文件夹绑定桶不支持版本化/SSE（返回 501）；FTP 为明文协议、SFTP 主机密钥每次启动随机生成，适合受控内网；仍未实现 MFA Delete、对象标签独立 API、真正分布式元数据集群、自动扩缩容、大对象复制分片级断点续传、MQ 事件通知；多节点 RS 纠删为单写者 + 远端分片 HTTP 节点模式，远端节点需通过 `OSS_SHARD_LISTEN` 启动且共享 `erasureToken`。
- 跨桶/跨实例多目标复制为同步执行，失败写入 bbolt `replqueue` 由后台每 30 秒重试；目标桶同样受配额/对象锁约束。SSE-C 对象不参与复制（含 SSE-C 分片完成的对象）；复制源/目标需显式携带对应客户密钥头。远端分片节点或外部 KMS 不可达时，RS 分片写入会回退本地并在下一轮自愈补齐（远端分片数量不足仍可能丢失容错裕度，建议至少配置 2 个远端节点以达到设计容错）。
- WebDAV 使用单节点内存锁、不支持文件锁跨重启持久化；重命名与目录删除通过复制后删除实现，非原子。
- SSE-S3 主密钥存于同一元数据库，适合静态加密与防直接读盘，不替代外部 KMS 的密钥托管与轮换能力。SSE-C 客户密钥只存在于请求中，丢失后对象不可恢复；服务端仅保存算法标记，不保存密钥或 MD5。外部 KMS 信封模式会为每个对象生成随机 DEK，需保证外部 KMS 的可用性与密钥持久化，否则历史对象不可解密。
