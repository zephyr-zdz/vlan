package service

import "testing"

func TestHomebrew(t *testing.T) {
	for program, want := range map[string]string{
		"/opt/homebrew/Cellar/vlan/0.9.0/bin/vlan":                     "/opt/homebrew",
		"/opt/homebrew/Cellar/vlan/0.9.0/VLAN.app/Contents/MacOS/VLAN": "/opt/homebrew",
		"/home/linuxbrew/.linuxbrew/Cellar/vlan/0.9.0/bin/vlan":        "/home/linuxbrew/.linuxbrew",
		"/opt/homebrew/Cellar/other/0.9.0/bin/vlan":                    "",
		"/Library/Application Support/vlan/vlan":                       "",
		"/usr/local/bin/vlan":                                          "",
	} {
		if got := homebrew(program); got != want {
			t.Errorf("%s: got %q, want %q", program, got, want)
		}
	}
	for _, test := range []struct{ goos, homebrew, want string }{
		{"darwin", "/opt/homebrew", "brew upgrade vlan && sudo vlan update"},
		{"linux", "/home/linuxbrew/.linuxbrew", "brew upgrade vlan && sudo /home/linuxbrew/.linuxbrew/bin/vlan update"},
		{"darwin", "", "sudo vlan update"},
		{"windows", "", "vlan update"},
	} {
		if got := updateCommand(test.goos, test.homebrew); got != test.want {
			t.Errorf("%+v: got %q", test, got)
		}
	}
}
