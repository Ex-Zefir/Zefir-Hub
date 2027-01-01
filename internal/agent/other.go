//go:build !linux

package agent

import (
	"errors"
	"net"
	"os"
)

func configureControl([]string) error { return onlyLinux }

var onlyLinux = errors.New("для работы службы требуется Linux")

func serve(string) error               { return onlyLinux }
func setup(string, string, bool) error { return onlyLinux }
func helper(string) error              { return onlyLinux }
func restoreUnits() error              { return onlyLinux }
func menuState([]string) error         { return onlyLinux }
func linkInfo(net.Conn) linkStats      { return linkStats{} }
func syncDir(*os.File) error           { return nil }
