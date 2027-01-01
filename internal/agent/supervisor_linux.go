//go:build linux

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"os/exec"
	"syscall"
	"time"
)

type workerEvent struct {
	Ready  bool
	Update *Update
}

var errWorkerStopped = errors.New("рабочий процесс агента завершился")

func verifiedWorker(dir string, u *Update) (*os.File, error) {
	if !newer(u.Version, Version) {
		return nil, errors.New(updateRejected)
	}
	f, err := os.OpenFile(workerPath(dir, u), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, errors.New(updateStorage)
	}
	st, err := f.Stat()
	if err == nil && st.Mode().IsRegular() && st.Size() <= maxUpdateSize && st.Mode().Perm() == 0500 {
		data, readErr := io.ReadAll(io.LimitReader(f, maxUpdateSize+1))
		if readErr == nil && verifyUpdate(*u, data) {
			return f, nil
		}
	}
	f.Close()
	return nil, errors.New(updateSignature)
}

func supervise(ctx context.Context, c config, path string) error {
	state, err := loadUpdates(stateDir)
	if err != nil {
		// Still report metrics if local state cannot be trusted.
		log.Println(updateStorage)
		return work(ctx, c, nil)
	}
	api := newEndpoint(c.Panel, c.Token)
	defer api.client.CloseIdleConnections()
	for ctx.Err() == nil {
		err = runWorker(ctx, api, path, state)
		if ctx.Err() != nil {
			return nil
		}
		if err == nil {
			continue
		}
		// During systemctl stop the worker may receive SIGTERM first.
		// A confirmed worker exiting is never a reason to remove its image.
		if state.Pending == nil && (state.Current == nil || errors.Is(err, errWorkerStopped)) {
			return err
		}
		// Never elevate a failing candidate. If the confirmed image itself
		// was corrupted, fall back to the installed executable.
		if state.Pending == nil {
			state.Pending, state.Current = state.Current, nil
		}
		log.Println(updateStartup)
		if err = state.fail(stateDir, updateStartup); err != nil {
			return errors.New(updateStorage)
		}
	}
	return nil
}

// Child and supervisor run under the same unprivileged systemd account.
// The pipe transfers directives and first-report acknowledgments, never
// credentials. The worker reads its own root-controlled configuration.
func runWorker(ctx context.Context, api *endpoint, path string, s *updateState) error {
	reader, writer, err := os.Pipe()
	if err != nil {
		return err
	}
	defer reader.Close()
	defer writer.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	image := s.Current
	id, reason := s.FailureID, s.Failure
	trial := s.Pending != nil
	if trial {
		image = s.Pending
		id, reason = image.ID, ""
	}
	v := Version
	cmd := exec.Command("/proc/self/exe", "--config", path)
	cmd.ExtraFiles = []*os.File{writer}
	if image != nil {
		f, err := verifiedWorker(stateDir, image)
		if err != nil {
			return err
		}
		defer f.Close()
		if trial && image.Expires <= time.Now().Unix() {
			return errors.New(updateRejected)
		}
		// Execute the same open inode that passed verification, even if
		// the directory entry is subsequently replaced.
		cmd.Path = "/proc/self/fd/4"
		cmd.ExtraFiles = append(cmd.ExtraFiles, f)
		v = image.Version
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	cmd.Stderr = os.Stderr
	cmd.Env = append(os.Environ(), "ZEFIR_WORKER_VERSION="+v, "ZEFIR_WORKER_KEY="+PublicKey,
		"ZEFIR_UPDATE_ID="+id, "ZEFIR_UPDATE_ERROR="+reason)
	if err = cmd.Start(); err != nil {
		return errors.New(updateStartup)
	}
	writer.Close()
	ended := make(chan struct{})
	go func() { _ = cmd.Wait(); close(ended) }()
	defer func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-ended:
		case <-time.After(3 * time.Second):
			_ = cmd.Process.Kill()
			<-ended
		}
	}()
	events := make(chan workerEvent)
	go func() {
		defer close(events)
		dec := json.NewDecoder(reader)
		for {
			var ev workerEvent
			if dec.Decode(&ev) != nil {
				return
			}
			select {
			case events <- ev:
			case <-ctx.Done():
				return
			}
		}
	}()
	var deadline <-chan time.Time
	if trial {
		deadline = time.After(min(35*time.Second, time.Until(time.Unix(image.Expires, 0))))
	}
	ready := false
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ended:
			return errWorkerStopped
		case <-deadline:
			return errors.New(updateStartup)
		case ev, ok := <-events:
			if !ok {
				return errWorkerStopped
			}
			if ev.Ready && !ready {
				if err = s.confirm(stateDir); err != nil {
					return errors.New(updateStorage)
				}
				ready = true
				deadline = nil
			}
			if !ready || ev.Update == nil {
				continue
			}
			start, err := s.begin(stateDir, ev.Update)
			if err != nil {
				return errors.New(updateStorage)
			}
			if !start {
				continue
			}
			// The confirmed worker keeps reporting during download.
			raw, failure := api.download(ctx, *ev.Update, v)
			if failure == "" && atomicWrite(workerPath(stateDir, ev.Update), raw, 0500, -1) != nil {
				failure = updateStorage
			}
			if failure != "" {
				log.Println(failure)
				return s.fail(stateDir, failure)
			}
			return nil
		}
	}
}
