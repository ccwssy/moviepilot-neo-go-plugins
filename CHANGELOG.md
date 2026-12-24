# Changelog

## v1.0.4 — 2026-12-24

- 首个公开发布（Plugin API v1，`runtime: binary`）
- 仓库目录结构与官方插件仓一致：`plugins/metascraper/`（`main.go` + `manifest.yaml`）
- 扫描番号 STRM/视频 → MetaTube 识别与元数据 → 按番号重命名并整理（move/copy/softlink）→ 写 NFO/海报
- 可选整理后 Emby 局部刷新（`mediaserver:write`）、可选标题翻译
- MCP 工具：`plugin_MetaScraper_scan` / `plugin_MetaScraper_status` / `plugin_MetaScraper_history`
- 定时扫描 Cron（`scan`，默认每 5 分钟）与 `json_schema` 配置表单
