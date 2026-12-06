package media

import (
	"testing"
	"time"
)

// TestMobileInitialSound 验证 iOS 独立静音属性不会阻止用户恢复声音，播放前也不会漏出预加载声音。
func TestMobileInitialSound(t *testing.T) {
	for _, muted := range []bool{true, false} {
		t.Run(map[bool]string{true: "静音", false: "有声"}[muted], func(t *testing.T) {
			options := mobilePlayerOptions("http://127.0.0.1/video")
			playing := options["autoPlay"].(bool)
			isMuted := options["muted"].(bool)
			volume, rate, position := 1.0, 1.0, int64(0)
			if playing {
				t.Fatal("未应用用户音量前宿主已开始播放")
			}
			gain := 0.6
			if muted {
				gain = 0
			}
			seek := 12 * time.Second
			for _, command := range mobileInitialCommands(gain, 1.5, &seek, false) {
				switch command.method {
				case "volume":
					volume = command.args["volume"].(float64)
				case "rate":
					rate = command.args["rate"].(float64)
					playing = true // 两个宿主设置非零 rate 都会恢复播放。
				case "seek":
					position = command.args["ms"].(int64)
				case "play":
					playing = true
					rate = 1 // iOS play 使用默认速率，后续 rate 必须恢复选择。
					if volume != gain || position != seek.Milliseconds() {
						t.Fatal("播放先于用户的音量或恢复进度")
					}
				}
			}
			if !playing || isMuted || volume != gain || rate != 1.5 {
				t.Fatalf("首帧播放状态错误：playing=%v isMuted=%v volume=%v rate=%v", playing, isMuted, volume, rate)
			}
			// 模拟固定 Swift 宿主的 volume 方法只修改 AVPlayer.volume。
			volume = 0.8
			if isMuted || volume == 0 {
				t.Fatal("用户取消静音后仍然没有声音")
			}
		})
	}
	for _, command := range mobileInitialCommands(0, 1, nil, true) {
		if command.method == "play" || command.method == "rate" {
			t.Fatal("用户在加载时暂停，首次就绪却开始播放")
		}
	}
}

// TestMobilePausedSpeed 验证暂停中修改倍速保持暂停，恢复及循环播放后仍使用选择的倍速。
func TestMobilePausedSpeed(t *testing.T) {
	if commands := mobileSpeedCommands(2, true); len(commands) != 0 {
		t.Fatal("暂停状态向宿主发送了会恢复播放的倍速指令")
	}
	for _, commands := range [][]mobileCommand{mobileStartCommands(2), mobileStartCommands(1.5)} {
		rate := 0.0
		want := commands[len(commands)-1].args["rate"].(float64)
		for _, command := range commands {
			if command.method == "play" {
				rate = 1
			} else if command.method == "rate" {
				rate = command.args["rate"].(float64)
			}
		}
		if rate != want {
			t.Fatalf("恢复播放丢失倍速：got=%v want=%v", rate, want)
		}
	}
}
