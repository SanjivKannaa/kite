package com.magickite.kite

import android.content.Context
import android.content.Intent
import android.widget.Toast
import androidx.compose.runtime.Composable
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.unit.TextUnit
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import androidx.datastore.preferences.core.Preferences
import androidx.datastore.preferences.core.stringPreferencesKey
import androidx.glance.GlanceId
import androidx.glance.GlanceModifier
import androidx.glance.action.ActionParameters
import androidx.glance.action.actionParametersOf
import androidx.glance.action.clickable
import androidx.glance.appwidget.GlanceAppWidget
import androidx.glance.appwidget.GlanceAppWidgetManager
import androidx.glance.appwidget.GlanceAppWidgetReceiver
import androidx.glance.appwidget.SizeMode
import androidx.glance.appwidget.action.ActionCallback
import androidx.glance.appwidget.action.actionRunCallback
import androidx.glance.appwidget.action.actionStartActivity
import androidx.glance.appwidget.cornerRadius
import androidx.glance.appwidget.lazy.LazyColumn
import androidx.glance.appwidget.lazy.items
import androidx.glance.appwidget.provideContent
import androidx.glance.appwidget.state.updateAppWidgetState
import androidx.glance.background
import androidx.glance.currentState
import androidx.glance.layout.Alignment
import androidx.glance.layout.Box
import androidx.glance.layout.Column
import androidx.glance.layout.Row
import androidx.glance.layout.Spacer
import androidx.glance.layout.fillMaxHeight
import androidx.glance.layout.fillMaxSize
import androidx.glance.layout.fillMaxWidth
import androidx.glance.layout.height
import androidx.glance.layout.padding
import androidx.glance.layout.size
import androidx.glance.layout.width
import androidx.glance.state.GlanceStateDefinition
import androidx.glance.state.PreferencesGlanceStateDefinition
import androidx.glance.text.FontWeight
import androidx.glance.text.Text
import androidx.glance.text.TextStyle
import androidx.glance.unit.ColorProvider
import androidx.work.Constraints
import androidx.work.CoroutineWorker
import androidx.work.ExistingPeriodicWorkPolicy
import androidx.work.ExistingWorkPolicy
import androidx.work.NetworkType
import androidx.work.OneTimeWorkRequestBuilder
import androidx.work.PeriodicWorkRequestBuilder
import androidx.work.WorkManager
import androidx.work.WorkerParameters
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.async
import kotlinx.coroutines.awaitAll
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.withContext
import org.json.JSONArray
import org.json.JSONObject
import java.text.SimpleDateFormat
import java.util.Date
import java.util.Locale
import java.util.concurrent.TimeUnit

/*
 * Home-screen widgets.
 *  - "kite status": every machine with CPU / RAM / temp (+ GPU and the foreground app for the PC); tap a row to open it.
 *  - "kite PC controls": turn the PC on (Wake-on-LAN via the server), lock, screen off, media and volume keys.
 * Data is fetched by WidgetSync (every 15 min by WorkManager, on ↻, and whenever the app saves machines) and pushed
 * into each widget's Glance state as one JSON string.
 */

/** What a widget shows for one machine. */
data class WState(
    val name: String, val online: Boolean, val kind: String, val wake: Boolean, val canWake: Boolean,
    val cpu: Double, val mem: Double, val cpuT: Double?, val gpu: Double?, val gpuT: Double?, val app: String?, val error: String?,
) {
    fun json(): JSONObject = JSONObject().put("name", name).put("online", online).put("kind", kind).put("wake", wake)
        .put("canWake", canWake).put("cpu", cpu).put("mem", mem).put("cpuT", cpuT ?: -1.0).put("gpu", gpu ?: -1.0)
        .put("gpuT", gpuT ?: -1.0).put("app", app ?: "").put("error", error ?: "")

    companion object {
        fun parse(o: JSONObject) = WState(
            o.optString("name"), o.optBoolean("online"), o.optString("kind"), o.optBoolean("wake"), o.optBoolean("canWake"),
            o.optDouble("cpu", 0.0), o.optDouble("mem", 0.0), o.optDouble("cpuT", -1.0).takeIf { it >= 0 },
            o.optDouble("gpu", -1.0).takeIf { it >= 0 }, o.optDouble("gpuT", -1.0).takeIf { it >= 0 },
            o.optString("app").ifEmpty { null }, o.optString("error").ifEmpty { null },
        )
    }
}

class WData(val at: Long, val machines: List<WState>, val busy: Boolean, val note: String? = null, val noteAt: Long = 0) {
    /** Result of the last button press, shown for 2 minutes. */
    val freshNote get() = note?.takeIf { System.currentTimeMillis() - noteAt < 120_000 }
    val pc get() = machines.firstOrNull { it.kind == "pc" }

    companion object {
        val KEY = stringPreferencesKey("kite")
        fun parse(raw: String?): WData {
            if (raw.isNullOrEmpty()) return WData(0, emptyList(), false)
            val o = JSONObject(raw)
            return WData(o.optLong("at"), (o.optJSONArray("m") ?: JSONArray()).objs().map { WState.parse(it) }, o.optBoolean("busy"),
                o.optString("note").ifEmpty { null }, o.optLong("noteAt"))
        }
        fun json(at: Long, ms: List<WState>, busy: Boolean, note: String? = null, noteAt: Long = 0) =
            JSONObject().put("at", at).put("busy", busy).put("note", note ?: "").put("noteAt", noteAt)
                .put("m", JSONArray().also { a -> ms.forEach { a.put(it.json()) } }).toString()
    }
}

object WidgetSync {
    private const val PREFS = "kite_widget"
    private const val PERIODIC = "kite-widget-refresh"

    fun last(ctx: Context) = WData.parse(ctx.getSharedPreferences(PREFS, Context.MODE_PRIVATE).getString("data", null))

    /** Refresh soon, in the background (used when the app changes the machine list). */
    fun kick(ctx: Context) {
        val req = OneTimeWorkRequestBuilder<RefreshWorker>().build()
        WorkManager.getInstance(ctx).enqueueUniqueWork("kite-widget-now", ExistingWorkPolicy.REPLACE, req)
    }

    fun schedule(ctx: Context) {
        val req = PeriodicWorkRequestBuilder<RefreshWorker>(15, TimeUnit.MINUTES)
            .setConstraints(Constraints.Builder().setRequiredNetworkType(NetworkType.CONNECTED).build()).build()
        WorkManager.getInstance(ctx).enqueueUniquePeriodicWork(PERIODIC, ExistingPeriodicWorkPolicy.KEEP, req)
        kick(ctx)
    }

    suspend fun unscheduleIfUnused(ctx: Context) {
        val mgr = GlanceAppWidgetManager(ctx)
        if (mgr.getGlanceIds(StatusWidget::class.java).isEmpty() && mgr.getGlanceIds(ControlsWidget::class.java).isEmpty())
            WorkManager.getInstance(ctx).cancelUniqueWork(PERIODIC)
    }

    /** Fetch every machine and redraw all widgets. */
    suspend fun refresh(ctx: Context) {
        val prev = last(ctx)
        push(ctx, WData.json(prev.at, prev.machines, busy = true, prev.note, prev.noteAt)) // show "updating…"
        val machines = Store.load(ctx)
        val states = coroutineScope {
            machines.map { m ->
                async {
                    try {
                        val info = Api.info(m)
                        val s = Api.metrics(m)
                        val g = s.gpu
                        val app = (s.gpuProc ?: s.foreground)?.let { p -> p.title.ifEmpty { p.name } }
                        WState(m.name, true, info.kind, info.wake, false, s.cpu, s.memPct, s.cpuTemp, g?.util, g?.tempC,
                            app?.takeIf { info.isPC }, null)
                    } catch (e: Exception) {
                        val old = prev.machines.firstOrNull { it.name == m.name }
                        WState(m.name, false, old?.kind ?: "", old?.wake ?: false, false, 0.0, 0.0, null, null, null, null,
                            e.message ?: "unreachable")
                    }
                }
            }.awaitAll()
        }
        // A machine can be woken if we know its MAC and some other online machine can send the packet.
        val withWake = states.map { st ->
            val m = machines.first { it.name == st.name }
            st.copy(canWake = !st.online && m.mac != null && states.any { it.name != st.name && it.online && it.wake })
        }
        val cur = last(ctx) // a button may have left a note meanwhile
        push(ctx, WData.json(System.currentTimeMillis(), withWake, busy = false, cur.note, cur.noteAt))
    }

    /** Show [msg] in the widgets (and as a toast) after a button press. */
    suspend fun note(ctx: Context, msg: String) {
        val d = last(ctx)
        push(ctx, WData.json(d.at, d.machines, d.busy, msg, System.currentTimeMillis()))
    }

    suspend fun push(ctx: Context, json: String) {
        ctx.getSharedPreferences(PREFS, Context.MODE_PRIVATE).edit().putString("data", json).apply()
        val mgr = GlanceAppWidgetManager(ctx)
        for (w in listOf(StatusWidget(), ControlsWidget())) {
            for (id in mgr.getGlanceIds(w.javaClass)) {
                updateAppWidgetState(ctx, id) { it[WData.KEY] = json }
                w.update(ctx, id)
            }
        }
    }
}

class RefreshWorker(ctx: Context, params: WorkerParameters) : CoroutineWorker(ctx, params) {
    override suspend fun doWork(): Result { WidgetSync.refresh(applicationContext); return Result.success() }
}

class RefreshAction : ActionCallback {
    override suspend fun onAction(context: Context, glanceId: GlanceId, parameters: ActionParameters) = WidgetSync.refresh(context)
}

/** Runs a PC action ("wake" or a builtin id like "lock") from the controls widget. */
class PcAction : ActionCallback {
    companion object { val ID = ActionParameters.Key<String>("id"); val LABEL = ActionParameters.Key<String>("label") }

    override suspend fun onAction(context: Context, glanceId: GlanceId, parameters: ActionParameters) {
        val id = parameters[ID] ?: return
        val label = parameters[LABEL] ?: id
        val data = WidgetSync.last(context)
        val machines = Store.load(context)
        val pc = data.pc?.let { p -> machines.firstOrNull { it.name == p.name } }
        val msg = try {
            when {
                pc == null -> "No PC found. Open kite and pair your PC."
                id == "wake" -> {
                    val waker = data.machines.firstOrNull { it.name != pc.name && it.online && it.wake }
                        ?.let { w -> machines.firstOrNull { it.name == w.name } }
                    when {
                        pc.mac == null -> "kite doesn't know the PC's network card yet. Open kite once while the PC is on."
                        waker == null -> "No machine online to send the wake signal (the server must be reachable)."
                        else -> { Api.wake(waker, pc); "Wake signal sent. The PC takes 20–60 s to come online." }
                    }
                }
                else -> {
                    val job = Api.action(pc, id)
                    if (job.done && !job.ok) "$label failed: ${job.output.take(80)}" else "$label ✓"
                }
            }
        } catch (e: Exception) { "$label failed: ${e.message ?: "PC unreachable"}" }
        if (msg != null) {
            if (!msg.endsWith("✓")) withContext(Dispatchers.Main) { Toast.makeText(context, msg, Toast.LENGTH_LONG).show() }
            WidgetSync.note(context, msg)
        }
        if (id == "wake") WidgetSync.refresh(context)
    }
}

// ---------- look ----------

private object WC {
    val bg = Color(0xF0121A2B); val card = Color(0xFF1B2438); val text = Color(0xFFE2E8F0); val dim = Color(0xFF8A96AD)
    val green = Color(0xFF34D399); val red = Color(0xFFF87171); val accent = Color(0xFF38BDF8); val amber = Color(0xFFFBBF24)
}

private fun style(c: Color, size: TextUnit = 12.sp, bold: Boolean = false) =
    TextStyle(color = ColorProvider(c), fontSize = size, fontWeight = if (bold) FontWeight.Bold else FontWeight.Normal)

private fun pctColor(v: Double) = if (v >= 90) WC.red else if (v >= 70) WC.amber else WC.text
private fun tempColor(v: Double) = if (v >= 85) WC.red else if (v >= 75) WC.amber else WC.text

private fun openApp(ctx: Context, machine: String? = null) =
    actionStartActivity(Intent(ctx, MainActivity::class.java).apply {
        flags = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TOP
        if (machine != null) putExtra(MainActivity.EXTRA_OPEN, machine)
        action = "kite.open." + (machine ?: "") // distinct per row so the PendingIntents don't merge
    })

@Composable
private fun Header(title: String, d: WData) {
    Row(GlanceModifier.fillMaxWidth().padding(bottom = 6.dp), verticalAlignment = Alignment.CenterVertically) {
        Text("🪁 $title", style = style(WC.text, 14.sp, true))
        Spacer(GlanceModifier.defaultWeight())
        val sub = when {
            d.busy -> "updating…"
            d.at == 0L -> ""
            else -> SimpleDateFormat("HH:mm", Locale.getDefault()).format(Date(d.at))
        }
        Text(sub, style = style(WC.dim, 11.sp))
        Box(GlanceModifier.size(30.dp).clickable(actionRunCallback<RefreshAction>()), contentAlignment = Alignment.Center) {
            Text("↻", style = style(WC.accent, 17.sp, true))
        }
    }
}

@Composable
private fun Chip(label: String, onClick: androidx.glance.action.Action, color: Color = WC.text, modifier: GlanceModifier = GlanceModifier) {
    Box(modifier.background(WC.card).cornerRadius(10.dp).clickable(onClick), contentAlignment = Alignment.Center) {
        Text(label, style = style(color, 13.sp, true))
    }
}

@Composable
private fun Stat(label: String, value: String, color: Color = WC.text) {
    Text("$label ", style = style(WC.dim, 12.sp))
    Text(value, style = style(color, 12.sp, true))
    Spacer(GlanceModifier.width(8.dp))
}

// ---------- status widget ----------

class StatusWidget : GlanceAppWidget() {
    override val stateDefinition: GlanceStateDefinition<*> = PreferencesGlanceStateDefinition
    override val sizeMode = SizeMode.Exact

    override suspend fun provideGlance(context: Context, id: GlanceId) {
        provideContent {
            val d = currentState<Preferences>()[WData.KEY]?.let { WData.parse(it) } ?: WidgetSync.last(context)
            Column(GlanceModifier.fillMaxSize().background(WC.bg).cornerRadius(18.dp).padding(12.dp)) {
                Header("kite", d)
                d.freshNote?.let { Text(it, style = style(WC.accent, 11.sp), maxLines = 2, modifier = GlanceModifier.padding(bottom = 4.dp)) }
                val ms = d.machines
                when {
                    Store.load(context).isEmpty() -> Text("No machines yet. Tap to open kite and pair one.",
                        style = style(WC.dim), modifier = GlanceModifier.clickable(openApp(context)))
                    ms.isEmpty() -> Text(if (d.busy) "Loading…" else "Tap ↻ to load.", style = style(WC.dim))
                    ms.none { it.online } && !d.busy -> {
                        Text("Can't reach any machine. Is Tailscale on?", style = style(WC.amber))
                        LazyColumn { items(ms) { MachineRow(context, it) } }
                    }
                    else -> LazyColumn { items(ms) { MachineRow(context, it) } }
                }
            }
        }
    }
}

@Composable
private fun MachineRow(ctx: Context, m: WState) {
    Column(GlanceModifier.fillMaxWidth().padding(vertical = 3.dp).clickable(openApp(ctx, m.name))) {
        Column(GlanceModifier.fillMaxWidth().background(WC.card).cornerRadius(12.dp).padding(horizontal = 10.dp, vertical = 7.dp)) {
            Row(GlanceModifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically) {
                Text("●", style = style(if (m.online) WC.green else WC.red, 12.sp))
                Spacer(GlanceModifier.width(6.dp))
                Text(m.name, style = style(WC.text, 14.sp, true))
                Spacer(GlanceModifier.defaultWeight())
                if (!m.online) {
                    if (m.canWake) Box(GlanceModifier.background(WC.accent).cornerRadius(8.dp).padding(horizontal = 10.dp, vertical = 4.dp)
                        .clickable(actionRunCallback<PcAction>(actionParametersOf(PcAction.ID to "wake", PcAction.LABEL to "Turn on")))) {
                        Text("Turn on", style = style(Color(0xFF0B1220), 12.sp, true))
                    } else Text("offline", style = style(WC.dim, 12.sp))
                }
            }
            if (m.online) {
                Row(GlanceModifier.padding(top = 3.dp)) {
                    Stat("CPU", "%.0f%%".format(m.cpu), pctColor(m.cpu))
                    Stat("RAM", "%.0f%%".format(m.mem), pctColor(m.mem))
                    m.cpuT?.let { Stat("", "%.0f°".format(it), tempColor(it)) }
                }
                if (m.gpu != null) Row {
                    Stat("GPU", "%.0f%%".format(m.gpu), pctColor(m.gpu))
                    m.gpuT?.let { Stat("", "%.0f°".format(it), tempColor(it)) }
                }
                m.app?.let { Text("▶ $it", style = style(WC.accent, 11.sp), maxLines = 1) }
            }
        }
    }
}

// ---------- PC controls widget ----------

class ControlsWidget : GlanceAppWidget() {
    override val stateDefinition: GlanceStateDefinition<*> = PreferencesGlanceStateDefinition
    override val sizeMode = SizeMode.Exact

    override suspend fun provideGlance(context: Context, id: GlanceId) {
        provideContent {
            val d = currentState<Preferences>()[WData.KEY]?.let { WData.parse(it) } ?: WidgetSync.last(context)
            val pc = d.pc
            Column(GlanceModifier.fillMaxSize().background(WC.bg).cornerRadius(18.dp).padding(12.dp)) {
                Header(pc?.name ?: "PC", d)
                d.freshNote?.let { Text(it, style = style(WC.accent, 11.sp), maxLines = 2, modifier = GlanceModifier.padding(bottom = 4.dp)) }
                when {
                    pc == null -> Text(if (d.busy) "Loading…" else "No PC paired. Tap to open kite.",
                        style = style(WC.dim), modifier = GlanceModifier.clickable(openApp(context)))
                    !pc.online -> {
                        Text(if (pc.canWake) "The PC is off or asleep." else "The PC is offline.", style = style(WC.dim),
                            modifier = GlanceModifier.padding(bottom = 6.dp))
                        if (pc.canWake) Chip("Turn on", pcAction("wake", "Turn on"), WC.green, GlanceModifier.fillMaxWidth().height(48.dp))
                    }
                    else -> {
                        Row(GlanceModifier.padding(bottom = 6.dp).clickable(openApp(context, pc.name))) {
                            Stat("CPU", "%.0f%%".format(pc.cpu), pctColor(pc.cpu))
                            pc.gpu?.let { Stat("GPU", "%.0f%%".format(it), pctColor(it)) }
                            (pc.gpuT ?: pc.cpuT)?.let { Stat("", "%.0f°".format(it), tempColor(it)) }
                        }
                        // three rows of buttons sharing the height; each button shares its row's width
                        ChipRow(listOf(Triple("Lock", "lock", "Lock"), Triple("Screen off", "monitor-off", "Screen off")))
                        Spacer(GlanceModifier.height(6.dp))
                        ChipRow(listOf(Triple("⏮", "media-prev", "Previous"), Triple("⏯", "media-playpause", "Play / pause"), Triple("⏭", "media-next", "Next")))
                        Spacer(GlanceModifier.height(6.dp))
                        ChipRow(listOf(Triple("Vol −", "vol-down", "Volume −"), Triple("Mute", "vol-mute", "Mute"), Triple("Vol +", "vol-up", "Volume +")))
                    }
                }
            }
        }
    }
}

@Composable private fun Gap() = Spacer(GlanceModifier.width(6.dp))

/** One row of equal buttons that takes an equal share of the widget's height. (label, action id, toast label) */
@Composable
private fun androidx.glance.layout.ColumnScope.ChipRow(chips: List<Triple<String, String, String>>) {
    Row(GlanceModifier.fillMaxWidth().defaultWeight()) {
        chips.forEachIndexed { i, (label, id, name) ->
            if (i > 0) Gap()
            Chip(label, pcAction(id, name), if (id == "media-playpause") WC.accent else WC.text,
                GlanceModifier.defaultWeight().fillMaxHeight())
        }
    }
}
private fun pcAction(id: String, label: String) = actionRunCallback<PcAction>(actionParametersOf(PcAction.ID to id, PcAction.LABEL to label))

// ---------- receivers ----------

class StatusWidgetReceiver : GlanceAppWidgetReceiver() {
    override val glanceAppWidget: GlanceAppWidget = StatusWidget()
    override fun onEnabled(context: Context) { super.onEnabled(context); WidgetSync.schedule(context) }
    override fun onDisabled(context: Context) { super.onDisabled(context); WidgetSync.kickUnschedule(context) }
}

class ControlsWidgetReceiver : GlanceAppWidgetReceiver() {
    override val glanceAppWidget: GlanceAppWidget = ControlsWidget()
    override fun onEnabled(context: Context) { super.onEnabled(context); WidgetSync.schedule(context) }
    override fun onDisabled(context: Context) { super.onDisabled(context); WidgetSync.kickUnschedule(context) }
}

class UnscheduleWorker(ctx: Context, params: WorkerParameters) : CoroutineWorker(ctx, params) {
    override suspend fun doWork(): Result { WidgetSync.unscheduleIfUnused(applicationContext); return Result.success() }
}

fun WidgetSync.kickUnschedule(ctx: Context) =
    WorkManager.getInstance(ctx).enqueue(OneTimeWorkRequestBuilder<UnscheduleWorker>().build())
