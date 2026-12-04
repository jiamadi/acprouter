# 项目开发要求

- 可执行命令放在 `cmd/<命令名>/`，项目根目录保留项目级配置、文档和脚本。
- 每个 Go 源码目录维护一个 `doc.go`，用 Go 包注释说明职责。目录职责变化时同步更新。
- 每个 Go 包目录最多保留一个 `*_test.go` 文件，例如 `session_test.go`。测试与被测代码放在同一目录，使用外部测试包（如 `package session_test`）。
- 通过导出函数、导出方法或公开协议入口验证可观察行为。适合参数化的场景使用表驱动用例。
- 使用 `make test` 运行测试和竞态检测。实际 Review 挂载用例需要 Linux、可用的 `/dev/fuse`、`fuse-overlayfs` 和 `fusermount3`。
