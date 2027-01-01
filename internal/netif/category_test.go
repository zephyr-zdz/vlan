package netif

import (
	"runtime"
	"strings"
	"testing"
)

func TestSetCategoryRefuses(t *testing.T) {
	want := "only Windows"
	if runtime.GOOS == "windows" {
		want = "unknown category"
	}
	if err := SetCategory(t.Context(), "x0", "domain"); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("got %v, want %q", err, want)
	}
}

// The functions stand in for the commands of Windows, so the test changes no network.
func TestCategoryScript(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("needs Windows PowerShell")
	}
	const commands = `
$global:reads = 0
$global:sets = 0
$global:category = 'Public'
function Start-Sleep { param($Seconds) }
function Get-NetConnectionProfile {
    [CmdletBinding()] param($InterfaceAlias)
    if ($InterfaceAlias -ne 'x0') { throw "wrong interface $InterfaceAlias" }
    $global:reads++
    BEFORE
    [pscustomobject]@{ NetworkCategory = $global:category }
}
function Set-NetConnectionProfile {
    [CmdletBinding()] param([Parameter(ValueFromPipeline)]$InputObject, $NetworkCategory)
    process {
        $global:sets++
        if ($NetworkCategory -ne 'private') { throw "wrong category $NetworkCategory" }
        SET
    }
}
`
	const works = `$global:category = 'Private'; if ($global:sets -gt 2) { throw 'too many changes' }`
	for _, test := range []struct{ name, before, set, want string }{
		{"at once", "", works, ""},
		{"identified later", `if ($global:reads -lt 5) { throw 'not found' }`, works, ""},
		{"reset once", `if ($global:reads -eq 6) { $global:category = 'Public' }`, works, ""},
		{"never identified", `throw 'not found'`, works, "not found"},
		{"no rights", "", `throw 'denied by policy'`, "denied by policy"},
		{"always reset", "", "", "keeps changing it back"},
	} {
		script := strings.NewReplacer("BEFORE", test.before, "SET", test.set).Replace(commands) + categoryScript
		err := runCategoryScript(t.Context(), script, "x0", "private")
		if (err == nil) != (test.want == "") || err != nil && !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: got %v, want %q", test.name, err, test.want)
		}
	}
}
