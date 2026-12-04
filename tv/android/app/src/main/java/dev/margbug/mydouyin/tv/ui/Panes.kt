package dev.margbug.mydouyin.tv.ui

import androidx.compose.foundation.ExperimentalFoundationApi
import androidx.compose.foundation.background
import androidx.compose.foundation.gestures.LocalBringIntoViewSpec
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.BoxWithConstraints
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.LazyRow
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.foundation.lazy.grid.GridCells
import androidx.compose.foundation.lazy.grid.LazyVerticalGrid
import androidx.compose.foundation.lazy.grid.itemsIndexed
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.focus.focusRestorer
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.platform.LocalFocusManager
import androidx.compose.ui.platform.LocalSoftwareKeyboardController
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.unit.dp
import androidx.tv.material3.MaterialTheme
import androidx.tv.material3.Text
import dev.margbug.mydouyin.tv.core.Aspect
import dev.margbug.mydouyin.tv.core.Mode
import dev.margbug.mydouyin.tv.core.SearchResponse
import dev.margbug.mydouyin.tv.core.TvSettings
import dev.margbug.mydouyin.tv.core.WebLoginSite
import dev.margbug.mydouyin.tv.ui.theme.LocalAccent
import dev.margbug.mydouyin.tv.ui.theme.TvColors

// ------------------------------------------------------------------ search

private val LETTER_KEYS = ("ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789").map { it.toString() }

/** Remote keyboard (T9 pinyin initials or A–Z), candidates, and results per source. */
@OptIn(ExperimentalFoundationApi::class)
@Composable
fun SearchPane(vm: AppViewModel) {
    if (!LocalIsTv.current) {
        TouchSearchPane(vm)
        return
    }
    val s = vm.search
    Row(Modifier.fillMaxSize().padding(top = 8.dp), horizontalArrangement = Arrangement.spacedBy(24.dp)) {
        Column(Modifier.width(264.dp).focusRestorer(), verticalArrangement = Arrangement.spacedBy(10.dp)) {
            val shown = when (s.layout) {
                KeyboardLayout.T9 -> if (s.t9Digits.isEmpty()) "按数字键选首字母" else s.t9Digits.map { T9.KEYS[it.toString()].orEmpty().ifEmpty { it.toString() } }.joinToString(" ")
                KeyboardLayout.LETTERS -> s.text.ifEmpty { "输入拼音首字母或英文" }
            }
            Text(
                shown,
                style = MaterialTheme.typography.titleMedium,
                color = if (s.text.isEmpty() && s.t9Digits.isEmpty()) TvColors.textFaint else TvColors.text,
                maxLines = 1,
                modifier = Modifier.fillMaxWidth().background(TvColors.surface, RoundedCornerShape(10.dp)).padding(14.dp),
            )
            val keys = if (s.layout == KeyboardLayout.T9) T9.KEYS.keys.toList() else LETTER_KEYS
            val perRow = if (s.layout == KeyboardLayout.T9) 3 else 6
            keys.chunked(perRow).forEach { row ->
                Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                    row.forEach { k ->
                        TvSurface(
                            onClick = { vm.typeKey(k) },
                            modifier = Modifier.size(width = if (perRow == 3) 82.dp else 37.dp, height = if (perRow == 3) 54.dp else 37.dp),
                            shape = RoundedCornerShape(8.dp),
                        ) {
                            Column(Modifier.fillMaxSize(), verticalArrangement = Arrangement.Center, horizontalAlignment = Alignment.CenterHorizontally) {
                                Text(k, style = MaterialTheme.typography.titleSmall, color = TvColors.text)
                                if (perRow == 3) Text(T9.KEYS[k].orEmpty(), style = MaterialTheme.typography.labelSmall, color = TvColors.textDim)
                            }
                        }
                    }
                }
            }
            Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                PillButton("⌫", vm::backspace)
                PillButton("清空", vm::clearInput)
                PillButton(if (s.layout == KeyboardLayout.T9) "A–Z" else "T9", vm::toggleKeyboard)
            }
            Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                if (s.layout == KeyboardLayout.LETTERS) PillButton("搜索", { vm.submitSearch(s.text) }, selected = true)
                PillButton("手机输入", vm::openPhoneRemote, leading = "📱")
            }
        }
        val candidates = vm.candidates()
        LazyColumn(
            Modifier.width(200.dp).fillMaxHeight().focusRestorer(),
            verticalArrangement = Arrangement.spacedBy(8.dp),
            contentPadding = PaddingValues(vertical = 4.dp, horizontal = 4.dp),
        ) {
            item { Text(if (s.t9Digits.isEmpty() && s.text.isEmpty()) "热搜与最近" else "猜你想搜", style = MaterialTheme.typography.labelMedium, color = TvColors.textDim) }
            items(candidates, key = { it }) { word ->
                val recent = word in s.suggest.recent
                PillButton(
                    word,
                    { vm.submitSearch(word) },
                    Modifier.fillMaxWidth(),
                    leading = if (recent) "↺" else if (word in s.suggest.hot) "🔥" else null,
                )
            }
            if (s.suggest.recent.isNotEmpty()) item { PillButton("清空最近搜索", { vm.deleteRecent("") }) }
        }
        Box(Modifier.weight(1f).fillMaxHeight()) {
            when (val r = s.results) {
                null -> StatusMessage("挑一个词，或者用手机扫码输入")
                Load.Loading -> StatusMessage("正在搜索「${s.submitted}」…")
                is Load.Failed -> ErrorPane(vm, r.error) { vm.submitSearch(s.submitted) }
                is Load.Ready -> CompositionLocalProvider(LocalBringIntoViewSpec provides PivotSpec(0.4f)) {
                    LazyColumn(Modifier.fillMaxSize().focusRestorer(), verticalArrangement = Arrangement.spacedBy(16.dp), contentPadding = PaddingValues(bottom = 120.dp)) {
                        searchResultItems(vm, s.submitted, r.value)
                    }
                }
            }
        }
    }
}

private fun LazyListScope.searchResultItems(vm: AppViewModel, query: String, result: SearchResponse) {
    item { Text("「$query」的结果", style = MaterialTheme.typography.titleLarge, color = TvColors.text) }
    items(result.sections, key = { it.source.id }) { section ->
        Column {
            SectionTitle("${section.label} · ${section.items.size}")
            if (section.error.isNotEmpty()) {
                Text(section.error, style = MaterialTheme.typography.bodySmall, color = TvColors.textFaint)
            } else {
                LazyRow(horizontalArrangement = Arrangement.spacedBy(14.dp), contentPadding = PaddingValues(vertical = 8.dp, horizontal = 6.dp), modifier = Modifier.focusRestorer()) {
                    items(section.items, key = { "${it.source.id}:${it.id}" }) { card ->
                        val aspect = if (card.source.vertical || card.isVertical) Aspect.VERTICAL else card.aspect
                        MediaCardView(card, aspect, onClick = { vm.openCard(card, section.items) }, width = if (aspect == Aspect.LANDSCAPE) 160.dp else 104.dp)
                    }
                }
            }
        }
    }
}

@Composable
private fun TouchSearchPane(vm: AppViewModel) {
    val state = vm.search
    val keyboard = LocalSoftwareKeyboardController.current
    val focus = LocalFocusManager.current
    val accent = LocalAccent.current
    fun submit(word: String) {
        if (word.isBlank()) return
        if (word != state.text) vm.setSearchText(word)
        vm.submitSearch(word)
        keyboard?.hide()
        focus.clearFocus()
    }
    Column(Modifier.fillMaxSize().imePadding(), verticalArrangement = Arrangement.spacedBy(12.dp)) {
        Row(
            Modifier.fillMaxWidth().background(TvColors.surface, RoundedCornerShape(12.dp)).padding(horizontal = 12.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            BasicTextField(
                value = state.text,
                onValueChange = vm::setSearchText,
                modifier = Modifier.weight(1f).heightIn(min = 48.dp),
                singleLine = true,
                textStyle = MaterialTheme.typography.bodyLarge.copy(color = TvColors.text),
                cursorBrush = SolidColor(accent),
                keyboardOptions = KeyboardOptions(imeAction = ImeAction.Search),
                keyboardActions = KeyboardActions(onSearch = { submit(state.text) }),
                decorationBox = { field ->
                    Box(contentAlignment = Alignment.CenterStart) {
                        if (state.text.isEmpty()) Text("搜索视频、剧集或作者", color = TvColors.textDim, style = MaterialTheme.typography.bodyLarge)
                        field()
                    }
                },
            )
            if (state.text.isNotEmpty()) PillButton("清空", vm::clearInput)
            PillButton("搜索", { submit(state.text) }, selected = true)
        }
        LazyColumn(Modifier.fillMaxSize(), verticalArrangement = Arrangement.spacedBy(12.dp), contentPadding = PaddingValues(bottom = 20.dp)) {
            if (state.text.isBlank()) {
                if (state.suggest.recent.isNotEmpty()) item {
                    SearchWords("最近搜索", state.suggest.recent, ::submit)
                    PillButton("清空最近搜索", { vm.deleteRecent("") })
                }
                if (state.suggest.hot.isNotEmpty()) item { SearchWords("热搜", state.suggest.hot, ::submit) }
            } else if (state.suggest.suggestions.isNotEmpty()) {
                item { SearchWords("猜你想搜", state.suggest.suggestions, ::submit) }
            }
            when (val result = state.results) {
                null -> Unit
                Load.Loading -> item { StatusMessage("正在搜索「${state.submitted}」…") }
                is Load.Failed -> item { ErrorPane(vm, result.error) { vm.submitSearch(state.submitted) } }
                is Load.Ready -> searchResultItems(vm, state.submitted, result.value)
            }
        }
    }
}

@Composable
private fun SearchWords(title: String, words: List<String>, search: (String) -> Unit) {
    Text(title, style = MaterialTheme.typography.titleSmall, color = TvColors.textDim)
    LazyRow(horizontalArrangement = Arrangement.spacedBy(8.dp), contentPadding = PaddingValues(vertical = 8.dp)) {
        items(words.distinct(), key = { it }) { word -> PillButton(word, { search(word) }) }
    }
}

// ------------------------------------------------------------------ history

@OptIn(ExperimentalFoundationApi::class)
@Composable
fun HistoryPane(vm: AppViewModel) {
    val isTv = LocalIsTv.current
    Column(Modifier.fillMaxSize().padding(top = 8.dp)) {
        Row(verticalAlignment = Alignment.CenterVertically) {
            Text("继续观看 · 全来源同步", style = MaterialTheme.typography.headlineSmall, color = TvColors.text)
            Spacer(Modifier.width(16.dp))
            if (isTv) KeyHint("长按 OK", "删除记录")
            else Text("长按删除", style = MaterialTheme.typography.labelSmall, color = TvColors.textDim)
        }
        when (val h = vm.history) {
            Load.Loading -> StatusMessage("加载中…")
            is Load.Failed -> ErrorPane(vm, h.error, retry = vm::refreshHistory)
            is Load.Ready -> if (h.value.isEmpty()) {
                StatusMessage("还没有观看记录")
            } else {
                BoxWithConstraints(Modifier.fillMaxSize()) {
                    val columns = if (isTv) 4 else tabletColumns(maxWidth - 12.dp, cardWidth(Aspect.LANDSCAPE), 16.dp)
                    CompositionLocalProvider(LocalBringIntoViewSpec provides PivotSpec(0.4f)) {
                        LazyVerticalGrid(
                            GridCells.Fixed(columns),
                            Modifier.fillMaxSize().focusRestorer(),
                            contentPadding = PaddingValues(top = 16.dp, bottom = if (isTv) 120.dp else 20.dp, start = 6.dp, end = 6.dp),
                            horizontalArrangement = Arrangement.spacedBy(16.dp),
                            verticalArrangement = Arrangement.spacedBy(18.dp),
                        ) {
                            itemsIndexed(h.value, key = { i, c -> "${c.source.id}:${c.id}:$i" }) { i, card ->
                                val focusKey = "history/${card.source.id}/${card.id}/$i"
                                MediaCardView(
                                    card.copy(badge = card.badge.ifEmpty { vm.modeInfo(card.source).label }),
                                    Aspect.LANDSCAPE,
                                    width = null,
                                    onClick = { vm.openCard(card) },
                                    onLongClick = { vm.deleteHistory(card) },
                                    onFocused = { vm.onCardFocused(card, focusKey) },
                                    restoreFocus = vm.restoreFocusKey == focusKey,
                                    onRestored = { vm.restoreFocusKey = null },
                                )
                            }
                        }
                    }
                }
            }
        }
    }
}

// ------------------------------------------------------------------ settings

private fun <T> cycle(options: List<T>, current: T): T = options[(options.indexOf(current) + 1).mod(options.size)]

private fun pct(v: Float) = "${(v * 100).toInt()}%"

@OptIn(ExperimentalFoundationApi::class)
@Composable
fun SettingsPane(vm: AppViewModel) {
    val s = vm.settings
    val isTv = LocalIsTv.current
    fun set(t: (TvSettings) -> TvSettings) = vm.updateSettings(t)
    CompositionLocalProvider(LocalBringIntoViewSpec provides PivotSpec(0.4f)) {
        LazyColumn(Modifier.fillMaxSize().padding(top = 8.dp).focusRestorer(), verticalArrangement = Arrangement.spacedBy(8.dp), contentPadding = PaddingValues(bottom = if (isTv) 120.dp else 20.dp, end = if (isTv) 120.dp else 0.dp)) {
            item { Text("设置", style = MaterialTheme.typography.headlineSmall, color = TvColors.text) }
            item { SettingsHeader("播放") }
            item { SettingRow("自动连播下一集", onOff(s.autoplayNext)) { set { it.copy(autoplayNext = !it.autoplayNext) } } }
            item { SettingRow("跳过片头片尾", onOff(s.skipIntroOutro)) { set { it.copy(skipIntroOutro = !it.skipIntroOutro) } } }
            item { SettingRow("刷视频时跳过直播", onOff(s.skipLive)) { set { it.copy(skipLive = !it.skipLive) } } }
            item { SettingRow("竖屏氛围光", if (s.oledPureBlack) "OLED 纯黑" else "柔光") { set { it.copy(oledPureBlack = !it.oledPureBlack) } } }
            item { SettingsHeader("弹幕") }
            item { SettingRow("弹幕", onOff(s.danmakuEnabled)) { set { it.copy(danmakuEnabled = !it.danmakuEnabled) } } }
            item { SettingRow("密度", pct(s.danmakuDensity)) { set { it.copy(danmakuDensity = cycle(listOf(0.3f, 0.6f, 1f), it.danmakuDensity)) } } }
            item { SettingRow("字号", pct(s.danmakuFontScale)) { set { it.copy(danmakuFontScale = cycle(listOf(0.8f, 1f, 1.2f, 1.4f), it.danmakuFontScale)) } } }
            item { SettingRow("不透明度", pct(s.danmakuOpacity)) { set { it.copy(danmakuOpacity = cycle(listOf(0.5f, 0.7f, 0.85f, 1f), it.danmakuOpacity)) } } }
            item { SettingRow("显示区域", "顶部 ${pct(s.danmakuArea)}") { set { it.copy(danmakuArea = cycle(listOf(0.25f, 0.35f, 0.5f, 1f), it.danmakuArea)) } } }
            item { SettingsHeader("字幕") }
            item { SettingRow("字幕", onOff(s.subtitlesEnabled)) { set { it.copy(subtitlesEnabled = !it.subtitlesEnabled) } } }
            item { SettingRow("中英双语", onOff(s.subtitlesBilingual)) { set { it.copy(subtitlesBilingual = !it.subtitlesBilingual) } } }
            item { SettingRow("字号", pct(s.subtitleFontScale)) { set { it.copy(subtitleFontScale = cycle(listOf(0.8f, 1f, 1.2f, 1.5f), it.subtitleFontScale)) } } }
            item { SettingsHeader("网络与地区") }
            item { SettingRow("代理", s.proxyUrl.ifEmpty { "跟随系统" } + " · 用手机修改") { vm.openPhoneRemote() } }
            item { SettingRow("TikTok 地区", s.tiktokRegion) { set { it.copy(tiktokRegion = cycle(listOf("US", "JP", "GB", "SG", "TW", "KR", "DE"), it.tiktokRegion)) } } }
            item { SettingRow("启动时进入", vm.modeInfo(s.defaultMode).label) { set { it.copy(defaultMode = cycle(Mode.entries, it.defaultMode)) } } }
            item { SettingsHeader("黄果短剧线路") }
            item { HuangguoRouteSettings(vm) }
            item { SettingsHeader("账号") }
            items(Mode.entries.filter { it != Mode.TVBOX && it != Mode.HUANGGUO }, key = { "acct-${it.id}" }) { m -> // MyTV 和黄果均没有已接入的账号。
                val st = vm.auth.modes[m.id]
                val info = vm.modeInfo(m)
                val signedIn = st?.signedIn ?: info.signedIn
                val action = when {
                    signedIn -> "已登录 ${st?.account.orEmpty()} · ${if (isTv) "OK 退出" else "退出"}"
                    isTv -> "未登录 · OK 扫码"
                    WebLoginSite.forMode(m) != null -> "未登录 · 网页登录"
                    else -> "未登录 · 扫码登录"
                }
                SettingRow(info.label, action) {
                    if (signedIn) vm.logout(m) else vm.startLogin(m, preferWeb = !isTv)
                }
            }
        }
    }
}

private fun onOff(v: Boolean) = if (v) "开" else "关"

@Composable
private fun SettingsHeader(text: String) {
    Text(text, style = MaterialTheme.typography.titleMedium, color = LocalAccent.current, modifier = Modifier.padding(top = 14.dp, bottom = 2.dp))
}

@Composable
private fun SettingRow(label: String, value: String, onClick: () -> Unit) {
    TvSurface(onClick = onClick, modifier = Modifier.fillMaxWidth().height(52.dp), shape = RoundedCornerShape(12.dp)) {
        Row(Modifier.fillMaxSize().padding(horizontal = 18.dp), verticalAlignment = Alignment.CenterVertically) {
            Text(label, style = MaterialTheme.typography.bodyLarge, color = TvColors.text, modifier = Modifier.weight(1f))
            Text(value, style = MaterialTheme.typography.bodyMedium, color = TvColors.textDim)
        }
    }
}

// ------------------------------------------------------------------ companion

@Composable
fun CompanionPane(vm: AppViewModel) {
    val c = vm.companion
    val pairing = vm.pairing
    Column(Modifier.fillMaxSize().padding(top = 8.dp, end = if (LocalIsTv.current) 80.dp else 0.dp).focusRestorer(), verticalArrangement = Arrangement.spacedBy(14.dp)) {
        Text("桌面 / NAS 伴侣", style = MaterialTheme.typography.headlineSmall, color = TvColors.text)
        Text(
            "电脑上的 MyDouyin 打开「客厅伴侣服务」后，电视可以一键同步订阅、登录与观看记录，并把 YouTube 签名、抖音/TikTok 签名和 MyTV 引擎交给电脑来跑。电脑关机时电视照常单机使用。",
            style = MaterialTheme.typography.bodyMedium,
            color = TvColors.textDim,
        )
        Row(
            Modifier.background(TvColors.surface, RoundedCornerShape(14.dp)).padding(18.dp).fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Box(Modifier.size(12.dp).background(if (c.online) TvColors.ok else if (c.paired) Color(0xFFFFB020) else TvColors.textFaint, RoundedCornerShape(6.dp)))
            Spacer(Modifier.width(12.dp))
            Column(Modifier.weight(1f)) {
                Text(
                    when {
                        c.online -> "已连接 ${c.peerName}"
                        c.paired -> "已配对 ${c.peerName}，当前离线"
                        else -> "未配对"
                    },
                    style = MaterialTheme.typography.titleMedium,
                    color = TvColors.text,
                )
                if (c.capabilities.isNotEmpty()) Text("能力：" + c.capabilities.joinToString(" · "), style = MaterialTheme.typography.bodySmall, color = TvColors.textDim)
                if (c.lastSyncAt.isNotEmpty()) Text("上次同步：${c.lastSyncAt}", style = MaterialTheme.typography.bodySmall, color = TvColors.textDim)
            }
            if (c.paired) {
                PillButton("立即同步", vm::syncCompanion, selected = true)
                Spacer(Modifier.width(10.dp))
                PillButton("解除配对", vm::unpairCompanion)
            }
        }
        if (pairing != null) {
            PairingPad(vm, pairing)
            return@Column
        }
        PillButton(if (vm.peers == Load.Loading) "正在搜索局域网…" else "搜索局域网里的电脑", vm::discoverCompanions, leading = "⌕")
        when (val p = vm.peers) {
            null, Load.Loading -> Unit
            is Load.Failed -> Text(p.error.message, color = TvColors.danger)
            is Load.Ready -> if (p.value.isEmpty()) {
                Text("没找到。确认电脑和电视在同一个 Wi-Fi，并已开启「客厅伴侣服务」。", style = MaterialTheme.typography.bodyMedium, color = TvColors.textDim)
            } else {
                LazyRow(horizontalArrangement = Arrangement.spacedBy(12.dp), contentPadding = PaddingValues(4.dp)) {
                    items(p.value, key = { "${it.host}:${it.port}" }) { peer ->
                        TvSurface(onClick = { vm.beginPairing(peer) }, modifier = Modifier.size(width = 220.dp, height = 84.dp), shape = RoundedCornerShape(14.dp)) {
                            Column(Modifier.padding(14.dp)) {
                                Text(peer.name.ifEmpty { peer.host }, style = MaterialTheme.typography.titleSmall, color = TvColors.text)
                                Text("${peer.host}:${peer.port} · ${peer.version}", style = MaterialTheme.typography.labelSmall, color = TvColors.textDim)
                            }
                        }
                    }
                }
            }
        }
    }
}

/** 6-digit pairing code typed with the D-pad (and the number keys on remotes that have them). */
@Composable
private fun PairingPad(vm: AppViewModel, p: PairUi) {
    Column(verticalArrangement = Arrangement.spacedBy(10.dp)) {
        Text("输入「${p.peer.name.ifEmpty { p.peer.host }}」上显示的 6 位配对码", style = MaterialTheme.typography.titleMedium, color = TvColors.text)
        Row(horizontalArrangement = Arrangement.spacedBy(10.dp)) {
            (0 until 6).forEach { i ->
                Text(
                    p.code.getOrNull(i)?.toString() ?: "",
                    style = MaterialTheme.typography.headlineMedium,
                    color = TvColors.text,
                    textAlign = TextAlign.Center,
                    modifier = Modifier.size(width = 52.dp, height = 64.dp).background(TvColors.surface, RoundedCornerShape(10.dp)).padding(top = 10.dp),
                )
            }
        }
        if (p.error.isNotEmpty()) Text(p.error, color = TvColors.danger, style = MaterialTheme.typography.bodySmall)
        if (p.busy) Text("正在配对…", color = TvColors.textDim, style = MaterialTheme.typography.bodySmall)
        listOf(listOf("1", "2", "3", "4", "5"), listOf("6", "7", "8", "9", "0", "⌫")).forEach { row ->
            Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                row.forEach { d -> PillButton(d, { vm.pairDigit(d) }) }
            }
        }
        PillButton("取消", vm::cancelPairing)
    }
}
