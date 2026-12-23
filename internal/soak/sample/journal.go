package sample

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
)

// The cursor files, one for each reader of a journal.
const (
	sizeCursor     = "journal.cursor"
	scanCursor     = "scan.cursor"
	toolScanCursor = "tool-scan.cursor"
)

// fromUnit is the transport of what a unit's processes wrote. No filter on
// their name stands beside it: journald leaves that out of the last lines of
// a process that ended at once.
const fromUnit = "stdout"

// journalBatch is the most entries that one read of a journal asks for.
// journalctl writes its cursor when it ends, so a read killed at its Timeout
// would find the same entries, and more, at every later try. This many take a
// small part of the Timeout.
const journalBatch = 10000

// suppressed is what journald says of a unit that wrote more than it lets
// through.
var suppressed = regexp.MustCompile(`^Suppressed ([0-9]+) messages from `)

// journalEntry is what the soak reads of an entry. The rest of one holds
// command lines and paths by design.
type journalEntry struct {
	transport string // fromUnit, or another
	message   []byte
}

// journal reads the next entries of a unit, the oldest first, since the last
// read with the same cursor file, which journalctl keeps, or without one from
// Since on: a journal outlives the data directory, and may hold another run's
// entries under the same unit's name. more is true when there may be others
// after them. When one that the unit wrote cannot be read it returns the
// others with an error, since the cursor is past them all.
func (s *Sampler) journal(ctx context.Context, user bool, unit, cursor string) (entries []journalEntry, more bool, err error) {
	var args []string
	if user {
		args = append(args, "--user")
	}
	// Without --all a long message is null, and without --quiet a hint may
	// stand in place of the entries. The plus sign asks for the oldest.
	args = append(args, "-u", unit, "-o", "json", "--output-fields=MESSAGE,_TRANSPORT", "-n", "+"+strconv.Itoa(journalBatch),
		"--all", "--quiet", "--no-pager")
	// journalctl refuses --since beside --cursor-file, so a first read keeps
	// its cursor itself.
	file := filepath.Join(s.o.StateDir, cursor)
	_, err = os.Stat(file)
	first := errors.Is(err, fs.ErrNotExist) && !s.o.Since.IsZero()
	if first {
		args = append(args, "--since=@"+strconv.FormatInt(s.o.Since.Unix(), 10))
	} else {
		args = append(args, "--cursor-file", file)
	}
	out, err := s.run(ctx, "journalctl", args...)
	if err != nil {
		return nil, false, err
	}
	lines, last := 0, ""
	for line := range bytes.Lines(out) {
		lines++
		var e struct {
			Transport string          `json:"_TRANSPORT"`
			Message   json.RawMessage `json:"MESSAGE"`
			Cursor    string          `json:"__CURSOR"`
		}
		if json.Unmarshal(line, &e) == nil {
			last = e.Cursor
			text, ok := journalText(e.Message)
			if ok {
				entries = append(entries, journalEntry{e.Transport, text})
			}
			if ok || e.Transport != fromUnit {
				continue
			}
		}
		err = failParse
	}
	if first && lines > 0 && last == "" { // each later read would count these again
		return nil, false, fmt.Errorf("sample: read the journal: %w", failParse)
	}
	if first && last != "" {
		if err := keepCursor(file, last); err != nil { // the next read would give the same entries
			return nil, false, fmt.Errorf("sample: keep the journal's cursor: %w", failed(err))
		}
	}
	if err != nil {
		err = fmt.Errorf("sample: read the journal: %w", err)
	}
	return entries, lines >= journalBatch, err
}

// keepCursor writes a cursor file as journalctl does: whole, or not at all.
func keepCursor(file, cursor string) error {
	if err := os.WriteFile(file+".tmp", []byte(cursor+"\n"), 0o600); err != nil {
		return err
	}
	return os.Rename(file+".tmp", file)
}

// journalText is the bytes of a field: a string, an array of byte values
// when it is no text, or an array of strings when the entry has the field
// more than once.
func journalText(raw json.RawMessage) ([]byte, bool) {
	var text *string
	if json.Unmarshal(raw, &text) == nil && text != nil {
		return []byte(*text), true
	}
	var values []uint16 // json reads a []uint8 as base64
	if json.Unmarshal(raw, &values) == nil && values != nil {
		out := make([]byte, 0, len(values))
		for _, v := range values {
			out = append(out, byte(v))
		}
		return out, true
	}
	var texts []string
	if json.Unmarshal(raw, &texts) == nil && texts != nil {
		var out []byte
		for i, t := range texts {
			if i > 0 {
				out = append(out, '\n')
			}
			out = append(out, t...)
		}
		return out, true
	}
	return nil, false
}

// journalSize is how much the server wrote to its journal since the last
// heartbeat, and how many messages journald suppressed. Of a backlog it
// counts one batch, and the next heartbeats count the rest.
func (s *Sampler) journalSize(ctx context.Context) (size, dropped int64, category string) {
	entries, _, err := s.journal(ctx, s.o.UserUnit, s.o.Unit, sizeCursor)
	for _, e := range entries {
		if e.transport == fromUnit {
			size += int64(len(e.message))
		} else if m := suppressed.FindSubmatch(e.message); m != nil {
			if n, err := strconv.ParseInt(string(m[1]), 10, 64); err == nil {
				dropped += n
			}
		}
	}
	return size, dropped, Category(err)
}
