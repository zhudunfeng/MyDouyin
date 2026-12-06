//go:build android || ios

package media

import (
	"context"
	"time"
)

// Music 复用系统播放器播放图文背景音乐，视图由主 UI 在底层挂载。
type Music struct {
	l *Live // 音乐播放及代理路由的唯一所有者。
}

// OpenMusic 打开音乐片段，加载完成后按图文播放器状态播放或暂停。
func OpenMusic(ctx context.Context, source string, opts StreamOptions, start, end time.Duration) (*Music, error) {
	l, err := openStreamOptions(ctx, source, opts, true)
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	l.loop = true
	l.musicStart, l.musicEnd = max(0, start), end
	l.mu.Unlock()
	if start > 0 {
		l.Seek(start)
	}
	mobileHost.Lock()
	mobileHost.music[l] = struct{}{}
	mobileHost.Unlock()
	l.window.Invalidate()
	return &Music{l: l}, nil
}

// Play 播放音乐。
func (m *Music) Play() { m.l.Play() }

// Pause 暂停音乐。
func (m *Music) Pause() { m.l.Pause() }

// SetMuted 设置音乐静音。
func (m *Music) SetMuted(v bool) { m.l.SetMuted(v) }

// SetVolume 设置音乐音量。
func (m *Music) SetVolume(v float64) { m.l.SetVolume(v) }

// SetLoudnessNorm 设置音乐响度归一化。
func (m *Music) SetLoudnessNorm(v bool) { m.l.SetLoudnessNorm(v) }

// Position 返回音乐时钟。
func (m *Music) Position() time.Duration { return m.l.Position() }

// Duration 返回音乐时长。
func (m *Music) Duration() time.Duration { return m.l.Duration() }

// Playing 返回真实播放状态。
func (m *Music) Playing() bool {
	m.l.mu.Lock()
	defer m.l.mu.Unlock()
	return !m.l.closed && !m.l.paused && m.l.state.Playing
}

// Err 返回宿主异步播放错误。
func (m *Music) Err() error { _, err := m.l.Frame(); return err }

// Close 释放音乐及背景视图。
func (m *Music) Close() { m.l.Close() }
