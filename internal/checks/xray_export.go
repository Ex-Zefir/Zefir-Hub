package checks

import (
	"encoding/json"
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
)

const exportPath = "/etc/zefir-xray/3x-ui.json"

// Sync3XUI is invoked explicitly by an operator, never from a web request.
// Only selected proxy outbounds are copied, not inbounds or panel settings.
func Sync3XUI(tags []string) (int, error) {
	if runtime.GOOS != "linux" || os.Geteuid() != 0 {
		return 0, errors.New("для синхронизации нужен root на VPS панели")
	}
	group, err := user.LookupGroup("zefir-hub")
	if err != nil {
		return 0, err
	}
	gid, err := strconv.Atoi(group.Gid)
	if err != nil {
		return 0, err
	}
	s := XraySource{ID: "3x-ui", config: "/usr/local/x-ui/bin/config.json"}
	info, err := os.Lstat(s.config)
	if err != nil || !info.Mode().IsRegular() {
		return 0, errors.New("не найден обычный файл " + s.config)
	}
	data := []object{}
	s.readProfiles("", func(p profile) {
		o := p.raw
		if len(tags) == 0 || slices.Contains(tags, o["tag"].(string)) {
			data = append(data, o)
		}
	})
	if s.Tags == nil {
		return 0, errors.New("не удалось прочитать конфигурацию 3x-ui")
	}
	dir := filepath.Dir(exportPath)
	if err = os.Mkdir(dir, 0750); err != nil && !os.IsExist(err) {
		return 0, err
	}
	info, err = os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0022 != 0 {
		return 0, errors.New("проверьте права " + dir)
	}
	if err = os.Chown(dir, 0, gid); err != nil {
		return 0, err
	}
	if err = os.Chmod(dir, 0750); err != nil {
		return 0, err
	}
	f, err := os.CreateTemp(dir, ".sync-*")
	if err != nil {
		return 0, err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err = json.NewEncoder(f).Encode(object{"outbounds": data}); err != nil {
		return 0, err
	}
	if err = f.Chown(0, gid); err != nil {
		return 0, err
	}
	if err = f.Chmod(0640); err != nil {
		return 0, err
	}
	if err = f.Close(); err != nil {
		return 0, err
	}
	if err = os.Rename(f.Name(), exportPath); err != nil {
		return 0, err
	}
	return len(data), nil
}
