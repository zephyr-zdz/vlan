package webui

import (
	"cmp"
	"fmt"
)

// older reports whether the service has an older version than the front end. That happens
// after "brew upgrade", which cannot replace the service. Only released versions compare.
func older(service, frontEnd string) bool {
	if service == "" {
		service = "v0.0.0" // those before v0.7.0 do not tell their version
	}
	a, okA := parse(service)
	b, okB := parse(frontEnd)
	return okA && okB && cmp.Or(cmp.Compare(a[0], b[0]), cmp.Compare(a[1], b[1]), cmp.Compare(a[2], b[2])) < 0
}

func parse(version string) (v [3]int, ok bool) {
	_, err := fmt.Sscanf(version, "v%d.%d.%d", &v[0], &v[1], &v[2])
	return v, err == nil && version == fmt.Sprintf("v%d.%d.%d", v[0], v[1], v[2])
}
