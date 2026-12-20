package tier3

import (
	"encoding/binary"
	"encoding/hex"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/radio/framing"
)

// Capacity Max "Restricted Access to System" (RAS), issue #1567: a RAS
// site sends every CSBK with a MAC in place of its CRC and flags the block
// in the BPTC reserved bits (framing/dmr_ras.go). Without this every CSBK
// of such a site fails ParseCSBK's CRC and the control channel never
// locks, which is what the reporter saw while dsd-fme printed
// "Capacity Max {RAS Okay}" on the same IQ.

// rasKeyWarnAfter is how many RAS-flagged, BPTC-clean CSBKs may fail the
// default-key MAC, with none passing, before the channel says the site
// runs a key of its own.
const rasKeyWarnAfter = 64

// csbkCRCFailLogInterval parks the CSBK CRC-failure debug line: the first
// is logged, then one summary per interval.
const csbkCRCFailLogInterval = 10 * time.Second

// CSBKRASValid reports whether a 12-octet CSBK info block carries the
// Capacity Max default-key RAS MAC in its trailer.
func CSBKRASValid(info []byte) bool {
	if len(info) != 12 {
		return false
	}
	stored := binary.BigEndian.Uint16(info[10:12])
	return stored == framing.DefaultDMRRAS().CSBKCRC(info[:10])^csbkCRCMask
}

// RASBlocks reports how many CSBKs were accepted on the Capacity Max RAS
// MAC rather than the standard CRC.
func (c *ControlChannel) RASBlocks() uint64 { return c.rasAccepted.Load() }

// acceptRAS decides a CSBK whose standard CRC failed. Only a block whose
// reserved bits carry the RAS flag is tried, so a site without RAS keeps
// the plain 16-bit check.
func (c *ControlChannel) acceptRAS(info []byte, res framing.BPTCReserved, cc uint8) bool {
	if !res.RAS() {
		return false
	}
	if CSBKRASValid(info) {
		c.rasAccepted.Add(1)
		if !c.rasNoted {
			c.rasNoted = true
			c.log.Info("dmr/tier3: this control channel authenticates its CSBKs (Motorola Capacity Max RAS, default key); decoding them",
				"system", c.systemName, "cc", cc, "freq_hz", c.freqHz)
		}
		return true
	}
	c.rasRejected++
	if !c.rasKeyWarned && c.rasAccepted.Load() == 0 && c.rasRejected >= rasKeyWarnAfter {
		c.rasKeyWarned = true
		c.log.Warn("dmr/tier3: this control channel authenticates its CSBKs (Motorola Capacity Max RAS) with a key of its own, not the default; GopherTrunk checks the default key only, so the channel cannot be decoded",
			"system", c.systemName, "cc", cc, "freq_hz", c.freqHz, "ras_blocks_rejected", c.rasRejected)
	}
	return false
}

// noteCSBKCRCFail logs a CSBK that failed its check, with what it would
// have been, so a log shows what the decoder throws away (#1567 asked for
// exactly this). Parked: the first line, then one per interval with the
// count since.
func (c *ControlChannel) noteCSBKCRCFail(info []byte, res framing.BPTCReserved, cc uint8) {
	c.crcFails++
	if !c.crcFailLogAt.IsZero() && c.now().Sub(c.crcFailLogAt) < csbkCRCFailLogInterval {
		return
	}
	c.log.Debug("dmr/tier3: CSBK CRC failed",
		"cc", cc, "lb", info[0]&0x80 != 0, "pf", info[0]&0x40 != 0,
		"opcode", CSBKOpcode(info[0]&0x3F), "fid", info[1], "ras_flag", res.RAS(),
		"info_hex", hex.EncodeToString(info), "failed_since_last_line", c.crcFails)
	c.crcFailLogAt = c.now()
	c.crcFails = 0
}
