package main

import (
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/dmitrymodder/minewire-cli/src/core"
)

func main() {
	var (
		daemonMode = flag.Bool("daemon", false, "run as a background process controlled via JSON over stdin/stdout")
		configPath = flag.String("config", "client.yaml", "path to the YAML config file (ignored in -daemon mode, which is configured over stdin instead)")
		logLevel   = flag.String("log-level", "info", "log level: error, warn, info, debug")
		showVer    = flag.Bool("version", false, "print version and exit")
	)
	flag.BoolVar(showVer, "v", false, "print version and exit (shorthand)")
	flag.Parse()

	if *showVer {
		fmt.Printf("Minewire CLI Client v%s\n", core.Version)
		return
	}

	level, err := core.ParseLevel(*logLevel)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: %v, defaulting to info\n", err)
		level = core.LevelInfo
	}
	logger := core.NewLogger(level)

	if *daemonMode {
		runDaemon(logger)
		return
	}
	runCLI(logger, *configPath)
}

// runDaemon puts the process into background-service mode: it no longer
// reads client.yaml itself. Instead a UI spawns this binary with -daemon and
// drives it over stdin/stdout with newline-delimited JSON (see core.Daemon
// for the exact command/event protocol).
func runDaemon(logger *core.Logger) {
	logger.Infof("minewire-cli core v%s starting in daemon mode", core.Version)
	d := core.NewDaemon(logger, os.Stdout)
	if err := d.Run(os.Stdin); err != nil {
		logger.Errorf("daemon exited with error: %v", err)
		os.Exit(1)
	}
}

// runCLI is the classic behavior: load client.yaml, connect, run until
// killed. Ctrl+C / SIGTERM now trigger a graceful Stop() instead of the
// process just being torn down mid-tunnel.
func runCLI(logger *core.Logger, configPath string) {
	cfg, err := core.LoadConfigFile(configPath)
	if err != nil {
		logger.Errorf("could not open %s: %v", configPath, err)
		os.Exit(1)
	}

	engine := core.NewEngine(cfg, logger)
	if err := engine.Start(); err != nil {
		logger.Errorf("failed to start: %v", err)
		os.Exit(1)
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)

	done := make(chan struct{})
	go func() {
		engine.Wait()
		close(done)
	}()

	select {
	case <-sigCh:
		logger.Infof("received shutdown signal")
		engine.Stop()
		<-done
	case <-done:
	}
}
