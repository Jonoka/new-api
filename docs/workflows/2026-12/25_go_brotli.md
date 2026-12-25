# Go 与 Brotli 安全更新

原 Docker 构建使用 Go 1.26.1，发布任务允许从 1.25.1 起选择工具链。现在模块最低版本、Docker 构建和发布任务统一为 [Go 1.26.12](https://go.dev/doc/devel/release#go1.26.minor)，包含证书、HTTP 和 MIME 安全修复。

Relay 的 `Content-Encoding: br` 请求经过 `DecompressRequestMiddleware`。原 Brotli v1.1.1 的解码器可过量分配内存。v1.3.0 包含 [GO-2026-6888](https://pkg.go.dev/vuln/GO-2026-6888) 的 v1.2.7 修复，现用的 `NewReader` 默认关闭大窗口扩展。模块校验和已与 Go 校验和数据库核对。

在 GitHub 托管的 Hermes Build Docker image 任务中检查模块完整性、正常与截断的请求体、转发和计费回归及全量 Go 测试。任务按摘要拉取 linux/amd64 镜像，并从 `/new-api` 的构建信息核对 Go 与 Brotli 版本。每次构建的摘要与实测版本见对应任务的运行摘要。

此次更新只涉及构建和依赖，沿用原有表结构。回退到旧镜像会重新引入旧版解码器和标准库。
