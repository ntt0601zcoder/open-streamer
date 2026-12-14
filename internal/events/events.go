package events

import (
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// Version is the version of the event JSON (R-W4). Within a version,
// fields and events are only added.
const Version = 1

// Type is an event's name, family.event (stream.started).
type Type string

// Event is one event as it is encoded: a JSON object whose data is always
// an object, {} for an event without data.
type Event struct {
	Version int       `json:"version"`
	ID      string    `json:"id"`
	Seq     uint64    `json:"seq"`
	Server  string    `json:"server,omitempty"`
	Type    Type      `json:"type"`
	Time    time.Time `json:"time"`
	Stream  string    `json:"stream,omitempty"`
	Data    any       `json:"data"`
}

// Kind is a declared event whose data is a T. It is made only by Declare.
type Kind[T any] struct {
	name Type
	idx  int
}

// Info is one declared event type and its help.
type Info struct {
	Type Type
	Help string
}

type entry struct {
	typ   Type
	help  string
	data  reflect.Type
	optIn bool
}

var nameRE = regexp.MustCompile(`^[a-z]+(_[a-z]+)*\.[a-z]+(_[a-z]+)*$`)

// registry holds every declared event, in declaration order; a Kind holds
// its index. It is written at init only.
var (
	regMu    sync.RWMutex
	registry []entry
	byType   = map[Type]int{}
	families = map[string]int{}
	optIns   = map[string]bool{} // the families declared with DeclareOptIn
)

// Declare registers an event: its name, its help and its data type. It
// is called at init, in a package-level var. It panics when the name does
// not match ^[a-z]+(_[a-z]+)*\.[a-z]+(_[a-z]+)*$, is already declared, or T
// is not a struct type, or its family was declared with DeclareOptIn; the
// registry is then left as it was.
func Declare[T any](name Type, help string) Kind[T] {
	return declare[T](name, help, false)
}

// DeclareOptIn is Declare for a kind of an opt-in family: the pattern "*"
// does not match it, only its own type and "<family>.*" do. Every kind of a
// family is declared the same way, or Declare panics.
func DeclareOptIn[T any](name Type, help string) Kind[T] {
	return declare[T](name, help, true)
}

// declare is Declare and DeclareOptIn.
func declare[T any](name Type, help string, optIn bool) Kind[T] {
	data := reflect.TypeFor[T]()
	if !nameRE.MatchString(string(name)) {
		panic(fmt.Sprintf("events: declare: invalid name %q", name))
	}
	if data.Kind() != reflect.Struct {
		panic(fmt.Sprintf("events: declare %s: data type %s is not a struct", name, data))
	}
	regMu.Lock()
	defer regMu.Unlock()
	if _, dup := byType[name]; dup {
		panic(fmt.Sprintf("events: declare: %s is declared twice", name))
	}
	f := family(name)
	if families[f] > 0 && optIns[f] != optIn {
		panic(fmt.Sprintf("events: declare: %s is opt-in unlike the rest of its family, or the reverse", name))
	}
	idx := len(registry)
	registry = append(registry, entry{typ: name, help: help, data: data, optIn: optIn})
	byType[name] = idx
	families[f]++
	optIns[f] = optIn
	return Kind[T]{name: name, idx: idx}
}

// family is the part of t before its dot.
func family(t Type) string {
	f, _, _ := strings.Cut(string(t), ".")
	return f
}

// Type returns the kind's name.
func (k Kind[T]) Type() Type { return k.name }

// Publish puts an event of this kind on b for stream ("" for a
// server-wide event). A nil b does nothing; a zero Kind (not made by
// Declare) is counted dropped. It never waits on a consumer (R-W2): when
// the bus's queue is full the event is dropped and counted.
//
// The bus's goroutine encodes data after Publish returns. Publish copies
// the slices of the data structs (and makes a nil one empty), so the
// caller may reuse its slices; data must hold nothing else the caller
// changes afterwards.
func (k Kind[T]) Publish(b *Bus, stream string, data T) {
	if b == nil {
		return
	}
	if k.name == "" {
		b.dropped.Add(1)
		return
	}
	b.publish(k.idx, k.name, stream, own(data))
}

// Detached returns an event of this kind outside the sequence: seq 0 and
// the ID <boot>-t<n>. It is not queued; it counts as published for its
// type (webhook.test, R-W4). A stream that is not a valid name is left
// out of the envelope. A nil b gives an event with no ID and no server. A
// zero Kind gives the zero Event and is counted dropped. Its data is
// copied as Publish's is.
func (k Kind[T]) Detached(b *Bus, stream string, data T) Event {
	if k.name == "" {
		if b != nil {
			b.dropped.Add(1)
		}
		return Event{}
	}
	if b == nil {
		return Event{Version: Version, Type: k.name, Time: time.Now().UTC(), Stream: validStream(stream), Data: own(data)}
	}
	return b.detached(k.idx, k.name, stream, own(data))
}

// owner is a data struct that holds a slice: owned returns a copy that
// shares no memory with it, a nil slice made empty so it encodes as [].
type owner interface{ owned() any }

// own returns data as the event holds it: its owned copy when it has one.
func own[T any](data T) any {
	if o, ok := any(data).(owner); ok {
		return o.owned()
	}
	return data
}

// cloneStrings is a copy of s, empty and not nil when s is nil.
func cloneStrings(s []string) []string {
	return append(make([]string, 0, len(s)), s...)
}

// Types returns every declared event type, sorted by type.
func Types() []Info {
	regMu.RLock()
	out := make([]Info, 0, len(registry))
	for _, e := range registry {
		out = append(out, Info{Type: e.typ, Help: e.help})
	}
	regMu.RUnlock()
	slices.SortFunc(out, func(a, b Info) int { return strings.Compare(string(a.Type), string(b.Type)) })
	return out
}

// Known reports whether t is a declared event type.
func Known(t Type) bool {
	regMu.RLock()
	defer regMu.RUnlock()
	_, ok := byType[t]
	return ok
}

// ValidPattern reports whether p is a filter pattern: a declared type,
// "<family>.*" with a family of a declared type, or "*".
func ValidPattern(p string) bool {
	if p == "*" {
		return true
	}
	if f, ok := strings.CutSuffix(p, ".*"); ok {
		regMu.RLock()
		defer regMu.RUnlock()
		return families[f] > 0
	}
	return Known(Type(p))
}

// OptIn reports whether t was declared with DeclareOptIn.
func OptIn(t Type) bool {
	regMu.RLock()
	defer regMu.RUnlock()
	idx, ok := byType[t]
	return ok && registry[idx].optIn
}

// Match reports whether t matches pattern, which ValidPattern accepted.
// "*" matches every type that is not OptIn.
func Match(pattern string, t Type) bool {
	if pattern == "*" {
		return !OptIn(t)
	}
	if f, ok := strings.CutSuffix(pattern, ".*"); ok {
		return family(t) == f
	}
	return pattern == string(t)
}

// Encode returns the JSON of ev, with its time in UTC.
func Encode(ev Event) ([]byte, error) {
	ev.Time = ev.Time.UTC()
	b, err := json.Marshal(ev)
	if err != nil {
		return nil, fmt.Errorf("events: encode %s: %w", ev.Type, err)
	}
	return b, nil
}

// registered returns the number of declared events.
func registered() int {
	regMu.RLock()
	defer regMu.RUnlock()
	return len(registry)
}
