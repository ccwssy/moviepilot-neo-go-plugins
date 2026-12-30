# Changelog

## v1.3.0 — 2026-12-30

- feat: 主仪表盘声明式卡片——manifest `ui.dashboard_widget`（`data_action: /dashboard/state`，json_schema 模式）；新增动作 `/dashboard/state` 返回脱敏快照：整理记录总数、失败数、启用状态、最近 5 条整理记录（时间/番号标题/结果，不含 `file` 源路径与密钥）。需宿主 v1.0.16+
- feat: manifest `action_routes` 显式声明 `/scan` 前缀超时 600s、`min_role: admin`（宿主 v1.0.17+，不依赖宿主内置兜底白名单）
- chore: SDK 升至 v1.0.17（`pluginsdk v0.0.0-20261229153208-704b28db4feb`）；`Manifest()` 兜底版本号改引用常量 `pluginVersion`
- test: `TestManifestDashboardWidgetAndActionRoutes`（清单可解析、data_path 与快照字段对齐、action_routes 声明）、`TestDashboardStatePayload`（计数、时间倒序、不回传 file）

## v1.2.0 — 2026-12-24

- feat: FC2 番号支持——`keyword_pattern` 默认值增加 FC2 分支（`FC2-PPV-4819155` / `FC2-4819155` / `FC2PPV4819155`，`-`/`_`/空格分隔均可，5~8 位数字）；MetaTube 查询串统一成 `FC2-<id>`；番号比对照忽略 `FC2` 后的 `PPV` 前缀（`FC2-PPV-4819155` 与 MetaTube 候选 `FC2-4819155` 判等）
- feat: 长标题抽取——新增 `title_extract_pattern` 配置（默认开），文件名不是纯番号时（如 `(HIBINO)(HBAD-394)日文长标题`）从整串搜候选番号，再用 `keyword_pattern` 锚定复验后采用；候选两侧紧邻字母/数字/`-` 的截断片段（如 `FC2-PPV-4819155` 里的 `PPV-48191`）会被拒绝，`_`/空格/括号视为分隔符；候选再经 `splitStemTag`/`stripSitePrefix` 处理（`489155.com@[LTX模型破解]IPX-588-UC` → `IPX-588` + 标签 `-UC`）；显式留空 = 关闭
- change: 配置页「目录与整理」Tab 新增「长标题抽取正则（可留空关闭）」通栏字段；番号正则 Help 说明 FC2 分支
- change: 旧默认番号正则（v1.1.1 及之前的默认值）读取配置时自动迁移为新默认；旧配置无 `title_extract_pattern` 键时填默认值
- test: `resolveStemNumber` / `normalizeNumber` / `metatubeSearchQuery` / 配置迁移 / UISchema 字段成对与类型检查（`plugins/metascraper/metascraper_test.go`）

## v1.1.1 — 2026-12-24

- fix: MCP 工具 `plugin_MetaScraper_status` 返回的配置未脱敏 `ai_translate_api_key`（仅删了 `metatube_token`），AI 翻译 API Key 会明文回传给 MCP 调用方；现两把密钥都不回传
- harden: AI API 地址校验须 `http(s)://` + 主机名（保存校验 + 运行期兜底）；AI 翻译简介按 4000 字符句界分段（此前整段送无上限）
- harden: MetaTube JSON 请求 30s / 图片下载 60s 单请求超时（此前用 `http.DefaultClient` 无超时，仅靠 ctx）
- harden: `saveLocalConfig` 改 tmp 0600 + rename 原子写并收紧已有 config.json 权限（此前 `os.WriteFile` 不收紧旧文件权限）
- docs: README 当前版本与 manifest 版本号对齐到 1.1.1（此前停留在 1.0.6）；`Manifest()` 兜底版本号同步（此前写死 1.0.6）
- docs: README 补充删目标库后清 `skip_cache.json`（或关 `skip_repeat_cache`）说明；`.gitignore` 忽略 `plugins/*/AGENTS.md`

## v1.1.0 — 2026-12-24

- feat: `skip_existing` 变体感知——按「番号 + 版本标签」判重，同番号不同版本（`-C` / `-U` / `-UC` / `_restored` / `-LTX` / `-4K` 等）互不跳过，各自保留
- feat: 文件名解析支持版本标签（`-` `_` `.` 分隔、可叠加）与站名前缀（`xx.com@`）：匹配前先剥离标签/前缀再匹配 `keyword_pattern`，标签规范化写入目标命名（如 `OHO-071-C`、`HAWA-049-RESTORED`）
- change: 翻译 Tab 重构——「翻译方式」下拉（MetaTube 内置 / AI 翻译）取代 `ai_translate_enabled` 开关；MetaTube 组与 AI 组按选择显隐联动；「翻译标题与简介」与开关同行并受列宽限制
- fix: DeepSeek 预填默认值按官方文档纠正——API 地址 `https://api.deepseek.com`（不带 `/v1`）、模型 `deepseek-flash`（可选 `deepseek-v4-pro`）
- feat: 「扫描与历史」Tab 增加「最近整理记录」表格（读取 `history.json` 最近 20 条，最新在上）
- change: 「目录与整理」「MetaTube 刮削」两 Tab 字段重排消除左右错位：同类型字段成对（开关↔开关、输入↔输入）、通栏项（textarea / col_span=2）占满整行、无单项落空；「写入 NFO」从 MetaTube 刮削 Tab 移到目录与整理 Tab
- change: 翻译 Tab 去混排：拆成「翻译标题」「翻译简介」两个同型开关并排（新增 `translate_summary_enabled`，旧配置无此键时跟随 `translate_enabled`）；「翻译方式」与「模型名」改通栏（col_span=2），消除开关+下拉混排的高度差
- change: 扫描汇总日志文案：计数带「部」（命中番号 N部 / 整理 N部 / 跳过 N部），「整理」段移到「跳过样本」之前
- test: `splitStemTag` 用例、变体判重目录树、`translate_provider` 兼容推断与 UISchema 新版联动/默认值/历史行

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
