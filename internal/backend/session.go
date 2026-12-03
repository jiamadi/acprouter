package backend

import (
	"context"
	"maps"
	"time"

	"github.com/jiamadi/acpcli/internal/acp"
)

// OpenSession negotiates ACP v1 and opens one native session. beforeReplay
// prepares the caller to receive history updates before session/load returns.
func (p *Process) OpenSession(init, params acp.Object, resumeID string, beforeReplay func()) (acp.Object, string, *acp.Error) {
	ctx, cancel := context.WithTimeout(p.Context, 30*time.Second)
	defer cancel()
	response, rpcErr := p.Peer.Call(ctx, "initialize", acp.Raw(init))
	if rpcErr != nil {
		return nil, "", rpcErr
	}
	initialized := acp.Decode[acp.Object](response)
	if acp.Decode[int](initialized["protocolVersion"]) != 1 {
		return nil, "", acp.Failure(-32603, "backend does not support ACP version 1")
	}

	method := "session/new"
	if resumeID != "" {
		capabilities := acp.Decode[acp.Object](initialized["agentCapabilities"])
		if !acp.Decode[bool](capabilities["loadSession"]) {
			return nil, "", acp.Failure(-32603, "backend does not support session/load")
		}
		method = "session/load"
		params = maps.Clone(params)
		params["sessionId"] = acp.Raw(resumeID)
		beforeReplay()
	}
	response, rpcErr = p.Peer.Call(ctx, method, acp.Raw(params))
	if rpcErr != nil {
		return nil, "", rpcErr
	}
	result := acp.Decode[acp.Object](response)
	nativeID := resumeID
	if nativeID == "" {
		nativeID = acp.Decode[string](result["sessionId"])
		if nativeID == "" {
			return nil, "", acp.Failure(-32603, "backend returned no session ID")
		}
	}
	if result == nil {
		result = acp.Object{}
	}
	return result, nativeID, nil
}
