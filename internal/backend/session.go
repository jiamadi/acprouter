package backend

import (
	"context"
	"maps"
	"time"

	"github.com/jiamadi/acpcli/internal/acp"
)

// OpenSession negotiates ACP v1 and opens a native session.
// It calls session/new when resumeID is empty, or checks loadSession capability and calls session/load.
// beforeReplay runs before session/load returns so the caller can switch into replay-collecting mode
// and avoid dropping history updates pushed before the response arrives.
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
	capabilities := acp.Decode[acp.Object](initialized["agentCapabilities"])
	promptCapabilities := acp.Decode[acp.Object](capabilities["promptCapabilities"])
	p.EmbeddedContext = acp.Decode[bool](promptCapabilities["embeddedContext"])

	method := "session/new"
	if resumeID != "" {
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
