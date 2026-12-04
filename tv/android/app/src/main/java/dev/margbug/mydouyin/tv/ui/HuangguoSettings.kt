package dev.margbug.mydouyin.tv.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.unit.dp
import androidx.tv.material3.MaterialTheme
import androidx.tv.material3.Text
import dev.margbug.mydouyin.tv.core.HuangguoRoute
import dev.margbug.mydouyin.tv.ui.theme.TvColors

/** 在设置页面手动切换和编辑黄果线路，公开解析器负责地址校验。 */
@Composable
fun HuangguoRouteSettings(vm: AppViewModel) {
    val settings = vm.settings
    var editing by rememberSaveable { mutableStateOf(false) }
    var draft by rememberSaveable { mutableStateOf("") }
    Column(Modifier.fillMaxWidth(), verticalArrangement = Arrangement.spacedBy(8.dp)) {
        Text("当前：${settings.huangguoBaseUrl.ifEmpty { "内置主线路" }}", style = MaterialTheme.typography.bodyMedium, color = TvColors.textDim)
        settings.huangguoRoutes.filter { it.kind != "publication" }.forEach { route ->
            PillButton(
                route.name.ifEmpty { route.url },
                { vm.updateHuangguoRoutes(settings.huangguoRoutes, route.url) },
                selected = route.url == settings.huangguoBaseUrl,
            )
        }
        if (!editing) {
            PillButton("编辑线路地址", {
                draft = settings.huangguoRoutes.joinToString("\n") { "${it.name}|${it.url}|${it.kind}" }
                editing = true
            })
        } else {
            Text("每行一个：名称|https://地址|content、entry 或 publication", style = MaterialTheme.typography.bodySmall, color = TvColors.textDim)
            BasicTextField(
                value = draft,
                onValueChange = { draft = it },
                modifier = Modifier.fillMaxWidth().background(TvColors.surface, RoundedCornerShape(10.dp)).padding(14.dp),
                textStyle = MaterialTheme.typography.bodyMedium.copy(color = TvColors.text),
                cursorBrush = SolidColor(TvColors.text),
                minLines = 4,
            )
            Row(horizontalArrangement = Arrangement.spacedBy(10.dp)) {
                PillButton("保存线路", {
                    val routes = draft.lineSequence().filter { it.isNotBlank() }.map { line ->
                        val parts = line.split('|', limit = 3)
                        HuangguoRoute(
                            name = if (parts.size > 1) parts[0].trim() else "",
                            url = parts.getOrElse(1) { parts[0] }.trim(),
                            kind = parts.getOrElse(2) { "content" }.trim(),
                        )
                    }.toList()
                    val selected = settings.huangguoBaseUrl.takeIf { current -> routes.any { it.url == current && it.kind != "publication" } }
                        ?: routes.firstOrNull { it.kind != "publication" }?.url.orEmpty()
                    vm.updateHuangguoRoutes(routes, selected)
                    editing = false
                })
                PillButton("取消编辑", { editing = false })
            }
        }
    }
}
