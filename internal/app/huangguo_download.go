package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"douyin/internal/hg"
	"douyin/internal/huangguo"
	"douyin/internal/hub"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// huangguoEpisodeDownloader 是黄果客户端提供的可选下载能力。
type huangguoEpisodeDownloader interface {
	DownloadEpisode(context.Context, string, string, func(done, total int64)) error
}

// huangguoEpisodeFFmpegDownloader 是下载完成后使用本地程序封装 MP4 的可选能力。
type huangguoEpisodeFFmpegDownloader interface {
	// DownloadEpisodeWithFFmpeg 下载解密后的本地流，并用指定程序执行无转码封装。
	DownloadEpisodeWithFFmpeg(context.Context, string, string, string, func(done, total int64)) error
}

// huangguoDownloadTask 保存一个剧集下载任务的 UI 状态。
type huangguoDownloadTask struct {
	cancel   context.CancelFunc // 取消当前剧集下载。
	current  int                // 当前分集序号。
	total    int                // 分集总数。
	done     int64              // 当前 HLS 已完成分片数。
	segments int64              // 当前 HLS 分片总数。
}

// huangguoDefaultSaveDir 返回黄果默认视频目录，不在初始化时创建目录。
func huangguoDefaultSaveDir() string {
	if dir, err := downloadsDir(); err == nil && strings.TrimSpace(dir) != "" {
		return filepath.Join(dir, "MyDouyin-Huangguo")
	}
	return filepath.Join(huangguoRuntimeDir(), "videos")
}

// huangguoSaveDirectory 返回用户配置目录，空配置回退到默认目录。
func (a *app) huangguoSaveDirectory() string {
	if dir := strings.TrimSpace(a.huangguoSaveDir); dir != "" {
		return filepath.Clean(dir)
	}
	return huangguoDefaultSaveDir()
}

// huangguoSafeName 清理剧集和分集标题，避免目录穿越或非法文件名。
func huangguoSafeName(raw, fallback string) string {
	name := strings.Map(func(r rune) rune {
		if r < ' ' || strings.ContainsRune(`/\\:*?"<>|`, r) {
			return '_'
		}
		return r
	}, strings.TrimSpace(raw))
	name = strings.Trim(name, ". ")
	if name == "" {
		name = fallback
	}
	if runes := []rune(name); len(runes) > 96 {
		name = string(runes[:96])
	}
	return name
}

// huangguoEpisodeNumber 返回稳定的 1-based 分集序号。
func huangguoEpisodeNumber(ep hg.Episode, fallback int) int {
	if ep.Index > 0 {
		return ep.Index
	}
	if parts := strings.Split(ep.ID, ":"); len(parts) > 1 {
		if n, err := strconv.Atoi(parts[len(parts)-1]); err == nil && n > 0 {
			return n
		}
	}
	if fallback > 0 {
		return fallback
	}
	return 1
}

// huangguoSeriesDir 返回一个剧集的本地保存目录。
func huangguoSeriesDir(root string, series hg.Series) string {
	name := huangguoSafeName(series.Title, "黄果剧集")
	if id := huangguoSafeName(series.ID, "series"); id != "series" {
		name += "-" + id
	}
	return filepath.Join(root, name)
}

// huangguoEpisodePath 返回一个分集的本地视频路径。
func huangguoEpisodePath(root string, series hg.Series, ep hg.Episode, fallback int) string {
	n := huangguoEpisodeNumber(ep, fallback)
	title := huangguoSafeName(ep.Title, fmt.Sprintf("第%d集", n))
	return filepath.Join(huangguoSeriesDir(root, series), fmt.Sprintf("第%03d集-%s.mp4", n, title))
}

// huangguoEpisodeCached 判断配置缓存目录中是否存在完整分集文件。
func (a *app) huangguoEpisodeCached(series hg.Series, ep hg.Episode, fallback int) (string, bool) {
	path := huangguoEpisodePath(a.huangguoSaveDirectory(), series, ep, fallback)
	st, err := os.Stat(path)
	return path, err == nil && !st.IsDir() && st.Size() > 0
}

// huangguoCanDownload 判断当前黄果服务是否提供 UAV HLS 下载能力。
func (a *app) huangguoCanDownload(h *hgApp) bool {
	return h != nil && h.hubSource() == hub.Huangguo && h.svc != nil && func() bool {
		_, ok := h.svc.(huangguoEpisodeDownloader)
		return ok
	}()
}

// huangguoDownloadKey 生成按目标目录隔离的剧集下载任务键。
func huangguoDownloadKey(series hg.Series, root string) string {
	return series.ID + "\x00" + filepath.Clean(root)
}

// huangguoStartSeriesDownload 启动缓存或另存的整剧下载任务。
func (a *app) huangguoStartSeriesDownload(series hg.Series, episodes []hg.Episode, root, label string) {
	h := a.hg
	if h == nil || !a.huangguoCanDownload(h) || len(episodes) == 0 {
		a.toast = "HG_DOWNLOAD_UNSUPPORTED：当前黄果服务不支持视频下载"
		return
	}
	root = strings.TrimSpace(root)
	if root == "" {
		a.toast = "黄果视频保存目录为空"
		return
	}
	key := huangguoDownloadKey(series, root)
	if a.huangguoDownloads == nil {
		a.huangguoDownloads = map[string]*huangguoDownloadTask{}
	}
	if _, exists := a.huangguoDownloads[key]; exists {
		a.toast = "该剧集正在下载"
		return
	}
	downloader := h.svc.(huangguoEpisodeDownloader)
	download := downloader.DownloadEpisode
	// 固定本次任务的封装配置，后续设置编辑不能改变正在下载的分集。
	ffmpegPath := strings.TrimSpace(a.huangguoFFmpegPath)
	if ffmpegPath != "" {
		ffmpegDownloader, ok := h.svc.(huangguoEpisodeFFmpegDownloader)
		if !ok {
			a.toast = "HG_DOWNLOAD_FFMPEG_CAPABILITY：当前黄果服务不支持 FFmpeg MP4 封装"
			log.Printf("黄果 HG_DOWNLOAD_FFMPEG_CAPABILITY：当前服务缺少本地 MP4 封装能力")
			return
		}
		download = func(ctx context.Context, episodeID, dst string, progress func(done, total int64)) error {
			return ffmpegDownloader.DownloadEpisodeWithFFmpeg(ctx, episodeID, dst, ffmpegPath, progress)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	task := &huangguoDownloadTask{cancel: cancel, total: len(episodes)}
	a.huangguoDownloads[key] = task
	toastID := "huangguo-download:" + key
	a.saveToasts = append(a.saveToasts, ui.Toast{ID: toastID, Title: "黄果" + label + "：准备下载", Timeout: -1})
	log.Printf("黄果 HG_DOWNLOAD_START：剧集=%s，分集=%d，类型=%s，FFmpeg封装=%t", series.ID, len(episodes), label, ffmpegPath != "")

	go func() {
		var taskErr error
		for i, ep := range episodes {
			if err := ctx.Err(); err != nil {
				taskErr = err
				break
			}
			dst := huangguoEpisodePath(root, series, ep, i+1)
			if st, err := os.Stat(dst); err == nil && !st.IsDir() && st.Size() > 0 {
				a.post(func() {
					task.current, task.done, task.segments = i+1, 1, 1
					a.saveToasts = append(a.saveToasts, ui.Toast{ID: toastID, Title: fmt.Sprintf("黄果%s：第%d/%d集已存在", label, i+1, len(episodes)), Timeout: -1})
				})
				continue
			}
			a.post(func() {
				task.current, task.done, task.segments = i+1, 0, 0
				a.saveToasts = append(a.saveToasts, ui.Toast{ID: toastID, Title: fmt.Sprintf("黄果%s：第%d/%d集准备下载", label, i+1, len(episodes)), Timeout: -1})
			})
			err := download(ctx, ep.ID, dst, func(done, total int64) {
				a.post(func() {
					task.current, task.done, task.segments = i+1, done, total
					if total > 0 {
						a.saveToasts = append(a.saveToasts, ui.Toast{ID: toastID, Title: fmt.Sprintf("黄果%s：第%d/%d集 分片%d/%d", label, i+1, len(episodes), done, total), Timeout: -1})
					}
				})
			})
			if err != nil {
				taskErr = err
				break
			}
		}
		a.post(func() {
			delete(a.huangguoDownloads, key)
			if taskErr != nil {
				if errors.Is(taskErr, context.Canceled) {
					log.Printf("黄果 HG_DOWNLOAD_CANCEL：剧集=%s", series.ID)
					return
				}
				safe := huangguo.SanitizeError(taskErr)
				log.Printf("黄果 HG_DOWNLOAD_FAIL：剧集=%s，错误=%v", series.ID, safe)
				a.saveToasts = append(a.saveToasts, ui.Toast{ID: toastID, Title: "黄果下载失败：" + safe.Error()})
				return
			}
			log.Printf("黄果 HG_DOWNLOAD_SERIES_DONE：剧集=%s，分集=%d", series.ID, len(episodes))
			a.saveToasts = append(a.saveToasts, ui.Toast{ID: toastID, Title: fmt.Sprintf("黄果%s完成：%s", label, huangguoSafeName(series.Title, "剧集"))})
		})
	}()
}

// huangguoChooseSeriesDir 选择目标目录后另存整部黄果剧集。
func (a *app) huangguoChooseSeriesDir(series hg.Series, episodes []hg.Episode) {
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Parent: a.win, Title: "选择黄果剧集保存目录", DefaultPath: a.huangguoSaveDirectory(), Directory: true, CreateDirectories: true})
		if err != nil || len(paths) == 0 || strings.TrimSpace(paths[0]) == "" {
			return
		}
		a.post(func() { a.huangguoStartSeriesDownload(series, episodes, paths[0], "另存") })
	}()
}

// huangguoPickSaveDir 选择并持久化黄果缓存目录。
func (a *app) huangguoPickSaveDir() {
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Parent: a.win, Title: "选择黄果视频缓存目录", DefaultPath: a.huangguoSaveDirectory(), Directory: true, CreateDirectories: true})
		if err != nil || len(paths) == 0 || strings.TrimSpace(paths[0]) == "" {
			return
		}
		a.post(func() {
			a.huangguoSaveDir = filepath.Clean(paths[0])
			a.saveSettings()
			a.toast = "黄果视频缓存目录已更新"
			log.Printf("黄果 HG_DOWNLOAD_DIR：已设置缓存目录 %s", a.huangguoSaveDir)
		})
	}()
}

// huangguoPickFFmpeg 选择本地封装程序并立即保存，不增加二次确认。
func (a *app) huangguoPickFFmpeg() {
	defaultPath := strings.TrimSpace(a.huangguoFFmpegPath)
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Parent: a.win, Title: "选择 FFmpeg 可执行文件", DefaultPath: defaultPath})
		if err != nil || len(paths) == 0 || strings.TrimSpace(paths[0]) == "" {
			return
		}
		a.post(func() {
			a.huangguoFFmpegPath = filepath.Clean(paths[0])
			a.saveSettings()
			a.toast = "黄果 FFmpeg MP4 封装程序已更新"
			log.Printf("黄果 HG_DOWNLOAD_FFMPEG_CONFIG：已选择本地 MP4 封装程序")
		})
	}()
}

// huangguoCancelDownloads 关闭应用时取消所有黄果下载并清理任务状态。
func (a *app) huangguoCancelDownloads() {
	for key, task := range a.huangguoDownloads {
		if task != nil && task.cancel != nil {
			task.cancel()
		}
		delete(a.huangguoDownloads, key)
	}
}

// huangguoCachedPlayback 返回本地缓存分集，失败时由调用方回退在线解析。
func (a *app) huangguoCachedPlayback(h *hgApp, series hg.Series, ep hg.Episode) (hg.Playback, bool) {
	if h == nil || h.hubSource() != hub.Huangguo {
		return hg.Playback{}, false
	}
	path, ok := a.huangguoEpisodeCached(series, ep, ep.Index)
	if !ok {
		return hg.Playback{}, false
	}
	log.Printf("黄果 HG_CACHE_HIT：分集=%s，文件=%s", ep.ID, filepath.Base(path))
	return hg.Playback{EpisodeID: ep.ID, VideoID: "local-cache", Streams: []hg.Stream{{Definition: "本地缓存", Quality: "local", URL: path}}}, true
}

// huangguoTaskLabel 返回下载任务当前的短状态，供详情页按钮显示。
func (a *app) huangguoTaskLabel(series hg.Series, root string) string {
	if task := a.huangguoDownloads[huangguoDownloadKey(series, root)]; task != nil {
		if task.total > 0 && task.current > 0 {
			return fmt.Sprintf("下载中 %d/%d", task.current, task.total)
		}
		return "下载中…"
	}
	return ""
}

// huangguoDownloadStatusText 返回设置页当前缓存目录和活动任务数量。
func (a *app) huangguoDownloadStatusText() string {
	if len(a.huangguoDownloads) == 0 {
		return a.huangguoSaveDirectory()
	}
	return fmt.Sprintf("%s（进行中 %d 项）", a.huangguoSaveDirectory(), len(a.huangguoDownloads))
}

// huangguoEnsureDownloadDir 校验配置目录，供打开目录按钮使用。
func (a *app) huangguoEnsureDownloadDir() error {
	dir := a.huangguoSaveDirectory()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return mygo.Shell.OpenPath(dir)
}

// huangguoDownloadIsActive 判断剧集是否有活动任务。
func (a *app) huangguoDownloadIsActive(series hg.Series, root string) bool {
	_, ok := a.huangguoDownloads[huangguoDownloadKey(series, root)]
	return ok
}
