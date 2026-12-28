//go:build !linux

package main

func nativeWake() wakePlatform { return wakePlatform{} }
