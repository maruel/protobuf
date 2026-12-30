package protobuf

import (
	"reflect"
	"slices"
)

// A singular field may occur in multiple fragments of its enclosing message.
// Borrow the first body. Only a second occurrence needs a private buffer.
type pendingMessage struct {
	field  *field
	dst    reflect.Value
	body   []byte
	merged bool
}

// Repeated message elements finish their fields before the next append to
// their slice. Most messages fit in the inline storage.
type pendingMessages struct {
	inline   [8]pendingMessage
	overflow []pendingMessage
	count    int
}

func (p *pendingMessages) at(i int) *pendingMessage {
	if i < len(p.inline) {
		return &p.inline[i]
	}
	return &p.overflow[i-len(p.inline)]
}

func (p *pendingMessages) add(f *field, v reflect.Value, body []byte) error {
	for i := p.count - 1; i >= 0; i-- {
		t := p.at(i)
		if t.field != f || t.dst != v {
			continue
		}
		// A truncated field in one body must not consume the next body.
		if !t.merged {
			if err := checkFraming(t.body); err != nil {
				return err
			}
			t.merged = true
		}
		if err := checkFraming(body); err != nil {
			return err
		}
		t.body = append(t.body, body...)
		return nil
	}
	if p.count >= len(p.inline)+len(p.overflow) {
		p.overflow = append(p.overflow, pendingMessage{})
	}
	*p.at(p.count) = pendingMessage{field: f, dst: v, body: slices.Clip(body)}
	p.count++
	return nil
}

func checkFraming(body RawMessage) error {
	for _, err := range body.Iter() {
		if err != nil {
			return err
		}
	}
	return nil
}
