//go:build !linux && !darwin

package node

func registeredWakeWriter(Conn, *wakeCall) wakeWriter { return nil }
