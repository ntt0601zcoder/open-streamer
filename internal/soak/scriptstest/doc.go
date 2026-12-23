// Package scriptstest runs the tests of the soak's root scripts,
// scripts/soak/*.test.sh, under go test. It has no code of its own, and
// stands apart from package soak because the scripts' tests take seconds and
// only a change of the scripts, or of the docs' pages they follow, asks for
// them.
package scriptstest
