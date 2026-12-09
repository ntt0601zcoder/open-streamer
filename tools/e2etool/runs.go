package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// RunsOptions are the cover profiles and test2json streams of the base and
// head runs, in pairs.
type RunsOptions struct {
	Base, Head, BaseJSON, HeadJSON []string
}

// profileData is one cover profile: block → covered, and its statements.
type profileData struct {
	covered map[string]bool
	stmts   map[string]int
}

// Runs compares coverage and time: every block covered in every base run
// (stable) must be covered in some head run, and the fastest head run may
// take at most 1.10 times the slowest base run.
func Runs(o RunsOptions, w io.Writer) (bool, error) {
	if len(o.Base) == 0 || len(o.Head) == 0 || len(o.BaseJSON) == 0 || len(o.HeadJSON) == 0 {
		return false, fmt.Errorf("runs: need base and head profiles and JSON streams")
	}
	if len(o.Base) != len(o.BaseJSON) || len(o.Head) != len(o.HeadJSON) {
		return false, fmt.Errorf("runs: each run needs one profile and one JSON stream: base %d and %d, head %d and %d",
			len(o.Base), len(o.BaseJSON), len(o.Head), len(o.HeadJSON))
	}
	load := func(paths []string) ([]*profileData, error) {
		var out []*profileData
		for _, p := range paths {
			d, err := readProfile(p)
			if err != nil {
				return nil, err
			}
			fmt.Fprintf(w, "coverage %s: %s\n", filepath.Base(p), percent(d))
			out = append(out, d)
		}
		return out, nil
	}
	base, err := load(o.Base)
	if err != nil {
		return false, err
	}
	head, err := load(o.Head)
	if err != nil {
		return false, err
	}
	// Every run covers the same blocks of the same code (one -coverpkg).
	all := append(append([]*profileData{}, base...), head...)
	names := append(append([]string{}, o.Base...), o.Head...)
	for i, p := range all {
		if len(p.stmts) == 0 {
			return false, fmt.Errorf("runs: %s: no blocks", filepath.Base(names[i]))
		}
		if !sameBlocks(p, all[0]) {
			return false, fmt.Errorf("runs: %s and %s list different blocks", filepath.Base(names[0]), filepath.Base(names[i]))
		}
	}
	ok := true
	var lost []string
	for b := range base[0].covered {
		stable := true
		for _, p := range base {
			stable = stable && p.covered[b]
		}
		if !stable {
			continue
		}
		in := false
		for _, p := range head {
			in = in || p.covered[b]
		}
		if !in {
			lost = append(lost, b)
		}
	}
	sort.Strings(lost)
	for _, b := range lost {
		fmt.Fprintf(w, "lost block: %s\n", b)
	}
	if len(lost) > 0 {
		ok = false
		fmt.Fprintf(w, "coverage: %d stable blocks lost\n", len(lost))
	} else {
		fmt.Fprintln(w, "coverage: no stable block lost")
	}

	elapsed := func(paths []string) ([]float64, error) {
		var out []float64
		for _, p := range paths {
			e, fails, err := readJSON(p)
			if err != nil {
				return nil, err
			}
			fmt.Fprintf(w, "elapsed %s: %gs\n", filepath.Base(p), e)
			for _, f := range fails {
				fmt.Fprintf(w, "failed in %s: %s\n", filepath.Base(p), f)
			}
			out = append(out, e)
		}
		return out, nil
	}
	be, err := elapsed(o.BaseJSON)
	if err != nil {
		return false, err
	}
	he, err := elapsed(o.HeadJSON)
	if err != nil {
		return false, err
	}
	maxBase, minHead := be[0], he[0]
	for _, e := range be {
		maxBase = max(maxBase, e)
	}
	for _, e := range he {
		minHead = min(minHead, e)
	}
	if minHead > 1.10*maxBase+1e-9 {
		ok = false
		fmt.Fprintf(w, "time: head %gs > 1.10 × base %gs\n", minHead, maxBase)
	} else {
		fmt.Fprintf(w, "time: head %gs ≤ 1.10 × base %gs\n", minHead, maxBase)
	}
	if ok {
		fmt.Fprintln(w, "runs: ok")
	} else {
		fmt.Fprintln(w, "runs: failed")
	}
	return ok, nil
}

func percent(d *profileData) string {
	all, cov := 0, 0
	for b, n := range d.stmts {
		all += n
		if d.covered[b] {
			cov += n
		}
	}
	if all == 0 {
		return "0 statements"
	}
	return fmt.Sprintf("%.1f%% of %d statements", 100*float64(cov)/float64(all), all)
}

// readProfile reads a cover profile; a block is covered when any of its
// lines counts more than zero.
func readProfile(path string) (*profileData, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("runs: %w", pathless(err))
	}
	defer f.Close()
	d := &profileData{covered: map[string]bool{}, stmts: map[string]int{}}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for n := 1; sc.Scan(); n++ {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "mode:") {
			continue
		}
		fs := strings.Fields(line)
		if len(fs) != 3 {
			return nil, fmt.Errorf("runs: %s: line %d: not a profile line", filepath.Base(path), n)
		}
		stmts, err1 := strconv.Atoi(fs[1])
		count, err2 := strconv.Atoi(fs[2])
		if err1 != nil || err2 != nil {
			return nil, fmt.Errorf("runs: %s: line %d: not a profile line", filepath.Base(path), n)
		}
		d.stmts[fs[0]] = stmts
		if count > 0 {
			d.covered[fs[0]] = true
		} else if _, ok := d.covered[fs[0]]; !ok {
			d.covered[fs[0]] = false
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("runs: %s: %w", filepath.Base(path), err)
	}
	return d, nil
}

// readJSON returns the e2e package's elapsed time from a test2json stream
// and the tests that failed in it.
func readJSON(path string) (float64, []string, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, nil, fmt.Errorf("runs: %w", pathless(err))
	}
	defer f.Close()
	var elapsed float64
	found := false
	var fails []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 16<<20), 16<<20)
	for sc.Scan() {
		var ev struct {
			Action, Package, Test string
			Elapsed               float64
		}
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			continue // a line go test printed outside the stream
		}
		if !strings.HasSuffix(ev.Package, "/internal/e2e") {
			continue
		}
		switch {
		case ev.Action == "fail" && ev.Test != "":
			fails = append(fails, ev.Test)
		case (ev.Action == "pass" || ev.Action == "fail") && ev.Test == "":
			elapsed, found = ev.Elapsed, true
		}
	}
	if err := sc.Err(); err != nil {
		return 0, nil, fmt.Errorf("runs: %s: %w", filepath.Base(path), err)
	}
	if !found {
		return 0, nil, fmt.Errorf("runs: %s: no pass or fail of the e2e package", filepath.Base(path))
	}
	return elapsed, fails, nil
}

func sameBlocks(a, b *profileData) bool {
	if len(a.stmts) != len(b.stmts) {
		return false
	}
	for k := range a.stmts {
		if _, ok := b.stmts[k]; !ok {
			return false
		}
	}
	return true
}
