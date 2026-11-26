// Command esadmin is a small web UI for administering and troubleshooting
// Elasticsearch clusters, with a top-like tasks view and Prometheus metrics.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"esadmin/internal/config"
	"esadmin/internal/es"
	"esadmin/internal/metrics"
	"esadmin/internal/server"
	"esadmin/web"
)

const usage = `esadmin: a web UI for troubleshooting Elasticsearch clusters

Usage:
  esadmin run -c /path/to/config.yml [-listen :8080] [-debug]
  esadmin version
  esadmin help

Run "esadmin run -h" to see every flag of the run command.
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	switch os.Args[1] {
	case "run":
		os.Exit(run(os.Args[2:]))
	case "version", "-version", "--version", "-v":
		fmt.Println(buildInfo())
	case "help", "-h", "-help", "--help":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", os.Args[1], usage)
		os.Exit(2)
	}
}

// run starts the web server. It returns the process exit code.
func run(args []string) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	// Go's flag package accepts both one and two dashes, so -c, --c,
	// -config and --config all work.
	cfgPath := fs.String("c", "config.yaml", "path to the YAML config (same as -config)")
	fs.StringVar(cfgPath, "config", "config.yaml", "path to the YAML config (same as -c)")
	listen := fs.String("listen", "", "override the listen address from the config")
	debug := fs.Bool("debug", false, "verbose logging")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "unexpected argument %q\n", fs.Arg(0))
		return 2
	}

	lvl := slog.LevelInfo
	if *debug {
		lvl = slog.LevelDebug
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: lvl})))

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		slog.Error("load config", "err", err)
		return 1
	}
	if *listen != "" {
		cfg.Listen = *listen
	}

	clients := map[string]*es.Client{}
	var list []*es.Client
	for i := range cfg.Clusters {
		c, err := es.New(&cfg.Clusters[i], metrics.Observe)
		if err != nil {
			slog.Error("cluster", "err", err)
			return 1
		}
		clients[c.Name()] = c
		list = append(list, c)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var poller *metrics.Poller
	if cfg.Metrics.IsEnabled() {
		poller = metrics.NewPoller(list, cfg.Metrics)
		go poller.Run(ctx)
	}

	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           server.New(cfg, clients, poller, web.Static()).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	// Bind before logging so a busy port fails loudly instead of after a
	// misleading "listening" line (another app may already answer on it).
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		slog.Error("cannot listen; is another program using this port? change `listen` in the config", "addr", cfg.Listen, "err", err)
		return 1
	}
	slog.Info("esadmin listening", "addr", ln.Addr().String(), "clusters", len(list), "version", Version, "commit", buildInfo().Commit)
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		slog.Error("server", "err", err)
		return 1
	}
	return 0
}
