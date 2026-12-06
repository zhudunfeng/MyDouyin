//go:build android || ios

package media

import (
	"errors"
	"io"
	"time"

	"github.com/egoist/mygo/ui"
)

// errMobilePixels 明确标识逐帧离线解码未实现，主视频路径使用 Live 原生播放器。
var errMobilePixels = errors.New("[MOBILE_MEDIA_012] 手机媒体使用系统播放器，不提供离线像素解码")

// File 保留既有离线解码接口的元数据，手机播放不经过该接口。
type File struct {
	Duration time.Duration // 媒体时长。
	W, H     int           // 视频尺寸。
}

// Open 返回明确能力错误，手机文件播放应调用 OpenVideoWithOptions。
func Open(string) (*File, error) { return nil, errMobilePixels }

// Close 保留离线接口的释放签名。
func (f *File) Close() {}

// VideoDecoder 表示系统播放器不暴露的逐帧视频接口。
type VideoDecoder struct{}

// Video 返回明确的离线解码能力错误。
func (f *File) Video() (*VideoDecoder, error) { return nil, errMobilePixels }

// Rewind 返回离线解码能力错误。
func (v *VideoDecoder) Rewind() error { return errMobilePixels }

// RewindTo 返回离线解码能力错误。
func (v *VideoDecoder) RewindTo(time.Duration) error { return errMobilePixels }

// Next 返回离线解码能力错误。
func (v *VideoDecoder) Next() (ui.VideoFrame, error) { return ui.VideoFrame{}, errMobilePixels }

// Close 保留离线解码器释放签名。
func (v *VideoDecoder) Close() error { return nil }

// AudioDecoder 表示系统播放器不暴露的离线 PCM 接口。
type AudioDecoder struct{}

// Audio 返回明确的离线 PCM 能力错误。
func (f *File) Audio() (*AudioDecoder, error) { return nil, errMobilePixels }

// SampleRate 返回离线接口约定采样率。
func (a *AudioDecoder) SampleRate() int { return 48000 }

// Channels 返回离线接口约定声道数。
func (a *AudioDecoder) Channels() int { return 2 }

// Len 返回不可用离线音轨的零长度。
func (a *AudioDecoder) Len() int64 { return 0 }

// SetPosition 返回离线 PCM 能力错误。
func (a *AudioDecoder) SetPosition(int64) error { return errMobilePixels }

// Read 返回离线 PCM 能力错误。
func (a *AudioDecoder) Read([]float32) (int, error) { return 0, errMobilePixels }

// Close 保留离线音轨释放签名。
func (a *AudioDecoder) Close() error { return nil }

// Layer 保留桌面层接口的编译边界，手机画面通过 ui.WebView 挂载。
type Layer struct{}

// NewLayer 拒绝将手机视图作为 AppKit 层使用。
func (l *Live) NewLayer() (*Layer, error) {
	return nil, errors.New("[MOBILE_MEDIA_013] 手机原生视图必须通过 UI 宿主挂载")
}

// PlaceIn 拒绝桌面原生层放置调用。
func (l *Layer) PlaceIn(uintptr, ui.Rect, ui.Rect, bool, float32) error { return io.ErrClosedPipe }

// Ready 仅桌面图层调用，手机通过 Live.Ready 获取状态。
func (l *Layer) Ready() bool { return false }

// Hidden 表示不存在的桌面层处于隐藏状态。
func (l *Layer) Hidden() bool { return true }

// VisibleIn 表示手机没有桌面原生层。
func (l *Layer) VisibleIn(uintptr) bool { return false }

// Hide 保留桌面接口，手机视图由 UI 挂载生命周期隐藏。
func (l *Layer) Hide(uintptr) {}

// Close 保留桌面接口，手机实际释放由 Live.Close 执行。
func (l *Layer) Close() {}
