package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
)

// Action is a button the clients show. Builtin actions (power, media keys) are filled in by the OS-specific code;
// configured actions run Cmd (argv, no shell) on this machine.
type Action struct {
	ID      string   `json:"id"`
	Label   string   `json:"label"`
	Group   string   `json:"group,omitempty"`
	Cmd     []string `json:"cmd,omitempty"`
	Confirm bool     `json:"confirm"`
	builtin func() error
}

// Peer is another kite agent this one can show in its local dashboard (the Windows app shows the server this way).
type Peer struct {
	Name  string `json:"name"`
	URL   string `json:"url"`
	Token string `json:"token"`
}

// WidgetConfig is the desktop battery widget (Windows). Its right-click menu and the tray menu change these.
type WidgetConfig struct {
	Off bool `json:"off,omitempty"`
	X   *int `json:"x,omitempty"` // top-left corner, screen pixels; nil = top right
	Y   *int `json:"y,omitempty"`
	Top bool `json:"top,omitempty"` // above other windows instead of on the desktop
	All bool `json:"all,omitempty"` // also show devices that are not connected
}

type Config struct {
	Name      string   `json:"name"`
	Kind      string   `json:"kind"`   // "server" or "pc": only changes how clients lay out the dashboard
	Listen    []string `json:"listen"` // "127.0.0.1:8130"; "tailscale:8130" = this machine's 100.x tailnet address
	PublicURL string   `json:"public_url,omitempty"`
	Token     string   `json:"token"`
	// LocalUI lets the dashboard on 127.0.0.1 work without the token (Windows app). Never set it behind a proxy.
	LocalUI   bool         `json:"local_ui"`
	Docker    bool         `json:"docker"`
	GPU       string       `json:"gpu"`               // "none", "auto" (nvidia-smi if present, else Windows counters), "nvidia"
	LHMURL    string       `json:"lhm_url,omitempty"` // LibreHardwareMonitor web server, e.g. http://127.0.0.1:8085/data.json
	AllowKill bool         `json:"allow_kill"`        // clients may end processes
	Builtins  bool         `json:"builtins"`          // OS power/media actions (Windows)
	Screen    *bool        `json:"screen,omitempty"`  // clients may view the screen (default: on for Windows)
	Control   *bool        `json:"control,omitempty"` // clients may move the mouse and type (default: on for Windows, needs screen)
	Wake      bool         `json:"wake"`              // this machine sends Wake-on-LAN packets for the phone (server)
	Funnel    string       `json:"funnel,omitempty"`  // path of the public-access helper (magickite-funnel), run with sudo -n
	Actions   []Action     `json:"actions"`
	Peers     []Peer       `json:"peers,omitempty"`
	Alerts    AlertConfig  `json:"alerts"`
	Bluetooth *bool        `json:"bluetooth,omitempty"` // list, connect and disconnect Bluetooth devices (default: on)
	Widget    WidgetConfig `json:"widget,omitzero"`     // Windows: Bluetooth battery widget on the desktop

	mu   sync.Mutex
	path string
}

func defaultConfigPath() string {
	if runtime.GOOS == "windows" {
		if d := os.Getenv("LOCALAPPDATA"); d != "" {
			return filepath.Join(d, "kite", "config.json")
		}
	}
	d, err := os.UserConfigDir()
	if err != nil {
		d = "."
	}
	return filepath.Join(d, "kite", "config.json")
}

func newToken() string {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func defaultConfig() *Config {
	host, _ := os.Hostname()
	c := &Config{Name: host, Token: newToken(), Actions: []Action{}}
	if runtime.GOOS == "windows" {
		c.Kind = "pc"
		c.Listen = []string{"127.0.0.1:8130", "tailscale:8130"}
		c.LocalUI = true
		c.GPU = "auto"
		c.LHMURL = "http://127.0.0.1:8085/data.json"
		c.AllowKill = true
		c.Builtins = true
	} else {
		c.Kind = "server"
		c.Listen = []string{"127.0.0.1:8130"}
		c.Docker = true
		c.GPU = "none"
		c.Wake = true
	}
	return c
}

// loadConfig reads path; if it does not exist it writes the defaults there (created reports that).
func loadConfig(path string) (c *Config, created bool, err error) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		c = defaultConfig()
		c.path = path
		return c, true, c.Save()
	}
	if err != nil {
		return nil, false, err
	}
	c = &Config{}
	if err := json.Unmarshal(b, c); err != nil {
		return nil, false, fmt.Errorf("%s: %w", path, err)
	}
	c.path = path
	if len(c.Token) < 16 {
		return nil, false, fmt.Errorf("%s: token missing or shorter than 16 characters", path)
	}
	if c.Kind == "" {
		c.Kind = "server"
	}
	if c.GPU == "" {
		c.GPU = "none"
	}
	return c, false, nil
}

func (c *Config) Save() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(c.path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp := c.path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, c.path)
}

func (c *Config) bluetoothOn() bool { return c.Bluetooth == nil || *c.Bluetooth }

func (c *Config) widget() WidgetConfig {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Widget
}

func (c *Config) setWidget(f func(*WidgetConfig)) {
	c.mu.Lock()
	f(&c.Widget)
	c.mu.Unlock()
	if err := c.Save(); err != nil {
		logf("save config: %v", err)
	}
}

func (c *Config) screenOn() bool {
	if c.Screen != nil {
		return *c.Screen
	}
	return runtime.GOOS == "windows"
}

func (c *Config) controlOn() bool {
	if !c.screenOn() {
		return false
	}
	if c.Control != nil {
		return *c.Control
	}
	return runtime.GOOS == "windows"
}

func (c *Config) peers() []Peer {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]Peer(nil), c.Peers...)
}

func (c *Config) setPeer(p Peer) error {
	c.mu.Lock()
	found := false
	for i := range c.Peers {
		if c.Peers[i].Name == p.Name {
			c.Peers[i] = p
			found = true
		}
	}
	if !found {
		c.Peers = append(c.Peers, p)
	}
	c.mu.Unlock()
	return c.Save()
}

func (c *Config) removePeer(name string) error {
	c.mu.Lock()
	out := c.Peers[:0]
	for _, p := range c.Peers {
		if p.Name != name {
			out = append(out, p)
		}
	}
	c.Peers = out
	c.mu.Unlock()
	return c.Save()
}
