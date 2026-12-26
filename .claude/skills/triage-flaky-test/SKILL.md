---
name: triage-flaky-test
description: Use when a test of this repository is flaky, fails now and then, fails only in CI or on a slow machine, or fails on a pull request that did not touch it, and before changing such a test or its timeouts.
---

# Triage a flaky test

Finding what the test ran into is half of the work. The other half is to decide whose fault that is, and here it has often been decided wrongly: a test was adjusted around a fault that viewers and publishers met too.

## Whose fault is it?

Once you know the cause, and before you edit anything, answer one question in writing:

**Could a real viewer, publisher or operator do what the test did, and get the same bad result?**

| Answer | Fault | What to do |
|---|---|---|
| Yes | The server's | Fix the server, and keep the test as it is: it found the fault. Add a fast test beside the code you change. |
| No: only the test's own clock, helper, order or port made it fail | The test's | Fix the test, as below. |

These do not turn a yes into a no:

- The behaviour is deliberate: a constant, a comment or a test of its own holds it. That says somebody chose it, not that it is right for what the test did.
- Other tests already work around it. They met the same fault.
- Users would meet it rarely, or only on a loaded machine.
- The pull request must be merged today. A failing job can be run again; a fault that a test hides stays.

If the right value or behaviour on the server is the owner's to choose, make the smallest change that lets through what the test did, and say what you chose and what else it affects. If you cannot change the server safely, leave the test failing and ask.

A server change also changes its docs page and `docs/releases/unreleased.md`.

## Fixing a test

A test must wait for the state it asserts, not for time to pass. "Nothing happened for 200 ms" does not prove that something has stopped, and 500 ms does not prove it either: the machine only has to be slower.

- Wait for a counter, an event or a value that can only hold once the state is reached.
- To prove that something is blocked or idle, run it in a `testing/synctest` bubble, over `net.Pipe` in place of a socket: `synctest.Wait` returns when every goroutine is blocked, however slow the machine is.
- A deadline stays only as the limit after which the test fails.

## The report

Begin with whose fault it was, and the answer to the question above. Then: the cause, with its evidence; the failures out of runs before and after, under the same load; what you changed; what you did not run.
