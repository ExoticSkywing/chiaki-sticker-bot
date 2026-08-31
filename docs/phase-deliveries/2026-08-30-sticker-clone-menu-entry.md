# 阶段性交付包：贴纸选择菜单克隆入口

## 1. 原始需求

在用户发送 Telegram 贴纸后出现的操作菜单中，将“克隆贴纸包”放到第二项，
减少管理员发送 `/clone` 或回复贴纸再发送 `/clone` 的手工操作。同时保持真实
克隆能力仅管理员可用；普通用户看到 Premium 专属入口，并跳转到
`@nebuluxe_bot` 私聊。

## 2. 最终方案

- 在“下载当前贴纸”之后插入克隆按钮，不改变原有下载和管理按钮的行为；
- 管理员看到 `Clone sticker set/克隆贴纸包`，点击后直接使用菜单所回复的贴纸
  作为来源并进入现有 clone 会话；
- 非管理员看到 `Clone set (Premium)/克隆贴纸包（Premium）`，按钮为
  `https://t.me/nebuluxe_bot` URL，不会在当前 Bot 中启动 clone 会话；
- `startClone` 仍在服务端校验 `ADMIN_UID`，不能通过伪造 callback 绕过权限；
- 原有 `/clone` 命令继续可用，与菜单入口共用同一流程。

## 3. 变更边界

- `core/message.go`：插入按身份生成的第二项按钮；
- `core/define.go`：增加菜单 clone callback 常量；
- `core/states.go`：将管理员 callback 分派到 clone 流程；
- `core/sticker_clone.go`：抽取 `/clone` 与菜单共用的最小入口；
- `core/message_test.go`：覆盖管理员 callback、普通用户 URL、按钮顺序与短文案。

没有修改贴纸复制算法、数据库 schema、部署配置、Local Bot API、WebApp 或其他
用户流程，也没有新增依赖。

## 4. 验证与验收

智能体执行并通过：

```text
go test ./...
go test -race ./core
git diff --check
docker-compose config --quiet
curl -fsS http://127.0.0.1:18080/health
```

容器已由甲方使用 `docker-compose up -d --build` 重建，健康检查返回 `ok`。
甲方已在真实 Telegram 客户端完成测试并确认结果 OK，包括最终缩短后的按钮文案。

## 5. 接手说明

当前 Premium 跳转地址按需求固定为 `https://t.me/nebuluxe_bot`。如果未来需要在
不同部署间复用不同目标 Bot，再考虑将其提升为可选配置；当前保持常量可减少配置
字段和上游合并面。
