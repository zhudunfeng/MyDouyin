package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"douyin/internal/jmcomic"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// jmDownloadState 表示唯一整本任务的可观察生命周期。
type jmDownloadState uint8

const (
	jmDownloadRunning   jmDownloadState = iota // 正在读取章节和保存正文。
	jmDownloadCanceling                        // 已请求取消，等待当前任务退出。
	jmDownloadSucceeded                        // 整本图片均已保存。
	jmDownloadFailed                           // 失败后可从完整页继续。
	jmDownloadCanceled                         // 已取消，完整页仍保留。
)

// jmDownloadTask 由主线程持有，后台任务通过 post 提交进度副本。
type jmDownloadTask struct {
	album    jmcomic.Album            // 启动时复制的作品和章节目录。
	root     string                   // 启动时固定的目标根目录。
	dir      string                   // 下载器返回的实际作品目录。
	state    jmDownloadState          // 当前任务状态。
	progress jmcomic.DownloadProgress // 最近完成的章节与页进度。
	err      string                   // 可展示的独立错误码和中文说明。
	cancel   context.CancelFunc       // 取消当前任务，不影响阅读请求。
}

// jmDefaultDownloadDir 返回独立漫画目录，未下载前不创建任何文件。
func jmDefaultDownloadDir() string {
	if dir, err := downloadsDir(); err == nil && strings.TrimSpace(dir) != "" {
		return filepath.Join(dir, "MyDouyin-JMComic")
	}
	if dir, err := os.UserConfigDir(); err == nil && dir != "" {
		return filepath.Join(dir, "Douyin", "JMComic")
	}
	return filepath.Join(os.TempDir(), "MyDouyin-JMComic")
}

// jmDownloadDirectory 对缺失的旧配置使用系统默认漫画目录。
func (a *app) jmDownloadDirectory() string {
	if dir := strings.TrimSpace(a.jmSaveDir); dir != "" {
		return filepath.Clean(dir)
	}
	return jmDefaultDownloadDir()
}

// jmDownloadActive 判断唯一任务是否尚未退出，取消中也不能启动另一本。
func (a *app) jmDownloadActive() bool {
	return a.jmDownload != nil && (a.jmDownload.state == jmDownloadRunning || a.jmDownload.state == jmDownloadCanceling)
}

// jmDownloadMessage 保留已知漫画错误码，未知底层错误不暴露请求地址。
func jmDownloadMessage(err error) string {
	var known *jmcomic.Error
	if errors.As(err, &known) {
		return known.Error()
	}
	return "[JM_DOWNLOAD_FAILURE] 整本下载失败，请检查线路和保存目录后重试"
}

// jmStartDownloadAt 固定本次目录及独立线路会话，前台切页不会取消后台任务。
func (a *app) jmStartDownloadAt(album jmcomic.Album, root string) {
	if a.jmDownloadActive() {
		a.toast = "[JM_DOWNLOAD_BUSY] 已有整本漫画正在下载，请完成或取消后再下载"
		return
	}
	h := a.ensureJM()
	if h.svc == nil {
		a.toast = "[JM_DOWNLOAD_NOT_READY] 漫画服务尚未就绪，请先修复线路配置"
		return
	}
	factory := a.newJMService
	if factory == nil {
		factory = func(cfg jmcomic.Config) (jmcomic.Service, error) { return jmcomic.New(cfg) }
	}
	// 每次启动含重试都复制当前已应用线路；正在运行的下载不共享可变前台 Service。
	svc, err := factory(h.svc.Configuration())
	if err != nil {
		a.toast = jmDownloadMessage(err)
		return
	}
	album.Chapters = slices.Clone(album.Chapters)
	ctx, cancel := context.WithCancel(context.Background())
	task := &jmDownloadTask{album: album, root: root, state: jmDownloadRunning, cancel: cancel, progress: jmcomic.DownloadProgress{Chapters: len(album.Chapters)}}
	a.jmDownload = task
	log.Printf("JMComic JM_DOWNLOAD_START：作品=%s，章节=%d", album.ID, len(album.Chapters))
	go func() {
		defer cancel()
		latest := jmcomic.DownloadProgress{Chapters: len(album.Chapters)}
		dir, err := jmcomic.DownloadAlbum(ctx, svc, album, root, func(p jmcomic.DownloadProgress) {
			latest = p
			a.post(func() {
				if a.jmDownload == task && task.state == jmDownloadRunning {
					task.progress = p
				}
			})
		})
		// 在释放上下文前固定任务结果，主线程可能稍后才处理完成回调。
		canceled := errors.Is(err, context.Canceled) || ctx.Err() != nil
		a.post(func() {
			if a.jmDownload != task {
				return
			}
			task.cancel, task.dir = nil, dir
			task.progress = latest
			if canceled {
				task.state = jmDownloadCanceled
				log.Printf("JMComic JM_DOWNLOAD_CANCELED：作品=%s，已保留完整图片", album.ID)
				return
			}
			if err != nil {
				task.state, task.err = jmDownloadFailed, jmDownloadMessage(err)
				log.Printf("JMComic JM_DOWNLOAD_FAILED：作品=%s，错误=%s", album.ID, task.err)
				return
			}
			task.state = jmDownloadSucceeded
			a.toast = "整本漫画已下载完成：" + album.Title
		})
	}()
}

// jmCancelDownload 只取消后台整本任务，保留当前已完成的正文文件。
func (a *app) jmCancelDownload() {
	if a.jmDownload == nil || a.jmDownload.state != jmDownloadRunning {
		return
	}
	a.jmDownload.state = jmDownloadCanceling
	a.jmDownload.cancel()
}

// jmShutdownDownload 在应用退出时取消任务并使所有迟到进度失去所有权。
func (a *app) jmShutdownDownload() {
	if task := a.jmDownload; task != nil && task.cancel != nil {
		task.cancel()
	}
	a.jmDownload = nil
}

// jmDownloadView 在漫画各页面显示同一后台任务，状态不会被前台导航覆盖。
func (a *app) jmDownloadView(c *ui.Context) {
	task := a.jmDownload
	if task == nil {
		return
	}
	ui.Column(c.Key("jm-download-status")).Padding(8, 24).Gap(5).Children(func() {
		ui.Row(c.Key("jm-download-controls")).Gap(10).Wrap().AlignItems(ui.Center).Children(func() {
			label := "正在下载整本"
			switch task.state {
			case jmDownloadCanceling:
				label = "正在取消下载"
			case jmDownloadSucceeded:
				label = "整本下载完成"
			case jmDownloadFailed:
				label = "整本下载失败"
			case jmDownloadCanceled:
				label = "下载已取消，完整图片已保留"
			}
			ui.Text(c, label).FontSize(13).FontWeight(600).TextColor(pal.text)
			ui.Text(c, task.album.Title).FontSize(13).TextColor(pal.muted)
			if task.state == jmDownloadRunning && ui.Button(c.Key("jm-download-cancel"), "取消下载").Clicked() {
				a.jmCancelDownload()
			}
			if task.state == jmDownloadFailed || task.state == jmDownloadCanceled {
				label := onOff(task.state == jmDownloadFailed, "重试下载", "继续下载")
				if ui.Button(c.Key("jm-download-retry"), label).Clicked() {
					a.jmStartDownloadAt(task.album, task.root)
				}
			}
			if task.state == jmDownloadSucceeded {
				if ui.Button(c.Key("jm-download-open"), "打开漫画目录").Clicked() {
					a.jmOpenDownloadDir(task.dir)
				}
			}
			if !a.jmDownloadActive() && ui.Button(c.Key("jm-download-dismiss"), "收起下载状态").Clicked() {
				a.jmDownload = nil
			}
		})
		p := task.progress
		ui.Text(c, fmt.Sprintf("第 %d / %d 章 · 本章第 %d / %d 页 · 共完成 %d 页，跳过已有 %d 页", p.Chapter, p.Chapters, p.Page, p.Pages, p.Done, p.Skipped)).FontSize(12).TextColor(pal.muted)
		ui.Text(c, "保存位置："+task.root).FontSize(11).TextColor(pal.faint)
		if task.err != "" {
			ui.Text(c, task.err).FontSize(12).TextColor(pal.accent)
		}
	})
}

// jmOpenDownloadSettings 展示独立漫画设置，并将已应用目录复制为编辑草稿。
func (a *app) jmOpenDownloadSettings() {
	a.jmSaveDirDraft = a.jmSaveDir
	a.openSettings(settingsJMComic)
}

// jmSaveDownloadDir 校验草稿并立即确认设置落盘，保存失败允许原地重试。
func (a *app) jmSaveDownloadDir() {
	dir := strings.TrimSpace(a.jmSaveDirDraft)
	if dir != "" {
		if !filepath.IsAbs(dir) {
			a.jmSaveDirErr = "[JM_DOWNLOAD_SETTINGS_PATH] 请填写完整目录路径，或留空使用系统默认目录"
			return
		}
		dir = filepath.Clean(dir)
		if st, err := os.Stat(dir); err == nil && !st.IsDir() {
			a.jmSaveDirErr = "[JM_DOWNLOAD_SETTINGS_DIRECTORY] 下载路径已经是文件，请选择目录"
			return
		}
	}
	a.jmSaveDir, a.jmSaveDirDraft = dir, dir
	if a.settingsFile != "" {
		if err := a.flushSettings(); err != nil {
			a.jmSaveDirErr = "[JM_DOWNLOAD_SETTINGS_WRITE] 下载目录已应用，但设置未保存，请检查配置目录后重新保存"
			log.Printf("JMComic JM_DOWNLOAD_SETTINGS_WRITE：默认目录保存失败")
			return
		}
	}
	a.jmSaveDirErr, a.toast = "", "漫画默认下载目录已保存"
	log.Printf("JMComic JM_DOWNLOAD_SETTINGS_SAVED：默认下载目录已保存")
}

// jmPickDownloadDir 使用系统目录选择器更新草稿并立即保存用户选择。
func (a *app) jmPickDownloadDir() {
	defaultPath, win := a.jmDownloadDirectory(), a.win
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Parent: win, Title: "选择漫画默认下载目录", DefaultPath: defaultPath, Directory: true, CreateDirectories: true})
		a.post(func() {
			if err != nil {
				a.jmSaveDirErr = "[JM_DOWNLOAD_DIRECTORY_DIALOG] 无法打开漫画目录选择器"
				return
			}
			if len(paths) == 0 || strings.TrimSpace(paths[0]) == "" {
				return
			}
			a.jmSaveDirDraft = paths[0]
			a.jmSaveDownloadDir()
		})
	}()
}

// jmOpenDownloadDir 打开实际保存位置，目录或系统打开失败分别呈现独立码。
func (a *app) jmOpenDownloadDir(dir string) {
	if err := os.MkdirAll(dir, 0755); err != nil {
		a.toast = "[JM_DOWNLOAD_DIRECTORY_CREATE] 无法创建漫画下载目录"
		return
	}
	if err := mygo.Shell.OpenPath(dir); err != nil {
		a.toast = "[JM_DOWNLOAD_DIRECTORY_OPEN] 无法打开漫画下载目录"
	}
}

// jmDownloadSettings 提供可编辑目录、系统目录选择及实际生效目录说明。
func (a *app) jmDownloadSettings(c *ui.Context) {
	ui.Column(c.Key("jm-download-settings")).Gap(12).Children(func() {
		ui.Text(c, "整本漫画下载").FontSize(16).FontWeight(600).TextColor(pal.text)
		ui.Text(c, "按漫画、章节和页码保存已还原 PNG。留空使用系统默认目录。修改目录只影响新下载，重试沿用原任务目录。").FontSize(12).TextColor(pal.muted)
		ui.TextInput(c.Key("jm-save-directory"), &a.jmSaveDirDraft).Bind(&a.jmSaveDirBox).Height(34).Placeholder(jmDefaultDownloadDir()).Label("JMComic 默认下载目录")
		ui.Row(c.Key("jm-save-directory-actions")).Gap(8).Wrap().Children(func() {
			if ui.Button(c.Key("jm-save-directory-save"), "保存下载目录").Clicked() {
				a.jmSaveDownloadDir()
			}
			if ui.Button(c.Key("jm-save-directory-pick"), "选择目录").Label("选择漫画下载目录").Clicked() {
				a.jmPickDownloadDir()
			}
			if ui.Button(c.Key("jm-save-directory-open"), "打开目录").Label("打开默认漫画下载目录").Clicked() {
				a.jmOpenDownloadDir(a.jmDownloadDirectory())
			}
		})
		ui.Text(c, "当前生效目录："+a.jmDownloadDirectory()).FontSize(12).TextColor(pal.faint)
		if a.jmSaveDirErr != "" {
			ui.Text(c, a.jmSaveDirErr).FontSize(12).TextColor(pal.accent)
		}
		ui.Text(c, "取消或失败会保留完整图片，再次下载将校验并跳过这些图片。每次只执行一个整本任务，切换页面后继续下载。").FontSize(12).TextColor(pal.muted)
	})
}
