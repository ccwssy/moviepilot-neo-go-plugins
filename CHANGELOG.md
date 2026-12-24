# Changelog

## v1.0.5 — 2026-12-24

- fix: 配置保存校验失败不再污染内存配置（先校验副本，通过后才落盘并生效）
- fix: `metatube_token` 不再明文回显（UI schema / `/config/get` / 保存响应只返回掩码；留空或掩码表示保持原值）
- fix: MCP `scan` 动作改为 `/scan/mcp`（命中宿主 10 分钟长超时；兼容保留旧 `/mcp/scan` 路由）
- fix: README 手动部署清单路径（`plugins/metascraper/manifest.yaml`）
- harden: 扫描互斥（cron/手动/MCP 并发仅一个执行）、history 加锁并原子写、外部 JSON/图片读取加 LimitReader 上限、目标目录 0755、`Serve` 错误记录并退出非 0
- ci: 打包复用工作流固定到 4Nest/moviepilot-neo-go 提交 `59244522`，不再跟随 `@main`

## v1.0.4 — 2026-12-24

- 首个公开发布（Plugin API v1，`runtime: binary`）
- 仓库目录结构与官方插件仓一致：`plugins/metascraper/`（`main.go` + `manifest.yaml`）
- 扫描番号 STRM/视频 → MetaTube 识别与元数据 → 按番号重命名并整理（move/copy/softlink）→ 写 NFO/海报
- 可选整理后 Emby 局部刷新（`mediaserver:write`）、可选标题翻译
- MCP 工具：`plugin_MetaScraper_scan` / `plugin_MetaScraper_status` / `plugin_MetaScraper_history`
- 定时扫描 Cron（`scan`，默认每 5 分钟）与 `json_schema` 配置表单
