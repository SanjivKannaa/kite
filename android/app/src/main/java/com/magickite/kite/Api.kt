package com.magickite.kite

import android.content.Context
import android.net.Uri
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import org.json.JSONArray
import org.json.JSONObject
import java.net.HttpURLConnection
import java.net.URL

/** A machine running the kite agent. */
data class Machine(val name: String, val url: String, val token: String, val mac: String? = null, val lanIp: String? = null)

class ApiError(msg: String) : Exception(msg)

object Store {
    private const val PREFS = "kite"

    fun load(ctx: Context): List<Machine> {
        val raw = ctx.getSharedPreferences(PREFS, Context.MODE_PRIVATE).getString("machines", "[]") ?: "[]"
        val a = JSONArray(raw)
        return (0 until a.length()).map {
            val o = a.getJSONObject(it)
            Machine(o.getString("name"), o.getString("url"), o.getString("token"), o.optString("mac").ifEmpty { null }, o.optString("lanIp").ifEmpty { null })
        }
    }

    fun save(ctx: Context, ms: List<Machine>) {
        val a = JSONArray()
        ms.forEach { a.put(JSONObject().put("name", it.name).put("url", it.url).put("token", it.token).put("mac", it.mac ?: "").put("lanIp", it.lanIp ?: "")) }
        ctx.getSharedPreferences(PREFS, Context.MODE_PRIVATE).edit().putString("machines", a.toString()).apply()
        WidgetSync.kick(ctx) // home-screen widgets follow the machine list
        Alerting.sync(ctx) // so does the alert service
    }

    /** kite://add?name=…&url=…&token=… */
    fun parseLink(link: String): Machine? {
        val u = runCatching { Uri.parse(link.trim()) }.getOrNull() ?: return null
        if (u.scheme != "kite" || u.host != "add") return null
        val name = u.getQueryParameter("name") ?: return null
        val url = u.getQueryParameter("url")?.trimEnd('/') ?: return null
        val token = u.getQueryParameter("token") ?: return null
        if (!(url.startsWith("http://") || url.startsWith("https://")) || token.length < 16) return null
        return Machine(name, url, token)
    }
}

object Api {
    suspend fun call(m: Machine, path: String, method: String = "GET", timeoutMs: Int = 6000): String = withContext(Dispatchers.IO) {
        val c = URL(m.url + path).openConnection() as HttpURLConnection
        try {
            c.requestMethod = method
            c.connectTimeout = timeoutMs
            c.readTimeout = if (method == "POST") 30000 else timeoutMs
            c.setRequestProperty("Authorization", "Bearer " + m.token)
            if (method == "POST") { c.doOutput = true; c.outputStream.close() }
            val code = c.responseCode
            val body = (if (code < 400) c.inputStream else c.errorStream)?.bufferedReader()?.readText() ?: ""
            if (code >= 400) {
                val msg = runCatching { JSONObject(body).getString("error") }.getOrNull() ?: "HTTP $code"
                throw ApiError(msg)
            }
            body
        } finally { c.disconnect() }
    }

    suspend fun info(m: Machine) = Info.parse(JSONObject(call(m, "/v1/info")))
    suspend fun metrics(m: Machine) = Snap.parse(JSONObject(call(m, "/v1/metrics")))
    suspend fun history(m: Machine, since: Long) = History.parse(JSONObject(call(m, "/v1/history?since=$since")))
    suspend fun processes(m: Machine): List<Proc> = JSONArray(call(m, "/v1/processes", timeoutMs = 10000)).objs().map { Proc.parse(it)!! }
    suspend fun containers(m: Machine): List<Container> = JSONArray(call(m, "/v1/containers")).objs().map { Container.parse(it) }
    suspend fun containerAction(m: Machine, id: String, verb: String) { call(m, "/v1/containers/$id/$verb", "POST") }
    suspend fun kill(m: Machine, pid: Int) { call(m, "/v1/processes/$pid/kill", "POST") }
    /** One JPEG frame of the machine's screen. */
    suspend fun screen(m: Machine, width: Int, quality: Int, primary: Boolean): ByteArray = withContext(Dispatchers.IO) {
        val c = URL(m.url + "/v1/screen?w=$width&q=$quality" + if (primary) "&m=primary" else "").openConnection() as HttpURLConnection
        try {
            c.connectTimeout = 6000; c.readTimeout = 10000
            c.setRequestProperty("Authorization", "Bearer " + m.token)
            if (c.responseCode >= 400) {
                val body = c.errorStream?.bufferedReader()?.readText() ?: ""
                throw ApiError(runCatching { JSONObject(body).getString("error") }.getOrNull() ?: "HTTP ${c.responseCode}")
            }
            c.inputStream.readBytes()
        } finally { c.disconnect() }
    }
    /** Mouse/keyboard events for the PC (see InputEvent in the agent). */
    suspend fun input(m: Machine, events: JSONArray, primary: Boolean) = withContext(Dispatchers.IO) {
        val c = URL(m.url + "/v1/input").openConnection() as HttpURLConnection
        try {
            c.requestMethod = "POST"; c.doOutput = true; c.connectTimeout = 5000; c.readTimeout = 8000
            c.setRequestProperty("Authorization", "Bearer " + m.token)
            c.setRequestProperty("Content-Type", "application/json")
            c.outputStream.use { it.write(JSONObject().put("m", if (primary) "primary" else "all").put("events", events).toString().toByteArray()) }
            val code = c.responseCode
            if (code >= 400) {
                val body = c.errorStream?.bufferedReader()?.readText() ?: ""
                throw ApiError(runCatching { JSONObject(body).getString("error") }.getOrNull() ?: "HTTP $code")
            }
            c.inputStream.close()
        } finally { c.disconnect() }
    }
    /** Ask [via] (the server, always on) to send a Wake-on-LAN packet to [target]. */
    suspend fun wake(via: Machine, target: Machine): Int = withContext(Dispatchers.IO) {
        val c = URL(via.url + "/v1/wake").openConnection() as HttpURLConnection
        try {
            c.requestMethod = "POST"; c.doOutput = true; c.connectTimeout = 6000; c.readTimeout = 10000
            c.setRequestProperty("Authorization", "Bearer " + via.token)
            c.setRequestProperty("Content-Type", "application/json")
            c.outputStream.use { it.write(JSONObject().put("mac", target.mac).put("ip", target.lanIp ?: "").toString().toByteArray()) }
            val code = c.responseCode
            val body = (if (code < 400) c.inputStream else c.errorStream)?.bufferedReader()?.readText() ?: ""
            if (code >= 400) throw ApiError(runCatching { JSONObject(body).getString("error") }.getOrNull() ?: "HTTP $code")
            JSONObject(body).optInt("packets")
        } finally { c.disconnect() }
    }
    suspend fun action(m: Machine, id: String) = Job.parse(JSONObject(call(m, "/v1/actions/" + Uri.encode(id), "POST")))

    /** POST with a JSON body; returns the response body. */
    suspend fun postJson(m: Machine, path: String, body: JSONObject, timeoutMs: Int = 45000): String = withContext(Dispatchers.IO) {
        val c = URL(m.url + path).openConnection() as HttpURLConnection
        try {
            c.requestMethod = "POST"; c.doOutput = true; c.connectTimeout = 6000; c.readTimeout = timeoutMs
            c.setRequestProperty("Authorization", "Bearer " + m.token)
            c.setRequestProperty("Content-Type", "application/json")
            c.outputStream.use { it.write(body.toString().toByteArray()) }
            val code = c.responseCode
            val text = (if (code < 400) c.inputStream else c.errorStream)?.bufferedReader()?.readText() ?: ""
            if (code >= 400) throw ApiError(runCatching { JSONObject(text).getString("error") }.getOrNull() ?: "HTTP $code")
            text
        } finally { c.disconnect() }
    }

    // Public access (Funnel) on the server.
    suspend fun bluetooth(m: Machine) = BtState.parse(JSONObject(call(m, "/v1/bluetooth")))
    suspend fun bluetoothScan(m: Machine) = BtState.parse(JSONObject(call(m, "/v1/bluetooth/scan", "POST")))
    /** verb: connect, disconnect, pair, forget */
    suspend fun bluetoothDo(m: Machine, id: String, verb: String) = BtState.parse(JSONObject(call(m, "/v1/bluetooth/$id/$verb", "POST")))
    suspend fun funnel(m: Machine) = FunnelState.parse(JSONObject(call(m, "/v1/funnel", timeoutMs = 20000)))
    suspend fun funnelSet(m: Machine, on: Boolean) = FunnelState.parse(JSONObject(postJson(m, "/v1/funnel/" + if (on) "on" else "off", JSONObject())))
    suspend fun funnelAllow(m: Machine, ip: String, note: String) = FunnelState.parse(JSONObject(postJson(m, "/v1/funnel/allow", JSONObject().put("ip", ip).put("note", note))))
    suspend fun funnelUnallow(m: Machine, ip: String) = FunnelState.parse(JSONObject(postJson(m, "/v1/funnel/unallow", JSONObject().put("ip", ip))))
}

data class AllowedIp(val ip: String, val note: String, val added: String)
data class PublicHit(val ip: String, val count: Int, val rejected: Int, val last: String, val lastPath: String, val allowed: Boolean)
data class FunnelState(val on: Boolean, val url: String, val allow: List<AllowedIp>, val recent: List<PublicHit>) {
    companion object {
        fun parse(o: JSONObject) = FunnelState(
            o.optBoolean("on"), o.optString("url"),
            (o.optJSONArray("allow") ?: JSONArray()).objs().map { AllowedIp(it.optString("ip"), it.optString("note"), it.optString("added")) },
            (o.optJSONArray("recent") ?: JSONArray()).objs().map {
                PublicHit(it.optString("ip"), it.optInt("count"), it.optInt("rejected"), it.optString("last"), it.optString("lastPath"), it.optBoolean("allowed"))
            },
        )
    }
}

// ---------- models ----------

fun JSONArray.objs(): List<JSONObject> = (0 until length()).map { getJSONObject(it) }
fun JSONArray.doubles(): List<Double> = (0 until length()).map { optDouble(it, -1.0) }
fun JSONObject.optD(k: String): Double? = if (has(k) && !isNull(k)) optDouble(k).takeIf { !it.isNaN() } else null

data class ActionDef(val id: String, val label: String, val group: String, val confirm: Boolean)

data class Lan(val mac: String, val ip: String, val wired: Boolean, val iface: String)

data class Info(
    val name: String, val kind: String, val os: String, val docker: Boolean, val allowKill: Boolean, val actions: List<ActionDef>,
    val screen: Boolean = false, val wake: Boolean = false, val lan: Lan? = null, val control: Boolean = false,
    val funnel: Boolean = false,
) {
    val isPC get() = kind == "pc"
    companion object {
        fun parse(o: JSONObject) = Info(
            o.optString("name"), o.optString("kind", "server"), o.optString("os"), o.optBoolean("docker"), o.optBoolean("allowKill"),
            (o.optJSONArray("actions") ?: JSONArray()).objs().map { ActionDef(it.getString("id"), it.optString("label"), it.optString("group", "Actions"), it.optBoolean("confirm")) },
            o.optBoolean("screen"), o.optBoolean("wake"),
            o.optJSONObject("lan")?.let { Lan(it.optString("mac"), it.optString("ip"), it.optBoolean("wired"), it.optString("iface")) },
            o.optBoolean("control"), o.optBoolean("funnel"),
        )
    }
}

data class Gpu(
    val name: String, val util: Double, val memUsedMB: Double, val memTotalMB: Double, val tempC: Double?, val powerW: Double?,
    val powerLimitW: Double?, val clockMHz: Double?, val memClockMHz: Double?, val fanPct: Double?, val source: String,
) {
    val vramPct: Double? get() = if (memTotalMB > 0) memUsedMB / memTotalMB * 100 else null
}

data class Disk(val mount: String, val total: Long, val used: Long, val percent: Double)
data class Battery(val percent: Double, val status: String)

data class Proc(val pid: Int, val name: String, val title: String, val cpu: Double, val memMB: Double, val gpu: Double) {
    companion object {
        fun parse(o: JSONObject?): Proc? = o?.let {
            Proc(it.optInt("pid"), it.optString("name"), it.optString("title"), it.optDouble("cpu", 0.0), it.optDouble("memMB", 0.0), it.optDouble("gpu", 0.0))
        }
    }
}

data class Snap(
    val hostname: String, val platform: String, val kernel: String, val uptime: Long,
    val cpuModel: String, val cores: Int, val threads: Int, val cpu: Double, val perCore: List<Double>, val mhz: Double, val cpuTemp: Double?,
    val load: List<Double>?, val memTotal: Long, val memUsed: Long, val memPct: Double, val swapTotal: Long, val swapUsed: Long,
    val disks: List<Disk>, val diskR: Double, val diskW: Double, val netIn: Double, val netOut: Double,
    val temps: List<Pair<String, Double>>, val fans: List<Pair<String, Double>>, val gpus: List<Gpu>, val battery: Battery?,
    val foreground: Proc?, val gpuProc: Proc?, val ctRunning: Int?, val ctTotal: Int?,
) {
    val gpu get() = gpus.firstOrNull()
    companion object {
        fun parse(o: JSONObject): Snap {
            val h = o.optJSONObject("host") ?: JSONObject()
            val c = o.optJSONObject("cpu") ?: JSONObject()
            val m = o.optJSONObject("mem") ?: JSONObject()
            val dio = o.optJSONObject("diskIO") ?: JSONObject()
            val net = o.optJSONObject("net") ?: JSONObject()
            val ct = o.optJSONObject("containers")
            val bat = o.optJSONObject("battery")
            return Snap(
                h.optString("hostname"), h.optString("platform"), h.optString("kernel"), h.optLong("uptime"),
                c.optString("model"), c.optInt("cores"), c.optInt("threads"), c.optDouble("percent", 0.0),
                c.optJSONArray("perCore")?.doubles() ?: emptyList(), c.optDouble("mhz", 0.0), c.optD("tempC"),
                o.optJSONArray("load")?.doubles(), m.optLong("total"), m.optLong("used"), m.optDouble("percent", 0.0), m.optLong("swapTotal"), m.optLong("swapUsed"),
                (o.optJSONArray("disks") ?: JSONArray()).objs().map { Disk(it.optString("mount"), it.optLong("total"), it.optLong("used"), it.optDouble("percent", 0.0)) },
                dio.optDouble("in", 0.0), dio.optDouble("out", 0.0), net.optDouble("in", 0.0), net.optDouble("out", 0.0),
                (o.optJSONArray("temps") ?: JSONArray()).objs().map { it.optString("label") to it.optDouble("c") },
                (o.optJSONArray("fans") ?: JSONArray()).objs().map { it.optString("label") to it.optDouble("rpm") },
                (o.optJSONArray("gpus") ?: JSONArray()).objs().map {
                    Gpu(it.optString("name"), it.optDouble("util", 0.0), it.optDouble("memUsedMB", 0.0), it.optDouble("memTotalMB", 0.0), it.optD("tempC"),
                        it.optD("powerW"), it.optD("powerLimitW"), it.optD("clockMHz"), it.optD("memClockMHz"), it.optD("fanPct"), it.optString("source"))
                },
                bat?.let { Battery(it.optDouble("percent"), it.optString("status")) },
                Proc.parse(o.optJSONObject("foreground")), Proc.parse(o.optJSONObject("gpuProc")),
                ct?.optInt("running"), ct?.optInt("total"),
            )
        }
    }
}

/** Column history; -1 = not measured. */
class History(val t: MutableList<Long>, val cols: MutableMap<String, MutableList<Double>>) {
    fun append(o: History) {
        t.addAll(o.t)
        o.cols.forEach { (k, v) -> cols.getOrPut(k) { mutableListOf() }.addAll(v) }
        val extra = t.size - 900
        if (extra > 0) { repeat(extra) { t.removeAt(0) }; cols.values.forEach { l -> repeat(minOf(extra, l.size)) { l.removeAt(0) } } }
    }
    fun col(k: String): List<Double> = cols[k] ?: emptyList()
    fun has(k: String) = col(k).any { it >= 0 }
    companion object {
        val KEYS = listOf("cpu", "mem", "gpu", "vram", "cpuT", "gpuT", "netIn", "netOut")
        fun parse(o: JSONObject): History {
            val ta = o.optJSONArray("t") ?: JSONArray()
            val t = (0 until ta.length()).map { ta.getLong(it) }.toMutableList()
            val cols = KEYS.associateWith { (o.optJSONArray(it)?.doubles() ?: emptyList()).toMutableList() }.toMutableMap()
            return History(t, cols)
        }
    }
}

data class Container(val id: String, val name: String, val image: String, val state: String, val status: String, val project: String) {
    companion object {
        fun parse(o: JSONObject) = Container(o.optString("id"), o.optString("name"), o.optString("image"), o.optString("state"), o.optString("status"), o.optString("project"))
    }
}

data class Job(val done: Boolean, val ok: Boolean, val output: String) {
    companion object { fun parse(o: JSONObject) = Job(o.optBoolean("done"), o.optBoolean("ok"), o.optString("output")) }
}

fun fmtBytes(b: Double): String {
    var v = b; var i = 0
    val u = listOf("B", "KB", "MB", "GB", "TB")
    while (v >= 1024 && i < 4) { v /= 1024; i++ }
    return if (v < 10 && i > 0) "%.1f %s".format(v, u[i]) else "%.0f %s".format(v, u[i])
}
fun fmtBytes(b: Long) = fmtBytes(b.toDouble())
fun fmtRate(b: Double) = fmtBytes(b) + "/s"
fun fmtUptime(s: Long): String {
    val d = s / 86400; val h = s % 86400 / 3600; val m = s % 3600 / 60
    return (if (d > 0) "${d}d " else "") + "${h}h ${m}m"
}
