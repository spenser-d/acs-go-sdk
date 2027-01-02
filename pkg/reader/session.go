package reader

import (
	"context"
	"errors"
	"strings"
)

// BLESession maintains one reader connection for on-demand reads. Use OpenBLE
// to create it and call Close when finished. Concurrent reads are serialized.
type BLESession struct {
	requests chan readRequest
	done     chan struct{}
	parent   context.Context
	cancel   context.CancelFunc
	err      error // written by the owner before closing done
}

type readRequest struct {
	ctx   context.Context
	reply chan readResult
}

type readResult struct {
	uid string
	err error
}

// OpenBLE connects once. The supplied context controls the whole session.
// A transport error or cancellation during a command retires this session.
// Open a new one to resume. Use WatchBLE for automatic reconnection.
func OpenBLE(ctx context.Context, id string) (*BLESession, error) {
	return openSession(ctx, id, open)
}

func openSession(ctx context.Context, id string, connect session) (*BLESession, error) {
	id = strings.TrimSpace(id)
	release, err := claimBLE(ctx, id)
	if err != nil {
		return nil, err
	}
	s := &BLESession{requests: make(chan readRequest), done: make(chan struct{}), parent: ctx}
	ctx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	ready := make(chan struct{})
	// All operations, including native teardown, stay on the connection owner.
	go func() {
		defer close(s.done)
		defer cancel()
		defer release()
		s.err = connect(ctx, id, func(l *link, _ Device) error {
			close(ready)
			for {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-l.lost:
					return ErrUnavailable
				case <-l.overflow:
					return errOverflow
				case <-l.replies:
					return errUnsolicited
				case req := <-s.requests:
					if req.ctx.Err() != nil {
						req.reply <- readResult{err: req.ctx.Err()}
						continue
					}
					readCtx, stop := context.WithCancel(req.ctx)
					detach := context.AfterFunc(ctx, stop)
					if ctx.Err() != nil {
						stop()
					}
					uid, err := l.readOnce(readCtx, startupGrace)
					detach()
					stop()
					// The cancellation bridge only forwards a cancel signal.
					// Preserve the session deadline and discard any late UID.
					if ctx.Err() != nil {
						uid, err = "", ctx.Err()
					}
					req.reply <- readResult{uid, err}
					if err != nil && !cardFailure(err) {
						return err
					}
				}
			}
		})
	}()
	select {
	case <-ready:
		if ctx.Err() != nil {
			<-s.done
			return nil, s.terminalError()
		}
		return s, nil
	case <-s.done:
		return nil, s.terminalError()
	case <-ctx.Done():
		<-s.done
		return nil, s.terminalError()
	}
}

func (s *BLESession) terminalError() error {
	if s.err != nil {
		return s.err
	}
	return ErrUnavailable
}

// Read confirms the UID of a card on the open connection. A deadline may
// return before native cleanup completes. Close waits for that cleanup.
func (s *BLESession) Read(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if s == nil || s.done == nil {
		return "", ErrUnavailable
	}
	req := readRequest{ctx: ctx, reply: make(chan readResult, 1)}
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-s.parent.Done():
		return "", s.parent.Err()
	case <-s.done:
		return "", s.terminalError()
	case s.requests <- req:
	}
	// The buffered reply lets the owner finish even if a native call outlives
	// the caller. The owner retains the reader until teardown completes.
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-s.parent.Done():
		return "", s.parent.Err()
	case result := <-req.reply:
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return result.uid, result.err
	}
}

// Close cancels pending work and waits until native teardown is complete.
// It is safe to call Close more than once.
func (s *BLESession) Close() error {
	if s == nil || s.done == nil {
		return nil
	}
	s.cancel()
	<-s.done
	if errors.Is(s.err, context.Canceled) {
		return nil
	}
	return s.err
}
