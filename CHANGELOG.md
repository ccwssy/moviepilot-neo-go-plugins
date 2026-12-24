# Changelog

## v1.0.9 — 2026-12-24

- feat: 新增 AI 翻译（OpenAI 兼容 `/chat/completions`）：配置页「翻译」Tab 自填 API 地址 / Key / 模型名 / 系统提示词 / 额外 JSON 参数；`ai_translate_enabled` 开启后标题与简介翻译走 AI，否则走 MetaTube `/v1/translate`；API Key 掩码回显、留空保持
- feat: 配置页重构为 Tab 标签页：目录与整理 / MetaTube 刮削 / 翻译 / 扫描与历史（每个 Tab 一个表单，保存后合并进现有配置）
- test: UISchema 4 个 Tab 字段与 cfgToMap 对齐、AI 翻译请求体/鉴权/额外参数/500 报错

## v1.0.8 — 2026-12-24

- feat: 简介（NFO `<plot>`/`<outline>`）标题同一开关 `translate_enabled` 下翻译为中文；长文本按 800 字符分段（MetaTube `/v1/translate` 约 3000 字会 500）并按句界切分，单段失败整体回退原文并打 WARN

## v1.0.7 — 2026-12-24

- fix: 标题翻译从未生效——MetaTube `/v1/translate` 返回 `translated_text`（snake_case），插件按 `translatedText`（camelCase）解析得到空串后静默保留日文原文；现以 `translated_text` 为准并兼容 `translatedText`
- change: 翻译失败或返回为空时打 WARN 日志（不再静默）

## v1.0.6 — 2026-12-24

- change: 扫描日志汇总为单条 INFO（`[MetaScraper]定时/手动扫描完成：扫描 N 个文件，命中番号 N，整理 N，跳过 N（缓存命中 N），失败 N（耗时 x.xs）` + 跳过/整理样本）；不再逐文件刷「跳过已存在 / 番号整理完成 / 已刷新 Emby」；Warn/失败仍逐条输出
- feat: `skip_repeat_cache`（默认开启）：按源文件指纹（路径+大小+mtime）记住已跳过项，后续扫描直接跳过（不查 MetaTube、不刷日志）；缓存落 `<data_dir>/skip_cache.json`（上限 2000 条，超限按时间淘汰）
- change: 扫描结果新增 `skipped_cached` / `elapsed_ms` 字段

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
