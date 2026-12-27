# kite — monitor and control the server and the PC

```
 Android app (kite.apk) ──https──▶ nginx kite.magickite ──▶ kite agent on magickite (127.0.0.1:8130)
        │                                                       ▲
        └──────http over Tailscale──▶ kite.exe on the PC ───────┘ (Windows dashboard shows the server through it)
                                    (100.x:8130 + 127.0.0.1:8130)
```

One Go program (`agent/`) runs on both machines. It samples metrics every 2 s (keeps 30 min of history), and offers
preset actions. Every request needs the machine's token, except the dashboard opened on the PC itself.

| | Server (magickite) | PC (Windows) |
|---|---|---|
| Metrics | CPU (per core, temp), RAM/swap, load, disks, disk I/O, network, temps, fans, battery, containers | CPU, RAM, **GPU load / VRAM / temp / power / clocks / fan** (nvidia-smi; other GPUs: load + VRAM from Windows counters), **game in front + process using the GPU**, disks, network, temps + fans via LibreHardwareMonitor |
| Control | Docker containers start / stop / restart, DB lab up / down / status | Media keys, volume, lock, screen off, sleep, restart / shut down (30 s, cancellable), end a process |
| Remote | sends Wake-on-LAN for the PC (`wake: true`) | **live screen + remote control** (tap = click, hold = right-click, drag, two-finger scroll, live typing, shortcut keys), **Turn on** from the phone via the server |
| Not offered | shell, killing processes, reboot | shell |

## Install
1. **Server**: already running (`systemctl --user status kite`). Publish it once with
   `sudo ~/work/tools/kite/deploy/install-magickite.sh` (cert SAN, nginx vhost `kite.magickite`, landing card, and the
   downloads https://magickite/kite.apk and https://magickite/kite.exe).
2. **PC**: download https://magickite/kite.exe and run it. It copies itself to `%LOCALAPPDATA%\kite`, starts with
   Windows, asks once for admin to add the firewall rule (TCP 8130 from the tailnet only) and opens the dashboard.
   Tray icon: Open dashboard, Pair phone, Start with Windows, Quit.
   - To show the server in the PC dashboard: on the server run `~/work/tools/kite/bin/kite pair`, copy the
     `kite://` link, PC dashboard → **Add machine** → paste.
   - Optional, for CPU temperature and fans: run [LibreHardwareMonitor](https://github.com/LibreHardwareMonitor/LibreHardwareMonitor)
     as admin with Options → Remote Web Server → Run (port 8085). kite reads http://127.0.0.1:8085/data.json.
3. **Phone**: install https://magickite/kite.apk (Tailscale on). **+** → **Scan QR code**: PC dashboard → **Pair phone**
   shows a QR for each machine (the server's too). Or open a `kite://` link on the phone.

## Home-screen widgets (Android)
Long-press the home screen → Widgets → kite:
- **kite status** (4×2, resizable): every machine with CPU, RAM, temperature; for the PC also GPU load/temp and the game
  or app using the GPU. Tap a machine to open it in the app; **Turn on** appears when the PC is off.
- **kite PC controls** (3×3, resizable): PC load, Lock, Screen off, ⏮ ⏯ ⏭, Vol − / Mute / Vol +. When the PC is off it
  shows one big **Turn on** button (Wake-on-LAN via the server).

They refresh every 15 minutes (Android's minimum for background work), when you tap ↻, after a button press, and
whenever the app's machine list changes. Shut down / restart stay in the app, behind a confirmation.

## Push alerts (Android)
Every agent watches its own machine and the phone app gets a notification within a second when something goes
critical, and another when it clears. No Google/Firebase involved: the app keeps a long-poll connection to each machine
over the tailnet (a foreground service, shown as a silent "Watching for alerts" notification you can hide).

Default rules (per machine, in the `alerts` part of its config.json; thresholds: `0`/missing = default, negative = off):
| rule | default | key |
|---|---|---|
| CPU | ≥ 95 % for 5 min | `cpu` |
| Memory | ≥ 95 % for 2 min | `mem` |
| Any disk | ≥ 90 % full | `disk` |
| CPU temperature | ≥ 95 °C for 1 min | `cpu_temp` |
| GPU temperature | ≥ 87 °C for 1 min | `gpu_temp` |
| On battery (power cut / charger out), battery ≤ 20 % | servers | `battery` (true/false) |
| Machine just booted | servers | `reboot` (true/false) |
| Container crashed (non-zero exit, not stopped by you), OOM-killed, unhealthy | with docker | `containers` (true/false) |

`"ignore": ["container-name", "disk:/mnt/x"]` silences single containers or alert keys; `"off": true` turns alerts off
on that machine. Example: `"alerts": {"cpu": 98, "gpu_temp": 90, "ignore": ["monitoring-cadvisor-1"]}`, then restart kite.

On the phone: 🔔 on the home screen → Alerts: on/off switch, active alerts, recent history, **Send test alert**. For
alerts to arrive while the phone sleeps, tap **Allow background use** there (battery optimisation off for kite).
The PC needs kite.exe 0.5+ for its alerts.

## Bluetooth devices
Phone: the Bluetooth icon on the home screen lists the devices of the phone, the PC and the server with their battery.
PC: the **Bluetooth** card on the dashboard, for the PC itself and for added machines.

| | Battery | Connect / disconnect | Pair new |
|---|---|---|---|
| PC (Windows) | what Windows Settings shows | headphones, headsets, speakers: both. Other classic devices: disconnect only. Low Energy mice, keyboards, controllers: neither, Windows has no call for it (they connect by themselves) | in Windows Settings |
| Server (BlueZ) | if the device reports it | yes | **Find new**, **Pair**, **Forget**; devices that need a code can't be paired |
| Phone | if the device reports it | tried through Android's hidden API; recent Android versions refuse it to apps, then kite opens the Bluetooth settings | in Android settings |

**Desktop widget (PC)**: battery of the Bluetooth devices connected to the PC and to added machines, on the desktop behind
other windows (visible after Win+D). Drag to move, double-click to open kite, right-click for connect / disconnect, show devices
that are not connected, keep on top, hide. Tray menu → **Bluetooth battery widget** brings it back.

## Turn the PC on from the phone (Wake-on-LAN)
The phone can't wake the PC itself over Tailscale, so it asks the server (same LAN, always on) to send the magic
packet. The app remembers the PC's MAC while the PC is on; when it's off the card shows **Turn on**. One-time PC setup:
- BIOS/UEFI: enable "Wake on LAN" / "Power on by PCI-E" (and disable "ErP"/deep sleep if present).
- Device Manager → network adapter → Power Management: "Allow this device to wake the computer" + "Only allow a magic
  packet"; Advanced: "Wake on Magic Packet" = Enabled.
- Control Panel → Power Options → "Choose what the power buttons do": turn off **Fast startup** (it blocks WoL from shutdown).
- Works reliably over Ethernet. Over Wi-Fi most PCs only wake from sleep, not from shut down.

## Public access (server)
The **Public** tab (server only, when config `funnel` names the helper) turns the Tailscale Funnel for
https://magickite.your-tailnet.ts.net/ on and off and manages the public IP allowlist: every public visitor whose IP is
not listed is rejected by nginx. "Recent public visitors" shows the last 24 h from nginx's public.log with a one-tap
**Allow**. The agent runs `sudo -n /usr/local/sbin/magickite-funnel …` (root-owned; validates IPs: public only, at
most /16 or /48), which edits /etc/nginx/public-allow.conf, tests and reloads nginx. Setup: ~/work/magickite-config/SETUP-LOG.md.

## Config
`~/.config/kite/config.json` (server) or `%LOCALAPPDATA%\kite\config.json` (PC), created on first start, mode 600.
- `token`: rotate by editing it and restarting; re-pair the phone afterwards.
- `actions`: `{"id","label","group","cmd":[argv…],"confirm"}`. Commands run without a shell, 15 min timeout.
- `screen` / `control` (PC; default on for Windows): live screen view, and mouse/keyboard control from the phone.
  Control uses Windows SendInput as the logged-in user, so it can't touch the lock screen or admin (UAC) windows.
- `allow_kill`, `builtins` (Windows power/media), `docker`, `gpu` (`none`/`auto`/`nvidia`; keep `none` on magickite:
  nvidia-smi wakes its dGPU), `lhm_url`, `listen` (`tailscale:8130` = this machine's 100.x address only), `public_url`.
- `bluetooth` (default on): list, connect and disconnect Bluetooth devices. `widget` (PC): the desktop widget, `off`,
  `x`/`y`, `top`, `all`; its menu sets these.
- `local_ui`: the dashboard on 127.0.0.1 works without the token (needs the `X-Kite` header, a loopback Host and no
  proxy headers). PC only; never behind nginx.

## Build
```bash
./build.sh            # agent: bin/kite (linux) + bin/kite.exe (windows tray app), then android/dist/kite.apk
./build.sh --no-apk
systemctl --user restart kite
(cd agent && go build -tags fakebt -o /tmp/kite-fake .)   # made-up Bluetooth devices, for trying the UI
```
The APK builds in Docker (`bb-android-build` image, Gradle cache volume shared with bb-android). Signing key:
`android/keystore/` (gitignored) — keep a copy, or the phone can't update in place. Bump `KITE_VERSION_CODE` for updates.

## API (all need `Authorization: Bearer <token>`)
`GET /v1/info · /v1/metrics · /v1/history?since=<ms> · /v1/processes · /v1/containers · /v1/jobs · /v1/pair`,
`GET /v1/screen?w=&q=&m=primary` (JPEG), `POST /v1/actions/{id} · /v1/containers/{id}/{start|stop|restart} ·
/v1/processes/{pid}/kill · /v1/wake {mac,ip} · /v1/alerts/test · /v1/funnel/{on|off|allow|unallow} {ip,note}`, `GET /v1/funnel`, `GET /v1/bluetooth`, `POST /v1/bluetooth/scan · /v1/bluetooth/{address}/{connect|disconnect|pair|forget}`, `GET /v1/alerts?after=<id>&wait=<s≤55>` (long poll:
`{events, active, last}`), `POST /v1/input {m, events:[{t:move|down|up|click|scroll|text|key, x, y, b, n, s, k}]}`.
PC dashboard only: `GET/POST /v1/peers`, `DELETE /v1/peers/{name}`, `/peer/{name}/v1/…` (proxied with the peer's token).

## Not tested yet
The Windows-specific code (tray, GPU counters, nvidia-smi, foreground window, power/media actions, firewall, autostart)
compiles but has only been run on Linux. The desktop widget was tried under Wine; Bluetooth battery, connect and
disconnect on Windows not at all (no hardware here). Check on first install; the log is `%LOCALAPPDATA%\kite\kite.log`.
