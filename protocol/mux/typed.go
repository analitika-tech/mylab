package mux

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/analitika-tech/myLab/protocol"
)

// decode decodes a payload into a T: an empty one is T's zero value. A
// payload that doesn't decode is bad_request.
func decode[T any](cmd string, p json.RawMessage) (T, error) {
	var v T
	if len(p) == 0 {
		return v, nil
	}
	if err := json.Unmarshal(p, &v); err != nil {
		return v, protocol.Errorf(protocol.CodeBadRequest, "the payload of %s doesn't decode: %v", cmd, err)
	}
	return v, nil
}

// Call calls the unary command c with req, as CallRaw does, and decodes
// the response's payload.
func Call[Req, Resp any](ctx context.Context, m *Mux, c protocol.Unary[Req, Resp], req Req) (Resp, error) {
	var resp Resp
	p, err := m.CallRaw(ctx, c.Name, req)
	if err != nil {
		return resp, err
	}
	if err := json.Unmarshal(p, &resp); err != nil {
		return resp, fmt.Errorf("mux: the response of %s doesn't decode: %w", c.Name, err)
	}
	return resp, nil
}

// Handle registers h as the handler of the unary command c: the request's
// payload decodes into a Req, or the request gets bad_request, and h's
// Resp is the response's payload.
func Handle[Req, Resp any](m *Mux, c protocol.Unary[Req, Resp], h func(ctx context.Context, req Req) (Resp, error)) {
	m.HandleRaw(c.Name, func(ctx context.Context, r Request) (any, error) {
		req, err := decode[Req](c.Name, r.Payload)
		if err != nil {
			return nil, err
		}
		resp, err := h(ctx, req)
		if err != nil {
			return nil, err
		}
		return resp, nil
	})
}

// Stream is a streaming call of a command whose items are Items, and whose
// end's payload is an End.
type Stream[Item, End any] struct {
	*ClientStream
}

// Open calls the streaming command c with req, as OpenRaw does.
func Open[Req, Item, End any](ctx context.Context, m *Mux, c protocol.Streaming[Req, Item, End], req Req) (*Stream[Item, End], error) {
	s, err := m.OpenRaw(ctx, c.Name, req)
	if err != nil {
		return nil, err
	}
	return &Stream[Item, End]{ClientStream: s}, nil
}

// Recv returns the next item, as ClientStream.Recv does, decoded.
func (s *Stream[Item, End]) Recv() (Item, error) {
	var item Item
	p, err := s.ClientStream.Recv()
	if err != nil {
		return item, err
	}
	if err := json.Unmarshal(p, &item); err != nil {
		return item, fmt.Errorf("mux: a stream item of %s doesn't decode: %w", s.c.cmd, err)
	}
	return item, nil
}

// End returns the end's payload, decoded, once Recv has returned io.EOF.
func (s *Stream[Item, End]) End() (End, error) {
	var end End
	if err := json.Unmarshal(s.ClientStream.End(), &end); err != nil {
		return end, fmt.Errorf("mux: the end of %s doesn't decode: %w", s.c.cmd, err)
	}
	return end, nil
}

// Items sends the items of a streaming command whose items are Items.
type Items[Item any] struct {
	s *ServerStream
}

// Send sends an item, as ServerStream.Send does.
func (it Items[Item]) Send(item Item) error {
	return it.s.Send(item)
}

// Recv returns the next input, as ServerStream.Recv does.
func (it Items[Item]) Recv() (json.RawMessage, error) {
	return it.s.Recv()
}

// HandleStream registers h as the handler of the streaming command c: the
// request's payload decodes into a Req, or the request gets bad_request; h
// sends Items, and its End is the end's payload.
func HandleStream[Req, Item, End any](m *Mux, c protocol.Streaming[Req, Item, End],
	h func(ctx context.Context, req Req, items Items[Item]) (End, error),
) {
	m.HandleStreamRaw(c.Name, func(ctx context.Context, r Request, s *ServerStream) (any, error) {
		req, err := decode[Req](c.Name, r.Payload)
		if err != nil {
			return nil, err
		}
		end, err := h(ctx, req, Items[Item]{s: s})
		if err != nil {
			return nil, err
		}
		return end, nil
	})
}
