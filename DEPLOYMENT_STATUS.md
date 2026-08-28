# 部署状态（已重置）

旧的宝塔 host-network 部署状态已废止，不能据此启动当前服务。旧状态中
引用的 `docker-compose.yml` 已删除，`18080` 端口和本机 MySQL 参数也不再是
默认配置。

当前部署基线：

- `compose.yaml` 使用固定 `172.30.0.0/24` 桥接网络并将宿主机 `18080` 映射到容器 `8080`，同时将 `host.docker.internal` 映射到 Docker 主机网关；
- `.env.example` 精确同步 `upstream/main`；
- `.env copy.example` 已填写本机性能和 BT MySQL 参数，实际 `.env` 未修改；
- 数据库账号需在宝塔面板点击“确定”创建，并允许 `172.30.0.%` 来自 Docker 网段的连接后再验证 Bot。

重新部署时请从 `.env.example` 复制出新的 `.env`，并按 README 的通用 Docker
Compose 说明配置。历史部署过程见
`docs/phase-deliveries/2026-07-03-docker-compose-bt-webapp-deployment.md`。
