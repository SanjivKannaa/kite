package com.magickite.kite

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.*
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch

/** Server only: turn the public Funnel on/off and manage which public IPs may come in (everyone else is rejected). */
@Composable
fun PublicAccess(m: Machine, say: (String) -> Unit, confirm: (Ask) -> Unit) {
    var st by remember { mutableStateOf<FunnelState?>(null) }
    var err by remember { mutableStateOf<String?>(null) }
    var busy by remember { mutableStateOf(false) }
    var ip by remember { mutableStateOf("") }
    var note by remember { mutableStateOf("") }
    val scope = rememberCoroutineScope()

    LaunchedEffect(m) {
        while (true) {
            if (!busy) try { st = Api.funnel(m); err = null } catch (e: Exception) { err = e.message ?: "can't load" }
            delay(10000)
        }
    }
    fun change(label: String, f: suspend () -> FunnelState) {
        scope.launch {
            busy = true
            try { st = f(); say("✓ $label") } catch (e: Exception) { say("✗ ${e.message}") }
            busy = false
        }
    }

    val s = st
    if (s == null) {
        Box(Modifier.fillMaxSize(), contentAlignment = Alignment.Center) { if (err == null) CircularProgressIndicator() else Text(err!!, color = K.hot) }
        return
    }
    LazyColumn(contentPadding = PaddingValues(12.dp), verticalArrangement = Arrangement.spacedBy(12.dp)) {
        item {
            Section("Public access") {
                Row(verticalAlignment = Alignment.CenterVertically) {
                    Column(Modifier.weight(1f)) {
                        Text(if (s.on) "ON: reachable from the internet" else "OFF: tailnet only", fontWeight = FontWeight.SemiBold, color = if (s.on) K.warn else K.ok)
                        Text(if (s.on) s.url else "Funnel is stopped", color = K.dim, fontSize = 12.sp)
                    }
                    if (busy) CircularProgressIndicator(Modifier.size(22.dp), strokeWidth = 2.dp)
                    else Switch(checked = s.on, onCheckedChange = { on ->
                        if (on) confirm(Ask("Turn on public access?",
                            "Every app except Vaultwarden gets a public name (<app>.your-tailnet.ts.net), reachable only from the " +
                                (if (s.allow.isEmpty()) "allowed IPs (none yet, so nobody gets in)." else "${s.allow.size} allowed IP(s).")) {
                            busy = true
                            try { st = Api.funnelSet(m, true); say("✓ Public access on") } catch (e: Exception) { say("✗ ${e.message}") }
                            busy = false
                        })
                        else change("Public access off") { Api.funnelSet(m, false) }
                    })
                }
            }
        }
        item {
            Section("Allowed IPs", trailing = { Text("others rejected", color = K.dim, fontSize = 11.sp) }) {
                if (s.allow.isEmpty()) Text("None. Every public visitor is rejected.", color = K.dim, fontSize = 13.sp)
                s.allow.forEach { a ->
                    Row(Modifier.fillMaxWidth().padding(vertical = 2.dp), verticalAlignment = Alignment.CenterVertically) {
                        Column(Modifier.weight(1f)) {
                            Text(a.ip, fontFamily = FontFamily.Monospace, fontSize = 14.sp)
                            Text(listOf(a.note.takeIf { it != "-" }, "added ${a.added.replace('T', ' ')}").filterNotNull().joinToString(" · "), color = K.dim, fontSize = 11.sp)
                        }
                        IconButton(enabled = !busy, onClick = {
                            confirm(Ask("Remove ${a.ip}?", "Visitors from ${a.ip} will be rejected.") {
                                busy = true
                                try { st = Api.funnelUnallow(m, a.ip); say("✓ Removed ${a.ip}") } catch (e: Exception) { say("✗ ${e.message}") }
                                busy = false
                            })
                        }) { Icon(Icons.Default.Delete, "Remove ${a.ip}", tint = K.hot) }
                    }
                }
                Spacer(Modifier.height(8.dp))
                OutlinedTextField(ip, { ip = it.trim() }, label = { Text("IP or network (1.2.3.4 or 1.2.3.0/24)") }, singleLine = true, modifier = Modifier.fillMaxWidth())
                OutlinedTextField(note, { note = it }, label = { Text("Note (optional)") }, singleLine = true, modifier = Modifier.fillMaxWidth())
                Spacer(Modifier.height(6.dp))
                FilledTonalButton(enabled = !busy && ip.isNotEmpty(), onClick = {
                    val x = ip; val n = note
                    change("Allowed $x") { Api.funnelAllow(m, x, n).also { ip = ""; note = "" } }
                }) { Icon(Icons.Default.Add, null, Modifier.size(18.dp)); Spacer(Modifier.width(6.dp)); Text("Allow") }
            }
        }
        item {
            Section("Recent public visitors", trailing = { Text("last 24 h", color = K.dim, fontSize = 11.sp) }) {
                if (s.recent.isEmpty()) Text("Nobody yet.", color = K.dim, fontSize = 13.sp)
                Text("Tip: open the site from the office, then allow the IP that shows up here.", color = K.dim, fontSize = 11.sp)
                Spacer(Modifier.height(4.dp))
                s.recent.forEach { h ->
                    Row(Modifier.fillMaxWidth().clip(RoundedCornerShape(8.dp)).background(K.panel2).padding(horizontal = 10.dp, vertical = 6.dp).padding(bottom = 0.dp),
                        verticalAlignment = Alignment.CenterVertically) {
                        Column(Modifier.weight(1f)) {
                            Text(h.ip, fontFamily = FontFamily.Monospace, fontSize = 13.sp, maxLines = 1, overflow = TextOverflow.Ellipsis)
                            Text("${h.count} req · ${if (h.allowed) "allowed" else "rejected"} · last ${h.last.drop(11).take(5)} ${h.lastPath}",
                                color = if (h.allowed) K.ok else K.dim, fontSize = 11.sp, maxLines = 1, overflow = TextOverflow.Ellipsis)
                        }
                        if (!h.allowed) TextButton(enabled = !busy, onClick = {
                            confirm(Ask("Allow ${h.ip}?", "Visitors from ${h.ip} will reach every public app (each app's own login; admin apps also need your Google login).") {
                                busy = true
                                try { st = Api.funnelAllow(m, h.ip, "from kite"); say("✓ Allowed ${h.ip}") } catch (e: Exception) { say("✗ ${e.message}") }
                                busy = false
                            })
                        }) { Text("Allow") }
                    }
                    Spacer(Modifier.height(4.dp))
                }
            }
        }
    }
}
