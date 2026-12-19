package com.magickite.kite

import android.graphics.BitmapFactory
import androidx.compose.foundation.Image
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.gestures.rememberTransformableState
import androidx.compose.foundation.gestures.transformable
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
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
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import androidx.compose.ui.window.Dialog
import androidx.compose.ui.window.DialogProperties
import kotlinx.coroutines.delay

/** Live view of the PC screen: polls JPEG frames back to back (so the frame rate follows the connection). */
@Composable
fun ScreenView(m: Machine) {
    var frame by remember { mutableStateOf<ImageBitmap?>(null) }
    var err by remember { mutableStateOf<String?>(null) }
    var paused by remember { mutableStateOf(false) }
    var sharp by remember { mutableStateOf(false) }
    var primary by remember { mutableStateOf(false) }
    var full by remember { mutableStateOf(false) }
    var fps by remember { mutableStateOf(0.0) }
    var kb by remember { mutableIntStateOf(0) }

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
                delay(40)
            } catch (e: Exception) {
                err = e.message ?: "can't get the screen"
                delay(2000)
            }
        }
    }

    Column(Modifier.fillMaxSize().verticalScroll(rememberScrollState()).padding(12.dp), verticalArrangement = Arrangement.spacedBy(10.dp)) {
        Box(Modifier.fillMaxWidth().clip(RoundedCornerShape(12.dp)).background(Color.Black).clickable { if (frame != null) full = true },
            contentAlignment = Alignment.Center) {
            val f = frame
            if (f != null) Image(f, "PC screen", Modifier.fillMaxWidth(), contentScale = ContentScale.FillWidth)
            else Box(Modifier.fillMaxWidth().aspectRatio(16f / 9f), contentAlignment = Alignment.Center) {
                if (err == null) CircularProgressIndicator() else Text(err!!, color = K.hot, modifier = Modifier.padding(16.dp))
            }
        }
        Text(
            when {
                paused -> "Paused"
                err != null && frame != null -> "Reconnecting… ($err)"
                else -> "%.1f fps · %d KB/frame · tap the picture for full screen".format(fps, kb)
            }, color = K.dim, fontSize = 12.sp,
        )
        Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
            FilledTonalButton(onClick = { paused = !paused }) {
                Icon(if (paused) Icons.Default.PlayArrow else Icons.Default.Pause, null); Spacer(Modifier.width(6.dp)); Text(if (paused) "Resume" else "Pause")
            }
            FilterChip(selected = sharp, onClick = { sharp = !sharp }, label = { Text("Sharp") })
            FilterChip(selected = primary, onClick = { primary = !primary }, label = { Text("Main screen only") })
        }
        Text("View only. Exclusive-fullscreen games may show black (borderless/windowed is fine); the lock screen and admin prompts can't be captured. \"Sharp\" uses more data.",
            color = K.dim, fontSize = 12.sp)
    }

    if (full) {
        Dialog(onDismissRequest = { full = false }, properties = DialogProperties(usePlatformDefaultWidth = false)) {
            var scale by remember { mutableFloatStateOf(1f) }
            var offset by remember { mutableStateOf(Offset.Zero) }
            val ts = rememberTransformableState { z, pan, _ ->
                scale = (scale * z).coerceIn(1f, 6f)
                offset = if (scale == 1f) Offset.Zero else offset + pan
            }
            Box(Modifier.fillMaxSize().background(Color.Black).transformable(ts), contentAlignment = Alignment.Center) {
                frame?.let {
                    Image(it, "PC screen", Modifier.fillMaxSize().graphicsLayer(scaleX = scale, scaleY = scale, translationX = offset.x, translationY = offset.y),
                        contentScale = ContentScale.Fit)
                }
                IconButton(onClick = { full = false }, modifier = Modifier.align(Alignment.TopEnd).padding(8.dp)) {
                    Icon(Icons.Default.Close, "Close", tint = Color.White)
                }
                Text("Pinch to zoom · rotate the phone for landscape", color = Color(0x99FFFFFF), fontSize = 11.sp,
                    modifier = Modifier.align(Alignment.BottomCenter).padding(12.dp))
            }
        }
    }
}
