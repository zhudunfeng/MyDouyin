package dev.margbug.mydouyin.tv.core

import androidx.annotation.DrawableRes
import dev.margbug.mydouyin.tv.R
import kotlinx.serialization.KSerializer
import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import kotlinx.serialization.encoding.Decoder
import kotlinx.serialization.encoding.Encoder
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonDecoder
import kotlinx.serialization.json.JsonEncoder
import kotlinx.serialization.json.JsonObject

/** One JSON configuration for every boundary with the Go core (docs/tv-core-contract.md). */
val CoreJson = Json {
    ignoreUnknownKeys = true
    explicitNulls = false
    coerceInputValues = true
    isLenient = true
    encodeDefaults = true
}

private val EmptyExtra = JsonObject(emptyMap())

@Serializable
enum class Mode(
    val fallbackName: String,
    val fallbackLabel: String,
    val fallbackAccent: Long,
    val vertical: Boolean,
    /** The desktop's mode icon, copied from internal/app (tvbox_logo.png and the like). */
    @DrawableRes val icon: Int,
) {
    @SerialName("tvbox") TVBOX("MyTV", "影视", 0xFF7C5CFF, false, R.drawable.mode_tvbox),
    @SerialName("bili") BILI("MyBili", "哔哩哔哩", 0xFFFB7299, false, R.drawable.mode_bili),
    @SerialName("hongguo") HONGGUO("MyHongguo", "红果短剧", 0xFFFF4D3D, true, R.drawable.mode_hongguo),
    /** 黄果独立的匿名短剧模式。 */
    @SerialName("huangguo") HUANGGUO("MyHuangguo", "黄果短剧", 0xFFF59E0B, true, R.drawable.mode_huangguo),
    @SerialName("renren") RENREN("MyRenren", "人人视频", 0xFF0A84FF, false, R.drawable.mode_renren),
    @SerialName("youtube") YOUTUBE("MyYouTube", "YouTube", 0xFFFF0033, false, R.drawable.mode_youtube),
    @SerialName("douyin") DOUYIN("MyDouyin", "抖音", 0xFFFE2C55, true, R.drawable.mode_douyin),
    @SerialName("tiktok") TIKTOK("MyTikTok", "TikTok", 0xFF25F4EE, true, R.drawable.mode_tiktok);

    /** The id used in URL paths, identical to the serial name. */
    val id: String get() = name.lowercase()

    companion object {
        fun fromId(id: String): Mode? = entries.firstOrNull { it.id == id }
    }
}

@Serializable
data class ModeInfo(
    val id: Mode,
    val name: String = id.fallbackName,
    val label: String = id.fallbackLabel,
    val accentColor: String = "",
    val isVertical: Boolean = id.vertical,
    val ready: Boolean = true,
    val signedIn: Boolean = false,
    val needsLogin: Boolean = false,
    val needsProxy: Boolean = false,
)

@Serializable
data class ModesResponse(val modes: List<ModeInfo> = emptyList())

@Serializable
enum class Aspect(val ratio: Float) {
    @SerialName("16:9") LANDSCAPE(16f / 9f),
    @SerialName("2:3") POSTER(2f / 3f),
    @SerialName("3:4") PORTRAIT(3f / 4f),
    @SerialName("9:16") VERTICAL(9f / 16f),
}

@Serializable
enum class CoverFormat { @SerialName("auto") AUTO, @SerialName("heic") HEIC }

@Serializable
data class MediaCard(
    val source: Mode,
    val id: String,
    val title: String = "",
    val subtitle: String = "",
    val author: String = "",
    val authorId: String = "",
    val cover: String = "",
    val coverFormat: CoverFormat = CoverFormat.AUTO,
    val aspect: Aspect = Aspect.LANDSCAPE,
    val badge: String = "",
    val score: String = "",
    val durationSec: Int = 0,
    val progressSec: Int = 0,
    val episode: Int = 0,
    val totalEpisodes: Int = 0,
    val ref: Long = 0,
    val isLive: Boolean = false,
    val isVertical: Boolean = false,
    /** RFC 3339 or absent: the core reads it as Go `*time.Time`, which rejects "". */
    val watchedAt: String? = null,
    val extra: JsonObject = EmptyExtra,
)

@Serializable
enum class ChannelKind {
    @SerialName("shelves") SHELVES,
    @SerialName("grid") GRID,
    @SerialName("short_feed") SHORT_FEED,
    @SerialName("live") LIVE,
    @SerialName("mine") MINE,
    @SerialName("sources") SOURCES,
    @SerialName("disk") DISK,
}

@Serializable
data class ChannelTab(val id: String, val title: String, val kind: ChannelKind = ChannelKind.SHELVES)

@Serializable
data class ChannelsResponse(val channels: List<ChannelTab> = emptyList())

@Serializable
data class FilterOption(val value: String, val label: String)

@Serializable
data class FilterGroup(val key: String, val label: String, val options: List<FilterOption> = emptyList())

@Serializable
data class Shelf(
    val id: String,
    val title: String,
    val aspect: Aspect = Aspect.LANDSCAPE,
    val items: List<MediaCard> = emptyList(),
    val hasMore: Boolean = false,
    val cursor: String = "",
)

@Serializable
data class FeedPage(
    val hero: MediaCard? = null,
    val shelves: List<Shelf> = emptyList(),
    val items: List<MediaCard> = emptyList(),
    val filters: List<FilterGroup> = emptyList(),
    val nextCursor: String = "",
    val hasMore: Boolean = false,
)

@Serializable
data class Episode(
    val index: Int,
    val id: String = "",
    val title: String = "",
    val ref: Long = 0,
    val durationSec: Int = 0,
    val url: String = "",
    val extra: JsonObject = EmptyExtra,
)

@Serializable
data class Route(val id: String, val name: String = "", val episodes: List<Episode> = emptyList())

/** Reads a card that may be a placeholder `{}` (contract §5 `Detail.card`) as null. */
object OptionalCardSerializer : KSerializer<MediaCard?> {
    override val descriptor = JsonObject.serializer().descriptor
    override fun deserialize(decoder: Decoder): MediaCard? {
        val obj = (decoder as JsonDecoder).decodeJsonElement() as? JsonObject ?: return null
        if ("source" !in obj || "id" !in obj) return null
        return runCatching { decoder.json.decodeFromJsonElement(MediaCard.serializer(), obj) }.getOrNull()
    }
    override fun serialize(encoder: Encoder, value: MediaCard?) {
        val json = (encoder as JsonEncoder).json
        encoder.encodeJsonElement(value?.let { json.encodeToJsonElement(MediaCard.serializer(), it) } ?: JsonObject(emptyMap()))
    }
}

@Serializable
data class Detail(
    @Serializable(with = OptionalCardSerializer::class)
    val card: MediaCard? = null,
    val description: String = "",
    val tags: List<String> = emptyList(),
    val year: String = "",
    val area: String = "",
    val actors: List<String> = emptyList(),
    val routes: List<Route> = emptyList(),
    val resumeRouteId: String = "",
    val resumeEpisodeIndex: Int = 0,
    val resumePositionSec: Int = 0,
    val related: List<MediaCard> = emptyList(),
    val canCollect: Boolean = false,
    val collected: Boolean = false,
    val canFollow: Boolean = false,
    val followed: Boolean = false,
)

@Serializable
data class PlayRequest(
    val source: Mode,
    val id: String,
    val routeId: String = "",
    val episodeIndex: Int = 0,
    val episodeId: String = "",
    val quality: String = "",
    val extra: JsonObject = EmptyExtra,
)

enum class StreamType { HLS, DASH, PROGRESSIVE }

@Serializable
data class QualityOption(val id: String, val label: String = id, val active: Boolean = false)

@Serializable
data class RouteOption(val id: String, val name: String = id, val active: Boolean = false)

@Serializable
enum class SubtitleFormat { @SerialName("vtt") VTT, @SerialName("srt") SRT }

@Serializable
data class SubtitleTrack(
    val id: String,
    val label: String = id,
    val lang: String = "",
    val url: String = "",
    val format: SubtitleFormat = SubtitleFormat.VTT,
    val bilingual: Boolean = false,
)

@Serializable
enum class DanmakuMode { @SerialName("vod") VOD, @SerialName("live") LIVE, @SerialName("none") NONE }

@Serializable
data class DanmakuInfo(
    val supported: Boolean = false,
    val mode: DanmakuMode = DanmakuMode.NONE,
    val endpoint: String = "",
    val wsEndpoint: String = "",
)

@Serializable
data class PlayActions(
    val canLike: Boolean = false,
    val liked: Boolean = false,
    val canCollect: Boolean = false,
    val collected: Boolean = false,
    val canFollow: Boolean = false,
    val followed: Boolean = false,
    val likeCount: Long = 0,
    val commentCount: Long = 0,
)

@Serializable
data class PlaySession(
    val sessionId: String,
    val source: Mode,
    val id: String,
    val title: String = "",
    val subtitle: String = "",
    val author: String = "",
    val cover: String = "",
    val isLive: Boolean = false,
    val isVertical: Boolean = false,
    val aspectRatio: Float = 16f / 9f,
    val streamUrl: String,
    /** "hls" in the contract example; anything else falls back to the URL's extension. */
    val streamType: String = "",
    val headers: Map<String, String> = emptyMap(),
    val audioUrl: String = "",
    val durationSec: Int = 0,
    val resumePositionSec: Int = 0,
    val skipIntroSec: Int = 0,
    val skipOutroSec: Int = 0,
    val qualities: List<QualityOption> = emptyList(),
    val routes: List<RouteOption> = emptyList(),
    val episodes: List<Episode> = emptyList(),
    val currentEpisodeIndex: Int = 0,
    val subtitles: List<SubtitleTrack> = emptyList(),
    val danmaku: DanmakuInfo = DanmakuInfo(),
    val actions: PlayActions = PlayActions(),
    val nextCard: MediaCard? = null,
) {
    val streamKind: StreamType
        get() = when (streamType.lowercase()) {
            "hls", "m3u8" -> StreamType.HLS
            "dash", "mpd" -> StreamType.DASH
            "mp4", "progressive", "flv", "mkv", "ts" -> StreamType.PROGRESSIVE
            else -> {
                val path = streamUrl.substringBefore('?').lowercase()
                when {
                    path.endsWith(".m3u8") -> StreamType.HLS
                    path.endsWith(".mpd") -> StreamType.DASH
                    else -> StreamType.PROGRESSIVE
                }
            }
        }
}

/**
 * Body of `POST /api/v1/play/progress` (internal/core ProgressReport). [card] is what the hub
 * stores for "继续观看": without its title and cover the history row is blank.
 */
@Serializable
data class ProgressReport(
    val sessionId: String,
    val source: Mode,
    val id: String,
    val episodeIndex: Int = 0,
    val ref: Long = 0,
    val positionSec: Int,
    val durationSec: Int,
    val finished: Boolean = false,
    val card: MediaCard,
)

@Serializable
enum class InteractAction {
    @SerialName("like") LIKE,
    @SerialName("collect") COLLECT,
    @SerialName("follow") FOLLOW,
    @SerialName("coin") COIN,
    @SerialName("triple") TRIPLE,
}

@Serializable
data class InteractRequest(
    val source: Mode,
    val id: String,
    val action: InteractAction,
    val on: Boolean = true,
    val authorId: String = "",
)

@Serializable
data class Comment(
    val id: String,
    val author: String = "",
    val avatar: String = "",
    val text: String = "",
    val timeText: String = "",
    val likeCount: Long = 0,
    val replyCount: Long = 0,
)

@Serializable
data class CommentPage(val items: List<Comment> = emptyList(), val nextCursor: String = "", val hasMore: Boolean = false)

@Serializable
data class SearchSection(
    val source: Mode,
    val label: String = source.fallbackLabel,
    val items: List<MediaCard> = emptyList(),
    val error: String = "",
)

@Serializable
data class SearchResponse(val sections: List<SearchSection> = emptyList())

@Serializable
data class SuggestResponse(
    val suggestions: List<String> = emptyList(),
    val hot: List<String> = emptyList(),
    val recent: List<String> = emptyList(),
)

/**
 * One danmaku. `mode` and `color` arrive as Bilibili-style numbers (1/4/5, 16777215)
 * or as words/hex strings; the lenient decoder keeps both as text and [DanmakuItem] reads either.
 */
@Serializable
data class DanmakuItem(
    val timeSec: Double = 0.0,
    val text: String,
    val color: String = "",
    val mode: String = "",
    val size: Int = 25,
)

/** The 1-based episode number a card carries (0 = none) as the 0-based index [PlayRequest] wants. */
val MediaCard.episodeIndex: Int get() = (episode - 1).coerceAtLeast(0)

@Serializable
data class DanmakuPage(val items: List<DanmakuItem> = emptyList())

@Serializable
data class HistoryResponse(val items: List<MediaCard> = emptyList())

@Serializable
data class SourceEntry(
    val id: String,
    val name: String = "",
    val url: String = "",
    val kind: String = "",
    val active: Boolean = false,
)

@Serializable
data class TvboxSources(
    val subscriptions: List<SourceEntry> = emptyList(),
    val disks: List<SourceEntry> = emptyList(),
    val lives: List<SourceEntry> = emptyList(),
    val activeSubId: String = "",
    val tmdbKey: String = "",
    /** Type-3 (JAR) sites skipped because no desktop engine is paired. */
    val skippedType3: List<String> = emptyList(),
)

/** [id] is a playable MyTV id (`remote:<disk>` + path): play it as `PlayRequest(tvbox, id)`. */
@Serializable
data class DiskEntry(
    val id: String = "",
    val cover: String = "",
    val name: String,
    val path: String,
    val isDir: Boolean = false,
    val size: Long = 0,
    val isVideo: Boolean = false,
    val url: String = "",
)

@Serializable
data class DiskListing(val entries: List<DiskEntry> = emptyList())

@Serializable
data class LiveChannel(
    val id: String,
    val name: String,
    val logo: String = "",
    val urls: List<String> = emptyList(),
    val group: String = "",
)

@Serializable
data class LiveGroup(val name: String, val channels: List<LiveChannel> = emptyList())

@Serializable
data class LiveGroups(val groups: List<LiveGroup> = emptyList())

@Serializable
data class AuthModeStatus(val signedIn: Boolean = false, val account: String = "", val needsLogin: Boolean = false)

@Serializable
data class AuthStatus(val modes: Map<String, AuthModeStatus> = emptyMap())

@Serializable
data class QrStart(
    val sessionId: String,
    val qrUrl: String = "",
    val userCode: String = "",
    val verificationUrl: String = "",
    val expiresInSec: Int = 180,
    val hint: String = "",
)

@Serializable
data class QrPoll(val status: String = "waiting", val account: String = "", val message: String = "") {
    val done: Boolean get() = status == "confirmed" || status == "success" || status == "ok"
    val dead: Boolean get() = status == "expired" || status == "failed" || status == "canceled"
}

/**
 * TV settings (internal/core Settings). `PUT /api/v1/settings` replaces the whole object, so every
 * field the core has must round-trip here, including ones the TV never edits ([theme], [danmakuBlock]).
 */
@Serializable
data class TvSettings(
    val theme: String = "dark",
    @SerialName("oledBlack") val oledPureBlack: Boolean = false,
    val proxyUrl: String = "",
    val skipLive: Boolean = false,
    @SerialName("autoNext") val autoplayNext: Boolean = true,
    @SerialName("danmaku") val danmakuEnabled: Boolean = true,
    val danmakuDensity: Float = 0.6f,
    @SerialName("danmakuSize") val danmakuFontScale: Float = 1.0f,
    val danmakuOpacity: Float = 0.85f,
    val danmakuArea: Float = 0.35f,
    val danmakuBlock: List<String> = emptyList(),
    @SerialName("subtitles") val subtitlesEnabled: Boolean = true,
    @SerialName("subtitleBilingual") val subtitlesBilingual: Boolean = true,
    @SerialName("subtitleSize") val subtitleFontScale: Float = 1.0f,
    val skipIntroOutro: Boolean = true,
    val tiktokRegion: String = "US",
    val defaultMode: Mode = Mode.TVBOX,
    /** 用户手动选择的黄果访问链路。 */
    val huangguoBaseUrl: String = "",
    /** 设置页可编辑的黄果访问链路列表。 */
    val huangguoRoutes: List<HuangguoRoute> = emptyList(),
)

/** 黄果线路，内容入口与地址发布页分开使用。 */
@Serializable
data class HuangguoRoute(
    /** 用户可识别的线路名称。 */
    val name: String = "",
    /** HTTPS 根地址。 */
    val url: String,
    /** content 内容站、entry 入口页、publication 地址发布页。 */
    val kind: String = "content",
)

@Serializable
data class Health(
    val ok: Boolean = false,
    val version: String = "",
    val remoteWebUrl: String = "",
    val companionOnline: Boolean = false,
)

@Serializable
data class CompanionPeer(
    val id: String = "",
    val name: String = "",
    val host: String,
    val port: Int,
    @SerialName("ver") val version: String = "",
)

@Serializable
data class CompanionPeers(val peers: List<CompanionPeer> = emptyList())

@Serializable
data class PairRequest(val host: String, val port: Int, val code: String)

@Serializable
data class PairResult(val paired: Boolean = false, val peerId: String = "", val peerName: String = "")

@Serializable
data class CompanionStatus(
    val paired: Boolean = false,
    val online: Boolean = false,
    val peerId: String = "",
    val peerName: String = "",
    val capabilities: List<String> = emptyList(),
    val lastSyncAt: String = "",
)

@Serializable
data class ProxyUpdate(val proxyUrl: String)

@Serializable
data class ErrorDetail(val code: String = "", val message: String = "", val action: ErrorAction = ErrorAction.NONE)

@Serializable
data class ErrorBody(val error: ErrorDetail = ErrorDetail())

@Serializable
enum class ErrorAction {
    @SerialName("none") NONE,
    @SerialName("login") LOGIN,
    @SerialName("proxy") PROXY,
    @SerialName("companion") COMPANION,
    @SerialName("retry") RETRY,
}

/** `startCore` input (contract §3). */
@Serializable
data class CoreStartConfig(
    val deviceId: String,
    val deviceName: String,
    val appVersion: String,
    val systemProxy: String = "",
    val enableRemoteWeb: Boolean = true,
    val apiPort: Int = 0,
    val remotePort: Int = 0,
)

/** `startCore` output (contract §3). */
@Serializable
data class CoreEndpoint(
    val apiBaseUrl: String = "",
    val mediaBaseUrl: String = "",
    val remoteWebUrl: String = "",
    val token: String = "",
    val error: String = "",
)
