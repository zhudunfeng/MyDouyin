package huangguo

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

// remuxHLSDownload 仅将已解密的本地 TS/fMP4 交给 FFmpeg，网络请求与密钥仍由 Go 客户端处理。
func remuxHLSDownload(ctx context.Context, executable, source string) (string, error) {
	input, err := os.Open(source)
	if err != nil {
		return "", failure("HG_DOWNLOAD_FFMPEG_INPUT", "读取 FFmpeg 封装输入失败")
	}
	var header [8]byte
	_, readErr := io.ReadFull(input, header[:])
	_ = input.Close()
	if readErr != nil && readErr != io.EOF && readErr != io.ErrUnexpectedEOF {
		return "", failure("HG_DOWNLOAD_FFMPEG_INPUT", "读取 FFmpeg 封装输入失败")
	}
	// MAP 也可能初始化 MPEG-TS，按实际 MP4 盒标识选择格式，避免短 TS 被自动误识别。
	inputFormat := "mpegts"
	switch string(header[4:]) {
	case "ftyp", "styp", "moov":
		inputFormat = "mov"
	}
	file, err := os.CreateTemp(filepath.Dir(source), ".huangguo-remux-*")
	if err != nil {
		return "", failure("HG_DOWNLOAD_FFMPEG_TEMP", "创建 FFmpeg 封装临时文件失败")
	}
	output := file.Name()
	if err := file.Close(); err != nil {
		_ = os.Remove(output)
		return "", failure("HG_DOWNLOAD_FFMPEG_TEMP", "关闭 FFmpeg 封装临时文件失败")
	}
	completed := false
	defer func() {
		if !completed {
			_ = os.Remove(output)
		}
	}()
	// 通过参数数组启动，不使用 shell；仅允许明确的本地媒体格式，避免输入被当作远程列表。
	cmd := exec.CommandContext(ctx, executable, "-nostdin", "-hide_banner", "-loglevel", "error", "-y",
		"-protocol_whitelist", "file", "-f", inputFormat, "-i", source,
		"-map", "0:v?", "-map", "0:a?", "-c", "copy", "-movflags", "+faststart", "-f", "mp4", output)
	cmd.WaitDelay = 5 * time.Second
	hideDownloadCommand(cmd)
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", failure("HG_DOWNLOAD_FFMPEG_RUN", "FFmpeg 视频封装失败，请检查程序及视频格式")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	info, err := os.Stat(output)
	if err != nil || info.Size() == 0 {
		return "", failure("HG_DOWNLOAD_FFMPEG_OUTPUT", "FFmpeg 没有生成完整视频文件")
	}
	completed = true
	return output, nil
}
