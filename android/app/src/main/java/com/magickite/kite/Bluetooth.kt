package com.magickite.kite

import android.Manifest
import android.annotation.SuppressLint
import android.bluetooth.BluetoothClass
import android.bluetooth.BluetoothDevice
import android.bluetooth.BluetoothManager
import android.bluetooth.BluetoothProfile
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.os.Build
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
import androidx.compose.material.icons.filled.*
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import androidx.core.content.ContextCompat
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.suspendCancellableCoroutine
import kotlinx.coroutines.withTimeoutOrNull
import org.json.JSONArray
import org.json.JSONObject
import java.lang.reflect.InvocationTargetException
import kotlin.coroutines.resume

/*
 * Bluetooth devices of the phone, the PC and the server: battery, connect / disconnect.
 * PC and server: GET /v1/bluetooth on their kite agent. Phone: Android's own list (PhoneBt).
 */

data class BtDevice(
    val id: String, val name: String, val kind: String, val le: Boolean, val paired: Boolean, val connected: Boolean, val battery: Int?,
    val canConnect: Boolean, val canDisconnect: Boolean, val hint: String,
) {
    companion object {
        fun parse(o: JSONObject) = BtDevice(
            o.optString("id"), o.optString("name"), o.optString("kind", "other"), o.optBoolean("le"), o.optBoolean("paired"), o.optBoolean("connected"),
            if (o.has("battery")) o.optInt("battery") else null, o.optBoolean("canConnect"), o.optBoolean("canDisconnect"), o.optString("hint"),
        )
    }
}

data class BtState(val error: String, val canPair: Boolean, val scanning: Boolean, val devices: List<BtDevice>) {
    companion object {
        fun parse(o: JSONObject) = BtState(o.optString("error"), o.optBoolean("canPair"), o.optBoolean("scanning"),
            (o.optJSONArray("devices") ?: JSONArray()).objs().map { BtDevice.parse(it) })
    }
}

/** The phone's own Bluetooth. Android has no public API for battery or connecting, so those go through hidden methods. */
@SuppressLint("MissingPermission")
object PhoneBt {
    /** Android refused to let an app connect devices (it wants a system permission): offer the system settings instead. */
    class Blocked : Exception("Android only lets its own settings do this")

    fun allowed(ctx: Context) = Build.VERSION.SDK_INT < 31 ||
        ContextCompat.checkSelfPermission(ctx, Manifest.permission.BLUETOOTH_CONNECT) == PackageManager.PERMISSION_GRANTED

    private fun adapter(ctx: Context) = ctx.getSystemService(BluetoothManager::class.java)?.adapter

    fun state(ctx: Context): BtState {
        val a = adapter(ctx) ?: return BtState("This phone has no Bluetooth", false, false, emptyList())
        if (!a.isEnabled) return BtState("Bluetooth is off on this phone", false, false, emptyList())
        val list = a.bondedDevices.orEmpty().map { d ->
            val on = hidden(d, "isConnected") as? Boolean ?: false
            val battery = (hidden(d, "getBatteryLevel") as? Int)?.takeIf { it in 0..100 }
            BtDevice(d.address, (if (Build.VERSION.SDK_INT >= 30) d.alias else null) ?: d.name ?: d.address, kind(d), d.type == BluetoothDevice.DEVICE_TYPE_LE,
                true, on, battery, !on, on, "")
        }
        return BtState("", false, false, list.sortedWith(compareByDescending<BtDevice> { it.connected }.thenBy { it.name.lowercase() }))
    }

    private fun hidden(d: BluetoothDevice, name: String): Any? = runCatching { BluetoothDevice::class.java.getMethod(name).invoke(d) }.getOrNull()

    private fun kind(d: BluetoothDevice): String {
        val c = d.bluetoothClass ?: return "other"
        return when (c.majorDeviceClass) {
            BluetoothClass.Device.Major.AUDIO_VIDEO -> when (c.deviceClass) {
                BluetoothClass.Device.AUDIO_VIDEO_WEARABLE_HEADSET, BluetoothClass.Device.AUDIO_VIDEO_HANDSFREE -> "headset"
                BluetoothClass.Device.AUDIO_VIDEO_LOUDSPEAKER, BluetoothClass.Device.AUDIO_VIDEO_CAR_AUDIO, BluetoothClass.Device.AUDIO_VIDEO_HIFI_AUDIO -> "speaker"
                else -> "headphones"
            }
            BluetoothClass.Device.Major.PERIPHERAL -> when {
                c.deviceClass and 0x40 != 0 -> "keyboard"
                c.deviceClass and 0x80 != 0 -> "mouse"
                else -> "gamepad"
            }
            BluetoothClass.Device.Major.PHONE -> "phone"
            BluetoothClass.Device.Major.COMPUTER -> "computer"
            BluetoothClass.Device.Major.WEARABLE -> "watch"
            else -> "other"
        }
    }

    private suspend fun proxy(ctx: Context, profile: Int): BluetoothProfile? = withTimeoutOrNull(3000) {
        suspendCancellableCoroutine { k ->
            val l = object : BluetoothProfile.ServiceListener {
                override fun onServiceConnected(p: Int, proxy: BluetoothProfile) { if (k.isActive) k.resume(proxy) }
                override fun onServiceDisconnected(p: Int) {}
            }
            val ok = runCatching { adapter(ctx)?.getProfileProxy(ctx, l, profile) }.getOrNull() == true
            if (!ok && k.isActive) k.resume(null)
        }
    }

    /** Connects or disconnects every profile the device has; throws Blocked if Android doesn't let apps do it. */
    suspend fun set(ctx: Context, id: String, connect: Boolean) {
        val a = adapter(ctx) ?: throw ApiError("no Bluetooth")
        val d = a.getRemoteDevice(id)
        var asked = false; var blocked = false
        for (p in listOf(BluetoothProfile.A2DP, BluetoothProfile.HEADSET, 4 /* HID_HOST */, 22 /* LE_AUDIO */)) {
            val px = proxy(ctx, p) ?: continue
            try {
                val m = px.javaClass.getMethod(if (connect) "connect" else "disconnect", BluetoothDevice::class.java)
                if (m.invoke(px, d) == true) asked = true
            } catch (e: InvocationTargetException) {
                if (e.targetException is SecurityException) blocked = true
            } catch (e: Exception) { blocked = true // method hidden from apps
            } finally { runCatching { a.closeProfileProxy(p, px) } }
        }
        if (!asked) { if (blocked) throw Blocked() else throw ApiError("the phone wouldn't ${if (connect) "connect" else "disconnect"} it") }
        repeat(20) { if (hidden(d, "isConnected") == connect) return; delay(500) }
        throw ApiError(if (connect) "no answer: is it on and close by?" else "it is still connected")
    }

    fun openSettings(ctx: Context) { runCatching { ctx.startActivity(Intent(Settings.ACTION_BLUETOOTH_SETTINGS).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)) } }
}

private fun btIcon(kind: String) = when (kind) {
    "headset" -> Icons.Default.HeadsetMic
    "headphones" -> Icons.Default.Headphones
    "speaker" -> Icons.Default.Speaker
    "mouse" -> Icons.Default.Mouse
    "keyboard" -> Icons.Default.Keyboard
    "gamepad" -> Icons.Default.SportsEsports
    "pen" -> Icons.Default.Edit
    "phone" -> Icons.Default.Smartphone
    "watch" -> Icons.Default.Watch
    "computer" -> Icons.Default.Computer
    else -> Icons.Default.Bluetooth
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun BluetoothScreen(machines: List<Machine>, onBack: () -> Unit) {
    val ctx = LocalContext.current
    val snack = remember { SnackbarHostState() }
    val scope = rememberCoroutineScope()
    var ask by remember { mutableStateOf<Ask?>(null) }
    fun say(msg: String) { scope.launch { snack.currentSnackbarData?.dismiss(); snack.showSnackbar(msg) } }
    BackHandler { onBack() }

    Scaffold(containerColor = K.bg, snackbarHost = { SnackbarHost(snack) }, topBar = {
        TopAppBar(title = { Text("Bluetooth") }, colors = TopAppBarDefaults.topAppBarColors(containerColor = K.panel),
            navigationIcon = { IconButton(onClick = onBack) { Icon(Icons.AutoMirrored.Filled.ArrowBack, "Back") } })
    }) { pad ->
        LazyColumn(Modifier.padding(pad), contentPadding = PaddingValues(12.dp), verticalArrangement = Arrangement.spacedBy(12.dp)) {
            item(key = "phone") { PhoneBluetooth(::say) }
            items(machines, key = { "m" + it.name }) { m -> MachineBluetooth(m, ::say) { ask = it } }
        }
    }
    ask?.let { a ->
        AlertDialog(onDismissRequest = { ask = null }, title = { Text(a.title) }, text = { Text(a.text) },
            confirmButton = { TextButton(onClick = { ask = null; scope.launch { a.run() } }) { Text("Yes", color = K.hot) } },
            dismissButton = { TextButton(onClick = { ask = null }) { Text("Cancel") } })
    }
}

@Composable
private fun PhoneBluetooth(say: (String) -> Unit) {
    val ctx = LocalContext.current
    val scope = rememberCoroutineScope()
    var allowed by remember { mutableStateOf(PhoneBt.allowed(ctx)) }
    var st by remember { mutableStateOf<BtState?>(null) }
    var busy by remember { mutableStateOf<String?>(null) }
    val perm = rememberLauncherForActivityResult(ActivityResultContracts.RequestPermission()) { ok ->
        allowed = ok
        if (!ok) say("Without \"Nearby devices\" kite can't see this phone's Bluetooth. Allow it in Android's app settings.")
    }
    LaunchedEffect(allowed) {
        while (allowed) { st = runCatching { PhoneBt.state(ctx) }.getOrElse { BtState(it.message ?: "can't read Bluetooth", false, false, emptyList()) }; delay(3000) }
    }
    Section("This phone", trailing = { TextButton(onClick = { PhoneBt.openSettings(ctx) }) { Text("Settings") } }) {
        val s = st
        if (!allowed) {
            Text("Allow \"Nearby devices\" to list what is paired with this phone.", color = K.dim, fontSize = 13.sp)
            Button(onClick = { if (Build.VERSION.SDK_INT >= 31) perm.launch(Manifest.permission.BLUETOOTH_CONNECT) }) { Text("Allow") }
        } else if (s != null) BtList(s, busy) { d, verb ->
            scope.launch {
                busy = d.id
                try { PhoneBt.set(ctx, d.id, verb == "connect"); say("✓ ${d.name}: ${verb}ed") }
                catch (e: PhoneBt.Blocked) { say("Android doesn't let apps $verb devices. Tap ${d.name} in its settings."); delay(1200); PhoneBt.openSettings(ctx) }
                catch (e: Exception) { say("✗ ${d.name}: ${e.message}") }
                st = runCatching { PhoneBt.state(ctx) }.getOrDefault(s)
                busy = null
            }
        }
    }
}

@Composable
private fun MachineBluetooth(m: Machine, say: (String) -> Unit, confirm: (Ask) -> Unit) {
    val scope = rememberCoroutineScope()
    var st by remember { mutableStateOf<BtState?>(null) }
    var err by remember { mutableStateOf<String?>(null) }
    var busy by remember { mutableStateOf<String?>(null) }
    LaunchedEffect(m) {
        while (true) {
            if (busy == null) try {
                val n = Api.bluetooth(m)
                if (busy == null) st = n
                err = null
            } catch (e: Exception) { err = if (e.message == "HTTP 404") "Update kite on ${m.name} to see its Bluetooth devices." else "Can't reach ${m.name}" }
            delay(if (st?.scanning == true) 2000 else 5000)
        }
    }
    val s = st
    Section(m.name, trailing = {
        if (s?.canPair == true && err == null) TextButton(enabled = !s.scanning && busy == null, onClick = {
            scope.launch { try { st = Api.bluetoothScan(m) } catch (e: Exception) { say("✗ ${e.message}") } }
        }) { Text(if (s.scanning) "Searching…" else "Find new") }
    }) {
        val e = err
        if (e != null) Text(e, color = K.dim, fontSize = 13.sp)
        else if (s == null) Text("Loading…", color = K.dim, fontSize = 13.sp)
        else BtList(s, busy) { d, verb ->
            val go: suspend () -> Unit = {
                busy = d.id
                try {
                    st = Api.bluetoothDo(m, d.id, verb)
                    say("✓ ${d.name}: " + when (verb) { "pair" -> "paired"; "forget" -> "forgotten"; else -> verb + "ed" })
                } catch (x: Exception) { say("✗ ${d.name}: ${x.message}") }
                busy = null
            }
            if (verb == "forget") confirm(Ask("Forget ${d.name}?", "It has to be paired with ${m.name} again to use it there.", go)) else scope.launch { go() }
        }
    }
}

@Composable
private fun BtList(s: BtState, busy: String?, onDo: (BtDevice, String) -> Unit) {
    if (s.error.isNotEmpty()) Text(s.error, color = K.dim, fontSize = 13.sp)
    else if (s.devices.isEmpty()) Text("No paired devices." + if (s.canPair) " Put a device in pairing mode, then tap Find new." else "", color = K.dim, fontSize = 13.sp)
    s.devices.forEach { d -> key(d.id) { BtRow(d, s.canPair, busy, onDo) } }
}

@Composable
private fun BtRow(d: BtDevice, canForget: Boolean, busy: String?, onDo: (BtDevice, String) -> Unit) {
    var menu by remember { mutableStateOf(false) }
    Column(Modifier.fillMaxWidth().padding(vertical = 4.dp).clip(RoundedCornerShape(10.dp)).background(K.panel2).padding(horizontal = 12.dp, vertical = 8.dp)) {
        Row(verticalAlignment = Alignment.CenterVertically) {
            Icon(btIcon(d.kind), d.kind, tint = if (d.connected) K.cpu else K.dim)
            Spacer(Modifier.width(12.dp))
            Column(Modifier.weight(1f)) {
                Text(d.name, fontWeight = FontWeight.Medium, fontSize = 15.sp, maxLines = 1, overflow = TextOverflow.Ellipsis)
                val state = if (d.connected) "Connected" else if (d.paired) "Not connected" else "New device"
                val bat = d.battery?.let { if (d.connected) "$it%" else "last $it%" } ?: if (d.connected) "battery not reported" else null
                Text(listOfNotNull(state, bat).joinToString(" · "), color = if (d.connected) batteryColor(d.battery) else K.dim, fontSize = 12.sp)
            }
            when {
                busy == d.id -> CircularProgressIndicator(Modifier.size(22.dp), strokeWidth = 2.dp)
                !d.paired -> TextButton(enabled = busy == null, onClick = { onDo(d, "pair") }) { Text("Pair") }
                d.canDisconnect -> TextButton(enabled = busy == null, onClick = { onDo(d, "disconnect") }) { Text("Disconnect") }
                d.canConnect -> TextButton(enabled = busy == null, onClick = { onDo(d, "connect") }) { Text("Connect") }
            }
            if (canForget && d.paired) Box {
                IconButton(enabled = busy == null, onClick = { menu = true }) { Icon(Icons.Default.MoreVert, "More for ${d.name}", tint = K.dim) }
                DropdownMenu(expanded = menu, onDismissRequest = { menu = false }) {
                    DropdownMenuItem(text = { Text("Forget") }, onClick = { menu = false; onDo(d, "forget") })
                }
            }
        }
        if (d.battery != null) {
            Spacer(Modifier.height(6.dp))
            Bar(d.battery.toDouble(), if (d.connected) batteryColor(d.battery) else K.dim)
        }
        if (d.hint.isNotEmpty()) Text(d.hint, color = K.dim, fontSize = 11.sp, modifier = Modifier.padding(top = 4.dp))
    }
}

private fun batteryColor(p: Int?) = when { p == null -> K.dim; p <= 20 -> K.hot; p <= 40 -> K.vram; else -> K.ok }
