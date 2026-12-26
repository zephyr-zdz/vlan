package service

import "testing"

func TestPath(t *testing.T) {
	const dir = `C:\Program Files\vlan`
	for _, test := range []struct{ path, with, without string }{
		{`%SystemRoot%\system32;C:\x`, `%SystemRoot%\system32;C:\x;` + dir, `%SystemRoot%\system32;C:\x`},
		{`C:\x;`, `C:\x;` + dir, `C:\x;`},
		{``, dir, ``},
		{`C:\x;c:\program files\VLAN\;C:\y`, `C:\x;c:\program files\VLAN\;C:\y`, `C:\x;C:\y`},
		{`"C:\Program Files\vlan";C:\y`, `"C:\Program Files\vlan";C:\y`, `C:\y`},
		{`C:\Program Files\vlan2`, `C:\Program Files\vlan2;` + dir, `C:\Program Files\vlan2`},
	} {
		if got := withDir(test.path, dir); got != test.with {
			t.Errorf("%q with: %q", test.path, got)
		}
		if got := withoutDir(test.path, dir); got != test.without {
			t.Errorf("%q without: %q", test.path, got)
		}
		if got := withoutDir(withDir(test.path, dir), dir); got != test.without && got+";" != test.without {
			t.Errorf("%q there and back: %q", test.path, got)
		}
	}
}
