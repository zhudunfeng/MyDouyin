//go:build android || ios

package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"log"
	"math"
	"sync"
	"time"

	"douyin/internal/mobilepolicy"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/videoplayer"
	"github.com/egoist/mygo/ui"
)

// NativeAvailable 表示手机画面通过系统原生视图展示。
const NativeAvailable = true

// PreferH264 优先使用所有支持设备都能解码的 H.264 视频。
const PreferH264 = true

const (
	fragStartBack = 2500 // 直播首段保留的毫秒数。
	fragStartHold = 0    // 不额外等待直播首段。
)

// ErrNoSystemPlayer 表示移动宿主尚未建立或系统没有可用播放器。
var ErrNoSystemPlayer = errors.New("[MOBILE_MEDIA_001] 移动播放器尚未绑定主窗口")

// mobileHost 保存唯一主窗口与需要挂载的小尺寸音乐视图。
var mobileHost = struct {
	sync.Mutex                    // 保护后台打开媒体与主线程枚举视图。
	window     *mygo.Window       // 主窗口由 app.Run 在创建后绑定。
	music      map[*Live]struct{} // 图文背景音乐，播放前同样需要 Android Surface。
}{music: make(map[*Live]struct{})}

// SetMobileWindow 将移动播放器绑定到真实主窗口。
func SetMobileWindow(w *mygo.Window) error {
	if err := mobilepolicy.CheckLoopback(); err != nil {
		return fmt.Errorf("[MOBILE_MEDIA_002] 回环网络策略不可用：%w", err)
	}
	mobileHost.Lock()
	mobileHost.window = w
	mobileHost.Unlock()
	log.Print("移动媒体：已绑定主窗口，视频和图文音乐使用系统播放器")
	return nil
}

// MobileBackgroundViews 返回图文音乐所需的原生视图，调用者每帧将其挂载在界面下方。
func MobileBackgroundViews() []ui.NativeWebView {
	mobileHost.Lock()
	defer mobileHost.Unlock()
	views := make([]ui.NativeWebView, 0, len(mobileHost.music))
	for l := range mobileHost.music {
		views = append(views, l.NativeView())
	}
	return views
}

// SupportsHEVCHardware 允许系统按设备能力尝试 HEVC，来源仍优先选择 H.264。
func SupportsHEVCHardware() bool { return true }

// SupportsAV1Hardware 首版不选择无法在所有手机系统播放器中播放的 AV1。
func SupportsAV1Hardware() bool { return false }

// SABRSupportsAV1 约束 YouTube 使用系统播放器支持的编码。
func SABRSupportsAV1() bool { return false }

// Live 持有原生播放器、代理路由与最新宿主状态，是一次播放的唯一所有者。
type Live struct {
	mu            sync.Mutex        // 保护后台请求与主线程宿主事件。
	view          *mygo.PluginView  // AVPlayer/MediaPlayer 宿主视图。
	window        *mygo.Window      // 需要重绘的主窗口。
	state         videoplayer.State // 宿主报告的实际就绪、时钟、尺寸与错误。
	release       func()            // 清理回环代理路由。
	ready         chan struct{}     // 真实就绪、错误或关闭时通知等待者。
	readyOnce     sync.Once         // 保证等待信号只关闭一次。
	closed        bool              // 关闭后不再接受迟到的宿主事件。
	paused        bool              // 用户期望的暂停状态，加载中也保留。
	loop          bool              // 结束后是否循环。
	vod           bool              // 点播显示时长，直播不显示总时长。
	speed         float64           // 就绪后应用的播放速度。
	volume        float64           // 用户音量。
	muted         bool              // 用户静音状态。
	norm          bool              // 是否按来源响度元数据调整音量。
	leveler       *ScalarLeveler    // 与桌面一致的响度计算。
	pendingSeek   *time.Duration    // 就绪前的最后一次跳转目标。
	seekTarget    time.Duration     // 最近一次跳转目标。
	seeking       bool              // 等待宿主时钟到达目标。
	musicStart    time.Duration     // 背景音乐片段起点。
	musicEnd      time.Duration     // 背景音乐片段终点，零表示整首。
	commands      []mobileCommand   // 待顺序发送的原生控制命令。
	wake          chan struct{}     // 唤醒单一控制发送者。
	off           func()            // 解绑原生状态监听。
	subtitleInput subtitleLocation  // AI 字幕与代理共享的媒体地址。
}

// OpenLiveWithOptions 打开直播并保留请求头、代理及流转换配置。
func OpenLiveWithOptions(ctx context.Context, source string, opts StreamOptions) (*Live, error) {
	return openStreamOptions(ctx, source, opts, false)
}

// OpenNative 打开原生视频，兼容现有来源调用。
func OpenNative(ctx context.Context, source string, headers map[string]string, vod bool) (*Live, error) {
	return openStreamOptions(ctx, source, StreamOptions{Headers: headers}, vod)
}

// OpenVideo 打开点播媒体。
func OpenVideo(ctx context.Context, source string, headers map[string]string) (*Live, error) {
	return openStreamOptions(ctx, source, StreamOptions{Headers: headers}, true)
}

// OpenVideoWithOptions 打开携带完整媒体选项的点播。
func OpenVideoWithOptions(ctx context.Context, source string, opts StreamOptions) (*Live, error) {
	return openStreamOptions(ctx, source, opts, true)
}

// OpenNativeWithOptions 将既有原生播放调用连接到移动宿主。
func OpenNativeWithOptions(ctx context.Context, source string, opts StreamOptions, vod bool) (*Live, error) {
	return openStreamOptions(ctx, source, opts, vod)
}

// openStreamOptions 仅将播放器可读地址交给系统，远程请求继续经过既有代理。
func openStreamOptions(ctx context.Context, source string, opts StreamOptions, vod bool) (*Live, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if source == "" && opts.DASH == nil && opts.SABR == nil {
		return nil, errors.New("[MOBILE_MEDIA_003] 播放地址为空")
	}
	if len(opts.DecryptKey) != 0 && len(opts.DecryptKey) != 16 {
		return nil, errors.New("[MOBILE_MEDIA_004] 解密密钥必须为 16 字节")
	}
	var local bool
	var err error
	if opts.DASH == nil && opts.SABR == nil {
		source, local, err = normalizeLocalSource(source)
		if err != nil {
			return nil, err
		}
	}
	if local {
		if len(opts.DecryptKey) != 0 {
			return nil, errors.New("[MOBILE_MEDIA_005] 不支持加密本地文件")
		}
		if _, err := validateHTTPHeaders(opts.Headers); err != nil {
			return nil, err
		}
		return openMobilePlayer(ctx, source, nil, vod, opts)
	}
	proxyURL, release, err := localProxy.registerOptions(ctx, source, opts, vod)
	if err != nil {
		return nil, err
	}
	return openMobilePlayer(ctx, proxyURL, release, vod, opts)
}

// openMobilePlayer 创建未就绪的原生视图；Android 挂载 Surface 后才异步准备媒体，不能在这里等待。
func openMobilePlayer(ctx context.Context, source string, release func(), vod bool, opts StreamOptions) (*Live, error) {
	mobileHost.Lock()
	w := mobileHost.window
	mobileHost.Unlock()
	if w == nil {
		if release != nil {
			release()
		}
		return nil, ErrNoSystemPlayer
	}
	p, err := mygo.NewPluginView(w, "videoplayer", mobilePlayerOptions(source))
	if err != nil {
		if release != nil {
			release()
		}
		return nil, fmt.Errorf("[MOBILE_MEDIA_006] 创建系统播放器失败：%w", err)
	}
	l := &Live{view: p, window: w, release: release, ready: make(chan struct{}), vod: vod,
		paused: true, speed: 1, volume: 1, muted: true, norm: opts.LoudnessNorm,
		wake: make(chan struct{}, 1), leveler: NewScalarLeveler(opts.Loudness), subtitleInput: subtitleLocation{url: source}}
	l.off = mygo.Native("videoplayer").On("state", func(data []byte) {
		var state mobileWireState
		if json.Unmarshal(data, &state) == nil && state.ID == p.ID {
			l.acceptState(state.value())
		}
	})
	go l.sendCommands()
	if err := ctx.Err(); err != nil {
		l.Close()
		return nil, err
	}
	w.Invalidate()
	log.Print("移动媒体：系统播放器已创建，等待画面挂载和真实就绪事件")
	return l, nil
}

// acceptState 接收宿主事件，首次就绪时按顺序应用加载期间保存的控制意图。
func (l *Live) acceptState(st videoplayer.State) {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return
	}
	first := st.Ready && !l.state.Ready
	newError := st.Error != "" && st.Error != l.state.Error
	l.state = st
	if st.Error != "" || st.Ready {
		l.readyOnce.Do(func() { close(l.ready) })
	}
	if first {
		volume := l.leveler.EffectiveVolume(l.volume, l.norm)
		if l.muted {
			volume = 0
		}
		for _, command := range mobileInitialCommands(volume, l.speed, l.pendingSeek, l.paused) {
			l.queueLocked(command.method, command.args)
		}
		l.pendingSeek = nil
	}
	if l.seeking && st.Ready && absDuration(st.Position-l.seekTarget) < 1500*time.Millisecond {
		l.seeking = false
	}
	if st.Ready && !l.paused && !l.seeking && (st.Ended && l.loop || l.musicEnd > l.musicStart && st.Position >= l.musicEnd) {
		l.seekTarget, l.seeking = l.musicStart, true
		l.queueLocked("seek", map[string]any{"ms": l.musicStart.Milliseconds()})
		l.startLocked()
	}
	l.mu.Unlock()
	if first {
		log.Print("移动媒体：系统播放器已就绪")
	}
	if newError {
		log.Printf("[MOBILE_MEDIA_007] 系统播放失败：%s", st.Error)
	}
	l.window.Invalidate()
}

// absDuration 返回时钟差的绝对值。
func absDuration(v time.Duration) time.Duration {
	if v < 0 {
		return -v
	}
	return v
}

// NativeView 返回可交给 ui.WebView 挂载的手机视图。
func (l *Live) NativeView() ui.NativeWebView { l.mu.Lock(); defer l.mu.Unlock(); return l.view }

// Ready 仅依据宿主状态判断真实就绪。
func (l *Live) Ready() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return !l.closed && l.state.Ready && l.state.Error == ""
}

// NativeSize 返回系统报告的真实画面尺寸，未就绪时为零。
func (l *Live) NativeSize() (int, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.state.Width, l.state.Height
}

// Player 保留桌面渲染接口，手机使用 NativeView。
func (l *Live) Player() *ui.VideoPlayer { return nil }

// Sync 由系统事件推动状态，手机不轮询解码器。
func (l *Live) Sync() {}

// Position 返回真实宿主时钟或尚未应用的跳转目标。
func (l *Live) Position() time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.pendingSeek != nil {
		return *l.pendingSeek
	}
	return l.state.Position
}

// Duration 返回点播时长，直播为零。
func (l *Live) Duration() time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.vod {
		return 0
	}
	return l.state.Duration
}

// Play 保存播放意图，并在已就绪时立即播放。
func (l *Live) Play() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.closed {
		l.paused = false
		if l.state.Ready {
			l.startLocked()
		}
	}
}

// Pause 保存暂停意图，避免加载完成后自动出声。
func (l *Live) Pause() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.closed {
		l.paused = true
		if l.state.Ready {
			l.queueLocked("pause", nil)
		}
	}
}

// SetSpeed 设置有效播放速度。
func (l *Live) SetSpeed(v float64) {
	if v <= 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.closed {
		l.speed = v
		if l.state.Ready {
			for _, command := range mobileSpeedCommands(v, l.paused) {
				l.queueLocked(command.method, command.args)
			}
		}
	}
}

// startLocked 按系统播放语义恢复播放与倍速，调用方持有 Live.mu。
func (l *Live) startLocked() {
	for _, command := range mobileStartCommands(l.speed) {
		l.queueLocked(command.method, command.args)
	}
}

// applyVolumeLocked 合并静音、用户音量与来源响度。
func (l *Live) applyVolumeLocked() {
	if l.closed {
		return
	}
	v := l.leveler.EffectiveVolume(l.volume, l.norm)
	if l.muted {
		v = 0
	}
	l.queueLocked("volume", map[string]any{"volume": v})
}

// SetMuted 设置静音并同步原生播放器。
func (l *Live) SetMuted(v bool) { l.mu.Lock(); defer l.mu.Unlock(); l.muted = v; l.applyVolumeLocked() }

// SetVolume 设置 0 到 1 范围内的音量。
func (l *Live) SetVolume(v float64) {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.volume = max(0, min(1, v))
	l.applyVolumeLocked()
}

// SetLoudnessNorm 设置响度归一化开关。
func (l *Live) SetLoudnessNorm(v bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.norm = v
	l.applyVolumeLocked()
}

// SetLoudnessMeta 更新来源响度元数据。
func (l *Live) SetLoudnessMeta(v LoudnessMeta) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.leveler.SetMeta(v)
	l.applyVolumeLocked()
}

// Seeking 返回尚未完成的跳转状态。
func (l *Live) Seeking() bool { l.mu.Lock(); defer l.mu.Unlock(); return l.seeking }

// Seek 将加载期间的跳转保留到真实就绪事件。
func (l *Live) Seek(at time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return
	}
	at = max(0, at)
	if l.state.Duration > 0 {
		at = min(at, l.state.Duration)
	}
	l.seekTarget, l.seeking = at, true
	if !l.state.Ready {
		l.pendingSeek = &at
	} else {
		l.queueLocked("seek", map[string]any{"ms": at.Milliseconds()})
	}
}

// Rewind 将媒体退回起点。
func (l *Live) Rewind() error { l.Seek(0); return nil }

// SetLoop 设置事件驱动的循环播放。
func (l *Live) SetLoop(v bool) { l.mu.Lock(); defer l.mu.Unlock(); l.loop = v }

// Frame 报告状态与结束，不向 Go 复制原生画面。
func (l *Live) Frame() (ui.VideoFrame, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return ui.VideoFrame{}, io.EOF
	}
	if l.state.Error != "" {
		return ui.VideoFrame{}, fmt.Errorf("[MOBILE_MEDIA_007] 系统播放失败：%s", l.state.Error)
	}
	if l.state.Ended && !l.loop {
		return ui.VideoFrame{}, io.EOF
	}
	return ui.VideoFrame{}, nil
}

// Next 保留既有播放错误检查接口。
func (l *Live) Next() (ui.VideoFrame, error) { return l.Frame() }

// WaitReady 等待真实宿主事件；手机主 UI 使用 NativeView 异步挂载，不在展示前调用它。
func (l *Live) WaitReady() (int, int, error) {
	<-l.ready
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return 0, 0, io.EOF
	}
	if l.state.Error != "" {
		return 0, 0, fmt.Errorf("[MOBILE_MEDIA_007] 系统播放失败：%s", l.state.Error)
	}
	return l.state.Width, l.state.Height, nil
}

// UntilEnd 返回点播的剩余时长。
func (l *Live) UntilEnd() time.Duration {
	d := l.Duration()
	if d <= 0 {
		return time.Hour
	}
	return max(0, d-l.Position())
}

// UsePixels 明确拒绝手机宿主不提供的像素读取。
func (l *Live) UsePixels() error {
	return errors.New("[MOBILE_MEDIA_008] 手机系统播放器不提供逐帧像素读取")
}

// Snapshot 明确拒绝尚未支持的移动截图。
func (l *Live) Snapshot() (*image.RGBA, error) {
	return nil, errors.New("[MOBILE_MEDIA_009] 当前移动播放器不支持视频截图")
}

// subtitleSource 让字幕继续使用正在播放的代理地址。
func (l *Live) subtitleSource() subtitleLocation {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.subtitleInput
}

// Close 幂等销毁宿主视图并释放代理，迟到事件不会重新启动它。
func (l *Live) Close() error {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return nil
	}
	l.closed = true
	release := l.release
	l.queueLocked("dispose", nil)
	l.release = nil
	l.readyOnce.Do(func() { close(l.ready) })
	l.mu.Unlock()
	mobileHost.Lock()
	delete(mobileHost.music, l)
	mobileHost.Unlock()
	l.off()
	if release != nil {
		release()
	}
	l.window.Invalidate()
	return nil
}
