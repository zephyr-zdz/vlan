package netif

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// Categories are the values that SetCategory accepts.
var Categories = []string{"private", "public"}

// categoryScript gets its values from the environment. Windows identifies a network
// some seconds after the interface got its address, and may choose the category again
// when it does. So the category has to last for a while before the script is content.
const categoryScript = `
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
$problem = ''
$steady = 0
foreach ($second in 1..60) {
    try {
        $networks = @(Get-NetConnectionProfile -InterfaceAlias $env:VLAN_INTERFACE -ErrorAction Stop)
        if ($networks.Count -eq 0) { throw 'Windows has not identified the network' }
        $wrong = @($networks | Where-Object { "$($_.NetworkCategory)" -ne $env:VLAN_CATEGORY })
        if ($wrong.Count -eq 0) {
            $steady++
            if ($steady -ge 10) { exit 0 }
        } else {
            $steady = 0
            $problem = 'Windows keeps changing it back'
            $wrong | Set-NetConnectionProfile -NetworkCategory $env:VLAN_CATEGORY -ErrorAction Stop
        }
    } catch {
        $steady = 0
        $problem = $_.Exception.Message
    }
    Start-Sleep -Seconds 1
}
[Console]::Error.Write($problem)
exit 1
`

// SetCategory tells Windows whether the network of an interface is private or public,
// which decides what its firewall lets in. It takes at least 10 seconds and gives up
// after about a minute. Windows remembers the category.
func SetCategory(ctx context.Context, name, category string) error {
	if runtime.GOOS != "windows" {
		return errors.New("only Windows has network categories")
	}
	if !slices.Contains(Categories, category) {
		return fmt.Errorf("unknown category %q", category)
	}
	return runCategoryScript(ctx, categoryScript, name, category)
}

func runCategoryScript(ctx context.Context, script, name, category string) error {
	powershell := filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	cmd := exec.CommandContext(ctx, powershell, "-NoProfile", "-NonInteractive", "-Command", script)
	// PowerShell 7 would pass on its own modules, which Windows PowerShell cannot load.
	cmd.Env = slices.DeleteFunc(os.Environ(), func(v string) bool {
		return strings.HasPrefix(strings.ToUpper(v), "PSMODULEPATH=")
	})
	cmd.Env = append(cmd.Env, "VLAN_INTERFACE="+name, "VLAN_CATEGORY="+category)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
