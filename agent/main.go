// kite: monitor and control this machine from the kite Android app or the Windows dashboard.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	qrcode "github.com/skip2/go-qrcode"
)

func main() {
	cfgPath := flag.String("config", defaultConfigPath(), "config file (created with defaults if missing)")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "usage: kite [-config file] [run|pair|version]\n  run   serve (default)\n  pair  print the pairing link and QR code for the phone app\n")
	}
	flag.Parse()
	cmd := flag.Arg(0)
	if cmd == "version" {
		fmt.Println("kite", version)
		return
	}
	setupLogging(*cfgPath)
	cfg, created, err := loadConfig(*cfgPath)
	if err != nil {
		fatal(err)
	}
	if created {
		logf("wrote default config %s", *cfgPath)
	}
	switch cmd {
	case "", "run":
	case "open": // started by the installer: also open the dashboard
		openOnStart = true
	case "pair":
		s := &Server{cfg: cfg, tsAddr: tailnetAddr}
		u := s.myURL()
		if u == "" {
			fatal(errors.New("no address for phones: set public_url in " + *cfgPath))
		}
		link := pairLink(cfg.Name, u, cfg.Token)
		if q, err := qrcode.New(link, qrcode.Low); err == nil {
			fmt.Println(q.ToSmallString(false))
		}
		fmt.Println(link)
		return
	default:
		flag.Usage()
		os.Exit(2)
	}

	if beforeServe(cfg, created) {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sampler := newSampler(cfg)
	alerts := newAlerts(cfg)
	sampler.onSample = alerts.Check
	go sampler.Run(ctx)
	alerts.Run(ctx, sampler)
	srv := &Server{cfg: cfg, sampler: sampler, actions: newActions(cfg), alerts: alerts, bt: newBluetooth(), tsAddr: tailnetAddr}
	h := srv.routes()
	ok := false
	for _, l := range cfg.Listen {
		if strings.HasPrefix(l, "tailscale:") {
			go listenTailnet(ctx, strings.TrimPrefix(l, "tailscale:"), h)
			continue
		}
		ln, err := net.Listen("tcp", l)
		if err != nil {
			if alreadyRunning(l) {
				return
			}
			fatal(err)
		}
		ok = true
		logf("kite %s (%s) listening on %s", version, cfg.Name, l)
		go serve(ln, h)
	}
	if !ok && len(cfg.Listen) == 0 {
		fatal(errors.New("nothing to listen on: set listen in the config"))
	}
	runApp(ctx, srv, *cfgPath)
}

var openOnStart bool

func serve(ln net.Listener, h http.Handler) {
	s := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
	if err := s.Serve(ln); err != nil {
		logf("serve %s: %v", ln.Addr(), err)
	}
}

// tailnetAddr returns this machine's Tailscale IPv4 (100.64.0.0/10), or "".
func tailnetAddr() string {
	_, cgnat, _ := net.ParseCIDR("100.64.0.0/10")
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return ""
	}
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil && cgnat.Contains(ipn.IP) {
			return ipn.IP.String()
		}
	}
	return ""
}

// listenTailnet binds only to the Tailscale address, waiting for Tailscale to come up and rebinding if it changes.
func listenTailnet(ctx context.Context, port string, h http.Handler) {
	var cur string
	var ln net.Listener
	for {
		a := tailnetAddr()
		if a != cur {
			if ln != nil {
				ln.Close()
				ln = nil
			}
			if a != "" {
				l, err := net.Listen("tcp", net.JoinHostPort(a, port))
				if err != nil {
					logf("tailnet listen %s: %v", a, err)
				} else {
					ln = l
					logf("listening on tailnet %s:%s", a, port)
					go serve(l, h)
				}
			}
			cur = a
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(15 * time.Second):
		}
	}
}

func fatal(err error) {
	log.Printf("fatal: %v", err)
	showError(err.Error())
	os.Exit(1)
}
