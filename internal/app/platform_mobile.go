//go:build android || ios

package app

import (
	"douyin/internal/media"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// mobilePlatform 标识实际手机宿主，手机不设置桌面最小尺寸或更新安装程序。
const mobilePlatform = true

// bindMobileMedia 在窗口及其原生 UI 建立后绑定系统播放器。
func bindMobileMedia(w *mygo.Window) error { return media.SetMobileWindow(w) }

// mobileBackgroundMedia 挂载图文音乐所需的原生 Surface，界面背景覆盖这一个像素。
func mobileBackgroundMedia(c *ui.Context) {
	for _, view := range media.MobileBackgroundViews() {
		mobileVideoView(c.Key(view), view).Absolute().Top(0).Left(0).Size(1, 1).ZIndex(-4)
	}
}
