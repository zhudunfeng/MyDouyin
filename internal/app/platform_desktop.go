//go:build !android && !ios

package app

import (
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// mobilePlatform 在桌面保留原有窗口及更新行为。
const mobilePlatform = false

// bindMobileMedia 桌面媒体后端不需要移动宿主。
func bindMobileMedia(*mygo.Window) error { return nil }

// mobileBackgroundMedia 桌面音乐直接使用系统音频播放，无需挂载视图。
func mobileBackgroundMedia(*ui.Context) {}
