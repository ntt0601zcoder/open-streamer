// Package soak holds the soak of the server as data, and the judge of a
// run: the rows that run, the bounds they are held to, its two runs, the plan of one
// soak, the timetable, the records of its ledger, the guard that keeps
// secrets out of them, and the machines that turn the records into
// findings, a clock and a verdict.
//
// The subpackages make the records: sample reads the server and the host,
// player plays the outputs, load runs the sources, and control drives a
// run. cmd/ossoak is the tool. The page docs/contribute/soak-plan.md says
// what the soak does; a docs test holds its tables to this package.
package soak
