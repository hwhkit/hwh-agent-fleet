package hub

import (
	"context"
	"encoding/json"
	"fmt"

	"agentfleet/proto"
)

// RPC over a node's connection, both ways (protocol.md §4.5; V0.8 adds
// node -> hub calls). Online only: nothing is queued.

// call sends rpc.req to the node and waits for its rpc.res.
func (nc *nodeConn) call(ctx context.Context, method proto.RPCMethod, params, result any) error {
	p, err := json.Marshal(params)
	if err != nil {
		return err
	}
	env, err := proto.NewEnvelope(proto.MsgRPCReq, proto.RPCRequest{Method: method, Params: p})
	if err != nil {
		return err
	}
	env.Corr = env.ID
	ch := nc.rpc.Add(env.Corr)
	if err := nc.sendEnv(ctx, env); err != nil {
		nc.rpc.Drop(env.Corr)
		return &proto.APIError{Code: proto.ErrNodeOffline, Message: err.Error()}
	}
	ctx, cancel := context.WithTimeout(ctx, proto.RPCTimeout)
	defer cancel()
	select {
	case res := <-ch:
		if res.Error != nil {
			return res.Error
		}
		if result != nil && len(res.Result) > 0 {
			return json.Unmarshal(res.Result, result)
		}
		return nil
	case <-ctx.Done():
		nc.rpc.Drop(env.Corr)
		return &proto.APIError{Code: proto.ErrNodeOffline, Message: "the node did not answer in time"}
	}
}

// serveRPC answers a node's rpc.req.
func (nc *nodeConn) serveRPC(ctx context.Context, env proto.Envelope) {
	var req proto.RPCRequest
	var res proto.RPCResponse
	if err := env.Decode(&req); err != nil {
		res.Error = &proto.APIError{Code: proto.ErrBadRequest, Message: err.Error()}
	} else {
		v, err := nc.s.nodeRPC(ctx, nc.nodeID, req)
		if err != nil {
			ae, ok := err.(*proto.APIError)
			if !ok {
				ae = &proto.APIError{Code: proto.ErrInternal, Message: err.Error()}
			}
			res.Error = ae
		} else if b, err := json.Marshal(v); err == nil {
			res.Result = b
		}
	}
	out, err := proto.NewEnvelope(proto.MsgRPCRes, res)
	if err != nil {
		return
	}
	out.Corr = env.Corr
	_ = nc.sendEnv(ctx, out)
}

// nodeRPC dispatches node -> hub methods.
func (s *Server) nodeRPC(ctx context.Context, nodeID string, req proto.RPCRequest) (any, error) {
	switch req.Method {
	case proto.RPCSecretFetch:
		var p proto.SecretFetchParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, &proto.APIError{Code: proto.ErrBadRequest, Message: err.Error()}
		}
		vals, err := s.store.FetchSecrets(ctx, nodeID, p.SessionID, p.Names)
		if err != nil {
			return nil, err
		}
		return proto.SecretFetchResult{Values: vals}, nil
	}
	return nil, &proto.APIError{Code: proto.ErrUnsupported, Message: fmt.Sprintf("unknown rpc method %q", req.Method)}
}
