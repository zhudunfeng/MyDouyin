package jmcomic

import (
	"image"
	"image/color"
	"testing"
)

// TestImageSegmentationThresholds 独立预期来自固定上游 Python 算法执行结果。
func TestImageSegmentationThresholds(t *testing.T) {
	for _, tc := range []struct {
		id   string /* 章节编号。 */
		name string /* 文件名。 */
		want int    /* 上游分段预期。 */
	}{{"220979", "00001.jpg", 0}, {"220980", "00001.jpg", 10}, {"268849", "00001.jpg", 10}, {"268850", "00001.jpg", 6}, {"268850", "00002.jpg", 4}, {"421925", "00001.jpg", 18}, {"421925", "00002.jpg", 20}, {"421926", "00001.jpg", 14}, {"421926", "00002.jpg", 12}} {
		got, err := imageSegments(Image{ChapterID: tc.id, Filename: tc.name, ScrambleID: 220980})
		if err != nil || got != tc.want {
			t.Fatalf("章节 %s/%s 分段=%d，预期 %d，错误 %v", tc.id, tc.name, got, tc.want, err)
		}
	}
}

// TestRestoreImageRemainder 验证余数行随首段移动而非被截断或重复。
func TestRestoreImageRemainder(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 2, 13))
	for y := 0; y < 13; y++ {
		for x := 0; x < 2; x++ {
			src.SetNRGBA(x, y, color.NRGBA{R: uint8(y), A: 255})
		}
	}
	out, err := restoreImage(src, 4)
	if err != nil {
		t.Fatal(err)
	}
	for y, want := range []uint8{9, 10, 11, 12, 6, 7, 8, 3, 4, 5, 0, 1, 2} {
		r, _, _, _ := out.At(0, y).RGBA()
		if uint8(r>>8) != want {
			t.Fatalf("第%d行=%d，预期%d", y, r>>8, want)
		}
	}
}
