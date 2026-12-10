package tui

import (
	"context"
	"strings"
	"sync"

	tea "charm.land/bubbletea/v2"
)

// stream runs f in the background and delivers what it writes to the TUI
// as batches of whole lines, then its result.
type stream struct {
	id    int
	lines chan string
	done  chan streamResult
}

type streamResult struct {
	val any
	err error
}

type (
	streamLines struct {
		id    int
		lines []string
	}
	streamDone struct {
		id  int
		val any
		err error
	}
)

// lineWriter splits writes into lines and sends them on ch.
type lineWriter struct {
	mu  sync.Mutex
	buf string
	ch  chan<- string
	ctx context.Context
}

func (w *lineWriter) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf += strings.ReplaceAll(string(b), "\r\n", "\n")
	for {
		i := strings.IndexByte(w.buf, '\n')
		if i < 0 {
			break
		}
		line := w.buf[:i]
		w.buf = w.buf[i+1:]
		select {
		case w.ch <- cleanLine(line):
		case <-w.ctx.Done():
			return len(b), nil
		}
	}
	return len(b), nil
}

func (w *lineWriter) flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.buf != "" {
		select {
		case w.ch <- cleanLine(w.buf):
		case <-w.ctx.Done():
		}
		w.buf = ""
	}
}

// startStream runs f with a writer; the returned Cmd delivers its output.
func startStream(ctx context.Context, id int, f func(ctx context.Context, w *lineWriter) (any, error)) (*stream, tea.Cmd) {
	s := &stream{id: id, lines: make(chan string, 512), done: make(chan streamResult, 1)}
	w := &lineWriter{ch: s.lines, ctx: ctx}
	go func() {
		v, err := f(ctx, w)
		w.flush()
		s.done <- streamResult{v, err}
	}()
	return s, s.next()
}

// next waits for more lines or the end, batching whatever is ready.
func (s *stream) next() tea.Cmd {
	return func() tea.Msg {
		select {
		case l := <-s.lines:
			batch := []string{l}
			for len(batch) < 256 {
				select {
				case l := <-s.lines:
					batch = append(batch, l)
					continue
				default:
				}
				break
			}
			return streamLines{s.id, batch}
		case r := <-s.done:
			// Deliver lines written just before the end first.
			var rest []string
			for {
				select {
				case l := <-s.lines:
					rest = append(rest, l)
					continue
				default:
				}
				break
			}
			if len(rest) > 0 {
				s.done <- r
				return streamLines{s.id, rest}
			}
			return streamDone{s.id, r.val, r.err}
		}
	}
}
