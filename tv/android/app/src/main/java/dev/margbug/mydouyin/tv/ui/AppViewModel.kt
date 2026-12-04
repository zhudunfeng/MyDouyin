package dev.margbug.mydouyin.tv.ui

import android.app.Application
import android.content.ComponentCallbacks2
import android.net.wifi.WifiManager
import android.os.SystemClock
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateMapOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.lifecycle.AndroidViewModel
import androidx.lifecycle.viewModelScope
import coil3.ImageLoader
import dev.margbug.mydouyin.tv.core.AuthStatus
import dev.margbug.mydouyin.tv.core.ChannelKind
import dev.margbug.mydouyin.tv.core.ChannelTab
import dev.margbug.mydouyin.tv.core.Comment
import dev.margbug.mydouyin.tv.core.CompanionPeer
import dev.margbug.mydouyin.tv.core.CompanionStatus
import dev.margbug.mydouyin.tv.core.CoreClient
import dev.margbug.mydouyin.tv.core.CoreEvent
import dev.margbug.mydouyin.tv.core.CoreException
import dev.margbug.mydouyin.tv.core.CoreRuntime
import dev.margbug.mydouyin.tv.core.CoreStart
import dev.margbug.mydouyin.tv.core.Detail
import dev.margbug.mydouyin.tv.core.DiskEntry
import dev.margbug.mydouyin.tv.core.ErrorAction
import dev.margbug.mydouyin.tv.core.ErrorDetail
import dev.margbug.mydouyin.tv.core.FeedPage
import dev.margbug.mydouyin.tv.core.InteractAction
import dev.margbug.mydouyin.tv.core.InteractRequest
import dev.margbug.mydouyin.tv.core.LiveGroup
import dev.margbug.mydouyin.tv.core.MediaCard
import dev.margbug.mydouyin.tv.core.Mode
import dev.margbug.mydouyin.tv.core.ModeInfo
import dev.margbug.mydouyin.tv.core.NativeReverseBridge
import dev.margbug.mydouyin.tv.core.PairRequest
import dev.margbug.mydouyin.tv.core.PlayRequest
import dev.margbug.mydouyin.tv.core.PlaySession
import dev.margbug.mydouyin.tv.core.QrStart
import dev.margbug.mydouyin.tv.core.SearchResponse
import dev.margbug.mydouyin.tv.core.SuggestResponse
import dev.margbug.mydouyin.tv.core.ToastLevel
import dev.margbug.mydouyin.tv.core.TvSettings
import dev.margbug.mydouyin.tv.core.TvboxSources
import dev.margbug.mydouyin.tv.core.WebLoginSite
import dev.margbug.mydouyin.tv.core.episodeIndex
import dev.margbug.mydouyin.tv.image.CoverImages
import dev.margbug.mydouyin.tv.player.PlaybackController
import dev.margbug.mydouyin.tv.remote.Effect
import dev.margbug.mydouyin.tv.remote.KeyInput
import dev.margbug.mydouyin.tv.remote.KeyPhase
import dev.margbug.mydouyin.tv.remote.RemoteKey
import dev.margbug.mydouyin.tv.remote.ModalKind
import dev.margbug.mydouyin.tv.remote.OpenAction
import dev.margbug.mydouyin.tv.remote.RemoteMachine
import dev.margbug.mydouyin.tv.remote.RemoteState
import dev.margbug.mydouyin.tv.remote.Transition
import dev.margbug.mydouyin.tv.remote.UiIntent
import dev.margbug.mydouyin.tv.remote.openActionFor
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.launch
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put

/** A value fetched from the core. */
sealed interface Load<out T> {
    data object Loading : Load<Nothing>
    data class Ready<T>(val value: T) : Load<T>
    data class Failed(val error: ErrorDetail) : Load<Nothing>
}

val <T> Load<T>.valueOrNull: T? get() = (this as? Load.Ready)?.value

sealed interface CoreUi {
    data object Starting : CoreUi
    data object Ready : CoreUi
    data class Missing(val reason: String) : CoreUi
    data class Failed(val message: String) : CoreUi
}

/** Content panes reachable from the rail; a channel's own kind decides how [FEED] renders. */
enum class Page { FEED, SEARCH, HISTORY, SETTINGS, COMPANION }

data class FeedState(
    val load: Load<FeedPage> = Load.Loading,
    val filter: Map<String, String> = emptyMap(),
    val loadingMore: Boolean = false,
)

data class DetailUi(val card: MediaCard, val load: Load<Detail> = Load.Loading, val routeId: String = "", val group: Int = 0)

/** The vertical feed being watched; [cards] grows as the feed pages in. */
data class ShortQueue(val cards: List<MediaCard>, val index: Int, val feedKey: String?) {
    val current: MediaCard get() = cards[index]
}

/** Live channels the player can step through with CH+/CH- or the channel list. */
data class LiveList(val groups: List<Pair<String, List<MediaCard>>>, val index: Int) {
    val flat: List<MediaCard> get() = groups.flatMap { it.second }
}

enum class KeyboardLayout { T9, LETTERS }

data class SearchUi(
    val text: String = "",
    val t9Digits: String = "",
    val layout: KeyboardLayout = KeyboardLayout.T9,
    val suggest: SuggestResponse = SuggestResponse(),
    val results: Load<SearchResponse>? = null,
    val submitted: String = "",
)

data class LoginUi(val mode: Mode, val start: Load<QrStart> = Load.Loading, val message: String = "")

internal data class WebLoginUi(val site: WebLoginSite, val importing: Boolean = false, val error: String = "")

data class PairUi(val peer: CompanionPeer, val code: String = "", val busy: Boolean = false, val error: String = "")

data class ToastUi(val message: String, val level: ToastLevel, val id: Long)

data class DiskUi(val sourceId: String, val sourceName: String, val path: List<String> = listOf("/"), val entries: Load<List<DiskEntry>> = Load.Loading)

/** Error code of MyTV calls made before any subscription is added (HTTP 409). */
const val NEED_SOURCE = "need_source"

/** [AppViewModel.restoreFocusKey] value asking the page's first card to take focus once it exists. */
const val FOCUS_FIRST = "\u0000first"

class AppViewModel(app: Application) : AndroidViewModel(app) {
    var core by mutableStateOf<CoreUi>(CoreUi.Starting)
        private set
    var client: CoreClient? = null
        private set
    var imageLoader by mutableStateOf<ImageLoader?>(null)
        private set
    var remoteWebUrl by mutableStateOf("")
        private set
    private var bridge: NativeReverseBridge? = null

    // --- remote control ---
    var remote by mutableStateOf<RemoteState>(RemoteState.BrowseRail)
        private set
    private val _focus = MutableSharedFlow<Effect>(extraBufferCapacity = 8)
    /** [Effect.FocusRail] / [Effect.FocusContent] for the composition to act on. */
    val focusEffects: SharedFlow<Effect> = _focus
    private val _injectKeys = MutableSharedFlow<String>(extraBufferCapacity = 8)
    /** Phone-remote keys (`remote.key`) the activity replays as real key events. */
    val injectKeys: SharedFlow<String> = _injectKeys
    private val _exit = MutableSharedFlow<Unit>(extraBufferCapacity = 1)
    val exitRequests: SharedFlow<Unit> = _exit
    private var lastBackAt = 0L

    // --- browsing ---
    var modes by mutableStateOf(Mode.entries.map { ModeInfo(it) })
        private set
    var mode by mutableStateOf(Mode.TVBOX)
        private set
    var channels by mutableStateOf<Load<List<ChannelTab>>>(Load.Loading)
        private set
    var channelId by mutableStateOf<String?>(null)
        private set
    var page by mutableStateOf(Page.FEED)
        private set
    val feeds = mutableStateMapOf<String, FeedState>()
    var hero by mutableStateOf<MediaCard?>(null)
        private set
    private var heroJob: Job? = null
    /**
     * Key of the card to refocus when it is composed again ([FOCUS_FIRST]: the first card of the
     * page, for a page that is still loading). Cleared by the card that takes focus or by any key.
     */
    var restoreFocusKey by mutableStateOf<String?>(null)
    var detail by mutableStateOf<DetailUi?>(null)
        private set

    // --- playback ---
    var settings by mutableStateOf(TvSettings())
        private set
    val playback = PlaybackController(app, viewModelScope, { client }, { settings }, ::onPlaybackEnded)
    var shortQueue by mutableStateOf<ShortQueue?>(null)
        private set
    var liveList by mutableStateOf<LiveList?>(null)
        private set
    private var resolveJob: Job? = null
    private val prefetched = HashMap<String, PlaySession>()
    var comments by mutableStateOf<Load<List<Comment>>?>(null)
        private set

    // --- other panes ---
    var search by mutableStateOf(SearchUi())
        private set
    var history by mutableStateOf<Load<List<MediaCard>>>(Load.Loading)
        private set
    var auth by mutableStateOf(AuthStatus())
        private set
    var login by mutableStateOf<LoginUi?>(null)
        private set
    private var loginJob: Job? = null
    internal var webLogin by mutableStateOf<WebLoginUi?>(null)
        private set
    var companion by mutableStateOf(CompanionStatus())
        private set
    var peers by mutableStateOf<Load<List<CompanionPeer>>?>(null)
        private set
    var pairing by mutableStateOf<PairUi?>(null)
        private set
    var sources by mutableStateOf<Load<TvboxSources>>(Load.Loading)
        private set
    var disk by mutableStateOf<DiskUi?>(null)
        private set
    var liveGroups by mutableStateOf<Load<List<LiveGroup>>>(Load.Loading)
        private set
    var toast by mutableStateOf<ToastUi?>(null)
        private set

    init {
        startCore()
    }

    fun startCore() {
        core = CoreUi.Starting
        viewModelScope.launch {
            val app = getApplication<Application>()
            when (val r = CoreRuntime.start(app, NativeReverseBridge.currentProxy(app))) {
                is CoreStart.LibraryMissing -> core = CoreUi.Missing(r.reason)
                is CoreStart.Failed -> core = CoreUi.Failed(r.message)
                is CoreStart.Ready -> {
                    val c = CoreClient(r.endpoint)
                    client = c
                    imageLoader = CoverImages.loader(app, c)
                    remoteWebUrl = r.endpoint.remoteWebUrl
                    bridge = NativeReverseBridge(app, c, viewModelScope).also { it.start() }
                    core = CoreUi.Ready
                    launch { c.events(onConnected = { viewModelScope.launch { refreshCompanion() } }).collect(::onEvent) }
                    settings = runCatching { c.settings() }.getOrDefault(TvSettings())
                    loadModes()
                    selectMode(settings.defaultMode)
                    refreshHistory()
                    launch { refreshCompanion() }
                    launch { runCatching { c.health() }.onSuccess { if (it.remoteWebUrl.isNotEmpty()) remoteWebUrl = it.remoteWebUrl } }
                }
            }
        }
    }

    fun coverUrl(card: MediaCard): String {
        val c = client ?: return card.cover
        return if (card.cover.isBlank()) "" else c.imageUrl(card.cover, card.source)
    }

    // ---------------------------------------------------------------- remote control

    /** Bumped by every key while a player is up, so its chrome can show and auto-hide. */
    var playerKeyTick by mutableIntStateOf(0)
        private set

    /** Feeds one key into the state machine; false hands it to Compose focus. */
    fun onKey(input: KeyInput): Boolean {
        if (restoreFocusKey == FOCUS_FIRST) restoreFocusKey = null
        if (input.key == RemoteKey.BACK && input.phase == KeyPhase.DOWN && remote == RemoteState.BrowseContent && backInsidePage()) return true
        if (remote is RemoteState.LongPlayer || remote is RemoteState.ShortFeed) playerKeyTick++
        return apply(RemoteMachine.onKey(remote, input))
    }

    /** Back inside a pane with its own depth (disk folders, the pairing pad) steps back there first. */
    private fun backInsidePage(): Boolean = when {
        page == Page.COMPANION && pairing != null -> { cancelPairing(); true }
        page == Page.FEED && currentChannel()?.kind == ChannelKind.DISK && disk != null -> diskUp()
        else -> false
    }

    /** Number keys on remotes that have them: the pairing code, else the T9 keyboard. */
    fun onDigit(digit: String): Boolean = when {
        page == Page.COMPANION && pairing != null -> { pairDigit(digit); true }
        page == Page.SEARCH && remote == RemoteState.BrowseContent -> { typeKey(digit); true }
        else -> false
    }

    fun intent(intent: UiIntent) {
        apply(RemoteMachine.onIntent(remote, intent))
    }

    private fun apply(t: Transition): Boolean {
        remote = t.state
        t.effects.forEach(::run)
        return t.consumed
    }

    private fun run(effect: Effect) {
        when (effect) {
            Effect.FocusRail -> _focus.tryEmit(effect)
            Effect.FocusContent -> {
                if (restoreFocusKey == null) restoreFocusKey = FOCUS_FIRST
                _focus.tryEmit(effect)
            }
            Effect.RequestExit -> {
                val now = SystemClock.uptimeMillis()
                if (now - lastBackAt < 2_000) _exit.tryEmit(Unit) else showToast("再按一次返回键退出")
                lastBackAt = now
            }
            Effect.ClosePlayer -> {
                resolveJob?.cancel()
                playback.close()
                shortQueue = null
                liveList = null
                comments = null
                prefetched.clear()
            }
            Effect.TogglePlayPause -> playback.togglePlayPause()
            is Effect.SetPlaying -> playback.playWhenReady(effect.playing)
            is Effect.SeekBy -> playback.seekBy(effect.seconds)
            is Effect.SetSpeed -> playback.setPlaybackSpeed(effect.speed)
            is Effect.FeedStep -> shortStep(effect.delta)
            is Effect.EpisodeStep -> episodeStep(effect.delta)
            is Effect.ChannelStep -> liveStep(effect.delta)
        }
    }

    // ---------------------------------------------------------------- events

    private fun onEvent(event: CoreEvent) {
        when (event) {
            is CoreEvent.RemoteSearch -> {
                leaveOverlays()
                showPage(Page.SEARCH)
                submitSearch(event.query)
                _focus.tryEmit(Effect.FocusContent)
            }
            is CoreEvent.RemoteOpen -> {
                leaveOverlays()
                openCard(MediaCard(source = event.source, id = event.id, extra = buildJsonObject { if (event.url.isNotEmpty()) put("url", event.url) }))
            }
            is CoreEvent.SourceAdded -> {
                showToast("手机已添加片源：${event.name.ifEmpty { event.kind }}")
                refreshSources()
                feeds.keys.filter { it.startsWith("${Mode.TVBOX.id}/") }.forEach(feeds::remove)
                if (mode == Mode.TVBOX) loadChannels(Mode.TVBOX)
            }
            is CoreEvent.ProxyUpdated -> showToast(if (event.proxyUrl.isEmpty()) "已关闭代理" else "代理已更新：${event.proxyUrl}")
            is CoreEvent.RemoteKeyPressed -> _injectKeys.tryEmit(event.key)
            is CoreEvent.Handoff -> {
                leaveOverlays()
                showToast("已从电脑接力：${event.card.title}")
                // `episode` here is the 0-based index (internal/companion Handoff); the card's is 1-based.
                val req = PlayRequest(event.card.source, event.card.id, episodeIndex = event.episode, extra = event.card.extra)
                playOrigin = event.card
                play(req, live = event.card.isLive, startAtSec = event.positionSec)
            }
            is CoreEvent.CompanionChanged -> companion = companion.copy(paired = event.paired, online = event.online, peerName = event.peerName)
            is CoreEvent.AuthUpdated -> {
                modes = modes.map { if (it.id == event.mode) it.copy(signedIn = event.signedIn, needsLogin = !event.signedIn && it.needsLogin) else it }
                if (event.signedIn) showToast("${event.mode.fallbackLabel} 已登录 ${event.account}")
                if (login?.mode == event.mode && event.signedIn) closeLogin()
                viewModelScope.launch { refreshAuth() }
                invalidateMode(event.mode)
            }
            is CoreEvent.Toast -> showToast(event.message, event.level)
            is CoreEvent.Unknown -> Unit
        }
    }

    /** A phone action takes over the screen: drop players, details and modals first. */
    /** MyTV has no subscription yet (`need_source`): go to its source manager, or the phone remote. */
    fun openSources() {
        leaveOverlays()
        val tab = channels.valueOrNull?.firstOrNull { it.kind == ChannelKind.SOURCES }
        if (mode == Mode.TVBOX && tab != null) {
            selectChannel(tab)
            run(Effect.FocusContent)
        } else {
            openPhoneRemote()
        }
    }

    private fun leaveOverlays() {
        when (remote) {
            is RemoteState.LongPlayer, is RemoteState.ShortFeed -> intent(UiIntent.ClosePlayer)
            else -> Unit
        }
        if (remote is RemoteState.Modal) intent(UiIntent.CloseModal)
        closeWebLogin()
        if (remote == RemoteState.DetailSheet || remote is RemoteState.ModePicker || remote is RemoteState.Browse) remote = RemoteState.BrowseContent
    }

    fun showToast(message: String, level: ToastLevel = ToastLevel.INFO) {
        val t = ToastUi(message, level, SystemClock.uptimeMillis())
        toast = t
        viewModelScope.launch {
            delay(3_000)
            if (toast?.id == t.id) toast = null
        }
    }

    private fun showError(e: Throwable) {
        val detail = (e as? CoreException)?.detail
        val hint = when (detail?.action) {
            ErrorAction.LOGIN -> "（到 设置 → 账号 扫码登录）"
            ErrorAction.PROXY -> "（需要代理：手机扫码助手里填写）"
            ErrorAction.COMPANION -> "（需要桌面伴侣在线）"
            else -> if (detail?.code == NEED_SOURCE) "（MyTV → 片源，或用手机扫码助手粘贴订阅）" else ""
        }
        showToast((detail?.message ?: e.message ?: "出错了") + hint, ToastLevel.ERROR)
    }

    private fun errorOf(e: Throwable): ErrorDetail =
        (e as? CoreException)?.detail ?: ErrorDetail(code = "io", message = e.message ?: "网络错误", action = ErrorAction.RETRY)

    // ---------------------------------------------------------------- modes & feeds

    private suspend fun loadModes() {
        val c = client ?: return
        runCatching { c.modes() }.onSuccess { list -> if (list.isNotEmpty()) modes = list }
    }

    fun modeInfo(m: Mode = mode): ModeInfo = modes.firstOrNull { it.id == m } ?: ModeInfo(m)

    fun selectMode(m: Mode) {
        if (m != mode || channels !is Load.Ready) {
            mode = m
            hero = null
            channelId = null
            loadChannels(m)
        }
        page = Page.FEED
    }

    private fun loadChannels(m: Mode) {
        val c = client ?: return
        channels = Load.Loading
        viewModelScope.launch {
            channels = runCatching { c.channels(m) }.fold({ Load.Ready(it) }, { Load.Failed(errorOf(it)) })
            val list = channels.valueOrNull.orEmpty()
            if (mode == m && (channelId == null || list.none { it.id == channelId })) list.firstOrNull()?.let { selectChannel(it) }
        }
    }

    fun currentChannel(): ChannelTab? = channels.valueOrNull?.firstOrNull { it.id == channelId }

    fun selectChannel(tab: ChannelTab) {
        channelId = tab.id
        page = Page.FEED
        hero = null
        when (tab.kind) {
            ChannelKind.SOURCES -> refreshSources()
            ChannelKind.DISK -> refreshSources()
            ChannelKind.LIVE -> if (mode == Mode.TVBOX) refreshLiveGroups() else ensureFeed(mode, tab.id)
            else -> ensureFeed(mode, tab.id)
        }
    }

    fun showPage(p: Page) {
        page = p
        when (p) {
            Page.HISTORY -> refreshHistory()
            Page.SETTINGS -> viewModelScope.launch { refreshAuth() }
            Page.COMPANION -> viewModelScope.launch { refreshCompanion() }
            Page.SEARCH -> if (search.suggest.hot.isEmpty()) loadSuggest()
            Page.FEED -> Unit
        }
    }

    fun feedKey(m: Mode, channel: String) = "${m.id}/$channel"

    private fun ensureFeed(m: Mode, channel: String) {
        val key = feedKey(m, channel)
        val st = feeds[key]
        if (st == null || st.load is Load.Failed) loadFeed(m, channel, st?.filter ?: emptyMap())
    }

    fun reloadFeed() {
        val ch = channelId ?: return
        loadFeed(mode, ch, feeds[feedKey(mode, ch)]?.filter ?: emptyMap())
    }

    fun setFilter(key: String, value: String) {
        val ch = channelId ?: return
        val old = feeds[feedKey(mode, ch)]?.filter ?: emptyMap()
        loadFeed(mode, ch, old + (key to value))
    }

    private fun loadFeed(m: Mode, channel: String, filter: Map<String, String>) {
        val c = client ?: return
        val key = feedKey(m, channel)
        val pending = FeedState(Load.Loading, filter)
        if (feeds[key] == pending) return
        feeds[key] = pending
        viewModelScope.launch {
            val r = runCatching { c.feed(m, channel, "", filter) }
            if (feeds[key] === pending) {
                feeds[key] = FeedState(r.fold({ Load.Ready(it) }, { Load.Failed(errorOf(it)) }), filter)
            }
        }
    }

    /** Appends the next page for a grid or short feed, if its current request still owns the feed. */
    fun loadMore(m: Mode, channel: String) {
        val c = client ?: return
        val key = feedKey(m, channel)
        val st = feeds[key] ?: return
        val pageNow = st.load.valueOrNull ?: return
        if (!pageNow.hasMore || st.loadingMore) return
        val pending = st.copy(loadingMore = true)
        feeds[key] = pending
        viewModelScope.launch {
            val next = runCatching { c.feed(m, channel, pageNow.nextCursor, st.filter) }.getOrNull()
            if (feeds[key] !== pending) return@launch
            val merged = if (next == null) pageNow else pageNow.copy(items = pageNow.items + next.items, nextCursor = next.nextCursor, hasMore = next.hasMore)
            feeds[key] = st.copy(load = Load.Ready(merged))
            shortQueue?.let { q -> if (q.feedKey == key && next != null) shortQueue = q.copy(cards = q.cards + next.items) }
        }
    }

    private fun invalidateMode(m: Mode) {
        feeds.keys.filter { it.startsWith("${m.id}/") }.forEach(feeds::remove)
        if (m == mode && page == Page.FEED) channelId?.let { ensureFeed(m, it) }
    }

    /** Card focus drives the hero header after 400 ms so fast scrolling never flickers it. */
    fun onCardFocused(card: MediaCard, focusKey: String) {
        restoreFocusKey = null
        lastFocusKey = focusKey
        heroJob?.cancel()
        heroJob = viewModelScope.launch {
            delay(dev.margbug.mydouyin.tv.ui.theme.TvDims.HERO_DEBOUNCE_MS)
            hero = card
        }
    }

    private var lastFocusKey: String? = null

    // ---------------------------------------------------------------- opening things

    /** OK on a card. [list] is its row/grid, used as the vertical feed or live channel list. */
    fun openCard(card: MediaCard, list: List<MediaCard> = listOf(card), feedKey: String? = null) {
        restoreFocusKey = lastFocusKey
        when (openActionFor(card)) {
            OpenAction.DETAIL -> openDetail(card)
            OpenAction.LONG_PLAYER -> {
                playOrigin = card
                play(requestFor(card), live = false)
            }
            OpenAction.LIVE_PLAYER -> {
                val lives = list.filter { it.isLive }.ifEmpty { listOf(card) }
                liveList = LiveList(listOf("" to lives), lives.indexOf(card).coerceAtLeast(0))
                playOrigin = card
                play(requestFor(card), live = true)
            }
            OpenAction.SHORT_FEED -> {
                val cards = list.ifEmpty { listOf(card) }
                shortQueue = ShortQueue(cards, cards.indexOf(card).coerceAtLeast(0), feedKey)
                intent(UiIntent.PlayShort)
                playShortCurrent()
            }
        }
    }

    private fun requestFor(card: MediaCard) = PlayRequest(card.source, card.id, episodeIndex = card.episodeIndex, extra = card.extra)

    /** The card behind what is playing, for progress reports (hub history). */
    private var playOrigin: MediaCard? = null

    fun openDetail(card: MediaCard) {
        val c = client ?: return
        detail = DetailUi(card)
        intent(UiIntent.OpenDetail)
        viewModelScope.launch {
            val r = runCatching { c.detail(card) }
            val d = detail ?: return@launch
            if (d.card != card) return@launch
            detail = r.fold(
                { det -> d.copy(load = Load.Ready(det), routeId = det.resumeRouteId.ifEmpty { det.routes.firstOrNull()?.id.orEmpty() }) },
                { d.copy(load = Load.Failed(errorOf(it))) },
            )
        }
    }

    fun selectRoute(routeId: String) { detail = detail?.copy(routeId = routeId, group = 0) }
    fun selectEpisodeGroup(group: Int) { detail = detail?.copy(group = group) }

    fun playFromDetail(episodeIndex: Int, resume: Boolean) {
        val d = detail ?: return
        val det = d.load.valueOrNull ?: return
        val route = det.routes.firstOrNull { it.id == d.routeId } ?: det.routes.firstOrNull()
        val ep = route?.episodes?.firstOrNull { it.index == episodeIndex }
        val card = det.card ?: d.card
        playOrigin = card
        val req = PlayRequest(card.source, card.id, routeId = route?.id.orEmpty(), episodeIndex = episodeIndex, episodeId = ep?.id.orEmpty(), extra = card.extra)
        play(req, live = card.isLive, startAtSec = if (resume) det.resumePositionSec else 0)
    }

    fun toggleDetailAction(action: InteractAction) {
        val d = detail ?: return
        val det = d.load.valueOrNull ?: return
        val card = det.card ?: d.card
        val target = when (action) {
            InteractAction.COLLECT -> !det.collected
            InteractAction.FOLLOW -> !det.followed
            else -> true
        }
        val c = client ?: return
        viewModelScope.launch {
            runCatching { c.interact(InteractRequest(card.source, card.id, action, target, card.authorId)) }
                .onSuccess { a -> detail = detail?.copy(load = Load.Ready(det.copy(collected = a.collected, followed = a.followed))) }
                .onFailure(::showError)
        }
    }

    /** Resolves [request] and opens it; the player layer shows right away with a spinner. */
    fun play(request: PlayRequest, live: Boolean, startAtSec: Int? = null) {
        if (remote !is RemoteState.LongPlayer) intent(UiIntent.PlayLong(live))
        resolve(request, startAtSec)
    }

    private fun resolve(request: PlayRequest, startAtSec: Int? = null) {
        val c = client ?: return
        resolveJob?.cancel()
        resolveJob = viewModelScope.launch {
            val cached = prefetched.remove(keyOf(request))
            val r = if (cached != null) Result.success(cached) else runCatching { c.play(request) }
            ensureActive()
            r.onSuccess { s ->
                if (remote is RemoteState.LongPlayer || remote is RemoteState.ShortFeed) {
                    playback.open(s, request, startAtSec, playOrigin)
                    if (remote is RemoteState.ShortFeed) {
                        comments = null
                        prefetchNext()
                    }
                }
            }.onFailure { e ->
                showError(e)
                if (playback.session == null) intent(UiIntent.ClosePlayer)
            }
        }
    }

    private fun keyOf(r: PlayRequest) = "${r.source.id}|${r.id}|${r.routeId}|${r.episodeIndex}|${r.quality}"

    fun switchQuality(id: String) {
        val r = playback.request ?: return
        resolve(r.copy(quality = id), (playback.positionMs() / 1000).toInt())
    }

    fun switchRoute(id: String) {
        val r = playback.request ?: return
        resolve(r.copy(routeId = id), (playback.positionMs() / 1000).toInt())
    }

    fun playEpisode(index: Int) {
        val s = playback.session ?: return
        val r = playback.request ?: return
        val ep = s.episodes.firstOrNull { it.index == index } ?: return
        resolve(r.copy(episodeIndex = ep.index, episodeId = ep.id), 0)
    }

    private fun episodeStep(delta: Int) {
        val s = playback.session ?: return
        val pos = s.episodes.indexOfFirst { it.index == s.currentEpisodeIndex }
        val next = s.episodes.getOrNull(pos + delta)
        if (next == null) {
            showToast(if (delta > 0) "已经是最后一集" else "已经是第一集")
            return
        }
        playEpisode(next.index)
    }

    private fun onPlaybackEnded() {
        val s = playback.session ?: return
        when {
            remote is RemoteState.ShortFeed -> shortStep(+1)
            settings.autoplayNext && s.episodes.any { it.index > s.currentEpisodeIndex } -> episodeStep(+1)
            settings.autoplayNext && s.nextCard != null -> s.nextCard.let {
                playOrigin = it
                play(requestFor(it), live = it.isLive)
            }
        }
    }

    // --- vertical feed ---

    private fun playShortCurrent() {
        val q = shortQueue ?: return
        playOrigin = q.current
        resolve(requestFor(q.current))
    }

    /** ↑/↓ in the vertical stage: a drama steps episodes, a feed steps videos. */
    private fun shortStep(delta: Int) {
        val s = playback.session
        if (s != null && s.episodes.size > 1) {
            episodeStep(delta)
            return
        }
        val q = shortQueue ?: return
        val i = q.index + delta
        if (i !in q.cards.indices) {
            showToast(if (delta > 0) "没有更多了" else "已经是第一个")
            return
        }
        shortQueue = q.copy(index = i)
        playShortCurrent()
        val key = q.feedKey
        if (key != null && i >= q.cards.size - 3) {
            val (m, ch) = key.split('/', limit = 2)
            Mode.fromId(m)?.let { loadMore(it, ch) }
        }
    }

    /** Resolves the next video in the background so ↓ starts at once. */
    private fun prefetchNext() {
        val q = shortQueue ?: return
        val next = q.cards.getOrNull(q.index + 1) ?: return
        val req = requestFor(next)
        val key = keyOf(req)
        if (prefetched.containsKey(key)) return
        val c = client ?: return
        viewModelScope.launch { runCatching { c.play(req) }.onSuccess { prefetched[key] = it } }
    }

    fun loadComments() {
        val s = playback.session ?: return
        val c = client ?: return
        comments = Load.Loading
        viewModelScope.launch {
            comments = runCatching { c.comments(s.source, s.id) }.fold({ Load.Ready(it.items) }, { Load.Failed(errorOf(it)) })
        }
    }

    fun interact(action: InteractAction) {
        val s = playback.session ?: return
        val c = client ?: return
        val current = s.actions
        val target = when (action) {
            InteractAction.LIKE -> !current.liked
            InteractAction.COLLECT -> !current.collected
            InteractAction.FOLLOW -> !current.followed
            else -> true
        }
        viewModelScope.launch {
            runCatching { c.interact(InteractRequest(s.source, s.id, action, target, authorIdOf(s))) }
                .onSuccess { a ->
                    if (playback.session?.sessionId == s.sessionId) playback.updateActions(a)
                    showToast(actionToast(action, a))
                }
                .onFailure(::showError)
        }
    }

    private fun authorIdOf(s: PlaySession): String =
        shortQueue?.current?.takeIf { it.id == s.id }?.authorId ?: ""

    private fun actionToast(action: InteractAction, a: dev.margbug.mydouyin.tv.core.PlayActions) = when (action) {
        InteractAction.LIKE -> if (a.liked) "已点赞" else "已取消点赞"
        InteractAction.COLLECT -> if (a.collected) "已收藏" else "已取消收藏"
        InteractAction.FOLLOW -> if (a.followed) "已关注" else "已取消关注"
        InteractAction.COIN -> "已投币"
        InteractAction.TRIPLE -> "三连成功"
    }

    // --- live ---

    fun playLiveChannel(index: Int) {
        val l = liveList ?: return
        val card = l.flat.getOrNull(index) ?: return
        liveList = l.copy(index = index)
        playOrigin = card
        resolve(requestFor(card))
    }

    private fun liveStep(delta: Int) {
        val l = liveList ?: return
        val n = l.flat.size
        if (n == 0) return
        playLiveChannel(((l.index + delta) % n + n) % n)
    }

    /** MyTV live channels become cards so every live source shares one player path. */
    fun playTvboxLive(groups: List<LiveGroup>, groupIndex: Int, channelIndex: Int) {
        val asCards = groups.map { g ->
            g.name to g.channels.map { ch ->
                // The channel id is a full MyTV id (`live:` prefix); the core resolves its URLs.
                MediaCard(source = Mode.TVBOX, id = ch.id, title = ch.name, cover = ch.logo, isLive = true)
            }
        }
        val flatIndex = asCards.take(groupIndex).sumOf { it.second.size } + channelIndex
        liveList = LiveList(asCards, flatIndex)
        restoreFocusKey = lastFocusKey
        playOrigin = asCards[groupIndex].second[channelIndex]
        play(requestFor(asCards[groupIndex].second[channelIndex]), live = true)
    }

    // ---------------------------------------------------------------- search

    fun typeKey(key: String) {
        search = when (search.layout) {
            KeyboardLayout.T9 -> search.copy(t9Digits = search.t9Digits + key)
            KeyboardLayout.LETTERS -> search.copy(text = search.text + key)
        }
        loadSuggest()
    }

    fun backspace() {
        search = when (search.layout) {
            KeyboardLayout.T9 -> search.copy(t9Digits = search.t9Digits.dropLast(1))
            KeyboardLayout.LETTERS -> search.copy(text = search.text.dropLast(1))
        }
        loadSuggest()
    }

    fun setSearchText(text: String) {
        search = search.copy(text = text, t9Digits = "")
        loadSuggest()
    }

    fun clearInput() = setSearchText("")

    fun toggleKeyboard() {
        search = search.copy(layout = if (search.layout == KeyboardLayout.T9) KeyboardLayout.LETTERS else KeyboardLayout.T9, text = "", t9Digits = "")
    }

    private var suggestJob: Job? = null

    private fun loadSuggest() {
        val c = client ?: return
        val q = search.text
        suggestJob?.cancel()
        suggestJob = viewModelScope.launch {
            delay(250)
            runCatching { c.suggest(q) }.onSuccess { search = search.copy(suggest = it) }
        }
    }

    /** Words offered next to the keyboard: suggestions, then hot and recent, filtered by the T9 digits. */
    fun candidates(): List<String> {
        val s = search
        val pool = (s.suggest.suggestions + s.suggest.recent + s.suggest.hot).distinct()
        return if (s.layout == KeyboardLayout.T9 && s.t9Digits.isNotEmpty()) pool.filter { T9.matches(s.t9Digits, it) } else pool
    }

    fun submitSearch(query: String) {
        val q = query.trim()
        if (q.isEmpty()) return
        val c = client ?: return
        search = search.copy(submitted = q, results = Load.Loading)
        viewModelScope.launch {
            val r = runCatching { c.search(q) }
            if (search.submitted == q) search = search.copy(results = r.fold({ Load.Ready(it) }, { Load.Failed(errorOf(it)) }))
            loadSuggest()
        }
    }

    fun deleteRecent(query: String) {
        val c = client ?: return
        viewModelScope.launch {
            runCatching { c.deleteRecent(query) }.onSuccess { loadSuggest() }.onFailure(::showError)
        }
    }

    // ---------------------------------------------------------------- history

    fun refreshHistory() {
        val c = client ?: return
        viewModelScope.launch { history = runCatching { c.history() }.fold({ Load.Ready(it) }, { Load.Failed(errorOf(it)) }) }
    }

    fun deleteHistory(card: MediaCard) {
        val c = client ?: return
        viewModelScope.launch {
            runCatching { c.deleteHistory(card.source, card.id) }
                .onSuccess {
                    history = history.valueOrNull?.let { list -> Load.Ready(list.filterNot { it.source == card.source && it.id == card.id }) } ?: history
                    showToast("已删除「${card.title}」的观看记录")
                }
                .onFailure(::showError)
        }
    }

    // ---------------------------------------------------------------- settings & accounts

    fun updateSettings(transform: (TvSettings) -> TvSettings) {
        val c = client ?: return
        val next = transform(settings)
        settings = next
        viewModelScope.launch {
            runCatching { c.saveSettings(next) }.onSuccess { settings = it }.onFailure(::showError)
        }
    }

    /** 服务器确认黄果线路配置后才更新页面，非法地址保留原配置。 */
    fun updateHuangguoRoutes(routes: List<dev.margbug.mydouyin.tv.core.HuangguoRoute>, current: String) {
        val c = client ?: return
        val next = settings.copy(huangguoRoutes = routes, huangguoBaseUrl = current)
        viewModelScope.launch {
            runCatching { c.saveSettings(next) }.onSuccess {
                settings = it
                invalidateMode(Mode.HUANGGUO)
                showToast("黄果线路配置已保存")
            }.onFailure(::showError)
        }
    }

    private suspend fun refreshAuth() {
        val c = client ?: return
        runCatching { c.authStatus() }.onSuccess { auth = it }
    }

    fun startLogin(m: Mode = mode, preferWeb: Boolean = false) {
        val c = client ?: return
        if (webLogin?.importing == true) return
        val site = if (preferWeb) WebLoginSite.forMode(m) else null
        if (site != null) {
            closeLogin()
            webLogin = WebLoginUi(site)
            return
        }

        closeWebLogin()
        closeLogin()
        login = LoginUi(m)
        intent(UiIntent.OpenModal(ModalKind.LOGIN))
        loginJob = viewModelScope.launch {
            val start = runCatching { c.qrStart(m) }.getOrElse {
                if (it is CancellationException) throw it
                login = login?.copy(start = Load.Failed(errorOf(it)))
                return@launch
            }
            login = login?.copy(start = Load.Ready(start))
            val deadline = SystemClock.uptimeMillis() + start.expiresInSec * 1000L
            while (SystemClock.uptimeMillis() < deadline) {
                delay(2_000)
                val poll = runCatching { c.qrPoll(m, start.sessionId) }.getOrElse {
                    if (it is CancellationException) throw it
                    null
                } ?: continue
                login = login?.copy(message = poll.message.ifEmpty { pollLabel(poll.status) })
                if (poll.done) {
                    showToast("${m.fallbackLabel} 登录成功 ${poll.account}")
                    refreshAuth()
                    loadModes()
                    invalidateMode(m)
                    closeLogin()
                    return@launch
                }
                if (poll.dead) break
            }
            login = login?.copy(message = "二维码已过期，按 OK 刷新")
        }
    }

    private fun pollLabel(status: String) = when (status) {
        "scanned" -> "已扫码，请在手机上确认"
        "waiting" -> "等待扫码…"
        else -> status
    }

    fun closeLogin() {
        loginJob?.cancel()
        login = null
        if ((remote as? RemoteState.Modal)?.kind == ModalKind.LOGIN) intent(UiIntent.CloseModal)
    }

    internal fun closeWebLogin() {
        if (webLogin?.importing != true) webLogin = null
    }

    internal fun finishWebLogin(cookieHeader: String?) {
        val current = webLogin ?: return
        val c = client ?: return
        if (current.importing) return
        val cookies = current.site.cookiesForImport(cookieHeader)
        if (cookies == null) {
            webLogin = current.copy(error = "尚未检测到登录。请先在网页中完成登录和验证。")
            return
        }

        val m = current.site.mode
        webLogin = current.copy(importing = true, error = "")
        viewModelScope.launch {
            val result = runCatching { c.importAuth(m, cookies) }.getOrElse {
                if (it is CancellationException) throw it
                webLogin = current.copy(error = "无法导入登录状态，请确认已在网页中登录后重试。")
                return@launch
            }
            if (!result.signedIn) {
                webLogin = current.copy(error = "登录状态未生效，请在网页中重新登录。")
                return@launch
            }

            webLogin = null
            auth = auth.copy(modes = auth.modes + (m.id to result))
            modes = modes.map { if (it.id == m) it.copy(signedIn = true, needsLogin = false) else it }
            refreshAuth()
            loadModes()
            invalidateMode(m)
        }
    }

    fun logout(m: Mode) {
        val c = client ?: return
        viewModelScope.launch {
            runCatching { c.logout(m) }.onSuccess {
                showToast("已退出 ${m.fallbackLabel}")
                refreshAuth()
                loadModes()
                invalidateMode(m)
            }.onFailure(::showError)
        }
    }

    fun openPhoneRemote() = intent(UiIntent.OpenModal(ModalKind.PHONE_REMOTE))
    fun closeModal() = intent(UiIntent.CloseModal)

    // ---------------------------------------------------------------- companion

    private suspend fun refreshCompanion() {
        val c = client ?: return
        runCatching { c.companionStatus() }.onSuccess { companion = it }
    }

    /** mDNS needs a multicast lock on Android, held only while the core searches. */
    fun discoverCompanions() {
        val c = client ?: return
        peers = Load.Loading
        viewModelScope.launch {
            val wifi = getApplication<Application>().getSystemService(WifiManager::class.java)
            val lock = runCatching { wifi?.createMulticastLock("mydouyin-companion")?.apply { setReferenceCounted(false); acquire() } }.getOrNull()
            try {
                peers = runCatching { c.discoverCompanions() }.fold({ Load.Ready(it) }, { Load.Failed(errorOf(it)) })
            } finally {
                runCatching { lock?.release() }
            }
        }
    }

    fun beginPairing(peer: CompanionPeer) { pairing = PairUi(peer) }
    fun cancelPairing() { pairing = null }

    fun pairDigit(d: String) {
        val p = pairing ?: return
        if (p.busy) return
        val code = when (d) {
            "⌫" -> p.code.dropLast(1)
            else -> (p.code + d).take(6)
        }
        pairing = p.copy(code = code, error = "")
        if (code.length == 6) submitPairing()
    }

    private fun submitPairing() {
        val p = pairing ?: return
        val c = client ?: return
        pairing = p.copy(busy = true)
        viewModelScope.launch {
            runCatching { c.pair(PairRequest(p.peer.host, p.peer.port, p.code)) }
                .onSuccess { r ->
                    if (r.paired) {
                        pairing = null
                        showToast("已与「${r.peerName}」配对，正在同步…")
                        runCatching { c.companionSync() }
                        refreshCompanion()
                        loadModes()
                        refreshSources()
                    } else {
                        pairing = p.copy(code = "", busy = false, error = "配对码不对，请看电脑上的 6 位数字")
                    }
                }
                .onFailure { pairing = p.copy(code = "", busy = false, error = errorOf(it).message) }
        }
    }

    fun syncCompanion() {
        val c = client ?: return
        viewModelScope.launch {
            runCatching { c.companionSync() }.onSuccess {
                showToast("已同步桌面配置、登录与观看记录")
                refreshCompanion()
                loadModes()
                refreshSources()
            }.onFailure(::showError)
        }
    }

    fun unpairCompanion() {
        val c = client ?: return
        viewModelScope.launch {
            runCatching { c.unpair() }.onSuccess { showToast("已解除配对"); refreshCompanion() }.onFailure(::showError)
        }
    }

    // ---------------------------------------------------------------- MyTV sources, disks, live

    fun refreshSources() {
        val c = client ?: return
        viewModelScope.launch { sources = runCatching { c.tvboxSources() }.fold({ Load.Ready(it) }, { Load.Failed(errorOf(it)) }) }
    }

    fun activateSource(id: String) {
        val c = client ?: return
        viewModelScope.launch {
            runCatching { c.activateSource(id) }.onSuccess {
                showToast("已切换片源")
                refreshSources()
                invalidateMode(Mode.TVBOX)
                loadChannels(Mode.TVBOX)
            }.onFailure(::showError)
        }
    }

    fun deleteSource(id: String, kind: String) {
        val c = client ?: return
        viewModelScope.launch {
            runCatching { c.deleteSource(id, kind) }.onSuccess { showToast("已删除"); refreshSources() }.onFailure(::showError)
        }
    }

    fun openDisk(sourceId: String, name: String) {
        disk = DiskUi(sourceId, name)
        listDisk()
    }

    fun diskEnter(entry: DiskEntry) {
        val d = disk ?: return
        if (entry.isDir) {
            disk = d.copy(path = d.path + entry.path, entries = Load.Loading)
            listDisk()
        } else if (entry.isVideo && entry.id.isNotEmpty()) {
            restoreFocusKey = lastFocusKey
            playOrigin = MediaCard(source = Mode.TVBOX, id = entry.id, title = entry.name, cover = entry.cover)
            play(PlayRequest(Mode.TVBOX, entry.id), live = false)
        }
    }

    /** Back inside the disk browser goes up one folder; false at the root. */
    fun diskUp(): Boolean {
        val d = disk ?: return false
        if (d.path.size <= 1) {
            disk = null
            return true
        }
        disk = d.copy(path = d.path.dropLast(1), entries = Load.Loading)
        listDisk()
        return true
    }

    private fun listDisk() {
        val d = disk ?: return
        val c = client ?: return
        viewModelScope.launch {
            val r = runCatching { c.diskList(d.sourceId, d.path.last()) }
            if (disk?.path == d.path) disk = disk?.copy(entries = r.fold({ Load.Ready(it) }, { Load.Failed(errorOf(it)) }))
        }
    }

    fun refreshLiveGroups() {
        val c = client ?: return
        viewModelScope.launch { liveGroups = runCatching { c.liveGroups() }.fold({ Load.Ready(it) }, { Load.Failed(errorOf(it)) }) }
    }

    // ---------------------------------------------------------------- lifecycle

    fun onStart() = playback.resume()
    fun onStop() = playback.suspend()

    fun trimMemory(level: Int) {
        CoreRuntime.trimMemory(level)
        if (level >= ComponentCallbacks2.TRIM_MEMORY_UI_HIDDEN) imageLoader?.memoryCache?.clear()
        if (level >= ComponentCallbacks2.TRIM_MEMORY_BACKGROUND) prefetched.clear()
    }

    override fun onCleared() {
        playback.close()
        bridge?.stop()
        CoreRuntime.stop()
    }
}
