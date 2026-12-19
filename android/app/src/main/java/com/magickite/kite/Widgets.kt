package com.magickite.kite

import androidx.compose.foundation.Canvas
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.*
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.Path
import androidx.compose.ui.graphics.StrokeCap
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp

object K {
    val bg = Color(0xFF0B1220)
    val panel = Color(0xFF121A2B)
    val panel2 = Color(0xFF18223A)
    val line = Color(0xFF24304A)
    val text = Color(0xFFE6EBF5)
    val dim = Color(0xFF8B97B0)
    val cpu = Color(0xFF38BDF8)
    val mem = Color(0xFFA78BFA)
    val gpu = Color(0xFF34D399)
    val vram = Color(0xFFFBBF24)
    val hot = Color(0xFFF87171)
    val ok = Color(0xFF34D399)
    val warn = Color(0xFFFBBF24)
    fun temp(c: Double) = if (c >= 85) hot else if (c >= 70) warn else ok
}

val KiteColors = darkColorScheme(
    primary = K.cpu, onPrimary = Color(0xFF00243A), background = K.bg, surface = K.panel, surfaceVariant = K.panel2,
    onSurface = K.text, onBackground = K.text, onSurfaceVariant = K.dim, outline = K.line, error = K.hot,
    surfaceContainer = K.panel, surfaceContainerHigh = K.panel2, surfaceContainerHighest = K.panel2, surfaceContainerLow = K.panel,
)

@Composable
fun Section(title: String, modifier: Modifier = Modifier, trailing: @Composable (() -> Unit)? = null, content: @Composable ColumnScope.() -> Unit) {
    Column(
        modifier.fillMaxWidth().clip(RoundedCornerShape(14.dp)).background(K.panel).padding(14.dp),
    ) {
        Row(verticalAlignment = Alignment.CenterVertically) {
            Text(title.uppercase(), color = K.dim, fontSize = 12.sp, letterSpacing = 0.8.sp, modifier = Modifier.weight(1f))
            trailing?.invoke()
        }
        Spacer(Modifier.height(10.dp))
        content()
    }
}

@Composable
fun Dot(up: Boolean?) {
    Box(Modifier.size(9.dp).clip(CircleShape).background(when (up) { true -> K.ok; false -> K.hot; else -> K.dim }))
}

/** Ring gauge with the value in the middle. */
@Composable
fun Ring(label: String, pct: Double?, value: String, color: Color, sub: String = "", modifier: Modifier = Modifier) {
    Column(modifier, horizontalAlignment = Alignment.CenterHorizontally) {
        Box(contentAlignment = Alignment.Center, modifier = Modifier.size(78.dp)) {
            Canvas(Modifier.fillMaxSize().padding(4.dp)) {
                val sw = 8.dp.toPx()
                val arc = Size(size.width - sw, size.height - sw)
                val tl = Offset(sw / 2, sw / 2)
                drawArc(K.panel2, 135f, 270f, false, tl, arc, style = Stroke(sw, cap = StrokeCap.Round))
                if (pct != null) drawArc(color, 135f, 270f * (pct.coerceIn(0.0, 100.0) / 100).toFloat(), false, tl, arc, style = Stroke(sw, cap = StrokeCap.Round))
            }
            Text(value, fontWeight = FontWeight.SemiBold, fontSize = 17.sp, color = K.text)
        }
        Text(label, color = K.dim, fontSize = 12.sp)
        if (sub.isNotEmpty()) Text(sub, color = K.dim, fontSize = 10.sp, maxLines = 1, overflow = TextOverflow.Ellipsis)
    }
}

@Composable
fun Bar(pct: Double, color: Color, modifier: Modifier = Modifier) {
    Box(modifier.fillMaxWidth().height(5.dp).clip(RoundedCornerShape(3.dp)).background(K.panel2)) {
        Box(Modifier.fillMaxWidth((pct / 100).coerceIn(0.0, 1.0).toFloat()).fillMaxHeight().clip(RoundedCornerShape(3.dp)).background(color))
    }
}

@Composable
fun BarRow(label: String, pct: Double, right: String, color: Color) {
    Column(Modifier.padding(vertical = 4.dp)) {
        Row {
            Text(label, color = K.text, fontSize = 13.sp, modifier = Modifier.weight(1f), maxLines = 1, overflow = TextOverflow.Ellipsis)
            Text(right, color = K.dim, fontSize = 12.sp)
        }
        Spacer(Modifier.height(4.dp))
        Bar(pct, color)
    }
}

@Composable
fun KV(k: String, v: String, vColor: Color = K.text) {
    Row(Modifier.fillMaxWidth().padding(vertical = 3.dp)) {
        Text(k, color = K.dim, fontSize = 13.sp, modifier = Modifier.width(120.dp))
        Text(v, color = vColor, fontSize = 13.sp, modifier = Modifier.weight(1f))
    }
}

/** Line chart; values < 0 are gaps. max = null scales to the data. */
@Composable
fun LineChart(series: List<Pair<List<Double>, Color>>, max: Double?, fmt: (Double) -> String, modifier: Modifier = Modifier) {
    val top = max ?: ((series.flatMap { it.first }.maxOrNull() ?: 0.0).let { if (it <= 0) 1.0 else it * 1.15 })
    Box(modifier.fillMaxWidth().height(130.dp)) {
        Canvas(Modifier.fillMaxSize()) {
            val h = size.height; val w = size.width
            for (i in 0..2) { val y = 4f + (h - 8f) * i / 2f; drawLine(K.line, Offset(0f, y), Offset(w, y), 1f) }
            series.forEach { (d, color) ->
                if (d.size < 2) return@forEach
                val p = Path(); var pen = false
                d.forEachIndexed { i, v ->
                    if (v < 0) { pen = false; return@forEachIndexed }
                    val x = w * i / (d.size - 1); val y = 4f + (h - 8f) * (1 - (v / top).toFloat().coerceIn(0f, 1f))
                    if (pen) p.lineTo(x, y) else p.moveTo(x, y); pen = true
                }
                drawPath(p, color, style = Stroke(1.6.dp.toPx()))
            }
        }
        Text(fmt(top), color = K.dim, fontSize = 10.sp, modifier = Modifier.align(Alignment.TopStart).padding(start = 2.dp, top = 6.dp))
        Text(fmt(0.0), color = K.dim, fontSize = 10.sp, modifier = Modifier.align(Alignment.BottomStart).padding(start = 2.dp, bottom = 6.dp))
    }
}

@Composable
fun Legend(vararg items: Pair<String, Color>) {
    Row(horizontalArrangement = Arrangement.spacedBy(12.dp), modifier = Modifier.padding(top = 6.dp)) {
        items.forEach { (l, c) ->
            Row(verticalAlignment = Alignment.CenterVertically) {
                Box(Modifier.size(10.dp, 3.dp).background(c)); Spacer(Modifier.width(4.dp)); Text(l, color = K.dim, fontSize = 11.sp)
            }
        }
    }
}
