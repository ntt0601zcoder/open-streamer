package sample

import (
	"path/filepath"
	"strconv"
	"strings"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

// host reads the boot ID and the host. What cannot be read stays zero, and
// the first such file gives the error.
func (s *Sampler) host() (string, soak.Host, error) {
	var h soak.Host
	var first error
	read := func(name string, parse func(text string) bool) {
		b, err := readFile(filepath.Join(s.o.Proc, filepath.FromSlash(name)))
		if err == nil && !parse(string(b)) {
			err = failParse
		}
		if err != nil && first == nil {
			first = err
		}
	}
	boot := ""
	read("sys/kernel/random/boot_id", func(text string) bool {
		if len(text) < 8 {
			return false
		}
		boot = text[:8]
		return true
	})
	read("stat", func(text string) bool {
		now, ok := parseCPU(text)
		if !ok {
			return false
		}
		h.CPUBusy = now.busySince(s.last)
		s.last = now
		return true
	})
	read("meminfo", func(text string) bool {
		_, rest, ok := strings.Cut("\n"+text, "\nMemAvailable:")
		if !ok {
			return false
		}
		line, _, _ := strings.Cut(rest, "\n")
		avail, err := kib(line)
		if err != nil {
			return false
		}
		h.MemAvail = avail
		return true
	})
	read("loadavg", func(text string) bool {
		one, _, _ := strings.Cut(text, " ")
		load, err := strconv.ParseFloat(one, 64)
		if err != nil {
			return false
		}
		h.Load1 = load
		return true
	})
	h.Pressure = s.pressure()
	h.OnAC = s.onAC()
	return boot, h, first
}

// cpuTimes are the ticks of all the CPUs since the boot.
type cpuTimes struct{ busy, total float64 }

// busySince is the busy share of the time from one reading to the next, and
// 0 without one before.
func (c cpuTimes) busySince(last cpuTimes) float64 {
	if last.total == 0 || c.total <= last.total {
		return 0
	}
	return min(1, max(0, (c.busy-last.busy)/(c.total-last.total)))
}

// parseCPU reads the first line of /proc/stat. Niced work is not busy: it
// yields to the server.
func parseCPU(text string) (cpuTimes, bool) {
	line, _, _ := strings.Cut(text, "\n")
	f := strings.Fields(line)
	if len(f) < 9 || f[0] != "cpu" {
		return cpuTimes{}, false
	}
	var c cpuTimes
	// user, nice, system, idle, iowait, irq, softirq, steal. The guests that
	// follow are part of user and nice.
	for i, v := range f[1:9] {
		n, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return cpuTimes{}, false
		}
		c.total += n
		if i != 1 && i != 3 && i != 4 {
			c.busy += n
		}
	}
	return c, true
}

// pressure is the share of the last ten seconds in which some task waited
// for a CPU, in percent, and -1 for a kernel that does not tell.
func (s *Sampler) pressure() float64 {
	b, err := readFile(filepath.Join(s.o.Proc, "pressure", "cpu"))
	if err != nil {
		return -1
	}
	_, rest, _ := strings.Cut(string(b), "some avg10=")
	value, _, _ := strings.Cut(rest, " ")
	v, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return -1
	}
	return v
}

// onAC reports whether the host has mains power: a supply that is online, or
// no battery of its own.
func (s *Sampler) onAC() bool {
	dir := filepath.Join(s.o.Sys, "class", "power_supply")
	supplies, _ := listDir(dir) // a host without the directory has none
	battery := false
	for _, name := range supplies {
		read := func(file string) string {
			b, _ := readFile(filepath.Join(dir, name, file)) // "" for one it does not have
			return strings.TrimSpace(string(b))
		}
		switch {
		case read("type") != "Battery":
			if read("online") == "1" {
				return true
			}
		case read("scope") != "Device": // a mouse's, say
			battery = true
		}
	}
	return !battery
}
