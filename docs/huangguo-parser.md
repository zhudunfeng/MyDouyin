# 黄果公开解析的来源与边界

黄果客户端位于 `internal/huangguo/`。用户从 MyHuangguo 进入短剧目录、搜索、查看分集和点击播放时，会触发这套解析。

## 上游来源

本实现将用户指定的 UAV-Downloader 公开解析思路移植为 Go，未核查黄果线上页面。

- 仓库：`https://github.com/Alos21750/UAV-Downloader`
- 固定提交：`b775a3eb79968846d4b5429c4b50934b94cd7ff6`
- 主要依据：`src/uav_downloader/sites/huangguo.py`
- 行为夹具：`tests/test_huangguo.py`、`tests/test_huangguo_playback.py`
- 许可：Apache License 2.0，完整许可保存在 `THIRD_PARTY_NOTICES/UAV-Downloader-LICENSE.txt`。
- 原作者/项目：ALOS / UAV-Downloader。

Go 移植增加了 MyDouyin 的 `hg.Service` 数据映射、用户可配置镜像列表、手动线路选择、有界内存凭据登记和仅解析锚点的入口发现。Go 代码与上游 Python 代码不同，协议约束保留如下。

## 已移植的协议

1. 类别目录使用 `/ai-duanju/` 和 `/ai-manju/`，分页在路径末尾增加页号。
2. 搜索使用 `/search/video/{转义关键词}/`。不推测额外的搜索接口或筛选参数。
3. 列表只读取 `main .hg-list-page .hg-card-grid .hg-drama-card`，仅接受未标记或 `latest` 面板，去除重复卡片。
4. 详情只读取 `script#videoInitialData[type="application/json"]`，逐项验证系列 ID 和真实集号。不执行脚本。
5. 分集来自 `data-web-play` 内实际存在的 `a.hg-web-play__ep[data-ep-id][href]`。未发布的 `span`、预加载键、跨剧链接和编号不符链接不进入选集。
6. 播放每次重新读取分集页面。公开 `videoSrc` 为空时，向 `/api/videos/{id}/episodes/{ep}/playback` 发送匿名 JSON `{}`。不跟随播放接口重定向，不导入 Cookie 或 Authorization，不移植加密 edge 协议。
7. 播放响应必须成功，ID/集号一致，`manifest_method` 为 `GET`，`streams` 和 `cdn` 为对象，主源为公网 HTTPS `.m3u8`。同一响应的 HEVC 备用源仅在符合相同 HLS URL 校验时加入质量列表。
8. CDN 认证字段只接受 `x-cdn-auth` 与 `x-cdn-app`。认证值有长度和控制字符限制。`PlaybackClient(episodeID)` 固定每集凭据副本，按准确来源域及 `m3u8Enabled` / `otherEnabled` 开关决定附加范围。跨域、图片和未启用的分段不接收认证头。下载器明确标记的 HLS 密钥请求也受同源和 `otherEnabled` 约束，支持 `.key`、`.bin` 及无扩展名密钥，不放宽普通资源认证范围。最多跟随 5 次公网 HTTPS 媒体重定向，每次重建认证头，拒绝私网目标。
9. 系列更新时间来自 JSON-LD 的 `dateModified`，不将创建时间冒充上新日期或单集发布日期。
10. 页面上限为 4 MiB，JSON 上限为 1 MiB，播放响应上限为 256 KiB；单页最多 100 部短剧，单剧最多 1,000 条公开分集。目录缓存有 120 秒有效期，最多保留 128 部短剧。
11. 列表封面先读取卡片自身明确提供的图片属性，再读取当前剧集封面链接内的图片，不搜索其他徽标和头像。同节点优先使用惰性加载地址、响应式图片和 CSS `url(...)`，最后使用普通 `src`；逐一校验候选，避免默认图或无效首项遮盖真实图片。详情优先使用已校验身份的初始 JSON 图片，再使用当前剧集的 `VideoObject`；视频 URL/标识去除查询及片段后必须匹配当前剧集，无法识别的地址和其他剧集地址均拒绝。仅在没有具体地址（或 `@id` 只有片段）时以准确标题匹配。OpenGraph 后备要求视频类型和匹配的 `og:url`，普通 `WebPage` 或未绑定视频的站点分享图不会覆盖列表封面。分集继承选定的详情封面。所有地址仍须通过公网 HTTPS 校验，图片请求保留重定向上限、大小限制和当前线路 Referer。加密图片协议仍不会被猜测或执行。

## 链路配置

`DefaultRoutes()` 提供用户指定的两个内容站、一个备用入口和一个地址发布页。`SetRoutes` 与 `SetRoute` 仅验证和更新内存状态，不探测网络、不写盘。内容站及备用入口可手动选择，发布页用于发现地址。失败回退不改写用户当前选择。

桌面入口为品牌菜单的 MyHuangguo，快捷键为 `Ctrl/⌘+8`。在“设置 → 黄果短剧”可添加、编辑名称/地址/用途、删除线路、恢复内置和主动刷新；播放器选集抽屉同样支持选择线路。编辑当前地址或手动切线会重新解析同一集，保留进度和暂停状态。非法地址不会覆盖原配置；启动时保存的地址非法，也能通过设置页修正。浏览回调只能更新所属平台状态，禁止因切平台丢弃结果后永久保持加载或误清空另一来源的数据。

`RefreshRoutes` 是由用户操作触发的扩展。它只读取已配置的 `entry` / `publication` 页面内明确标注为地址、线路、入口或访问方式的 HTTPS 根地址锚点，不执行 JavaScript，不猜测官方配置 API。仅含 JavaScript 的地址发布页将返回 `HG_ROUTE_DISCOVERY_EMPTY` 并保留现配置。

封面缓存仍由桌面调用方写入项目 `runtime/huangguo/covers`，签名播放地址和认证头只保存在内存。视频下载由客户端的 `DownloadEpisode` 完成：它复用同一分集的 UAV 播放解析和 `PlaybackClient(episodeID)` 认证快照，支持有限层级主播放列表、已结束媒体列表、单个 `#EXT-X-MAP` 和普通分片。播放列表跳转后，相对密钥与分片地址以最终响应地址为基准。

HLS 下载现支持 UAV `sites/base.py` 中的标准 `identity AES-128` 语义。每段固定当时的密钥和 IV，支持显式十六进制 IV、非零 `EXT-X-MEDIA-SEQUENCE` 的隐式 IV、换钥及 `METHOD=NONE`。密钥必须是公开 HTTPS 资源返回的原始 16 字节，只在当前下载任务内存中复用。分片以固定缓冲执行 AES-CBC，验证长度和 PKCS#7 填充后写入明文。加密 MAP 必须显式声明 IV；SAMPLE-AES、其他 KEYFORMAT、加密 BYTERANGE 和多个 MAP 暂不支持，并返回各自明确错误。密钥获取、长度、IV、序号、密文和填充失败均有独立 `HG_DOWNLOAD_*` 错误码。

下载先写项目 `runtime/huangguo/downloads` 下的临时文件，成功后发布到目标目录，取消或失败会清理临时文件。桌面“设置 → 黄果短剧 → 视频保存”中的 FFmpeg 可执行文件路径可手填或选择，并保存到 `huangguoFFmpegPath`；可填系统 PATH 中的 `ffmpeg` 命令或可执行文件完整路径。留空时使用原生下载，配置后任务调用 `DownloadEpisodeWithFFmpeg`，将已下载解密的本地 TS/fMP4 无转码封装为 MP4。FFmpeg 通过参数数组启动，Windows 隐藏后台控制台，网络 URL、认证值和密钥不进入子进程参数。配置在任务开始时固定，路径无效会在联网前报错；封装失败或取消不覆盖已有完整文件，原生流和封装临时文件都会清理。程序不自动下载或打包 FFmpeg。

桌面设置中的 `huangguoSaveDir` 是黄果视频缓存和默认保存目录，留空时使用系统 Downloads 下的 `MyDouyin-Huangguo`。剧集详情页的“缓存全剧”按分集顺序写入该目录的剧集子目录；“另存剧集”通过系统目录选择器写入用户指定目录。完整缓存文件会在播放时优先打开，文件不存在或本地播放器打开失败时回退到在线 UAV HLS。普通设置、收藏和历史由现有应用持久化机制管理。

## 明确未支持的能力

UAV 固定提交没有榜单、上新日历、热搜、搜索建议、剧季、相关推荐、作者页、评论、弹幕、账号登录或封面解密协议。对应客户端方法返回可用 `errors.Is(err, huangguo.ErrUnsupported)` 判断的错误，每种能力有独立 `HG_UNSUPPORTED_*` 错误码。

页面没有普通图片地址，或只提供 UAV 未支持的加密图片协议时，显示应用原生占位，不将加密图片当作普通 JPG 请求或声称成功解码。短剧目录可供默认入口浏览，但没有排行榜或推荐算法语义。

UAV 固定提交在列表中明确输出空 `thumbnail`，详情将 `_imageUrl` 设为 `None`，并注明黄果封面使用独立加密图片协议。上述普通图片选择是 MyDouyin 的解析扩展，不代表 UAV 已支持封面解密。未访问黄果网站的离线回归只能证明图片选择行为，不能保证仅提供加密封面的线上剧集具有可用真实图。

## 验证

`go test ./internal/huangguo` 使用受控内存 HTTP 传输，覆盖目录过滤、真实分集身份、播放信息新鲜度、认证头作用范围、非法播放响应、线路回退、手动切换不触网、发布页不执行脚本、分页、配置代次竞争、媒体重定向、HLS 主列表选择、分片原子写入、AES-128 隐式/显式 IV、换钥/NONE、初始化片段、错误密文和取消清理。安装了 FFmpeg 时，额外生成本地 TS、fMP4 和带 MAP 的 TS 夹具，验证真实 AES 下载后的 MP4 封装及重新解复用；没有 FFmpeg 时仅跳过这些外部程序集成测试。输入格式按本地流的 MP4 盒标识选择，不能将存在 MAP 等同于 fMP4。`go vet ./internal/huangguo` 检查静态问题。测试不访问黄果线上站点。

黄果播放错误在显示或打印前应调用 `SanitizeError`，以隐藏标准库 URL 错误中的签名查询和临时认证值。该函数保留 `errors.Is` / `errors.As` 所需原因链。

### 2026-12-05 集成验证结果

- 通过 `go test ./internal/huangguo ./internal/core ./internal/hub -count=1`。
- 黄果专项通过 `go test ./internal/app -run 'TestHuangguo|TestHG' -count=1 -parallel=1`，覆盖原生模式入口、线路设置、保存目录持久化、整剧缓存任务、临时文件清理、本地缓存优先播放、同集同进度切线、暂停保留、非法配置恢复及跨来源回调。
- 通过 `go vet ./internal/huangguo ./internal/core ./internal/app ./internal/hub` 与 Windows 主程序开发构建。
- 全仓 `go test ./... -count=1 -timeout=120s` 未通过。失败包含 `cmd/drama-preview` 缺失 `clips/*.mp4`、红果/人人的 Windows `0600` 权限断言、Companion 配置目录干扰、媒体循环/seek/倍速时序和 EAC3/FFmpeg 数据比较。并行专项运行另出现过红果 HEVC 修复用例失败，单独和串行重跑通过。这些限制保留原实现，没有顺手修改无关功能。
- Android TV 已接入模式与线路设置，但本机缺少 Android SDK，未完成 APK 构建。
- 全程未核查黄果网站，未做真站播放验证；未执行代码回撤。临时参考副本、验证脚本、测试缓存和开发构建产物在记录结果后清理，永久回归测试及许可证保留。
