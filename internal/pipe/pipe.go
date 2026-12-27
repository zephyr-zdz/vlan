// Package pipe connects two streams with each other.
package pipe

import (
	"context"
	"errors"
	"io"
)

// Conn is a stream whose directions end separately, such as a TCP connection.
type Conn interface {
	io.ReadWriteCloser
	CloseWrite() error
}

// Join passes everything from each stream to the other until both directions have ended,
// one of them fails, or ctx is cancelled. It then closes both.
func Join(ctx context.Context, a, b Conn) error {
	closeBoth := func() { a.Close(); b.Close() }
	defer closeBoth()
	defer context.AfterFunc(ctx, closeBoth)()
	results := make(chan error, 2)
	pass := func(to, from Conn) {
		_, err := io.Copy(to, from)
		if err == nil {
			// Programs such as SSH and HTTP clients tell the end of a request this way.
			err = to.CloseWrite()
		}
		if err != nil {
			closeBoth() // the other direction has nobody left to talk to
		}
		results <- err
	}
	go pass(a, b)
	go pass(b, a)
	return errors.Join(<-results, <-results)
}
