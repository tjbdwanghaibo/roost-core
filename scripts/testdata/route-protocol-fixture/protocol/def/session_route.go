//go:build protocoldef

package protocoldef

// The numbers belong to this integration project, not to the core framework.
//
//roost:protocol group=game session_route=gate-control/v1 owner=gate
type RouteControls interface {
	//roost:msg id=19770
	RouteClosed() RouteClosedPush
	//roost:msg id=19771
	RouteReuseFence() RouteFenceControl
	//roost:msg id=19772
	RouteReuseFenceAck(RouteFenceControl)
}

//roost:protocol group=game session_route=fps.play/v1 owner=fps first_frame=full
type SessionRouteProtocol interface {
	//roost:msg id=19773 phase=ready format=empty min_body=0 max_body=0
	FPSStreamReady(RouteEnvelope)
	//roost:msg id=19774 phase=input format=fps-input-0x13 min_body=53 max_body=53
	FPSInput(RouteEnvelope)
	//roost:msg id=19775 phase=frame format=fps-update-0x14 min_body=1 max_body=1048576
	FPSFrame() RouteEnvelope
	//roost:msg id=19776 phase=frame format=fps-update-0x17 min_body=1 max_body=1048576
	FPSFrameShots() RouteEnvelope
}

type RouteClosedPush struct {
	Group       string `pb:"1"`
	Tag         uint32 `pb:"2"`
	AdmissionID string `pb:"3"`
	Reason      string `pb:"4"`
}

type RouteFenceControl struct {
	Tag   uint32 `pb:"1"`
	Nonce string `pb:"2"`
}

type RouteEnvelope struct {
	RouteTag uint32 `pb:"1"`
	Body     []byte `pb:"2"`
}
