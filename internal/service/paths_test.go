package service

import (
	"path/filepath"
	"testing"
)

// Looking for updates needs no administrator rights. On Windows, others cannot read
// anything in the directory of the configuration.
func TestUpdateStateIsReadableByEveryone(t *testing.T) {
	if dir := filepath.Dir(UpdateState()); dir != filepath.Dir(Program()) {
		t.Errorf("the state of an update is in %s", dir)
	}
}
