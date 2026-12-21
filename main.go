// cloudfactsbot keeps infrastructure outputs in ConfigHub as fact units that
// other units link to. See SPEC.md.
package main

import (
	"context"
	"flag"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"
)

const version = "0.1.0-dev"

func main() {
	once := flag.Bool("once", false, "run one reconcile cycle and exit")
	flag.Parse()

	e, err := loadEnv()
	if err != nil {
		log.Fatalf("[FATAL] %v", err)
	}
	cfg, err := loadBotConfig(e.ConfigFile)
	if err != nil {
		log.Fatalf("[FATAL] %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	hub, err := newHubClient(e)
	if err != nil {
		log.Fatalf("[FATAL] %v", err)
	}
	if err := hub.verify(ctx); err != nil {
		log.Fatalf("[FATAL] %v", err)
	}

	r := &reconciler{hub: hub, sources: cfg.Sources, obs: map[string]observer{}}
	for i := range cfg.Sources {
		s := &cfg.Sources[i]
		src, err := newSSMSource(ctx, s.SSM)
		if err != nil {
			log.Fatalf("[FATAL] %s: %v", s.ID, err)
		}
		r.obs[s.ID] = src
	}

	r.cycle(ctx)
	if *once {
		return
	}
	t := time.NewTicker(cfg.Defaults.PollInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			r.cycle(ctx)
		}
	}
}
