//go:build linux

package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"
)

// The menu installs the verified executable and manages the transaction.
// Only generate the static units here. Do not enroll or edit credentials.
func restoreUnits() error {
	if os.Geteuid() != 0 {
		return errors.New("для восстановления службы нужны права root")
	}
	dir := filepath.Dir(configPath)
	for _, path := range []string{dir, configPath, filepath.Join(dir, ".menu-removed")} {
		info, err := os.Lstat(path)
		if err != nil || info.Sys().(*syscall.Stat_t).Uid != 0 || info.Mode().Perm()&0022 != 0 ||
			(path == dir && !info.IsDir()) || (path != dir && !info.Mode().IsRegular()) {
			return errors.New("небезопасный путь или отсутствует отметка удаления агента")
		}
	}
	c, err := loadConfig(configPath)
	if err != nil {
		return err
	}
	gid, err := serviceGroup()
	if err != nil {
		return err
	}
	for _, path := range []string{dir, configPath} {
		info, err := os.Lstat(path)
		if err != nil || int(info.Sys().(*syscall.Stat_t).Gid) != gid || info.Mode().Perm()&0007 != 0 {
			return errors.New("проверьте группу и права конфигурации агента")
		}
	}
	for name, content := range unitsForInstall(c.AllowReboot) {
		if err := atomicWrite(unitDir+name, []byte(content), 0644, 0); err != nil {
			return err
		}
	}
	return nil
}

var errMenuState = errors.New("не удалось безопасно проверить состояние агента")

// The verified release runs these operations as the service user. No path
// outside the fixed state directory can be selected through the CLI.
func menuState(args []string) error {
	u, err := user.Lookup(account)
	uid := os.Geteuid()
	if err != nil || uid == 0 || u.Uid != strconv.Itoa(uid) {
		return errMenuState
	}
	info, err := os.Lstat(stateDir)
	if err != nil || !info.IsDir() || int(info.Sys().(*syscall.Stat_t).Uid) != uid {
		return errMenuState
	}
	v, err := changeMenuState(stateDir, args)
	if err != nil {
		return errMenuState
	}
	if v != "" {
		fmt.Println(v)
	}
	return nil
}

// loadUpdates would immediately roll back an interrupted update. For a
// menu operation, inspect only, and refuse to disturb any pending job.
func readMenuState(path string) (*updateState, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return &updateState{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 4<<20 {
		return nil, errMenuState
	}
	raw, err := io.ReadAll(io.LimitReader(f, (4<<20)+1))
	var s updateState
	if err != nil || len(raw) > 4<<20 || json.Unmarshal(raw, &s) != nil || s.Tried == nil {
		return nil, errMenuState
	}
	if s.Current != nil && (!validVersion(s.Current.Version) || !validUpdateID.MatchString(s.Current.ID)) {
		return nil, errMenuState
	}
	if s.Pending != nil && !validUpdateID.MatchString(s.Pending.ID) {
		return nil, errMenuState
	}
	return &s, nil
}

func changeMenuState(dir string, args []string) (string, error) {
	if len(args) < 2 || !validVersion(args[1]) {
		return "", errMenuState
	}
	action, base := args[0], args[1]
	path := filepath.Join(dir, "updates.json")
	// Removing a service can interrupt a panel update before the worker
	// confirms readiness. Recover exactly as the supervisor would at boot.
	if action == "recover" && len(args) == 2 {
		guard, err := lock(dir)
		if err != nil {
			return "", err
		}
		defer guard.Close()
		s, err := readMenuState(path)
		if err != nil || s.Pending == nil {
			return "", err
		}
		return "", s.fail(dir, updateStartup)
	}
	if action == "inspect" && len(args) == 2 {
		s, err := readMenuState(path)
		if err != nil || s.Pending != nil {
			return "", errMenuState
		}
		if s.Current != nil && newer(s.Current.Version, base) {
			base = s.Current.Version
		}
		return base, nil
	}
	if len(args) < 3 || !validUpdateID.MatchString(args[2]) {
		return "", errMenuState
	}
	backup := filepath.Join(dir, ".updates-"+args[2])
	if action == "finish" && len(args) == 3 {
		s, err := readMenuState(backup)
		if err != nil || s.Current == nil {
			return "", err
		}
		if err := os.Remove(backup); err != nil {
			return "", err
		}
		err = os.Remove(workerPath(dir, s.Current))
		if errors.Is(err, os.ErrNotExist) {
			err = nil
		}
		return "", err
	}
	guard, err := lock(dir)
	if err != nil {
		return "", err
	}
	defer guard.Close()
	if action == "restore" && len(args) == 3 {
		err := os.Rename(backup, path)
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		return "", guard.Sync()
	}
	if action != "prepare" || len(args) != 4 {
		return "", errMenuState
	}
	s, err := readMenuState(path)
	if err != nil || s.Pending != nil {
		return "", errMenuState
	}
	if s.Current != nil && newer(s.Current.Version, base) {
		base = s.Current.Version
	}
	if base != args[3] || !(Version == base || newer(Version, base)) {
		return "", errMenuState
	}
	if s.Current == nil {
		return "", nil
	}
	// Preserve the confirmed worker until systemd confirms that the new
	// base executable starts. Keep all previously consumed job IDs.
	if err = os.Link(path, backup); err != nil {
		return "", err
	}
	s.Current = nil
	return "", s.save(dir)
}
