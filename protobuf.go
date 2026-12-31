// Package protobuf encodes tagged Go structs as proto3 messages.
//
// A field tag starts with its protobuf field number, such as protobuf:"1".
// The name defaults to the Go field name and can be set with
// protobuf:"1,name=event_id". The zigzag option uses sint32 or sint64 for
// signed integers. Untagged fields and fields tagged protobuf:"-" are omitted.
// A message struct with Go fields must declare at least one protobuf field
// or an [UnknownFields] field tagged protobuf:",unknown".
//
// Supported values include booleans, integers, floats, UTF-8 strings, byte
// slices, named structs, and slices of those types. Signed and unsigned Go
// integers use the corresponding 32-bit protobuf types through width 32 and
// the 64-bit types for int, uint, int64, and uint64. Decoded integers must
// fit in the destination Go type, including narrower types such as int8 and
// uint16. A byte slice is one bytes field, and a slice of byte slices is
// repeated bytes. Repeated numeric and Boolean fields use packed encoding.
//
// The int64 tag option uses [Int64Marshaler] and [Int64Unmarshaler] to
// represent a custom scalar as int64 (sint64 with zigzag). The text option
// uses [encoding.TextMarshaler] and [encoding.TextUnmarshaler] for a UTF-8
// string. It uses [encoding.TextAppender] when available, preferring a value
// marshaler to copying a non-addressable field for a pointer-only appender.
// The message option uses [MessageCodec] for a message defined in
// another .proto file. Its Go type must have nonzero size.
// Marshal methods may use value or pointer receivers. The pointer
// must implement unmarshaling. Marshal methods must not modify the receiver.
// For a slice other than a byte slice, the option applies to
// each element, even when the slice type itself implements the codec.
// Without these options, methods do not affect the wire format.
// Custom scalars omit non-pointer Go zero values and must map the protobuf
// default back to the Go zero value.
//
// Pointers to scalars and byte slices track explicit presence. A struct field
// always encodes a submessage. A pointer to a struct omits the submessage when
// nil. The message option follows the same presence rules.
// Repeated message elements may be values or non-nil pointers. Keep field
// numbers and their wire types stable across revisions.
//
// [Writer] and [Reader] frame records over [io.Writer] and [io.Reader]. Each record
// consists of the unsigned varint size followed by the encoded message. The
// encoded message must be smaller than 2 GiB. The page subpackage compresses
// the stream in independent Zstandard pages. A record can span multiple pages.
package protobuf

import (
	"cmp"
	"encoding"
	"errors"
	"fmt"
	"io/fs"
	"iter"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// Int64Marshaler supplies the signed scalar for a field tagged with int64.
// The Go zero value must encode as zero.
type Int64Marshaler interface {
	MarshalProtoInt64() int64
}

// Int64Unmarshaler sets a value from a field tagged with int64.
// Returning an error rejects the message.
type Int64Unmarshaler interface {
	UnmarshalProtoInt64(value int64) error
}

// MessageCodec implements a field tagged with message. The pointer to the
// field type must implement all three methods.
type MessageCodec interface {
	// ProtoMessageType returns the fully qualified name without a leading
	// dot and the relative .proto import path. It must be constant for the
	// type and callable on a zero value. The schema caches the result.
	ProtoMessageType() (fullName, importPath string)
	// AppendProto appends the message body without its tag or length.
	// It must preserve the existing bytes in dst.
	AppendProto(dst []byte) ([]byte, error)
	// UnmarshalProto decodes a complete body. Singular occurrences are
	// concatenated in wire order. Validate the wire data and copy any
	// retained bytes. Do not modify src.
	UnmarshalProto(src []byte) error
}

// Append appends a struct's proto3 encoding to dst. Pass nil to start with an
// empty destination. On error it returns dst at its original length. The
// message can be a named struct or a non-nil pointer to one. Keep the appended
// region disjoint from the message's byte fields. To reuse the output buffer
// after consuming the result, pass it back as dst[:0] on the next call.
// For a pointer-only marshaler on a non-addressable field, Append takes
// a shallow copy of the field. Pass a pointer to the message to avoid this copy.
// Append writes retained [UnknownFields] after the declared fields. It rejects
// malformed unknown fields and numbers declared by the containing message.
func Append(dst []byte, v any) ([]byte, error) {
	rv := reflect.Indirect(reflect.ValueOf(v))
	if !rv.IsValid() {
		return dst, fmt.Errorf("protobuf: expected a named struct or non-nil pointer, got %T", v)
	}
	m, err := messageFor(rv.Type())
	if err != nil {
		return dst, err
	}
	return m.append(dst, rv, 0)
}

// Unmarshal decodes a proto3 message into a non-nil pointer to a named struct.
// On success it replaces the destination, zeroing untagged fields and fields
// absent from the message. The decoded strings and bytes are independent of
// data. Unknown fields are discarded unless the message declares [UnknownFields].
// Unmarshal rejects mismatched wire types for known fields and decoded integers
// outside the Go field's range. On error it leaves the destination unchanged.
func Unmarshal(data []byte, dst any) error {
	rv := reflect.ValueOf(dst)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return fmt.Errorf("protobuf: expected a non-nil pointer to a named struct, got %T", dst)
	}
	rv = rv.Elem()
	m, err := messageFor(rv.Type())
	if err != nil {
		return err
	}
	return m.unmarshal(data, rv)
}

// Schema returns a standalone proto3 definition for the named struct type T
// and the message types it references. Definitions use the Go type names.
func Schema[T any]() (string, error) {
	d, err := Describe(reflect.TypeFor[T]())
	if err != nil {
		return "", err
	}
	return d.Schema(SchemaOptions{})
}

// Field is one occurrence of a field in a protobuf message's wire encoding.
type Field struct {
	// Number is the field number from the tag.
	Number protowire.Number
	// WireType is the wire type from the tag.
	WireType protowire.Type
	// Value is the read-only wire encoding after the tag. It includes the
	// length prefix for a length-delimited field and the end tag for a group.
	Value []byte
}

// UnknownFields holds complete encoded fields, including tags, in wire order.
// To preserve unknown fields across a decode and re-encode, declare one
// exported field of this type tagged protobuf:",unknown" in each message
// that should retain them. This field does not appear in the generated schema.
// Clear it before forwarding if unknown data must not cross a trust boundary.
type UnknownFields []byte

// Iter visits the retained fields in wire order. Values borrow u's bytes
// as in [RawMessage.Iter].
func (u UnknownFields) Iter() iter.Seq2[Field, error] {
	return RawMessage(u).Iter()
}

// RawMessage holds the encoded bytes of one protobuf message.
type RawMessage []byte

// Decode decodes the complete message into dst using Unmarshal.
func (m RawMessage) Decode[T any](dst *T) error {
	return Unmarshal(m, dst)
}

// DecodeField decodes the top-level field with the given protobuf number
// into its field in dst, a non-nil pointer to a named struct. It uses the
// field's tags and Go type, and reports whether its tag appeared on the wire.
// An absent field or an error leaves dst unchanged. A present field replaces
// its previous value. Other fields in dst are preserved.
//
// DecodeField checks wire framing for the whole message and skips the
// contents of unrelated fields. Decoded strings and bytes own their data.
func (m RawMessage) DecodeField[T any](number int, dst *T) (bool, error) {
	if dst == nil {
		return false, fmt.Errorf("protobuf: expected a non-nil pointer to a named struct, got %T", dst)
	}
	if number < int(protowire.MinValidNumber) || number > int(protowire.MaxValidNumber) {
		return false, fmt.Errorf("protobuf: invalid field number %d", number)
	}
	msg, err := messageFor(reflect.TypeFor[T]())
	if err != nil {
		return false, err
	}
	f := msg.fieldForNumber(protowire.Number(number))
	if f == nil {
		return false, fmt.Errorf("protobuf: %v has no field %d", msg.typ, number)
	}
	v := reflect.ValueOf(dst).Elem().Field(f.index)
	value := reflect.New(v.Type()).Elem()
	var d decoder
	present, err := d.consume(msg, m, value, f)
	if err != nil || !present {
		return false, err
	}
	if err := d.pending.finish(0); err != nil {
		return false, err
	}
	v.Set(value)
	return true, nil
}

// Iter visits top-level field occurrences in wire order. Repeated occurrences
// are yielded separately, and a packed field is one occurrence. Each call
// to the iterator starts at the beginning of m. Field values borrow m's
// bytes and share its lifetime. A parse error yields a zero Field and the
// error, then stops.
func (m RawMessage) Iter() iter.Seq2[Field, error] {
	return func(yield func(Field, error) bool) {
		for b := m; len(b) != 0; {
			num, typ, n := protowire.ConsumeTag(b)
			if n < 0 {
				yield(Field{}, fmt.Errorf("protobuf: read field tag: %w", protowire.ParseError(n)))
				return
			}
			if !num.IsValid() {
				yield(Field{}, fmt.Errorf("protobuf: invalid field number %d", num))
				return
			}
			b = b[n:]
			n = protowire.ConsumeFieldValue(num, typ, b)
			if n < 0 {
				yield(Field{}, fmt.Errorf("protobuf: field %d: %w", num, protowire.ParseError(n)))
				return
			}
			if !yield(Field{Number: num, WireType: typ, Value: b[:n:n]}, nil) {
				return
			}
			b = b[n:]
		}
	}
}

// Unknown visits top-level fields whose numbers are absent from the named
// struct T. It checks wire framing without decoding field values or descending
// into submessages. Values borrow m's bytes as in [RawMessage.Iter].
// An invalid schema or framing error yields a zero Field and the error, then stops.
func (m RawMessage) Unknown[T any]() iter.Seq2[Field, error] {
	return func(yield func(Field, error) bool) {
		msg, err := messageFor(reflect.TypeFor[T]())
		if err != nil {
			yield(Field{}, err)
			return
		}
		for f, err := range m.Iter() {
			if err != nil || msg.fieldForNumber(f.Number) == nil {
				if !yield(f, err) {
					return
				}
			}
		}
	}
}

func (m RawMessage) checkFraming() error {
	for _, err := range m.Iter() {
		if err != nil {
			return err
		}
	}
	return nil
}

var messageCache sync.Map // map[reflect.Type]*message

func messageFor(t reflect.Type) (*message, error) {
	cached, ok := messageCache.Load(t)
	if !ok {
		m, err := buildMessage(t, make(map[string]*message))
		if err != nil {
			return nil, err
		}
		cached, _ = messageCache.LoadOrStore(t, m)
	}
	return cached.(*message), nil //nolint:forcetypeassert // The cache only stores *message values.
}

func buildMessage(t reflect.Type, seen map[string]*message) (*message, error) {
	name := t.Name()
	if t.Kind() != reflect.Struct || !protoreflect.Name(name).IsValid() {
		return nil, fmt.Errorf("protobuf: %v is not a named struct with a valid protobuf identifier", t)
	}
	if m := seen[name]; m != nil {
		if m.typ != t {
			return nil, fmt.Errorf("protobuf: %v and %v share message name %q", m.typ, t, name)
		}
		return m, nil
	}
	m := &message{typ: t, unknownIndex: -1}
	seen[name] = m
	names := make(map[string]struct{})
	for i := range t.NumField() {
		sf := t.Field(i)
		tag, ok := sf.Tag.Lookup("protobuf")
		if !ok || tag == "-" {
			continue
		}
		if tag == ",unknown" {
			if !sf.IsExported() || sf.Type != reflect.TypeFor[UnknownFields]() {
				return nil, fmt.Errorf("protobuf: %v.%s: unknown field storage must be an exported UnknownFields field", t, sf.Name)
			}
			if m.unknownIndex >= 0 {
				return nil, fmt.Errorf("protobuf: %v has multiple unknown field containers", t)
			}
			m.unknownIndex = i
			continue
		}
		f, err := buildField(&sf, i, tag, seen)
		if err != nil {
			return nil, fmt.Errorf("protobuf: %v.%s: %w", t, sf.Name, err)
		}
		// protoc checks JSON names case-insensitively after camel-casing.
		key := strings.ToLower(strings.ReplaceAll(f.name, "_", ""))
		if _, ok := names[key]; ok {
			return nil, fmt.Errorf("protobuf: %v has conflicting JSON names for field %q", t, f.name)
		}
		names[key] = struct{}{}
		m.fields = append(m.fields, f)
	}
	if len(m.fields) == 0 && m.unknownIndex < 0 && t.NumField() != 0 {
		return nil, fmt.Errorf("protobuf: %v has Go fields but no protobuf fields", t)
	}
	slices.SortFunc(m.fields, func(a, b field) int {
		return cmp.Compare(a.number, b.number)
	})
	m.byNumber = make(map[protowire.Number]int, len(m.fields))
	for i := range m.fields {
		n := m.fields[i].number
		if i > 0 && m.fields[i-1].number == n {
			return nil, fmt.Errorf("protobuf: %v has duplicate field number %d", t, n)
		}
		m.byNumber[n] = i
	}
	return m, nil
}

func buildField(sf *reflect.StructField, index int, tag string, seen map[string]*message) (field, error) {
	if !sf.IsExported() {
		return field{}, errors.New("tagged field must be exported")
	}
	parts := strings.Split(tag, ",")
	n, err := strconv.ParseUint(parts[0], 10, 29)
	num := protowire.Number(n)
	if err != nil || !num.IsValid() || (num >= protowire.FirstReservedNumber && num <= protowire.LastReservedNumber) {
		return field{}, fmt.Errorf("invalid protobuf field number %q", parts[0])
	}
	f := field{name: sf.Name, number: num, index: index}
	var named, zigzag bool
	for _, option := range parts[1:] {
		switch {
		case option == "int64" && f.codec == nativeCodec:
			f.codec = int64Codec
		case option == "text" && f.codec == nativeCodec:
			f.codec = textCodec
		case option == "message" && f.codec == nativeCodec:
			f.codec = messageCodec
		case option == "zigzag" && !zigzag:
			zigzag = true
		case strings.HasPrefix(option, "name=") && !named:
			named = true
			f.name = strings.TrimPrefix(option, "name=")
		default:
			return field{}, fmt.Errorf("invalid or duplicate protobuf option %q", option)
		}
	}
	if !protoreflect.Name(f.name).IsValid() {
		return field{}, fmt.Errorf("invalid protobuf field name %q", f.name)
	}

	t := sf.Type
	if t.Kind() == reflect.Slice && t.Elem() != reflect.TypeFor[byte]() {
		f.repeated = true
		t = t.Elem()
	}
	pointer := t.Kind() == reflect.Pointer
	if pointer {
		t = t.Elem()
	}
	ptr := reflect.PointerTo(t)
	switch f.codec {
	case int64Codec:
		if !ptr.Implements(reflect.TypeFor[Int64Marshaler]()) || !ptr.Implements(reflect.TypeFor[Int64Unmarshaler]()) {
			return field{}, fmt.Errorf("int64 requires *%v to implement Int64Marshaler and Int64Unmarshaler", t)
		}
		f.kind = protoreflect.Int64Kind
	case textCodec:
		if !ptr.Implements(reflect.TypeFor[encoding.TextMarshaler]()) || !ptr.Implements(reflect.TypeFor[encoding.TextUnmarshaler]()) {
			return field{}, fmt.Errorf("text requires *%v to implement encoding.TextMarshaler and encoding.TextUnmarshaler", t)
		}
		f.kind = protoreflect.StringKind
		f.textAppender = ptr.Implements(reflect.TypeFor[encoding.TextAppender]())
		// Use the appender on a non-addressable value if no copy is needed or
		// if the marshaler would also require an addressable copy.
		f.textAppenderOnValue = f.textAppender &&
			(t.Implements(reflect.TypeFor[encoding.TextAppender]()) || !t.Implements(reflect.TypeFor[encoding.TextMarshaler]()))
	case messageCodec:
		codec, ok := reflect.TypeAssert[MessageCodec](reflect.New(t))
		if !ok {
			return field{}, fmt.Errorf("message requires *%v to implement MessageCodec", t)
		}
		name, path := codec.ProtoMessageType()
		if !protoreflect.FullName(name).IsValid() {
			return field{}, fmt.Errorf("invalid protobuf message name %q", name)
		}
		if !fs.ValidPath(path) || !strings.HasSuffix(path, ".proto") || strconv.Quote(path) != `"`+path+`"` {
			return field{}, fmt.Errorf("invalid protobuf import path %q", path)
		}
		f.imported = &importedMessage{name: name, path: path}
		f.kind = protoreflect.MessageKind
	case nativeCodec:
		f.kind = scalarKind(t)
	}
	switch {
	case f.codec == nativeCodec && t.Kind() == reflect.Struct:
		f.kind = protoreflect.MessageKind
		f.message, err = buildMessage(t, seen)
		if err != nil {
			return field{}, err
		}
	case f.kind == protoreflect.MessageKind:
		// Message fields already have presence and allow repeated pointers.
		if t.Size() == 0 {
			return field{}, fmt.Errorf("custom message type %v must have nonzero size to store a decoded value", t)
		}
	case f.kind == 0 || (pointer && f.repeated):
		return field{}, fmt.Errorf("unsupported field type %v", sf.Type)
	default:
		f.optional = pointer
	}

	if zigzag {
		switch f.kind {
		case protoreflect.Int32Kind:
			f.kind = protoreflect.Sint32Kind
		case protoreflect.Int64Kind:
			f.kind = protoreflect.Sint64Kind
		default:
			return field{}, errors.New("zigzag requires a signed integer")
		}
	}
	f.wire = f.wireType()
	return f, nil
}

func scalarKind(t reflect.Type) protoreflect.Kind {
	switch t.Kind() {
	case reflect.Bool:
		return protoreflect.BoolKind
	case reflect.Int8, reflect.Int16, reflect.Int32:
		return protoreflect.Int32Kind
	case reflect.Int, reflect.Int64:
		return protoreflect.Int64Kind
	case reflect.Uint8, reflect.Uint16, reflect.Uint32:
		return protoreflect.Uint32Kind
	case reflect.Uint, reflect.Uint64:
		return protoreflect.Uint64Kind
	case reflect.Float32:
		return protoreflect.FloatKind
	case reflect.Float64:
		return protoreflect.DoubleKind
	case reflect.String:
		return protoreflect.StringKind
	case reflect.Slice:
		if t.Elem() == reflect.TypeFor[byte]() {
			return protoreflect.BytesKind
		}
		return 0
	default:
		return 0
	}
}
