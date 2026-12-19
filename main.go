package main

import (
	"context"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"log"
	"maps"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"slices"
	"strings"
	"syscall"
	"time"

	menshen "github.com/jiacai2050/menshen/internal"
	"github.com/jiacai2050/menshen/internal/agy"
	"github.com/jiacai2050/menshen/internal/copilot"
)

//go:embed docs/configs/example.toml
var defaultConfig []byte

var (
	Version = "dev"
)

func main() {
	cli, err := menshen.ParseCLI(os.Args, os.Stdout)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		log.Fatal(err)
	}

	if cli.Version {
		fmt.Printf("menshen %s\n", Version)
		if info, ok := debug.ReadBuildInfo(); ok {
			for _, setting := range info.Settings {
				switch setting.Key {
				case "vcs.revision":
					fmt.Printf("Revision: %s\n", setting.Value)
				case "vcs.time":
					fmt.Printf("Build Time: %s\n", setting.Value)
				}
			}
		}
		return
	}

	if cli.GenConfig {
		os.Stdout.Write(defaultConfig)
		return
	}

	if cli.AgyHook {
		runHook("agy-hook", cli.ConfigPath, agy.RunAgyHook)
		return
	}

	if cli.CopilotHook {
		runHook("copilot-hook", cli.ConfigPath, copilot.RunCopilotHook)
		return
	}

	if err := run(cli.ConfigPath); err != nil {
		log.Fatal(err)
	}
}

// runHook runs a local agent capture hook client. Fail-open: errors go to
// stderr and it still prints {} so the agent is never blocked.
func runHook(name, configPath string, fn func(endpoint, token string)) {
	cfg, err := menshen.LoadConfig(configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: load config: %v\n", name, err)
		fmt.Fprintln(os.Stdout, "{}")
		return
	}
	host, port, err := net.SplitHostPort(cfg.Listen)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: parse listen %q: %v\n", name, cfg.Listen, err)
		fmt.Fprintln(os.Stdout, "{}")
		return
	}
	switch host {
	case "", "0.0.0.0":
		host = "127.0.0.1"
	case "::":
		host = "::1"
	}
	fn("http://"+net.JoinHostPort(host, port), cfg.Auth.Token)
}

func run(configPath string) error {
	cfg, err := menshen.LoadConfig(configPath)
	if err != nil {
		return err
	}

	storage, err := menshen.OpenStorage(cfg.Storage)
	if err != nil {
		return err
	}
	defer func() {
		log.Printf("Storage: closing workers and queue...")
		if err := storage.Close(); err != nil {
			log.Printf("Storage: close failed, err: %v", err)
		} else {
			log.Println("Storage closed successfully")
		}
	}()

	handler, err := menshen.NewGateway(cfg, storage)
	if err != nil {
		return err
	}
	handler.SetVersion(Version)

	log.Printf("menshen %s started (API: %s, Dashboard: %s)", Version, cfg.Listen, cfg.DashboardListen)
	for _, provider := range sortedProviders(cfg.Providers) {
		log.Printf("  provider[%s]: %s (capabilities=%v)", provider.Name, provider.BaseURL, provider.Capabilities)
	}
	for _, pattern := range slices.Sorted(maps.Keys(cfg.ModelRoutes)) {
		log.Printf("  route[%s]: %s", pattern, formatModelTargets(cfg.ModelRoutes[pattern]))
	}

	apiServer := &http.Server{
		Addr:    cfg.Listen,
		Handler: http.HandlerFunc(handler.ServeAPIHTTP),
	}
	webServer := &http.Server{
		Addr:    cfg.DashboardListen,
		Handler: http.HandlerFunc(handler.ServeWebHTTP),
	}

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM, syscall.SIGQUIT)

	listenErr := make(chan error, 2)
	go func() {
		listenErr <- fmt.Errorf("api server: %w", apiServer.ListenAndServe())
	}()
	go func() {
		listenErr <- fmt.Errorf("web server: %w", webServer.ListenAndServe())
	}()

	select {
	case <-sig:
		log.Println("Shutting down...")
	case err := <-listenErr:
		if !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("server listen: %w", err)
		}
		return nil
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := apiServer.Shutdown(shutdownCtx); err != nil {
		return err
	}
	return webServer.Shutdown(shutdownCtx)
}

// sortedProviders returns providers ordered by name so startup logs are stable.
func sortedProviders(providers map[string]menshen.ProviderConfig) []menshen.ProviderConfig {
	sorted := make([]menshen.ProviderConfig, 0, len(providers))
	for _, provider := range providers {
		sorted = append(sorted, provider)
	}
	slices.SortFunc(sorted, func(a, b menshen.ProviderConfig) int {
		return strings.Compare(a.Name, b.Name)
	})
	return sorted
}

func formatModelTargets(targets []menshen.ModelTarget) string {
	parts := make([]string, 0, len(targets))
	for _, t := range targets {
		desc := t.Provider
		if t.Model != "" {
			desc += "->" + t.Model
		}
		desc += fmt.Sprintf("(weight=%d)", t.EffectiveWeight())
		parts = append(parts, desc)
	}
	return strings.Join(parts, ", ")
}
