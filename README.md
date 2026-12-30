# moviepilot-neo-go-plugins · 番号刮削整理（MoviePilot-Neo-Go 插件）

MoviePilot-Neo-Go Plugin API v1 插件（Go 单二进制 + UDS）：扫描番号 `.strm`/视频文件 → MetaTube 识别与元数据 → 按番号重命名并归入 Emby 媒体库目录 → 写 NFO/海报 → 可选刷新 Emby。

| 项 | 值 |
|---|---|
| 插件 ID | `MetaScraper` |
| 名称 | 番号刮削整理 |
| 运行形态 | `runtime: binary`（独立子进程 + Unix Domain Socket，Plugin API v1） |
| 配置界面 | `ui.mode: json_schema`（宿主声明式渲染，侧栏入口「番号刮削整理」） |
| 权限 | `mediaserver:write`（可选，仅用于 Emby 局部刷新） |
| 最低核心版本 | `1.0.2` |
| 当前版本 | `1.3.0` |

## 依赖（需 MetaTube 配合）

本插件**不自带刮削数据源**，只做识别、重命名、整理与写 NFO/海报，刮削元数据依赖外部 **MetaTube** 服务：

- 需先部署并运行 MetaTube，把地址填进 `metatube_url`（示例 `http://metatube:8080`）；接口有鉴权时填 `metatube_token`。
- 用到的 MetaTube 接口：`/v1/movies/search`、`/v1/movies/{provider}/{id}`、`/v1/images/{primary|thumb|backdrop}/{provider}/{id}`，可选 `/v1/translate`。
- MetaTube 不可达或查不到番号时，源文件不移动（仅记录 history，下次扫描重试）。
- 可选 Emby 局部刷新需宿主授权 `mediaserver:write`；未授权时扫描/改名/整理/NFO/海报照常工作。

## 功能

- 主仪表盘卡片：manifest `ui.dashboard_widget` 声明式卡片（`data_action: /dashboard/state`，json_schema 模式，无需 `ui:esm`）——展示整理记录总数、失败数、启用状态与最近 5 条整理记录；快照动作脱敏（不回传源文件路径与密钥）。需宿主 v1.0.16+，旧宿主忽略未知清单字段
- 动作路由超时：manifest `action_routes` 显式声明 `/scan` 前缀 `timeout_seconds: 600`、`min_role: admin`（宿主 v1.0.17+），不依赖宿主内置兜底白名单

- 定时（默认每 5 分钟，Cron id `scan`）或手动触发（WebUI「立即扫描」/ MCP `scan`）
- 读取 `dir_config` 每行 `源目录:目标目录`；只处理后缀在 `extensions` 内且文件名（去后缀）命中 `keyword_pattern` 的文件（默认 `.strm`）；匹配前会剥离版本标签（`-C` / `-U` / `-UC` / `-uncensored` / `-LTX` / `_Restored` / `_restored` / `-4K` 等，可叠加，统一规范为大写如 `-RESTORED`）与站名前缀（`xx.com@`）
- 番号识别：默认 `keyword_pattern` 在原规则上带 FC2 分支（`FC2-PPV-4819155` / `FC2-4819155` / `FC2PPV4819155` 等写法，查询点位统一成 `FC2-<id>`，比对照 `FC2PPV` 前缀）；旧版默认正则值在读取配置时自动迁移到新默认
- 长标题抽取：文件名不是纯番号（如 `(片商)(HBAD-394)日文长标题`）时，用 `title_extract_pattern` 从整串里搜候选番号，再用 `keyword_pattern` 锚定复验后采用（候选两侧紧邻字母/数字/`-`/`_` 的截断片段会被拒）；留空即关闭
- 调 MetaTube `/v1/movies/search` → `/v1/movies/{provider}/{id}` 获取番号与元数据（版本标签规范化为 `-C` / `-U` / `-UC` / `-UNCENSORED` / `-RESTORED` / `-LTX` / `-4K` 等并保留）
- `organize_mode`：`move`（默认）/ `copy` / `softlink`；目标路径 `目标目录/相对源目录/番号[-TAG]/番号[-TAG]<ext>`（父目录名已含番号时不建子目录）
- 写 `番号.nfo`（title/sorttitle/plot/actors/genres/rating/year/premiered/uniqueid/art…），下载 `poster.jpg`（或 `番号-thumb.jpg`）与 `backdrop.jpg`
- 可选标题与简介翻译：按 `translate_provider` 选择 `metatube`（默认，MetaTube `/v1/translate`，简介长文本按 800 字分段）或 `ai`（自填的 OpenAI 兼容 `/chat/completions`）
- 可选整理后调宿主 `/host/v1/mediaserver/refresh` 局部刷新 Emby（需授权 `mediaserver:write`）
- 整理历史落插件数据目录 `history.json`（保留最近 200 条）；配置页「扫描与历史」Tab 展示最近 20 条（最新在上）
- MCP 工具：`plugin_MetaScraper_scan` / `plugin_MetaScraper_status` / `plugin_MetaScraper_history`

## 配置

配置文件：`$CONFIG_DIR/plugin_data/MetaScraper/config.json`，亦可在 WebUI 表单保存（`POST /api/v1/plugin/MetaScraper/action/config/save`）。WebUI 配置页按 Tab 分「目录与整理 / MetaTube 刮削 / 翻译 / 扫描与历史」。

| 字段 | 说明 |
|---|---|
| `enabled` | 启用（控制定时 Cron；手动扫描不受限） |
| `dir_config` | 每行一对 `源目录:目标目录`（填插件进程可见路径，例如宿主容器内的挂载路径） |
| `keyword_pattern` | 番号正则（对去后缀文件名 MatchString；匹配前先剥离版本标签/站名前缀；默认值内置 FC2 分支，v1.1.1 旧默认值自动迁移） |
| `title_extract_pattern` | 长标题抽取正则（默认开）：文件名不是纯番号时从整串里搜候选并用 `keyword_pattern` 复验；留空 = 只认纯番号文件名 |
| `extensions` | 逗号分隔的待处理后缀，默认 `.strm` |
| `organize_mode` | `move` / `copy` / `softlink` |
| `metatube_url` | MetaTube 服务地址（示例 `http://metatube:8080`） |
| `metatube_token` | 可选 Bearer Token |
| `download_images` / `cover_type` | 是否下载海报；`primary` → `poster.jpg`、`thumb` → `番号-thumb.jpg` |
| `write_nfo` | 是否写 `番号.nfo` |
| `skip_existing` | 目标库已存在「同番号 + 同版本标签」时跳过（同番号不同版本 `-C`/`-U`/`_restored` 等互不跳过，各自保留） |
| `skip_repeat_cache` | 跳过记忆（默认开）：源文件指纹未变且上次已跳过的，后续扫描直接跳过（不查 MetaTube、不打明细日志）；源文件改动/新增会重新处理。缓存文件 `skip_cache.json`；删了目标库条目想重扫时，关掉本开关或删除 `<数据目录>/skip_cache.json` |
| `refresh_emby` | 整理后刷新 Emby 路径（需先授权 `mediaserver:write`，未授权仅告警不阻塞） |
| `emby_path_map` | 每行 `插件路径前缀:Emby路径前缀`，把插件侧目标路径换成 Emby 媒体库侧路径（示例 `/clouddata/movies/<库名>:/clouddata/<库名>`） |
| `translate_enabled` | 翻译标题开关（旧配置无 `translate_summary_enabled` 时简介也跟随它） |
| `translate_summary_enabled` | 翻译简介开关（旧配置无此键时跟随 `translate_enabled`） |
| `translate_engine` / `translate_params` | MetaTube `/v1/translate` 引擎与额外参数（默认 `GoogleFree`） |
| `translate_provider` | 翻译方式：`metatube`（默认，MetaTube `/v1/translate`）/ `ai`（OpenAI 兼容接口）；旧配置无此键时由 `ai_translate_enabled` 推断 |
| `ai_translate_url` / `ai_translate_api_key` / `ai_translate_model` | AI API base 地址（自动补 `/chat/completions`；DeepSeek 直接填 `https://api.deepseek.com`）/ API Key（掩码回显，留空保持）/ 模型名（DeepSeek 填 `deepseek-flash`，可选 `deepseek-v4-pro`） |
| `ai_translate_prompt` / `ai_translate_params` | 系统提示词（留空用默认日中翻译提示）与额外请求体 JSON 对象（如 `{"thinking":{"type":"disabled"}}`） |

## 插件源（自定义加载 URL）

在 neogo WebUI → 插件 → 添加自定义插件源，填下面的地址即可看到并安装/升级本插件（community 源，无签名）：

```text
https://raw.githubusercontent.com/ccwssy/moviepilot-neo-go-plugins/main/registry.json
```

> 对照：MoviePilot-Neo-Go 官方插件源内置为 `https://raw.githubusercontent.com/4Nest/moviepilot-neo-go-plugins/main/registry.json`（两者 registry.json 结构相同，区别仅在本源未签名、属 community 级）。

## 安装

**Release 包**：在 Releases 下载对应架构的 `MetaScraper-<版本>-<平台>.tar.gz`，再在 neogo WebUI → 插件 → 本地上传安装。启用 `refresh_emby` 前在插件卡片授权 `mediaserver:write`。

**手动部署**：

```bash
CGO_ENABLED=0 go build -trimpath -ldflags '-s -w' -o metascraper ./plugins/metascraper
mkdir -p "$CONFIG_DIR/plugins/MetaScraper"
install -m 755 metascraper "$CONFIG_DIR/plugins/MetaScraper/metascraper"
install -m 644 plugins/metascraper/manifest.yaml "$CONFIG_DIR/plugins/MetaScraper/manifest.yaml"
# 之后在 WebUI 重载插件或重启宿主
```

## 兼容性

- Plugin API v1（`runtime: binary`），`min_core_version: 1.0.2`。
- 依赖 `github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk`：`go.mod` 暂固定为跟踪上游 `main` 的伪版本；上游发布 `pkg/pluginsdk/v*` tag 后可改为正式版本。
- 插件进程不读写宿主数据库、`app.env` 与站点凭据；所有宿主能力经 `/host/v1/*` 与 `manifest.yaml` 声明权限。
- 插件以宿主容器内文件系统身份直接操作源目录与 Emby 媒体库目录（移动/复制/软链、写 NFO/海报），运行需容器内对应目录可写。
- `metatube_token` 不回显：配置接口与页面只返回掩码占位符，提交留空/掩码表示保持原值。

## 仓库结构

```text
.
├── go.mod / go.sum                        # 模块根（module github.com/ccwssy/moviepilot-neo-go-plugins）
├── plugins/
│   └── metascraper/
│       ├── main.go                        # 插件实现（Plugin API v1，binary + UDS）
│       └── manifest.yaml                  # 插件清单（id: MetaScraper，version: 1.3.0）
├── registry.json                          # 插件源索引（由发布流水线自动更新）
├── CHANGELOG.md / LICENSE / README.md
└── .github/workflows/release.yml          # 推 v* tag：validate → 4 架构打包 → Release + 回写 registry.json
```

## 构建与测试

```bash
CGO_ENABLED=0 go vet ./...
CGO_ENABLED=0 go test ./plugins/metascraper/...
CGO_ENABLED=0 go test ./...
```

## 许可证

AGPL-3.0（见 [LICENSE](LICENSE)）。
