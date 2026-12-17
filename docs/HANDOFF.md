# 项目接棒入口

## 1. 项目定位

`chiaki-sticker-bot` 是一个自托管 Telegram sticker bot，用于：

- 导入 LINE / Kakao 贴纸包到 Telegram；
- 创建、下载、管理 Telegram sticker set / CustomEmoji；
- 通过 WebApp 做可视化管理；
- 可选使用 MySQL 记录和搜索贴纸数据。

当前项目 fork 原始 `moe-sticker-bot`，早期目标偏低内存 Fly.io 部署；部署配置现以 `upstream/main` 的通用 Docker Compose 基线重新开始。

## 2. 当前阶段

当前阶段：

- 贴纸克隆链路优化与 Custom Emoji / 链接直达：`docs/phase-deliveries/2026-12-17-clone-pipeline-and-custom-emoji.md`。代码、单测、竞态检查、容器健康检查和真实 Telegram 克隆均已验收。

近期已验收阶段：

- 贴纸选择菜单克隆入口：`docs/phase-deliveries/2026-08-30-sticker-clone-menu-entry.md`；
- `/manage` 标题同步修复：`docs/phase-deliveries/2026-08-28-manage-title-sync.md`；
- 管理员 Telegram 贴纸包复制：`docs/phase-deliveries/2026-08-28-admin-sticker-clone.md`。

当前部署基线：

- `compose.yaml` 保留容器内 `8080` 服务，宿主机映射为 `18080:8080`，固定 Bot 网段为 `172.30.0.0/24`，并增加 `host.docker.internal` 主机网关映射以连接宿主机 MySQL；
- 共享 Telegram Local Bot API 作为独立容器运行；本项目仅通过可选的 `BOT_API_URL` 和 `compose.local-bot-api.yaml` 接入，不把服务编入主 Compose；
- Local Bot API 不映射宿主机端口，使用外部网络 `telegram_bot_api_net` 和外部卷 `telegram-bot-api-data`。该卷以相同路径只读挂载到 Bot，以兼容 Local Bot API 返回的绝对文件路径；
- `.env.example` 仅比上游增加可选 `BOT_API_URL` 示例；主机专用值放在 Git 忽略的实际 `.env`；
- `docker-compose.yml` 已删除；
- 实际 `.env` 含 secrets，不得提交；当前已启用 Webhook、WebApp、MariaDB 和 Local Bot API；
- Telegram 命令菜单已注册；
- `.tgs -> gif` 默认使用 `MSB_TGS_GIF_BACKEND=auto`，优先 lottie-converter + gifski，失败回退 rlottie-python；
- Telegram bot 与 WebApp 面向用户的中文交互文案已切换为简体中文。
- 新建超过 200 个项目的 Custom Emoji 时，会按每包最多 200 个自动拆分并返回全部分包。
- Telegram 上传媒体会保留或推断扩展名；ZIP 支持中文文件名并过滤无关文件；MP4、MOV、WebM 直接进入 ffmpeg 转换。
- 上述上传修复与 TGS 透明 GIF 双线路并存，未替换 `MSB_TGS_GIF_BACKEND=auto` 的 lottie-converter/gifski 优先策略。
- `/clone` 已加入命令菜单，仅管理员可用；直接复用来源贴纸 `file_id` 创建新包，不下载或转码来源文件。贴纸操作菜单的第二项也可直接启动该流程。
- 菜单中的克隆按钮按身份分流：管理员在当前 Bot 直接克隆；普通用户看到 Premium 文案并跳转 `@nebuluxe_bot`。
- 贴纸提交进度条已改为单协程异步刷新（终态 `setNow` 同步保序），并采用动态最小间隔（默认 150ms）与温和退避恢复；`/clone` 跳过准备与转换等待，批量创建支持 `429` 重试、慢 `429` 二分缩批与单张坏图 2 轮止损，遇到源端不可用贴纸时跳过并正常入库、发送预览与跳过序号汇总。默认克隆并发为 `1`（可通过 `MSB_CLONE_CONCURRENCY=1..5` 覆写），每次提交输出 `Sticker set commit summary.` 日志。
- 直接发送单独的 Custom Emoji（经 `getCustomEmojiStickers` 反查）或 `t.me/addemoji/...` / `t.me/addstickers/...` 链接均可弹出含克隆入口的操作菜单；Custom Emoji 自动生成 `https://t.me/addemoji/<id>` 链接并发送原生预览卡片。
- `Dockerfile` 默认改为从 BtbN FFmpeg-Builds 的 `latest` 标签拉取 `ffmpeg-master-latest-linux64-lgpl.tar.xz`（保留 `webp_anim` / `libwebp` / `libvpx-vp9` 校验与 build-arg 覆盖）。
- `/manage` 修改标题成功后，会同步当前会话、`stickers.tg_title` 和 `line.tg_title`，避免管理列表和搜索结果显示旧标题；真实 Telegram 验收已通过。

旧宝塔 host-network 部署的历史记录见阶段交付包，不作为当前部署依据。

## 3. 目录结构速览

```text
README.md                         项目入口和通用部署说明
DEPLOY_DOCKER_COMPOSE.md          已废止的宝塔部署手册（历史存档）
DEPLOYMENT_STATUS.md              已废止的宝塔部署状态（历史存档）
.env.example                      环境变量模板，不含真实 secrets
compose.yaml                      当前 Compose 部署定义（与上游同步）
start-bot.sh                      容器启动脚本
scripts/init-db-schema.sh          数据库 schema 初始化脚本
third_party/lottie-converter/       TGS 透明 GIF 新后端 vendored 源码
web/nginx/fly.conf                容器内部 nginx 配置
docs/HANDOFF.md                   当前接棒入口
docs/PROTOCOL.md                  阶段性交付包协议
docs/phase-deliveries/            已验收阶段的正式交付包
docs/evidence/                    验证证据，可选
docs/runbooks/                    人工复现步骤，可选
docs/decisions/                   长期决策，可选
```

## 4. 已完成阶段性交付包

- `2026-08-27-deployment-baseline-reset.md`：将部署模板重置为上游通用 Compose 基线，移除旧 host-network 定义。
- `2026-07-03-docker-compose-bt-webapp-deployment.md`：历史上的 Docker Compose + 宝塔 + 本地 MySQL + WebApp 部署记录，已不再是当前基线。
- `2026-07-07-db-schema-init-script.md`：新增幂等数据库 schema 初始化脚本，替代部署文档中的手写 SQL。
- `2026-07-07-tgs-transparent-gif-backend.md`：新增 `.tgs -> gif` 双线路后端，优先 lottie-converter + gifski，解决官方 TGS 转 GIF 黑底问题。
- `2026-07-08-user-facing-simplified-chinese.md`：将 Telegram bot 与 WebApp 用户交互中文文案从繁体切换为简体，保持功能逻辑不变。
- `2026-07-13-upstream-custom-emoji-split-merge.md`：合并上游 Custom Emoji 超过 200 个项目时自动拆包的修复，并保留本项目简体中文提示。
- `2026-07-15-upstream-upload-pipeline-fixes.md`：合并上传扩展名、压缩包过滤、中文 ZIP 文件名和视频 ffmpeg 路由修复，并确认不影响 TGS 透明 GIF 线路。
- `2026-08-28-admin-sticker-clone.md`：新增管理员专用 Telegram 贴纸包复制能力，直接复用来源 `file_id`。
- `2026-08-28-manage-title-sync.md`：修复 `/manage` 修改标题后数据库列表仍显示旧标题的问题。
- `2026-08-30-sticker-clone-menu-entry.md`：在贴纸选择菜单增加管理员直达 clone、普通用户 Premium 跳转入口。
- `2026-12-17-clone-pipeline-and-custom-emoji.md`：优化克隆进度条/重试/坏图跳过与耗时日志，支持直接发送 Custom Emoji 或 `t.me/addemoji` / `addstickers` 链接克隆，并修复 `Dockerfile` 过期的 BtbN FFmpeg 链接。

## 5. 当前待解决问题

- 需要甲方在 Telegram 客户端人工确认：
  - `/start` 是否稳定回复；
  - 左下角命令菜单是否刷新出现；
  - `/manage` 打开的 WebApp 是否能正常使用。
- 数据库 schema 初始化脚本已补充并验收：`scripts/init-db-schema.sh`。
- TGS 透明 GIF 后端已补充并验收：`MSB_TGS_GIF_BACKEND=auto`。
- 用户交互中文简体化已补充并验收：`docs/phase-deliveries/2026-07-08-user-facing-simplified-chinese.md`。
- Custom Emoji 自动拆包修复已合并并通过全仓库 Go 测试；仍需甲方在真实 Telegram 环境验证超过 200 个项目的导入。
- 上传与压缩包处理修复已合并，通过全仓库测试和 MP4 实际转换测试，甲方已完成实际验证并确认结果 OK。
- Telegram 云端 Bot API 的 20 MB 下载限制已通过独立 Local Bot API 绕开；服务、Webhook、数据库与健康检查均已验证，仍需甲方重发原 45–50 MB ZIP 验证完整下载、解压和 GIF 转换流程。
- 管理员 `/clone`、贴纸菜单直达入口及 `/manage` 标题同步均已完成真实 Telegram 验收。
- 克隆链路优化、坏图跳过收尾、Custom Emoji / 链接直达克隆与 `addemoji` 链接适配均已完成真实 Telegram 验收。
- 后续可补充 smoke test 脚本，自动验证 health、webhook info、commands、WebApp 静态资源。

## 6. 接棒契约

任何新单智能体 / 专家团队 / 下一任乙方接手后，必须遵守：

1. 甲方不满意时，继续推进；
2. 智能体只承担自己力所能及、可稳定执行的验证；
3. 人类更好操作或更适合判断的验证，应明确交给人类；
4. 甲方满意时，生成阶段性交付包；
5. 阶段性交付包必须说明原始需求、验收结论、最终方案、当前状态、新增能力、操作步骤、验证方式、踩坑边界和接手说明；
6. 更新本接棒入口；
7. 不把中间混乱过程当成交付物；
8. 不把 runtime 数据、secrets、tokens、生成缓存提交进仓库。

## 7. 按需阅读索引

新团队不需要一开始读完所有材料。建议顺序：

1. 想了解当前干净部署基线：读 `README.md` 和 `compose.yaml`；
2. 想了解本次重置结果：读 `docs/phase-deliveries/2026-08-27-deployment-baseline-reset.md`；
3. 想查看旧宝塔部署历史：读 `DEPLOY_DOCKER_COMPOSE.md`、`DEPLOYMENT_STATUS.md` 或对应阶段交付包；
4. 想了解框架契约：读 `docs/PROTOCOL.md`；
5. 想继续开发：从 `cmd/moe-sticker-bot/main.go`、`core/init.go`、`core/webapp.go`、`pkg/msbimport/` 开始。
