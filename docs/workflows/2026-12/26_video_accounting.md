# 沧元视频账务编译与轮询回归

[首次托管验收](https://github.com/Jonoka/new-api/actions/runs/51880541889) 在编译 middleware 的依赖时失败。
`model/task_accounting.go` 在任务交接和终态入账时使用了 `constant.TaskPlatformCangyuanVideo`，文件缺少对应的包导入。
补齐导入后，沿用两处平台判断和原有账务事务。

`TestTaskAccountingMediaDispatchCrossDatabase` 在 SQLite、PostgreSQL 和 MySQL 上验证并发交接只有一个赢家。
取得轮询租约后提交成功终态，回读派发表确认 `next_poll` 为零，并验证旧租约无法再次调度。
本地静态检查覆盖 Go 格式、引用和差异。编译、三库、竞态、镜像启动和排空后回退结果以 PR 26 对应提交的 Hermes 托管运行为准。
