//go:build linux

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"os/signal"
	"slices"
	"syscall"
	"time"
)

func loadConfig(path string) (config, error) {
	var cfg config
	raw, err := os.ReadFile(path)
	if err != nil {
		return cfg, err
	}
	if json.Unmarshal(raw, &cfg) != nil || !safeString(cfg.Token) || !safeString(cfg.ID) {
		return cfg, errors.New("неверный файл конфигурации агента")
	}
	cfg.Panel, err = panelURL(cfg.Panel)
	return cfg, err
}

func serve(path string) error {
	if os.Geteuid() == 0 {
		return errors.New("для запуска используйте systemctl start zefir-agent, а не root")
	}
	c, err := loadConfig(path)
	if err != nil {
		return err
	}
	guard, err := lock(stateDir)
	if err != nil {
		return err
	}
	defer guard.Close()
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer cancel()
	api := newEndpoint(c.Panel, c.Token)
	var r Report
	var current Directive
	current.Interval = c.Interval
	prev := snapshot()
	nextReport := time.Now().Add(time.Second)
	next := nextReport
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(time.Until(next)):
		}
		started := time.Now()
		var d Directive
		if !started.Before(nextReport) || r.ID == "" {
			r, err = collect(ctx, c, current, api.link, &prev)
			if err == nil {
				err = api.post(ctx, ReportPath, r, &d)
			}
			nextReport = started.Add(interval(d.Interval))
		} else {
			err = api.post(ctx, PollPath, PollRequest{ID: c.ID, BootID: r.BootID}, &d)
		}
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			log.Println(err)
			next = time.Now().Add(min(10*time.Second, interval(current.Interval)))
			nextReport = next
			continue
		}
		// If watches are new (including just after a reboot), send a new
		// sample promptly rather than waiting one whole collection interval.
		if !slices.Equal(d.Units, current.Units) || !slices.Equal(d.Containers, current.Containers) || d.Interval != current.Interval {
			nextReport = started
		}
		current = d
		if err := api.runJob(ctx, stateDir+"/last-reboot.json", r, d.Reboot, requestReboot); err != nil {
			log.Println("Перезагрузка:", err)
		}
		next = nextReport
		if next.After(started.Add(10 * time.Second)) {
			next = started.Add(10 * time.Second)
		}
		if next.Before(time.Now()) {
			next = time.Now().Add(time.Second)
		}
	}
}
