package sessroute

import "encoding/json"

// Admission is the private RoomAccess JSON carried in PB field 3. It names no
// owner, route destination or transferable credential. All JSON u64s are strings.
type Admission struct {
	Group           string `json:"group"`
	Profile         string `json:"profile"`
	RouteTag        uint16 `json:"routeTag"`
	AdmissionID     string `json:"admissionID"`
	Round           uint64 `json:"round,string"`
	Seat            uint64 `json:"seat,string"`
	WorldEpoch      uint64 `json:"worldEpoch,string"`
	LastAcceptedSeq uint32 `json:"lastAcceptedSeq"`
	FrameMode       string `json:"frameMode"`
}

const (
	FrameNormal = "normal"
	FrameShots  = "shots"
)

func (a Admission) Validate(profile string, round uint64, mode string) error {
	if profile == "" || a.Group != Group || a.Profile != profile || !validTag(a.RouteTag) || !validText(a.AdmissionID) || len(a.AdmissionID) > 256 || a.Round == 0 || a.Round != round || a.Seat == 0 || a.WorldEpoch == 0 || a.FrameMode != mode || (mode != FrameNormal && mode != FrameShots) {
		return ErrWire
	}
	return nil
}
func ParseAdmission(payload []byte, profile string, round uint64, mode string) (Admission, error) {
	var a Admission
	if len(payload) > MaxControlPayload || json.Unmarshal(payload, &a) != nil {
		return a, ErrWire
	}
	return a, a.Validate(profile, round, mode)
}
