# 阶段性交付包：`/manage` 标题同步修复

## 1. 原始问题

通过 `/manage` 修改贴纸包标题后，Telegram 端标题已经更新，但再次打开
`/manage` 列表仍显示旧标题。导入的 LINE/Kakao 贴纸包还可能在搜索结果中保留
旧标题。

## 2. 审查结论

`waitSTitle` 原先只调用 Telegram `SetStickerSetTitle`，没有更新本地数据库；
而 `/manage` 列表读取 `stickers.tg_title`，搜索读取 `line.tg_title`。当前会话
中的 `StickerData` 也没有更新，因此同一管理会话返回的菜单标题可能继续过期。

## 3. 修复内容

- Telegram 接受新标题后，立即更新当前会话中的标题及 `StickerSet.Title`；
- 新增数据库同步函数，在一个事务中更新 `stickers.tg_title` 和
  `line.tg_title`（按贴纸包 ID 更新所有匹配记录）；
- 数据库同步失败时记录带贴纸包 ID 的告警。Telegram 已成功修改，不进行不安全的
  回滚，也不把远程成功报告成失败。
- 未改变标题校验、Telegram API 调用、创建/导入/复制流程及部署配置。

## 4. 验证

智能体已执行：

```text
gofmt -w core/database.go core/states.go
go test ./...
go test -race ./core
git diff --check
```

以上检查通过。

需要人工在重建后的真实 Telegram 环境确认：

1. 进入 `/manage`，修改一个已有贴纸包标题；
2. 重新发送 `/manage`，确认列表显示新标题；
3. 对导入的贴纸包执行 `/search`，确认搜索结果也显示新标题；
4. 若数据库暂时不可用，确认 Telegram 标题仍成功修改，容器日志出现同步告警。

## 5. 接手说明

修复仅涉及 `core/database.go` 和 `core/states.go`，没有新增依赖或修改数据库
schema。后续同步上游时保留 `updateStickerSetTitle` 与 `waitSTitle` 成功分支的
同步调用即可。
