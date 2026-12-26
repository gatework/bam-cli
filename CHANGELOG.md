# Changelog

## [Unreleased]

## v0.6.1（2026-12-26）

- 更新 netops、net-connector 和 expect。发行包提供 macOS arm64、Linux amd64 和 Linux arm64 版本。

## v0.6.0（2026-12-26）

- 迁移至 netops v1 及新版连接器，关闭执行回执句柄。升级前用原版本处理在途任务，保留旧数据和读取工具。新版本使用独立的 v1 数据目录。
- 继续使用 bam v0.6.0。普通修改默认预览，实际写入需要显式选择执行。
