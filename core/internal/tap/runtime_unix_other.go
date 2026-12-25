//go:build !windows && !darwin && !linux

package tap

func processZombie(int) bool { return false }
