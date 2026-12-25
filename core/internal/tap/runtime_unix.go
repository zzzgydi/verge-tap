//go:build !windows

package tap

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

func processAlive(pid int) bool {
	if pid < 1 {
		return false
	}
	err := unix.Kill(pid, 0)
	if err != nil && !errors.Is(err, unix.EPERM) {
		return false
	}
	return !processZombie(pid)
}

func watchParent(pid int) (func() bool, func(), error) {
	if pid < 1 || pid == os.Getpid() || int64(pid) > 1<<31-1 {
		return nil, nil, errors.New("invalid parent PID")
	}
	actualParent := pid == os.Getppid()
	return func() bool {
		return (!actualParent || os.Getppid() == pid) && processAlive(pid)
	}, func() {}, nil
}

func lockDir(dir string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(dir, "daemon.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("lock Tap directory %s: %w", dir, err)
	}
	return f, nil
}
