package jmcomic

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// TestAlbumCoverOwnership 验证详情封面归属、懒加载和正文图片优先级。
func TestAlbumCoverOwnership(t *testing.T) {
	for _, sample := range []struct {
		name    string // 样例说明。
		html    string // 详情页面中的候选图片。
		want    string // 当前作品的预期封面。
		wrapped bool   // 是否使用上游 Base64 包装。
	}{
		{
			name: "懒加载主图排除分享图和推荐作品",
			html: `<meta property="og:image" content="https://images.example/media/share.png"><img src="/static/logo.jpg"><img src="https://images.example/media/albums/999.jpg"><img data-original="//images.example/media/albums/123.jpg?version=2" src="/media/albums/blank.jpg">`,
			want: "https://images.example/media/albums/123.jpg?version=2",
		},
		{
			name: "相对懒加载图片优先于元数据",
			html: `<meta property="og:image" content="https://share.example/media/albums/123.jpg"><img data-original="/media/albums/999.jpg" data-src="/media/albums/123_3x4.jpg" src="/media/albums/blank.jpg">`,
			want: "https://catalog.example/media/albums/123_3x4.jpg",
		},
		{
			name: "较晚出现的元数据不能覆盖主图",
			html: `<img src="https://images.example/media/albums/123.jpg"><meta property="og:image" content="https://share.example/media/albums/123_3x4.jpg">`,
			want: "https://images.example/media/albums/123.jpg",
		},
		{
			name: "同编号元数据可兜底",
			html: `<meta property="og:image" content="/media/albums/123_3x4.jpg"><img src="/media/albums/999.jpg">`,
			want: "https://catalog.example/media/albums/123_3x4.jpg",
		},
		{
			name:    "包装页面仍识别主图",
			html:    `<meta property="og:image" content="/static/logo.jpg"><img data-original="/media/albums/123.jpg">`,
			want:    "https://catalog.example/media/albums/123.jpg",
			wrapped: true,
		},
		{
			name: "其他编号占位和站点分享图均不能成为封面",
			html: `<meta property="og:image" content="/static/logo.jpg"><img data-original="/media/albums/1234.jpg" data-src="/media/albums/blank.jpg" src="/media/share.png"><img src="/media/albums/123.jpg/advertisement">`,
		},
	} {
		t.Run(sample.name, func(t *testing.T) {
			body := `<span>编号：JM123</span><h1 id="book-name">测试作品</h1>` + sample.html
			if sample.wrapped {
				body = `const html = base64DecodeUtf8("` + base64.StdEncoding.EncodeToString([]byte(body)) + `")`
			}
			c, err := New(Config{Routes: []Route{{Name: "测试", URL: "https://catalog.example"}}, HTTPClient: &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/" {
					return response(r, "入口"), nil
				}
				if r.URL.Path != "/album/123" {
					t.Fatalf("非预期请求: %s", r.URL.Path)
				}
				return response(r, body), nil
			})}})
			if err != nil {
				t.Fatal(err)
			}
			a, err := c.Album(context.Background(), "123")
			if err != nil {
				t.Fatal(err)
			}
			if a.Cover != sample.want {
				t.Fatalf("详情封面错误: got %q want %q", a.Cover, sample.want)
			}
		})
	}
}

// TestLibraryUpdateAlbum 保证修复封面持久化而不改变收藏或阅读时间。
func TestLibraryUpdateAlbum(t *testing.T) {
	path := filepath.Join(t.TempDir(), "library.json")
	l, err := OpenLibrary(path)
	if err != nil {
		t.Fatal(err)
	}
	original := Album{ID: "123", Title: "旧标题", Cover: "https://images.example/static/logo.jpg"}
	if err := l.SetFavorite(original, true); err != nil {
		t.Fatal(err)
	}
	if err := l.SetProgress(original, Progress{ChapterID: "456", Page: 3}); err != nil {
		t.Fatal(err)
	}
	before, _ := l.Entry(original.ID)
	updated := Album{ID: "123", Title: "新标题", Cover: "https://images.example/media/albums/123.jpg", Chapters: []Chapter{{ID: "456", Title: "章节", Number: 1}}}
	if err := l.UpdateAlbum(updated); err != nil {
		t.Fatal(err)
	}
	l, err = OpenLibrary(path)
	if err != nil {
		t.Fatal(err)
	}
	after, _ := l.Entry(original.ID)
	if !reflect.DeepEqual(after.Album, updated) || after.Favorite != before.Favorite || after.Progress.ChapterID != before.Progress.ChapterID || after.Progress.Page != before.Progress.Page || !after.Progress.UpdatedAt.Equal(before.Progress.UpdatedAt) {
		t.Fatalf("更新封面破坏记录: before=%+v after=%+v", before, after)
	}
	updated.Cover = ""
	if err := l.UpdateAlbum(updated); err != nil {
		t.Fatal(err)
	}
	missingCover, _ := l.Entry(original.ID)
	if missingCover.Album.Cover != after.Album.Cover || missingCover.Progress.ChapterID != before.Progress.ChapterID || missingCover.Progress.Page != before.Progress.Page || !missingCover.Progress.UpdatedAt.Equal(before.Progress.UpdatedAt) {
		t.Fatalf("缺图覆盖了已保存封面: %+v", missingCover)
	}
	if err := l.UpdateAlbum(Album{ID: "999", Title: "未收藏未阅读作品"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := l.Entry("999"); ok {
		t.Fatal("元数据刷新新增了书架记录")
	}
}

// TestLibraryUpdateAlbumFailedWrite 验证元数据写盘失败时原磁盘及内存均保持不变。
func TestLibraryUpdateAlbumFailedWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "library.json")
	l, err := OpenLibrary(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.SetFavorite(Album{ID: "123", Title: "旧作品", Cover: "https://images.example/old.jpg"}, true); err != nil {
		t.Fatal(err)
	}
	before, _ := l.Entry("123")
	oldBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	l.path = filepath.Join(path, "blocked.json")
	err = l.UpdateAlbum(Album{ID: "123", Title: "新作品", Cover: "https://images.example/media/albums/123.jpg"})
	var typed *Error
	if !errors.As(err, &typed) || typed.Code != "JM_LIBRARY_DIRECTORY" {
		t.Fatalf("写盘失败没有保留具体错误: %v", err)
	}
	after, _ := l.Entry("123")
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("失败更新改变了内存: before=%+v after=%+v", before, after)
	}
	newBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(oldBytes) != string(newBytes) {
		t.Fatal("失败更新改变了原书架文件")
	}
}
