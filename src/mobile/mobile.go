// Package mobile is a gomobile bind target. It exposes a flat, primitive-typed
// facade over core.Engine because gomobile bind only supports a restricted
// subset of Go (basic types, single-method callback interfaces, no
// variadics, no generics) - it can't bind core.Engine directly in an
// idiomatic way for Kotlin/Java consumers.
//
// Build with:
//
//	gomobile bind -o libminewire.aar -target=android ./src/mobile
package mobile

import (
	"github.com/dmitrymodder/minewire-cli/src/core"
)

// LogCallback lets the Android host receive log lines from the engine.
// Implement this in Kotlin/Java and pass it to SetLogCallback.
type LogCallback interface {
	OnLog(level string, message string)
}

// Client is the Android-facing entry point. Create one with NewClient, then
// Start/Stop it as needed. Not safe for concurrent use from multiple
// goroutines/threads without external synchronization, same as any other
// gomobile-bound object.
type Client struct {
	engine *core.Engine
	logger *core.Logger
}

// NewClient builds a Client. logLevel is one of "error", "warn", "info",
// "debug"; invalid values fall back to "info".
func NewClient(logLevel string) *Client {
	level, err := core.ParseLevel(logLevel)
	if err != nil {
		level = core.LevelInfo
	}
	return &Client{logger: core.NewLogger(level)}
}

// SetLogCallback registers a callback to receive log lines on the Android
// side. Pass nil to stop receiving logs.
func (c *Client) SetLogCallback(cb LogCallback) {
	if cb == nil {
		c.logger.SetSink(nil)
		return
	}
	c.logger.SetSink(func(level core.Level, msg string) {
		cb.OnLog(level.String(), msg)
	})
}

// Start configures and starts the tunnel + local proxy. Mirrors the fields
// of client.yaml. mode is "fast" or "realistic"; bandwidth/burst are only
// used in "realistic" mode (KB/s and KB respectively).
func (c *Client) Start(localPort, serverAddress, password, proxyType, mode string, realisticBandwidthKB, realisticBurstKB int) error {
	cfg := core.Config{
		LocalPort:            localPort,
		ServerAddress:        serverAddress,
		Password:             password,
		ProxyType:            proxyType,
		Mode:                 mode,
		RealisticBandwidthKB: realisticBandwidthKB,
		RealisticBurstKB:     realisticBurstKB,
	}
	cfg.ApplyDefaults(c.logger)

	if c.engine != nil {
		c.engine.Stop()
	}
	c.engine = core.NewEngine(cfg, c.logger)
	return c.engine.Start()
}

// Stop gracefully tears down the tunnel and local proxy. Safe to call even
// if Start was never called or already stopped.
func (c *Client) Stop() {
	if c.engine != nil {
		c.engine.Stop()
	}
}

// IsConnected reports whether the tunnel session is currently up.
func (c *Client) IsConnected() bool {
	if c.engine == nil {
		return false
	}
	return c.engine.Status().Connected
}

// LastError returns the last connection error, or "" if none.
func (c *Client) LastError() string {
	if c.engine == nil {
		return ""
	}
	return c.engine.Status().LastError
}

// Version returns the core library version.
func Version() string {
	return core.Version
}
