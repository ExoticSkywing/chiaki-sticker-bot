# 部署状态（已重置）

旧的宝塔 host-network 部署状态已废止，不能据此启动当前服务。旧状态中
引用的 `docker-compose.yml` 已删除，`18080` 端口和本机 MySQL 参数也不再是
默认配置。

当前干净基线：

- `compose.yaml` 精确同步 `upstream/main`，使用桥接网络并映射 `8080:8080`；
- `.env.example` 精确同步 `upstream/main`；
- 实际 `.env` 未修改；
- 新的主机性能、Webhook、WebApp 和数据库配置尚未重新确定。

重新部署时请从 `.env.example` 复制出新的 `.env`，并按 README 的通用 Docker
Compose 说明配置。历史部署过程见
`docs/phase-deliveries/2026-07-03-docker-compose-bt-webapp-deployment.md`。
