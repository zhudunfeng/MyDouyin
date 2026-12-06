//go:build android || ios

package media

import (
	"context"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/videoplayer"
)

// mobileWireState 对应固定 mygo 宿主的 videoplayer 状态事件。
type mobileWireState struct {
	ID         int     `json:"id"`         // 宿主视图 ID。
	Ready      bool    `json:"ready"`      // 系统媒体已准备。
	Playing    bool    `json:"playing"`    // 系统正在播放。
	Ended      bool    `json:"ended"`      // 系统已播放到结尾。
	PositionMS float64 `json:"positionMs"` // 当前时间，毫秒。
	DurationMS float64 `json:"durationMs"` // 总时长，毫秒。
	Width      int     `json:"width"`      // 实际画面宽度。
	Height     int     `json:"height"`     // 实际画面高度。
	Error      string  `json:"error"`      // 实际宿主错误。
}

// value 将宿主毫秒时间转换为 Go 时间。
func (s mobileWireState) value() videoplayer.State {
	return videoplayer.State{Ready: s.Ready, Playing: s.Playing, Ended: s.Ended,
		Position: time.Duration(s.PositionMS * float64(time.Millisecond)), Duration: time.Duration(s.DurationMS * float64(time.Millisecond)),
		Width: s.Width, Height: s.Height, Error: s.Error}
}

// queueLocked 追加控制命令，调用者持有 Live.mu，所有命令由同一 goroutine 顺序发送。
func (l *Live) queueLocked(method string, args map[string]any) {
	l.commands = append(l.commands, mobileCommand{method, args})
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

// sendCommands 在 UI 线程外逐条等待宿主回复，dispose 完成后才销毁视图。
func (l *Live) sendCommands() {
	for range l.wake {
		for {
			l.mu.Lock()
			if len(l.commands) == 0 {
				l.mu.Unlock()
				break
			}
			command := l.commands[0]
			l.commands = l.commands[1:]
			id := l.view.ID
			l.mu.Unlock()
			if command.args == nil {
				command.args = map[string]any{}
			}
			command.args["id"] = id
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			err := mygo.Native("videoplayer").Call(ctx, command.method, command.args, nil)
			cancel()
			if command.method == "dispose" {
				l.view.Destroy()
				return
			}
			if err != nil {
				l.mu.Lock()
				state := l.state
				l.mu.Unlock()
				state.Error = "[MOBILE_MEDIA_014] 系统播放控制失败：" + err.Error()
				l.acceptState(state)
			}
		}
	}
}
