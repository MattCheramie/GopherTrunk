package voice

import "testing"

// TestRecorderSkipEncryptedKeepsClearAudioRecordedAfterADroppedOver: with
// skip_encrypted, a clear update that reaches the dormant session parked
// while the call was encrypted opens a new file on the next frame. That
// file's audio is clear from its first frame, so it must be kept when the
// call turns encrypted again with no segment roll between (conversation
// grouping, or a missed terminator). The rebuilt session used to forget the
// clear update, counted no clear frames, and the file was deleted.
func TestRecorderSkipEncryptedKeepsClearAudioRecordedAfterADroppedOver(t *testing.T) {
	for _, tc := range []struct {
		name           string
		grantEncrypted bool
	}{
		{"encrypted grant", true},
		{"encrypted mid-call", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newEncTransitionRig(t, false, true, tc.grantEncrypted)
			if !tc.grantEncrypted {
				g.encryption(0xAA) // parks a dormant, dropping session
			}
			g.frames(3)        // dropped
			g.encryption(0x80) // clear update lands on the dormant session
			g.frames(4)        // opens the file: 4 clear frames
			g.encryption(0xAA) // the call turns encrypted again, same file
			g.frames(3)        // dropped
			g.end()
			loud, _ := g.recordings()
			// Whole frames: the recorder's end-of-call tail adds a sample.
			if len(loud) != 1 || loud[0]/loudPerFrame != 4 {
				t.Fatalf("recordings loud=%v, want one file with the %d clear samples", loud, 4*loudPerFrame)
			}
		})
	}
}
