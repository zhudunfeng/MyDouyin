package jmcomic

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"image"
	"image/draw"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"path"
	"strconv"
	"strings"

	_ "golang.org/x/image/webp"
)

// imageSegments 按固定上游阈值和文件名计算纵向分段数。
func imageSegments(im Image) (int, error) {
	id, err := strconv.ParseInt(im.ChapterID, 10, 64)
	if err != nil || id <= 0 || im.ScrambleID < 0 {
		return 0, failure("JM_IMAGE_ID", "图片还原编号无效")
	}
	if id < int64(im.ScrambleID) {
		return 0, nil
	}
	if id < 268850 {
		return 10, nil
	}
	name := strings.TrimSuffix(im.Filename, path.Ext(im.Filename))
	sum := md5.Sum([]byte(im.ChapterID + name))
	encoded := hex.EncodeToString(sum[:])
	mod := 10
	if id >= 421926 {
		mod = 8
	}
	return int(encoded[len(encoded)-1])%mod*2 + 2, nil
}

// restoreImage 还原纵向分段，首段吸收不能整除的余数行。
func restoreImage(src image.Image, n int) (image.Image, error) {
	if n == 0 {
		return src, nil
	}
	bounds := src.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if n < 0 || n > 20 || h < n {
		return nil, failure("JM_IMAGE_SEGMENTS", "图片高度与还原分段数不匹配")
	}
	dst := image.NewNRGBA(image.Rect(0, 0, w, h))
	q, r := h/n, h%n
	for i := 0; i < n; i++ {
		sy := h - q*(i+1) - r
		dy := q * i
		height := q
		if i == 0 {
			height += r
		} else {
			dy += r
		}
		draw.Draw(dst, image.Rect(0, dy, w, dy+height), src, image.Pt(bounds.Min.X, bounds.Min.Y+sy), draw.Src)
	}
	return dst, nil
}

// Image 下载正文并生成已还原的 PNG，正文元数据不依赖当前可变路由。
func (c *Client) Image(ctx context.Context, im Image) ([]byte, error) {
	s := im.session
	if s == nil {
		s = c.snapshot()
	}
	base, err := s.origin(ctx)
	if err != nil {
		return nil, err
	}
	raw, _, err := s.fetch(ctx, im.URL, 32<<20, base+"/")
	if err != nil {
		return nil, err
	}
	// 在全尺寸解码前排队，快速翻页取消的任务不会继续大量分配图片。
	select {
	case c.decode <- struct{}{}:
		defer func() { <-c.decode }()
	case <-ctx.Done():
		return nil, requestContextError(ctx.Err())
	}
	if ctx.Err() != nil {
		return nil, requestContextError(ctx.Err())
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, failure("JM_IMAGE_FORMAT", "正文图片格式无法识别")
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 16000 || cfg.Height > 40000 || int64(cfg.Width)*int64(cfg.Height) > 32_000_000 {
		return nil, failure("JM_IMAGE_SIZE", "正文图片尺寸超过允许范围")
	}
	src, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, failure("JM_IMAGE_DECODE", "正文图片解码失败")
	}
	n, err := imageSegments(im)
	if err != nil {
		return nil, err
	}
	restored, err := restoreImage(src, n)
	if err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, requestContextError(ctx.Err())
	}
	var out bytes.Buffer
	if err = png.Encode(&out, restored); err != nil {
		return nil, failure("JM_IMAGE_ENCODE", "正文图片转换失败")
	}
	if ctx.Err() != nil {
		return nil, requestContextError(ctx.Err())
	}
	return out.Bytes(), nil
}
