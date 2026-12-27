package com.magickite.kite

import android.content.Intent
import android.os.Bundle
import androidx.activity.ComponentActivity
import androidx.activity.compose.BackHandler
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.compose.setContent
import androidx.compose.foundation.ExperimentalFoundationApi
import androidx.compose.foundation.background
import androidx.compose.foundation.combinedClickable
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
import com.journeyapps.barcodescanner.ScanContract
import com.journeyapps.barcodescanner.ScanOptions
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch

class MainActivity : ComponentActivity() {
    companion object {
        const val EXTRA_OPEN = "open" // machine name, from a home-screen widget or alert tap
        const val EXTRA_ALERTS = "alerts" // open the alerts screen
    }
    private val pendingLink = mutableStateOf<String?>(null)
    private val pendingOpen = mutableStateOf<String?>(null)
    private val pendingAlerts = mutableStateOf(false)

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        pendingLink.value = intent?.dataString
        pendingOpen.value = intent?.getStringExtra(EXTRA_OPEN)
        pendingAlerts.value = intent?.getBooleanExtra(EXTRA_ALERTS, false) == true
        Alerting.channels(this)
        Alerting.sync(this)
        setContent { MaterialTheme(colorScheme = KiteColors) { App(pendingLink, pendingOpen, pendingAlerts) } }
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        pendingLink.value = intent.dataString
        pendingOpen.value = intent.getStringExtra(EXTRA_OPEN)
        pendingAlerts.value = intent.getBooleanExtra(EXTRA_ALERTS, false)
    }
}

/** Live state of one machine on the home screen. */
data class Live(val info: Info? = null, val snap: Snap? = null, val error: String? = null)

@Composable
fun App(pendingLink: MutableState<String?>, pendingOpen: MutableState<String?>, pendingAlerts: MutableState<Boolean>) {
    val ctx = LocalContext.current
    var machines by remember { mutableStateOf(Store.load(ctx)) }
    var open by remember { mutableStateOf<Machine?>(null) }
    var showAlerts by remember { mutableStateOf(false) }
    var showBt by remember { mutableStateOf(false) }
    var adding by remember { mutableStateOf<Machine?>(null) }
    var showAdd by remember { mutableStateOf(false) }
    // ask once for the notification permission (Android 13+), so alerts can show
    val askNotify = rememberLauncherForActivityResult(androidx.activity.result.contract.ActivityResultContracts.RequestPermission()) {}
    LaunchedEffect(machines.isNotEmpty()) {
        val p = Alerting.prefs(ctx)
        if (machines.isNotEmpty() && Alerting.enabled(ctx) && !Alerting.canNotify(ctx) && android.os.Build.VERSION.SDK_INT >= 33 && !p.getBoolean("asked", false)) {
            p.edit().putBoolean("asked", true).apply()
            askNotify.launch(android.Manifest.permission.POST_NOTIFICATIONS)
        }
    }
    LaunchedEffect(pendingAlerts.value) {
        if (pendingAlerts.value) { showAlerts = true; open = null; showAdd = false; showBt = false }
        pendingAlerts.value = false
    }

    fun save(ms: List<Machine>) { machines = ms; Store.save(ctx, ms) }

    LaunchedEffect(pendingLink.value) {
        pendingLink.value?.let { Store.parseLink(it)?.let { m -> adding = m; showAdd = true } }
        pendingLink.value = null
    }
    LaunchedEffect(pendingOpen.value) {
        pendingOpen.value?.let { n -> machines.firstOrNull { it.name == n }?.let { open = it; showAdd = false; showAlerts = false; showBt = false } }
        pendingOpen.value = null
    }

    Surface(color = K.bg, modifier = Modifier.fillMaxSize()) {
        val o = open
        when {
            showAdd -> AddScreen(adding, onDone = { m ->
                if (m != null) save(machines.filter { it.name != m.name } + m)
                showAdd = false; adding = null
            })
            showAlerts -> AlertsScreen(machines, onBack = { showAlerts = false })
            showBt -> BluetoothScreen(machines, onBack = { showBt = false })
            o != null -> {
                BackHandler { open = null }
                DetailScreen(o, onBack = { open = null })
            }
            else -> HomeScreen(machines, onOpen = { open = it }, onAdd = { adding = null; showAdd = true }, onAlerts = { showAlerts = true }, onBluetooth = { showBt = true },
                onRemove = { m -> save(machines.filter { it != m }) },
                onUpdate = { m -> save(machines.map { if (it.name == m.name) m else it }) })
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class, ExperimentalFoundationApi::class)
@Composable
fun HomeScreen(machines: List<Machine>, onOpen: (Machine) -> Unit, onAdd: () -> Unit, onAlerts: () -> Unit, onBluetooth: () -> Unit, onRemove: (Machine) -> Unit, onUpdate: (Machine) -> Unit) {
    val live = remember { mutableStateMapOf<String, Live>() }
    var removing by remember { mutableStateOf<Machine?>(null) }
    var ask by remember { mutableStateOf<Ask?>(null) }
    val waking = remember { mutableStateMapOf<String, Long>() }
    val snack = remember { SnackbarHostState() }
    val scope = rememberCoroutineScope()
    fun say(msg: String) { scope.launch { snack.currentSnackbarData?.dismiss(); snack.showSnackbar(msg) } }

    // poll every machine every 3 s while this screen is shown
    machines.forEach { m ->
        LaunchedEffect(m) {
            while (true) {
                try {
                    val info = live[m.name]?.info ?: Api.info(m)
                    live[m.name] = Live(info, Api.metrics(m))
                    waking.remove(m.name)
                    // remember the PC's LAN MAC/IP while it's on, so we can wake it when it's off
                    info.lan?.let { if (!info.wake && it.mac.isNotEmpty() && (m.mac != it.mac || m.lanIp != it.ip)) onUpdate(m.copy(mac = it.mac, lanIp = it.ip)) }
                } catch (e: Exception) {
                    live[m.name] = Live(live[m.name]?.info, null, e.message ?: e.javaClass.simpleName)
                }
                delay(3000)
            }
        }
    }

    Scaffold(
        containerColor = K.bg,
        snackbarHost = { SnackbarHost(snack) },
        topBar = {
            TopAppBar(title = { Text("🪁 kite", fontWeight = FontWeight.SemiBold) },
                colors = TopAppBarDefaults.topAppBarColors(containerColor = K.panel),
                actions = { IconButton(onClick = onBluetooth) { Icon(Icons.Default.Bluetooth, "Bluetooth devices") }; if (machines.isNotEmpty()) AlertBell(onAlerts); IconButton(onClick = onAdd) { Icon(Icons.Default.Add, "Add machine") } })
        },
    ) { pad ->
        if (machines.isEmpty()) {
            Column(Modifier.padding(pad).fillMaxSize().padding(24.dp), verticalArrangement = Arrangement.Center, horizontalAlignment = Alignment.CenterHorizontally) {
                Text("No machines yet", fontSize = 18.sp)
                Spacer(Modifier.height(8.dp))
                Text("On your PC: tray icon → Pair phone. On the server: run `kite pair`. Then scan the QR code here.", color = K.dim, fontSize = 14.sp)
                Spacer(Modifier.height(16.dp))
                Button(onClick = onAdd) { Text("Add machine") }
            }
        } else {
            LazyColumn(Modifier.padding(pad), contentPadding = PaddingValues(12.dp), verticalArrangement = Arrangement.spacedBy(12.dp)) {
                items(machines, key = { it.name }) { m ->
                    val l = live[m.name]
                    val waker = machines.firstOrNull { it.name != m.name && live[it.name]?.info?.wake == true && live[it.name]?.snap != null }
                    val canWake = m.mac != null && waker != null && l?.snap == null && l?.error != null
                    val w = waking[m.name]
                    MachineCard(
                        m, l, Modifier.combinedClickable(onClick = { onOpen(m) }, onLongClick = { removing = m }),
                        wakingSince = w,
                        onWake = if (canWake) ({
                            scope.launch {
                                try {
                                    Api.wake(waker!!, m)
                                    waking[m.name] = System.currentTimeMillis()
                                    say("Wake signal sent to ${m.name} via ${waker.name}. It usually takes 20–60 s to come online.")
                                } catch (e: Exception) { say("✗ Wake failed: ${e.message}") }
                            }
                        }) else null,
                        onPower = { a ->
                            val go: suspend () -> Unit = {
                                try { val j = Api.action(m, a.id); say((if (!j.done || j.ok) "✓ " else "✗ ") + a.label) } catch (e: Exception) { say("✗ ${a.label}: ${e.message}") }
                            }
                            if (a.confirm) ask = Ask("${a.label}?", "${a.label} on ${m.name}.", go) else scope.launch { go() }
                        },
                    )
                }
            }
        }
    }
    ask?.let { a ->
        AlertDialog(onDismissRequest = { ask = null }, title = { Text(a.title) }, text = { Text(a.text) },
            confirmButton = { TextButton(onClick = { ask = null; scope.launch { a.run() } }) { Text("Yes", color = K.hot) } },
            dismissButton = { TextButton(onClick = { ask = null }) { Text("Cancel") } })
    }
    removing?.let { m ->
        AlertDialog(onDismissRequest = { removing = null },
            title = { Text("Remove ${m.name}?") }, text = { Text("You can add it again by scanning its pairing QR code.") },
            confirmButton = { TextButton(onClick = { onRemove(m); removing = null }) { Text("Remove", color = K.hot) } },
            dismissButton = { TextButton(onClick = { removing = null }) { Text("Cancel") } })
    }
}

@Composable
fun MachineCard(m: Machine, l: Live?, modifier: Modifier, wakingSince: Long? = null, onWake: (() -> Unit)? = null, onPower: (ActionDef) -> Unit = {}) {
    val s = l?.snap
    val pc = l?.info?.isPC == true || (l?.info == null && m.mac != null)
    Column(modifier.fillMaxWidth().clip(RoundedCornerShape(16.dp)).background(K.panel).padding(16.dp)) {
        Row(verticalAlignment = Alignment.CenterVertically) {
            Icon(if (pc) Icons.Default.SportsEsports else Icons.Default.Dns, null, tint = K.cpu)
            Spacer(Modifier.width(10.dp))
            Column(Modifier.weight(1f)) {
                Text(m.name, fontWeight = FontWeight.SemiBold, fontSize = 17.sp)
                Text(if (s != null) "${s.platform} · up ${fmtUptime(s.uptime)}" else l?.error ?: "connecting…",
                    color = if (l?.error != null && s == null) K.hot else K.dim, fontSize = 12.sp, maxLines = 1, overflow = TextOverflow.Ellipsis)
            }
            Dot(if (s != null) true else if (l?.error != null) false else null)
        }
        if (s != null) {
            Spacer(Modifier.height(12.dp))
            Row(horizontalArrangement = Arrangement.SpaceBetween, modifier = Modifier.fillMaxWidth()) {
                Ring("CPU", s.cpu, "${s.cpu.toInt()}%", K.cpu, modifier = Modifier.weight(1f))
                Ring("RAM", s.memPct, "${s.memPct.toInt()}%", K.mem, modifier = Modifier.weight(1f))
                val g = s.gpu
                if (g != null) Ring("GPU", g.util, "${g.util.toInt()}%", K.gpu, modifier = Modifier.weight(1f))
                val t = g?.tempC ?: s.cpuTemp
                if (t != null) Ring(if (g?.tempC != null) "GPU °C" else "CPU °C", t, "${t.toInt()}°", K.temp(t), modifier = Modifier.weight(1f))
            }
            val gp = s.gpuProc
            if (pc && gp != null && gp.gpu >= 5) {
                Spacer(Modifier.height(10.dp))
                Text("🎮 ${gp.name.removeSuffix(".exe")} · ${gp.gpu.toInt()}% GPU", color = K.gpu, fontSize = 13.sp)
            }
            Spacer(Modifier.height(8.dp))
            val bits = mutableListOf("↓ ${fmtRate(s.netIn)}", "↑ ${fmtRate(s.netOut)}")
            if (s.ctTotal != null) bits += "${s.ctRunning}/${s.ctTotal} containers"
            s.battery?.let { bits += "🔋 ${it.percent.toInt()}%" }
            Text(bits.joinToString("  ·  "), color = K.dim, fontSize = 12.sp)
            val power = l?.info?.actions?.filter { it.group == "Power" }.orEmpty()
            if (power.isNotEmpty()) {
                var menu by remember { mutableStateOf(false) }
                Spacer(Modifier.height(10.dp))
                Box {
                    OutlinedButton(onClick = { menu = true }) {
                        Icon(Icons.Default.PowerSettingsNew, null, Modifier.size(18.dp)); Spacer(Modifier.width(6.dp)); Text("Power")
                    }
                    DropdownMenu(expanded = menu, onDismissRequest = { menu = false }) {
                        power.forEach { a ->
                            DropdownMenuItem(text = { Text(a.label) }, leadingIcon = { Icon(actionIcon(a.id), null) }, onClick = { menu = false; onPower(a) })
                        }
                    }
                }
            }
        } else if (wakingSince != null && System.currentTimeMillis() - wakingSince < 180_000) {
            Spacer(Modifier.height(12.dp))
            Row(verticalAlignment = Alignment.CenterVertically) {
                CircularProgressIndicator(Modifier.size(18.dp), strokeWidth = 2.dp); Spacer(Modifier.width(10.dp))
                Text("Waking up… (if nothing happens in ~2 min, check Wake-on-LAN in the BIOS / network adapter)", color = K.dim, fontSize = 12.sp)
            }
            if (onWake != null) TextButton(onClick = onWake) { Text("Send again") }
        } else if (onWake != null) {
            Spacer(Modifier.height(12.dp))
            Button(onClick = onWake) { Icon(Icons.Default.PowerSettingsNew, null, Modifier.size(18.dp)); Spacer(Modifier.width(6.dp)); Text("Turn on") }
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun AddScreen(prefill: Machine?, onDone: (Machine?) -> Unit) {
    var name by remember(prefill) { mutableStateOf(prefill?.name ?: "") }
    var url by remember(prefill) { mutableStateOf(prefill?.url ?: "") }
    var token by remember(prefill) { mutableStateOf(prefill?.token ?: "") }
    var err by remember { mutableStateOf<String?>(null) }
    var busy by remember { mutableStateOf(false) }
    var pasted by remember { mutableStateOf("") }
    val scope = rememberCoroutineScope()

    fun fill(m: Machine) { name = m.name; url = m.url; token = m.token; err = null }
    val scan = rememberLauncherForActivityResult(ScanContract()) { r ->
        val m = r.contents?.let { Store.parseLink(it) }
        if (m != null) fill(m) else if (r.contents != null) err = "That QR code isn't a kite pairing code."
    }
    BackHandler { onDone(null) }

    Scaffold(containerColor = K.bg, topBar = {
        TopAppBar(title = { Text("Add machine") }, colors = TopAppBarDefaults.topAppBarColors(containerColor = K.panel),
            navigationIcon = { IconButton(onClick = { onDone(null) }) { Icon(Icons.AutoMirrored.Filled.ArrowBack, "Back") } })
    }) { pad ->
        Column(Modifier.padding(pad).padding(16.dp).fillMaxSize(), verticalArrangement = Arrangement.spacedBy(12.dp)) {
            Button(onClick = {
                scan.launch(ScanOptions().setDesiredBarcodeFormats(ScanOptions.QR_CODE).setPrompt("Scan the kite pairing code").setBeepEnabled(false).setOrientationLocked(false))
            }, modifier = Modifier.fillMaxWidth()) { Icon(Icons.Default.QrCodeScanner, null); Spacer(Modifier.width(8.dp)); Text("Scan QR code") }
            OutlinedTextField(pasted, { pasted = it; Store.parseLink(it)?.let { m -> fill(m) } }, label = { Text("…or paste a kite:// link") }, singleLine = true, modifier = Modifier.fillMaxWidth())
            HorizontalDivider(color = K.line)
            OutlinedTextField(name, { name = it }, label = { Text("Name") }, singleLine = true, modifier = Modifier.fillMaxWidth())
            OutlinedTextField(url, { url = it.trim() }, label = { Text("Address (https://kite.magickite or http://100.x.x.x:8130)") }, singleLine = true, modifier = Modifier.fillMaxWidth())
            OutlinedTextField(token, { token = it.trim() }, label = { Text("Token") }, singleLine = true, modifier = Modifier.fillMaxWidth())
            err?.let { Text(it, color = K.hot, fontSize = 13.sp) }
            Button(enabled = !busy && name.isNotBlank() && url.isNotBlank() && token.isNotBlank(), onClick = {
                busy = true; err = null
                val m = Machine(name.trim(), url.trimEnd('/'), token)
                scope.launch {
                    try { Api.info(m); onDone(m) } catch (e: Exception) { err = "Can't connect: ${e.message ?: e.javaClass.simpleName}" }
                    busy = false
                }
            }, modifier = Modifier.fillMaxWidth()) { Text(if (busy) "Checking…" else "Connect & save") }
            Text("The phone must be on your tailnet (Tailscale on).", color = K.dim, fontSize = 12.sp)
        }
    }
}
