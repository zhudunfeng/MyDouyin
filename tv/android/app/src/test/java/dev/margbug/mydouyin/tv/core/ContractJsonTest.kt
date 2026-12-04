package dev.margbug.mydouyin.tv.core

import java.io.File
import kotlinx.serialization.KSerializer
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/** Every JSON example in docs/tv-core-contract.md must decode into the shell's models. */
class ContractJsonTest {
    /** 黄果模式及可配置链路在 Go 和 Android 之间完整往返。 */
    @Test
    fun huangguoModeAndRouteSettingsRoundTrip() {
        val card = CoreJson.decodeFromString(MediaCard.serializer(), """{"source":"huangguo","id":"42","title":"测试短剧"}""")
        assertEquals(Mode.HUANGGUO, card.source)
        val settings = CoreJson.decodeFromString(TvSettings.serializer(), """{"defaultMode":"huangguo","huangguoBaseUrl":"https://route.example","huangguoRoutes":[{"name":"测试线路","url":"https://route.example","kind":"content"}]}""")
        assertEquals("https://route.example", settings.huangguoBaseUrl)
        assertEquals("测试线路", settings.huangguoRoutes.single().name)
        assertEquals(settings, CoreJson.decodeFromString(TvSettings.serializer(), CoreJson.encodeToString(TvSettings.serializer(), settings)))
    }

    private val blocks: List<String> by lazy {
        val doc = generateSequence(File("").absoluteFile) { it.parentFile }
            .map { File(it, "docs/tv-core-contract.md") }
            .first { it.exists() }
            .readText()
        Regex("```json\\n(.*?)```", RegexOption.DOT_MATCHES_ALL).findAll(doc).map { it.groupValues[1] }.toList()
    }

    private fun <T> block(i: Int, s: KSerializer<T>): T = CoreJson.decodeFromString(s, blocks[i])

    @Test
    fun contractHasTheExpectedExamples() {
        assertEquals(13, blocks.size)
    }

    @Test
    fun startCoreConfigAndResult() {
        val cfg = block(0, CoreStartConfig.serializer())
        assertEquals("android-tv-uuid", cfg.deviceId)
        assertTrue(cfg.enableRemoteWeb)
        // Encoding writes the same field names back.
        val reencoded = CoreJson.parseToJsonElement(CoreJson.encodeToString(CoreStartConfig.serializer(), cfg)) as JsonObject
        assertEquals((CoreJson.parseToJsonElement(blocks[0]) as JsonObject).keys, reencoded.keys)

        val ready = CoreRuntime.parse(blocks[1])
        assertTrue(ready is CoreStart.Ready)
        assertEquals("http://127.0.0.1:43210", (ready as CoreStart.Ready).endpoint.apiBaseUrl)
        assertTrue(CoreRuntime.parse("""{"error":"bind: address in use"}""") is CoreStart.Failed)
    }

    @Test
    fun errorBody() {
        val e = block(2, ErrorBody.serializer()).error
        assertEquals("need_login", e.code)
        assertEquals(ErrorAction.LOGIN, e.action)
    }

    @Test
    fun domainModels() {
        val mode = block(3, ModeInfo.serializer())
        assertEquals(Mode.TVBOX, mode.id)
        assertEquals("#0EA5E9", mode.accentColor)

        val card = block(4, MediaCard.serializer())
        assertEquals(Mode.BILI, card.source)
        assertEquals(Aspect.LANDSCAPE, card.aspect)
        assertEquals(CoverFormat.AUTO, card.coverFormat)
        assertEquals(145, card.progressSec)

        val channels = block(5, ChannelsResponse.serializer()).channels
        assertEquals(listOf(ChannelKind.SHELVES, ChannelKind.LIVE), channels.map { it.kind })

        val feed = block(6, FeedPage.serializer())
        assertNull(feed.hero)
        assertEquals(Aspect.POSTER, feed.shelves.single().aspect)
        assertEquals("全部", feed.filters.single().options.single().label)

        val detail = block(7, Detail.serializer())
        assertNull("the contract's placeholder card {} is read as absent", detail.card)
        assertEquals(2700, detail.routes.single().episodes.single().durationSec)
        assertTrue(detail.canCollect)
    }

    @Test
    fun playRequestAndSession() {
        val req = block(8, PlayRequest.serializer())
        assertEquals(Mode.BILI, req.source)
        val session = block(9, PlaySession.serializer())
        assertEquals(StreamType.HLS, session.streamKind)
        assertEquals(DanmakuMode.VOD, session.danmaku.mode)
        assertTrue(session.subtitles.single().bilingual)
        assertEquals(SubtitleFormat.VTT, session.subtitles.single().format)
        assertEquals(1234L, session.actions.likeCount)
        assertNull(session.nextCard)
        // Round trip keeps the session intact.
        assertEquals(session, CoreJson.decodeFromString(PlaySession.serializer(), CoreJson.encodeToString(PlaySession.serializer(), session)))
    }

    @Test
    fun eventsAndBridgeFrames() {
        assertEquals(CoreEvent.RemoteSearch("三体", "all"), CoreEvent.parse(blocks[10]))
        val req = block(11, BridgeRequest.serializer())
        assertEquals("webview.eval", req.method)
        assertEquals(15000L, CoreJson.decodeFromJsonElement(WebEvalParams.serializer(), req.params).timeoutMs)
        val resp = block(12, BridgeResponse.serializer())
        assertEquals("req-1", resp.id)
        assertEquals("...", (resp.result as JsonObject)["value"]!!.jsonPrimitive.content)
    }

    @Test
    fun everyEventTypeParses() {
        val frames = mapOf(
            """{"type":"remote.open","payload":{"source":"youtube","id":"abc"}}""" to CoreEvent.RemoteOpen(Mode.YOUTUBE, "abc"),
            """{"type":"remote.source_added","payload":{"kind":"sub","name":"饭太硬"}}""" to CoreEvent.SourceAdded("sub", "饭太硬"),
            """{"type":"remote.proxy_updated","payload":{"proxyUrl":"http://10.0.0.2:7890"}}""" to CoreEvent.ProxyUpdated("http://10.0.0.2:7890"),
            """{"type":"remote.key","payload":{"key":"play_pause"}}""" to CoreEvent.RemoteKeyPressed("play_pause"),
            """{"type":"companion.status","payload":{"paired":true,"online":true,"peerName":"书房"}}""" to CoreEvent.CompanionChanged(true, true, "书房"),
            """{"type":"auth.updated","payload":{"mode":"bili","signedIn":true,"account":"u"}}""" to CoreEvent.AuthUpdated(Mode.BILI, true, "u"),
            """{"type":"toast","payload":{"message":"已添加","level":"warn"}}""" to CoreEvent.Toast("已添加", ToastLevel.WARN),
            """{"type":"future.thing","payload":{}}""" to CoreEvent.Unknown("future.thing"),
        )
        frames.forEach { (frame, expected) -> assertEquals(frame, expected, CoreEvent.parse(frame)) }

        val handoff = CoreEvent.parse("""{"type":"companion.handoff","payload":{"card":{"source":"tvbox","id":"m1","title":"三体"},"positionSec":600,"episode":3}}""")
        assertEquals(600, (handoff as CoreEvent.Handoff).positionSec)
        assertEquals(Mode.TVBOX, handoff.card.source)
        // A payload that does not fit its type is not fatal.
        assertTrue(CoreEvent.parse("""{"type":"remote.open","payload":{"id":1}}""") is CoreEvent.Unknown)
        assertTrue(CoreEvent.parse("not json") is CoreEvent.Unknown)
    }

    @Test
    fun danmakuAcceptsBilibiliNumbersAndStrings() {
        val page = CoreJson.decodeFromString(
            DanmakuPage.serializer(),
            """{"items":[{"timeSec":1.5,"text":"前方高能","color":16711680,"mode":5,"size":25},{"timeSec":2,"text":"hi","color":"#00ff00","mode":"scroll"}]}""",
        )
        assertEquals("16711680", page.items[0].color)
        assertEquals("5", page.items[0].mode)
        assertEquals("#00ff00", page.items[1].color)
    }

    /** Go encodes nil slices, maps and pointers as null, and empty strings for unset enums. */
    @Test
    fun goStyleNullsAndEmptyStrings() {
        val page = CoreJson.decodeFromString(
            FeedPage.serializer(),
            """{"hero":null,"shelves":[{"id":"s","title":"t","aspect":"","items":null,"hasMore":false,"cursor":""}],"items":null,"filters":null,"nextCursor":"","hasMore":false}""",
        )
        assertEquals(Aspect.LANDSCAPE, page.shelves.single().aspect)
        assertTrue(page.items.isEmpty())
        val card = CoreJson.decodeFromString(
            MediaCard.serializer(),
            """{"source":"tvbox","id":"a","coverFormat":"","aspect":"2:3","watchedAt":null,"extra":null,"episode":3}""",
        )
        assertEquals(CoverFormat.AUTO, card.coverFormat)
        assertEquals("1-based episode number → 0-based index", 2, card.episodeIndex)
        assertEquals(0, MediaCard(source = Mode.TVBOX, id = "x").episodeIndex)
    }

    /** PUT /api/v1/settings replaces the whole object: every core field must survive a round trip. */
    @Test
    fun settingsRoundTripTheCoreFieldNames() {
        val fromCore = """{"theme":"dark","proxyUrl":"","skipLive":true,"autoNext":false,"danmaku":true,"danmakuDensity":0.5,"danmakuSize":1.2,"danmakuOpacity":0.8,"danmakuArea":0.35,"danmakuBlock":["剧透"],"subtitles":true,"subtitleBilingual":false,"subtitleSize":1,"oledBlack":true,"skipIntroOutro":true,"tiktokRegion":"JP","defaultMode":"bili"}"""
        val s = CoreJson.decodeFromString(TvSettings.serializer(), fromCore)
        assertFalse(s.autoplayNext)
        assertTrue(s.oledPureBlack)
        assertEquals(listOf("剧透"), s.danmakuBlock)
        assertEquals(Mode.BILI, s.defaultMode)
        val back = CoreJson.parseToJsonElement(CoreJson.encodeToString(TvSettings.serializer(), s)) as JsonObject
        val core = CoreJson.parseToJsonElement(fromCore) as JsonObject
        assertEquals(core.keys, back.keys)
        // Go writes 1.0 as 1; compare numbers by value.
        core.forEach { (k, v) ->
            val a = (v as? kotlinx.serialization.json.JsonPrimitive)?.content?.toDoubleOrNull()
            val b = (back[k] as? kotlinx.serialization.json.JsonPrimitive)?.content?.toDoubleOrNull()
            if (a != null && b != null) assertEquals(k, a, b, 1e-6) else assertEquals(k, v, back[k])
        }
    }

    /** The core decodes `card.watchedAt` as Go `*time.Time`: an empty string would fail the whole report. */
    @Test
    fun progressReportNeverSendsAnEmptyTime() {
        val report = ProgressReport(sessionId = "s", source = Mode.BILI, id = "BV1", positionSec = 10, durationSec = 60, card = MediaCard(source = Mode.BILI, id = "BV1", title = "t"))
        val json = CoreJson.parseToJsonElement(CoreJson.encodeToString(ProgressReport.serializer(), report)) as JsonObject
        assertFalse((json["card"] as JsonObject).containsKey("watchedAt"))
        assertEquals("t", (json["card"] as JsonObject)["title"]!!.jsonPrimitive.content)
    }

    @Test
    fun tvboxSourcesCarrySkippedType3() {
        val s = CoreJson.decodeFromString(TvboxSources.serializer(), """{"subscriptions":[],"disks":null,"lives":[],"activeSubId":"","tmdbKey":"","sites":[],"skippedType3":["csp_XBPQ","csp_Bili"],"engineUrl":"","filterAds":true}""")
        assertEquals(listOf("csp_XBPQ", "csp_Bili"), s.skippedType3)
    }

    /** The core's webview.eval script is an expression; it is inlined (no eval, which CSP may block). */
    @Test
    fun webEvalScriptInlinesTheExpressionAndKeysTheCallback() {
        val js = "(async () => { return 1\n})().then(v => JSON.stringify(v));"
        val script = NativeReverseBridge.awaitScript("e7", js)
        assertTrue(script.contains("return (\n(async () => { return 1\n})().then(v => JSON.stringify(v))\n);"))
        assertTrue(script.contains("__mydouyinBridge.done(\"e7\""))
        assertFalse(script.contains("eval("))
    }

    @Test
    fun unknownFieldsAndMissingOptionalsAreTolerated() {
        val card = CoreJson.decodeFromString(MediaCard.serializer(), """{"source":"hongguo","id":"d1","aspect":"9:16","coverFormat":"heic","newField":42}""")
        assertEquals(Aspect.VERTICAL, card.aspect)
        assertEquals(CoverFormat.HEIC, card.coverFormat)
        assertFalse(card.isLive)
        val detail = CoreJson.decodeFromString(Detail.serializer(), """{"card":{"source":"renren","id":"r1","title":"t"},"routes":[]}""")
        assertEquals("r1", detail.card!!.id)
    }
}
