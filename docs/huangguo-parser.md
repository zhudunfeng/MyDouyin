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
8. CDN 认证字段只接受 `x-cdn-auth` 与 `x-cdn-app`。认证值有长度和控制字符限制。`PlaybackClient(episodeID)` 固定每集凭据副本，按准确来源域及 `m3u8Enabled` / `otherEnabled` 开关决定附加范围。跨域、图片和未启用的分段不接收认证头。最多跟随 5 次公网 HTTPS 媒体重定向，每次重建认证头，拒绝私网目标。
9. 系列更新时间来自 JSON-LD 的 `dateModified`，不将创建时间冒充上新日期或单集发布日期。
10. 页面上限为 4 MiB，JSON 上限为 1 MiB，播放响应上限为 256 KiB；单页最多 100 部短剧，单剧最多 1,000 条公开分集。目录缓存有 120 秒有效期，最多保留 128 部短剧。

## 链路配置

`DefaultRoutes()` 提供用户指定的两个内容站、一个备用入口和一个地址发布页。`SetRoutes` 与 `SetRoute` 仅验证和更新内存状态，不探测网络、不写盘。失败回退不改写用户当前选择。

`RefreshRoutes` 是由用户操作触发的扩展。它只读取已配置的 `entry` / `publication` 页面内明确标注为地址、线路、入口或访问方式的 HTTPS 根地址锚点，不执行 JavaScript，不猜测官方配置 API。仅含 JavaScript 的地址发布页将返回 `HG_ROUTE_DISCOVERY_EMPTY` 并保留现配置。

客户端不写下载文件、封面缓存、签名播放地址或认证头。调用方的临时文件统一放在项目 `runtime/`。普通设置、收藏和历史由现有应用持久化机制管理。

## 明确未支持的能力

UAV 固定提交没有榜单、上新日历、热搜、搜索建议、剧季、相关推荐、作者页、评论、弹幕、账号登录或封面解密协议。对应客户端方法返回可用 `errors.Is(err, huangguo.ErrUnsupported)` 判断的错误，每种能力有独立 `HG_UNSUPPORTED_*` 错误码。

封面为空时显示应用原生占位，不将加密图片当作普通 JPG 请求或声称成功解码。短剧目录可供默认入口浏览，但没有排行榜或推荐算法语义。

## 验证

`go test ./internal/huangguo` 完全使用受控内存 HTTP 传输，覆盖目录过滤、真实分集身份、播放信息新鲜度、认证头作用范围、非法播放响应、线路回退、手动切换不触网、发布页不执行脚本、分页、配置代次竞争、媒体重定向和取消行为。`go vet ./internal/huangguo` 检查静态问题。测试不访问黄果线上站点。

黄果播放错误在显示或打印前应调用 `SanitizeError`，以隐藏标准库 URL 错误中的签名查询和临时认证值。该函数保留 `errors.Is` / `errors.As` 所需原因链。
