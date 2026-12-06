//go:build android || ios

package media

import (
	"context"
	"errors"
	"sync"
)

// WarmVideo 预先登记代理路由，打开时将唯一所有权交给原生播放器。
type WarmVideo struct {
	mu      sync.Mutex         // 保护异步预取与关闭。
	done    chan struct{}      // 预取完成通知。
	cancel  context.CancelFunc // 停止尚未完成的预取。
	url     string             // 已登记的回环播放地址。
	release func()             // 未转移前由预取对象释放路由。
	err     error              // 实际预取错误。
	closed  bool               // 预取已关闭。
	opened  bool               // 路由已经转移，不能再次打开。
	opts    StreamOptions      // 播放器所需响度配置。
}

// PreloadVideo 兼容短视频预加载入口。
func PreloadVideo(source string, headers map[string]string) *WarmVideo {
	return PreloadStream(context.Background(), source, StreamOptions{Headers: headers})
}

// PreloadStream 只预取媒体数据，不创建未展示的原生视图。
func PreloadStream(ctx context.Context, source string, opts StreamOptions) *WarmVideo {
	if source == "" {
		return nil
	}
	norm, local, err := normalizeLocalSource(source)
	if err != nil || local {
		return nil
	}
	wctx, cancel := context.WithCancel(ctx)
	w := &WarmVideo{done: make(chan struct{}), cancel: cancel, opts: opts}
	go func() {
		defer close(w.done)
		url, release, err := localProxy.registerOptions(wctx, norm, opts, true)
		w.mu.Lock()
		if w.closed {
			w.mu.Unlock()
			if release != nil {
				release()
			}
			return
		}
		w.url, w.release, w.err = url, release, err
		w.mu.Unlock()
	}()
	return w
}

// OpenContext 在预取结束后创建异步加载的移动播放器。
func (w *WarmVideo) OpenContext(ctx context.Context, _ bool) (*Live, error) {
	if w == nil {
		return nil, errors.New("[MOBILE_MEDIA_010] 预加载对象为空")
	}
	select {
	case <-w.done:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	w.mu.Lock()
	if w.closed || w.opened {
		w.mu.Unlock()
		return nil, errors.New("[MOBILE_MEDIA_011] 预加载已关闭或已使用")
	}
	if w.err != nil {
		err := w.err
		w.mu.Unlock()
		return nil, err
	}
	w.opened = true
	url, release, opts := w.url, w.release, w.opts
	w.release = nil
	w.mu.Unlock()
	return openMobilePlayer(ctx, url, release, true, opts)
}

// Close 幂等取消预取并释放尚未转移的代理路由。
func (w *WarmVideo) Close() {
	if w == nil {
		return
	}
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return
	}
	w.closed = true
	release := w.release
	w.release = nil
	w.mu.Unlock()
	w.cancel()
	if release != nil {
		release()
	}
}
