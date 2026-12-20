package com.magickite.kite

import android.Manifest
import android.annotation.SuppressLint
import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.SharedPreferences
import android.content.pm.PackageManager
import android.content.pm.ServiceInfo
import android.net.ConnectivityManager
import android.net.Network
import android.net.Uri
import android.os.Build
import android.os.IBinder
import android.os.PowerManager
import android.provider.Settings
import androidx.activity.compose.BackHandler
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.ArrowBack
import androidx.compose.material.icons.filled.NotificationImportant
import androidx.compose.material.icons.filled.Notifications
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import androidx.core.content.ContextCompat
import androidx.compose.ui.platform.LocalLifecycleOwner
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeoutOrNull
import org.json.JSONArray
import org.json.JSONObject
import java.net.HttpURLConnection
import java.net.URL
import java.text.SimpleDateFormat
import java.util.Date
import java.util.Locale

/*
 * Push alerts. Each kite agent runs its own alert rules (agent/alerts.go) and keeps a short event list. AlertService,
 * a foreground service, long-polls every machine (GET /v1/alerts?after=…&wait=50) and turns new events into phone
 * notifications. No Google/Firebase: it all stays on the tailnet. Started on app launch, on boot and after updates.
 */

data class AlertEv(val machine: String, val id: Long, val time: Long, val key: String, val level: String, val title: String, val text: String) {
    fun json(): JSONObject = JSONObject().put("machine", machine).put("id", id).put("time", time).put("key", key).put("level", level).put("title", title).put("text", text)
    companion object {
        fun parse(machine: String, o: JSONObject) = AlertEv(machine, o.optLong("id"), o.optLong("time"), o.optString("key"), o.optString("level"), o.optString("title"), o.optString("text"))
        fun load(o: JSONObject) = parse(o.optString("machine"), o)
    }
}

object Alerting {
    const val CH_ALERT = "alerts"
    const val CH_INFO = "alert-info"
    const val CH_SERVICE = "alert-service"
    private const val PREFS = "kite_alerts"
    private const val KEEP = 100

    fun prefs(ctx: Context): SharedPreferences = ctx.getSharedPreferences(PREFS, Context.MODE_PRIVATE)
    fun enabled(ctx: Context) = prefs(ctx).getBoolean("enabled", true)
    fun setEnabled(ctx: Context, on: Boolean) { prefs(ctx).edit().putBoolean("enabled", on).apply(); sync(ctx) }

    fun canNotify(ctx: Context) = Build.VERSION.SDK_INT < 33 ||
        ContextCompat.checkSelfPermission(ctx, Manifest.permission.POST_NOTIFICATIONS) == PackageManager.PERMISSION_GRANTED
    fun unrestricted(ctx: Context) = (ctx.getSystemService(Context.POWER_SERVICE) as PowerManager).isIgnoringBatteryOptimizations(ctx.packageName)

    /** Start or stop the service to match the setting and the machine list. Safe to call from anywhere. */
    fun sync(ctx: Context) {
        val i = Intent(ctx, AlertService::class.java)
        if (enabled(ctx) && Store.load(ctx).isNotEmpty()) {
            try { ContextCompat.startForegroundService(ctx, i) } catch (e: Exception) { /* background start not allowed right now */ }
        } else ctx.stopService(i)
    }

    fun channels(ctx: Context) {
        val nm = ctx.getSystemService(NotificationManager::class.java)
        nm.createNotificationChannel(NotificationChannel(CH_ALERT, "Critical alerts", NotificationManager.IMPORTANCE_HIGH).apply {
            description = "Something is wrong on one of your machines"; enableVibration(true)
        })
        nm.createNotificationChannel(NotificationChannel(CH_INFO, "Resolved and info", NotificationManager.IMPORTANCE_DEFAULT).apply {
            description = "An alert cleared, a machine rebooted, test alerts"
        })
        nm.createNotificationChannel(NotificationChannel(CH_SERVICE, "Watching for alerts", NotificationManager.IMPORTANCE_MIN).apply {
            description = "The always-on connection that delivers alerts. You can hide this one."; setShowBadge(false)
        })
    }

    // ---- stored state: per-machine cursor, active alerts, recent log ----

    fun cursor(ctx: Context, m: String): Long = prefs(ctx).getLong("after:$m", -1)
    fun setCursor(ctx: Context, m: String, v: Long) = prefs(ctx).edit().putLong("after:$m", v).apply()

    fun active(ctx: Context): List<AlertEv> {
        val names = Store.load(ctx).map { it.name }.toSet()
        return names.flatMap { m -> JSONArray(prefs(ctx).getString("active:$m", "[]")).objs().map { AlertEv.parse(m, it) } }.sortedByDescending { it.time }
    }
    fun setActive(ctx: Context, m: String, a: JSONArray) = prefs(ctx).edit().putString("active:$m", a.toString()).apply()

    fun log(ctx: Context): List<AlertEv> = JSONArray(prefs(ctx).getString("log", "[]")).objs().map { AlertEv.load(it) }
    @Synchronized fun addLog(ctx: Context, evs: List<AlertEv>) {
        if (evs.isEmpty()) return
        val all = (evs.reversed() + log(ctx)).distinctBy { it.machine to it.id }.take(KEEP)
        prefs(ctx).edit().putString("log", JSONArray().apply { all.forEach { put(it.json()) } }.toString()).apply()
    }

    @SuppressLint("MissingPermission")
    fun notify(ctx: Context, e: AlertEv) {
        if (!canNotify(ctx)) return
        val id = (e.machine + "|" + e.key).hashCode()
        val open = Intent(ctx, MainActivity::class.java).setAction("kite.alert.$id").putExtra(MainActivity.EXTRA_OPEN, e.machine)
            .addFlags(Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_SINGLE_TOP)
        val pi = PendingIntent.getActivity(ctx, id, open, PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT)
        val crit = e.level == "critical"
        val title = (if (crit) "🔴 " else if (e.level == "resolved") "✅ " else "") + e.title
        val n = Notification.Builder(ctx, if (crit) CH_ALERT else CH_INFO)
            .setSmallIcon(R.drawable.ic_stat_kite)
            .setContentTitle(title)
            .setContentText(e.text.ifEmpty { e.machine })
            .setStyle(Notification.BigTextStyle().bigText(e.text.ifEmpty { e.machine }))
            .setWhen(e.time).setShowWhen(true)
            .setColor(if (crit) 0xFFF87171.toInt() else 0xFF34D399.toInt())
            .setCategory(if (crit) Notification.CATEGORY_ERROR else Notification.CATEGORY_STATUS)
            .setContentIntent(pi).setAutoCancel(true)
            .build()
        ctx.getSystemService(NotificationManager::class.java).notify(id, n)
    }
}

class AlertService : Service() {
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
    private val jobs = mutableMapOf<String, Pair<Machine, Job>>()
    private val state = mutableMapOf<String, Boolean>() // machine -> reachable
    private val nudge = MutableStateFlow(0) // bumped when the network changes: retry now
    private var netCb: ConnectivityManager.NetworkCallback? = null

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onCreate() {
        super.onCreate()
        Alerting.channels(this)
        val cb = object : ConnectivityManager.NetworkCallback() {
            override fun onAvailable(network: Network) { nudge.value++ }
            override fun onLost(network: Network) { nudge.value++ }
        }
        runCatching { getSystemService(ConnectivityManager::class.java).registerDefaultNetworkCallback(cb); netCb = cb }
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        val n = statusNotification()
        if (Build.VERSION.SDK_INT >= 34) startForeground(SERVICE_ID, n, ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE)
        else startForeground(SERVICE_ID, n)
        val ms = Store.load(this)
        if (!Alerting.enabled(this) || ms.isEmpty()) { stopSelf(); return START_NOT_STICKY }
        synchronized(jobs) {
            // restart loops whose machine changed or was removed
            jobs.keys.toList().forEach { k -> if (ms.none { it == jobs[k]!!.first }) { jobs.remove(k)!!.second.cancel(); state.remove(k) } }
            ms.forEach { m -> if (m.name !in jobs) jobs[m.name] = m to scope.launch { watch(m) } }
        }
        updateStatus()
        return START_STICKY
    }

    override fun onDestroy() {
        netCb?.let { runCatching { getSystemService(ConnectivityManager::class.java).unregisterNetworkCallback(it) } }
        scope.cancel()
        super.onDestroy()
    }

    private suspend fun watch(m: Machine) {
        var backoff = 10_000L
        while (scope.isActive) {
            try {
                poll(m)
                backoff = 10_000L
                setState(m.name, true)
            } catch (e: kotlinx.coroutines.CancellationException) {
                throw e
            } catch (e: Exception) {
                setState(m.name, false)
                val seen = nudge.value
                withTimeoutOrNull(backoff) { nudge.first { it != seen } }
                backoff = minOf(backoff * 2, 300_000L) // the PC is off a lot: back off to 5 min
            }
        }
    }

    private suspend fun poll(m: Machine) {
        val after = Alerting.cursor(this, m.name)
        val first = after < 0
        val body = get(m, if (first) "/v1/alerts" else "/v1/alerts?after=$after&wait=50")
        val o = JSONObject(body)
        val last = o.optLong("last")
        val active = o.optJSONArray("active") ?: JSONArray()
        Alerting.setActive(this, m.name, active)
        val evs = if (first) {
            // first contact: don't replay history, just tell about what's wrong right now
            active.objs().map { AlertEv.parse(m.name, it) }
        } else (o.optJSONArray("events") ?: JSONArray()).objs().map { AlertEv.parse(m.name, it) }
        if (evs.isNotEmpty()) {
            val wl = (getSystemService(Context.POWER_SERVICE) as PowerManager).newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "kite:alert")
            wl.acquire(10_000)
            try {
                evs.forEach { Alerting.notify(this, it) }
                Alerting.addLog(this, evs)
                updateStatus()
            } finally { if (wl.isHeld) wl.release() }
        }
        // ids come from the agent's clock; on first contact, or if that clock went backwards, follow the agent
        val next = if (first || last < after) last else maxOf(after, evs.maxOfOrNull { it.id } ?: after)
        if (next != after) Alerting.setCursor(this, m.name, next)
    }

    private suspend fun get(m: Machine, path: String): String = withContext(Dispatchers.IO) {
        val c = URL(m.url + path).openConnection() as HttpURLConnection
        try {
            c.connectTimeout = 10_000; c.readTimeout = 75_000
            c.setRequestProperty("Authorization", "Bearer " + m.token)
            val code = c.responseCode
            val body = (if (code < 400) c.inputStream else c.errorStream)?.bufferedReader()?.readText() ?: ""
            if (code >= 400) throw ApiError(runCatching { JSONObject(body).getString("error") }.getOrNull() ?: "HTTP $code")
            body
        } finally { c.disconnect() }
    }

    private fun setState(name: String, ok: Boolean) {
        val changed = synchronized(jobs) { state.put(name, ok) != ok }
        if (changed) updateStatus()
    }

    private fun updateStatus() {
        getSystemService(NotificationManager::class.java).notify(SERVICE_ID, statusNotification())
    }

    private fun statusNotification(): Notification {
        val parts = synchronized(jobs) { jobs.keys.sorted().map { n -> n + when (state[n]) { true -> " ✓"; false -> " (offline)"; null -> "" } } }
        val nActive = Alerting.active(this).size
        val pi = PendingIntent.getActivity(this, 0, Intent(this, MainActivity::class.java).putExtra(MainActivity.EXTRA_ALERTS, true)
            .setAction("kite.alerts").addFlags(Intent.FLAG_ACTIVITY_NEW_TASK), PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT)
        return Notification.Builder(this, Alerting.CH_SERVICE)
            .setSmallIcon(R.drawable.ic_stat_kite)
            .setContentTitle(if (nActive > 0) "$nActive alert${if (nActive > 1) "s" else ""} active" else "Watching for alerts")
            .setContentText(parts.joinToString(" · ").ifEmpty { "starting…" })
            .setOngoing(true).setShowWhen(false).setContentIntent(pi)
            .build()
    }

    companion object { const val SERVICE_ID = 4201 }
}

/** Restart the alert service after a reboot or an app update. */
class AlertBootReceiver : BroadcastReceiver() {
    override fun onReceive(ctx: Context, intent: Intent) {
        if (intent.action == Intent.ACTION_BOOT_COMPLETED || intent.action == Intent.ACTION_MY_PACKAGE_REPLACED) Alerting.sync(ctx)
    }
}

// ---------- in-app screen ----------

private fun ago(t: Long): String {
    val s = (System.currentTimeMillis() - t) / 1000
    return when {
        s < 60 -> "just now"
        s < 3600 -> "${s / 60} min ago"
        s < 86400 -> SimpleDateFormat("HH:mm", Locale.getDefault()).format(Date(t))
        else -> SimpleDateFormat("d MMM HH:mm", Locale.getDefault()).format(Date(t))
    }
}

/** Re-reads alert prefs whenever the service writes them. */
@Composable
fun rememberAlertTick(): Int {
    val ctx = LocalContext.current
    var tick by remember { mutableIntStateOf(0) }
    DisposableEffect(Unit) {
        val l = SharedPreferences.OnSharedPreferenceChangeListener { _, _ -> tick++ }
        Alerting.prefs(ctx).registerOnSharedPreferenceChangeListener(l)
        onDispose { Alerting.prefs(ctx).unregisterOnSharedPreferenceChangeListener(l) }
    }
    return tick
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun AlertsScreen(machines: List<Machine>, onBack: () -> Unit) {
    val ctx = LocalContext.current
    val tick = rememberAlertTick()
    var resumed by remember { mutableIntStateOf(0) }
    val owner = LocalLifecycleOwner.current
    DisposableEffect(owner) {
        val obs = androidx.lifecycle.LifecycleEventObserver { _, ev -> if (ev == androidx.lifecycle.Lifecycle.Event.ON_RESUME) resumed++ }
        owner.lifecycle.addObserver(obs); onDispose { owner.lifecycle.removeObserver(obs) }
    }
    var enabled by remember { mutableStateOf(Alerting.enabled(ctx)) }
    val canNotify = remember(resumed) { Alerting.canNotify(ctx) }
    val unrestricted = remember(resumed) { Alerting.unrestricted(ctx) }
    val active = remember(tick) { Alerting.active(ctx) }
    val log = remember(tick) { Alerting.log(ctx) }
    val snack = remember { SnackbarHostState() }
    val scope = rememberCoroutineScope()
    val askNotify = rememberLauncherForActivityResult(ActivityResultContracts.RequestPermission()) { resumed++ }
    BackHandler { onBack() }

    Scaffold(containerColor = K.bg, snackbarHost = { SnackbarHost(snack) }, topBar = {
        TopAppBar(title = { Text("Alerts") }, colors = TopAppBarDefaults.topAppBarColors(containerColor = K.panel),
            navigationIcon = { IconButton(onClick = onBack) { Icon(Icons.AutoMirrored.Filled.ArrowBack, "Back") } })
    }) { pad ->
        LazyColumn(Modifier.padding(pad), contentPadding = PaddingValues(12.dp), verticalArrangement = Arrangement.spacedBy(10.dp)) {
            item {
                Column(Modifier.fillMaxWidth().clip(RoundedCornerShape(14.dp)).background(K.panel).padding(14.dp)) {
                    Row(verticalAlignment = Alignment.CenterVertically) {
                        Column(Modifier.weight(1f)) {
                            Text("Push notifications", fontWeight = FontWeight.SemiBold)
                            Text("When something goes critical on a machine: CPU, memory, disk, temperature, power cut, crashed containers.",
                                color = K.dim, fontSize = 12.sp)
                        }
                        Switch(enabled, { enabled = it; Alerting.setEnabled(ctx, it) })
                    }
                    if (enabled && !canNotify) {
                        Spacer(Modifier.height(10.dp))
                        Text("Notifications are blocked for kite.", color = K.hot, fontSize = 13.sp)
                        Button(onClick = {
                            if (Build.VERSION.SDK_INT >= 33) askNotify.launch(Manifest.permission.POST_NOTIFICATIONS)
                            else ctx.startActivity(Intent(Settings.ACTION_APP_NOTIFICATION_SETTINGS).putExtra(Settings.EXTRA_APP_PACKAGE, ctx.packageName))
                        }) { Text("Allow notifications") }
                    }
                    if (enabled && !unrestricted) {
                        Spacer(Modifier.height(10.dp))
                        Text("Android may pause kite in the background and alerts would arrive late. Let it run unrestricted:", color = K.vram, fontSize = 13.sp)
                        OutlinedButton(onClick = {
                            @SuppressLint("BatteryLife")
                            val i = Intent(Settings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS, Uri.parse("package:" + ctx.packageName))
                            runCatching { ctx.startActivity(i) }.onFailure { ctx.startActivity(Intent(Settings.ACTION_IGNORE_BATTERY_OPTIMIZATION_SETTINGS)) }
                        }) { Text("Allow background use") }
                    }
                    if (enabled && machines.isNotEmpty()) {
                        Spacer(Modifier.height(10.dp))
                        Text("Send a test alert", color = K.dim, fontSize = 12.sp)
                        Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                            machines.forEach { m ->
                                OutlinedButton(onClick = {
                                    scope.launch {
                                        val msg = try { Api.call(m, "/v1/alerts/test", "POST"); "Asked ${m.name} for a test alert: it should pop up in a second." }
                                        catch (e: Exception) { "✗ ${m.name}: ${e.message}" + if (e.message == "HTTP 404") " (update kite on it)" else "" }
                                        snack.showSnackbar(msg)
                                    }
                                }) { Text(m.name) }
                            }
                        }
                    }
                }
            }
            item { Text("ACTIVE NOW", color = K.dim, fontSize = 12.sp, letterSpacing = 0.8.sp, modifier = Modifier.padding(top = 6.dp)) }
            if (active.isEmpty()) item { Text("All good. Nothing critical right now.", color = K.ok, fontSize = 14.sp) }
            items(active, key = { "a" + it.machine + it.key }) { AlertRow(it) }
            item { Text("RECENT", color = K.dim, fontSize = 12.sp, letterSpacing = 0.8.sp, modifier = Modifier.padding(top = 6.dp)) }
            if (log.isEmpty()) item { Text("No alerts yet.", color = K.dim, fontSize = 14.sp) }
            items(log, key = { "l" + it.machine + it.id }) { AlertRow(it) }
            item {
                Text("Rules and thresholds live on each machine, in the \"alerts\" part of its kite config.json.",
                    color = K.dim, fontSize = 12.sp, modifier = Modifier.padding(top = 8.dp))
            }
        }
    }
}

@Composable
fun AlertRow(e: AlertEv) {
    val c = when (e.level) { "critical" -> K.hot; "resolved" -> K.ok; else -> K.cpu }
    Row(Modifier.fillMaxWidth().clip(RoundedCornerShape(12.dp)).background(K.panel).padding(12.dp)) {
        Box(Modifier.padding(top = 5.dp).size(9.dp).clip(RoundedCornerShape(50)).background(c))
        Spacer(Modifier.width(10.dp))
        Column(Modifier.weight(1f)) {
            Text(e.title, fontWeight = FontWeight.Medium, fontSize = 14.sp)
            if (e.text.isNotEmpty()) Text(e.text, color = K.dim, fontSize = 12.sp)
        }
        Spacer(Modifier.width(8.dp))
        Text(ago(e.time), color = K.dim, fontSize = 11.sp)
    }
}

/** Bell with a red count of active alerts, for the home top bar. */
@Composable
fun AlertBell(onClick: () -> Unit) {
    val ctx = LocalContext.current
    val tick = rememberAlertTick()
    val n = remember(tick) { Alerting.active(ctx).size }
    IconButton(onClick = onClick) {
        BadgedBox(badge = { if (n > 0) Badge(containerColor = K.hot, contentColor = Color.White) { Text("$n") } }) {
            Icon(if (n > 0) androidx.compose.material.icons.Icons.Filled.NotificationImportant else androidx.compose.material.icons.Icons.Filled.Notifications, "Alerts")
        }
    }
}
