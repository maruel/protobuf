package protobuf

import (
	"bytes"
	"encoding"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/reflect/protoreflect"
)

const maxMessageDepth = 100

type message struct {
	// Immutable after construction of the message graph.
	typ          reflect.Type
	fields       []field
	byNumber     map[protowire.Number]int
	unknownIndex int // Struct field index, or -1 to discard unknown fields.
}

func (m *message) append(dst []byte, v reflect.Value, depth int) ([]byte, error) {
	if depth > maxMessageDepth {
		return dst, fmt.Errorf("protobuf: message nesting exceeds %d", maxMessageDepth)
	}
	b := dst
	for i := range m.fields {
		f := &m.fields[i]
		var err error
		b, err = f.append(b, v.Field(f.index), depth)
		if err != nil {
			return dst, fmt.Errorf("protobuf: %v.%s: %w", m.typ, f.name, err)
		}
	}
	if m.unknownIndex >= 0 {
		raw := UnknownFields(v.Field(m.unknownIndex).Bytes())
		if err := m.validateUnknown(raw); err != nil {
			return dst, err
		}
		b = append(b, raw...)
	}
	return b, nil
}

func (m *message) validateUnknown(raw UnknownFields) error {
	for f, err := range raw.Iter() {
		if err != nil {
			return fmt.Errorf("protobuf: %v: invalid unknown fields: %w", m.typ, err)
		}
		if m.fieldForNumber(f.Number) != nil {
			return fmt.Errorf("protobuf: %v: unknown fields contain declared field %d", m.typ, f.Number)
		}
	}
	return nil
}

func (m *message) unmarshal(data []byte, dst reflect.Value) error {
	v := reflect.New(m.typ).Elem()
	var d decoder
	if _, err := d.consume(m, data, v, nil); err != nil {
		return err
	}
	if err := d.pending.finish(0); err != nil {
		return err
	}
	dst.Set(v)
	return nil
}

func (m *message) fieldForNumber(num protowire.Number) *field {
	// Fields are sorted by number. Try the dense layout before the map.
	i := int(num) - 1
	if i >= 0 && i < len(m.fields) && m.fields[i].number == num {
		return &m.fields[i]
	}
	if i, ok := m.byNumber[num]; ok {
		return &m.fields[i]
	}
	return nil
}

type decoder struct {
	pending     pendingMessages
	strings     strings.Builder
	depth       uint8
	shortFields uint8
}

// consume decodes into a struct. When only is set, v holds a single field
// and the result reports whether the selected tag appeared.
func (d *decoder) consume(m *message, b []byte, v reflect.Value, only *field) (bool, error) {
	if d.depth > maxMessageDepth {
		return false, fmt.Errorf("protobuf: message nesting exceeds %d", maxMessageDepth)
	}
	var present bool
	for len(b) != 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return false, fmt.Errorf("protobuf: %v: %w", m.typ, protowire.ParseError(n))
		}
		if !num.IsValid() {
			return false, fmt.Errorf("protobuf: %v: invalid field number %d", m.typ, num)
		}
		start := b
		b = b[n:]
		var f *field
		dst := v
		if only == nil {
			if f = m.fieldForNumber(num); f != nil {
				dst = v.Field(f.index)
			}
		} else if num == only.number {
			f = only
		}
		if f == nil {
			size := protowire.ConsumeFieldValue(num, typ, b)
			if size < 0 {
				return false, fmt.Errorf("protobuf: %v: field %d: %w", m.typ, num, protowire.ParseError(size))
			}
			if only == nil && m.unknownIndex >= 0 {
				u := v.Field(m.unknownIndex)
				u.SetBytes(append(u.Bytes(), start[:n+size]...))
			}
			b = b[size:]
			continue
		}
		n, err := d.consumeField(f, b, typ, dst)
		if err != nil {
			return false, fmt.Errorf("protobuf: %v.%s: %w", m.typ, f.name, err)
		}
		present = true
		b = b[n:]
	}
	return present, nil
}

func (d *decoder) consumeField(f *field, b []byte, actual protowire.Type, v reflect.Value) (int, error) {
	wire := f.wire
	if f.repeated && actual == protowire.BytesType && wire != protowire.BytesType {
		packed, n := protowire.ConsumeBytes(b)
		if n < 0 {
			return 0, protowire.ParseError(n)
		}
		for len(packed) != 0 {
			n, err := d.consumeValue(f, packed, appendElement(v))
			if err != nil {
				return 0, err
			}
			packed = packed[n:]
		}
		return n, nil
	}
	if actual != wire {
		return 0, fmt.Errorf("wire type %d, expected %d", actual, wire)
	}
	if f.repeated {
		if wire == protowire.BytesType {
			return d.consumeRepeatedBytes(f, b, v)
		}
		v = appendElement(v)
	}
	return d.consumeValue(f, b, v)
}

func (d *decoder) consumeRepeatedBytes(f *field, b []byte, v reflect.Value) (int, error) {
	if v.Cap() == 0 {
		f.reserveRepeatedBytes(b, v)
	}
	i := 0
	for {
		n, err := d.consumeValue(f, b[i:], appendElement(v))
		if err != nil {
			return 0, err
		}
		i += n
		num, wire, tag := protowire.ConsumeTag(b[i:])
		if tag < 0 || num != f.number || wire != protowire.BytesType {
			return i, nil
		}
		i += tag
	}
}

func (d *decoder) consumeValue(f *field, b []byte, v reflect.Value) (int, error) {
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			v.Set(reflect.New(v.Type().Elem()))
		}
		v = v.Elem()
	}
	switch f.kind {
	case protoreflect.FloatKind:
		x, n := protowire.ConsumeFixed32(b)
		if n < 0 {
			return 0, protowire.ParseError(n)
		}
		v.SetFloat(float64(math.Float32frombits(x)))
		return n, nil
	case protoreflect.DoubleKind:
		x, n := protowire.ConsumeFixed64(b)
		if n < 0 {
			return 0, protowire.ParseError(n)
		}
		v.SetFloat(math.Float64frombits(x))
		return n, nil
	case protoreflect.StringKind, protoreflect.BytesKind, protoreflect.MessageKind:
		x, n := protowire.ConsumeBytes(b)
		if n < 0 {
			return 0, protowire.ParseError(n)
		}
		switch f.kind {
		case protoreflect.StringKind:
			if !utf8.Valid(x) {
				return 0, errors.New("invalid UTF-8")
			}
			if f.codec == textCodec {
				u, _ := reflect.TypeAssert[encoding.TextUnmarshaler](v.Addr())
				return n, u.UnmarshalText(x)
			}
			v.SetString(d.ownedString(x))
		case protoreflect.BytesKind:
			v.SetBytes(bytes.Clone(x))
		default: // MessageKind is the remaining length-delimited kind.
			if f.message == nil {
				return n, d.consumeMessage(f, x, v)
			}
			start := d.pending.count
			d.depth++
			_, err := d.consume(f.message, x, v, nil)
			d.depth--
			if err == nil && d.pending.count != start && f.repeated {
				// Finish this complete message before growing its slice.
				err = d.pending.finish(start)
			}
			if err != nil {
				return 0, err
			}
		}
		return n, nil
	default:
		x, n := protowire.ConsumeVarint(b)
		if n < 0 {
			return 0, protowire.ParseError(n)
		}
		return n, f.setVarint(v, x)
	}
}

func (d *decoder) ownedString(b []byte) string {
	if len(b) < 2 || len(b) > 16 {
		return string(b)
	}
	// Keep the usual allocation cost for messages with few short strings.
	if d.shortFields < 8 {
		d.shortFields++
		return string(b)
	}
	// Append into an owned chunk. A string can retain only its own chunk,
	// even when the caller keeps it after releasing the rest of the message.
	if d.strings.Cap()-d.strings.Len() < len(b) {
		d.strings.Reset()
		d.strings.Grow(512)
	}
	i := d.strings.Len()
	_, _ = d.strings.Write(b)
	return d.strings.String()[i:]
}

func (d *decoder) consumeMessage(f *field, b []byte, v reflect.Value) error {
	if d.depth == maxMessageDepth {
		return fmt.Errorf("protobuf: message nesting exceeds %d", maxMessageDepth)
	}
	if f.repeated {
		u, _ := reflect.TypeAssert[MessageCodec](v.Addr())
		return u.UnmarshalProto(b)
	}
	return d.pending.add(f, v, b)
}

// A singular field may occur in multiple fragments of its enclosing message.
// Borrow the first body. Only a second occurrence needs a private buffer.
type pendingMessage struct {
	field  *field
	dst    reflect.Value
	body   RawMessage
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

func (p *pendingMessages) add(f *field, v reflect.Value, b RawMessage) error {
	for i := p.count - 1; i >= 0; i-- {
		m := p.at(i)
		if m.field != f || m.dst != v {
			continue
		}
		// A truncated field must not consume bytes from the next fragment.
		// Check the borrowed first body only on the first merge.
		if !m.merged {
			if err := m.body.checkFraming(); err != nil {
				return err
			}
			m.merged = true
		}
		if err := b.checkFraming(); err != nil {
			return err
		}
		m.body = append(m.body, b...)
		return nil
	}
	if p.count >= len(p.inline)+len(p.overflow) {
		p.overflow = append(p.overflow, pendingMessage{})
	}
	*p.at(p.count) = pendingMessage{field: f, dst: v, body: slices.Clip(b)}
	p.count++
	return nil
}

func (p *pendingMessages) finish(start int) error {
	for i := start; i < p.count; i++ {
		m := p.at(i)
		u, _ := reflect.TypeAssert[MessageCodec](m.dst.Addr())
		if err := u.UnmarshalProto(m.body); err != nil {
			return fmt.Errorf("protobuf: field %s: %w", m.field.name, err)
		}
		*m = pendingMessage{}
	}
	p.count = start
	return nil
}

type importedMessage struct {
	name, path string
}

type field struct {
	imported            *importedMessage
	name                string
	index               int
	message             *message
	number              protowire.Number
	kind                protoreflect.Kind
	wire                protowire.Type
	optional            bool
	repeated            bool
	textAppender        bool
	textAppenderOnValue bool
	codec               fieldCodec
}

func (f *field) append(b []byte, v reflect.Value, depth int) ([]byte, error) {
	wire := f.wire
	if f.repeated {
		if v.Len() == 0 {
			return b, nil
		}
		if wire != protowire.BytesType {
			b = protowire.AppendTag(b, f.number, protowire.BytesType)
			start := len(b)
			b = append(b, 0)
			for i := range v.Len() {
				b = f.appendNumeric(b, v.Index(i))
			}
			return finishBytes(b, start), nil
		}
		for i := range v.Len() {
			e := v.Index(i)
			if e.Kind() == reflect.Pointer {
				if e.IsNil() {
					return b, fmt.Errorf("nil message at index %d", i)
				}
				e = e.Elem()
			}
			b = protowire.AppendTag(b, f.number, wire)
			var err error
			b, err = f.appendValue(b, e, depth)
			if err != nil {
				return b, err
			}
		}
		return b, nil
	}
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return b, nil
		}
		v = v.Elem()
	} else if f.kind != protoreflect.MessageKind && f.isDefault(v) {
		return b, nil
	}
	b = protowire.AppendTag(b, f.number, wire)
	return f.appendValue(b, v, depth)
}

// A value receiver can append a non-addressable field without allocating
// a pointer copy, even when only its pointer implements MessageCodec.
type messageAppender interface {
	AppendProto(dst []byte) ([]byte, error)
}

// marshaler returns v as M. For a field of type T, buildField verifies
// that *T implements M.
// Prefer the address to avoid boxing a copy for value receivers.
func marshaler[M any](v reflect.Value) M {
	if v.CanAddr() {
		v = v.Addr()
	} else if m, ok := reflect.TypeAssert[M](v); ok {
		return m
	} else {
		p := reflect.New(v.Type())
		p.Elem().Set(v)
		v = p
	}
	m, _ := reflect.TypeAssert[M](v)
	return m
}

func (f *field) appendValue(b []byte, v reflect.Value, depth int) ([]byte, error) {
	switch f.kind {
	case protoreflect.StringKind:
		if f.codec == textCodec {
			return f.appendText(b, v)
		}
		s := v.String()
		if !utf8.ValidString(s) {
			return b, errors.New("invalid UTF-8")
		}
		return protowire.AppendString(b, s), nil
	case protoreflect.BytesKind:
		return protowire.AppendBytes(b, v.Bytes()), nil
	case protoreflect.MessageKind:
		start := len(b)
		b = append(b, 0)
		var err error
		switch {
		case f.message != nil:
			b, err = f.message.append(b, v, depth+1)
		case depth == maxMessageDepth:
			return b, fmt.Errorf("protobuf: message nesting exceeds %d", maxMessageDepth)
		default:
			b, err = marshaler[messageAppender](v).AppendProto(b)
		}
		if err != nil {
			return b, err
		}
		return finishBytes(b, start), nil
	default:
		return f.appendNumeric(b, v), nil
	}
}

func (f *field) appendText(b []byte, v reflect.Value) ([]byte, error) {
	if f.textAppenderOnValue || (f.textAppender && v.CanAddr()) {
		start := len(b)
		b, err := marshaler[encoding.TextAppender](v).AppendText(append(b, 0))
		if err != nil {
			return b, err
		}
		if !utf8.Valid(b[start+1:]) {
			return b, errors.New("invalid UTF-8")
		}
		return finishBytes(b, start), nil
	}
	text, err := marshaler[encoding.TextMarshaler](v).MarshalText()
	if err != nil {
		return b, err
	}
	if !utf8.Valid(text) {
		return b, errors.New("invalid UTF-8")
	}
	return protowire.AppendBytes(b, text), nil
}

func (f *field) appendNumeric(b []byte, v reflect.Value) []byte {
	if f.codec == int64Codec {
		m := marshaler[Int64Marshaler](v)
		i := m.MarshalProtoInt64()
		if f.kind == protoreflect.Sint64Kind {
			return protowire.AppendVarint(b, protowire.EncodeZigZag(i))
		}
		return protowire.AppendVarint(b, uint64(i)) //nolint:gosec // Protobuf signed varints encode the two's-complement bits.
	}
	switch f.kind {
	case protoreflect.BoolKind:
		return protowire.AppendVarint(b, protowire.EncodeBool(v.Bool()))
	case protoreflect.Int32Kind, protoreflect.Int64Kind:
		return protowire.AppendVarint(b, uint64(v.Int())) //nolint:gosec // Protobuf signed varints encode the two's-complement bits.
	case protoreflect.Uint32Kind, protoreflect.Uint64Kind:
		return protowire.AppendVarint(b, v.Uint())
	case protoreflect.Sint32Kind, protoreflect.Sint64Kind:
		return protowire.AppendVarint(b, protowire.EncodeZigZag(v.Int()))
	case protoreflect.FloatKind:
		return protowire.AppendFixed32(b, math.Float32bits(float32(v.Float())))
	case protoreflect.DoubleKind:
		return protowire.AppendFixed64(b, math.Float64bits(v.Float()))
	default:
		panic("protobuf: invalid numeric field kind")
	}
}

func (f *field) isDefault(v reflect.Value) bool {
	switch f.kind {
	case protoreflect.FloatKind, protoreflect.DoubleKind:
		x := v.Float()
		return x == 0 && !math.Signbit(x)
	case protoreflect.BytesKind:
		return v.Len() == 0
	default:
		return v.IsZero()
	}
}

// finishBytes fills the reserved length byte, expanding it for larger values.
func finishBytes(b []byte, start int) []byte {
	size := len(b) - start - 1
	if size < 128 {
		b[start] = byte(size) //nolint:gosec // The reserved byte precedes the payload.
		return b
	}
	var buf [binary.MaxVarintLen64]byte
	prefix := protowire.AppendVarint(buf[:0], uint64(size))
	b[start] = prefix[0]
	return slices.Insert(b, start+1, prefix[1:]...)
}

func (f *field) reserveRepeatedBytes(b []byte, v reflect.Value) {
	// Count a bounded run using only framing. Decode still visits the
	// values in wire order and reports any error at the original field.
	const maxFields, maxBytes = 64, 8 << 10
	limit := min(maxFields, maxBytes/max(v.Type().Elem().Size(), 1))
	count := 0
	for range limit {
		_, n := protowire.ConsumeBytes(b)
		if n < 0 {
			break
		}
		count++
		num, wire, tag := protowire.ConsumeTag(b[n:])
		if tag < 0 || num != f.number || wire != protowire.BytesType {
			break
		}
		b = b[n+tag:]
	}
	if count > 1 {
		v.Grow(count)
	}
}

func appendElement(v reflect.Value) reflect.Value {
	i := v.Len()
	if i == v.Cap() {
		v.Grow(1)
	}
	v.SetLen(i + 1)
	return v.Index(i)
}

func (f *field) setVarint(v reflect.Value, x uint64) error {
	var i int64
	switch f.kind {
	case protoreflect.BoolKind:
		v.SetBool(protowire.DecodeBool(x))
		return nil
	case protoreflect.Uint32Kind, protoreflect.Uint64Kind:
		if f.kind == protoreflect.Uint32Kind {
			x = uint64(uint32(x)) //nolint:gosec // Decode uint32 from the low 32 bits of the wire varint.
		}
		if v.OverflowUint(x) {
			return fmt.Errorf("value %d overflows %v", x, v.Type())
		}
		v.SetUint(x)
		return nil
	case protoreflect.Int32Kind:
		i = int64(int32(x)) //nolint:gosec // Decode int32 from the low 32 bits, with sign extension.
	case protoreflect.Sint32Kind:
		i = int64(int32(protowire.DecodeZigZag(x))) //nolint:gosec // Interpret the decoded low 32 bits as a signed integer.
	case protoreflect.Sint64Kind:
		i = protowire.DecodeZigZag(x)
	default: // Int64Kind uses the full wire width.
		i = int64(x) //nolint:gosec // Interpret the wire bits as a two's-complement int64.
	}
	if f.codec == int64Codec {
		u, _ := reflect.TypeAssert[Int64Unmarshaler](v.Addr())
		return u.UnmarshalProtoInt64(i)
	}
	if v.OverflowInt(i) {
		return fmt.Errorf("value %d overflows %v", i, v.Type())
	}
	v.SetInt(i)
	return nil
}

func (f *field) wireType() protowire.Type {
	switch f.kind {
	case protoreflect.FloatKind:
		return protowire.Fixed32Type
	case protoreflect.DoubleKind:
		return protowire.Fixed64Type
	case protoreflect.BytesKind, protoreflect.StringKind, protoreflect.MessageKind:
		return protowire.BytesType
	default:
		return protowire.VarintType
	}
}

type fieldCodec uint8

const (
	nativeCodec fieldCodec = iota
	int64Codec
	textCodec
	messageCodec
)
