package tap

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

func processAlive(pid int) bool {
	if pid < 1 || int64(pid) > 1<<32-1 {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return errors.Is(err, windows.ERROR_ACCESS_DENIED)
	}
	defer windows.CloseHandle(h)
	var code uint32
	return windows.GetExitCodeProcess(h, &code) == nil && code == 259
}

func watchParent(pid int) (func() bool, func(), error) {
	if pid < 1 || pid == os.Getpid() || int64(pid) > 1<<32-1 {
		return nil, nil, errors.New("invalid parent PID")
	}
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return nil, nil, err
	}
	return func() bool {
		state, err := windows.WaitForSingleObject(h, 0)
		return err == nil && state == uint32(windows.WAIT_TIMEOUT)
	}, func() { _ = windows.CloseHandle(h) }, nil
}

func lockDir(dir string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(dir, "daemon.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{}); err != nil {
		f.Close()
		return nil, fmt.Errorf("lock Tap directory %s: %w", dir, err)
	}
	return f, nil
}
