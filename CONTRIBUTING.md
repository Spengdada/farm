# 参与开发

## 环境

- Go 1.27+（`go.mod` 为准）
- 不需要 CGO：SQLite 用 `modernc.org/sqlite`
- 前端是原生 JS/CSS，无构建步骤，改完刷新即可

## 常用命令

```bash
make build      # 本机二进制 → bin/farm
make test       # go test ./...
make vet        # go vet ./...
make release    # 交叉编译 + sha256
```

没有 `make` 时：

```bash
go build -o bin/farm ./cmd/farm
go test ./...
```

## 代码约定

- 单二进制、零运行时依赖；前端资源用 `embed` 打进二进制。
- 包依赖方向：`protocol` 不认识 `hub`/`agent`；`cli` 只走 HTTP，不 import `hub`；`storage` 只有单写协程。
- 任何新增的远端执行路径都必须：过高危门禁 → 写审计 → 输出脱敏。
- 涉及路径拼接一律走 `pathx` / `safepath`，不要手写 `filepath.Join` 后直接 `os.Open`。
- 错误信息给操作者看，不要泄露令牌、`nodes.yaml` 原文、unit 文件。

## 提交

- 一个提交只做一件事；提交信息用 `area: 一句话`（如 `ui: 添加设备向导`）。
- 改行为必须带测试；修 bug 先写能复现的失败用例。
- 不要提交 `bin/`、`dist/`、`*.token`、`nodes.yaml`、含真实 secret 的 toml。

## 发布

版本号在 `cmd/farm/main.go` 的 `Version`，发布时用 `-ldflags "-X main.Version=x.y.z"` 注入；CHANGELOG 记 `Added/Changed/Fixed/Security`。
