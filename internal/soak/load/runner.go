package load

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"sync"
	"time"
)

// Prefix begins the name of every container of the soak. Nothing here
// touches a container whose name does not start with it.
const Prefix = "osv2-soak-"

const (
	// stopGrace is how long a stopped program may take to end by itself.
	stopGrace = 5 * time.Second
	// stopLimit bounds a stop that nobody waits for: the grace, and what the
	// docker client needs besides.
	stopLimit = 3 * stopGrace
)

// Mount is a host path that a container sees.
type Mount struct {
	Host, Container string
	ReadOnly        bool
}

// Spec is one container, or one run of a program under Host.
type Spec struct {
	Name       string // without Prefix
	Image      string // by digest
	Entrypoint string // "" for the image's own
	Args       []string
	Mounts     []Mount
	// CountStderr counts the lines of stderr, which is dropped either way.
	CountStderr bool
	// KeepStdout keeps what is printed to stdout in memory, up to MeasureCap:
	// a probe's measure. It is never stored.
	KeepStdout bool
	// Detach lets the container outlive the tool, which adopts it later. Its
	// output is dropped.
	Detach bool
}

// Hash is the label of a detached container, which tells whether a running
// one is still what s asks for: 16 hex digits over s and the bytes of each
// mounted file.
func (s Spec) Hash() (string, error) {
	b, err := json.Marshal(s)
	if err != nil {
		return "", fmt.Errorf("load: hash %s: %w", s.Name, err)
	}
	h := sha256.New()
	add := func(b []byte) {
		sum := sha256.Sum256(b) // of a fixed length, so two parts never run together
		h.Write(sum[:])
	}
	add(b)
	for _, m := range s.Mounts {
		fi, err := os.Stat(m.Host)
		if err != nil {
			return "", fmt.Errorf("load: hash %s: read a mount: %w", s.Name, bare(err))
		}
		if fi.IsDir() {
			continue
		}
		b, err := os.ReadFile(m.Host)
		if err != nil {
			return "", fmt.Errorf("load: hash %s: read a mount: %w", s.Name, bare(err))
		}
		add(b)
	}
	return hex.EncodeToString(h.Sum(nil))[:16], nil
}

// Proc is a started container or program.
type Proc interface {
	// Wait returns once it has ended: nil after an exit with code 0. Any
	// number of callers may wait.
	Wait() error
	// Stop asks it to end, kills it after a grace, and returns once it has
	// ended. Stopping one that has ended is no error.
	Stop(ctx context.Context) error
	// StderrLines is how many lines it printed to stderr, with CountStderr.
	StderrLines() int
	// Stdout is what it printed, with KeepStdout: at most MeasureCap bytes,
	// and one more when it printed more. It is whole after Wait. Without
	// KeepStdout it is nil.
	Stdout() []byte
	StartedAt() time.Time
	// Adopted reports that it was running already.
	Adopted() bool
}

// Runner starts a spec. A program that is not detached ends with ctx, as if
// stopped; so does every program under Host.
type Runner interface {
	Start(ctx context.Context, s Spec) (Proc, error)
}

// proc is the Proc of both runners.
type proc struct {
	started time.Time
	adopted bool
	stop    func(ctx context.Context) error // asks it to end
	out     *keep
	log     *lines

	done chan struct{} // closed once it has ended
	err  error         // set before done is closed
}

// Wait is Proc's.
func (p *proc) Wait() error {
	<-p.done
	return p.err
}

// Stop is Proc's.
func (p *proc) Stop(ctx context.Context) error {
	select {
	case <-p.done:
		return nil
	default:
	}
	err := p.stop(ctx)
	if err != nil {
		// It may have ended in between, and there was nothing to stop.
		select {
		case <-p.done:
			return nil
		case <-ctx.Done():
			return err
		case <-time.After(time.Second):
			return err
		}
	}
	select {
	case <-p.done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("load: stop: %w", ctx.Err())
	}
}

// StderrLines is Proc's.
func (p *proc) StderrLines() int { return p.log.count() }

// Stdout is Proc's.
func (p *proc) Stdout() []byte { return p.out.bytes() }

// StartedAt is Proc's.
func (p *proc) StartedAt() time.Time { return p.started }

// Adopted is Proc's.
func (p *proc) Adopted() bool { return p.adopted }

// attach runs cmd to its end as the process of p.
func (p *proc) attach(s Spec, cmd *exec.Cmd) error {
	if s.KeepStdout {
		p.out = &keep{}
		cmd.Stdout = p.out
	}
	if s.CountStderr {
		p.log = &lines{}
		cmd.Stderr = p.log
	}
	p.started, p.done = time.Now(), make(chan struct{})
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("load: start %s: %w", s.Name, bare(err))
	}
	go func() {
		defer close(p.done)
		if err := cmd.Wait(); err != nil {
			p.err = fmt.Errorf("load: %s: %w", s.Name, bare(err))
		}
	}()
	return nil
}

// keep is the first MeasureCap bytes written to it and one more, which says
// that there were more.
type keep struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// Write takes all of b, so the program never stops on a full pipe.
func (k *keep) Write(b []byte) (int, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.buf.Write(b[:min(len(b), MeasureCap+1-k.buf.Len())])
	return len(b), nil
}

func (k *keep) bytes() []byte {
	if k == nil {
		return nil
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	return append([]byte{}, k.buf.Bytes()...)
}

// lines counts lines, a last one without its end included, and keeps none.
type lines struct {
	mu   sync.Mutex
	n    int
	open bool // the last line has not ended
}

// Write counts the lines of b.
func (l *lines) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.n += bytes.Count(b, []byte("\n"))
	if len(b) > 0 {
		l.open = b[len(b)-1] != '\n'
	}
	return len(b), nil
}

func (l *lines) count() int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.open {
		return l.n + 1
	}
	return l.n
}

// bare is err without the path that it names.
func bare(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	var ee *exec.Error
	if errors.As(err, &ee) {
		return ee.Err
	}
	return err
}
