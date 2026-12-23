package soak

import (
	"errors"
	"fmt"
)

// Severity is how bad a finding is. A greater value is worse.
type Severity uint8

// The severities. S1 and S2 stop the clock; S3 does not.
const (
	SeverityNone Severity = iota
	S3
	S2
	S1
)

// severityNames are the severities' texts, by value.
var severityNames = [...]string{SeverityNone: "none", S3: "S3", S2: "S2", S1: "S1"}

// String returns "none", "S3", "S2" or "S1".
func (s Severity) String() string {
	if int(s) < len(severityNames) {
		return severityNames[s]
	}
	return fmt.Sprintf("Severity(%d)", uint8(s))
}

// MarshalText writes the severity as String does, and refuses a value that
// is none of the four.
func (s Severity) MarshalText() ([]byte, error) {
	if int(s) >= len(severityNames) {
		return nil, fmt.Errorf("soak: unknown severity %d", uint8(s))
	}
	return []byte(severityNames[s]), nil
}

// UnmarshalText reads what MarshalText writes.
func (s *Severity) UnmarshalText(b []byte) error {
	v, err := ParseSeverity(string(b))
	if err != nil {
		return err
	}
	*s = v
	return nil
}

// ParseSeverity reads "none", "S3", "S2" or "S1". Its error does not quote s.
func ParseSeverity(s string) (Severity, error) {
	for i, name := range severityNames {
		if s == name {
			return Severity(i), nil
		}
	}
	return SeverityNone, errors.New("soak: a severity is one of none, S3, S2 and S1")
}
