package com.magickite.kite

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.ArrowBack
import androidx.compose.material.icons.filled.*
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch

/** A pending confirmation: title, text, what to do on yes. */
data class Ask(val title: String, val text: String, val run: suspend () -> Unit)

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun DetailScreen(m: Machine, onBack: () -> Unit) {
    var info by remember { mutableStateOf<Info?>(null) }
    var snap by remember { mutableStateOf<Snap?>(null) }
    var hist by remember { mutableStateOf<History?>(null) }
    var histTick by remember { mutableIntStateOf(0) }
    var procs by remember { mutableStateOf<List<Proc>>(emptyList()) }
    var cts by remember { mutableStateOf<List<Container>>(emptyList()) }
    var err by remember { mutableStateOf<String?>(null) }
    var tab by remember { mutableIntStateOf(0) }
    var ask by remember { mutableStateOf<Ask?>(null) }
    val snack = remember { SnackbarHostState() }
    val scope = rememberCoroutineScope()

    fun say(msg: String) { scope.launch { snack.currentSnackbarData?.dismiss(); snack.showSnackbar(msg) } }

    LaunchedEffect(m) {
        while (info == null) {
            try { info = Api.info(m); err = null } catch (e: Exception) { err = e.message ?: "can't connect"; delay(3000) }
        }
        while (true) {
            try {
                snap = Api.metrics(m)
                val h = hist
                val since = h?.t?.lastOrNull() ?: 0L
                val nh = Api.history(m, since)
                if (h == null) hist = nh else { h.append(nh); hist = History(h.t.toMutableList(), h.cols.mapValues { it.value.toMutableList() }.toMutableMap()) }
                histTick++
                err = null
            } catch (e: Exception) { err = e.message ?: "connection lost" }
            delay(2000)
        }
    }
    val i = info
    val tabs = buildList { add("Overview"); if (i?.screen == true) add("Screen"); add("Control"); add("Processes"); if (i?.docker == true) add("Containers"); if (i?.funnel == true) add("Public") }
    val cur = tabs.getOrNull(tab) ?: "Overview"

    LaunchedEffect(m, cur) {
        if (cur != "Processes") return@LaunchedEffect
        while (true) { runCatching { procs = Api.processes(m) }; delay(4000) }
    }
    LaunchedEffect(m, cur) {
        if (cur != "Containers") return@LaunchedEffect
        while (true) { runCatching { cts = Api.containers(m) }; delay(8000) }
    }

    Scaffold(
        containerColor = K.bg,
        snackbarHost = { SnackbarHost(snack) },
        topBar = {
            Column {
                TopAppBar(
                    title = {
                        Column {
                            Text(m.name, fontWeight = FontWeight.SemiBold)
                            Text(snap?.let { "${it.platform} · up ${fmtUptime(it.uptime)}" } ?: err ?: "connecting…",
                                fontSize = 12.sp, color = if (err != null) K.hot else K.dim, maxLines = 1, overflow = TextOverflow.Ellipsis)
                        }
                    },
                    navigationIcon = { IconButton(onClick = onBack) { Icon(Icons.AutoMirrored.Filled.ArrowBack, "Back") } },
                    actions = { Dot(if (err == null && snap != null) true else if (err != null) false else null); Spacer(Modifier.width(16.dp)) },
                    colors = TopAppBarDefaults.topAppBarColors(containerColor = K.panel),
                )
                if (i != null) ScrollableTabRow(selectedTabIndex = tab.coerceAtMost(tabs.size - 1), containerColor = K.panel, edgePadding = 8.dp) {
                    tabs.forEachIndexed { idx, t -> Tab(selected = tab == idx, onClick = { tab = idx }, text = { Text(t) }) }
                }
            }
        },
    ) { pad ->
        val s = snap
        Box(Modifier.padding(pad).fillMaxSize()) {
            if (i == null || s == null) {
                Column(Modifier.fillMaxSize().padding(24.dp), verticalArrangement = Arrangement.Center, horizontalAlignment = Alignment.CenterHorizontally) {
                    if (err == null) CircularProgressIndicator() else Text("Can't reach ${m.name}\n$err", color = K.hot)
                }
            } else when (cur) {
                "Overview" -> Overview(i, s, hist, histTick)
                "Screen" -> ScreenView(m, i.control)
                "Control" -> Control(i) { a ->
                    val go: suspend () -> Unit = {
                        try {
                            val j = Api.action(m, a.id)
                            say(if (!j.done) "${a.label}: running in the background" else (if (j.ok) "✓ " else "✗ ") + a.label + (j.output.trim().takeLast(300).let { if (it.isNotEmpty()) "\n$it" else "" }))
                        } catch (e: Exception) { say("✗ ${a.label}: ${e.message}") }
                    }
                    if (a.confirm) ask = Ask("${a.label}?", "Run “${a.label}” on ${m.name}.", go) else scope.launch { go() }
                }
                "Processes" -> Processes(procs, i.allowKill) { p ->
                    ask = Ask("End ${p.name}?", "Unsaved work in ${p.name} (pid ${p.pid}) will be lost.") {
                        try { Api.kill(m, p.pid); say("Ended ${p.name}"); procs = Api.processes(m) } catch (e: Exception) { say("✗ ${e.message}") }
                    }
                }
                "Public" -> PublicAccess(m, ::say) { a -> ask = a }
                "Containers" -> Containers(cts) { c, verb ->
                    val go: suspend () -> Unit = {
                        say("$verb ${c.name}…")
                        try { Api.containerAction(m, c.id, verb); say("✓ $verb ${c.name}"); cts = Api.containers(m) } catch (e: Exception) { say("✗ ${e.message}") }
                    }
                    if (verb == "start") scope.launch { go() } else ask = Ask("${verb.replaceFirstChar { it.uppercase() }} ${c.name}?", "Container ${c.name} on ${m.name}.", go)
                }
            }
        }
    }
    ask?.let { a ->
        AlertDialog(onDismissRequest = { ask = null }, title = { Text(a.title) }, text = { Text(a.text) },
            confirmButton = { TextButton(onClick = { ask = null; scope.launch { a.run() } }) { Text("Yes", color = K.hot) } },
            dismissButton = { TextButton(onClick = { ask = null }) { Text("Cancel") } })
    }
}

@Composable
fun Overview(i: Info, s: Snap, h: History?, @Suppress("UNUSED_PARAMETER") tick: Int) {
    val g = s.gpu
    LazyColumn(contentPadding = PaddingValues(12.dp), verticalArrangement = Arrangement.spacedBy(12.dp)) {
        item {
            Section("Now") {
                Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.SpaceBetween) {
                    Ring("CPU", s.cpu, "${s.cpu.toInt()}%", K.cpu, "${s.cores}C/${s.threads}T", Modifier.weight(1f))
                    Ring("RAM", s.memPct, "${s.memPct.toInt()}%", K.mem, "${fmtBytes(s.memUsed)} / ${fmtBytes(s.memTotal)}", Modifier.weight(1f))
                    if (g != null) Ring("GPU", g.util, "${g.util.toInt()}%", K.gpu, "", Modifier.weight(1f))
                    if (g != null && (g.vramPct != null || g.memUsedMB > 0))
                        Ring("VRAM", g.vramPct, g.vramPct?.let { "${it.toInt()}%" } ?: fmtBytes(g.memUsedMB * 1048576), K.vram,
                            if (g.memTotalMB > 0) fmtBytes(g.memTotalMB * 1048576) else "", Modifier.weight(1f))
                    else if (s.battery != null) Ring("Battery", s.battery.percent, "${s.battery.percent.toInt()}%",
                        if (s.battery.percent < 20) K.hot else K.ok, s.battery.status, Modifier.weight(1f))
                }
                Spacer(Modifier.height(10.dp))
                Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                    s.cpuTemp?.let { Chip("CPU ${it.toInt()}°", K.temp(it)) }
                    g?.tempC?.let { Chip("GPU ${it.toInt()}°", K.temp(it)) }
                    g?.powerW?.let { Chip("${it.toInt()} W", K.dim) }
                    s.load?.let { Chip("load ${it.firstOrNull()}", K.dim) }
                }
                Spacer(Modifier.height(6.dp))
                Text("↓ ${fmtRate(s.netIn)}  ↑ ${fmtRate(s.netOut)}   ·   disk R ${fmtRate(s.diskR)}  W ${fmtRate(s.diskW)}", color = K.dim, fontSize = 12.sp)
            }
        }
        val gp = s.gpuProc; val fg = s.foreground
        if (i.isPC && (gp != null || fg != null)) item {
            Section("Playing / in front") {
                if (gp != null) Text("🎮 ${gp.name.ifEmpty { "pid ${gp.pid}" }} — ${gp.gpu.toInt()}% GPU", color = K.gpu, fontWeight = FontWeight.SemiBold)
                if (fg != null && fg.name.isNotEmpty()) Text("Foreground: ${fg.name}${if (fg.title.isNotEmpty()) " — " + fg.title.take(70) else ""}", color = K.dim, fontSize = 13.sp)
            }
        }
        if (h != null && h.t.size > 1) {
            item {
                val mins = ((h.t.last() - h.t.first()) / 60000).toInt()
                Section("Load", trailing = { Text("last $mins min", color = K.dim, fontSize = 11.sp) }) {
                    val series = mutableListOf(h.col("cpu") to K.cpu, h.col("mem") to K.mem)
                    val leg = mutableListOf("CPU" to K.cpu, "RAM" to K.mem)
                    if (h.has("gpu")) { series += h.col("gpu") to K.gpu; leg += "GPU" to K.gpu }
                    if (h.has("vram")) { series += h.col("vram") to K.vram; leg += "VRAM" to K.vram }
                    LineChart(series, 100.0, { "${it.toInt()}%" })
                    Legend(*leg.toTypedArray())
                }
            }
            if (h.has("cpuT") || h.has("gpuT")) item {
                Section("Temperatures") {
                    LineChart(listOf(h.col("cpuT") to K.cpu, h.col("gpuT") to K.gpu), null, { "${it.toInt()}°" })
                    Legend(*buildList { if (h.has("cpuT")) add("CPU °C" to K.cpu); if (h.has("gpuT")) add("GPU °C" to K.gpu) }.toTypedArray())
                }
            }
            item {
                Section("Network") {
                    LineChart(listOf(h.col("netIn") to K.cpu, h.col("netOut") to K.vram), null, { fmtRate(it) })
                    Legend("Down" to K.cpu, "Up" to K.vram)
                }
            }
        }
        if (g != null) item {
            Section("GPU") {
                KV("Model", g.name)
                KV("Load", "${g.util}%")
                if (g.memTotalMB > 0) KV("VRAM", "${fmtBytes(g.memUsedMB * 1048576)} / ${fmtBytes(g.memTotalMB * 1048576)}")
                else if (g.memUsedMB > 0) KV("VRAM used", fmtBytes(g.memUsedMB * 1048576))
                g.tempC?.let { KV("Temperature", "$it °C", K.temp(it)) }
                g.powerW?.let { KV("Power", "$it W" + (g.powerLimitW?.let { l -> " / $l W" } ?: "")) }
                g.clockMHz?.let { KV("Core clock", "${it.toInt()} MHz") }
                g.memClockMHz?.let { KV("Memory clock", "${it.toInt()} MHz") }
                g.fanPct?.let { KV("Fan", "${it.toInt()}%") }
            }
        }
        item {
            Section("CPU cores") {
                s.perCore.chunked(2).forEachIndexed { row, pair ->
                    Row(horizontalArrangement = Arrangement.spacedBy(12.dp)) {
                        pair.forEachIndexed { k, v -> Box(Modifier.weight(1f)) { BarRow("Core ${row * 2 + k}", v, "${v.toInt()}%", K.cpu) } }
                        if (pair.size == 1) Spacer(Modifier.weight(1f))
                    }
                }
            }
        }
        item {
            Section("Disks") {
                s.disks.forEach { d -> BarRow(d.mount, d.percent, "${fmtBytes(d.used)} / ${fmtBytes(d.total)} · ${d.percent.toInt()}%", if (d.percent > 90) K.hot else if (d.percent > 80) K.warn else K.cpu) }
                if (s.swapTotal > 0) BarRow("Swap", s.swapUsed * 100.0 / s.swapTotal, "${fmtBytes(s.swapUsed)} / ${fmtBytes(s.swapTotal)}", K.mem)
            }
        }
        item {
            Section("Sensors") {
                if (s.temps.isEmpty() && s.fans.isEmpty())
                    Text(if (i.isPC) "No temperature sensors. For CPU temperature and fans on Windows, run LibreHardwareMonitor with Options → Remote Web Server on (port 8085)." else "–", color = K.dim, fontSize = 13.sp)
                s.temps.forEach { (l, c) -> KV(l, "${c.toInt()} °C", K.temp(c)) }
                s.fans.forEach { (l, r) -> KV(l, "${r.toInt()} rpm") }
            }
        }
        item {
            Section("System") {
                KV("Host", s.hostname); KV("OS", s.platform); KV("Kernel", s.kernel); KV("CPU", s.cpuModel)
                if (s.mhz > 0) KV("Clock", "${s.mhz.toInt()} MHz")
                s.load?.let { KV("Load avg", it.joinToString(" · ")) }
                s.battery?.let { KV("Battery", "${it.percent.toInt()}% · ${it.status}") }
            }
        }
    }
}

@Composable
fun Chip(text: String, color: androidx.compose.ui.graphics.Color) {
    Text(text, color = color, fontSize = 12.sp, modifier = Modifier.clip(RoundedCornerShape(999.dp)).background(K.panel2).padding(horizontal = 10.dp, vertical = 4.dp))
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
fun Control(i: Info, onRun: (ActionDef) -> Unit) {
    LazyColumn(contentPadding = PaddingValues(12.dp), verticalArrangement = Arrangement.spacedBy(12.dp)) {
        if (i.actions.isEmpty()) item {
            Section("Actions") { Text("No actions on this machine. Add some to the \"actions\" list in its kite config.", color = K.dim, fontSize = 13.sp) }
        }
        i.actions.groupBy { it.group }.forEach { (group, acts) ->
            item {
                Section(group) {
                    if (group == "Media") {
                        Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.SpaceEvenly) {
                            acts.forEach { a ->
                                FilledTonalIconButton(onClick = { onRun(a) }, modifier = Modifier.size(52.dp)) { Icon(mediaIcon(a.id), a.label) }
                            }
                        }
                    } else FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                        acts.forEach { a ->
                            if (a.confirm) OutlinedButton(onClick = { onRun(a) }) { Icon(actionIcon(a.id), null, Modifier.size(18.dp)); Spacer(Modifier.width(6.dp)); Text(a.label) }
                            else FilledTonalButton(onClick = { onRun(a) }) { Icon(actionIcon(a.id), null, Modifier.size(18.dp)); Spacer(Modifier.width(6.dp)); Text(a.label) }
                        }
                    }
                }
            }
        }
    }
}

fun mediaIcon(id: String) = when (id) {
    "media-playpause" -> Icons.Default.PlayArrow
    "media-prev" -> Icons.Default.SkipPrevious
    "media-next" -> Icons.Default.SkipNext
    "vol-down" -> Icons.Default.VolumeDown
    "vol-up" -> Icons.Default.VolumeUp
    "vol-mute" -> Icons.Default.VolumeOff
    else -> Icons.Default.MusicNote
}

fun actionIcon(id: String) = when {
    id == "lock" -> Icons.Default.Lock
    id == "sleep" -> Icons.Default.Bedtime
    id == "restart" -> Icons.Default.RestartAlt
    id == "shutdown" -> Icons.Default.PowerSettingsNew
    id == "monitor-off" -> Icons.Default.DesktopAccessDisabled
    id == "shutdown-cancel" -> Icons.Default.Cancel
    id.contains("up") -> Icons.Default.PlayCircle
    id.contains("down") -> Icons.Default.StopCircle
    else -> Icons.Default.Bolt
}

@Composable
fun Processes(ps: List<Proc>, allowKill: Boolean, onKill: (Proc) -> Unit) {
    if (ps.isEmpty()) { Box(Modifier.fillMaxSize(), contentAlignment = Alignment.Center) { CircularProgressIndicator() }; return }
    LazyColumn(contentPadding = PaddingValues(12.dp), verticalArrangement = Arrangement.spacedBy(6.dp)) {
        items(ps, key = { it.pid }) { p ->
            Row(Modifier.fillMaxWidth().clip(RoundedCornerShape(10.dp)).background(K.panel).padding(horizontal = 12.dp, vertical = 8.dp), verticalAlignment = Alignment.CenterVertically) {
                Column(Modifier.weight(1f)) {
                    Text(p.name, maxLines = 1, overflow = TextOverflow.Ellipsis, fontSize = 14.sp)
                    Text("pid ${p.pid} · ${fmtBytes(p.memMB * 1048576)}", color = K.dim, fontSize = 11.sp)
                }
                Text("%.1f%%".format(p.cpu), color = if (p.cpu > 50) K.warn else K.text, fontSize = 14.sp)
                if (allowKill) IconButton(onClick = { onKill(p) }) { Icon(Icons.Default.Close, "End ${p.name}", tint = K.hot) }
            }
        }
    }
}

@Composable
fun Containers(cs: List<Container>, onAction: (Container, String) -> Unit) {
    if (cs.isEmpty()) { Box(Modifier.fillMaxSize(), contentAlignment = Alignment.Center) { CircularProgressIndicator() }; return }
    val sorted = cs.sortedWith(compareBy({ it.project.ifEmpty { "~" } }, { it.name }))
    LazyColumn(contentPadding = PaddingValues(12.dp), verticalArrangement = Arrangement.spacedBy(6.dp)) {
        item { Text("${cs.count { it.state == "running" }} running / ${cs.size}", color = K.dim, fontSize = 12.sp) }
        items(sorted, key = { it.id }) { c ->
            var menu by remember { mutableStateOf(false) }
            Row(Modifier.fillMaxWidth().clip(RoundedCornerShape(10.dp)).background(K.panel).padding(start = 12.dp, top = 6.dp, bottom = 6.dp), verticalAlignment = Alignment.CenterVertically) {
                Dot(when (c.state) { "running" -> true; "exited", "dead" -> false; else -> null })
                Spacer(Modifier.width(10.dp))
                Column(Modifier.weight(1f)) {
                    Text(c.name, maxLines = 1, overflow = TextOverflow.Ellipsis, fontSize = 14.sp)
                    Text(listOf(c.project, c.status).filter { it.isNotEmpty() }.joinToString(" · "), color = K.dim, fontSize = 11.sp, maxLines = 1, overflow = TextOverflow.Ellipsis)
                }
                Box {
                    IconButton(onClick = { menu = true }) { Icon(Icons.Default.MoreVert, "Actions") }
                    DropdownMenu(expanded = menu, onDismissRequest = { menu = false }) {
                        if (c.state == "running") {
                            DropdownMenuItem(text = { Text("Restart") }, leadingIcon = { Icon(Icons.Default.RestartAlt, null) }, onClick = { menu = false; onAction(c, "restart") })
                            DropdownMenuItem(text = { Text("Stop") }, leadingIcon = { Icon(Icons.Default.Stop, null) }, onClick = { menu = false; onAction(c, "stop") })
                        } else DropdownMenuItem(text = { Text("Start") }, leadingIcon = { Icon(Icons.Default.PlayArrow, null) }, onClick = { menu = false; onAction(c, "start") })
                    }
                }
            }
        }
    }
}
