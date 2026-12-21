package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"strconv"
	"strings"
)

// profileMode is the first line of every profile: go test -race counts
// atomically, so the counts of two profiles can be added.
const profileMode = "mode: atomic\n"

// blockRE is a line of a coverage profile: a block (file and position), its
// number of statements and how often it ran.
var blockRE = regexp.MustCompile(`^(\S.*:\d+\.\d+,\d+\.\d+) (\d+) (\d+)\n$`)

// profile is the sum of coverage profiles, block by block.
type profile struct {
	order  []string // the blocks, in the order they were first read
	blocks map[string]blockCount
}

// blockCount is a block's number of statements and how often it ran.
type blockCount struct{ statements, count int64 }

func newProfile() *profile { return &profile{blocks: map[string]blockCount{}} }

// add adds the counts of one profile. A package that several shards test is
// in each of their profiles, with the same blocks. A profile may hold no
// block, as that of a package without statements does.
func (p *profile) add(r io.Reader) error {
	br := bufio.NewReader(r)
	for n := 1; ; n++ {
		line, err := br.ReadString('\n')
		switch {
		case err != nil && !errors.Is(err, io.EOF):
			return err
		case n == 1:
			if line != profileMode {
				return fmt.Errorf("line 1 is not %q", strings.TrimSpace(profileMode))
			}
			continue
		case err != nil && line == "":
			return nil
		}
		// A last line without its newline was cut short, so it does not match.
		m := blockRE.FindStringSubmatch(line)
		if m == nil {
			return fmt.Errorf("line %d is not a block's coverage", n)
		}
		statements, err1 := strconv.ParseInt(m[2], 10, 64)
		count, err2 := strconv.ParseInt(m[3], 10, 64)
		if err1 != nil || err2 != nil {
			return fmt.Errorf("line %d holds a number that is too large", n)
		}
		sum, ok := p.blocks[m[1]]
		switch {
		case !ok:
			p.order = append(p.order, m[1])
			sum.statements = statements
		case sum.statements != statements:
			return fmt.Errorf("line %d gives a block %d statements, and another line %d: the profiles are not of one commit", n, statements, sum.statements)
		case sum.count > math.MaxInt64-count:
			return fmt.Errorf("line %d takes a block's count past what go tool cover reads", n)
		}
		sum.count += count
		p.blocks[m[1]] = sum
	}
}

// write writes the sum as one profile. A sum without a block is an error.
func (p *profile) write(w io.Writer) error {
	if len(p.order) == 0 {
		return errors.New("the profiles hold no block")
	}
	bw := bufio.NewWriter(w)
	_, _ = bw.WriteString(profileMode)
	for _, b := range p.order {
		c := p.blocks[b]
		_, _ = fmt.Fprintf(bw, "%s %d %d\n", b, c.statements, c.count)
	}
	return bw.Flush() // the first error of any write
}
