// moviepilot-neo-go-plugins: MoviePilot-Neo-Go 插件（Plugin API v1，binary + UDS）。
// 功能：扫描源目录中命中「番号」正则的 .strm 文件 → MetaTube 查询/刮削 →
// 移动/复制/软链到指定 Emby 媒体库目录 → 重命名为番号 → 写 NFO/海报 →
// 调用宿主刷新 Emby 指定路径。
package main

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

const (
	pluginID        = "MetaScraper"
	pluginVersion   = "1.3.0"
	kvKeyHistory    = "history"
	historyMaxItems = 200

	// metatubeTokenMask 为密钥字段回显占位符：读取/保存响应只回掩码，提交空串或该掩码视为保持原值。
	metatubeTokenMask = "********"
	// 外部响应读取上限，防止异常响应打爆内存护栏。
	maxJSONResponseBytes = 4 << 20
	maxImageBytes        = 20 << 20

	// skipCacheMaxEntries 跳过缓存容量上限（超出按时间淘汰最旧的一半）。
	skipCacheMaxEntries = 2000
	// scanSampleCap 汇总日志中每类样本展示数量上限。
	scanSampleCap = 5
	// historyTableRows 配置页「扫描与历史」表格展示的最近整理记录条数。
	historyTableRows = 20
	// dashboardRecentLimit 主仪表盘卡片「最近整理」展示条数（与 manifest dashboard_widget table max_items 一致）。
	dashboardRecentLimit = 5
	// 外部 HTTP 单请求超时（ctx 取消仍生效；避免对端无响应时无限阻塞）。
	httpJSONTimeout  = 30 * time.Second
	httpImageTimeout = 60 * time.Second
)

// 默认番号识别规则（配置项空/缺失时的兜底；运行时值仍以 config.json 为准）。
const (
	// legacyKeywordPattern 是 v1.1.1 及之前的默认番号正则：读取到该字面量时自动迁移到 defaultKeywordPattern。
	legacyKeywordPattern = `(?i)^[a-z]{1,6}-?\d{2,5}(-[a-z0-9]+)?$`
	// defaultKeywordPattern 默认番号正则：原规则 + FC2 分支（可带 PPV、可有 -_ 空格分隔、5~8 位数字）。
	defaultKeywordPattern = `(?i)^(?:fc2[-_ ]?(?:ppv[-_ ]?)?\d{5,8}|[a-z]{1,6}-?\d{2,5}(?:-[a-z0-9]+)?)$`
	// defaultTitleExtractPattern 长标题抽取正则：文件名不是纯番号（如 "(片商)(HBAD-394)长标题"）时，
	// 从整串里搜候选番号，再用 keyword_pattern 锚定复验后采用。显式留空 = 关闭抽取。
	defaultTitleExtractPattern = `(?i)(?:fc2[-_ ]?(?:ppv[-_ ]?)?\d{5,8}|[a-z]{2,6}-\d{2,5}(?:-[a-z0-9]+)?)`
)

var (
	_ pluginsdk.Plugin              = (*Plugin)(nil)
	_ pluginsdk.UISchemaPlugin      = (*Plugin)(nil)
	_ pluginsdk.CronPlugin          = (*Plugin)(nil)
	_ pluginsdk.RuntimeStatusPlugin = (*Plugin)(nil)

	// 旧 MetaTubeScraper 插件同款番号正则（可配置覆盖）。
	reCleanNumber = regexp.MustCompile(`[\\/:*?"<>|]`)

	// 带单请求超时的客户端：MetaTube JSON（30s）与图片下载（60s）。
	jsonHTTPClient  = &http.Client{Timeout: httpJSONTimeout}
	imageHTTPClient = &http.Client{Timeout: httpImageTimeout}
)

// Config 全部运行参数来自宿主 PluginConfig:<ns>（不内联配置值）。
type Config struct {
	Enabled        bool   `json:"enabled"`
	DirConfig      string `json:"dir_config"`
	KeywordPattern string `json:"keyword_pattern"`
	// TitleExtractPattern 长标题抽取正则（空 = 关闭从长标题里抽取番号）。
	TitleExtractPattern string `json:"title_extract_pattern"`
	Extensions          string `json:"extensions"`
	OrganizeMode        string `json:"organize_mode"`
	MetatubeURL         string `json:"metatube_url"`
	MetatubeToken       string `json:"metatube_token"`
	DownloadImages      bool   `json:"download_images"`
	CoverType           string `json:"cover_type"`
	SkipExisting        bool   `json:"skip_existing"`
	SkipRepeatCache     bool   `json:"skip_repeat_cache"`
	WriteNFO            bool   `json:"write_nfo"`
	RefreshEmby         bool   `json:"refresh_emby"`
	EmbyPathMap         string `json:"emby_path_map"`
	TranslateEnabled    bool   `json:"translate_enabled"`
	TranslateEngine     string `json:"translate_engine"`
	TranslateParams     string `json:"translate_params"`

	// 翻译简介开关（旧配置无此键时跟随 translate_enabled）。
	TranslateSummaryEnabled bool `json:"translate_summary_enabled"`

	// 翻译方式：metatube（MetaTube /v1/translate）| ai（OpenAI 兼容接口）；旧配置无此键时由 ai_translate_enabled 推断。
	TranslateProvider string `json:"translate_provider"`

	// AI 翻译（OpenAI 兼容 /chat/completions，参数由用户在配置页自填）。
	AITranslateEnabled bool   `json:"ai_translate_enabled"`
	AITranslateURL     string `json:"ai_translate_url"`
	AITranslateKey     string `json:"ai_translate_api_key"`
	AITranslateModel   string `json:"ai_translate_model"`
	AITranslatePrompt  string `json:"ai_translate_prompt"`
	AITranslateParams  string `json:"ai_translate_params"`
}

type DirPair struct {
	Src string
	Dst string
}

type HistoryEntry struct {
	File    string `json:"file"`
	Title   string `json:"title"`
	Success bool   `json:"success"`
	Time    string `json:"time"`
}

type MetaMovie struct {
	ID          string   `json:"id"`
	Number      string   `json:"number"`
	Title       string   `json:"title"`
	Provider    string   `json:"provider"`
	Summary     string   `json:"summary"`
	Director    string   `json:"director"`
	Maker       string   `json:"maker"`
	Label       string   `json:"label"`
	Series      string   `json:"series"`
	Score       float64  `json:"score"`
	Runtime     int      `json:"runtime"`
	ReleaseDate string   `json:"release_date"`
	Homepage    string   `json:"homepage"`
	CoverURL    string   `json:"cover_url"`
	Genres      []string `json:"genres"`
	Actors      []string `json:"actors"`
}

type scanSummary struct {
	Scanned       int   `json:"scanned"`
	Matched       int   `json:"matched"`
	Organized     int   `json:"organized"`
	Skipped       int   `json:"skipped"`
	SkippedCached int   `json:"skipped_cached"`
	Failed        int   `json:"failed"`
	ElapsedMs     int64 `json:"elapsed_ms"`
}

// skipCacheEntry 记录「已跳过」源文件的指纹缓存值（番号 + 最近时间），避免每轮重复查 MetaTube 和刷日志。
type skipCacheEntry struct {
	Number string `json:"number"`
	Time   int64  `json:"time"`
}

// scanTrace 汇总单次扫描内的逐条明细，最终只打一条汇总日志（Warn/失败仍逐条输出）。
type scanTrace struct {
	skipSamples     []string
	organizedSample []string
	refreshed       int
	lastSkipNum     string
	lastOrganized   string
}

func (t *scanTrace) addSample(list *[]string, s string) {
	if t == nil || s == "" || len(*list) >= scanSampleCap {
		return
	}
	for _, x := range *list {
		if x == s {
			return
		}
	}
	*list = append(*list, s)
}

type Plugin struct {
	mu      sync.RWMutex
	scanMu  sync.Mutex // 扫描互斥：cron / 手动 / MCP 并发触发时仅保留一个执行
	host    *pluginsdk.HostClient
	cfg     Config
	dataDir string
}

func (p *Plugin) Manifest() pluginsdk.Manifest {
	if dir := strings.TrimSpace(os.Getenv(pluginsdk.EnvPluginDir)); dir != "" {
		if m, err := pluginsdk.LoadManifestFile(filepath.Join(dir, "manifest.yaml")); err == nil && m != nil {
			return *m
		}
	}
	if m, err := pluginsdk.LoadManifestFile("manifest.yaml"); err == nil && m != nil {
		return *m
	}
	return pluginsdk.Manifest{
		APIVersion:       pluginsdk.CurrentAPIVersion,
		ID:               pluginID,
		Name:             "番号刮削整理",
		Version:          pluginVersion,
		Runtime:          pluginsdk.RuntimeBinary,
		Binary:           "metascraper",
		StorageNamespace: pluginID,
	}
}

func (p *Plugin) Init(ctx context.Context, host *pluginsdk.HostClient, req pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	p.host = host
	p.dataDir = strings.TrimSpace(req.DataDir)
	if p.dataDir == "" {
		p.dataDir = strings.TrimSpace(os.Getenv("MP_PLUGIN_DATA_DIR"))
	}
	// 配置以插件自身数据目录 config.json 为真源（无需宿主授权即可运行）。
	p.applyConfigMap(p.loadLocalConfig())
	m := p.Manifest()
	return &pluginsdk.InitResponse{OK: true, Enabled: p.currentConfig().Enabled, Message: "番号刮削整理插件已就绪", SidebarNav: m.SidebarNav, CronJobs: m.CronJobs}, nil
}

func (p *Plugin) Stop(_ context.Context) error { return nil }

func (p *Plugin) currentConfig() Config {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.cfg
}

func configFromMap(m map[string]any) Config {
	c := Config{SkipRepeatCache: true}
	if m == nil {
		return c
	}
	c.Enabled = asBool(m["enabled"])
	c.DirConfig = asString(m["dir_config"])
	c.KeywordPattern = asString(m["keyword_pattern"])
	if c.KeywordPattern == legacyKeywordPattern {
		c.KeywordPattern = defaultKeywordPattern
	}
	c.TitleExtractPattern = asString(m["title_extract_pattern"])
	if _, ok := m["title_extract_pattern"]; !ok {
		c.TitleExtractPattern = defaultTitleExtractPattern
	}
	c.Extensions = asString(m["extensions"])
	c.OrganizeMode = asString(m["organize_mode"])
	c.MetatubeURL = strings.TrimRight(asString(m["metatube_url"]), "/")
	c.MetatubeToken = asString(m["metatube_token"])
	c.DownloadImages = asBool(m["download_images"])
	c.CoverType = asString(m["cover_type"])
	c.SkipExisting = asBool(m["skip_existing"])
	if _, ok := m["skip_repeat_cache"]; ok {
		c.SkipRepeatCache = asBool(m["skip_repeat_cache"])
	}
	c.WriteNFO = asBool(m["write_nfo"])
	c.RefreshEmby = asBool(m["refresh_emby"])
	c.EmbyPathMap = asString(m["emby_path_map"])
	c.TranslateEnabled = asBool(m["translate_enabled"])
	c.TranslateSummaryEnabled = c.TranslateEnabled
	if _, ok := m["translate_summary_enabled"]; ok {
		c.TranslateSummaryEnabled = asBool(m["translate_summary_enabled"])
	}
	c.TranslateEngine = asString(m["translate_engine"])
	c.TranslateParams = asString(m["translate_params"])
	c.TranslateProvider = strings.ToLower(asString(m["translate_provider"]))
	if c.TranslateProvider == "" {
		if asBool(m["ai_translate_enabled"]) {
			c.TranslateProvider = "ai"
		} else {
			c.TranslateProvider = "metatube"
		}
	}
	c.AITranslateEnabled = c.TranslateProvider == "ai"
	c.AITranslateURL = strings.TrimRight(asString(m["ai_translate_url"]), "/")
	c.AITranslateKey = asString(m["ai_translate_api_key"])
	c.AITranslateModel = asString(m["ai_translate_model"])
	c.AITranslatePrompt = asString(m["ai_translate_prompt"])
	c.AITranslateParams = asString(m["ai_translate_params"])
	return c
}

func (p *Plugin) applyConfigMap(m map[string]any) {
	c := configFromMap(m)
	p.mu.Lock()
	p.cfg = c
	p.mu.Unlock()
}

func asString(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	return strings.TrimSpace(fmt.Sprint(v))
}

func asBool(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case string:
		return strings.EqualFold(strings.TrimSpace(t), "true")
	case float64:
		return t != 0
	}
	return false
}

func (p *Plugin) cfgToMap(c Config) map[string]any {
	return map[string]any{
		"enabled":                   c.Enabled,
		"dir_config":                c.DirConfig,
		"keyword_pattern":           c.KeywordPattern,
		"title_extract_pattern":     c.TitleExtractPattern,
		"extensions":                c.Extensions,
		"organize_mode":             c.OrganizeMode,
		"metatube_url":              c.MetatubeURL,
		"metatube_token":            c.MetatubeToken,
		"download_images":           c.DownloadImages,
		"cover_type":                c.CoverType,
		"skip_existing":             c.SkipExisting,
		"skip_repeat_cache":         c.SkipRepeatCache,
		"write_nfo":                 c.WriteNFO,
		"refresh_emby":              c.RefreshEmby,
		"emby_path_map":             c.EmbyPathMap,
		"translate_enabled":         c.TranslateEnabled,
		"translate_summary_enabled": c.TranslateSummaryEnabled,
		"translate_engine":          c.TranslateEngine,
		"translate_params":          c.TranslateParams,
		"translate_provider":        c.TranslateProvider,
		"ai_translate_enabled":      c.AITranslateEnabled,
		"ai_translate_url":          c.AITranslateURL,
		"ai_translate_api_key":      c.AITranslateKey,
		"ai_translate_model":        c.AITranslateModel,
		"ai_translate_prompt":       c.AITranslatePrompt,
		"ai_translate_params":       c.AITranslateParams,
	}
}

// cfgToMapPublic 返回脱敏后的配置（metatube_token 仅回掩码占位符），用于 WebUI/接口响应。
func (p *Plugin) cfgToMapPublic(c Config) map[string]any {
	m := p.cfgToMap(c)
	if strings.TrimSpace(c.MetatubeToken) != "" {
		m["metatube_token"] = metatubeTokenMask
	}
	if strings.TrimSpace(c.AITranslateKey) != "" {
		m["ai_translate_api_key"] = metatubeTokenMask
	}
	return m
}

func (p *Plugin) UISchema(ctx context.Context) (*pluginsdk.UISchema, error) {
	cfg := p.currentConfig()
	mode := cfg.OrganizeMode
	if mode == "" {
		mode = "move"
	}
	cover := cfg.CoverType
	if cover == "" {
		cover = "primary"
	}
	provider := cfg.TranslateProvider
	if provider == "" {
		if cfg.AITranslateEnabled {
			provider = "ai"
		} else {
			provider = "metatube"
		}
	}
	aiURL := cfg.AITranslateURL
	if aiURL == "" {
		aiURL = "https://api.deepseek.com"
	}
	aiModel := cfg.AITranslateModel
	if aiModel == "" {
		aiModel = "deepseek-flash"
	}
	aiVisible := &pluginsdk.UIVisibleRule{Field: "translate_provider", Equals: "ai"}
	mtVisible := &pluginsdk.UIVisibleRule{Field: "translate_provider", Equals: "metatube"}
	return &pluginsdk.UISchema{
		SchemaVersion: pluginsdk.UISchemaVersion,
		PluginID:      pluginID,
		Title:         "番号刮削整理",
		Subtitle:      "识别番号 STRM → MetaTube 刮削 → 重命名并移动到 Emby 媒体库 → 写 NFO/海报 → 刷新 Emby",
		RenderMode:    "json_schema",
		HeaderActions: []pluginsdk.UIActionButton{
			{ID: "scan", Label: "立即扫描", Variant: "primary", Action: "/scan/run", Method: "POST", RefreshAfter: true},
		},
		Tabs: []pluginsdk.UITab{
			{
				ID:    "basic",
				Label: "目录与整理",
				Sections: []pluginsdk.UISection{
					{
						ID:           "config",
						Title:        "番号识别与整理",
						Description:  "目录映射每行一对 `源目录:目标目录`（插件进程可见的容器内路径）。仅处理命中番号正则且后缀匹配的文件；命中后查 MetaTube 元数据，按番号重命名并执行 移动/复制/软链，写入 NFO。",
						Kind:         pluginsdk.SectionKindForm,
						SubmitAction: "/config/save",
						SubmitMethod: "POST",
						Fields: []pluginsdk.UIFormField{
							// 两列网格：同类型字段成对（开关↔开关、输入↔输入），textarea / ColSpan:2 占满整行，避免左右错位与单项落空。
							{Key: "enabled", Label: "启用插件", Type: "boolean", Default: cfg.Enabled},
							{Key: "write_nfo", Label: "写入 NFO", Type: "boolean", Default: cfg.WriteNFO},
							{Key: "dir_config", Label: "目录映射（源:目标，每行一对）", Type: "textarea", Required: true, Default: cfg.DirConfig, Placeholder: "/data/dl/strm/115/番号:/data/movies/library/电影", Help: "源目录递归扫描；目标目录必须是 Emby 媒体库内的路径"},
							{Key: "keyword_pattern", Label: "番号正则", Type: "regex", Required: true, ColSpan: 2, Default: cfg.KeywordPattern, Placeholder: defaultKeywordPattern, Help: "对文件名去掉后缀后的部分做匹配（会先剥离版本标签/站名前缀再匹配）；内置 FC2 分支（FC2-PPV-1234567 / FC2-1234567）；保留的后缀标签：-C / -U / -UC / -uncensored / -LTX / _Restored / _restored / -4K"},
							{Key: "title_extract_pattern", Label: "长标题抽取正则（可留空关闭）", Type: "regex", ColSpan: 2, Default: cfg.TitleExtractPattern, Placeholder: defaultTitleExtractPattern, Help: "文件名含片商/标题（如 (HIBINO)(HBAD-394)长标题）时，从整串里搜候选番号并用番号正则复验；留空 = 只认纯番号文件名"},
							{Key: "organize_mode", Label: "整理方式", Type: "select", Required: true, Default: mode, Help: "move 搬走源文件 / copy 保留源文件 / softlink 建软链", Options: []pluginsdk.UIOption{{Label: "移动（move）", Value: "move"}, {Label: "复制（copy）", Value: "copy"}, {Label: "软链接（softlink）", Value: "softlink"}}},
							{Key: "extensions", Label: "待处理文件后缀", Type: "text", Required: true, Default: cfg.Extensions, Placeholder: ".strm", Help: "逗号分隔，建议仅 .strm 或 .strm,.mp4"},
							{Key: "skip_existing", Label: "目标库已有番号时跳过", Type: "boolean", Default: cfg.SkipExisting, Help: "同番号不同版本（-C / -U / -UC / _restored 等）互不跳过"},
							{Key: "skip_repeat_cache", Label: "跳过已存在记忆（同文件不重复处理）", Type: "boolean", Default: cfg.SkipRepeatCache, Help: "源文件未变且上次已跳过的不再重复查 MetaTube"},
						},
					},
				},
			},
			{
				ID:    "metatube",
				Label: "MetaTube 刮削",
				Sections: []pluginsdk.UISection{
					{
						ID:           "metatube",
						Title:        "MetaTube 与媒体库写入",
						Description:  "MetaTube 服务地址、海报下载与 Emby 刷新。",
						Kind:         pluginsdk.SectionKindForm,
						SubmitAction: "/config/save",
						SubmitMethod: "POST",
						Fields: []pluginsdk.UIFormField{
							// 与「目录与整理」同规则：同类型成对；textarea / ColSpan:2 通栏。
							{Key: "metatube_url", Label: "MetaTube 服务地址", Type: "text", Required: true, Default: cfg.MetatubeURL, Placeholder: "http://metatube:8080", Help: "示例 http://metatube:8080"},
							{Key: "metatube_token", Label: "MetaTube Token（可选）", Type: "password", Default: "", Placeholder: "留空表示保持不变", Help: "已配置时不回显；留空或保持掩码表示不修改"},
							{Key: "cover_type", Label: "海报类型", Type: "select", ColSpan: 2, Default: cover, Help: "primary → poster.jpg；thumb → 番号-thumb.jpg", Options: []pluginsdk.UIOption{{Label: "主海报 primary", Value: "primary"}, {Label: "缩略图 thumb", Value: "thumb"}}},
							{Key: "download_images", Label: "下载海报/背景图", Type: "boolean", Default: cfg.DownloadImages},
							{Key: "refresh_emby", Label: "整理后刷新 Emby 路径", Type: "boolean", Default: cfg.RefreshEmby},
							{Key: "emby_path_map", Label: "Emby 路径映射（插件路径前缀:Emby路径前缀，每行一对）", Type: "textarea", Default: cfg.EmbyPathMap, Placeholder: "/data/movies/library:/data/library", Help: "宿主按 Emby 侧路径校验媒体库根；每行把插件侧路径前缀替换为 Emby 侧路径前缀"},
						},
					},
				},
			},
			{
				ID:    "translate",
				Label: "翻译",
				Sections: []pluginsdk.UISection{
					{
						ID:           "translate",
						Title:        "标题与简介翻译",
						Description:  "按「翻译方式」选择 MetaTube /v1/translate 或 AI 翻译（OpenAI 兼容接口）；「翻译标题」「翻译简介」两个开关分别控制标题与简介。",
						Kind:         pluginsdk.SectionKindForm,
						SubmitAction: "/config/save",
						SubmitMethod: "POST",
						Fields: []pluginsdk.UIFormField{
							{Key: "translate_enabled", Label: "翻译标题", Type: "boolean", Default: cfg.TranslateEnabled},
							{Key: "translate_summary_enabled", Label: "翻译简介", Type: "boolean", Default: cfg.TranslateSummaryEnabled},
							{Key: "translate_provider", Label: "翻译方式", Type: "select", Default: provider, ColSpan: 2, Options: []pluginsdk.UIOption{{Label: "MetaTube 内置翻译（/v1/translate）", Value: "metatube"}, {Label: "AI 翻译（OpenAI 兼容接口）", Value: "ai"}}},
							{Key: "translate_engine", Label: "MetaTube 翻译引擎", Type: "text", Default: cfg.TranslateEngine, Placeholder: "GoogleFree", VisibleWhen: mtVisible},
							{Key: "translate_params", Label: "MetaTube 翻译额外参数（a=b,c=d）", Type: "text", Default: cfg.TranslateParams, VisibleWhen: mtVisible},
							{Key: "ai_translate_url", Label: "AI API 地址", Type: "text", Default: aiURL, Placeholder: "https://api.deepseek.com", Help: "OpenAI 兼容接口 base 地址，自动补 /chat/completions；DeepSeek 直接填 https://api.deepseek.com（无需 /v1）", VisibleWhen: aiVisible},
							{Key: "ai_translate_api_key", Label: "AI API Key", Type: "password", Default: "", Placeholder: "留空表示保持不变", Help: "已配置时不回显；留空或保持掩码表示不修改", VisibleWhen: aiVisible},
							{Key: "ai_translate_model", Label: "模型名", Type: "text", Default: aiModel, Placeholder: "deepseek-flash", ColSpan: 2, Help: "DeepSeek 当前模型：deepseek-flash（推荐）/ deepseek-v4-pro", VisibleWhen: aiVisible},
							{Key: "ai_translate_prompt", Label: "系统提示词（可选）", Type: "textarea", Default: cfg.AITranslatePrompt, Placeholder: "留空使用默认提示词（把日文翻译成简体中文、只输出译文）", ColSpan: 2, VisibleWhen: aiVisible},
							{Key: "ai_translate_params", Label: "AI 请求额外参数（JSON 对象，可选）", Type: "textarea", Default: cfg.AITranslateParams, Placeholder: `{"thinking":{"type":"disabled"}}`, Help: "合并进 /chat/completions 请求体；DeepSeek 可用 thinking / reasoning_effort，翻译一般关闭思考更省更快", ColSpan: 2, VisibleWhen: aiVisible},
						},
					},
				},
			},
			{
				ID:    "scan",
				Label: "扫描与历史",
				Sections: []pluginsdk.UISection{
					{
						ID:          "scan",
						Title:       "手动扫描",
						Description: "定时任务每 5 分钟自动扫描；也可立即触发一次。",
						Kind:        pluginsdk.SectionKindActionBar,
						Actions: []pluginsdk.UIActionButton{
							{ID: "run", Label: "立即扫描", Variant: "primary", Action: "/scan/run", Method: "POST", RefreshAfter: true},
						},
					},
					{
						ID:          "history",
						Title:       "最近整理记录",
						Description: "来自 history.json 的最近 20 条记录（打开/刷新本页时读取）",
						Kind:        pluginsdk.SectionKindDataTable,
						Columns: []pluginsdk.UITableColumn{
							{Key: "time", Label: "时间", Width: "150px", Mono: true},
							{Key: "file", Label: "文件"},
							{Key: "result", Label: "结果", Type: "badge", Width: "80px"},
							{Key: "title", Label: "标题"},
						},
						Rows:      p.historyRows(ctx, historyTableRows),
						EmptyText: "暂无整理记录",
					},
				},
			},
		},
	}, nil
}

// historyRows 取最近 limit 条整理历史，最新在上（供「扫描与历史」Tab 的表格展示）。
func (p *Plugin) historyRows(ctx context.Context, limit int) []map[string]any {
	hist := p.loadHistory(ctx)
	if limit > 0 && len(hist) > limit {
		hist = hist[len(hist)-limit:]
	}
	rows := make([]map[string]any, 0, len(hist))
	for i := len(hist) - 1; i >= 0; i-- {
		e := hist[i]
		result := "失败"
		if e.Success {
			result = "成功"
		}
		rows = append(rows, map[string]any{"time": e.Time, "file": e.File, "result": result, "title": e.Title})
	}
	return rows
}

func (p *Plugin) RuntimeStatus(_ context.Context) (bool, []pluginsdk.SidebarNavItem, []pluginsdk.CronJobSpec) {
	m := p.Manifest()
	return p.currentConfig().Enabled, m.SidebarNav, m.CronJobs
}

func (p *Plugin) OnCron(ctx context.Context, jobID string) error {
	if jobID != "scan" {
		return nil
	}
	_, err := p.scan(ctx, false)
	return err
}

func (p *Plugin) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	switch req.Action {
	case "/config/save":
		return p.handleConfigSave(ctx, req)
	case "/config/get":
		return pluginsdk.OK(p.cfgToMapPublic(p.currentConfig()), "ok")
	case "/scan/run":
		sum, err := p.scan(ctx, true)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(sum, fmt.Sprintf("扫描完成：命中 %d，整理 %d，跳过 %d，失败 %d", sum.Matched, sum.Organized, sum.Skipped, sum.Failed))
	case "/history/list", "/mcp/history":
		return p.handleMCPHistory(ctx, req)
	case "/scan/mcp", "/mcp/scan":
		sum, err := p.scan(ctx, false)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(sum, fmt.Sprintf("扫描完成：命中 %d，整理 %d，跳过 %d，失败 %d", sum.Matched, sum.Organized, sum.Skipped, sum.Failed))
	case "/mcp/status":
		return p.handleMCPStatus(ctx)
	case "/dashboard/state":
		return p.handleDashboardState(ctx)
	default:
		return pluginsdk.JSON(http.StatusNotFound, pluginsdk.APIResponse{Success: false, Message: "未知插件动作: " + req.Action})
	}
}

func (p *Plugin) handleMCPHistory(_ context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	hist := p.loadHistory(context.Background())
	limit := 0
	var payload struct {
		Limit int `json:"limit"`
	}
	if err := req.DecodeJSON(&payload); err == nil {
		limit = payload.Limit
	}
	if limit > 0 && limit < len(hist) {
		hist = hist[len(hist)-limit:]
	}
	return pluginsdk.OK(map[string]any{"count": len(hist), "items": hist}, "ok")
}

func (p *Plugin) handleMCPStatus(ctx context.Context) *pluginsdk.ActionResponse {
	cfg := p.currentConfig()
	hist := p.loadHistory(ctx)
	var last any
	if len(hist) > 0 {
		last = hist[len(hist)-1]
	}
	sanitized := p.cfgToMap(cfg)
	delete(sanitized, "metatube_token")
	delete(sanitized, "ai_translate_api_key")
	return pluginsdk.OK(map[string]any{
		"enabled":     cfg.Enabled,
		"config":      sanitized,
		"history_n":   len(hist),
		"last_record": last,
	}, "ok")
}

// handleDashboardState 供主仪表盘声明式卡片（manifest ui.dashboard_widget，data_action: /dashboard/state）拉取快照。
// 只回统计计数与脱敏后的最近记录（去 file 源路径），不暴露配置密钥。
func (p *Plugin) handleDashboardState(ctx context.Context) *pluginsdk.ActionResponse {
	hist := p.loadHistory(ctx)
	failed := 0
	for _, e := range hist {
		if !e.Success {
			failed++
		}
	}
	recent := p.historyRows(ctx, dashboardRecentLimit)
	for _, row := range recent {
		delete(row, "file")
	}
	return pluginsdk.OK(map[string]any{
		"enabled": p.currentConfig().Enabled,
		"total":   len(hist),
		"failed":  failed,
		"recent":  recent,
	}, "ok")
}

func (p *Plugin) handleConfigSave(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	var payload map[string]any
	if err := req.DecodeJSON(&payload); err != nil {
		return pluginsdk.Fail("配置解析失败: " + err.Error())
	}
	merged := p.cfgToMap(p.currentConfig())
	for k, v := range payload {
		merged[k] = v
	}
	// 密钥字段：空串或掩码占位符视为保持原值，避免回显掩码/留空覆盖真实 Token。
	if s := strings.TrimSpace(asString(merged["metatube_token"])); s == "" || s == metatubeTokenMask {
		merged["metatube_token"] = p.currentConfig().MetatubeToken
	}
	if s := strings.TrimSpace(asString(merged["ai_translate_api_key"])); s == "" || s == metatubeTokenMask {
		merged["ai_translate_api_key"] = p.currentConfig().AITranslateKey
	}
	// 先对临时副本校验，校验失败绝不污染当前内存配置。
	next := configFromMap(merged)
	if next.Enabled {
		if next.DirConfig == "" || next.KeywordPattern == "" || next.Extensions == "" || next.MetatubeURL == "" || next.OrganizeMode == "" {
			return pluginsdk.Fail("启用状态下必填：目录映射、番号正则、文件后缀、MetaTube 地址、整理方式")
		}
		if _, err := regexp.Compile(next.KeywordPattern); err != nil {
			return pluginsdk.Fail("番号正则无效: " + err.Error())
		}
		if strings.TrimSpace(next.TitleExtractPattern) != "" {
			if _, err := regexp.Compile(next.TitleExtractPattern); err != nil {
				return pluginsdk.Fail("长标题抽取正则无效: " + err.Error())
			}
		}
		if next.OrganizeMode != "move" && next.OrganizeMode != "copy" && next.OrganizeMode != "softlink" {
			return pluginsdk.Fail("整理方式必须为 move/copy/softlink")
		}
		if next.TranslateProvider != "metatube" && next.TranslateProvider != "ai" {
			return pluginsdk.Fail("翻译方式必须为 metatube 或 ai")
		}
		if next.AITranslateEnabled {
			if next.AITranslateURL == "" || next.AITranslateModel == "" {
				return pluginsdk.Fail("启用 AI 翻译时必填：AI API 地址、模型名")
			}
			if !isHTTPURL(next.AITranslateURL) {
				return pluginsdk.Fail("AI API 地址需为 http:// 或 https:// 开头的完整地址")
			}
			if strings.TrimSpace(next.AITranslateParams) != "" {
				var extra map[string]any
				if err := json.Unmarshal([]byte(next.AITranslateParams), &extra); err != nil {
					return pluginsdk.Fail("AI 翻译额外参数需为 JSON 对象: " + err.Error())
				}
			}
		}
	}
	if err := p.saveLocalConfig(merged); err != nil {
		return pluginsdk.Fail("保存配置失败: " + err.Error())
	}
	p.applyConfigMap(merged)
	return pluginsdk.OK(p.cfgToMapPublic(p.currentConfig()), "配置已保存")
}

func parseDirPairs(raw string) []DirPair {
	var pairs []DirPair
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || !strings.Contains(line, ":") {
			continue
		}
		parts := strings.SplitN(line, ":", 2)
		src := strings.TrimSpace(parts[0])
		dst := strings.TrimSpace(parts[1])
		if src == "" || dst == "" {
			continue
		}
		pairs = append(pairs, DirPair{Src: filepath.Clean(src), Dst: filepath.Clean(dst)})
	}
	return pairs
}

func parseExts(raw string) map[string]bool {
	m := map[string]bool{}
	for _, e := range strings.Split(raw, ",") {
		e = strings.ToLower(strings.TrimSpace(e))
		if e == "" {
			continue
		}
		if !strings.HasPrefix(e, ".") {
			e = "." + e
		}
		m[e] = true
	}
	return m
}

func (p *Plugin) logInfo(msg string, fields map[string]any) { pluginsdk.LogInfo(msg, fields) }
func (p *Plugin) logWarn(msg string, fields map[string]any) { pluginsdk.LogWarn(msg, fields) }

func (p *Plugin) scan(ctx context.Context, manual bool) (scanSummary, error) {
	var sum scanSummary
	if !p.scanMu.TryLock() {
		return sum, errors.New("已有扫描任务进行中，本次触发已跳过")
	}
	defer p.scanMu.Unlock()
	cfg := p.currentConfig()
	if !cfg.Enabled && !manual {
		return sum, nil
	}
	if cfg.DirConfig == "" || cfg.KeywordPattern == "" || cfg.Extensions == "" || cfg.MetatubeURL == "" {
		return sum, errors.New("插件配置不完整：请先填写并保存目录映射、番号正则、文件后缀与 MetaTube 地址")
	}
	rx, err := regexp.Compile(cfg.KeywordPattern)
	if err != nil {
		return sum, fmt.Errorf("番号正则无效: %w", err)
	}
	var extractRx *regexp.Regexp
	if strings.TrimSpace(cfg.TitleExtractPattern) != "" {
		if extractRx, err = regexp.Compile(cfg.TitleExtractPattern); err != nil {
			return sum, fmt.Errorf("长标题抽取正则无效: %w", err)
		}
	}
	pairs := parseDirPairs(cfg.DirConfig)
	if len(pairs) == 0 {
		return sum, errors.New("目录映射为空或格式错误（每行应为 源目录:目标目录）")
	}
	exts := parseExts(cfg.Extensions)
	history := p.loadHistory(ctx)
	changed := false
	startedAt := time.Now()
	tr := &scanTrace{}
	skipCache := p.loadSkipCache()
	skipCacheChanged := false
	for _, pair := range pairs {
		if _, err := os.Stat(pair.Src); err != nil {
			p.logWarn("源目录不可访问", map[string]any{"src": pair.Src, "error": err.Error()})
			continue
		}
		_ = filepath.WalkDir(pair.Src, func(fp string, d os.DirEntry, werr error) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if werr != nil {
				sum.Failed++
				return nil
			}
			if d.IsDir() {
				return nil
			}
			sum.Scanned++
			ext := strings.ToLower(filepath.Ext(fp))
			if !exts[ext] {
				return nil
			}
			stem := strings.TrimSuffix(filepath.Base(fp), filepath.Ext(fp))
			stemNumber, suffixTag := resolveStemNumber(stem, rx, extractRx)
			if stemNumber == "" {
				return nil
			}
			sum.Matched++
			// 跳过缓存：源文件指纹（路径+大小+mtime）未变的已知跳过项，直接计数不再查 MetaTube、不再打明细。
			cacheKey := ""
			if cfg.SkipRepeatCache {
				if info, ierr := d.Info(); ierr == nil {
					cacheKey = skipCacheKey(fp, info)
					if ent, ok := skipCache[cacheKey]; ok {
						sum.Skipped++
						sum.SkippedCached++
						tr.addSample(&tr.skipSamples, ent.Number)
						return nil
					}
				}
			}
			res := p.processFile(ctx, cfg, pair, fp, stem, ext, stemNumber, suffixTag, &history, tr)
			switch res {
			case resultOrganized:
				sum.Organized++
				changed = true
			case resultSkipped:
				sum.Skipped++
				if cfg.SkipRepeatCache && cacheKey != "" && tr.lastSkipNum != "" {
					skipCache[cacheKey] = skipCacheEntry{Number: tr.lastSkipNum, Time: time.Now().Unix()}
					skipCacheChanged = true
				}
			default:
				sum.Failed++
			}
			return nil
		})
	}
	if sum.Matched > 0 {
		p.saveHistory(ctx, history)
	}
	if skipCacheChanged {
		p.saveSkipCache(skipCache)
	}
	_ = changed
	sum.ElapsedMs = time.Since(startedAt).Milliseconds()
	// 汇总为单条 INFO（与「定时巡检」完成日志同风格），逐条明细只在 Warn/失败时输出。
	p.logInfo(buildScanSummary(sum, manual, tr), map[string]any{
		"scanned": sum.Scanned, "matched": sum.Matched, "organized": sum.Organized,
		"skipped": sum.Skipped, "skipped_cached": sum.SkippedCached, "failed": sum.Failed,
		"elapsed_ms": sum.ElapsedMs, "manual": manual,
	})
	return sum, nil
}

func buildScanSummary(sum scanSummary, manual bool, tr *scanTrace) string {
	trigger := "定时"
	if manual {
		trigger = "手动"
	}
	msg := fmt.Sprintf("[MetaScraper]%s扫描完成：扫描 %d 个文件，命中番号 %d部，整理 %d部，跳过 %d部（缓存命中 %d），失败 %d（耗时 %.1fs）",
		trigger, sum.Scanned, sum.Matched, sum.Organized, sum.Skipped, sum.SkippedCached, sum.Failed, float64(sum.ElapsedMs)/1000)
	if tr != nil {
		if len(tr.organizedSample) > 0 {
			msg += "；整理：" + strings.Join(tr.organizedSample, "、")
			if tr.refreshed > 0 {
				msg += fmt.Sprintf("（刷新 Emby %d 次）", tr.refreshed)
			}
		}
		if len(tr.skipSamples) > 0 {
			msg += "；跳过样本：" + strings.Join(tr.skipSamples, "、")
		}
	}
	return msg
}

func skipCacheKey(fp string, info os.FileInfo) string {
	return fmt.Sprintf("%s|%d|%d", filepath.Clean(fp), info.Size(), info.ModTime().UnixNano())
}

func (p *Plugin) skipCacheFilePath() string {
	return filepath.Join(p.dataDir, "skip_cache.json")
}

func (p *Plugin) loadSkipCache() map[string]skipCacheEntry {
	m := map[string]skipCacheEntry{}
	if p.dataDir == "" {
		return m
	}
	raw, err := os.ReadFile(p.skipCacheFilePath())
	if err != nil {
		return m
	}
	var parsed map[string]skipCacheEntry
	if json.Unmarshal(raw, &parsed) != nil || parsed == nil {
		return m
	}
	return parsed
}

func (p *Plugin) saveSkipCache(m map[string]skipCacheEntry) {
	if p.dataDir == "" {
		return
	}
	if len(m) > skipCacheMaxEntries {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool { return m[keys[i]].Time < m[keys[j]].Time })
		cut := len(m) - skipCacheMaxEntries/2
		for i := 0; i < cut; i++ {
			delete(m, keys[i])
		}
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return
	}
	tmp := p.skipCacheFilePath() + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, p.skipCacheFilePath())
}

type processResult int

const (
	resultFailed processResult = iota
	resultSkipped
	resultOrganized
)

// variantTagCanon 版本标签词 → 规范写法（大小写统一，文件名/判重用）。
var variantTagCanon = map[string]string{
	"c": "C", "u": "U", "uc": "UC", "uncensored": "UNCENSORED",
	"restored": "RESTORED", "ltx": "LTX", "4k": "4K",
}

// stripSitePrefix 剥离名称开头的站名/来源前缀（如 "avfan06.com@"），返回番号本体。
func stripSitePrefix(s string) string {
	if i := strings.LastIndex(s, "@"); i >= 0 && i+1 < len(s) {
		return s[i+1:]
	}
	return s
}

// splitStemTag 从文件名 stem 尾部拆出版本标签（-C / -U / -UC / -uncensored / _Restored / -LTX / -4K 等，可叠加）。
// 返回番号核心 core 与规范化标签 tag（如 "-C"、"-U-LTX-4K"；无标签为 ""）。
func splitStemTag(stem string) (core, tag string) {
	core = stem
	var tags []string
	for {
		low := strings.ToLower(core)
		matched := false
		for _, sep := range []string{"-", "_", ".", " "} {
			for tok, canon := range variantTagCanon {
				if len(core) > len(sep)+len(tok) && strings.HasSuffix(low, sep+tok) {
					core = core[:len(core)-len(sep)-len(tok)]
					tags = append([]string{canon}, tags...)
					matched = true
					break
				}
			}
			if matched {
				break
			}
		}
		if !matched {
			break
		}
	}
	if len(tags) > 0 {
		tag = "-" + strings.Join(tags, "-")
	}
	return core, tag
}

// mediaExts 目标库里可能出现的常见文件扩展名（用于从条目名还原核心+标签时剥离）。
var mediaExts = map[string]bool{
	".mp4": true, ".mkv": true, ".avi": true, ".wmv": true, ".mov": true, ".flv": true, ".ts": true, ".m2ts": true,
	".strm": true, ".nfo": true, ".jpg": true, ".jpeg": true, ".png": true, ".webp": true, ".srt": true, ".ass": true,
}

// nameVariantKey 把目标库条目（文件/目录）名解析为「番号核心 + 版本标签」。
func nameVariantKey(name string) (core, tag string) {
	base := name
	if e := filepath.Ext(base); e != "" && mediaExts[strings.ToLower(e)] {
		base = strings.TrimSuffix(base, e)
	}
	core, tag = splitStemTag(base)
	return stripSitePrefix(core), tag
}

func normalizeNumber(s string) string {
	s = strings.ToUpper(strings.TrimSpace(s))
	s = strings.NewReplacer("-", "", "_", "", " ", "").Replace(s)
	// FC2 PPV 前缀与 MetaTube 候选的 FC2-<id> 对齐（FC2-PPV-4819155 / FC2PPV4819155 / FC2-4819155 视为等价）。
	if strings.HasPrefix(s, "FC2") {
		s = strings.ReplaceAll(s, "PPV", "")
	}
	return s
}

// resolveStemNumber 解析文件名 stem 的番号核心与版本标签：
//  1. 先按原逻辑剥离版本标签与站名前缀，再用 keyword_pattern 锚定匹配文件名或核心；
//  2. 都未命中且有长标题抽取正则时，从整串里搜候选，并用 keyword_pattern 锚定复验后采用。
//
// 返回空串表示该文件不是番号（跳过）。
func resolveStemNumber(stem string, rx, extractRx *regexp.Regexp) (number, tag string) {
	core, tag := splitStemTag(stem)
	core = stripSitePrefix(core)
	if rx.MatchString(stem) || rx.MatchString(core) {
		return core, tag
	}
	if extractRx == nil {
		return "", tag
	}
	for _, loc := range extractRx.FindAllStringIndex(stem, -1) {
		candCore, candTag := splitStemTag(stem[loc[0]:loc[1]])
		candCore = stripSitePrefix(candCore)
		if candCore == "" || !rx.MatchString(candCore) {
			continue
		}
		// 候选两侧紧邻番号字符（字母/数字/-）说明只是长串里被截断的一段
		// （如 FC2-PPV-4819155 里的 "PPV-48191"），跳过。下划线/空格/括号视为分隔符。
		if loc[0] > 0 && isNumWordByte(stem[loc[0]-1]) {
			continue
		}
		if loc[1] < len(stem) && isNumWordByte(stem[loc[1]]) {
			continue
		}
		if candTag != "" && tag == "" {
			tag = candTag
		}
		return candCore, tag
	}
	return "", tag
}

// isNumWordByte 判断字节是否为番号字符（字母/数字/连字符），用于长标题候选的边界校验。
func isNumWordByte(b byte) bool {
	return b == '-' || (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// metatubeSearchQuery 把番号转成适合 MetaTube 搜索的查询串：FC2 各种写法统一成 "FC2-<id>"。
func metatubeSearchQuery(number string) string {
	compact := normalizeNumber(number)
	if rest, ok := strings.CutPrefix(compact, "FC2"); ok && rest != "" {
		if strings.IndexFunc(rest, func(r rune) bool { return r < '0' || r > '9' }) < 0 {
			return "FC2-" + rest
		}
	}
	return number
}

func (p *Plugin) processFile(ctx context.Context, cfg Config, pair DirPair, srcPath, stem, ext, stemNumber, suffixTag string, history *[]HistoryEntry, tr *scanTrace) processResult {
	if tr != nil {
		tr.lastSkipNum = ""
		tr.lastOrganized = ""
	}
	baseName := filepath.Base(srcPath)
	coreNumber := stemNumber
	results, err := p.metatubeSearch(ctx, cfg, metatubeSearchQuery(coreNumber))
	if err != nil {
		p.logWarn("MetaTube 查询失败", map[string]any{"file": baseName, "error": err.Error()})
		p.appendHistory(history, HistoryEntry{File: baseName, Title: "查询失败: " + err.Error(), Success: false, Time: time.Now().Format("2006-01-02 15:04:05")})
		return resultFailed
	}
	if len(results) == 0 {
		p.appendHistory(history, HistoryEntry{File: baseName, Title: "未识别", Success: false, Time: time.Now().Format("2006-01-02 15:04:05")})
		return resultFailed
	}
	var movie MetaMovie
	matched := false
	want := normalizeNumber(coreNumber)
	for _, cand := range results {
		if normalizeNumber(cand.Number) == want {
			movie = cand
			matched = true
			break
		}
	}
	if !matched {
		candidates := make([]string, 0, 3)
		for i, cand := range results {
			if i >= 3 {
				break
			}
			candidates = append(candidates, cand.Number)
		}
		p.appendHistory(history, HistoryEntry{File: baseName, Title: "番号不匹配(候选: " + strings.Join(candidates, ",") + ")", Success: false, Time: time.Now().Format("2006-01-02 15:04:05")})
		return resultFailed
	}
	if movie.Provider == "" || movie.ID == "" {
		p.appendHistory(history, HistoryEntry{File: baseName, Title: "数据不完整", Success: false, Time: time.Now().Format("2006-01-02 15:04:05")})
		return resultFailed
	}
	if full, err := p.metatubeGetMovie(ctx, cfg, movie.Provider, movie.ID); err == nil && full != nil {
		if full.ID == "" {
			full.ID = movie.ID
		}
		if full.Provider == "" {
			full.Provider = movie.Provider
		}
		if full.Number == "" {
			full.Number = movie.Number
		}
		if full.Title == "" {
			full.Title = movie.Title
		}
		movie = *full
	}
	title := movie.Title
	if title == "" {
		title = stem
	}
	if cfg.TranslateEnabled && title != "" {
		tr, err := p.translateText(ctx, cfg, title)
		switch {
		case err != nil:
			p.logWarn(fmt.Sprintf("[MetaScraper]标题翻译失败（保持原文）: %s: %v", baseName, err), nil)
		case tr == "":
			p.logWarn(fmt.Sprintf("[MetaScraper]标题翻译返回为空（保持原文）: %s", baseName), nil)
		case tr != title:
			title = tr
		}
	}
	if cfg.TranslateSummaryEnabled && movie.Summary != "" {
		ts, err := p.translateLong(ctx, cfg, movie.Summary)
		switch {
		case err != nil:
			p.logWarn(fmt.Sprintf("[MetaScraper]简介翻译失败（保持原文）: %s: %v", baseName, err), nil)
		case ts == "":
			p.logWarn(fmt.Sprintf("[MetaScraper]简介翻译返回为空（保持原文）: %s", baseName), nil)
		case ts != movie.Summary:
			movie.Summary = ts
		}
	}
	number := movie.Number
	if number == "" {
		number = stem
	}
	numClean := reCleanNumber.ReplaceAllString(number, "_")
	displayTitle := numClean
	if title != "" && title != numClean {
		displayTitle = numClean + " " + title
	}
	movie.Title = displayTitle
	taggedNumber := numClean + suffixTag

	if cfg.SkipExisting && existingVariantExists(pair.Dst, numClean, suffixTag) {
		if tr != nil {
			tr.lastSkipNum = taggedNumber
			tr.addSample(&tr.skipSamples, taggedNumber)
		} else {
			p.logInfo(fmt.Sprintf("跳过已存在: %s (番号+版本 %s 已在目标库)", baseName, taggedNumber), nil)
		}
		return resultSkipped
	}

	relDir, err := filepath.Rel(pair.Src, filepath.Dir(srcPath))
	if err != nil || strings.HasPrefix(relDir, "..") {
		relDir = "."
	}
	destDir := filepath.Join(pair.Dst, relDir)
	parentName := filepath.Base(filepath.Dir(srcPath))
	if !strings.Contains(strings.ToLower(parentName), strings.ToLower(numClean)) {
		destDir = filepath.Join(destDir, taggedNumber)
	}
	newName := taggedNumber + ext
	destPath := filepath.Join(destDir, newName)
	if _, err := os.Stat(destPath); err == nil {
		if tr != nil {
			tr.lastSkipNum = numClean
			tr.addSample(&tr.skipSamples, numClean)
		} else {
			p.logInfo(fmt.Sprintf("跳过已存在文件: %s", destPath), nil)
		}
		return resultSkipped
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		p.logWarn("创建目标目录失败", map[string]any{"dir": destDir, "error": err.Error()})
		p.appendHistory(history, HistoryEntry{File: baseName, Title: "目标目录创建失败: " + err.Error(), Success: false, Time: time.Now().Format("2006-01-02 15:04:05")})
		return resultFailed
	}
	if err := placeFile(srcPath, destPath, cfg.OrganizeMode); err != nil {
		p.logWarn("整理文件失败", map[string]any{"src": srcPath, "dest": destPath, "mode": cfg.OrganizeMode, "error": err.Error()})
		p.appendHistory(history, HistoryEntry{File: baseName, Title: "整理失败: " + err.Error(), Success: false, Time: time.Now().Format("2006-01-02 15:04:05")})
		return resultFailed
	}
	if cfg.WriteNFO {
		if err := os.WriteFile(filepath.Join(destDir, numClean+".nfo"), []byte(buildNFO(movie, numClean)), 0o644); err != nil {
			p.logWarn("写 NFO 失败", map[string]any{"dir": destDir, "error": err.Error()})
		}
	}
	if cfg.DownloadImages {
		p.downloadImages(ctx, cfg, movie.Provider, movie.ID, destDir, numClean)
	}
	if cfg.RefreshEmby && p.host != nil {
		refreshPath := translateEmbyPath(cfg.EmbyPathMap, destDir)
		if _, err := p.host.RefreshMediaServer(ctx, pluginsdk.MediaServerRefreshRequest{
			Mode: pluginsdk.RefreshModeByPath,
			Path: refreshPath,
		}); err != nil {
			p.logWarn("刷新 Emby 路径失败: "+refreshPath+" -> "+err.Error(), map[string]any{"path": refreshPath, "local_path": destDir})
		} else if tr != nil {
			tr.refreshed++
		} else {
			p.logInfo("已刷新 Emby 路径: "+refreshPath, nil)
		}
	}
	if tr != nil {
		tr.lastOrganized = numClean
		tr.addSample(&tr.organizedSample, numClean)
	} else {
		p.logInfo(fmt.Sprintf("番号整理完成: %s -> %s (%s)", srcPath, destPath, displayTitle), nil)
	}
	p.appendHistory(history, HistoryEntry{File: baseName + " -> " + newName, Title: displayTitle, Success: true, Time: time.Now().Format("2006-01-02 15:04:05")})
	return resultOrganized
}

// translateEmbyPath 将插件侧路径前缀替换为 Emby 侧路径前缀（配置 emby_path_map，每行 源前缀:Emby前缀）。
func translateEmbyPath(rawMap, p string) string {
	bestSrc, bestDst := "", ""
	for _, line := range strings.Split(rawMap, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || !strings.Contains(line, ":") {
			continue
		}
		parts := strings.SplitN(line, ":", 2)
		src := strings.TrimRight(strings.TrimSpace(parts[0]), "/")
		dst := strings.TrimRight(strings.TrimSpace(parts[1]), "/")
		if src == "" || dst == "" {
			continue
		}
		if p == src || strings.HasPrefix(p, src+"/") {
			if len(src) > len(bestSrc) {
				bestSrc, bestDst = src, dst
			}
		}
	}
	if bestSrc == "" {
		return p
	}
	return bestDst + strings.TrimPrefix(p, bestSrc)
}

// existingVariantExists 目标库中是否已存在「同番号 + 同版本标签」的条目（按文件名/目录名判重）。
// 同番号不同版本（如 OHO-071 与 OHO-071-C / OHO-071-U / OHO-071-RESTORED）互不影响，均可保留。
func existingVariantExists(root, number, suffixTag string) bool {
	wantCore := normalizeNumber(number)
	wantTag := strings.ToUpper(suffixTag)
	found := false
	_ = filepath.WalkDir(root, func(fp string, d os.DirEntry, err error) error {
		if err != nil || found {
			if err != nil {
				return nil
			}
			return filepath.SkipDir
		}
		if fp == root {
			return nil
		}
		core, tag := nameVariantKey(d.Name())
		if normalizeNumber(core) == wantCore && strings.ToUpper(tag) == wantTag {
			found = true
			return filepath.SkipAll
		}
		return nil
	})
	return found
}

func placeFile(src, dest, mode string) error {
	switch mode {
	case "move":
		if err := os.Rename(src, dest); err == nil {
			return nil
		} else if !errors.Is(err, syscall.EXDEV) {
			return err
		}
		if err := copyFile(src, dest); err != nil {
			return err
		}
		return os.Remove(src)
	case "copy":
		return copyFile(src, dest)
	case "softlink":
		return os.Symlink(src, dest)
	default:
		return fmt.Errorf("未知整理方式: %s", mode)
	}
}

func copyFile(src, dest string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, st.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func (p *Plugin) metatubeHeaders(cfg Config) map[string]string {
	if cfg.MetatubeToken == "" {
		return nil
	}
	return map[string]string{"Authorization": "Bearer " + cfg.MetatubeToken}
}

func (p *Plugin) metatubeSearch(ctx context.Context, cfg Config, query string) ([]MetaMovie, error) {
	u := cfg.MetatubeURL + "/v1/movies/search?q=" + url.QueryEscape(query) + "&fallback=true"
	var out struct {
		Data []MetaMovie `json:"data"`
	}
	if err := p.getJSON(ctx, u, p.metatubeHeaders(cfg), &out); err != nil {
		return nil, err
	}
	return out.Data, nil
}

func (p *Plugin) metatubeGetMovie(ctx context.Context, cfg Config, provider, movieID string) (*MetaMovie, error) {
	u := cfg.MetatubeURL + "/v1/movies/" + url.PathEscape(provider) + "/" + url.PathEscape(movieID)
	var out struct {
		Data MetaMovie `json:"data"`
	}
	if err := p.getJSON(ctx, u, p.metatubeHeaders(cfg), &out); err != nil {
		return nil, err
	}
	return &out.Data, nil
}

func (p *Plugin) metatubeTranslate(ctx context.Context, cfg Config, text string) (string, error) {
	engine := cfg.TranslateEngine
	if engine == "" {
		engine = "GoogleFree"
	}
	vals := url.Values{"q": {text}, "from": {"auto"}, "to": {"zh"}, "engine": {engine}}
	if cfg.TranslateParams != "" {
		for _, pair := range strings.Split(cfg.TranslateParams, ",") {
			pair = strings.TrimSpace(pair)
			if i := strings.Index(pair, "="); i > 0 {
				vals.Set(strings.TrimSpace(pair[:i]), strings.TrimSpace(pair[i+1:]))
			}
		}
	}
	u := cfg.MetatubeURL + "/v1/translate?" + vals.Encode()
	var out struct {
		Data struct {
			TranslatedText      string `json:"translated_text"`
			TranslatedTextCamel string `json:"translatedText"`
		} `json:"data"`
		TranslatedText      string `json:"translated_text"`
		TranslatedTextCamel string `json:"translatedText"`
	}
	if err := p.getJSON(ctx, u, p.metatubeHeaders(cfg), &out); err != nil {
		return "", err
	}
	// MetaTube 返回 translated_text（snake_case），同时兼容 translatedText（camelCase）
	for _, v := range []string{out.Data.TranslatedText, out.Data.TranslatedTextCamel, out.TranslatedText, out.TranslatedTextCamel} {
		if v != "" {
			return v, nil
		}
	}
	return "", nil
}

// translateChunkRunes 单次请求 MetaTube /v1/translate 的字符上限：实测 ~3000 字会 500，1200 字以内正常。
const translateChunkRunes = 800

// aiTranslateChunkRunes AI 翻译（简介）单请求字符上限：AI 上下文大，按大块分段防超长文本整段送。
const aiTranslateChunkRunes = 4000

// metatubeTranslateLong 分段翻译长文本（简介），避免单次请求超长失败；按句界切分，整段失败即整体回退。
// aiTranslationEnabled 以 translate_provider 为准；旧配置只有 ai_translate_enabled 布尔值时按它回退。
func aiTranslationEnabled(cfg Config) bool {
	if cfg.TranslateProvider != "" {
		return strings.EqualFold(cfg.TranslateProvider, "ai")
	}
	return cfg.AITranslateEnabled
}

// translateText 按配置选择翻译后端：translate_provider=ai 时走 AI（OpenAI 兼容），否则走 MetaTube /v1/translate。
func (p *Plugin) translateText(ctx context.Context, cfg Config, text string) (string, error) {
	if aiTranslationEnabled(cfg) {
		return p.aiTranslate(ctx, cfg, text)
	}
	return p.metatubeTranslate(ctx, cfg, text)
}

// translateLong 简介等长文本翻译：AI 后端按 4000 字符分段（大块、句界切分）；MetaTube 后端按 800 字符分段。
func (p *Plugin) translateLong(ctx context.Context, cfg Config, text string) (string, error) {
	if aiTranslationEnabled(cfg) {
		chunks := splitTranslateChunks(text, aiTranslateChunkRunes)
		if len(chunks) <= 1 {
			return p.aiTranslate(ctx, cfg, text)
		}
		var out strings.Builder
		for i, chunk := range chunks {
			tr, err := p.aiTranslate(ctx, cfg, chunk)
			if err != nil {
				return "", fmt.Errorf("第 %d/%d 段: %w", i+1, len(chunks), err)
			}
			out.WriteString(tr)
		}
		return out.String(), nil
	}
	chunks := splitTranslateChunks(text, translateChunkRunes)
	if len(chunks) <= 1 {
		return p.metatubeTranslate(ctx, cfg, text)
	}
	var out strings.Builder
	for i, chunk := range chunks {
		tr, err := p.metatubeTranslate(ctx, cfg, chunk)
		if err != nil {
			return "", fmt.Errorf("第 %d/%d 段: %w", i+1, len(chunks), err)
		}
		out.WriteString(tr)
	}
	return out.String(), nil
}

const defaultAITranslatePrompt = "你是专业的日中翻译。把用户提供的日文内容翻译成简体中文，人名与番号保持原样，只输出译文本身，不要解释、不要加引号。"

// isHTTPURL 校验地址为 http/https 且带主机名（AI 翻译地址等外部接口用）。
func isHTTPURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// aiTranslate 调用 OpenAI 兼容 /chat/completions 接口翻译文本（参数由插件配置页 AI 翻译区自填）。
func (p *Plugin) aiTranslate(ctx context.Context, cfg Config, text string) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg.AITranslateURL), "/")
	if base == "" {
		return "", errors.New("未配置 AI 翻译 API 地址")
	}
	if !isHTTPURL(base) {
		return "", errors.New("AI 翻译 API 地址无效（需 http:// 或 https:// 开头）")
	}
	model := strings.TrimSpace(cfg.AITranslateModel)
	if model == "" {
		return "", errors.New("未配置 AI 翻译模型名")
	}
	u := base
	if !strings.HasSuffix(u, "/chat/completions") {
		u += "/chat/completions"
	}
	prompt := strings.TrimSpace(cfg.AITranslatePrompt)
	if prompt == "" {
		prompt = defaultAITranslatePrompt
	}
	body := map[string]any{
		"model": model,
		"messages": []map[string]string{
			{"role": "system", "content": prompt},
			{"role": "user", "content": text},
		},
		"temperature": 0.2,
		"stream":      false,
	}
	if strings.TrimSpace(cfg.AITranslateParams) != "" {
		if err := json.Unmarshal([]byte(cfg.AITranslateParams), &body); err != nil {
			return "", fmt.Errorf("AI 翻译额外参数不是合法 JSON 对象: %w", err)
		}
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, strings.NewReader(string(raw)))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if k := strings.TrimSpace(cfg.AITranslateKey); k != "" {
		req.Header.Set("Authorization", "Bearer "+k)
	}
	client := &http.Client{Timeout: 90 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxJSONResponseBytes))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(respBody[:min(len(respBody), 200)]))
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(respBody, &out); err != nil {
		return "", err
	}
	if len(out.Choices) == 0 {
		return "", errors.New("AI 翻译响应无 choices")
	}
	return strings.TrimSpace(out.Choices[0].Message.Content), nil
}

// splitTranslateChunks 按 rune 切分，尽量在句界（。！？!?\n.）断开。
func splitTranslateChunks(text string, maxRunes int) []string {
	runes := []rune(text)
	var chunks []string
	for len(runes) > 0 {
		if len(runes) <= maxRunes {
			chunks = append(chunks, string(runes))
			break
		}
		cut := maxRunes
		for k := maxRunes - 1; k >= maxRunes/2; k-- {
			switch runes[k] {
			case '。', '！', '？', '!', '?', '\n', '.':
				cut = k + 1
				goto done
			}
		}
	done:
		chunks = append(chunks, string(runes[:cut]))
		runes = runes[cut:]
	}
	return chunks
}

func (p *Plugin) getJSON(ctx context.Context, u string, headers map[string]string, dst any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := jsonHTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, maxJSONResponseBytes)).Decode(dst)
}

func (p *Plugin) downloadImages(ctx context.Context, cfg Config, provider, movieID, destDir, stem string) {
	type imageJob struct {
		key  string
		name string
	}
	primaryName := "poster.jpg"
	if cfg.CoverType == "thumb" {
		primaryName = stem + "-thumb.jpg"
	}
	coverKey := cfg.CoverType
	if coverKey == "" {
		coverKey = "primary"
	}
	jobs := []imageJob{{key: coverKey, name: primaryName}, {key: "backdrop", name: "backdrop.jpg"}}
	for _, job := range jobs {
		u := cfg.MetatubeURL + "/v1/images/" + url.PathEscape(job.key) + "/" + url.PathEscape(provider) + "/" + url.PathEscape(movieID)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			continue
		}
		for k, v := range p.metatubeHeaders(cfg) {
			req.Header.Set(k, v)
		}
		resp, err := imageHTTPClient.Do(req)
		if err != nil {
			p.logWarn("下载图片失败", map[string]any{"image": job.key, "error": err.Error()})
			continue
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			continue
		}
		data, rerr := io.ReadAll(io.LimitReader(resp.Body, maxImageBytes+1))
		resp.Body.Close()
		if rerr != nil {
			continue
		}
		if len(data) > maxImageBytes {
			p.logWarn("图片超过大小上限，已跳过", map[string]any{"image": job.key})
			continue
		}
		if werr := os.WriteFile(filepath.Join(destDir, job.name), data, 0o644); werr != nil {
			p.logWarn("保存图片失败", map[string]any{"file": job.name, "error": werr.Error()})
		}
	}
}

func xmlEscape(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func buildNFO(info MetaMovie, defaultNumber string) string {
	title := xmlEscape(info.Title)
	if title == "" {
		title = xmlEscape(defaultNumber)
	}
	number := info.Number
	if number == "" {
		number = defaultNumber
	}
	number = xmlEscape(number)
	summary := xmlEscape(info.Summary)
	var b strings.Builder
	b.WriteString("<?xml version=\"1.0\" encoding=\"utf-8\" standalone=\"yes\"?>\n<movie>\n")
	b.WriteString("  <title>" + title + "</title>\n")
	b.WriteString("  <originaltitle>" + title + " (" + number + ")</originaltitle>\n")
	b.WriteString("  <sorttitle>" + number + "</sorttitle>\n")
	b.WriteString("  <plot>" + summary + "</plot>\n  <outline>" + summary + "</outline>\n")
	b.WriteString("  <mpaa>R18+</mpaa>\n  <country>Japan</country>\n")
	for _, g := range info.Genres {
		b.WriteString("  <genre>" + xmlEscape(g) + "</genre>\n")
	}
	if d := xmlEscape(info.Director); d != "" {
		b.WriteString("  <director>" + d + "</director>\n")
	}
	if m := xmlEscape(info.Maker); m != "" {
		b.WriteString("  <studio>" + m + "</studio>\n")
	}
	if s := xmlEscape(info.Series); s != "" {
		b.WriteString("  <tag>" + s + "</tag>\n")
	}
	if l := xmlEscape(info.Label); l != "" {
		b.WriteString("  <label>" + l + "</label>\n")
	}
	for _, a := range info.Actors {
		b.WriteString("  <actor>\n    <name>" + xmlEscape(a) + "</name>\n  </actor>\n")
	}
	if info.Score > 0 {
		rating := fmt.Sprintf("%.1f", info.Score)
		b.WriteString("  <rating>" + rating + "</rating>\n  <userrating>" + rating + "</userrating>\n")
	}
	if info.Runtime > 0 {
		b.WriteString(fmt.Sprintf("  <runtime>%d</runtime>\n", info.Runtime))
	}
	if len(info.ReleaseDate) >= 4 {
		b.WriteString("  <year>" + xmlEscape(info.ReleaseDate[:4]) + "</year>\n")
	}
	if info.ReleaseDate != "" {
		b.WriteString("  <premiered>" + xmlEscape(info.ReleaseDate) + "</premiered>\n")
	}
	b.WriteString("  <id>" + number + "</id>\n  <num>" + number + "</num>\n")
	b.WriteString("  <uniqueid type=\"metatube\" default=\"true\">" + number + "</uniqueid>\n")
	if h := xmlEscape(info.Homepage); h != "" {
		b.WriteString("  <homepage>" + h + "</homepage>\n")
	}
	if c := xmlEscape(info.CoverURL); c != "" {
		b.WriteString("  <art>\n    <poster>" + c + "</poster>\n  </art>\n")
	}
	b.WriteString("</movie>\n")
	return b.String()
}

func (p *Plugin) configFilePath() string  { return filepath.Join(p.dataDir, "config.json") }
func (p *Plugin) historyFilePath() string { return filepath.Join(p.dataDir, "history.json") }

func (p *Plugin) loadLocalConfig() map[string]any {
	if p.dataDir == "" {
		return nil
	}
	raw, err := os.ReadFile(p.configFilePath())
	if err != nil {
		return nil
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return nil
	}
	return m
}

func (p *Plugin) saveLocalConfig(m map[string]any) error {
	if p.dataDir == "" {
		return errors.New("插件数据目录不可用")
	}
	if err := os.MkdirAll(p.dataDir, 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	// 原子写 + 收紧权限：tmp 新建 0600 后 rename，覆盖旧文件时同时修正历史遗留的宽松权限。
	tmp := p.configFilePath() + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p.configFilePath())
}

func (p *Plugin) loadHistory(ctx context.Context) []HistoryEntry {
	if p.dataDir == "" {
		return nil
	}
	historyMu.Lock()
	defer historyMu.Unlock()
	raw, err := os.ReadFile(p.historyFilePath())
	if err != nil {
		return nil
	}
	var hist []HistoryEntry
	if json.Unmarshal(raw, &hist) != nil {
		return nil
	}
	return hist
}

func (p *Plugin) appendHistory(hist *[]HistoryEntry, e HistoryEntry) {
	*hist = append(*hist, e)
	if len(*hist) > historyMaxItems {
		*hist = (*hist)[len(*hist)-historyMaxItems:]
	}
}

var historyMu sync.Mutex

func (p *Plugin) saveHistory(ctx context.Context, hist []HistoryEntry) {
	if p.dataDir == "" {
		return
	}
	raw, err := json.MarshalIndent(hist, "", "  ")
	if err != nil {
		return
	}
	historyMu.Lock()
	defer historyMu.Unlock()
	// 原子写：先写临时文件再重命名，避免并发读取看到半截 JSON。
	tmp := p.historyFilePath() + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, p.historyFilePath())
}

func main() {
	if err := pluginsdk.Serve(&Plugin{}); err != nil {
		fmt.Fprintf(os.Stderr, "metascraper: 插件服务异常退出: %v\n", err)
		os.Exit(1)
	}
}
