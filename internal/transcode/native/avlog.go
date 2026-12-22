//go:build libav

package native

import (
	"io"
	"os"
	"reflect"
	"strings"
	"sync"

	"github.com/asticode/go-astiav"
)

var (
	// logOnce installs the log callback once per process.
	logOnce sync.Once

	// logMu guards logOut, lineOpen and active: libav logs from any
	// thread, an encoder's own threads included.
	logMu sync.Mutex
	// logOut is where the callback writes libav's log: stderr, the child's
	// log. A test seam (setLogOut).
	logOut io.Writer = os.Stderr
	// lineOpen is true when the last message written did not end its
	// line: the next one continues it, without a prefix.
	lineOpen bool
	// active is the capture open, or nil.
	active *capture

	// captureMu lets one capture run at a time, so that the lines of two
	// encoder opens cannot mix.
	captureMu sync.Mutex
)

// capture records the libav log lines at warning level and above whose
// logging context is one encoder context, while that encoder opens.
type capture struct {
	ctx     uintptr  // the context's address
	lines   []string // complete lines, without their end
	partial string   // the start of a line not ended yet
}

// add records msg, a message or a part of one.
func (c *capture) add(msg string) {
	c.partial += msg
	for {
		i := strings.IndexAny(c.partial, "\r\n")
		if i < 0 {
			return
		}
		if line := c.partial[:i]; line != "" {
			c.lines = append(c.lines, line)
		}
		c.partial = c.partial[i+1:]
	}
}

// done returns the lines recorded, with a line not ended yet.
func (c *capture) done() []string {
	if c.partial != "" {
		c.lines = append(c.lines, c.partial)
		c.partial = ""
	}
	return c.lines
}

// InstallLogCallback makes libav's log go through the callback of this
// package, once per process: the child's main calls it at start, and
// every encoder open before it captures. The callback writes each message
// to stderr as libav's default callback does, prefixed "[<item name> @
// <address>] " when it starts a line and has a context, at the levels
// astiav.SetLogLevel allows, without folding repeated messages. The level
// is not changed here.
func InstallLogCallback() {
	logOnce.Do(func() { astiav.SetLogCallback(logCallback) })
}

// logCallback is libav's log callback. astiav's C side has already
// dropped the messages above the log level.
func logCallback(c astiav.Classer, l astiav.LogLevel, _, msg string) {
	var cl *astiav.Class
	if c != nil {
		cl = c.Class()
	}
	logMu.Lock()
	defer logMu.Unlock()
	text := msg
	if !lineOpen {
		text = logPrefix(cl) + msg
	}
	_, _ = io.WriteString(logOut, text)
	lineOpen = !strings.HasSuffix(msg, "\n") && !strings.HasSuffix(msg, "\r")
	if active != nil && l <= astiav.LogLevelWarning {
		if _, obj := classFields(cl); obj != 0 && obj == active.ctx {
			active.add(msg)
		}
	}
}

// logPrefix is "[<item name> @ <address>] " for a message logged with the
// class cl, as libav's default callback writes it, or "" without a class.
// The address is the part of cl.String() after " @ ", which prints the
// class as "<item> [<class name>] @ <address>".
func logPrefix(cl *astiav.Class) string {
	if class, _ := classFields(cl); class == 0 {
		return ""
	}
	s := cl.String()
	i := strings.LastIndex(s, " @ ")
	if i < 0 {
		return ""
	}
	return "[" + cl.ItemName() + " @ " + s[i+len(" @ "):] + "] "
}

// classFields returns the AVClass and the object address of cl, which
// astiav keeps unexported, or zeros. A context whose AVClass is NULL
// (libav allows it, its default callback checks) has no name to print:
// cl's methods would dereference it.
func classFields(cl *astiav.Class) (class, obj uintptr) {
	if cl == nil {
		return 0, 0
	}
	v := reflect.ValueOf(cl).Elem()
	c, p := v.FieldByName("c"), v.FieldByName("ptr")
	if !c.IsValid() || !p.IsValid() {
		return 0, 0
	}
	return c.Pointer(), p.Pointer()
}

// setLogOut makes the callback write to w and starts a new line, and
// returns the function that restores the writer before. A test seam.
func setLogOut(w io.Writer) (restore func()) {
	logMu.Lock()
	defer logMu.Unlock()
	old := logOut
	logOut, lineOpen = w, false
	return func() {
		logMu.Lock()
		defer logMu.Unlock()
		logOut, lineOpen = old, false
	}
}

// captureOpen runs open, an open of the encoder context cc, and returns
// the libav log lines at warning level and above that cc logged meanwhile,
// each without its end, with open's error. One capture runs at a time. The
// lines are also written to the log as every other message is.
func captureOpen(cc *astiav.CodecContext, open func() error) (lines []string, err error) {
	InstallLogCallback()
	captureMu.Lock()
	defer captureMu.Unlock()
	_, obj := classFields(cc.Class())
	c := &capture{ctx: obj}
	logMu.Lock()
	active = c
	logMu.Unlock()
	defer func() {
		logMu.Lock()
		defer logMu.Unlock()
		active = nil
		lines = c.done()
	}()
	return nil, open()
}
