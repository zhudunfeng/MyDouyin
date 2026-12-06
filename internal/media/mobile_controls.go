package media

import "time"

// mobileCommand 将原生控制操作排成单一有序队列，避免首次加载与用户暂停互相超越。
type mobileCommand struct {
	method string         // 固定插件操作名。
	args   map[string]any // 本次操作参数，发送者添加唯一视图 ID。
}

// mobilePlayerOptions 禁止宿主自动播放，静音由就绪后的音量控制统一管理。
func mobilePlayerOptions(source string) map[string]any {
	// iOS 的 isMuted 与 volume 独立；创建时设为 true 后，volume 无法恢复声音。
	return map[string]any{"source": source, "muted": false, "autoPlay": false, "loop": false}
}

// mobileInitialCommands 在首次播放前应用音量、速度与恢复进度，防止加载期间的设置丢失。
func mobileInitialCommands(volume, speed float64, seek *time.Duration, paused bool) []mobileCommand {
	commands := []mobileCommand{{"volume", map[string]any{"volume": volume}}}
	if seek != nil {
		commands = append(commands, mobileCommand{"seek", map[string]any{"ms": seek.Milliseconds()}})
	}
	if paused {
		return append(commands, mobileCommand{method: "pause"})
	}
	return append(commands, mobileStartCommands(speed)...)
}

// mobileStartCommands 在播放后恢复倍速，避免 iOS 的 play 将 rate 重置为默认值。
func mobileStartCommands(speed float64) []mobileCommand {
	return []mobileCommand{{method: "play"}, {"rate", map[string]any{"rate": speed}}}
}

// mobileSpeedCommands 暂停时只保存倍速意图，避免系统 rate 设置隐式开始播放。
func mobileSpeedCommands(speed float64, paused bool) []mobileCommand {
	if paused {
		return nil
	}
	return []mobileCommand{{"rate", map[string]any{"rate": speed}}}
}
