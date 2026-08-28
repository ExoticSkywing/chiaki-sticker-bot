# 阶段性交付包：管理员 Telegram 贴纸包复制

## 1. 甲方需求

甲方的主要场景是把现有 Telegram 贴纸包复制为自己创建的贴纸包，避免先下载原包、转换、分包，再手工多次上传。该能力要求仅管理员可用，并保持最小侵入式修改。

## 2. 代码审查结论

- 复用现有 `StickerFile`、`createStickerSetBatch` 和 `commitSingleticker` 的 `file_id` 路径，不下载或转码来源文件。
- 新增 `/clone` 命令并加入 Telegram 命令菜单；命令入口及每个会话状态都校验 `ADMIN_UID`。
- 发现并修复了两个提交前问题：拒绝管理员校验的返回值误判，以及 clone 成功后释放 `activeWg` 前清理会话导致的死锁。
- Telegram 在新建贴纸包后可能短暂返回 `Stickerset is invalid (400)`；现在仅对该特定传播延迟等待 1 秒、2 秒重试，其他 400 仍快速失败。
- clone 出现遗漏时返回失败，不再登记为完整成功。

## 3. 使用流程

管理员在私聊中发送：

```text
/clone https://t.me/addstickers/<source_set>
```

也可以先发送 `/clone`，再发送来源贴纸、Telegram 分享链接或贴纸包 ID。随后选择标题（可沿用原标题）、目标类型（Custom Emoji 来源可选择普通贴纸或沿用表情贴类型），再输入新短名称或选择自动生成。

## 4. 当前能力与边界

- 直接复用同一个 Bot 读取到的 Telegram `file_id`，保留来源顺序、每张贴纸的主要 Emoji 及 `static`/`animated`/`video` 格式。
- 首批使用 Telegram 批量创建接口，其余贴纸自动追加；全程沿用现有进度消息。
- 面具贴纸包暂不复制，因为当前 Bot API 数据模型没有完整传递 mask position 元数据。
- 来源贴纸包的 Emoji 字段由 Bot API 返回单个主要 Emoji；Telegram Bot API 不提供来源贴纸的完整多 Emoji 列表。
- 失败重试不会自动删除已经创建的部分贴纸包，便于管理员检查或手动清理。
- 之前产生的 `sticker_77ec0e0a_by_moesticker_bot` 仍是 116/117 的半成品，本阶段不会自动修改它；重新验证请使用新的目标短名称。

## 5. 变更文件

- `core/sticker_clone.go`：管理员命令、来源解析、类型选择、`file_id` 映射及会话流程。
- `core/sticker_clone_test.go`：来源解析、格式/Emoji 顺序及管理员鉴权测试。
- `core/init.go`、`core/states.go`、`core/message.go`、`core/define.go`：命令注册、状态分派及菜单文案。
- `core/sticker.go`：保留 clone 的来源 Emoji、失败不误报成功，以及新建后贴纸包传播延迟的有限重试。
- `core/sanitize_test.go`：`STICKERSET_INVALID` 暂时错误识别测试。

## 6. 智能体已执行的验证

```text
go test ./...
go test -race ./core
git diff --check
```

以上验证均通过。已检查 `origin/main` 与本地提交基线一致，未发现远端分叉。

## 7. 需要人类执行或确认

推送后重新构建并启动容器，然后使用一个新的目标短名称复制一个已知贴纸包，确认：

1. 最终贴纸数量与来源一致；
2. 第 50 张后的追加不再出现 `Stickerset is invalid` 遗漏；
3. 普通贴纸与 Custom Emoji 来源的目标类型选择符合预期；
4. 非管理员调用 `/clone` 只收到权限拒绝提示；
5. `/manage`、原有创建/导入流程仍可正常使用。

## 8. 接手说明

后续若同步上游，优先保留 `core/sticker_clone.go` 的独立边界，并注意不要把 clone 的来源 Emoji 覆盖回批量 Emoji。Local Bot API、TGS 转换后端和 FloodWait 逻辑不属于本阶段改动。
