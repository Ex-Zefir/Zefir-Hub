package hub

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	bolt "go.etcd.io/bbolt"
)

// StageLocal runs as the service account, never as the installer. Only the
// checked release executable itself is staged. Supervise owns activation.
func StageLocal(c Config, args []string) error {
	if os.Geteuid() == 0 || !filepath.IsAbs(c.Data) || len(args) != 2 || !tagOK.MatchString(args[1]) {
		return errors.New("запускайте локальное обновление от пользователя службы через установщик")
	}
	return localSelection(c, args[0], args[1])
}

func localSelection(c Config, action, current string) error {
	x, err := c.tracker()
	if err != nil {
		return err
	}
	if !tagOK.MatchString(current) {
		return bad
	}
	if action == "status" {
		if x.Current != current || x.Pending != "" {
			return errors.New("панель ещё не подтвердила запуск версии")
		}
		return nil
	}
	if !newer(c.Version, current) {
		return errors.New("требуется более новая версия панели")
	}
	st, err := os.Lstat(c.file(current))
	if err != nil || !st.Mode().IsRegular() || st.Size() == 0 {
		return errors.New("нет файла предыдущей версии панели")
	}
	switch action {
	case "prepare":
		if x.Current != current || x.Pending != "" {
			return errors.New("выбранная версия изменилась или уже ожидает запуска")
		}
		bin, err := os.Executable()
		if err != nil {
			return err
		}
		image, err := os.ReadFile(bin)
		if err != nil {
			return err
		}
		if err = localBackup(c.Data, current); err != nil {
			return err
		}
		if existing, readErr := os.ReadFile(c.file(c.Version)); readErr == nil {
			if !bytes.Equal(existing, image) {
				return errors.New("в архиве уже есть другая сборка с этой версией")
			}
		} else if !os.IsNotExist(readErr) {
			return readErr
		}
		if err = atomicFile(c.file(c.Version), image, 0700); err != nil {
			return err
		}
		x.Pending = c.Version
	case "restore":
		// Only undo this exact transition. Never restore the database
		// automatically, since it may already contain new measurements.
		switch {
		case x.Current == current && x.Pending == "":
			return nil
		case x.Current == current && x.Pending == c.Version:
			x.Pending = ""
		case x.Current == c.Version && x.Pending == "" && len(x.Previous) > 0 && x.Previous[0] == current:
			x.Current = current
			x.Previous = x.Previous[1:]
		default:
			return errors.New("нельзя отменить чужую операцию с версиями")
		}
		x.Status = "Отменено локальное обновление на " + c.Version
	default:
		return bad
	}
	return c.saveTrack(x)
}

func localBackup(dir, version string) error {
	path := filepath.Join(dir, "hub.db")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return errors.New("не найдена действующая база панели")
	}
	db, err := bolt.Open(path, 0600, &bolt.Options{ReadOnly: true, Timeout: 2 * time.Second})
	if err != nil {
		return err
	}
	defer db.Close()
	return db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte("state"))
		var data database
		if b == nil {
			return errors.New("не найдены данные панели")
		}
		// A fresh installation can be stopped before its first scheduled save.
		if raw := b.Get([]byte("data")); raw != nil && (json.Unmarshal(raw, &data) != nil || data.Schema != 1) {
			return errors.New("несовместимая версия базы панели")
		}
		if data.Batch != nil && !data.Batch.Done {
			return errors.New("дождитесь завершения групповой операции")
		}
		for _, m := range data.Machines {
			if m == nil || busyAgent(m) || m.Job != nil {
				return errors.New("дождитесь завершения операций с VPS")
			}
		}
		// A unique backup never truncates an earlier rollback snapshot.
		f, err := os.CreateTemp(dir, "before-"+version+"-*.db")
		if err != nil {
			return err
		}
		_, err = tx.WriteTo(f)
		if err == nil {
			err = f.Sync()
		}
		closeErr := f.Close()
		if err != nil || closeErr != nil {
			os.Remove(f.Name())
			return errors.New("не удалось сохранить резервную копию базы")
		}
		fmt.Println("Резервная копия базы", f.Name())
		return nil
	})
}
