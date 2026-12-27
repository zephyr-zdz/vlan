//go:build !darwin && !windows

package main

// On Linux the mode's group bits include the POSIX ACL mask.
func budgetACL(string) bool { return true }
