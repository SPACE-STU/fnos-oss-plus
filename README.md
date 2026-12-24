# fnOS OSS Plus（fnos-oss-plus）

[![Version](https://img.shields.io/badge/version-1.0.44-3b7bff)](#)
[![Platform](https://img.shields.io/badge/platform-x86%20%7C%20arm-4d8dff)](#安装)
[![Go](https://img.shields.io/badge/go-1.25%2B-00add8?logo=go&logoColor=white)](https://go.dev/)
[![fnOS](https://img.shields.io/badge/fnOS-1.2.0%2B-1f2937)](#安装)

> 本项目基于 [Contribuv/fnos-oss](https://github.com/Contribuv/fnos-oss) v1.0.44 进行二次开发。在保留原项目 S3 兼容核心、飞牛 fnOS 集成与轻量单二进制部署方式的基础上，本版本增加了模块化架构拆分、数据保护、多协议网关、官网展示与 fpk 下载等增强能力。

fnOS OSS Plus 是一款可安装到飞牛 fnOS 的单机 S3 兼容对象存储。服务端是单个 Go 二进制，管理端内嵌在二进制中，既可通过飞牛统一网关访问，也可在 Docker 环境中通过独立端口访问；S3 API 使用独立 TCP 端口，供 rclone、AWS CLI、boto3 等客户端连接。

> 命名说明：为了便于与原项目区分，GitHub 仓库与项目名称使用 **fnOS OSS Plus / fnos-oss-plus**；为兼容已有 fnOS 应用中心及数据目录，应用标识、部分容器名称与 fpk 文件名仍沿用 `fnos-oss`。

## 核心能力

- **S3 兼容接口**：Signature V4 Header 签名与 Presigned URL、`aws-chunked` 流式上传、分块验签、Bucket/Object CRUD、ListObjects V1/V2、Range 下载、CopyObject、DeleteObjects、CORS。
- **分段上传**：Create / UploadPart / Complete / Abort / ListParts / ListUploads，并支持分段上传的 SSE-C 加密。
- **访问密钥**：按存储桶绑定、只读权限、启用/停用、最近使用时间；未选择存储桶时表示不限制。
- **管理端**：概览、存储桶、访问密钥、连接配置、反向代理、网络安全、通用设置、审计日志、使用说明、开发文档与意见反馈。
- **对象与密钥管理**：桶配额、生命周期规则引擎、版本控制、对象锁（GOVERNANCE / COMPLIANCE）、法务保留（Legal Hold）。
- **数据保护**：SSE-S3、本地 SSE-KMS、外部 KMS/HSM 信封加密、SSE-C；同节点/跨实例多目标复制与持久重试队列。
- **纠删与自愈**：2+1 XOR、多节点 Reed-Solomon 纠删（默认 4+2）、bitrot 巡检与坏片自愈。
- **多协议接入**：WebDAV、FTP、SFTP、OpenStack Swift 网关，以及 S3 Select。
- **可观测与通知**：`/healthz`、`/readyz`、`/metrics` Prometheus 指标、审计日志与 Webhook 通知。
- **身份接入**：本地管理员登录、飞牛网关免密、OIDC（PKCE S256）单点登录、IAM 策略/角色/STS API（供兼容与高级接入使用）。
- **官网与下载**：根路径 `/` 提供产品官网，支持展示产品能力并通过 `/download/<name>.fpk` 下载安装包。
- **部署形态**：飞牛 fnOS fpk、Docker Compose、Helm Chart。

> 管理端默认隐藏 IAM 用户、用户组、策略与角色管理界面，面向个人自托管场景保持界面简洁；相关后端管理 API 仍保留用于兼容和高级配置。

## 安装

### 飞牛 fnOS

1. 在飞牛应用中心选择「手动安装」，上传对应架构的 `.fpk` 文件。
2. 安装向导填写 **S3 TCP 端口**（默认 `9100`，范围 `1024-65535`），并选择已有数据的处理方式：
   - **沿用已有数据（推荐）**：检测到旧数据库时保留全部存储桶、对象与访问密钥。
   - **全新安装**：先将旧数据备份为 `data.keep-日期时间`，再创建空数据库。
3. 安装完成后，从飞牛桌面打开「轻量对象存储」图标。
4. 在管理端「访问密钥」页面复制默认密钥，或为不同客户端新建独立密钥。
5. 在「连接配置」页面查看 Endpoint 与客户端示例。

管理后台默认位于 `/console/`，可通过 `OSS_ADMIN_PATH` 环境变量或配置项 `admin_path` 自定义；已有部署会沿用已保存的 `admin_path`。公开根路径 `/` 显示产品官网。飞牛统一网关下 `/app/fnos-oss/` 仍可直接打开管理后台。

### Docker Compose

```bash
mkdir -p data
docker compose up -d --build
```

- S3 API：`http://HOST:9100`
- 管理端：`http://HOST:9101/console/`（`OSS_ADMIN_PATH` 可配置）
- 数据目录：容器内 `/data`，建议映射到宿主机持久化目录
- 首次启动会随机生成管理员密码并写入 `/data/initial-admin-password`（`0600`，修改密码后自动删除）
- WebDAV、Swift、FTP、SFTP、分片节点端口可在 `docker-compose.yml` 中按需开启或调整

### 官网 fpk 下载

将公开的 fpk 安装包放入数据目录的 `downloads/`（例如 Docker 的 `/data/downloads/`，fnOS 数据目录下的 `data/downloads/`），官网下载按钮会通过以下地址提供附件下载：

- `GET /download/fnos-oss_1.0.44_x86.fpk`
- `GET /download/fnos-oss_1.0.44_arm.fpk`

下载接口仅允许单层 `.fpk` 文件名，不提供目录列表，并拒绝路径穿越。

## 客户端配置

通用参数：

```text
Endpoint        http://NAS_IP:9100
Access Key      <管理端创建>
Secret Key      <管理端创建>
Region          us-east-1
Signature       AWS Signature V4
Addressing      Path style（必须）
```

rclone 示例：

```ini
[fnos-oss]
type = s3
provider = Other
access_key_id = <Access Key>
secret_access_key = <Secret Key>
endpoint = http://NAS_IP:9100
region = us-east-1
force_path_style = true
```

```bash
rclone lsd fnos-oss:
rclone copy ./data fnos-oss:mybucket/data
```

更多客户端与开发说明见管理端「使用说明」「开发文档」以及 [docs/private-bucket-presign.md](docs/private-bucket-presign.md)。

## 公网访问与安全

- 公网使用请通过 HTTPS 反向代理终止 TLS，不要直接暴露管理端端口。
- 详细的反向代理示例（1Panel / OpenResty）见 [docs/deploy.md](docs/deploy.md)。
- 飞牛统一网关通过 Unix Socket 注入登录态；管理端本地登录支持 PBKDF2-HMAC-SHA256 密码、HMAC 会话 Cookie、CSRF 校验和登录失败限速。
- S3 端口不经过飞牛登录校验，应仅暴露给可信网络或通过 HTTPS 反向代理并叠加访问限制。
- 首次部署后请立即修改默认/初始管理员密码，并妥善保管 S3 Access Key 与 Secret Key。

## 数据与备份

- 数据目录：`${TRIM_PKGVAR}/data`
  - `meta.db`：bbolt 元数据（存储桶、对象索引、密钥、设置等）
  - `objects/`：对象内容，按对象键的 SHA-256 分片存放
  - `uploads/`、`tmp/`：分段上传与写入临时文件
  - `audit/`：审计日志
  - `logs/`：运行日志
  - `allowed-roots.json`：飞牛授权目录记录
- 管理端「设置 → 备份与恢复」可下载完整备份（`.tar.gz`）或 `meta.db`，也可上传恢复。
- 升级前会自动把 `meta.db` 快照为 `${TRIM_PKGVAR}/meta.db.pre-日期时间`（保留最近 3 份）。
- 迁移到另一台飞牛时，先安装同版本并启动一次，再停止应用并覆盖数据目录、修正属主；绑定飞牛文件夹的桶需要重新指向新机器的实际目录。

## 构建与测试

依赖：

- Go 1.25+
- [fnpack](https://developer.fnnas.com/docs/cli/fnpack/) 1.3.x（带 `cert` 命令的版本）
- Linux/macOS 使用 bash，Windows 使用 PowerShell 5.1+

Linux / macOS：

```bash
FNPACK=/usr/local/bin/fnpack ./build.sh
# 只构建 x86_64
ARCHS="amd64:x86" ./build.sh
# 签名打包
SIGN_KEY=./developer.key SIGN_CERT=./developer.crt ./build.sh
```

Windows：

```powershell
.\build.ps1 -Fnpack C:\path\to\fnpack.exe
.\build.ps1 -Fnpack C:\path\to\fnpack.exe -SkipFpk
```

输出位于 `dist/`：`fnos-oss_1.0.44_x86.fpk`（x86_64）、`fnos-oss_1.0.44_arm.fpk`（ARM64）。未提供签名证书时构建脚本会生成未签名包，适合本地安装与测试；正式上架需使用飞牛开发者证书签名。

测试：

```bash
go test ./...
```

## 已知限制

- 单节点元数据与服务控制面，不是完整的分布式集群；多节点纠删需要额外分片节点支持。
- 复制与通知为异步机制；部分 S3 高级能力仍以自身 API 与 S3 子集实现为准。
- 桶策略仅支持 `private` 与 `public-read`；未实现完整静态网站托管。
- 管理端 IAM 用户/用户组/策略/角色界面默认隐藏，需要高级策略配置时使用管理 API。
- 内置入口可使用飞牛证书提供 HTTPS；Docker/独立部署的公网 TLS 请交由反向代理终止。
- 安装包默认未签名，安装前请确认来源并备份数据。

## 目录结构

```text
cmd/ossd/            服务入口（S3 TCP + 管理端 Unix Socket）
internal/s3/         S3 协议、SigV4、分块上传、Presign、版本与对象锁
internal/store/      bbolt 元数据、对象存储、配额、复制、纠删与自愈
internal/admin/      管理 API、官网、下载、备份、活动日志
internal/auth/       本地管理员、OIDC 与会话认证
internal/audit/      审计日志
internal/observability/ 健康检查与 Prometheus 指标
internal/webui/      内嵌管理端 SPA 与官网页
internal/webdav/     WebDAV 网关
internal/ftp/        FTP 网关
internal/sftp/       SFTP 网关
internal/swift/      Swift 网关
internal/config/     配置加载与环境变量覆盖
pack/                fnOS fpk 打包目录（manifest、wizard、cmd、图标）
helm/fnos-oss/       Helm Chart
tools/               辅助脚本与签名工具
docs/                部署指南、截图与专项文档
build.ps1 / build.sh 交叉编译 + fnpack 打包
```

## 文档

- [部署指南与二次开发说明（docs/deploy.md）](docs/deploy.md)：Docker/飞牛部署、环境变量、反向代理、安全模型、功能清单与已知限制
- [私有桶预签名访问说明](docs/private-bucket-presign.md)
- [界面截图](docs/screenshots/)

## 开源说明与致谢

本项目基于 [Contribuv/fnos-oss](https://github.com/Contribuv/fnos-oss) v1.0.44 二次开发，感谢原项目作者及贡献者提供的优秀基础。原项目采用的上游署名与致谢信息保留在项目相关文件中；本仓库的增强功能与修改由本仓库维护者继续维护。
