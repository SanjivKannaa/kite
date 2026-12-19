package com.magickite.kite

import android.graphics.BitmapFactory
import androidx.compose.foundation.Image
import androidx.compose.foundation.background
import androidx.compose.foundation.gestures.awaitEachGesture
import androidx.compose.foundation.gestures.awaitFirstDown
import androidx.compose.foundation.gestures.rememberTransformableState
import androidx.compose.foundation.gestures.transformable
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.*
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.ImageBitmap
import androidx.compose.ui.graphics.asImageBitmap
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.layout.onSizeChanged
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.unit.IntSize
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import androidx.compose.ui.window.Dialog
import androidx.compose.ui.window.DialogProperties
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import org.json.JSONArray
import org.json.JSONObject

/** Queues mouse/keyboard events and sends them in order; runs of pointer moves collapse to the latest one. */
class InputSender(private val m: Machine, scope: CoroutineScope, private val primary: () -> Boolean, private val onError: (String) -> Unit) {
    private val ch = Channel<JSONObject>(Channel.UNLIMITED)

    init {
        scope.launch {
            while (true) {
                val batch = mutableListOf(ch.receive())
                while (true) { batch += ch.tryReceive().getOrNull() ?: break }
                val out = JSONArray()
                batch.forEachIndexed { i, e ->
                    val nextIsMove = i + 1 < batch.size && batch[i + 1].optString("t") == "move"
                    if (!(e.optString("t") == "move" && nextIsMove)) out.put(e)
                }
                try { Api.input(m, out, primary()) } catch (e: Exception) { onError(e.message ?: "control failed") }
            }
        }
    }

    private fun ev(t: String, p: Offset? = null) = JSONObject().put("t", t).also { o -> p?.let { o.put("x", it.x.toDouble()).put("y", it.y.toDouble()) } }
    fun move(p: Offset) { ch.trySend(ev("move", p)) }
    fun click(p: Offset, button: String = "left") { ch.trySend(ev("click", p).put("b", button)) }
    fun down(p: Offset) { ch.trySend(ev("down", p).put("b", "left")) }
    fun up(p: Offset) { ch.trySend(ev("up", p).put("b", "left")) }
    fun scroll(p: Offset, notches: Int) { ch.trySend(ev("scroll", p).put("n", notches)) }
    fun text(s: String) { ch.trySend(ev("text").put("s", s)) }
    fun key(k: String) { ch.trySend(ev("key").put("k", k)) }
}

/**
 * Touch → PC mouse. Tap = left click, long press = right click, drag = left-button drag,
 * two fingers up/down = scroll wheel. [toPc] maps a touch point to 0..1 picture coordinates (null = outside).
 */
fun Modifier.remoteMouse(sender: InputSender, toPc: (Offset) -> Offset?): Modifier = pointerInput(sender) {
    awaitEachGesture {
        val first = awaitFirstDown(requireUnconsumed = false)
        val start = first.position
        var last = start
        var mode = 0 // 0 undecided, 1 drag, 2 scroll, 3 long-pressed
        var scrollY = 0f
        var scrollAcc = 0f
        val t0 = System.currentTimeMillis()
        while (true) {
            val wait = (500 - (System.currentTimeMillis() - t0)).coerceIn(1, 500)
            val ev = if (mode == 0) withTimeoutOrNull(wait) { awaitPointerEvent() } else awaitPointerEvent()
            if (ev == null) { // finger held still: right click
                mode = 3
                toPc(start)?.let { sender.click(it, "right") }
                continue
            }
            val pressed = ev.changes.filter { it.pressed }
            if (pressed.isEmpty()) { last = ev.changes.first().position; break }
            if (pressed.size >= 2) {
                val cy = pressed.map { it.position.y }.average().toFloat()
                if (mode != 2) {
                    if (mode == 1) toPc(last)?.let { sender.up(it) }
                    mode = 2; scrollY = cy
                } else {
                    scrollAcc += cy - scrollY; scrollY = cy
                    val notches = (scrollAcc / 40f).toInt()
                    if (notches != 0) {
                        scrollAcc -= notches * 40f
                        sender.scroll(toPc(start) ?: Offset(-1f, -1f), notches) // fingers down = page moves down = wheel up, like a phone
                    }
                }
            } else {
                val p = pressed[0].position
                if (mode == 0 && (p - start).getDistance() > viewConfiguration.touchSlop) {
                    mode = 1
                    toPc(start)?.let { sender.down(it) }
                }
                if (mode == 1) { last = p; toPc(p)?.let { sender.move(it) } }
            }
            ev.changes.forEach { it.consume() }
        }
        when (mode) {
            0 -> toPc(start)?.let { sender.click(it) }
            1 -> toPc(last)?.let { sender.up(it) }
        }
    }
}

/** Where a picture of size [img] sits inside a box of size [box] with ContentScale.Fit; maps touch → 0..1. */
fun fitMapper(box: IntSize, img: ImageBitmap?): (Offset) -> Offset? = { p ->
    if (img == null || box.width == 0 || box.height == 0) null else {
        val s = minOf(box.width.toFloat() / img.width, box.height.toFloat() / img.height)
        val w = img.width * s; val h = img.height * s
        val x0 = (box.width - w) / 2; val y0 = (box.height - h) / 2
        val nx = (p.x - x0) / w; val ny = (p.y - y0) / h
        if (nx in 0f..1f && ny in 0f..1f) Offset(nx, ny) else null
    }
}

/** Live view of the PC screen (and, if allowed, control of its mouse and keyboard). */
@Composable
fun ScreenView(m: Machine, canControl: Boolean) {
    var frame by remember { mutableStateOf<ImageBitmap?>(null) }
    var err by remember { mutableStateOf<String?>(null) }
    var ctlErr by remember { mutableStateOf<String?>(null) }
    var paused by remember { mutableStateOf(false) }
    var sharp by remember { mutableStateOf(false) }
    var primary by remember { mutableStateOf(false) }
    var control by remember { mutableStateOf(canControl) }
    var full by remember { mutableStateOf(false) }
    var fps by remember { mutableStateOf(0.0) }
    var kb by remember { mutableIntStateOf(0) }
    var boxSize by remember { mutableStateOf(IntSize.Zero) }
    val scope = rememberCoroutineScope()
    val sender = remember(m) { InputSender(m, scope, { primary }) { ctlErr = it } }

    LaunchedEffect(m, paused, sharp, primary) {
        if (paused) return@LaunchedEffect
        var last = System.nanoTime()
        while (true) {
            try {
                val bytes = Api.screen(m, if (sharp) 1920 else 1280, if (sharp) 75 else 55, primary)
                BitmapFactory.decodeByteArray(bytes, 0, bytes.size)?.let { frame = it.asImageBitmap() }
                val now = System.nanoTime()
                fps = fps * 0.7 + 0.3 * (1e9 / (now - last)); last = now
                kb = bytes.size / 1024
                err = null
                delay(30)
            } catch (e: Exception) {
                err = e.message ?: "can't get the screen"
                delay(2000)
            }
        }
    }
    LaunchedEffect(ctlErr) { if (ctlErr != null) { delay(5000); ctlErr = null } }

    Column(Modifier.fillMaxSize().verticalScroll(rememberScrollState()).padding(12.dp), verticalArrangement = Arrangement.spacedBy(10.dp)) {
        val f = frame
        if (control) LiveTyping(sender)
        Box(Modifier.fillMaxWidth().clip(RoundedCornerShape(12.dp)).background(Color.Black), contentAlignment = Alignment.Center) {
            if (f != null) {
                val gestures = if (control) Modifier.remoteMouse(sender, fitMapper(boxSize, f))
                    else Modifier.pointerInput(Unit) { awaitEachGesture { awaitFirstDown(); full = true } }
                Image(f, "PC screen", Modifier.fillMaxWidth().aspectRatio(f.width.toFloat() / f.height).onSizeChanged { boxSize = it }.then(gestures),
                    contentScale = ContentScale.Fit)
            } else Box(Modifier.fillMaxWidth().aspectRatio(16f / 9f), contentAlignment = Alignment.Center) {
                if (err == null) CircularProgressIndicator() else Text(err!!, color = K.hot, modifier = Modifier.padding(16.dp))
            }
        }
        Text(
            when {
                ctlErr != null -> "✗ $ctlErr"
                paused -> "Paused"
                err != null && f != null -> "Reconnecting… ($err)"
                control -> "%.1f fps · tap = click · hold = right-click · drag = drag · 2 fingers = scroll".format(fps)
                else -> "%.1f fps · %d KB/frame · tap the picture for full screen".format(fps, kb)
            }, color = if (ctlErr != null) K.hot else K.dim, fontSize = 12.sp,
        )
        Row(horizontalArrangement = Arrangement.spacedBy(8.dp), verticalAlignment = Alignment.CenterVertically) {
            FilledTonalIconButton(onClick = { paused = !paused }) { Icon(if (paused) Icons.Default.PlayArrow else Icons.Default.Pause, if (paused) "Resume" else "Pause") }
            FilledTonalIconButton(onClick = { full = true }, enabled = f != null) { Icon(Icons.Default.Fullscreen, "Full screen") }
            if (canControl) FilterChip(selected = control, onClick = { control = !control }, label = { Text("Control") },
                leadingIcon = { Icon(Icons.Default.Mouse, null, Modifier.size(16.dp)) })
            FilterChip(selected = sharp, onClick = { sharp = !sharp }, label = { Text("Sharp") })
            FilterChip(selected = primary, onClick = { primary = !primary }, label = { Text("Main") })
        }
        if (control) KeyChips(sender)
        Text(
            (if (canControl) "" else "Remote control is off in this PC's kite config. ") +
                "Exclusive-fullscreen games may show black (borderless/windowed is fine). The lock screen and admin (UAC) windows can't be seen or controlled.",
            color = K.dim, fontSize = 12.sp,
        )
    }

    if (full) {
        Dialog(onDismissRequest = { full = false }, properties = DialogProperties(usePlatformDefaultWidth = false)) {
            var scale by remember { mutableFloatStateOf(1f) }
            var offset by remember { mutableStateOf(Offset.Zero) }
            var fullSize by remember { mutableStateOf(IntSize.Zero) }
            val ts = rememberTransformableState { z, pan, _ ->
                scale = (scale * z).coerceIn(1f, 6f)
                offset = if (scale == 1f) Offset.Zero else offset + pan
            }
            val gestures = if (control) Modifier.remoteMouse(sender, fitMapper(fullSize, frame)) else Modifier.transformable(ts)
            Box(Modifier.fillMaxSize().background(Color.Black).onSizeChanged { fullSize = it }.then(gestures), contentAlignment = Alignment.Center) {
                frame?.let {
                    Image(it, "PC screen", Modifier.fillMaxSize().graphicsLayer(
                        scaleX = if (control) 1f else scale, scaleY = if (control) 1f else scale,
                        translationX = if (control) 0f else offset.x, translationY = if (control) 0f else offset.y), contentScale = ContentScale.Fit)
                }
                IconButton(onClick = { full = false }, modifier = Modifier.align(Alignment.TopEnd).padding(8.dp)) {
                    Icon(Icons.Default.Close, "Close", tint = Color.White)
                }
                Text(if (control) "Controlling the PC · rotate the phone for landscape" else "Pinch to zoom · rotate the phone for landscape",
                    color = Color(0x99FFFFFF), fontSize = 11.sp, modifier = Modifier.align(Alignment.BottomCenter).padding(12.dp))
            }
        }
    }
}

/**
 * Typing goes to the PC as you type: added characters are sent as text, removed ones as Backspace,
 * Enter on the phone keyboard sends Enter. Autocorrect is off so words aren't rewritten behind your back.
 */
@Composable
fun LiveTyping(sender: InputSender) {
    var value by remember { mutableStateOf("") }
    OutlinedTextField(
        value, { new ->
            val old = value
            when {
                new.startsWith(old) -> new.substring(old.length).takeIf { it.isNotEmpty() }?.let { sender.text(it) }
                old.startsWith(new) -> repeat(old.length - new.length) { sender.key("backspace") }
                else -> { // a suggestion replaced a word: undo the differing tail and type the new one
                    val common = old.commonPrefixWith(new).length
                    repeat(old.length - common) { sender.key("backspace") }
                    new.substring(common).takeIf { it.isNotEmpty() }?.let { sender.text(it) }
                }
            }
            value = if (new.length > 200) "" else new // keep the buffer small; the PC already has the text
        },
        Modifier.fillMaxWidth(),
        placeholder = { Text("Type here → goes straight to the PC") },
        leadingIcon = { Icon(Icons.Default.Keyboard, null) },
        singleLine = true,
        keyboardOptions = KeyboardOptions(autoCorrectEnabled = false, imeAction = ImeAction.Send),
        keyboardActions = KeyboardActions(onSend = { sender.key("enter"); value = "" }),
    )
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
fun KeyChips(sender: InputSender) {
    Section("Keys") {
        val keys = listOf(
            "Enter" to "enter", "⌫" to "backspace", "Esc" to "esc", "Tab" to "tab", "Space" to "space",
            "←" to "left", "↑" to "up", "↓" to "down", "→" to "right", "Del" to "delete",
            "Win" to "win", "Alt+Tab" to "alt+tab", "Win+D" to "win+d", "Ctrl+C" to "ctrl+c", "Ctrl+V" to "ctrl+v",
            "Ctrl+Z" to "ctrl+z", "Alt+F4" to "alt+f4", "Task Mgr" to "ctrl+shift+esc", "F11" to "f11",
        )
        FlowRow(horizontalArrangement = Arrangement.spacedBy(6.dp), verticalArrangement = Arrangement.spacedBy(6.dp)) {
            keys.forEach { (label, k) ->
                AssistChip(onClick = { sender.key(k) }, label = { Text(label, fontSize = 13.sp) })
            }
        }
    }
}
