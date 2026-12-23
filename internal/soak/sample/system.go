package sample

import (
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// runProgram runs a program and returns its standard output.
func runProgram(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = time.Second // for what holds its output open after it was killed
	return cmd.Output()
}

// run runs a program within the time of one read.
func (s *Sampler) run(ctx context.Context, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, s.o.Timeout)
	defer cancel()
	out, err := s.o.Exec(ctx, name, args...)
	if err == nil {
		return out, nil
	}
	if ctx.Err() != nil { // the error only says that it was killed
		err = ctx.Err()
	}
	return nil, fmt.Errorf("sample: run a program: %w", failed(err))
}

// serverPID is the server's PID, and how often systemd restarted it. A unit
// that is down has no PID, which is an error.
func (s *Sampler) serverPID(ctx context.Context) (pid, restarts int, err error) {
	if s.o.Unit == "" {
		if s.o.PID == nil {
			return 0, 0, failOther
		}
		ctx, cancel := context.WithTimeout(ctx, s.o.Timeout)
		defer cancel()
		pid, err = s.o.PID(ctx)
		return pid, 0, err
	}
	var args []string
	if s.o.UserUnit {
		args = append(args, "--user")
	}
	out, err := s.run(ctx, "systemctl", append(args, "show", s.o.Unit, "-p", "MainPID", "-p", "NRestarts")...)
	if err != nil {
		return 0, 0, err
	}
	found := 0
	for line := range strings.Lines(string(out)) {
		key, value, _ := strings.Cut(strings.TrimSpace(line), "=")
		n, err := strconv.Atoi(value)
		if err != nil {
			continue
		}
		switch key {
		case "MainPID":
			pid = n
			found++
		case "NRestarts":
			restarts = n
			found++
		}
	}
	if found != 2 {
		return 0, 0, failParse
	}
	return pid, restarts, nil
}

// ntp is 1 for a synchronised clock, 0 for one that is not, and -1 when that
// cannot be read.
func (s *Sampler) ntp(ctx context.Context) int {
	out, err := s.run(ctx, "timedatectl", "show", "-p", "NTPSynchronized", "--value")
	if err != nil {
		return -1
	}
	switch strings.TrimSpace(string(out)) {
	case "yes":
		return 1
	case "no":
		return 0
	}
	return -1
}

// nvencSessions is how many encoder sessions the GPUs hold, and -1 when that
// cannot be read.
func (s *Sampler) nvencSessions(ctx context.Context) int {
	out, err := s.run(ctx, "nvidia-smi", "--query-gpu=encoder.stats.sessionCount", "--format=csv,noheader")
	counts := strings.Fields(string(out))
	if err != nil || len(counts) == 0 {
		return -1
	}
	sum := 0
	for _, c := range counts {
		n, err := strconv.Atoi(c)
		if err != nil {
			return -1
		}
		sum += n
	}
	return sum
}
