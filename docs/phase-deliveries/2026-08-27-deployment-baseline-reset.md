# 阶段性交付包：重置部署模板至上游基线

## 1. 原始需求

用户希望清理之前叠加的主机专用部署配置：

- `.env.example` 恢复为 `upstream/main`；
- `compose.yaml` 恢复为 `upstream/main`；
- 删除旧的 `docker-compose.yml`；
- 实际含 secrets 的 `.env` 不修改；
- 保留代码层已有的 LINE/Kakao 导入、WebApp、TGS 透明 GIF 和简体中文改动。

## 2. 验收结论

已完成。`.env.example` 与 `compose.yaml` 均通过字节级比较确认与
`upstream/main` 完全一致；`docker-compose.yml` 已从工作树删除。为保证
上游 Compose 的 `8080:8080` 映射实际可用，容器 nginx 配置也从本地专用的
`18080` 恢复为 `8080`。

## 3. 最终方案与当前状态

- 当前通用部署入口是 `compose.yaml`，使用桥接网络和 `8080:8080`；
- `.env.example` 只保留上游要求和默认资源参数，不再预填本机性能、BT、Mongo
  或 TGS 专用变量；
- 实际 `.env` 保持原样，未纳入本次变更；
- `DEPLOY_DOCKER_COMPOSE.md` 与 `DEPLOYMENT_STATUS.md` 已改为废止说明，旧方案
  仍可从历史阶段交付包追溯；
- README 与接棒文档已移除对旧 `docker-compose.yml` 的当前部署指向；
- 代码和 vendored `lottie-converter` 未回滚，TGS 透明 GIF 修复仍保留。

## 4. 验证方式

智能体已执行：

```text
git diff --check
docker-compose -f compose.yaml config --quiet
go test ./...
```

以上命令均通过；并通过 `cmp` 确认两个模板与 `upstream/main` 一致，确认
`docker-compose.yml` 不存在。

需要人工在实际主机执行：

1. 由 `.env.example` 复制新的 `.env` 并填写 Telegram token、Webhook/WebApp
   URL 及数据库（如需）参数；
2. `docker compose up -d --build` 后检查 `http://主机:8080/health`；
3. 在 Telegram 中验证导入、WebApp 和 TGS 转 GIF；
4. 按主机资源重新决定并写入 `.env` 的并发与内存参数。

## 5. 后续建议

下一阶段重新配置时，建议先确定网络模式和反向代理端口，再单独加入性能
变量；不要把主机专用值写回 `.env.example`。MongoDB 仍不能替代代码要求的
MySQL/MariaDB 数据库；LINE/Kakao 下载导入和转换本身可以在不启用数据库时运行。
