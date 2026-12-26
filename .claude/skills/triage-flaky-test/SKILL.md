---
name: triage-flaky-test
description: Use when a test is flaky, fails only in CI or on a slow machine, or fails on a pull request that did not touch it, and before changing such a test or its timeouts.
---

# Triage a flaky test

Finding the cause is half of the work. The other half is whose fault it is, and that has been decided wrongly here: a test was adjusted around a fault that viewers met too.

## Whose fault is it?

Once you know the cause, and before you edit anything, answer in writing:

**Could a real viewer, publisher or operator do what the test did, and get the same bad result?**

| Answer | Fault | What to do |
|---|---|---|
| Yes, and nothing told them to expect it | The server's | Fix or propose, as below. Keep the test as it is: it found the fault. |
| Yes, but the protocol or a documented setting says so | The test's: it expects more than anyone was promised | Have the test ask for what it needs. |
| No: only the test's own clock, helper, order or port did it | The test's | Fix the test, as below. |
| The peer program did it, such as one version of ffmpeg | The peer's | Work around it in the test, and name the version and the fault there. |

These do not make it the test's fault:

- The behaviour is deliberate: a constant, a code comment or a test holds it. That does not make it right for what the test did.
- Other tests already work around it. They met the same fault.
- Users would meet it rarely.
- The pull request must be merged today.

## When it is the server's

**A limit, a timeout or a default is the owner's to choose**, because it protects the server or its users. Change neither it nor the test. Leave the test failing, and report the evidence, the value you propose and what that value lets in.

Fix any other fault, with a fast test beside the code and a line in `docs/releases/unreleased.md`.

## When it is the test's

A test waits for the state it asserts, not for time to pass. "Nothing happened for 200 ms" does not prove that something has stopped, and 500 ms does not either: the machine only has to be slower.

- Wait for a counter, an event or a value that holds only once the state is reached.
- To prove that something is blocked or idle, run it in a `testing/synctest` bubble, over `net.Pipe` in place of a socket: `synctest.Wait` returns when every goroutine is blocked.
- A deadline stays only as the limit after which the test fails.

## The report

Begin with whose fault it was, the answer to the question, and what the owner must decide. Then the cause with its evidence, the failures out of runs before and after under the same load, what you changed, and what you did not run.
