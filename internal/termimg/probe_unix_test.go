//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package termimg

import (
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/sys/unix"
)

// A terminal that gives nothing at once, as one that hung up does, is read
// one time in each 100 ms until the timeout, and not in a busy loop.
func TestReadReplies_NothingAtOnce(t *testing.T) {
	for _, tc := range []struct {
		name string
		n    int
		err  error
	}{
		{"end of file", 0, nil},
		{"EAGAIN", -1, unix.EAGAIN},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				reads := 0
				start := time.Now()
				r, err := readReplies(func([]byte) (int, error) {
					if reads++; reads > 100 {
						return 0, errors.New("a busy loop")
					}
					return tc.n, tc.err
				}, 250*time.Millisecond)
				if err != nil || r != (Reply{}) {
					t.Errorf("readReplies = %+v, %v; want no reply and no error", r, err)
				}
				if reads != 3 {
					t.Errorf("got %d reads in 250 ms, want 3", reads)
				}
				if d := time.Since(start); d != 250*time.Millisecond {
					t.Errorf("it took %v, want the timeout of 250ms", d)
				}
			})
		})
	}
}

// A read that waited its 100 ms adds no wait, a signal reads again at once,
// and the replies can come in parts. A read error ends the probe.
func TestReadReplies(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		steps := []func(b []byte) (int, error){
			func([]byte) (int, error) { time.Sleep(probeReadWait); return 0, nil },
			func([]byte) (int, error) { return -1, unix.EINTR },
			func(b []byte) (int, error) { return copy(b, "\x1b_Gi=31;OK\x1b"), nil },
			func(b []byte) (int, error) { return copy(b, "\\\x1b[?62c"), nil },
		}
		start := time.Now()
		r, err := readReplies(func(b []byte) (int, error) {
			step := steps[0]
			steps = steps[1:]
			return step(b)
		}, time.Second)
		if err != nil || !r.KittyOK {
			t.Errorf("readReplies = %+v, %v; want KittyOK", r, err)
		}
		if d := time.Since(start); d != probeReadWait {
			t.Errorf("it took %v, want %v", d, probeReadWait)
		}
	})
	if _, err := readReplies(func([]byte) (int, error) { return -1, unix.EIO }, time.Second); !errors.Is(err, unix.EIO) {
		t.Errorf("a failed read: err = %v, want EIO", err)
	}
}
