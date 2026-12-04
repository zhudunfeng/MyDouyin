package core

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"

	"douyin/internal/huangguo"
)

// Settings are the TV's own (GET/PUT /api/v1/settings).
type Settings struct {
	Theme             string           `json:"theme"` // dark oled
	ProxyURL          string           `json:"proxyUrl"`
	SkipLive          bool             `json:"skipLive"`
	AutoNext          bool             `json:"autoNext"`
	Danmaku           bool             `json:"danmaku"`
	DanmakuDensity    float64          `json:"danmakuDensity"` // 0..1 share of comments shown
	DanmakuSize       float64          `json:"danmakuSize"`    // scale, 1 standard
	DanmakuOpacity    float64          `json:"danmakuOpacity"`
	DanmakuArea       float64          `json:"danmakuArea"` // share of the screen's height from the top
	DanmakuBlock      []string         `json:"danmakuBlock"`
	Subtitles         bool             `json:"subtitles"`
	SubtitleBilingual bool             `json:"subtitleBilingual"`
	SubtitleSize      float64          `json:"subtitleSize"`
	OLEDBlack         bool             `json:"oledBlack"` // pure black instead of the blurred ambience beside 9:16
	SkipIntroOutro    bool             `json:"skipIntroOutro"`
	TikTokRegion      string           `json:"tiktokRegion"`
	DefaultMode       Mode             `json:"defaultMode"`
	HuangguoBaseURL   string           `json:"huangguoBaseUrl"` // 黄果当前手动选择的访问链路。
	HuangguoRoutes    []huangguo.Route `json:"huangguoRoutes"`  // 黄果可在设置页维护的备用入口。
}

var defaultSettings = Settings{
	Theme: "dark", AutoNext: true, Danmaku: true, DanmakuDensity: 1, DanmakuSize: 1,
	DanmakuOpacity: 0.85, DanmakuArea: 0.35, Subtitles: true, SubtitleBilingual: true,
	SubtitleSize: 1, SkipIntroOutro: true, DefaultMode: ModeTVBox, TikTokRegion: "US",
	HuangguoRoutes: huangguo.DefaultRoutes(),
}

// settingsStore keeps Settings in a file, written whole on each change.
type settingsStore struct {
	path string
	mu   sync.Mutex
	s    Settings
}

func openSettings(path string) *settingsStore {
	st := &settingsStore{path: path, s: defaultSettings}
	// 个性化 JSON 不得复用并改写进程级默认线路切片。
	st.s.HuangguoRoutes = append([]huangguo.Route(nil), defaultSettings.HuangguoRoutes...)
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, &st.s) // a damaged file leaves the defaults
	}
	if st.s.TikTokRegion == "" { // saved empty before it had a default
		st.s.TikTokRegion = defaultSettings.TikTokRegion
	}
	return st
}

func (st *settingsStore) Get() Settings {
	st.mu.Lock()
	defer st.mu.Unlock()
	s := st.s
	s.DanmakuBlock = append([]string(nil), s.DanmakuBlock...)
	s.HuangguoRoutes = append([]huangguo.Route(nil), s.HuangguoRoutes...)
	return s
}

// Patch applies the fields patch names over the current settings, saves,
// and returns the old and new.
func (st *settingsStore) Patch(patch []byte) (old, cur Settings, err error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	old = st.s
	next := st.s
	// JSON 解码可能复用切片底层数组，先复制以保证非法线路不会污染原配置。
	next.HuangguoRoutes = append([]huangguo.Route(nil), st.s.HuangguoRoutes...)
	if err := json.Unmarshal(patch, &next); err != nil {
		return old, old, errBadRequest("设置格式不对：" + err.Error())
	}
	if next.DefaultMode != "" {
		if _, ok := parseMode(string(next.DefaultMode)); !ok {
			return old, old, errBadRequest("未知模式：" + string(next.DefaultMode))
		}
	}
	// 使用解析器的同一边界校验线路，失败时保留原设置与当前播放器。
	if next.HuangguoBaseURL != "" || next.HuangguoRoutes != nil {
		validator, err := huangguo.New(huangguo.Config{BaseURL: next.HuangguoBaseURL, Routes: next.HuangguoRoutes})
		if err != nil {
			return old, old, &Error{Status: 400, Code: "huangguo_routes_invalid", Message: "黄果线路配置无效：" + err.Error(), Action: ActionNone}
		}
		next.HuangguoBaseURL, next.HuangguoRoutes = validator.CurrentURL(), validator.Routes()
	}
	if err := st.write(next); err != nil {
		return old, old, err
	}
	st.s = next
	return old, next, nil
}

func (st *settingsStore) write(s Settings) error {
	if st.path == "" {
		return nil
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(st.path, b)
}

func writeFileAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return errors.Join(err, os.Remove(tmp))
	}
	return nil
}
