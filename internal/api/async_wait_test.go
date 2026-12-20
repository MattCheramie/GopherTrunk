package api

import "time"

// asyncWait is how long a test waits for work done on another goroutine: the
// call log writing the rows a test reads back, or a server's listener coming
// up. These waits were 2 s, and under the full `make vet test` run (every
// package at once, with -race) that is not always enough:
// TestCallAudioEndpointServesRelativeRecordingPath failed with "call row with
// HasRecording never appeared" and nothing wrong behind it. Every wait ends as
// soon as what it waits for is there, so a long limit costs a passing test
// nothing.
const asyncWait = 30 * time.Second
