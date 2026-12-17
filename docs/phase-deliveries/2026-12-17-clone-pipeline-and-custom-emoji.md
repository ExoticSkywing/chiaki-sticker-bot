# 阶段性交付包：贴纸克隆链路优化与 Custom Emoji / 链接直达

## 1. 甲方原始问题 / 需求

1. 管理员使用 `/clone` 克隆 50 张以上 Telegram 贴纸包时，处理进度条偏慢；
2. 遇到包含 Telegram 服务端已损坏/不可用贴纸的源包时，批量创建和逐张重试会反复触发 `429 retry after 8` 并拖到近 5 分钟，最终整包报 `Fatal error`、未入库也无预览；
3. 直接发送 Telegram 会员自定义表情（Custom Emoji）时 Bot 无法识别，直接发送 `t.me/addemoji/...` 链接时只弹出 `Yes / No` 下载提示，必须手工拼 `/clone <链接>` 才能去除原包标题中的广告并克隆；
4. 重新构建镜像时，`Dockerfile` 中写死的 BtbN FFmpeg 历史 autobuild 链接已过期（404）。

## 2. 阶段性验收结论

所有改动已通过全仓库 Go 编译、单元测试、`go test -race` 与 `git diff --check`，容器已使用 `compose.yaml` + `compose.local-bot-api.yaml` 重建部署，`/health` 返回 `ok`。

真实 Telegram 环境已完成两项核心验证：
- 含 3 张源端不可用贴纸的 120 张贴纸包克隆成功跳过坏图并正常入库（`117/120`），并明确汇总跳过序号；
- 48 个元素的 Custom Emoji 表情包（`tiezhitiezhi0029`）完成单批克隆与入库（`48/48`，`batchDur=24.548s`，`errors=0`，`floods=0`）。

甲方已确认收口并要求整理提交与推送。

## 3. 最终有效方案

### 3.1 克隆提交与进度条优化
- **异步非阻塞进度条（`core/progress.go`、`core/states.go`、`core/sticker.go`）**：`newProgressEditor` 启用单协程异步刷新，`set()` 仅写入待发送文本并立即返回，由后台按 3 秒节流窗口合并提交 `editMessageText`；`setNow()` 通过 `sendMu` 同步串行落盘以保证终态（`Success!`）严格最后到达；通过 `defer pe.close()` 回收后台等待。
- **批量创建 `429` 重试与二分缩批（`core/sticker.go`）**：
  - `createStickerSetBatch` 每次重试前拷贝 `inputs` 切片，避免 `telebot.CreateStickerSet` 原地改写 `file://` 为 `attach://` 导致文件上传重试失效；
  - 遇到 `tele.FloodError` 先即时查询一次目标包是否已建好；未建出时，普通快速 `429` 按 `RetryAfter` 等待并在重试前复查；慢 `429`（`elapsed >= 5s && retryAfter >= 5`）判定为坏 `file_id` 伪限流，跳过额外 8 秒等待并执行二分缩批（`50 -> 25 -> 12 -> 6`），尽快建出不含坏图的前缀。
- **动态最小间隔与温和退避（`core/sticker.go`）**：
  - 引入 `stickerCommitPacer`，仅在 `AddSticker` 实际耗时小于 `150ms` 时补齐差值，避免对本身较慢的 RPC 叠加无用休眠；
  - 移除单次 `429` 后每张固定等待 10–19 秒 / 60–69 秒的惩罚，改为按 `RetryAfter + 1s` 精确退避并温和抬升间隔至 1–5 秒，连续成功 5 张后逐步恢复至 `150ms`；所有等待支持 `context` 取消。
- **坏图快速止损与部分成功收尾（`core/sticker.go`、`core/message.go`）**：
  - 单张 `file_id` 连续 2 次触发慢 `429` 即止损，且不弹出误导性限流警告；
  - `/clone` 只要至少成功 1 张，即正常写入 `stickers` 表、展示 `Success! (X/Y, Z skipped) /start`、发送 `sendSFromSS` 预览，并汇总提示被跳过的 1-based 序号；若开头贴纸不可用则顺延使用首张健康贴纸建包；
  - `/clone` 跳过无意义的 `waitImportPreparation` 与 `waitStickerConversionProgress`；心跳改为简体中文并显示批量进度；每次提交结束输出 `Sticker set commit summary.`（含 `batchDur`、`avgSingleDur`、`floods`、`totalDur` 等）；
  - 默认克隆追加并发保持为 `1`（严格保序且避开 Telegram 单包排队惩罚），保留 `MSB_CLONE_CONCURRENCY=1..5` 环境变量作为可选覆写入口；`sendSFromSS` 增加空结果保护。

### 3.2 Custom Emoji 与链接直达克隆
- **纯自定义表情消息识别（`core/util.go`、`core/states.go`、`core/sticker_clone.go`）**：通过 `isBareCustomEmojiMessage`（按 UTF-16 偏移检查仅含 `custom_emoji` 实体与空白）识别单独发送的 Custom Emoji，调用 `getCustomEmojiStickers` 反查 `set_name` 与 `Sticker` 元数据；无会话时复用现有贴纸操作菜单（含克隆入口），`/clone` 命令及来源等待阶段也支持直接发送自定义表情；下载/克隆/管理回调统一兼容自定义表情与链接；`getSIDFromMessage` 解析链接时去除 query 参数与尾部斜杠。
- **Telegram 链接操作菜单（`core/message.go`）**：将 `sendAskWantSDown` 与 `sendAskTGLinkChoice` 统一改为 `buildTGLinkChoiceMarkup`，直接发送 `t.me/addemoji/...` / `t.me/addstickers/...` 时提供「下载 / 克隆贴纸包 / 取消或管理」，复用 `insertCloneChoice` 的管理员直达与普通用户 Premium 分流逻辑。
- **Custom Emoji 链接与预览适配（`core/message.go`）**：新增 `stickerSetURL`，对 `custom_emoji` 统一生成 `https://t.me/addemoji/<id>`；`sendSFromSS` 对 `custom_emoji` 改为发送 `addemoji` 链接以渲染 Telegram 原生表情包预览卡片。

### 3.3 构建依赖修复
- **FFmpeg 下载地址更新（`Dockerfile`）**：将 `FFMPEG_BUILD_TAG` / `FFMPEG_ASSET` 默认值从过期的 `autobuild-2026-08-27-16-45` 改为 `latest` / `ffmpeg-master-latest-linux64-lgpl.tar.xz`，继续支持 `--build-arg` 固定版本，并保留 `webp_anim`、`libwebp`、`libvpx-vp9` 构建期校验。

## 4. 当前项目状态

- 线上容器 `chiaki-sticker-bot-moe-sticker-bot-1` 已基于最新代码重建并运行，映射 `18080:8080`，连接宿主机 MariaDB（`dbVer: 7`）与共享 `telegram-bot-api` 容器；
- 未改动数据库 schema、`.env` / `.env.example`、`compose.yaml`、`compose.local-bot-api.yaml`、WebApp 或 TGS 转换后端，未新增 Go 依赖；
- `MSB_CLONE_CONCURRENCY` 为可选运行时环境变量，默认 `1`。

## 5. 本阶段新增能力

- `/clone` 异步进度条刷新、自适应请求间隔与阶段耗时统计日志；
- 批量创建 `429` 重试、慢 `429` 二分缩批与坏图 2 轮止损；
- `/clone` 自动跳过源端不可用贴纸并正常入库、发送预览与跳过序号汇总；
- 直接发送 Custom Emoji 或 `t.me/addemoji/...` / `t.me/addstickers/...` 链接即可弹出含克隆入口的操作菜单；
- Custom Emoji 自动输出 `https://t.me/addemoji/<id>` 链接与原生预览卡片。

## 6. 人工复现 / 操作步骤

```bash
cd /root/data/docker_data/chiaki-sticker-bot
docker compose -f compose.yaml -f compose.local-bot-api.yaml up -d --build
curl -fsS http://127.0.0.1:18080/health
docker logs --tail 20 chiaki-sticker-bot-moe-sticker-bot-1
```

## 7. 验证方式

智能体已执行并通过：
- `gofmt -l core/`
- `go build ./...`
- `go test -count=1 ./...`
- `go test -race -count=1 ./core`
- `git diff --check`
- `docker compose -f compose.yaml -f compose.local-bot-api.yaml config --quiet`
- `docker compose -f compose.yaml -f compose.local-bot-api.yaml up -d --build`
- `curl -fsS http://127.0.0.1:18080/health`（返回 `ok`）
- 容器启动日志与真实克隆摘要日志核验（`Bot OK.`、`MariaDB OK.`、`Sticker set commit summary.`）

需要人类执行或确认：
- 后续若需验证非管理员视角，确认发送 `t.me/addemoji/...` / `t.me/addstickers/...` 与 Custom Emoji 时菜单第二项仍跳转 `https://t.me/nebuluxe_bot`；
- 如遇大包（>50 张）需要对比耗时，可查看容器日志中的 `Sticker set commit summary.`。

## 8. 踩坑点 / 边界

- **Telegram 单包串行排队**：实测对同一贴纸包启用 3 路并发 `addStickerToSet` 会让健康贴纸有效耗时从约 `0.91s/张` 恶化到约 `1.41s/张`（并触发 `retry after 1` 真频控），因此默认并发固定为 `1`；
- **跨 DC 克隆无法按 `file_unique_id` 重排**：实测 DC5 → DC2 克隆时 Telegram 会重新生成 `file_unique_id` 并轻微改变 `file_size`，因此不要尝试在并发追加后按 `file_unique_id` 做 `setStickerPositionInSet` 归位；
- **坏图伪 `429`**：当源贴纸文件在 Telegram 服务端本身不可用（`getFile` 返回 `400 wrong file_id or the file is temporarily unavailable`）时，Local Bot API / TDLib 在 `createNewStickerSet` / `addStickerToSet` 中会卡约 8–12 秒后返回 `429 retry after 8`；代码通过 `isSlowBadFileFlood`（`elapsed >= 5s && retryAfter >= 5`）将其与普通 `retry after 1` 频控区分；
- **BtbN 历史链接过期**：BtbN 的带日期 `autobuild-*` 资产会在约 14 天后清理，若未来需可复现构建可改为内部镜像缓存或 `--build-arg` 固定版本。

## 9. 交接给下一团队的说明

- 核心改动集中在 `core/sticker.go`、`core/progress.go`、`core/util.go`、`core/states.go`、`core/sticker_clone.go`、`core/message.go` 及对应单测；
- 保留 `core/progress_test.go` 与 `core/sticker_commit_test.go` 作为后续调整进度节流、批建重试与 `MSB_CLONE_CONCURRENCY` 的回归基线；
- 同步上游时注意保留 `core/message.go` 的简体中文文案与 `buildTGLinkChoiceMarkup` / `stickerSetURL` 适配。

## 10. 后续建议

- 观察一段时间线上 `Sticker set commit summary.` 日志，确认各类贴纸包（含普通大包、视频贴纸与 Custom Emoji）的 `batchDur`、`avgSingleDur` 和 `floods` 表现；
- 若 `/manage` 列表页也希望为旧记录区分 `addemoji` 与 `addstickers`，可在后续单独补充数据库字段或查询逻辑（本阶段未改动 DB schema）。
