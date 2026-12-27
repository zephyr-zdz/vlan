//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"syscall"
)

// A privileged process must not follow a path replaceable by another
// user. A root-owned sticky directory such as /tmp protects owned children.
func privateBudgetDir(dir string) bool {
	return trustedDir(dir, true)
}

func trustedDir(path string, private bool) bool {
	if parent := filepath.Dir(path); parent != path && !trustedDir(parent, false) {
		return false
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || !budgetACL(path) {
		return false
	}
	owner := info.Sys().(*syscall.Stat_t).Uid
	uid := uint32(os.Geteuid())
	if private {
		return owner == uid && info.Mode().Perm() == 0700
	}
	return (owner == uid || owner == 0) && (info.Mode().Perm()&0022 == 0 || info.Mode()&os.ModeSticky != 0)
}

func privateBudgetFile(path string) bool {
	return privateFileFor(path, uint32(os.Geteuid()))
}

func privateFileFor(path string, uid uint32) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		return false
	}
	stat := info.Sys().(*syscall.Stat_t)
	return stat.Uid == uid && stat.Nlink == 1 && budgetACL(path)
}
