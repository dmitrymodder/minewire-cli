package main

import (
	"fmt"
	"log"
	"net"
	"net/http"
	"os"

	"gopkg.in/yaml.v3"
)

const ClientVersion = "3.3.0"

// Tunnel behavior mode - must match the server's server.yaml `mode` setting
// for the traffic profile to make sense; the client and server throttle
// independently, they don't negotiate it.
const (
	ModeFast      = "fast"
	ModeRealistic = "realistic"
)

// Config structure
type Config struct {
	LocalPort     string `yaml:"local_port"`
	ServerAddress string `yaml:"server_address"`
	Password      string `yaml:"password"`
	ProxyType     string `yaml:"proxy_type"` // "socks5" or "http"

	// Tunnel behavior mode: "fast" (default, unrestricted) or "realistic"
	// (throttled upload to match the server's throttled download).
	Mode string `yaml:"mode"`
	// Sustained upload cap in realistic mode, KB/s (kilobytes, not kilobits).
	RealisticBandwidthKB int `yaml:"realistic_bandwidth_kb"`
	// Burst allowance in realistic mode, KB.
	RealisticBurstKB int `yaml:"realistic_burst_kb"`
}

var cfg Config

func main() {
	// Handle version flags, same convention as the server binary
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "-v", "--version", "--about":
			fmt.Printf("Minewire CLI Client v%s\n", ClientVersion)
			return
		}
	}

	// 1. Load Config
	f, err := os.Open("client.yaml")
	if err != nil {
		log.Fatal("❌ Could not open client.yaml: ", err)
	}
	decoder := yaml.NewDecoder(f)
	if err := decoder.Decode(&cfg); err != nil {
		log.Fatal("❌ Invalid client.yaml: ", err)
	}
	f.Close()

	applyDefaults()

	fmt.Printf("⛏️  Minewire CLI Client v%s\n", ClientVersion)
	fmt.Printf("🎯 Mode: %s | %s | Local: %s -> Remote: %s\n", cfg.ProxyType, cfg.Mode, cfg.LocalPort, cfg.ServerAddress)
	if cfg.Mode == ModeRealistic {
		fmt.Printf("🐢 Realistic throttling: ~%d KB/s (burst %d KB)\n", cfg.RealisticBandwidthKB, cfg.RealisticBurstKB)
	}

	// 2. Start Background Tunnel Manager (in tunnel.go)
	go maintainSession()

	// 3. Start Local Listener
	if cfg.ProxyType == "http" {
		startHTTPProxy()
	} else {
		startSOCKSProxy()
	}
}

func applyDefaults() {
	switch cfg.Mode {
	case ModeFast, ModeRealistic:
		// valid, keep as-is
	case "":
		cfg.Mode = ModeFast
	default:
		log.Printf("⚠️  Unknown mode %q in client.yaml, falling back to %q", cfg.Mode, ModeFast)
		cfg.Mode = ModeFast
	}
	if cfg.RealisticBandwidthKB <= 0 {
		cfg.RealisticBandwidthKB = 40
	}
	if cfg.RealisticBurstKB <= 0 {
		cfg.RealisticBurstKB = 512
	}
}

func startSOCKSProxy() {
	l, err := net.Listen("tcp", cfg.LocalPort)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("🔒 Listening for SOCKS5...")
	for {
		c, err := l.Accept()
		if err == nil {
			go handleSocks(c) // in proxy.go
		}
	}
}

func startHTTPProxy() {
	server := &http.Server{
		Addr:    cfg.LocalPort,
		Handler: http.HandlerFunc(handleHTTP), // in proxy.go
	}
	fmt.Println("🌐 Listening for HTTP CONNECT...")
	log.Fatal(server.ListenAndServe())
}
