package jmcomic

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// downloadTestService 仅为下载行为提供确定的离线章节和已还原图片。
type downloadTestService struct {
	Service                             // 下载不使用的接口成员。
	photos  map[string]Photo            // 章节及有序页数组。
	image   func(Image) ([]byte, error) // 图片读取及失败控制。
}

// Photo 返回离线章节，保留调用顺序。
func (s downloadTestService) Photo(_ context.Context, id string) (Photo, error) {
	return s.photos[id], nil
}

// Image 返回下载测试的还原图片。
func (s downloadTestService) Image(_ context.Context, im Image) ([]byte, error) { return s.image(im) }

// downloadFixture 生成两章三页，故意使用不连续章节号与恶意原始文件名。
func downloadFixture(t *testing.T) (Album, downloadTestService, []byte) {
	t.Helper()
	var b bytes.Buffer
	im := image.NewNRGBA(image.Rect(0, 0, 3, 4))
	im.Set(1, 2, color.NRGBA{R: 37, G: 81, B: 165, A: 255})
	if err := png.Encode(&b, im); err != nil {
		t.Fatal(err)
	}
	a := Album{ID: "123", Title: `../漫画:测试`, Chapters: []Chapter{{ID: "456", Title: `../第一章`, Number: 2}, {ID: "789", Title: "CON", Number: 8}}}
	s := downloadTestService{photos: map[string]Photo{
		"456": {AlbumID: "123", ChapterID: "456", Images: []Image{{ChapterID: "456", Filename: "../../escape.png"}, {ChapterID: "456", Filename: "two.png"}}},
		"789": {AlbumID: "123", ChapterID: "789", Images: []Image{{ChapterID: "789", Filename: "three.png"}}},
	}, image: func(Image) ([]byte, error) { return b.Bytes(), nil }}
	return a, s, b.Bytes()
}

// TestDownloadAlbumWritesAllPages 验证完整章节和页数组实际落盘，像素及安全有序命名均正确。
func TestDownloadAlbumWritesAllPages(t *testing.T) {
	a, svc, _ := downloadFixture(t)
	root := t.TempDir()
	var progress DownloadProgress
	dir, err := DownloadAlbum(context.Background(), svc, a, root, func(p DownloadProgress) { progress = p })
	if err != nil {
		t.Fatal(err)
	}
	if progress.Done != 3 || progress.Chapter != 2 || progress.Chapters != 2 || progress.Page != 1 || progress.Pages != 1 {
		t.Fatalf("进度不完整: %+v", progress)
	}
	chapters, err := os.ReadDir(dir)
	if err != nil || len(chapters) != 2 {
		t.Fatalf("章节不完整: %v %v", chapters, err)
	}
	if !strings.HasPrefix(chapters[0].Name(), "0001-") || !strings.HasSuffix(chapters[0].Name(), "-456") || !strings.HasPrefix(chapters[1].Name(), "0002-") {
		t.Fatalf("未按目录顺序保存: %v", chapters)
	}
	for i, ch := range chapters {
		pages, err := os.ReadDir(filepath.Join(dir, ch.Name()))
		if err != nil || len(pages) != []int{2, 1}[i] {
			t.Fatalf("正文不完整: %v %v", pages, err)
		}
		if pages[0].Name() != "0001.png" {
			t.Fatalf("页名不稳定: %s", pages[0].Name())
		}
		for _, page := range pages {
			b, err := os.ReadFile(filepath.Join(dir, ch.Name(), page.Name()))
			if err != nil {
				t.Fatal(err)
			}
			im, err := png.Decode(bytes.NewReader(b))
			if err != nil || color.NRGBAModel.Convert(im.At(1, 2)) != (color.NRGBA{R: 37, G: 81, B: 165, A: 255}) {
				t.Fatalf("保存内容不是已还原 PNG: %v", err)
			}
		}
	}
	rel, _ := filepath.Rel(root, dir)
	if strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		t.Fatalf("标题导致目录越界: %s", dir)
	}
}

// TestDownloadAlbumCancelAndResume 验证已完成页保留、取消不写当前页、再次下载跳过完整页。
func TestDownloadAlbumCancelAndResume(t *testing.T) {
	a, svc, raw := downloadFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	svc.image = func(Image) ([]byte, error) {
		calls++
		if calls == 2 {
			cancel()
		}
		return raw, nil
	}
	dir, err := DownloadAlbum(ctx, svc, a, t.TempDir(), nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("未保留取消原因: %v", err)
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*", "*"))
	if len(files) != 1 || filepath.Base(files[0]) != "0001.png" {
		t.Fatalf("取消遗留伪完整页或临时文件: %v", files)
	}
	calls = 0
	svc.image = func(Image) ([]byte, error) { calls++; return raw, nil }
	var last DownloadProgress
	if _, err = DownloadAlbum(context.Background(), svc, a, filepath.Dir(dir), func(p DownloadProgress) { last = p }); err != nil {
		t.Fatal(err)
	}
	if calls != 2 || last.Done != 3 || last.Skipped != 1 {
		t.Fatalf("续下重复请求完整页: calls=%d progress=%+v", calls, last)
	}
	// 有 PNG 头但正文截断不能被认为已经完成。
	if err = os.WriteFile(files[0], raw[:len(raw)-10], 0600); err != nil {
		t.Fatal(err)
	}
	calls = 0
	if _, err = DownloadAlbum(context.Background(), svc, a, filepath.Dir(dir), nil); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("截断页未重新下载: %d", calls)
	}
	data, _ := os.ReadFile(files[0])
	if !bytes.Equal(data, raw) {
		t.Fatal("损坏页没有被完整替换")
	}
}

// TestDownloadAlbumErrors 验证非法编号、目录写入与上游错误不被伪装成成功。
func TestDownloadAlbumErrors(t *testing.T) {
	a, svc, _ := downloadFixture(t)
	bad := a
	bad.ID = "../../outside"
	if _, err := DownloadAlbum(context.Background(), svc, bad, t.TempDir(), nil); err == nil || !strings.Contains(err.Error(), "JM_DOWNLOAD_ALBUM_ID") {
		t.Fatalf("非法编号未拒绝: %v", err)
	}
	block := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(block, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := DownloadAlbum(context.Background(), svc, a, block, nil); err == nil || !strings.Contains(err.Error(), "JM_DOWNLOAD_ROOT_CREATE") {
		t.Fatalf("磁盘错误未呈现: %v", err)
	}
	want := failure("JM_IMAGE_DECODE", "图片解码失败")
	svc.image = func(Image) ([]byte, error) { return nil, want }
	dir, err := DownloadAlbum(context.Background(), svc, a, t.TempDir(), nil)
	if !errors.Is(err, want) {
		t.Fatalf("上游专有码丢失: %v", err)
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*", "*"))
	if len(files) != 0 {
		t.Fatalf("失败留下伪完整图片: %v", files)
	}
}

// TestDownloadAlbumMetadataBoundaries 验证可触达的章节数据错误不会落下任何伪完整页。
func TestDownloadAlbumMetadataBoundaries(t *testing.T) {
	for _, kind := range []string{"empty-chapters", "invalid-chapter", "empty-pages", "wrong-photo", "wrong-album", "wrong-image", "broken-png"} {
		t.Run(kind, func(t *testing.T) {
			a, svc, _ := downloadFixture(t)
			code := ""
			switch kind {
			case "empty-chapters":
				a.Chapters = nil
				code = "JM_DOWNLOAD_CHAPTERS"
			case "invalid-chapter":
				a.Chapters[0].ID = "../1"
				code = "JM_DOWNLOAD_CHAPTER_ID"
			case "empty-pages":
				p := svc.photos["456"]
				p.Images = nil
				svc.photos["456"] = p
				code = "JM_DOWNLOAD_PHOTO_EMPTY"
			case "wrong-photo":
				p := svc.photos["456"]
				p.ChapterID = "1"
				svc.photos["456"] = p
				code = "JM_DOWNLOAD_PHOTO_MISMATCH"
			case "wrong-album":
				p := svc.photos["456"]
				p.AlbumID = "1"
				svc.photos["456"] = p
				code = "JM_DOWNLOAD_ALBUM_MISMATCH"
			case "wrong-image":
				p := svc.photos["456"]
				p.Images[0].ChapterID = "1"
				svc.photos["456"] = p
				code = "JM_DOWNLOAD_IMAGE_MISMATCH"
			case "broken-png":
				svc.image = func(Image) ([]byte, error) { return []byte("not png"), nil }
				code = "JM_DOWNLOAD_IMAGE_PNG"
			}
			root := t.TempDir()
			_, err := DownloadAlbum(context.Background(), svc, a, root, nil)
			if err == nil || !strings.Contains(err.Error(), code) {
				t.Fatalf("错误边界不明确: want=%s got=%v", code, err)
			}
			files, _ := filepath.Glob(filepath.Join(root, "*", "*", "*"))
			if len(files) != 0 {
				t.Fatalf("无效章节写出正文: %v", files)
			}
		})
	}
}

// TestDownloadAlbumAlreadyCanceled 验证预先取消不创建作品目录或读取正文。
func TestDownloadAlbumAlreadyCanceled(t *testing.T) {
	a, svc, _ := downloadFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	root := t.TempDir()
	if _, err := DownloadAlbum(ctx, svc, a, root, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("已取消任务仍执行: %v", err)
	}
	files, _ := os.ReadDir(root)
	if len(files) != 0 {
		t.Fatalf("预取消任务创建文件: %v", files)
	}
}
