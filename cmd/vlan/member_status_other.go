//go:build !linux && !darwin

package main

import "context"

// No installed server or authenticated foreground status transport here.
func serverEndpoint(string, string) membershipEndpoint        { return membershipEndpoint{} }
func memberClient(context.Context, string) membershipEndpoint { return membershipEndpoint{} }
