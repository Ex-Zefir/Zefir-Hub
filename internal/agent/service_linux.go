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

func serve(path string) error {
	if os.Geteuid() == 0 {
		return errors.New("для запуска используйте systemctl start zefir-agent, а не root")
	}
	c, err := loadConfig(path)
	if err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer cancel()
	if expected := os.Getenv("ZEFIR_WORKER_VERSION"); expected != "" {
		if Version != expected || PublicKey != os.Getenv("ZEFIR_WORKER_KEY") {
			return errors.New("несовместимая сборка агента")
		}
		syscall.CloseOnExec(3)
		syscall.CloseOnExec(4)
		events := os.NewFile(3, "supervisor")
		defer events.Close()
		return work(ctx, c, json.NewEncoder(events))
	}
	guard, err := lock(stateDir)
	if err != nil {
		return err
	}
	defer guard.Close()
	if len(updateKey()) == 0 || !validVersion(Version) {
		return work(ctx, c, nil)
	}
	return supervise(ctx, c, path)
}

func work(ctx context.Context, c config, events *json.Encoder) error {
	var err error
	ready := false
	api := newEndpoint(c.Panel, c.Token)
	var r Report
	var resultID string
	var resultOK bool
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
			r.CanUpdate = events != nil
			r.ControlID, r.ControlOK = resultID, resultOK
			info, statErr := os.Stat(controlSocket)
			r.Control = statErr == nil && info.Mode()&os.ModeSocket != 0
			if events != nil && !ready {
				r.UpdateID = os.Getenv("ZEFIR_UPDATE_ID")
				r.UpdateError = os.Getenv("ZEFIR_UPDATE_ERROR")
			}
			if err == nil {
				err = api.post(ctx, ReportPath, r, &d)
			}
			if err == nil && events != nil && !ready {
				if err = events.Encode(workerEvent{Ready: true}); err != nil {
					return err
				}
				ready = true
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
		if d.Control != nil && d.Reboot == nil && d.Update == nil && d.Control.ID != resultID {
			resultID = d.Control.ID
			resultOK = requestControl(ctx, d.Control)
			nextReport = started
		}
		if err := api.runJob(ctx, stateDir+"/last-reboot.json", r, d.Reboot, requestReboot); err != nil {
			log.Println("Перезагрузка:", err)
		}
		if events != nil && ready && d.Reboot == nil && d.Update != nil && validUpdateID.MatchString(d.Update.ID) {
			if err = events.Encode(workerEvent{Update: d.Update}); err != nil {
				return err
			}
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
