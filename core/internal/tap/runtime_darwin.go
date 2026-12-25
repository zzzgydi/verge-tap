//go:build darwin

package tap

import "golang.org/x/sys/unix"

const darwinZombie = 5 // SZOMB in <sys/proc.h>

func processZombie(pid int) bool {
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	return err == nil && kp.Proc.P_stat == darwinZombie
}
