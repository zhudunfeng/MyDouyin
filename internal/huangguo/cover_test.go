package huangguo

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"douyin/internal/hg"
)

// TestListingCoverSelectsSeriesImage 验证默认图、徽标和无效地址不遮盖当前剧集的真实封面。
func TestListingCoverSelectsSeriesImage(t *testing.T) {
	for _, tc := range []struct {
		name       string // 封面选择场景。
		attributes string // 卡片明确提供的封面属性。
		before     string // 封面链接前的其他卡片内容。
		image      string // 封面区域公开的图片节点。
	}{
		{name: "惰性原图", image: `<img src="/default.jpg" data-src="/images/42.webp">`},
		{name: "原始图片", image: `<img src="/default.jpg" data-original="/images/42.webp">`},
		{name: "惰性响应式图片", image: `<img src="/default.jpg" data-srcset="/images/42.webp 1x, /images/42-large.webp 2x">`},
		{name: "响应式图片", image: `<img src="/default.jpg" srcset="/images/42.webp 1x, /images/42-large.webp 2x">`},
		{name: "无效惰性候选", image: `<img data-src="data:image/png;base64,AAAA" data-original="/images/42.webp">`},
		{name: "无效响应式候选", image: `<img src="/default.jpg" data-srcset="https://127.0.0.1/cover.jpg 1x, /images/42.webp 2x">`},
		{name: "内嵌占位响应式候选", image: `<img src="/default.jpg" data-srcset="data:image/png;base64,AAAA 1x, /images/42.webp 2x">`},
		{name: "封面区域优先", before: `<img src="/site-logo.png">`, image: `<img src="/images/42.webp">`},
		{name: "背景图片", image: `<span style="background-image: url('/images/42.webp'); background-size: cover"></span>`},
		{name: "卡片背景图片", attributes: `style="background-image: url('/images/42.webp')"`},
		{name: "卡片原图优先于占位图", attributes: `data-cover="/images/42.webp"`, image: `<img src="/default.jpg">`},
		{name: "卡片背景优先于占位图", attributes: `style="background-image: url('/images/42.webp')"`, image: `<img src="/default.jpg">`},
		{name: "普通图片", image: `<img src="/images/42.webp">`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fixtureTransport{respond: func(*http.Request) (int, string) {
				return 200, `<main><section class="hg-list-page"><div class="hg-card-grid"><div class="hg-drama-card" ` + tc.attributes + `>` + tc.before + `<a class="hg-drama-card__cover-link" href="/video/42/">` + tc.image + `</a><h3 class="hg-drama-card__title">测试短剧</h3></div></div></section></main>`
			}}
			p, err := fixtureClient(t, f).Discover(context.Background(), "短剧", "")
			if err != nil || len(p.Items) != 1 || p.Items[0].CoverURL != "https://one.example.test/images/42.webp" {
				t.Fatalf("列表真实封面=%+v 错误=%v", p.Items, err)
			}
		})
	}
}

// TestSearchAndFilterKeepDistinctCovers 验证搜索和筛选中的不同剧集不会共用默认封面。
func TestSearchAndFilterKeepDistinctCovers(t *testing.T) {
	var cards string
	for _, id := range []string{"42", "43"} {
		cards += fmt.Sprintf(`<div class="hg-drama-card"><a class="hg-drama-card__cover-link" href="/video/%s/"><img src="/default.jpg" data-src="/images/%s.jpg"></a><h3 class="hg-drama-card__title">短剧%s</h3></div>`, id, id, id)
	}
	c := fixtureClient(t, &fixtureTransport{respond: func(*http.Request) (int, string) {
		return 200, `<main><section class="hg-list-page"><div class="hg-card-grid">` + cards + `</div></section></main>`
	}})
	search, searchErr := c.Search(context.Background(), "短剧", "", hg.SearchAll)
	filtered, filterErr := c.ShortFilter(context.Background(), "短剧", nil, "")
	if searchErr != nil || filterErr != nil {
		t.Fatalf("搜索错误=%v 筛选错误=%v", searchErr, filterErr)
	}
	for _, page := range []hg.Page[hg.Series]{search, filtered} {
		if len(page.Items) != 2 || page.Items[0].CoverURL != "https://one.example.test/images/42.jpg" || page.Items[1].CoverURL != "https://one.example.test/images/43.jpg" {
			t.Fatalf("不同剧集封面=%+v", page.Items)
		}
	}
}

// TestDetailCoverBelongsToCurrentSeries 验证详情和分集仅使用属于当前剧集的图片。
func TestDetailCoverBelongsToCurrentSeries(t *testing.T) {
	for _, tc := range []struct {
		name     string // 详情元数据场景。
		metadata string // 页面补充的结构化与分享元数据。
		want     string // 当前剧集应返回的真实封面。
	}{
		{
			name: "视频封面优先于站点图",
			metadata: `<script type="application/ld+json">{"@graph":[
				{"@type":"WebPage","image":"/default.jpg"},
				{"@type":"VideoObject","url":"/video/99/","thumbnailUrl":"/images/99.jpg"},
				{"@type":"VideoObject","url":"/video/42/","thumbnailUrl":"/images/42.jpg"}]}</script>`,
			want: "https://one.example.test/images/42.jpg",
		},
		{
			name:     "标题确认当前视频",
			metadata: `<script type="application/ld+json">[{"@type":"WebPage","image":"/default.jpg"},{"@type":["VideoObject"],"name":"测试短剧","thumbnailUrl":"/images/42.jpg"}]</script>`,
			want:     "https://one.example.test/images/42.jpg",
		},
		{
			name:     "视频标识允许片段",
			metadata: `<script type="application/ld+json">{"@type":"VideoObject","@id":"/video/42/#video","image":{"url":"/images/42.jpg"}}</script>`,
			want:     "https://one.example.test/images/42.jpg",
		},
		{
			name:     "带查询的当前剧集地址",
			metadata: `<script type="application/ld+json">{"@type":"VideoObject","url":"/video/42/?from=share","thumbnailUrl":"/images/42.jpg"}</script>`,
			want:     "https://one.example.test/images/42.jpg",
		},
		{
			name:     "带查询的同名推荐剧不能冒充",
			metadata: `<script type="application/ld+json">{"@type":"VideoObject","url":"/video/99/?from=recommendation","name":"测试短剧","thumbnailUrl":"/images/99.jpg"}</script>`,
		},
		{
			name:     "无法识别的地址不能凭同名通过",
			metadata: `<script type="application/ld+json">{"@type":"VideoObject","url":"https://other.example.test/video/99/","name":"测试短剧","thumbnailUrl":"/images/99.jpg"}</script>`,
		},
		{
			name:     "站点和推荐图不能冒充封面",
			metadata: `<meta property="og:image" content="/default.jpg"><meta name="twitter:image" content="/default.jpg"><script type="application/ld+json">[{"@type":"WebPage","image":"/default.jpg"},{"@type":"VideoObject","url":"/video/99/","name":"测试短剧","thumbnailUrl":"/images/99.jpg"}]</script>`,
		},
		{
			name:     "当前视频分享图",
			metadata: `<meta property="og:type" content="video.other"><meta property="og:url" content="https://one.example.test/video/42/"><meta property="og:image" content="/images/42.jpg">`,
			want:     "https://one.example.test/images/42.jpg",
		},
		{
			name:     "其他视频分享图",
			metadata: `<meta property="og:type" content="video.other"><meta property="og:url" content="https://one.example.test/video/99/"><meta property="og:image" content="/images/99.jpg">`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := fixtureClient(t, &fixtureTransport{respond: func(*http.Request) (int, string) {
				return 200, detailFixture("") + tc.metadata
			}})
			s, err := c.GetSeries(context.Background(), "42")
			if err != nil || s.CoverURL != tc.want {
				t.Fatalf("当前剧封面=%q 期望=%q 错误=%v", s.CoverURL, tc.want, err)
			}
			eps, err := c.ListEpisodes(context.Background(), "42")
			if err != nil || len(eps) != 2 {
				t.Fatalf("分集=%+v 错误=%v", eps, err)
			}
			for _, ep := range eps {
				if ep.CoverURL != tc.want {
					t.Fatalf("分集 %s 封面=%q 期望=%q", ep.ID, ep.CoverURL, tc.want)
				}
			}
		})
	}
}
