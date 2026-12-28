package main

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/zephyr-zdz/vlan/internal/filelock"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

var errWake = errors.New("local wake helper unavailable")

func wakeScope(helper, server wire.Key) [32]byte {
	return sha256.Sum256(append(append([]byte("vlan/wake/v1"), helper[:]...), server[:]...))
}

type wakeCharge struct {
	At                    int64
	Actor, Target, Ticket [32]byte
}

type wakeState struct {
	Scope  [32]byte
	Recent [20]wakeCharge // newest first
}

func (s wakeState) allows(q wakeCharge) bool {
	actor, total := 0, 0
	for _, e := range s.Recent {
		if e.At == 0 {
			break
		}
		if q.At < e.At || q.Ticket == e.Ticket {
			return false
		}
		age := time.Duration(q.At - e.At)
		if age < time.Minute && q.Target == e.Target {
			return false
		}
		if age < time.Hour {
			total++
			if q.Actor == e.Actor {
				actor++
			}
		}
	}
	return total < len(s.Recent) && actor < 6
}

// Require a contiguous newest-first history, even with a valid checksum.
func (s wakeState) valid() bool {
	for i, e := range s.Recent {
		if e == (wakeCharge{}) {
			continue
		}
		if e.At <= 0 || e.Actor == [32]byte{} || e.Target == [32]byte{} || e.Ticket == [32]byte{} ||
			i > 0 && s.Recent[i-1].At < e.At {
			return false
		}
	}
	return true
}

func (s wakeState) encode() []byte {
	b, err := binary.Append(nil, binary.BigEndian, s)
	if err != nil {
		panic(err)
	}
	sum := sha256.Sum256(b)
	return append(b, sum[:]...)
}

// Lock the dedicated directory, not the replaceable snapshot. Only explicit
// provisioning can create an empty snapshot. Startup never repairs state.
type wakeStore struct {
	dir    *os.File
	unlock func()
	path   string
	state  wakeState
	failed bool
}

func lockWake(dir string, scope [32]byte, create bool) (*wakeStore, error) {
	if (runtime.GOOS != "linux" && runtime.GOOS != "darwin") || !filepath.IsAbs(dir) ||
		filepath.Clean(dir) != dir || !privateBudgetDir(dir) {
		return nil, errWake
	}
	d, err := os.Open(dir)
	if err != nil {
		return nil, errWake
	}
	unlock, err := filelock.Lock(d, 0)
	if err != nil {
		d.Close()
		return nil, errWake
	}
	s := &wakeStore{dir: d, unlock: unlock, path: filepath.Join(dir, "wake.state"), state: wakeState{Scope: scope}}
	if create {
		data := s.state.encode()
		if !createWakeFile(s.path, data) || !createWakeFile(s.path+".head", data[len(data)-32:]) || d.Sync() != nil {
			s.close()
			return nil, errWake
		}
	}
	current, ok := s.read()
	if !ok || current.Scope != scope {
		s.close()
		return nil, errWake
	}
	s.state = current
	return s, nil
}

func (s *wakeStore) close() {
	s.unlock()
	s.dir.Close()
}

func (s *wakeStore) read() (wakeState, bool) {
	var state wakeState
	dir, err := s.dir.Stat()
	current, e := os.Lstat(s.dir.Name())
	if err != nil || e != nil || !os.SameFile(dir, current) || !privateBudgetDir(s.dir.Name()) || !privateBudgetFile(s.path) {
		return state, false
	}
	f, err := os.Open(s.path)
	if err != nil {
		return state, false
	}
	defer f.Close()
	n := binary.Size(state)
	data, err := io.ReadAll(io.LimitReader(f, int64(n+33)))
	if err != nil || len(data) != n+32 || sha256.Sum256(data[:n]) != [32]byte(data[n:]) {
		return state, false
	}
	// Reject a stale but internally valid snapshot restored alone.
	head := s.path + ".head"
	if !privateBudgetFile(head) {
		return state, false
	}
	g, err := os.Open(head)
	if err != nil {
		return state, false
	}
	defer g.Close()
	sum, err := io.ReadAll(io.LimitReader(g, 33))
	if err != nil || len(sum) != 32 || [32]byte(sum) != [32]byte(data[n:]) {
		return state, false
	}
	_, err = binary.Decode(data[:n], binary.BigEndian, &state)
	return state, err == nil && state.valid()
}

func createWakeFile(path string, data []byte) bool {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	return err == nil && saveWake(f, data)
}

func saveWake(f *os.File, data []byte) bool {
	n, err := f.Write(data)
	ok := err == nil && n == len(data) && privateBudgetFile(f.Name()) && f.Sync() == nil
	return f.Close() == nil && ok
}

func (s *wakeStore) consume(q wakeCharge) bool {
	if s.failed || !s.state.allows(q) {
		return false
	}
	s.failed = true
	next, ok := s.read()
	if !ok || next != s.state {
		return false
	}
	copy(next.Recent[1:], next.Recent[:])
	next.Recent[0] = q
	// No delivery before both durable replacements. A crash between
	// them leaves a mismatch, which requires operator attention.
	data := next.encode()
	if !s.replace(s.path, data) || !s.replace(s.path+".head", data[len(data)-32:]) {
		return false
	}
	s.state, s.failed = next, false
	return true
}

func (s *wakeStore) replace(path string, data []byte) bool {
	f, err := os.CreateTemp(s.dir.Name(), ".wake-*")
	if err != nil {
		return false
	}
	if !saveWake(f, data) || os.Rename(f.Name(), path) != nil {
		os.Remove(f.Name())
		return false
	}
	return s.dir.Sync() == nil
}
