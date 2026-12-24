package conventional

// Which tests in this package run in parallel. The package's tests took 15 to
// 25 minutes under -race on CI, one at a time, against go test's 25-minute
// per-package alarm, which one run on PR #1590 reached. A test that only feeds
// IQ to a detector or meter and checks what it says calls t.Parallel(). Go
// starts the parallel tests after every sequential test has finished, so they
// share the CPU only with each other. A test that runs a Scanner, reads the
// wall clock (time.Now, time.Sleep, a context deadline) or calls a helper that
// does stays sequential: the scan window's timers are wall-clock, and such a
// test running beside a dozen DSP loops measures the machine, not the code
// (the scan-window flake fixed in PR #1488).
