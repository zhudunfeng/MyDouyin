package jmcomic

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"image/png"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
)

// DownloadProgress 是整本下载逐章推进的进度，页数仅表示当前章节。
type DownloadProgress struct {
	Chapter  int // 当前章节在目录中的位置，从一开始。
	Chapters int // 整本章节数量。
	Page     int // 当前章节的页号，从一开始，零表示读取目录。
	Pages    int // 当前章节总页数。
	Done     int // 本次已完成的总图片数，包含跳过的完整页。
	Skipped  int // 已校验完整而跳过的总图片数。
}

// downloadName 将外部标题转成单个跨平台目录片段，编号由调用方另外附加。
func downloadName(raw, fallback string) string {
	name := strings.Map(func(r rune) rune {
		if r < ' ' || strings.ContainsRune(`/\:*?"<>|`, r) {
			return '_'
		}
		return r
	}, strings.TrimSpace(raw))
	name = strings.Trim(name, ". ")
	if name == "" {
		name = fallback
	}
	if runes := []rune(name); len(runes) > 60 {
		name = string(runes[:60])
	}
	return strings.TrimRight(name, ". ")
}

// DownloadAlbum 按目录顺序逐页保存已还原 PNG，完整页可在失败或取消后继续复用。
func DownloadAlbum(ctx context.Context, svc Service, album Album, root string, progress func(DownloadProgress)) (string, error) {
	if !validID(album.ID) {
		return "", failure("JM_DOWNLOAD_ALBUM_ID", "无法下载无效作品编号")
	}
	if len(album.Chapters) == 0 {
		return "", failure("JM_DOWNLOAD_CHAPTERS", "漫画没有可下载的章节")
	}
	for _, ch := range album.Chapters {
		if !validID(ch.ID) {
			return "", failure("JM_DOWNLOAD_CHAPTER_ID", "下载目录包含无效章节编号")
		}
	}
	if svc == nil {
		return "", failure("JM_DOWNLOAD_SERVICE", "漫画下载服务尚未就绪")
	}
	root = strings.TrimSpace(root)
	if root == "" || !filepath.IsAbs(root) {
		return "", failure("JM_DOWNLOAD_ROOT", "请选择完整的漫画下载目录路径")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	root = filepath.Clean(root)
	name := downloadName(album.Title, "漫画") + "-" + album.ID
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(root, 0755); err != nil {
		return dir, failure("JM_DOWNLOAD_ROOT_CREATE", "无法创建漫画下载目录，请检查路径和写入权限")
	}
	fs, err := os.OpenRoot(root)
	if err != nil {
		return dir, failure("JM_DOWNLOAD_ROOT_OPEN", "无法打开漫画下载目录")
	}
	defer fs.Close()
	// 所有后续文件操作均相对于固定根目录，标题、原文件名或符号链接不能将写入引向目录外。
	if err = fs.MkdirAll(name, 0755); err != nil {
		return dir, failure("JM_DOWNLOAD_ALBUM_DIRECTORY", "无法创建作品目录")
	}
	p := DownloadProgress{Chapters: len(album.Chapters)}
	report := func() {
		if progress != nil {
			progress(p)
		}
	}
	log.Printf("JMComic JM_DOWNLOAD_BEGIN：作品=%s，章节=%d", album.ID, len(album.Chapters))
	for index, ch := range album.Chapters {
		if err = ctx.Err(); err != nil {
			return dir, err
		}
		p.Chapter, p.Page, p.Pages = index+1, 0, 0
		report()
		photo, err := svc.Photo(ctx, ch.ID)
		if err != nil {
			return dir, err
		}
		if err = ctx.Err(); err != nil {
			return dir, err
		}
		if photo.ChapterID != ch.ID {
			return dir, failure("JM_DOWNLOAD_PHOTO_MISMATCH", "返回章节与下载目录编号不匹配")
		}
		if photo.AlbumID != "" && photo.AlbumID != album.ID {
			return dir, failure("JM_DOWNLOAD_ALBUM_MISMATCH", "下载章节与当前作品不匹配")
		}
		if len(photo.Images) == 0 {
			return dir, failure("JM_DOWNLOAD_PHOTO_EMPTY", "下载章节没有正文图片")
		}
		chapterDir := filepath.Join(name, fmt.Sprintf("%04d-%s-%s", index+1, downloadName(ch.Title, "章节"), ch.ID))
		if err = fs.MkdirAll(chapterDir, 0755); err != nil {
			return dir, failure("JM_DOWNLOAD_CHAPTER_DIRECTORY", "无法创建漫画章节目录")
		}
		p.Pages = len(photo.Images)
		for page, im := range photo.Images {
			if err = ctx.Err(); err != nil {
				return dir, err
			}
			if im.ChapterID != ch.ID {
				return dir, failure("JM_DOWNLOAD_IMAGE_MISMATCH", "下载图片与当前章节不匹配")
			}
			p.Page = page + 1
			report()
			path := filepath.Join(chapterDir, fmt.Sprintf("%04d.png", page+1))
			complete, err := downloadedPNG(fs, path)
			if err != nil {
				return dir, err
			}
			if err = ctx.Err(); err != nil {
				return dir, err
			}
			if complete {
				p.Skipped++
			} else {
				data, err := svc.Image(ctx, im)
				if err != nil {
					return dir, err
				}
				if err = ctx.Err(); err != nil {
					return dir, err
				}
				if !completePNG(bytes.NewReader(data)) {
					return dir, failure("JM_DOWNLOAD_IMAGE_PNG", "下载图片不是完整的已还原 PNG")
				}
				if err = writeDownloadedPNG(ctx, fs, path, data); err != nil {
					return dir, err
				}
			}
			p.Done++
			report()
		}
		log.Printf("JMComic JM_DOWNLOAD_CHAPTER_DONE：作品=%s，章节=%s，页数=%d", album.ID, ch.ID, p.Pages)
	}
	log.Printf("JMComic JM_DOWNLOAD_DONE：作品=%s，图片=%d，已存在=%d", album.ID, p.Done, p.Skipped)
	return dir, nil
}

// completePNG 校验实际完整正文，并在解码前限制像素尺寸，截断文件不能算下载完成。
func completePNG(r io.ReadSeeker) bool {
	cfg, err := png.DecodeConfig(r)
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 16000 || cfg.Height > 40000 || int64(cfg.Width)*int64(cfg.Height) > 32_000_000 {
		return false
	}
	if _, err = r.Seek(0, io.SeekStart); err != nil {
		return false
	}
	_, err = png.Decode(r)
	return err == nil
}

// downloadedPNG 检查既有完整 PNG；不存在或损坏时重下，读取权限失败单独报错。
func downloadedPNG(fs *os.Root, path string) (bool, error) {
	f, err := fs.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, failure("JM_DOWNLOAD_PAGE_READ", "无法读取已有漫画图片，请检查目录权限")
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return false, failure("JM_DOWNLOAD_PAGE_STAT", "无法检查已有漫画图片")
	}
	if !st.Mode().IsRegular() {
		return false, failure("JM_DOWNLOAD_PAGE_TYPE", "漫画图片路径不是普通文件")
	}
	if st.Size() > 128<<20 {
		return false, nil
	}
	return completePNG(f), nil
}

// writeDownloadedPNG 先完成临时文件写入与同步，取消或失败不生成正式图片。
func writeDownloadedPNG(ctx context.Context, fs *os.Root, path string, data []byte) error {
	tmp := filepath.Join(filepath.Dir(path), ".jmcomic-"+rand.Text()+".tmp")
	f, err := fs.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return failure("JM_DOWNLOAD_PAGE_TEMP", "无法创建漫画图片临时文件")
	}
	defer fs.Remove(tmp)
	if n, err := f.Write(data); err != nil || n != len(data) {
		f.Close()
		return failure("JM_DOWNLOAD_PAGE_WRITE", "漫画图片写入失败，请检查剩余空间")
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return failure("JM_DOWNLOAD_PAGE_SYNC", "漫画图片同步到磁盘失败")
	}
	if err = f.Close(); err != nil {
		return failure("JM_DOWNLOAD_PAGE_CLOSE", "漫画图片关闭失败")
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = fs.Rename(tmp, path); err != nil {
		return failure("JM_DOWNLOAD_PAGE_REPLACE", "漫画图片保存失败，已完成文件仍保留")
	}
	return nil
}
