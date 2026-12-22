package proto

import "sync"

// RPCPending tracks the rpc.req calls one side of a connection is waiting
// on, by corr (V0.8: RPC both ways — the hub asks nodes, nodes ask the hub
// for secrets).
type RPCPending struct {
	mu sync.Mutex
	m  map[string]chan RPCResponse
}

// Add registers corr and returns where its response arrives.
func (p *RPCPending) Add(corr string) chan RPCResponse {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.m == nil {
		p.m = map[string]chan RPCResponse{}
	}
	ch := make(chan RPCResponse, 1)
	p.m[corr] = ch
	return ch
}

// Deliver hands a response to its waiter; unknown corrs are dropped.
func (p *RPCPending) Deliver(corr string, r RPCResponse) {
	p.mu.Lock()
	ch := p.m[corr]
	delete(p.m, corr)
	p.mu.Unlock()
	if ch != nil {
		ch <- r
	}
}

// Drop forgets corr (the caller gave up).
func (p *RPCPending) Drop(corr string) {
	p.mu.Lock()
	delete(p.m, corr)
	p.mu.Unlock()
}

// FailAll answers every waiter with err (the connection ended).
func (p *RPCPending) FailAll(err *APIError) {
	p.mu.Lock()
	m := p.m
	p.m = nil
	p.mu.Unlock()
	for _, ch := range m {
		ch <- RPCResponse{Error: err}
	}
}
