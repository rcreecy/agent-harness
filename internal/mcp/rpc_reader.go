package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
)

const rpcQueueLimit = 8

var errRPCQueueFull = errors.New("MCP request queue capacity exceeded; unstarted requests were not dispatched")

type rpcFrame struct {
	req     request
	invalid *response
	ctx     context.Context
	key     string
}

// The reader recognizes cancellation while the serial dispatcher is observing.
// A bounded request queue retains input order while allowing cancellation notifications to be read.
type rpcReader struct {
	frames   chan rpcFrame
	err      chan error
	done     chan struct{}
	mu       sync.Mutex
	pending  map[string]context.CancelFunc
	overflow bool
}

func newRPCReader(in io.Reader, observations bool) *rpcReader {
	r := &rpcReader{frames: make(chan rpcFrame, rpcQueueLimit), err: make(chan error, 1), done: make(chan struct{}), pending: make(map[string]context.CancelFunc)}
	go r.read(in, observations)
	return r
}

func (r *rpcReader) read(in io.Reader, observations bool) {
	defer close(r.frames)
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 4096), MaxMessageBytes)
	for scanner.Scan() {
		if len(scanner.Bytes()) == 0 {
			continue
		}
		frame, ok := decodeRPCFrame(scanner.Bytes())
		if !ok {
			continue
		}
		if frame.invalid == nil {
			req := frame.req
			if observations && req.Method == "notifications/cancelled" && len(req.ID) == 0 {
				r.cancel(req.Params)
				continue
			}
			if strings.HasPrefix(req.Method, "notifications/") || len(req.ID) == 0 {
				continue
			}
			r.mu.Lock()
			key := rpcRequestKey(req.ID)
			if _, exists := r.pending[key]; exists {
				frame.invalid = &response{JSONRPC: "2.0", Error: rpcError(-32600, "duplicate active request id")}
			} else {
				frame.key = key
				var cancel context.CancelFunc
				if observations && cancellableObservation(req) {
					frame.ctx, cancel = context.WithCancel(context.Background())
				}
				r.pending[key] = cancel
			}
			r.mu.Unlock()
		}
		if !observations {
			select {
			case r.frames <- frame:
			case <-r.done:
				r.finish(frame)
				return
			}
			continue
		}
		select {
		case r.frames <- frame:
		case <-r.done:
			r.finish(frame)
			return
		default:
			r.mu.Lock()
			r.overflow = true
			for _, cancel := range r.pending {
				if cancel != nil {
					cancel()
				}
			}
			r.mu.Unlock()
			r.err <- errRPCQueueFull
			return
		}
	}
	r.err <- scanner.Err()
}

func decodeRPCFrame(line []byte) (rpcFrame, bool) {
	var req request
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		return rpcFrame{invalid: &response{JSONRPC: "2.0", Error: rpcError(-32700, "invalid JSON")}}, true
	}
	var trailing interface{}
	if err := decoder.Decode(&trailing); err != io.EOF || !validID(req.ID) {
		if len(req.ID) == 0 {
			return rpcFrame{}, false
		}
		return rpcFrame{invalid: &response{JSONRPC: "2.0", Error: rpcError(-32600, "invalid request framing or id")}}, true
	}
	if req.JSONRPC != "2.0" || req.Method == "" {
		if len(req.ID) == 0 {
			return rpcFrame{}, false
		}
		return rpcFrame{invalid: &response{JSONRPC: "2.0", ID: rawID(req.ID), Error: rpcError(-32600, "invalid request")}}, true
	}
	return rpcFrame{req: req}, true
}

func cancellableObservation(req request) bool {
	if req.Method != "tools/call" {
		return false
	}
	var args map[string]json.RawMessage
	if json.Unmarshal(req.Params, &args) != nil {
		return false
	}
	switch coordinatorCallName(args) {
	case "coordinator_director_briefing", "coordinator_project_briefing":
		return true
	default:
		return false
	}
}

func rpcRequestKey(id json.RawMessage) string {
	var value string
	if json.Unmarshal(id, &value) == nil {
		return "string:" + value
	}
	if string(id) == "-0" {
		return "number:0"
	}
	return "number:" + string(id)
}

func (r *rpcReader) cancel(params json.RawMessage) {
	var id json.RawMessage
	reasonSeen := false
	decoder := json.NewDecoder(bytes.NewReader(params))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return
	}
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return
		}
		switch key {
		case "requestId":
			if id != nil || decoder.Decode(&id) != nil {
				return
			}
		case "reason":
			var reason string
			if reasonSeen || decoder.Decode(&reason) != nil {
				return
			}
			reasonSeen = true
		default:
			return
		}
	}
	if len(id) == 0 || !validID(id) {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if cancel := r.pending[rpcRequestKey(id)]; cancel != nil {
		cancel()
	}
}

func (r *rpcReader) finish(frame rpcFrame) {
	if frame.key == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if cancel := r.pending[frame.key]; cancel != nil {
		cancel()
	}
	delete(r.pending, frame.key)
}

func (r *rpcReader) overloaded() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.overflow
}

func (r *rpcReader) close() {
	close(r.done)
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, cancel := range r.pending {
		if cancel != nil {
			cancel()
		}
	}
}
