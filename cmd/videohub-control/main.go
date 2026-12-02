// Command videohub-control monitors and controls Blackmagic Videohub routing
// from Home Assistant via MQTT discovery, using the Videohub Ethernet
// Protocol.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/endreszabo/ha-videohub-control/internal/config"
	"github.com/endreszabo/ha-videohub-control/internal/control"
	"github.com/endreszabo/ha-videohub-control/internal/health"
	"github.com/endreszabo/ha-videohub-control/internal/logging"
	"github.com/endreszabo/ha-videohub-control/internal/metrics"
	"github.com/endreszabo/ha-videohub-control/internal/mqtt"
	"github.com/endreszabo/ha-videohub-control/internal/store"
	"github.com/endreszabo/ha-videohub-control/internal/videohub"
)

var version = "dev"

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "healthcheck":
			os.Exit(healthcheck(os.Args[2:]))
		case "probe":
			os.Exit(probe(os.Args[2:]))
		}
	}
	os.Exit(run(os.Args[1:]))
}

func configFlag(fs *flag.FlagSet) *string {
	return fs.String("config", os.Getenv("VHC_CONFIG_FILE"), "path to the YAML configuration file (env VHC_CONFIG_FILE); optional when configured via VHC_* variables")
}

func run(args []string) int {
	fs := flag.NewFlagSet("videohub-control", flag.ExitOnError)
	configPath := configFlag(fs)
	checkOnly := fs.Bool("check-config", false, "validate the configuration, print it with secrets masked and exit")
	showVersion := fs.Bool("version", false, "print the version and exit")
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "Usage: %s [flags]\n       %[1]s probe [-config file] [-hub name]\n       %[1]s healthcheck [-url URL]\n\nFlags:\n", fs.Name())
		fs.PrintDefaults()
	}
	_ = fs.Parse(args)
	if *showVersion {
		fmt.Println(version)
		return 0
	}
	cfg, err := config.Load(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "configuration error:\n%v\n", err)
		return 2
	}
	if *checkOnly {
		fmt.Print(cfg.Redacted())
		fmt.Print(routingSummary(cfg))
		return 0
	}
	logger, err := logging.New(os.Stderr, cfg.Log.Format, cfg.Log.Level)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	slog.SetDefault(logger)
	log := logging.Component(logger, "core")
	log.Info("starting", "version", version, "videohubs", len(cfg.Videohubs))
	log.Debug("effective configuration", "config", cfg.Redacted())

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := serve(ctx, cfg, logger); err != nil {
		log.Error("fatal error", "error", err)
		return 1
	}
	log.Info("stopped")
	return 0
}

// routingSummary lists, per output, the resolved inputs Home Assistant may
// route to it (1-based).
func routingSummary(cfg *config.Config) string {
	var sb strings.Builder
	sb.WriteString("# resolved routing permissions\n")
	for _, h := range cfg.Videohubs {
		for _, o := range h.Outputs {
			var allowed string
			switch {
			case o.Hidden:
				allowed = "hidden"
			case o.AllowAll:
				allowed = "all inputs"
			case len(o.Allowed) == 0:
				allowed = "read-only"
			default:
				nums := make([]string, len(o.Allowed))
				for i, n := range o.Allowed {
					nums[i] = strconv.Itoa(n)
				}
				allowed = "inputs " + strings.Join(nums, ", ")
			}
			fmt.Fprintf(&sb, "# %s output %d: %s\n", h.Name, o.Output, allowed)
		}
	}
	return sb.String()
}

func sessionOptions(h config.Hub) videohub.Options {
	return videohub.Options{
		Host:         h.Host,
		Port:         h.Port,
		Timeout:      h.Timeout,
		PingInterval: h.PingInterval,
		MaxBackoff:   h.MaxReconnectInterval,
	}
}

func serve(ctx context.Context, cfg *config.Config, logger *slog.Logger) error {
	st := store.New(cfg.Videohubs, logging.Component(logger, "store"))

	sessions := map[string]*videohub.Session{}
	targets := map[string]control.Target{}
	for _, h := range cfg.Videohubs {
		for _, o := range h.Outputs {
			if o.Routable() {
				logging.Component(logger, "core").Info("output is routable from Home Assistant", "videohub", h.Name, "output", o.Output, "sources", strings.Join(o.Sources, ","))
			}
		}
		s := videohub.New(h.Name, sessionOptions(h), st, logging.Component(logger, "videohub"))
		sessions[h.Name] = s
		targets[h.Name] = s
	}
	ctl := control.New(st, targets, logging.Component(logger, "control"))

	pub, err := mqtt.New(cfg.MQTT, st, ctl, version, logging.Component(logger, "mqtt"))
	if err != nil {
		return err
	}
	st.OnOutput(pub.PublishOutput)
	st.OnHub(pub.PublishHub)

	var metricsHTTP http.Handler
	if cfg.Health.Metrics {
		met := metrics.New(version, st, pub.Connected)
		for _, s := range sessions {
			s.OnReport(met.ObserveSession)
		}
		ctl.OnResult(met.ObserveCommand)
		metricsHTTP = met.Handler()
	}

	healthSrv := health.New(cfg.Health.Listen, health.Checks{
		RequireMQTT: cfg.Health.RequireMQTT,
		MQTT:        pub.Connected,
		Metrics:     metricsHTTP,
		Ready: func() bool {
			return slices.ContainsFunc(st.Hubs(), func(h store.Hub) bool { return h.Connected })
		},
		Status: func() any {
			return struct {
				Version   string      `json:"version"`
				MQTT      bool        `json:"mqtt_connected"`
				Videohubs []store.Hub `json:"videohubs"`
				Time      time.Time   `json:"time"`
			}{Version: version, MQTT: pub.Connected(), Videohubs: st.Hubs(), Time: time.Now()}
		},
	}, logging.Component(logger, "health"))

	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error { return pub.Run(gctx) })
	g.Go(func() error { return healthSrv.Run(gctx) })
	for _, s := range sessions {
		g.Go(func() error { return s.Run(gctx) })
	}
	err = g.Wait()
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

// probe prints the raw prelude of each hub and the state parsed from it. It
// only reads: no command is sent.
func probe(args []string) int {
	fs := flag.NewFlagSet("probe", flag.ExitOnError)
	configPath := configFlag(fs)
	only := fs.String("hub", "", "probe only this videohub")
	_ = fs.Parse(args)
	cfg, err := config.Load(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "configuration error:\n%v\n", err)
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	rc := 0
	for _, h := range cfg.Videohubs {
		if *only != "" && h.Name != *only {
			continue
		}
		raw, vs, err := videohub.ReadPrelude(ctx, sessionOptions(h))
		fmt.Printf("### %s prelude (%s)\n%s", h.Name, sessionOptions(h).Host, raw)
		if err != nil {
			fmt.Printf("error: %v\n\n", err)
			rc = 1
			continue
		}
		// Feed the store exactly as the service would, to show what Home
		// Assistant gets.
		st := store.New([]config.Hub{h}, nil)
		st.Update(h.Name, vs)
		fmt.Printf("### %s parsed (as published)\n", h.Name)
		for _, o := range st.Hubs()[0].ExposedOutputs {
			b, _ := json.Marshal(struct {
				store.Output
				Options []string `json:"options,omitempty"`
			}{o, o.Options()})
			fmt.Println(string(b))
		}
		fmt.Println()
	}
	return rc
}

func healthcheck(args []string) int {
	fs := flag.NewFlagSet("healthcheck", flag.ExitOnError)
	url := fs.String("url", "", "health URL to probe (default: derived from health.listen)")
	path := fs.String("path", "/healthz", "path to probe when -url is not given")
	_ = fs.Parse(args)
	urls := []string{*url}
	if *url == "" {
		listen := config.Default().Health.Listen
		if cfg, err := config.Load(os.Getenv("VHC_CONFIG_FILE")); err == nil {
			listen = cfg.Health.Listen
		} else if l := os.Getenv("VHC_HEALTH_LISTEN"); l != "" {
			listen = l
		}
		var err error
		if urls, err = health.ProbeURLs(listen, *path); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := health.Probe(ctx, urls); err != nil {
		fmt.Fprintln(os.Stderr, "unhealthy:", err)
		return 1
	}
	return 0
}
