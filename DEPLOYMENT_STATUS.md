# 部署状态（已重置）

旧的宝塔 host-network 部署状态已废止，不能据此启动当前服务。旧状态中
引用的 `docker-compose.yml` 已删除，`18080` 端口和本机 MySQL 参数也不再是
默认配置。

当前部署基线：

- `compose.yaml` 使用固定 `172.30.0.0/24` 桥接网络并将宿主机 `18080` 映射到容器 `8080`，同时将 `host.docker.internal` 映射到 Docker 主机网关；
- `.env.example` 精确同步 `upstream/main`；
- 实际 `.env` 已配置本机性能、Webhook、WebApp、BT MySQL 和 Local Bot API 参数，并保持 Git 忽略；
- Bot 已从 Docker 固定网段连接宿主机 MariaDB，启动日志确认数据库版本 7、连接正常。
- 独立的 `telegram-bot-api` 容器已在 `telegram_bot_api_net` 内网运行，不映射宿主机端口；Bot 通过 `compose.local-bot-api.yaml` 挂载共享数据卷并使用 `BOT_API_URL`，用于接收超过云端 20 MB 下载限制的压缩包。
- `telegram-bot-api` 当前限制为最多 1 GiB 内存、2 CPU；单 Bot 登录后的实测 RSS 约 39–45 MiB。实际 45–50 MB ZIP 仍需在 Telegram 客户端完成最终验收。

重新部署时请从 `.env.example` 复制出新的 `.env`，并按 README 的通用 Docker
Compose 说明配置。历史部署过程见
`docs/phase-deliveries/2026-07-03-docker-compose-bt-webapp-deployment.md`。
