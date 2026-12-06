package app

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"douyin/internal/jmcomic"
	"github.com/egoist/mygo/ui"
)

// jmCoverTransport 用不同颜色区分作品封面与站点分享图，全部请求在内存处理。
type jmCoverTransport struct {
	detail bool // 详情是否提供归属作品的封面元素。
}

// RoundTrip 返回正确列表封面、可选详情封面及错误的站点分享图。
func (tr jmCoverTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	body := "入口"
	switch {
	case strings.HasPrefix(r.URL.Path, "/media/"):
		paint := color.NRGBA{R: 220, G: 40, B: 70, A: 255}
		if strings.Contains(r.URL.Path, "456") {
			paint = color.NRGBA{R: 40, G: 90, B: 220, A: 255}
		} else if strings.Contains(r.URL.Path, "share") {
			paint = color.NRGBA{R: 30, G: 200, B: 60, A: 255}
		}
		img := image.NewNRGBA(image.Rect(0, 0, 12, 16))
		for y := 0; y < 16; y++ {
			for x := 0; x < 12; x++ {
				img.SetNRGBA(x, y, paint)
			}
		}
		var raw bytes.Buffer
		if err := png.Encode(&raw, img); err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(raw.Bytes())), Request: r}, nil
	case strings.HasPrefix(r.URL.Path, "/albums"):
		body = `<main><span class="text-white">2</span> A漫<div class="row">`
		for _, id := range []string{"123", "456"} {
			body += fmt.Sprintf(`<div class="well well-sm"><a href="/album/%s/"><img title="封面漫画%s" data-original="https://images.example/media/albums/%s_3x4.jpg"></a><div class="label-loveicon"><a>测试</a></div><div class="clearfix"></div></div>`, id, id, id)
		}
		body += `</div></main>`
	case strings.HasPrefix(r.URL.Path, "/album/"):
		id := strings.Trim(strings.TrimPrefix(r.URL.Path, "/album/"), "/")
		body = fmt.Sprintf(`<meta property="og:image" content="https://images.example/media/share.png"><h1 id="book-name">封面漫画%s</h1><span class="number">编号：JM%s</span><li data-album="%s">第1話 测试章节</li>`, id, id, id)
		if tr.detail {
			body += fmt.Sprintf(`<img data-original="https://images.example/media/albums/%s.jpg" src="/media/placeholder.png">`, id)
		}
	case strings.HasPrefix(r.URL.Path, "/photo/"):
		id := strings.Trim(strings.TrimPrefix(r.URL.Path, "/photo/"), "/")
		body = fmt.Sprintf(`<meta property="og:url" content="https://catalog.example/photo/%s"><title>测试章节 | 样例</title><script>var scramble_id=220980;var series_id=%s;var page_arr=["00001.png"];</script><img src="https://images.example/media/albums/blank.png">`, id, id)
	}
	return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

// jmCoverApp 建立带独立磁盘书架与真实离线客户端的原生界面。
func jmCoverApp(t *testing.T, detail bool) (*app, *ui.Tester) {
	t.Helper()
	a := withRoots(&app{pages: []*page{stub("推荐", 1)}, mode: modeJMComic, settingsFile: filepath.Join(t.TempDir(), "settings.json"), posted: make(chan func(), 64), newJMService: func(cfg jmcomic.Config) (jmcomic.Service, error) {
		cfg.Routes = []jmcomic.Route{{Name: "离线", URL: "https://catalog.example"}}
		cfg.CurrentURL = cfg.Routes[0].URL
		cfg.HTTPClient = &http.Client{Transport: jmCoverTransport{detail: detail}}
		return jmcomic.New(cfg)
	}})
	t.Cleanup(a.jmClose)
	tt := newTester(a)
	a.jmLoadList(jmcomic.Query{Page: 1})
	jmWait(t, a, tt, func() bool { return !a.jm.busy && len(a.jm.list.Items) == 2 })
	return a, tt
}

// jmAssertCover 检查实际绘制的封面像素，防止元数据正确但界面仍不显示。
func jmAssertCover(t *testing.T, a *app, tt *ui.Tester, label, id string) {
	t.Helper()
	jmWait(t, a, tt, func() bool {
		for _, p := range a.jm.covers.m {
			if p.loading {
				return false
			}
		}
		return true
	})
	info, ok := tt.Access(label)
	if !ok {
		t.Fatalf("界面没有展示封面控件 %s", label)
	}
	x, y := int(info.Bounds.X+info.Bounds.W/2), int(info.Bounds.Y+info.Bounds.H/2)
	pixel := tt.Image().RGBAAt(x, y)
	if id == "123" && (pixel.R < 200 || pixel.G > 70 || pixel.B > 100) || id == "456" && (pixel.B < 200 || pixel.R > 70 || pixel.G > 120) {
		t.Fatalf("作品 %s 实际封面错误: %v", id, pixel)
	}
}

// TestJMComicDetailCoverToLibrary 验证详情解析和列表兜底均贯通收藏、历史和重启后的封面。
func TestJMComicDetailCoverToLibrary(t *testing.T) {
	for _, detail := range []bool{true, false} {
		t.Run(fmt.Sprintf("详情主图=%t", detail), func(t *testing.T) {
			a, tt := jmCoverApp(t, detail)
			for _, id := range []string{"123", "456"} {
				if err := tt.Click("打开漫画 封面漫画" + id); err != nil {
					t.Fatal(err)
				}
				jmWait(t, a, tt, func() bool { return !a.jm.busy })
				expected := "https://images.example/media/albums/" + id + "_3x4.jpg"
				if detail {
					expected = "https://images.example/media/albums/" + id + ".jpg"
				}
				if a.jm.album.Cover != expected {
					t.Fatalf("详情丢失作品封面: got=%q want=%q", a.jm.album.Cover, expected)
				}
				jmAssertCover(t, a, tt, "漫画封面", id)
				if id == "123" {
					jmScreenshot(t, tt, fmt.Sprintf("jmcomic-cover-detail-%t.png", detail))
				}
				if err := tt.Click("收藏漫画"); err != nil {
					t.Fatal(err)
				}
				if err := tt.Click("阅读 第1話 测试章节"); err != nil {
					t.Fatal(err)
				}
				jmWait(t, a, tt, func() bool { return a.jm.bitmap != nil })
				a.jmGoRoot(jmBrowse)
				tt.Frame()
			}
			// 模拟重启，收藏与历史从同一磁盘书架恢复后仍展示各自封面。
			a.jmClose()
			a.jmGoRoot(jmFavorites)
			tt.Frame()
			for _, kind := range []jmPageKind{jmFavorites, jmHistory} {
				a.jmGoRoot(kind)
				tt.Frame()
				for _, id := range []string{"123", "456"} {
					jmAssertCover(t, a, tt, "打开漫画 封面漫画"+id, id)
				}
				jmScreenshot(t, tt, fmt.Sprintf("jmcomic-cover-library-%t-%d.png", detail, kind))
			}
			if !detail {
				// 无关作品没有列表摘要时应显示占位，不能继承刚打开作品的封面。
				a.jmOpenAlbum("789")
				jmWait(t, a, tt, func() bool { return !a.jm.busy })
				if a.jm.album.Cover != "" {
					t.Fatalf("封面串到其他作品: %+v", a.jm.album)
				}
			}
		})
	}
}

// TestJMComicReopenRepairsLibraryCover 验证旧书架封面修复不会更改收藏或历史时间与续读位置。
func TestJMComicReopenRepairsLibraryCover(t *testing.T) {
	a, tt := jmCoverApp(t, true)
	old := jmcomic.Album{ID: "123", Title: "旧标题", Cover: "https://images.example/media/share.png"}
	if err := a.jm.library.SetFavorite(old, true); err != nil {
		t.Fatal(err)
	}
	if err := a.jm.library.SetProgress(old, jmcomic.Progress{ChapterID: "123", Page: 7}); err != nil {
		t.Fatal(err)
	}
	before, _ := a.jm.library.Entry("123")
	a.jmGoRoot(jmHistory)
	tt.Frame()
	if err := tt.Click("打开漫画 旧标题"); err != nil {
		t.Fatal(err)
	}
	jmWait(t, a, tt, func() bool { return !a.jm.busy })
	jmAssertCover(t, a, tt, "漫画封面", "123")
	a.jmClose()
	a.jmGoRoot(jmFavorites)
	tt.Frame()
	after, ok := a.jm.library.Entry("123")
	if !ok || !after.Favorite || after.Progress.ChapterID != before.Progress.ChapterID || after.Progress.Page != before.Progress.Page || !after.Progress.UpdatedAt.Equal(before.Progress.UpdatedAt) || after.Album.Cover != "https://images.example/media/albums/123.jpg" {
		t.Fatalf("旧封面未修复或改变续读状态: %+v", after)
	}
	jmAssertCover(t, a, tt, "打开漫画 封面漫画123", "123")
}
