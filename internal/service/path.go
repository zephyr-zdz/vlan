package service

import "strings"

// withDir adds a directory to a list of directories such as PATH on Windows.
func withDir(path, dir string) string {
	for entry := range strings.SplitSeq(path, ";") {
		if isDir(entry, dir) {
			return path
		}
	}
	if path != "" && !strings.HasSuffix(path, ";") {
		path += ";"
	}
	return path + dir
}

// withoutDir removes a directory from such a list and leaves the rest as it is.
func withoutDir(path, dir string) string {
	var kept []string
	found := false
	for entry := range strings.SplitSeq(path, ";") {
		if isDir(entry, dir) {
			found = true
		} else {
			kept = append(kept, entry)
		}
	}
	if !found {
		return path
	}
	return strings.Join(kept, ";")
}

func isDir(entry, dir string) bool {
	return strings.EqualFold(strings.TrimRight(strings.Trim(entry, `"`), `\`), dir)
}
