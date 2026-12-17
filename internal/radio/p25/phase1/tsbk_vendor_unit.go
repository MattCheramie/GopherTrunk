package phase1

import "fmt"

// Motorola (MFID 0x90) unit-signalling OSPs, TIA-102.AABH §4.4.5-4.4.8.
// Each is interpreted only under MFID 0x90: the same opcode values under the
// standard MFID are UU_V_CH_GRANT (0x04), UU_V_CH_GRANT_UPDT (0x06) and
// TELE_INT_CH_GRANT (0x08).

// MFID 0x90 ISP opcodes (TIA-102.AABH §4.2). The service type of
// MOT_QUE_RSP / MOT_ACK_RSP_FNE is "the requesting unit's ISP opcode", and
// that ISP "shall have had an MFID of MFID90", so it is named from this
// table and never through the standard Opcode.String() OSP map.
const (
	OpMotorolaISPGroupRegroupVoiceRequest Opcode = 0x00 // MOT_GRG_V_REQ, §4.2.1
	OpMotorolaISPExtendedFunctionResponse Opcode = 0x01 // MOT_EXT_FNCT_RSP, §4.2.2
)

// MotorolaISPName names an MFID 0x90 ISP opcode.
func MotorolaISPName(op Opcode) string {
	switch op {
	case OpMotorolaISPGroupRegroupVoiceRequest:
		return "MOT_GRG_V_REQ"
	case OpMotorolaISPExtendedFunctionResponse:
		return "MOT_EXT_FNCT_RSP"
	}
	return fmt.Sprintf("MFID90 ISP 0x%02X", uint8(op))
}

// AsMotorolaExtendedFunction returns the MOT_EXT_FNCT_CMD (AABH Figure
// 4-10) if the TSBK is one. Class (octet 2), operand (octet 3), arguments
// (octets 4-6) and target (octets 7-9) sit where the standard EXT_FNCT_CMD
// keeps its extended function and target address, so it reuses
// ParseExtendedFunctionCommand: Function = class<<8 | operand. AABH Table
// 4-2 defines class $02 only (Individual Regrouping, §3.5).
func (t TSBK) AsMotorolaExtendedFunction() (ExtendedFunctionCommand, bool) {
	if t.MFID != MFIDMotorola || t.Opcode != OpMotorolaExtendedFunctionCommand {
		return ExtendedFunctionCommand{}, false
	}
	return ParseExtendedFunctionCommand(t.Payload), true
}

// AsMotorolaQueuedResponse returns the MOT_QUE_RSP (AABH Figure 4-11) if the
// TSBK is one. AIV, service type, reason, additional information and target
// share the standard QUE_RSP positions (AABH: "The reason codes are the same
// as those used in the standard QUE_RSP OSP"), so it reuses
// ParseServiceResponse. ServiceType is an MFID 0x90 ISP opcode
// (MotorolaISPName).
func (t TSBK) AsMotorolaQueuedResponse() (ServiceResponse, bool) {
	if t.MFID != MFIDMotorola || t.Opcode != OpMotorolaQueuedResponse {
		return ServiceResponse{}, false
	}
	return ParseServiceResponse(t.Payload), true
}

// MotorolaAcknowledgeResponse is a MOT_ACK_RSP_FNE (AABH Figure 4-13).
//
//	byte 0    : bits 7-6 reserved (16-17), bits 5-0 service type (18-23)
//	byte 1    : reserved (24-31)
//	bytes 2-4 : source address (32-55)
//	bytes 5-7 : target address (56-79)
//
// It is NOT the standard ACK_RSP_FNE layout: the standard message gates
// bits 32-55 on its additional-info / extended flags (a source address or
// WACN + System ID), while here bits 16-17 are reserved and the source is
// always present: the FNE's address for "received, pending", or the
// application device's WUID for an application-level acknowledgement.
type MotorolaAcknowledgeResponse struct {
	ServiceType Opcode // MFID 0x90 ISP opcode being acknowledged
	SourceID    uint32
	TargetID    uint32
}

// AsMotorolaAcknowledgeResponse returns the MOT_ACK_RSP_FNE if the TSBK is
// one, otherwise (zero, false).
func (t TSBK) AsMotorolaAcknowledgeResponse() (MotorolaAcknowledgeResponse, bool) {
	if t.MFID != MFIDMotorola || t.Opcode != OpMotorolaAcknowledgeResponse {
		return MotorolaAcknowledgeResponse{}, false
	}
	return MotorolaAcknowledgeResponse{
		ServiceType: Opcode(t.Payload[0] & 0x3F),
		SourceID:    u24(t.Payload[2:5]),
		TargetID:    u24(t.Payload[5:8]),
	}, true
}
