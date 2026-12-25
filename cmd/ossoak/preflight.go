package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/cliflag"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

// What the host must have before a soak starts.
const (
	minFree   = 50e9    // bytes of disk, 10 GB above where disk-free is an S2
	minMemory = 8 << 30 // bytes available: 5 GiB for the soak, 3 for the host
	minCPUs   = 8
	maxBusy   = 0.30 // of the host's CPU time, before any load of the soak

	busyWindow = time.Minute // how long the host's CPU is read
)

// containerPrefix starts the name of every container of the soak.
const containerPrefix = "osv2-soak-"

// check is one line of preflight. Its detail names no path and no value of
// the plan.
type check struct {
	name string
	run  func(ctx context.Context, p soak.Plan) (detail string, ok bool)
}

// preflight is the subcommand of that name: it checks that the host can run
// the soak, and prints a line for each check.
func (t *tool) preflight(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := cliflag.NewFlagSet("preflight")
	data := fs.String("data", "", "the data `directory` of the soak")
	if code, ok := parse(fs, args, stderr, "data"); !ok {
		return code
	}
	p, err := soak.LoadPlan(*data)
	if err != nil {
		return fail(stderr, fmt.Errorf("-data: %w", err))
	}
	code := 0
	for _, c := range t.checks(*data, p) {
		detail, ok := c.run(ctx, p)
		if ctx.Err() != nil {
			return fail(stderr, errors.New("interrupted"))
		}
		word := "ok  "
		if !ok {
			word, code = "FAIL", 1
		}
		_, _ = fmt.Fprintf(stdout, "%s %s: %s\n", word, c.name, detail)
	}
	return code
}

// checks are the checks of preflight, in the order of their lines.
func (t *tool) checks(data string, p soak.Plan) []check {
	var out []check
	for _, u := range p.Ports.List() {
		host := "127.0.0.1"
		if u.Port == p.Ports.API && u.Proto == "tcp" {
			host = p.APIHost
		}
		out = append(out, check{fmt.Sprintf("port %d", u.Port), func(ctx context.Context, _ soak.Plan) (string, bool) {
			state, ok := portFree(ctx, u.Proto, net.JoinHostPort(host, strconv.Itoa(u.Port)))
			return fmt.Sprintf("%s %s, %s", u.Proto, u.Use, state), ok
		}})
	}
	return append(
		out,
		check{"images", t.checkImages},
		check{"containers", t.checkContainers},
		check{"install", t.checkInstall},
		check{"archive", checkUnpacked},
		check{"nvenc", t.checkNVENC},
		check{"clock ticks", t.checkTicks},
		check{"power", t.checkPower},
		check{"disk", func(ctx context.Context, p soak.Plan) (string, bool) { return t.checkDisk(ctx, data, p) }},
		check{"memory", t.checkMemory},
		check{"cpus", t.checkCPUs},
		check{"host load", t.checkLoad},
		check{"other servers", t.checkServers},
		check{"user units", t.checkUnits},
	)
}

// portFree binds a port and releases it at once.
func portFree(ctx context.Context, proto, addr string) (state string, ok bool) {
	var lc net.ListenConfig
	var c io.Closer
	var err error
	if proto == "udp" {
		c, err = lc.ListenPacket(ctx, proto, addr)
	} else {
		c, err = lc.Listen(ctx, proto, addr)
	}
	switch {
	case errors.Is(err, syscall.EADDRINUSE):
		return "in use", false
	case err != nil:
		return "cannot be bound", false
	}
	_ = c.Close()
	return "free", true
}

// checkImages looks for the images that the plan pins. Nothing pulls one.
func (t *tool) checkImages(ctx context.Context, p soak.Plan) (string, bool) {
	var missing []string
	for _, im := range []struct{ name, ref string }{
		{"ffmpeg", p.Images.FFmpeg},
		{"mediamtx", p.Images.MediaMTX},
		{"playwright", p.Images.Playwright},
	} {
		if _, err := t.exec(ctx, "docker", "image", "inspect", "--format", "{{.Id}}", im.ref); err != nil {
			missing = append(missing, im.name)
		}
	}
	if missing != nil {
		return "docker does not have " + strings.Join(missing, ", "), false
	}
	return "docker has all three", true
}

func (t *tool) checkContainers(ctx context.Context, _ soak.Plan) (string, bool) {
	out, err := t.exec(ctx, "docker", "ps", "--all", "--filter", "name="+containerPrefix, "--format", "{{.Names}}")
	if err != nil {
		return "docker does not answer", false
	}
	n := 0
	for name := range strings.Lines(string(out)) {
		// The filter matches anywhere in a name.
		if strings.HasPrefix(name, containerPrefix) {
			n++
		}
	}
	return fmt.Sprintf("%d of the soak's own left", n), n == 0
}

// checkInstall looks for an installed server where the install guide puts
// one, wherever the plan's own layout is.
func (t *tool) checkInstall(context.Context, soak.Plan) (string, bool) {
	l := soak.InstallLayout()
	var there []string
	for _, part := range []struct{ name, path string }{
		{"the server", "/usr/local/bin/openstreamer"},
		{"the config directory", filepath.Dir(l.ConfigFile)},
		{"the state directory", l.StateDir},
		{"the media directory", l.MediaDir},
	} {
		if _, err := os.Lstat(filepath.Join(t.root, part.path)); !errors.Is(err, os.ErrNotExist) {
			there = append(there, part.name)
		}
	}
	var unknown user.UnknownUserError
	if err := t.lookupUser("openstreamer"); !errors.As(err, &unknown) {
		there = append(there, "the user openstreamer")
	}
	if there != nil {
		return "this host has " + strings.Join(there, ", "), false
	}
	return "none", true
}

func checkUnpacked(_ context.Context, p soak.Plan) (string, bool) {
	if p.ArchiveSHA256 == "" {
		return "none is unpacked: run ossoak release", false
	}
	return "unpacked", true
}

// checkNVENC wants no NVENC session on any GPU when the plan has the NVENC
// ladder.
func (t *tool) checkNVENC(ctx context.Context, p soak.Plan) (string, bool) {
	if !p.NVENC {
		return "not in the plan", true
	}
	out, err := t.exec(ctx, "nvidia-smi", "--query-gpu=encoder.stats.sessionCount", "--format=csv,noheader")
	counts := strings.Fields(string(out))
	if err != nil || len(counts) == 0 {
		return "nvidia-smi does not answer", false
	}
	sessions := 0
	for _, c := range counts {
		n, err := strconv.Atoi(c)
		if err != nil {
			return "nvidia-smi gives no session count", false
		}
		sessions += n
	}
	return fmt.Sprintf("%d sessions open", sessions), sessions == 0
}

// checkTicks wants the unit that the CPU times of /proc are read in.
func (t *tool) checkTicks(ctx context.Context, _ soak.Plan) (string, bool) {
	out, err := t.exec(ctx, "getconf", "CLK_TCK")
	if err != nil || strings.TrimSpace(string(out)) != "100" {
		return "not 100 a second", false
	}
	return "100 a second", true
}

// checkPower wants a host with a battery to be on its charger.
func (t *tool) checkPower(context.Context, soak.Plan) (string, bool) {
	dir := filepath.Join(t.root, "sys/class/power_supply")
	supplies, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "the power supplies cannot be read", false
	}
	battery := false
	for _, s := range supplies {
		read := func(file string) string {
			b, _ := os.ReadFile(filepath.Join(dir, s.Name(), file)) // one it does not have reads as ""
			return strings.TrimSpace(string(b))
		}
		switch {
		case read("type") != "Battery":
			if read("online") == "1" {
				return "on AC", true
			}
		case read("scope") != "Device": // a mouse's battery, say
			battery = true
		}
	}
	if battery {
		return "on battery", false
	}
	return "on AC: the host has no battery", true
}

// checkDisk reads the file systems of the data directory and of the server's
// state, which an install creates later.
func (t *tool) checkDisk(ctx context.Context, data string, p soak.Plan) (string, bool) {
	state := p.Layout.StateDir
	for state != "" && state != filepath.Dir(state) {
		if _, err := os.Stat(state); err == nil {
			break
		}
		state = filepath.Dir(state)
	}
	out, err := t.exec(ctx, "df", "--block-size=1", "--output=avail", "--", data, state)
	lines := strings.Fields(string(out))
	if err != nil || len(lines) != 3 { // a head, then one a directory
		return "df does not answer", false
	}
	least := 0.0
	for i, line := range lines[1:] {
		free, err := strconv.ParseFloat(line, 64)
		if err != nil {
			return "df gives no size", false
		}
		if i == 0 || free < least {
			least = free
		}
	}
	return fmt.Sprintf("%.1f GB free, at least %.0f wanted", least/1e9, minFree/1e9), least >= minFree
}

func (t *tool) checkMemory(context.Context, soak.Plan) (string, bool) {
	b, err := os.ReadFile(filepath.Join(t.root, "proc/meminfo"))
	if err == nil {
		for line := range strings.Lines(string(b)) {
			f := strings.Fields(line)
			if len(f) < 2 || f[0] != "MemAvailable:" {
				continue
			}
			if kib, err := strconv.ParseUint(f[1], 10, 64); err == nil {
				avail := kib << 10
				return fmt.Sprintf("%.1f GiB available, at least %d wanted", float64(avail)/(1<<30), minMemory>>30), avail >= minMemory
			}
		}
	}
	return "the available memory cannot be read", false
}

func (t *tool) checkCPUs(context.Context, soak.Plan) (string, bool) {
	s, err := t.readStat()
	if err != nil {
		return "the CPUs cannot be read", false
	}
	return fmt.Sprintf("%d online, at least %d wanted", s.cpus, minCPUs), s.cpus >= minCPUs
}

// checkLoad reads the host's own load, before the soak adds any.
func (t *tool) checkLoad(ctx context.Context, _ soak.Plan) (string, bool) {
	const unread = "the CPU time cannot be read"
	from, err := t.readStat()
	if err != nil {
		return unread, false
	}
	if err := t.sleep(ctx, busyWindow); err != nil {
		return "interrupted", false
	}
	to, err := t.readStat()
	if err != nil || to.total <= from.total {
		return unread, false
	}
	busy := (to.busy - from.busy) / (to.total - from.total)
	return fmt.Sprintf("%.1f %% of the CPU busy over %.0f s, under %.0f wanted", 100*busy, busyWindow.Seconds(), 100*maxBusy), busy < maxBusy
}

// cpuStat is a reading of /proc/stat, in clock ticks since the boot.
type cpuStat struct {
	busy, total float64
	cpus        int
}

// readStat reads /proc/stat. As in the soak's samples, niced work is not
// busy: it yields to the server.
func (t *tool) readStat() (cpuStat, error) {
	var s cpuStat
	b, err := os.ReadFile(filepath.Join(t.root, "proc/stat"))
	if err != nil {
		return s, cause(err)
	}
	for line := range strings.Lines(string(b)) {
		f := strings.Fields(line)
		if len(f) == 0 || !strings.HasPrefix(f[0], "cpu") {
			continue
		}
		if f[0] != "cpu" {
			s.cpus++
			continue
		}
		// user, nice, system, idle, iowait, irq, softirq, steal; the guests
		// that follow are part of user and nice.
		for i, v := range f[1:min(len(f), 9)] {
			n, err := strconv.ParseFloat(v, 64)
			if err != nil {
				return s, errors.New("not a count of ticks")
			}
			s.total += n
			if i != 1 && i != 3 && i != 4 {
				s.busy += n
			}
		}
	}
	return s, nil
}

// checkServers wants no other server, nor a child of one: a single ladder can
// take a quarter of the host and still leave it under maxBusy.
func (t *tool) checkServers(context.Context, soak.Plan) (string, bool) {
	comms, err := filepath.Glob(filepath.Join(t.root, "proc/[0-9]*/comm"))
	if err != nil || len(comms) == 0 {
		return "the processes cannot be read", false
	}
	n := 0
	for _, name := range comms {
		b, err := os.ReadFile(name)
		if err != nil {
			continue // it has ended
		}
		switch strings.TrimSpace(string(b)) {
		case "openstreamer", "ostranscoder":
			n++
		}
	}
	return fmt.Sprintf("%d processes of openstreamer or ostranscoder", n), n == 0
}

// checkUnits wants no user unit that would start another server at the next
// login or boot.
func (t *tool) checkUnits(ctx context.Context, _ soak.Plan) (string, bool) {
	out, err := t.exec(ctx, "systemctl", "--user", "list-unit-files", "openstreamer*", "--no-legend")
	// With no match it exits 1 and prints nothing at all.
	var exit *exec.ExitError
	none := errors.As(err, &exit) && exit.ExitCode() == 1 && len(out)+len(exit.Stderr) == 0
	if err != nil && !none {
		return "systemctl does not answer", false
	}
	n := 0
	for line := range strings.Lines(string(out)) {
		if strings.TrimSpace(line) != "" {
			n++
		}
	}
	return fmt.Sprintf("%d unit files named openstreamer*", n), n == 0
}
