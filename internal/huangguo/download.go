package huangguo

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	maxDownloadPlaylistBytes = 4 << 20
	maxDownloadResourceBytes = 512 << 20
	maxDownloadPlaylistDepth = 4
)

// hlsRange 描述 HLS 分片中的可选字节范围。
type hlsRange struct {
	length int64 // 字节范围长度。
	offset int64 // 字节范围起始位置。
	set    bool  // 是否存在字节范围。
}

// hlsSegment 是一个已经解析并校验过来源的 HLS 分片。
type hlsSegment struct {
	url        *url.URL       // 分片公网地址。
	byteRange  hlsRange       // 分片字节范围。
	encryption *hlsEncryption // 声明时固定的 AES 密钥地址与分片 IV。
}

// hlsPlaylist 保存媒体播放列表所需的初始化片段和普通分片。
type hlsPlaylist struct {
	variant  bool         // 是否为主播放列表。
	variants []hlsVariant // 主列表中的媒体变体。
	init     *hlsSegment  // fMP4 初始化片段。
	segments []hlsSegment // 媒体分片。
	end      bool         // 是否有 EXT-X-ENDLIST。
}

// hlsVariant 是主播放列表中的一个媒体变体。
type hlsVariant struct {
	url       *url.URL // 变体媒体播放列表地址。
	bandwidth int64    // 变体声明带宽。
	area      int64    // 变体声明分辨率面积。
}

// hlsDownloadSource 是下载任务选中的媒体播放列表。
type hlsDownloadSource struct {
	playlist *hlsPlaylist // 最终媒体播放列表。
}

// DownloadEpisode 使用 UAV 解析得到的公开 HLS 源，将一个分集原子写入本地。
// dst 必须是最终文件路径，函数会先写入 runtime 临时文件并在完成后发布。
func (c *Client) DownloadEpisode(ctx context.Context, episodeID, dst string, progress func(done, total int64)) error {
	return c.downloadEpisode(ctx, episodeID, dst, "", progress)
}

// DownloadEpisodeWithFFmpeg 下载并解密分集后，使用用户配置的 FFmpeg 将本地流封装为 MP4。
func (c *Client) DownloadEpisodeWithFFmpeg(ctx context.Context, episodeID, dst, ffmpegPath string, progress func(done, total int64)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ffmpegPath = strings.TrimSpace(ffmpegPath)
	if ffmpegPath != "" {
		// 任务开始即检查配置，避免下载完整分集后才发现程序路径无效。
		binary, err := exec.LookPath(ffmpegPath)
		if err != nil {
			return failure("HG_DOWNLOAD_FFMPEG_PATH", "找不到配置的 FFmpeg，请检查可执行文件路径")
		}
		ffmpegPath = binary
	}
	return c.downloadEpisode(ctx, episodeID, dst, ffmpegPath, progress)
}

// downloadEpisode 统一原生下载与可选本地封装的凭据、进度及原子发布生命周期。
func (c *Client) downloadEpisode(ctx context.Context, episodeID, dst, ffmpegPath string, progress func(done, total int64)) error {
	if strings.TrimSpace(episodeID) == "" {
		return failure("HG_DOWNLOAD_EPISODE", "分集标识为空")
	}
	if strings.TrimSpace(dst) == "" || strings.HasSuffix(dst, string(os.PathSeparator)) {
		return failure("HG_DOWNLOAD_DEST", "下载目标文件无效")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	pb, err := c.ResolvePlayback(ctx, episodeID)
	if err != nil {
		return err
	}
	streamURL := ""
	for _, stream := range pb.Streams {
		if stream.HLS && strings.TrimSpace(stream.URL) != "" {
			streamURL = stream.URL
			break
		}
	}
	if streamURL == "" {
		return failure("HG_DOWNLOAD_SOURCE", "没有可用的 HLS 下载源")
	}
	base, err := url.Parse(streamURL)
	if err != nil || !validateSource(streamURL) {
		return failure("HG_DOWNLOAD_SOURCE", "HLS 下载源不是公网 HTTPS 地址")
	}
	client := c.PlaybackClient(episodeID)
	source, err := loadDownloadPlaylist(ctx, client, base)
	if err != nil {
		return err
	}
	if len(source.playlist.segments) == 0 || !source.playlist.end {
		return failure("HG_DOWNLOAD_LIVE", "该播放列表不是已结束的视频分集")
	}

	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return failure("HG_DOWNLOAD_DEST", "创建下载目录失败")
	}
	partDir := c.runtimeDir
	if partDir == "" {
		partDir = filepath.Join(os.TempDir(), "mydouyin-huangguo")
	}
	partDir = filepath.Join(partDir, "downloads")
	if err := os.MkdirAll(partDir, 0o755); err != nil {
		return failure("HG_DOWNLOAD_DEST", "创建下载临时目录失败")
	}
	partFile, err := os.CreateTemp(partDir, ".huangguo-download-*")
	if err != nil {
		return failure("HG_DOWNLOAD_DEST", "创建临时下载文件失败")
	}
	part := partFile.Name()
	f := partFile
	defer func() {
		_ = f.Close()
		// 发布成功后源文件已移动；封装、失败或取消时仍需删除解密临时流。
		_ = os.Remove(part)
	}()

	total := int64(len(source.playlist.segments))
	// 密钥只在本次分集下载中复用，绝不落盘或影响其他任务的凭据状态。
	keys := make(map[string][]byte)
	defer clear(keys)
	encrypted := 0
	for _, segment := range source.playlist.segments {
		if segment.encryption != nil {
			encrypted++
		}
	}
	if encrypted > 0 {
		log.Printf("黄果 HG_DOWNLOAD_AES128：分集 %s 使用 AES-128 解密，分片=%d", episodeID, encrypted)
	}
	if progress != nil {
		progress(0, total)
	}
	if source.playlist.init != nil {
		if err := downloadHLSResource(ctx, client, f, *source.playlist.init, keys); err != nil {
			return err
		}
	}
	for i, segment := range source.playlist.segments {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := downloadHLSResource(ctx, client, f, segment, keys); err != nil {
			return err
		}
		if progress != nil {
			progress(int64(i+1), total)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return failure("HG_DOWNLOAD_WRITE", "保存视频文件失败")
	}
	if err := f.Close(); err != nil {
		return failure("HG_DOWNLOAD_WRITE", "关闭视频文件失败")
	}
	finalPart := part
	if ffmpegPath != "" {
		log.Printf("黄果 HG_DOWNLOAD_FFMPEG：分集 %s 开始本地 MP4 封装", episodeID)
		finalPart, err = remuxHLSDownload(ctx, ffmpegPath, part)
		if err != nil {
			return err
		}
		defer os.Remove(finalPart)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := publishDownloadedFile(finalPart, dst); err != nil {
		return failure("HG_DOWNLOAD_WRITE", "完成视频文件保存失败")
	}
	log.Printf("黄果 HG_DOWNLOAD_DONE：分集 %s 已保存，分片=%d", episodeID, len(source.playlist.segments))
	return nil
}

// publishDownloadedFile 发布 runtime 临时文件，兼容不同磁盘之间的保存目录。
func publishDownloadedFile(part, dst string) error {
	if err := os.Rename(part, dst); err == nil {
		return nil
	}
	// Windows 用户可能把缓存目录放在另一个盘符，跨盘 Rename 失败时复制到目标目录的临时文件再替换。
	in, err := os.Open(part)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".huangguo-final-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		_ = tmp.Close()
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := io.Copy(tmp, in); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Remove(dst); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return err
	}
	cleanup = false
	return os.Remove(part)
}

// loadDownloadPlaylist 跟随有限层级的主播放列表，最终得到已结束媒体列表。
func loadDownloadPlaylist(ctx context.Context, client *http.Client, start *url.URL) (hlsDownloadSource, error) {
	current := start
	for depth := 0; depth < maxDownloadPlaylistDepth; depth++ {
		body, responseURL, err := fetchDownloadResource(ctx, client, current, maxDownloadPlaylistBytes)
		if err != nil {
			return hlsDownloadSource{}, err
		}
		// 相对密钥与分片地址必须以重定向后的实际播放列表地址为基准。
		playlist, err := parseDownloadPlaylist(body, responseURL)
		if err != nil {
			return hlsDownloadSource{}, err
		}
		if !playlist.variant {
			return hlsDownloadSource{playlist: &playlist}, nil
		}
		if len(playlist.variants) == 0 {
			return hlsDownloadSource{}, failure("HG_DOWNLOAD_PLAYLIST", "主播放列表没有可用画质")
		}
		current = playlist.variants[0].url
	}
	return hlsDownloadSource{}, failure("HG_DOWNLOAD_PLAYLIST", "主播放列表层级超过安全上限")
}

// parseDownloadPlaylist 解析公开 HLS 文本并固定每个分片声明时的加密状态。
func parseDownloadPlaylist(body []byte, base *url.URL) (hlsPlaylist, error) {
	if !strings.Contains(string(body), "#EXTM3U") {
		return hlsPlaylist{}, failure("HG_DOWNLOAD_PLAYLIST", "HLS 播放列表格式无效")
	}
	lines := strings.Split(strings.ReplaceAll(string(body), "\r\n", "\n"), "\n")
	var out hlsPlaylist
	var expectVariant bool
	var pendingRange hlsRange
	var encryption *hlsEncryption
	var mediaSequence uint64
	lastRangeEnd := map[string]int64{}
	for i := 0; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		switch {
		case strings.HasPrefix(line, "#EXT-X-MEDIA-SEQUENCE:"):
			var err error
			mediaSequence, err = strconv.ParseUint(strings.TrimSpace(strings.TrimPrefix(line, "#EXT-X-MEDIA-SEQUENCE:")), 10, 64)
			if err != nil || len(out.segments) > 0 {
				return hlsPlaylist{}, failure("HG_DOWNLOAD_SEQUENCE", "HLS 媒体序号无效")
			}
		case strings.HasPrefix(line, "#EXT-X-STREAM-INF:"):
			attrs := hlsAttributes(strings.TrimPrefix(line, "#EXT-X-STREAM-INF:"))
			bandwidth, _ := strconv.ParseInt(attrs["BANDWIDTH"], 10, 64)
			area := int64(0)
			if resolution := attrs["RESOLUTION"]; resolution != "" {
				if x := strings.IndexByte(resolution, 'x'); x > 0 {
					w, _ := strconv.ParseInt(resolution[:x], 10, 64)
					h, _ := strconv.ParseInt(resolution[x+1:], 10, 64)
					area = w * h
				}
			}
			out.variant = true
			out.variants = append(out.variants, hlsVariant{bandwidth: bandwidth, area: area})
			expectVariant = true
		case strings.HasPrefix(line, "#EXT-X-KEY:"):
			var err error
			encryption, err = parseDownloadEncryption(hlsAttributes(strings.TrimPrefix(line, "#EXT-X-KEY:")), base)
			if err != nil {
				return hlsPlaylist{}, err
			}
		case strings.HasPrefix(line, "#EXT-X-MAP:"):
			if out.init != nil {
				return hlsPlaylist{}, failure("HG_DOWNLOAD_MAP_CHANGED", "暂不支持含多个初始化片段的 HLS 下载")
			}
			attrs := hlsAttributes(strings.TrimPrefix(line, "#EXT-X-MAP:"))
			if encryption != nil && !encryption.explicitIV {
				return hlsPlaylist{}, failure("HG_DOWNLOAD_MAP_IV", "AES-128 初始化片段缺少显式 IV")
			}
			if encryption != nil && attrs["BYTERANGE"] != "" {
				return hlsPlaylist{}, failure("HG_DOWNLOAD_ENCRYPTED_RANGE", "暂不支持加密 HLS 字节范围下载")
			}
			segment, err := resolveHLSSegment(base, attrs["URI"], hlsRange{})
			if err != nil {
				return hlsPlaylist{}, err
			}
			segment.encryption = encryption
			out.init = &segment
		case strings.HasPrefix(line, "#EXT-X-BYTERANGE:"):
			raw := strings.TrimPrefix(line, "#EXT-X-BYTERANGE:")
			parts := strings.SplitN(raw, "@", 2)
			length, err := strconv.ParseInt(strings.TrimSpace(parts[0]), 10, 64)
			if err != nil || length <= 0 {
				return hlsPlaylist{}, failure("HG_DOWNLOAD_PLAYLIST", "HLS 字节范围无效")
			}
			pendingRange = hlsRange{length: length, set: true}
			if len(parts) == 2 {
				offset, err := strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 64)
				if err != nil || offset < 0 {
					return hlsPlaylist{}, failure("HG_DOWNLOAD_PLAYLIST", "HLS 字节偏移无效")
				}
				pendingRange.offset = offset
			} else {
				pendingRange.offset = -1
			}
		case line == "#EXT-X-ENDLIST":
			out.end = true
		case strings.HasPrefix(line, "#"):
			continue
		default:
			if expectVariant {
				if len(out.variants) == 0 {
					return hlsPlaylist{}, failure("HG_DOWNLOAD_PLAYLIST", "主播放列表变体无效")
				}
				u, err := resolveHLSURL(base, line)
				if err != nil {
					return hlsPlaylist{}, err
				}
				out.variants[len(out.variants)-1].url = u
				expectVariant = false
				continue
			}
			segment, err := resolveHLSSegment(base, line, pendingRange)
			if err != nil {
				return hlsPlaylist{}, err
			}
			if encryption != nil {
				if segment.byteRange.set {
					return hlsPlaylist{}, failure("HG_DOWNLOAD_ENCRYPTED_RANGE", "暂不支持加密 HLS 字节范围下载")
				}
				sequence := mediaSequence + uint64(len(out.segments))
				if sequence < mediaSequence {
					return hlsPlaylist{}, failure("HG_DOWNLOAD_SEQUENCE", "HLS 媒体序号超出范围")
				}
				// 每段独立快照，换钥或 NONE 不得回写前面分片的解密状态。
				state := *encryption
				if !state.explicitIV {
					binary.BigEndian.PutUint64(state.iv[8:], sequence)
				}
				segment.encryption = &state
			}
			if segment.byteRange.set {
				if segment.byteRange.offset < 0 {
					segment.byteRange.offset = lastRangeEnd[segment.url.String()]
				}
				lastRangeEnd[segment.url.String()] = segment.byteRange.offset + segment.byteRange.length
			}
			out.segments = append(out.segments, segment)
			pendingRange = hlsRange{}
		}
	}
	if out.variant {
		filtered := out.variants[:0]
		for _, variant := range out.variants {
			if variant.url != nil {
				filtered = append(filtered, variant)
			}
		}
		if len(filtered) == 0 {
			return hlsPlaylist{}, failure("HG_DOWNLOAD_PLAYLIST", "主播放列表变体地址缺失")
		}
		out.variants = filtered
		// UAV 播放器选择可用的主质量；下载选择带宽最高的完整变体。
		for i := 1; i < len(out.variants); i++ {
			if out.variants[i].bandwidth > out.variants[0].bandwidth || out.variants[i].bandwidth == out.variants[0].bandwidth && out.variants[i].area > out.variants[0].area {
				out.variants[0], out.variants[i] = out.variants[i], out.variants[0]
			}
		}
	}
	return out, nil
}

// hlsAttributes 按引号边界读取 HLS 属性，保留密钥 URI 查询参数内的逗号。
func hlsAttributes(raw string) map[string]string {
	out := map[string]string{}
	for raw != "" {
		raw = strings.TrimLeft(raw, ", \t")
		key, rest, ok := strings.Cut(raw, "=")
		if !ok {
			break
		}
		rest = strings.TrimSpace(rest)
		var value string
		if strings.HasPrefix(rest, `"`) {
			end := strings.IndexByte(rest[1:], '"')
			if end < 0 {
				break
			}
			value, raw = rest[1:end+1], rest[end+2:]
		} else {
			value, raw, _ = strings.Cut(rest, ",")
		}
		out[strings.ToUpper(strings.TrimSpace(key))] = strings.TrimSpace(value)
	}
	return out
}

// resolveHLSURL 将播放列表中的 URI 解析为允许下载的公网 HTTPS 地址。
func resolveHLSURL(base *url.URL, raw string) (*url.URL, error) {
	u, err := base.Parse(strings.TrimSpace(raw))
	if err != nil || !publicURL(u) {
		return nil, failure("HG_DOWNLOAD_URL", "HLS 资源地址不是公网 HTTPS 地址")
	}
	return u, nil
}

// resolveHLSSegment 将 URI 和可选字节范围组合为一个 HLS 分片。
func resolveHLSSegment(base *url.URL, raw string, byteRange hlsRange) (hlsSegment, error) {
	u, err := resolveHLSURL(base, strings.Trim(raw, `"`))
	if err != nil {
		return hlsSegment{}, err
	}
	return hlsSegment{url: u, byteRange: byteRange}, nil
}

// fetchDownloadResource 请求播放列表或分片，并沿用黄果媒体客户端的认证快照。
func fetchDownloadResource(ctx context.Context, client *http.Client, raw *url.URL, maxBytes int64) ([]byte, *url.URL, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw.String(), nil)
	if err != nil {
		return nil, nil, failure("HG_DOWNLOAD_REQUEST", "HLS 资源请求地址无效")
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		return nil, nil, failure("HG_DOWNLOAD_TRANSPORT", "HLS 资源请求失败")
	}
	body, err := readResponse(resp, maxBytes)
	if ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	return body, resp.Request.URL, err
}

// downloadHLSResource 将一个 HLS 资源流式写入目标文件，避免把整集载入内存。
func downloadHLSResource(ctx context.Context, client *http.Client, dst io.Writer, segment hlsSegment, keys map[string][]byte) error {
	var key []byte
	if segment.encryption != nil {
		var err error
		key, err = downloadHLSKey(ctx, client, segment.encryption.keyURL, keys)
		if err != nil {
			return err
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, segment.url.String(), nil)
	if err != nil {
		return failure("HG_DOWNLOAD_REQUEST", "HLS 分片请求地址无效")
	}
	if segment.byteRange.set {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", segment.byteRange.offset, segment.byteRange.offset+segment.byteRange.length-1))
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return failure("HG_DOWNLOAD_TRANSPORT", "HLS 分片请求失败")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized {
			return failure("HG_ACCESS_REFUSED", "匿名访问被拒绝")
		}
		return failure("HG_DOWNLOAD_STATUS", fmt.Sprintf("HLS 分片返回 HTTP %d", resp.StatusCode))
	}
	if length := resp.ContentLength; length > maxDownloadResourceBytes {
		return failure("HG_DOWNLOAD_LIMIT", "HLS 分片超过大小限制")
	}
	if segment.encryption != nil {
		return decryptHLSResource(ctx, dst, io.LimitReader(resp.Body, maxDownloadResourceBytes+1), key, segment.encryption.iv)
	}
	n, err := io.Copy(dst, io.LimitReader(resp.Body, maxDownloadResourceBytes+1))
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return failure("HG_DOWNLOAD_WRITE", "写入 HLS 分片失败")
	}
	if n > maxDownloadResourceBytes {
		return failure("HG_DOWNLOAD_LIMIT", "HLS 分片超过大小限制")
	}
	return nil
}
