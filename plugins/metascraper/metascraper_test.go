package main

import (
	"regexp"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestResolveStemNumber(t *testing.T) {
	defRx := regexp.MustCompile(defaultKeywordPattern)
	cases := []struct {
		name, rx, ex, wantNum, wantTag string
	}{
		{"(HIBINO)(HBAD-394)同じマンションに住むDQN達に夫の前で犯された爆乳妻 優月まりな", defaultKeywordPattern, defaultTitleExtractPattern, "HBAD-394", ""},
		{"FC2-PPV-4819155", defaultKeywordPattern, defaultTitleExtractPattern, "FC2-PPV-4819155", ""},
		{"fc2-ppv-4819155", defaultKeywordPattern, defaultTitleExtractPattern, "fc2-ppv-4819155", ""},
		{"FC2-4819155", defaultKeywordPattern, defaultTitleExtractPattern, "FC2-4819155", ""},
		{"FC2PPV4819155", defaultKeywordPattern, defaultTitleExtractPattern, "FC2PPV4819155", ""},
		{"FC2_4819155", defaultKeywordPattern, defaultTitleExtractPattern, "FC2_4819155", ""},
		{"HBAD-394-C", defaultKeywordPattern, defaultTitleExtractPattern, "HBAD-394", "-C"},
		{"avfan06.com@HBAD-394", defaultKeywordPattern, defaultTitleExtractPattern, "HBAD-394", ""},
		{"HBAD-394 长标题", defaultKeywordPattern, defaultTitleExtractPattern, "HBAD-394", ""},
		{"普通电影 2024 1080p", defaultKeywordPattern, defaultTitleExtractPattern, "", ""},
		{"", defaultKeywordPattern, defaultTitleExtractPattern, "", ""},
		{"FC2-PPV-4819155", legacyKeywordPattern, `(?i)[a-z]{2,6}-\d{2,5}(?:-[a-z0-9]+)?`, "", ""},
		// 真实种子/文件名样式（B 站常见命名）
		{"489155.com@[LTX模型破解]IPX-588-UC", defaultKeywordPattern, defaultTitleExtractPattern, "IPX-588", "-UC"},
		{"[7sht.me]SSNI-290-C", defaultKeywordPattern, defaultTitleExtractPattern, "SSNI-290", "-C"},
		{"021_3xplanet_OHO-062", defaultKeywordPattern, defaultTitleExtractPattern, "OHO-062", ""},
		{"第一會所新片@SIS001@(HIBINO)(HBAD-394)同じマンションに住むDQN達に夫の前で犯された爆乳妻_優月まりな", defaultKeywordPattern, defaultTitleExtractPattern, "HBAD-394", ""},
	}
	for _, c := range cases {
		rx := regexp.MustCompile(c.rx)
		ex := regexp.MustCompile(c.ex)
		num, tag := resolveStemNumber(c.name, rx, ex)
		if num != c.wantNum || tag != c.wantTag {
			t.Errorf("%q: got (%q,%q) want (%q,%q)", c.name, num, tag, c.wantNum, c.wantTag)
		}
	}
	// extractRx 为 nil（长标题抽取关闭）
	if num, _ := resolveStemNumber("(HIBINO)(HBAD-394)标题", defRx, nil); num != "" {
		t.Errorf("nil extract should skip, got %q", num)
	}
}

func TestFCC2Compare(t *testing.T) {
	pairs := [][2]string{
		{"FC2-PPV-4819155", "FC2-4819155"},
		{"FC2PPV4819155", "FC2-4819155"},
		{"FC2_4819155", "FC2-4819155"},
		{"HBAD-394", "HBAD394"},
	}
	for _, p := range pairs {
		if normalizeNumber(p[0]) != normalizeNumber(p[1]) {
			t.Errorf("normalize %q=%q != %q=%q", p[0], normalizeNumber(p[0]), p[1], normalizeNumber(p[1]))
		}
	}
	if got := metatubeSearchQuery("FC2-PPV-4819155"); got != "FC2-4819155" {
		t.Errorf("query FC2 got %q", got)
	}
	if got := metatubeSearchQuery("FC2PPV4819155"); got != "FC2-4819155" {
		t.Errorf("query FC2 nodelim got %q", got)
	}
	if got := metatubeSearchQuery("HBAD-394-C"); got != "HBAD-394-C" {
		t.Errorf("query non-FC2 changed: %q", got)
	}
}

func TestConfigMigration(t *testing.T) {
	c := configFromMap(map[string]any{"keyword_pattern": legacyKeywordPattern})
	if c.KeywordPattern != defaultKeywordPattern {
		t.Errorf("legacy keyword not migrated: %q", c.KeywordPattern)
	}
	if c.TitleExtractPattern != defaultTitleExtractPattern {
		t.Errorf("missing title_extract_pattern not defaulted: %q", c.TitleExtractPattern)
	}
	c2 := configFromMap(map[string]any{"keyword_pattern": defaultKeywordPattern, "title_extract_pattern": ""})
	if c2.TitleExtractPattern != "" {
		t.Errorf("explicit empty should stay empty: %q", c2.TitleExtractPattern)
	}
	c3 := configFromMap(map[string]any{"keyword_pattern": `^CUSTOM\d+$`})
	if c3.KeywordPattern != `^CUSTOM\d+$` || c3.TitleExtractPattern != defaultTitleExtractPattern {
		t.Errorf("custom kept: %q %q", c3.KeywordPattern, c3.TitleExtractPattern)
	}
}

func TestUISchemaPairs(t *testing.T) {
	p := &Plugin{}
	p.cfg = configFromMap(map[string]any{})
	sc, err := p.UISchema(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tab := range sc.Tabs {
		for _, sec := range tab.Sections {
			if sec.Kind != pluginsdk.SectionKindForm {
				continue
			}
			for _, mode := range []string{"", "metatube", "ai"} {
				n := 0
				for _, f := range sec.Fields {
					if f.VisibleWhen != nil && f.VisibleWhen.Field == "translate_provider" && f.VisibleWhen.Equals != mode {
						continue
					}
					if f.ColSpan == 2 || f.Type == "textarea" || f.Type == "multiselect" {
						if n%2 != 0 {
							t.Errorf("%s/%s mode=%s: 通栏字段 %s 前有落单字段", tab.ID, sec.ID, mode, f.Key)
						}
						n = 0
						continue
					}
					n++
				}
				if n%2 != 0 {
					t.Errorf("%s/%s mode=%s: 非通栏字段数奇数(%d)", tab.ID, sec.ID, mode, n)
				}
			}
			// 类型配对检查（无 visible_when 的字段）
			if tab.ID == "basic" {
				var seq []pluginsdk.UIFormField
				for _, f := range sec.Fields {
					if f.VisibleWhen == nil && f.ColSpan != 2 && f.Type != "textarea" && f.Type != "multiselect" {
						seq = append(seq, f)
					}
				}
				for i := 0; i+1 < len(seq); i += 2 {
					b1 := seq[i].Type == "boolean"
					b2 := seq[i+1].Type == "boolean"
					if b1 != b2 {
						t.Errorf("basic 类型混排: %s(%s) 与 %s(%s)", seq[i].Key, seq[i].Type, seq[i+1].Key, seq[i+1].Type)
					}
				}
			}
			for _, f := range sec.Fields {
				if f.Key == "title_extract_pattern" && f.Default != defaultTitleExtractPattern {
					t.Errorf("title_extract_pattern default mismatch: %v", f.Default)
				}
				if f.Key == "metatube_token" || f.Key == "ai_translate_api_key" {
					if f.Type != "password" {
						t.Errorf("secret field %s type %s", f.Key, f.Type)
					}
				}
			}
		}
	}
}
