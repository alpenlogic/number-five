package ring

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestOpeningMustHaveAContactDeadline(t *testing.T) {
	var opens atomic.Int32
	r := &Receiver{Window: 15 * time.Millisecond, MinBackoff: time.Millisecond, MaxBackoff: time.Millisecond,
		Open: func(ctx context.Context) (io.ReadCloser, error) { opens.Add(1); <-ctx.Done(); return nil, ctx.Err() }}
	ctx, cancel := context.WithTimeout(context.Background(), 140*time.Millisecond)
	defer cancel()
	r.Run(ctx)
	if opens.Load() < 2 {
		t.Fatal("Open can hang until outer cancellation; contact watchdog never starts")
	}
}

func TestNonToneTrafficCannotKeepADeadDialToneAlive(t *testing.T) {
	var opens atomic.Int32
	r := &Receiver{Window: 20 * time.Millisecond, MinBackoff: time.Millisecond, MaxBackoff: time.Millisecond}
	r.Open = func(ctx context.Context) (io.ReadCloser, error) {
		opens.Add(1)
		pr, pw := io.Pipe()
		go func() {
			defer pw.Close()
			fmt.Fprint(pw, "id: 1\nevent: dialtone\ndata: "+tone+"\n\n")
			tick := time.NewTicker(4 * time.Millisecond)
			defer tick.Stop()
			for id := 2; ; id++ {
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
					if _, err := fmt.Fprintf(pw, "id: %d\nevent: future-kind\ndata: {}\n\n", id); err != nil {
						return
					}
				}
			}
		}()
		return pr, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 140*time.Millisecond)
	defer cancel()
	r.Run(ctx)
	if opens.Load() < 2 {
		t.Fatal("unknown frames postpone watchdog forever without a fresh dial tone")
	}
}

type countReader struct {
	io.Reader
	n int
}

func (r *countReader) Read(p []byte) (int, error) {
	n, e := r.Reader.Read(p)
	r.n += n
	return n, e
}

func TestBoundsTheWholeFrameNotJustEachLine(t *testing.T) {
	input := "event: note\n" + strings.Repeat("data: "+strings.Repeat("x", 4096)+"\n", 128)
	c := &countReader{Reader: strings.NewReader(input)}
	r := &Receiver{Open: func(context.Context) (io.ReadCloser, error) { return io.NopCloser(c), nil }}
	r.session(context.Background())
	if c.n > 128<<10 {
		t.Fatalf("read %d bytes of an unterminated oversized frame; no aggregate frame bound", c.n)
	}
}

func TestMalformedDialToneDoesNotConfirmContact(t *testing.T) {
	r := &Receiver{Open: func(context.Context) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader("id: 1\nevent: dialtone\ndata: not-json\n\n")), nil
	}}
	toned, _ := r.session(context.Background())
	if toned || r.Health().Contact {
		t.Fatal("malformed dial tone triggers Connected/contact confirmation")
	}
}
