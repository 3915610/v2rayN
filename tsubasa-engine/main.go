package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/AFK-in-RL/tsubasa/crypto"
	"github.com/AFK-in-RL/tsubasa/relay"
)

// Release builds set engineVersion with -X main.engineVersion=...
var engineVersion = "dev"

func versionLine() string {
	return "tsubasa-engine " + engineVersion + " (tsubasa 312.25)"
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stdout, "TSUBASA_ERROR", strings.Join(strings.Fields(err.Error()), " "))
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 1 && args[0] == "-version" {
		_, err := fmt.Fprintln(os.Stdout, versionLine())
		return err
	}
	fs := flag.NewFlagSet("tsubasa-engine", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	path := fs.String("config", "", "configuration file")
	if err := fs.Parse(args); err != nil || *path == "" || fs.NArg() != 0 {
		return errors.New("expected -config <file>")
	}
	log.Print(versionLine())
	data, err := os.ReadFile(*path)
	if err != nil {
		return fmt.Errorf("cannot read config file %s: %w", *path, err)
	}
	var cfg config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return errors.New(cfg.safe(fmt.Sprintf("invalid config JSON: %v", err)))
	}
	if err := cfg.normalize(); err != nil {
		return err
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin) // EOF 和不可恢复的读取错误都表示控制管道断开。
		cancel()
	}()

	servers, err := parseServers(ctx, cfg.Servers)
	if ctx.Err() != nil {
		return nil
	}
	if err != nil {
		return err
	}
	for i, addr := range servers {
		log.Printf("node %q server[%d] resolved to %s", cfg.safe(cfg.Name), i, addr)
	}
	ln, err := net.Listen("tcp", cfg.SocksListen)
	if err != nil {
		return errors.New(cfg.safe(fmt.Sprintf("cannot bind socksListen %s: %v", cfg.SocksListen, err)))
	}
	defer ln.Close()
	policy, err := relay.ParsePolicy("auto")
	if err != nil {
		return errors.New(cfg.safe(fmt.Sprintf("cannot select relay policy: %v", err)))
	}
	rc := relay.Config{
		PSK:       crypto.DerivePSK(cfg.Password),
		MaxWire:   1452,
		Policy:    policy,
		Calibrate: true,
		FEC: relay.FECConfig{
			Enabled:        cfg.FEC,
			MaxGen:         16,
			ResidualTarget: 0.001,
			HARQ:           true,
		},
		Obfs:       cfg.Obfs,
		ObfsPrefix: "none",
		Transport:  "udp",
		Reorder:    true,
		Paths:      cfg.Paths,
		PortHop:    time.Duration(cfg.PortHopSeconds) * time.Second,
		PortRange:  cfg.PortRange,
		BlockIPv6:  true,
		Inner:      []netip.Prefix{netip.PrefixFrom(cfg.tunIP, 32)},
		Logger:     log.New(os.Stderr, "tsubasa: ", log.LstdFlags),
	}
	if cfg.PortHopSeconds > 0 {
		rc.Hop = -1 // PortHop owns session rotation.
	}
	rc.Calib.DiscoverMTU = true
	if err := rc.Validate(); err != nil {
		return errors.New(cfg.safe(fmt.Sprintf("relay configuration rejected: %v", err)))
	}
	p := newPacketIO(cfg.tunIP)
	go p.logDrops(ctx)
	client := relay.NewPacketClient(p, servers, rc, 15*time.Second)
	s := newServer(ctx, client, p, ln, cfg.safe)
	started := make(chan error, 1)
	startDone := make(chan struct{})
	go func() {
		defer close(startDone)
		started <- client.Start(ctx)
	}()
	defer func() {
		cancel()
		_ = ln.Close() // 可能已由取消回调关闭。
		_ = p.Close()
		s.shutdown()
		stopped := make(chan struct{})
		go func() {
			<-startDone // Start 完成 worker 登记之后才可 Wait。
			client.Wait()
			close(stopped)
		}()
		select {
		case <-stopped:
		case <-time.After(2 * time.Second):
			log.Print("relay shutdown grace period expired")
		}
	}()

	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return nil
	case <-timer.C:
		if ctx.Err() != nil {
			return nil
		}
		return errors.New("handshake timeout")
	case err := <-started:
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			return errors.New(cfg.safe(fmt.Sprintf("relay handshake failed: %v", err)))
		}
	}
	if !client.StreamsAvailable() {
		log.Print("server streams disabled: TCP CONNECT unavailable; UDP still available")
	}
	stop := context.AfterFunc(ctx, func() { _ = ln.Close() })
	defer stop()
	if ctx.Err() == nil {
		if _, err := fmt.Fprintln(os.Stdout, "TSUBASA_READY", ln.Addr().String()); err != nil {
			log.Print("cannot notify parent")
			return nil
		}
		s.serve(ln)
	}
	return nil
}
