package allowance

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"net/netip"
	"os"
	"time"

	"github.com/zephyr-zdz/vlan/internal/filelock"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

// Scope binds a trusted local file to a stable profile and public identities.
// Neither the allowance nor a mutable display name is part of the binding.
type Scope struct {
	Node, Server wire.Key
	Network      netip.Prefix
	Profile      string
}

func (s Scope) id() [32]byte {
	h := sha256.New()
	h.Write([]byte("vlan hourly allowance v1\x00"))
	h.Write(s.Node[:])
	h.Write(s.Server[:])
	h.Write([]byte(s.Network.String() + "\x00" + s.Profile))
	return [32]byte(h.Sum(nil))
}

const (
	maxLimit = 1<<63 - 1
	maxHour  = maxLimit/int64(time.Hour) - 25
)

var (
	ErrInvalid = errors.New("invalid allowance settings")
	ErrStorage = errors.New("allowance state unavailable")
	ErrBusy    = errors.New("allowance in use")
)

type record struct {
	ID       [32]byte
	Hour     int64  // UTC hours since Unix epoch
	Reserved uint64 // durable upper bound on consumption in Hour
	Until    int64  // absolute Unix nanoseconds, zero for no pause
}

type ledger struct {
	file   *os.File
	unlock func()
}

func lock(path string, scope Scope, create bool) (*ledger, error) {
	if scope.Node == (wire.Key{}) || scope.Server == (wire.Key{}) || scope.Node == scope.Server ||
		scope.Profile == "" || wire.CheckNetwork(scope.Network) != nil {
		return nil, ErrInvalid
	}
	flags := os.O_RDWR
	if create {
		flags |= os.O_CREATE | os.O_EXCL
	} else if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		return nil, ErrStorage
	}
	f, err := os.OpenFile(path, flags, 0600)
	if err != nil {
		return nil, ErrStorage
	}
	unlock, err := filelock.Lock(f, 0)
	if err != nil {
		f.Close()
		if errors.Is(err, filelock.ErrBusy) {
			return nil, ErrBusy
		}
		return nil, ErrStorage
	}
	return &ledger{f, unlock}, nil
}

func (l *ledger) close() error {
	l.unlock()
	if l.file.Close() != nil {
		return ErrStorage
	}
	return nil
}

// Keep the locked inode. A torn record fails closed on restart.
func (l *ledger) save(r record) error {
	buf, err := binary.Append(nil, binary.BigEndian, r)
	if err != nil {
		return ErrStorage
	}
	sum := sha256.Sum256(buf)
	buf = append(buf, sum[:]...)
	if n, err := l.file.WriteAt(buf, 0); err != nil || n != len(buf) || l.file.Sync() != nil {
		return ErrStorage
	}
	return nil
}

func (l *ledger) read(scope Scope) (record, error) {
	var r record
	size := binary.Size(r)
	buf := make([]byte, size+sha256.Size+1)
	n, err := l.file.ReadAt(buf, 0)
	if err != io.EOF || n != len(buf)-1 || sha256.Sum256(buf[:size]) != [32]byte(buf[size:]) {
		return record{}, ErrStorage
	}
	if _, err := binary.Decode(buf[:size], binary.BigEndian, &r); err != nil ||
		r.ID != scope.id() || r.Hour < 0 || r.Hour > maxHour || r.Until < 0 ||
		r.Until > (maxHour+25)*int64(time.Hour) || r.Reserved > maxLimit {
		return record{}, ErrStorage
	}
	return r, nil
}

// Create is explicit provisioning. Open never creates or replaces missing state.
func Create(path string, scope Scope) error {
	l, err := lock(path, scope, true)
	if err != nil {
		return err
	}
	if err := l.save(record{ID: scope.id()}); err != nil {
		l.close()
		return err
	}
	return l.close()
}

func restore(path string, scope Scope) (*ledger, record, error) {
	l, err := lock(path, scope, false)
	if err != nil {
		return nil, record{}, err
	}
	r, err := l.read(scope)
	if err != nil {
		l.close()
		return nil, record{}, err
	}
	return l, r, nil
}
