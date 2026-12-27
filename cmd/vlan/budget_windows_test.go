package main

import (
	"testing"

	"golang.org/x/sys/windows"
)

func TestBudgetACL(t *testing.T) {
	for sddl, want := range map[string]bool{
		"O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)": true,
		"O:SYD:P(A;;FA;;;SY)(A;;FA;;;BA)":         true,
		"O:BAD:P(A;;FA;;;SY)(A;;FR;;;BU)":         false,
		"O:BUD:P(A;;FA;;;SY)":                     false,
		"O:BAD:P":                                 false,
	} {
		sd, err := windows.SecurityDescriptorFromString(sddl)
		if err != nil {
			t.Fatal(err)
		}
		if trustedBudgetACL(sd) != want {
			t.Fatal(sddl)
		}
	}
}
