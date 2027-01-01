package protobuf

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"iter"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/prototext"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
)

type samplePair struct {
	a int64
	b int64
}

func (*samplePair) ProtoMessageType() (fullName, importPath string) {
	return "fixtures.metrics.Pair", "metrics/pair.proto"
}

func (p *samplePair) AppendProto(dst []byte) ([]byte, error) {
	if p.a != 0 {
		dst = protowire.AppendVarint(append(dst, 8), uint64(p.a)) //nolint:gosec // Preserve the int64 bit pattern.
	}
	if p.b != 0 {
		dst = protowire.AppendVarint(append(dst, 16), uint64(p.b)) //nolint:gosec // Preserve the int64 bit pattern.
	}
	return dst, nil
}

func (p *samplePair) UnmarshalProto(src []byte) error {
	for len(src) != 0 {
		num, typ, n := protowire.ConsumeField(src)
		if n < 0 {
			return protowire.ParseError(n)
		}
		if !num.IsValid() {
			return errors.New("invalid field number")
		}
		if num == 1 || num == 2 {
			if typ != protowire.VarintType {
				return errors.New("expected varint")
			}
			_, _, tag := protowire.ConsumeTag(src)
			value, _ := protowire.ConsumeVarint(src[tag:n])
			if num == 1 {
				p.a = int64(value) //nolint:gosec // Interpret the value as signed int64.
			} else {
				p.b = int64(value) //nolint:gosec // Interpret the value as signed int64.
			}
		}
		src = src[n:]
	}
	return nil
}

type checkedPair struct {
	pair    samplePair
	decodes int
}

func (*checkedPair) ProtoMessageType() (fullName, importPath string) {
	return "fixtures.audit.Pair", "audit/pair.proto"
}

func (p *checkedPair) AppendProto(dst []byte) ([]byte, error) {
	dst, _ = p.pair.AppendProto(dst)
	if p.pair.a == 7 {
		return dst, errors.New("reserved sample")
	}
	return dst, nil
}

func (p *checkedPair) UnmarshalProto(src []byte) error {
	p.decodes++
	if err := p.pair.UnmarshalProto(src); err != nil {
		return err
	}
	if p.pair.a == 7 {
		return errors.New("reserved sample")
	}
	return nil
}

type alternatePair struct{ samplePair }

func (*alternatePair) ProtoMessageType() (fullName, importPath string) {
	return "fixtures.metrics.Alternate", "metrics/pair.proto"
}

type conflictingPair struct{ samplePair }

func (*conflictingPair) ProtoMessageType() (fullName, importPath string) {
	return "fixtures.metrics.Pair", "other/pair.proto"
}

type codecEvent struct {
	First     samplePair     `protobuf:"1,message"`
	Checked   checkedPair    `protobuf:"2,message"`
	Maybe     *samplePair    `protobuf:"3,message"`
	Samples   []*samplePair  `protobuf:"4,message"`
	Alternate *alternatePair `protobuf:"5,message"`
}

type emptyCodec struct{}

func (*emptyCodec) ProtoMessageType() (fullName, importPath string) {
	return "fixtures.metrics.Pair", "metrics/pair.proto"
}

func (*emptyCodec) AppendProto(dst []byte) ([]byte, error) { return dst, nil }

func (*emptyCodec) UnmarshalProto([]byte) error { return nil }

type badCodecName struct{ samplePair }

func (*badCodecName) ProtoMessageType() (fullName, importPath string) {
	return "fixtures..Pair", "metrics/pair.proto"
}

type badCodecPath struct{ samplePair }

func (*badCodecPath) ProtoMessageType() (fullName, importPath string) {
	return "fixtures.metrics.Pair", "metrics/\"pair.proto"
}

type testMillis struct{ ms int64 } //nolint:recvcheck // Marshaling reads a value and unmarshaling updates its pointer.

func (m testMillis) MarshalProtoInt64() int64 { return m.ms }

func (m *testMillis) UnmarshalProtoInt64(n int64) error {
	if n == -1 {
		return errors.New("reserved millisecond")
	}
	m.ms = n
	return nil
}

type testCode []byte

func (c testCode) MarshalText() ([]byte, error) {
	if c == nil {
		return nil, nil
	}
	if string(c) == "!" {
		return nil, errors.New("reserved code")
	}
	return append([]byte{'x'}, c...), nil
}

func (c *testCode) UnmarshalText(b []byte) error {
	if len(b) == 0 {
		*c = nil
		return nil
	}
	if b[0] != 'x' {
		return errors.New("invalid code")
	}
	*c = bytes.Clone(b[1:])
	return nil
}

type pointerMillis testMillis

func (m *pointerMillis) MarshalProtoInt64() int64 { return m.ms }

func (m *pointerMillis) UnmarshalProtoInt64(n int64) error {
	return (*testMillis)(m).UnmarshalProtoInt64(n)
}

type pointerCode testCode

func (c *pointerCode) MarshalText() ([]byte, error) {
	return testCode(*c).MarshalText()
}

func (c *pointerCode) UnmarshalText(b []byte) error {
	return (*testCode)(c).UnmarshalText(b)
}

func (c *pointerCode) AppendText(b []byte) ([]byte, error) {
	return appendCode(*c).AppendText(b)
}

type appendCode testCode

func (c appendCode) MarshalText() ([]byte, error) {
	return c.AppendText(nil)
}

func (c appendCode) AppendText(b []byte) ([]byte, error) {
	if c == nil {
		return b, nil
	}
	b = append(b, 'x')
	if string(c) == "!" {
		return b, errors.New("reserved code")
	}
	return append(b, c...), nil
}

func (c *appendCode) UnmarshalText(b []byte) error {
	return (*testCode)(c).UnmarshalText(b)
}

type mixedAppendCode testCode //nolint:recvcheck // Value marshaling remains available when pointer appending needs a copy.

func (c mixedAppendCode) MarshalText() ([]byte, error) {
	return testCode(c).MarshalText()
}

func (c *mixedAppendCode) AppendText(b []byte) ([]byte, error) {
	return appendCode(*c).AppendText(b)
}

func (c *mixedAppendCode) UnmarshalText(b []byte) error {
	return (*testCode)(c).UnmarshalText(b)
}

type pointerEvent struct {
	Time pointerMillis `protobuf:"1,int64"`
	Code pointerCode   `protobuf:"2,text"`
}

// ScalarEvent shares a name with the external description test fixture.
type ScalarEvent struct {
	Time  testMillis   `protobuf:"1,int64"`
	Delta []testMillis `protobuf:"2,int64,zigzag"`
	At    *testMillis  `protobuf:"3,int64"`
	Code  testCode     `protobuf:"4,text"`
	Raw   testCode     `protobuf:"5"`
	Tags  []testCode   `protobuf:"6,text"`
}

type invalidInt64Codec struct {
	V string `protobuf:"1,int64"`
}
type invalidTextCodec struct {
	V string `protobuf:"1,text"`
}
type ambiguousCodec struct {
	V testCode `protobuf:"1,text,int64"`
}

type wireBytes []byte

type wireEvent struct {
	Detail       *wireDetail   `protobuf:"8,name=detail"`
	Counter      int32         `protobuf:"1,name=counter"`
	Delta        int64         `protobuf:"2,zigzag,name=delta"`
	Active       bool          `protobuf:"3,name=active"`
	Ratio        float32       `protobuf:"4,name=ratio"`
	Offset       float64       `protobuf:"5,name=offset"`
	Counts       []uint64      `protobuf:"6,name=counts"`
	Text         string        `protobuf:"7,name=text"`
	Messages     []*wireDetail `protobuf:"9,name=messages"`
	OptionalText *string       `protobuf:"10,name=optional_text"`
	Tags         [][]byte      `protobuf:"11,name=tags"`
	Empty        wireDetail    `protobuf:"12,name=empty"`
	Present      *wireBytes    `protobuf:"13,name=present"`
	Data         wireBytes     `protobuf:"14,name=data"`
	Omitted      string        `protobuf:"-"`
	Ignored      string
}

type wireDetail struct {
	Code uint32 `protobuf:"1,name=code"`
	Text string `protobuf:"2,name=text"`
}

type unknownEvent struct {
	Unknown  UnknownFields    `protobuf:",unknown"`
	Counter  int32            `protobuf:"1"`
	Detail   *unknownDetail   `protobuf:"8"`
	Messages []*unknownDetail `protobuf:"9"`
}

type unknownDetail struct {
	Code    uint32        `protobuf:"1"`
	Text    string        `protobuf:"2"`
	Unknown UnknownFields `protobuf:",unknown"`
}

type unknownOnly struct {
	Unknown UnknownFields `protobuf:",unknown"`
}

type recursiveEvent struct {
	Next *recursiveEvent `protobuf:"1"`
}

type sampleSet struct {
	Primary  *samplePair  `protobuf:"1,message,name=primary"`
	Baseline samplePair   `protobuf:"2,message,name=baseline"`
	Samples  []samplePair `protobuf:"3,message,name=samples"`
}

// Match the CAIC system statistics wire shape without importing a consumer.
// Model a full five-minute active window on an eight-CPU host.
type statsWindow struct {
	Samples []statsSample `protobuf:"1"`
	Error   string        `protobuf:"2"`
}

type statsSample struct {
	Time      testMillis `protobuf:"1,int64"`
	CPUs      []statsCPU `protobuf:"2"`
	MemUsed   uint64     `protobuf:"3"`
	MemTotal  uint64     `protobuf:"4"`
	MemPerc   float64    `protobuf:"5"`
	NetRx     uint64     `protobuf:"6"`
	NetTx     uint64     `protobuf:"7"`
	DiskUsed  uint64     `protobuf:"8"`
	DiskTotal uint64     `protobuf:"9"`
}

type statsCPU struct {
	ID        string  `protobuf:"1"`
	UsagePerc float64 `protobuf:"2"`
}

// Repeated and unique four-byte IDs provide baselines for string caching.
// Omitting IDs measures their cost while keeping the same nested messages.
type statsIDs string

const (
	repeatedIDs statsIDs = "full"
	uniqueIDs   statsIDs = "uniqueIDs"
	withoutIDs  statsIDs = "withoutIDs"
)

func FuzzWireCompatibility(f *testing.F) {
	md := wireDescriptor(f, "wireEvent")

	f.Add([]byte{})
	for _, c := range validWireCases() {
		f.Add(c.wire)
	}
	for _, c := range malformedVarintCases() {
		f.Add(c.wire)
	}
	f.Add([]byte{
		0x08, 0xe5, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x01, // Negative counter.
		0x10, 0x21, 0x18, 0x02, // Zigzag delta and noncanonical true.
		0x3a, 0x05, 'c', 'a', 'f', 0xc3, 0xa9, // Multibyte text.
		0x52, 0x01, 'x', 0x52, 0x00, // Optional text overwritten with explicit default.
		0x62, 0x02, 0x08, 0x04, 0x72, 0x03, 1, 2, 3, // Value submessage and bytes.
	})
	f.Add([]byte{0x25, 0, 0, 0, 0x80, 0x29, 0, 0, 0, 0, 0, 0, 0, 0x80})       // Signed zeros.
	f.Add([]byte{0x25, 1, 0, 0x80, 0x7f, 0x29, 0, 0, 0, 0, 0, 0, 0xf0, 0xff}) // NaN and negative infinity.
	f.Add([]byte{0x25, 0, 0, 0x80, 0x7f, 0x29, 1, 0, 0, 0, 0, 0, 0xf0, 0x7f}) // Positive infinity and NaN.
	f.Add([]byte{0x08, 1, 0x32, 2, 0, 0x80})                                  // Truncated packed element.
	f.Add([]byte{0x42, 1, 0x08})                                              // Truncated submessage field.
	f.Add([]byte{0x3a, 1, 0xff})                                              // Invalid UTF-8.
	f.Add([]byte{0x0a, 1, 1})                                                 // Wrong wire type for a known field.
	f.Add([]byte{0x42, 2, 0x0a, 0})                                           // Wrong wire type inside a known submessage.
	f.Add([]byte{0x80, 0x80, 0x80, 0x80, 0x10, 1})                            // Field number above the wire limit.

	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) > 4096 {
			return
		}
		_, _ = checkWireCompatibility(t, b, md)
	})
}

func FuzzMessageCodecWireCompatibility(f *testing.F) {
	msg := descriptorMessage(f, importedCodecDescriptors(f), "sampleSet")
	f.Add([]byte{})
	f.Add([]byte{0x0a, 0, 0x12, 0, 0x1a, 0})            // Present zero and repeated zero messages.
	f.Add([]byte{0x0a, 2, 8, 1, 0x0a, 2, 0x10, 7})      // Merge disjoint parts of a message.
	f.Add([]byte{0x12, 2, 0x10, 1, 0x12, 2, 8, 2})      // Merge the value field too.
	f.Add([]byte{0x1a, 1, 8})                           // Truncated field.
	f.Add([]byte{0x1a, 2, 0x12, 0})                     // Wrong wire type for known field.
	f.Add([]byte{0x1a, 2, 0x18, 1})                     // Unknown field inside a message.
	f.Add([]byte{0x0a, 1, 8, 0x0a, 5, 29, 8, 1, 16, 1}) // One occurrence is malformed in isolation.

	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) > 4096 {
			return
		}
		ref := dynamicpb.NewMessage(msg)
		opt := proto.UnmarshalOptions{DiscardUnknown: true}
		refErr := opt.Unmarshal(b, ref)
		strict := refErr == nil && rejectsWireTag(b, msg)
		previous := sampleSet{
			Primary:  &samplePair{a: 1},
			Baseline: samplePair{a: 2},
			Samples:  []samplePair{{a: 3}},
		}
		got := sampleSet{
			Primary:  new(*previous.Primary),
			Baseline: previous.Baseline,
			Samples:  slices.Clone(previous.Samples),
		}
		err := Unmarshal(b, &got)
		if (err != nil) != (refErr != nil || strict) {
			t.Fatalf("Unmarshal(%x) = %v, reference = %v, stricter wire rules = %t", b, err, refErr, strict)
		}
		if err != nil {
			if !reflect.DeepEqual(got, previous) {
				t.Fatalf("Unmarshal(%x) changed destination on error: %+v", b, got)
			}
			return
		}
		encoded, err := Append(nil, &got)
		if err != nil {
			t.Fatal(err)
		}
		// The non-pointer baseline field always encodes, even if absent on input.
		ref.Mutable(msg.Fields().ByNumber(2))
		want, err := (proto.MarshalOptions{Deterministic: true}).Marshal(ref)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(encoded, want) {
			t.Fatalf("Append after Unmarshal(%x) = %x, reference = %x", b, encoded, want)
		}
	})
}

func TestUnknownFields(t *testing.T) {
	t.Parallel()
	t.Run("Iter", func(t *testing.T) {
		t.Parallel()
		u := UnknownFields{0x18, 5}
		n := 0
		for f, err := range u.Iter() {
			if err != nil || f.Number != 3 || len(f.Value) != 1 || &f.Value[0] != &u[1] {
				t.Fatalf("Iter = %v, %v", f, err)
			}
			n++
		}
		if n != 1 {
			t.Fatalf("got %d fields, want one", n)
		}
	})
	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		t.Run("round trip", func(t *testing.T) {
			t.Parallel()
			b := []byte{
				0x7b, 0x08, 7, 0x7c, // Unknown group containing a field numbered like Counter.
				0x42, 4, 0x18, 5, 0x08, 7, // First Detail occurrence, with unknown field before Code.
				0x08, 5, // Counter.
				0x42, 6, 0x12, 1, 'a', 0x18, 0x82, 0, // Second Detail occurrence, with an overlong unknown varint.
				0x4a, 3, 0x22, 1, 0xff, // First repeated message, with unknown bytes.
				0x4a, 5, 0x25, 0x12, 0x34, 0x56, 0x78, // Second repeated message, with unknown fixed32.
				0x81, 1, 0, 1, 2, 3, 4, 5, 6, 7, // Unknown fixed64.
				0xf8, 0, 0x81, 0, // Unknown field 15 again, with an overlong tag and value.
			}
			md := wireDescriptor(t, "wireEvent")
			ref := dynamicpb.NewMessage(md)
			if err := proto.Unmarshal(b, ref); err != nil {
				t.Fatal(err)
			}
			var kept unknownEvent
			if err := Unmarshal(b, &kept); err != nil {
				t.Fatal(err)
			}
			clear(b)
			want := unknownEvent{
				Counter: 5,
				Detail:  &unknownDetail{Code: 7, Text: "a", Unknown: UnknownFields{0x18, 5, 0x18, 0x82, 0}},
				Messages: []*unknownDetail{
					{Unknown: UnknownFields{0x22, 1, 0xff}},
					{Unknown: UnknownFields{0x25, 0x12, 0x34, 0x56, 0x78}},
				},
				Unknown: UnknownFields{0x7b, 0x08, 7, 0x7c, 0x81, 1, 0, 1, 2, 3, 4, 5, 6, 7, 0xf8, 0, 0x81, 0},
			}
			if !reflect.DeepEqual(kept, want) {
				t.Fatalf("Unmarshal = %+v, want %+v", kept, want)
			}
			encoded, err := Append(nil, &kept)
			if err != nil {
				t.Fatal(err)
			}
			wantWire := []byte{
				0x08, 5,
				0x42, 10, 0x08, 7, 0x12, 1, 'a', 0x18, 5, 0x18, 0x82, 0,
				0x4a, 3, 0x22, 1, 0xff,
				0x4a, 5, 0x25, 0x12, 0x34, 0x56, 0x78,
				0x7b, 0x08, 7, 0x7c, 0x81, 1, 0, 1, 2, 3, 4, 5, 6, 7, 0xf8, 0, 0x81, 0,
			}
			if !bytes.Equal(encoded, wantWire) {
				t.Fatalf("Append = %x, want %x", encoded, wantWire)
			}
			out := dynamicpb.NewMessage(md)
			if err := proto.Unmarshal(encoded, out); err != nil {
				t.Fatal(err)
			}
			if !proto.Equal(out, ref) {
				t.Fatalf("official runtime decoded round trip as %v, want %v", out, ref)
			}
			if err := Unmarshal(nil, &kept); err != nil || !reflect.DeepEqual(kept, unknownEvent{}) {
				t.Fatalf("Unmarshal of empty input = %+v, %v", kept, err)
			}
		})
		t.Run("unknown only", func(t *testing.T) {
			t.Parallel()
			const wantSchema = "syntax = \"proto3\";\n\nmessage unknownOnly {\n}\n"
			if s, err := Schema[unknownOnly](); err != nil || s != wantSchema {
				t.Fatalf("Schema = %q, %v, want %q", s, err, wantSchema)
			}
			b := []byte{0x08, 5}
			var got unknownOnly
			if err := Unmarshal(b, &got); err != nil {
				t.Fatal(err)
			}
			encoded, err := Append(nil, got)
			if err != nil || !bytes.Equal(encoded, b) {
				t.Fatalf("Append = %x, %v, want %x", encoded, err, b)
			}
		})
	})
	t.Run("error", func(t *testing.T) {
		t.Parallel()
		t.Run("invalid retained data", func(t *testing.T) {
			t.Parallel()
			for _, c := range []struct {
				name string
				b    UnknownFields
			}{
				{name: "truncated value", b: UnknownFields{0x78}},
				{name: "unmatched group", b: UnknownFields{0x7b, 0x08, 7}},
				{name: "invalid field number", b: UnknownFields{0, 1}},
				{name: "known field", b: UnknownFields{0x08, 5}},
				{name: "known field with a different wire type", b: UnknownFields{0x0a, 0}},
			} {
				t.Run(c.name, func(t *testing.T) {
					t.Parallel()
					prefix := []byte{0xff}
					got, err := Append(prefix, unknownEvent{Counter: 7, Unknown: c.b})
					if err == nil || !bytes.Equal(got, []byte{0xff}) {
						t.Fatalf("Append = %x, %v, want original prefix and an error", got, err)
					}
				})
			}
		})
		t.Run("invalid input preserves destination", func(t *testing.T) {
			t.Parallel()
			for _, c := range []struct {
				name string
				b    []byte
				err  string
			}{
				{name: "truncated unknown field", b: []byte{0x78}, err: "unexpected EOF"},
				{name: "known field with a different wire type", b: []byte{0x0a, 0}, err: "Counter: wire type 2, expected 0"},
			} {
				t.Run(c.name, func(t *testing.T) {
					t.Parallel()
					b := append([]byte{0x08, 5, 0x78, 1}, c.b...)
					got := unknownEvent{Counter: 7, Unknown: UnknownFields{0x78, 2}}
					checkErrorContains(t, Unmarshal(b, &got), c.err)
					want := unknownEvent{Counter: 7, Unknown: UnknownFields{0x78, 2}}
					if !reflect.DeepEqual(got, want) {
						t.Fatalf("Unmarshal changed destination to %+v, want %+v", got, want)
					}
				})
			}
		})
	})
}

func TestAppend(t *testing.T) {
	t.Parallel()
	type textEvent struct {
		Codes []appendCode `protobuf:"1,text"`
	}
	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		t.Run("imported messages", func(t *testing.T) {
			t.Parallel()
			in := codecEvent{Checked: checkedPair{pair: samplePair{b: 25}, decodes: 1}, Samples: []*samplePair{{}}}
			// Value fields and the repeated zero element encode as messages.
			want := []byte{10, 0, 18, 2, 16, 25, 34, 0}
			for _, v := range []any{in, &in} {
				got, err := Append(nil, v)
				if err != nil || !bytes.Equal(got, want) {
					t.Fatalf("Append(%T) = %x, %v, want %x", v, got, err, want)
				}
			}
			in.Maybe = &samplePair{}
			data, err := Append(nil, &in)
			if err != nil {
				t.Fatal(err)
			}
			var got codecEvent
			if err := Unmarshal(data, &got); err != nil || !reflect.DeepEqual(got, in) {
				t.Fatalf("Unmarshal = %+v, %v, want %+v", got, err, in)
			}
		})
		t.Run("pointer receiver codecs", func(t *testing.T) {
			t.Parallel()
			type batch struct {
				Event  pointerEvent    `protobuf:"1"`
				At     *pointerMillis  `protobuf:"2,int64"`
				Tag    *pointerCode    `protobuf:"3,text"`
				Deltas []pointerMillis `protobuf:"4,int64,zigzag"`
				Tags   []pointerCode   `protobuf:"5,text"`
			}
			v := batch{
				Event: pointerEvent{Time: pointerMillis{150}, Code: pointerCode("a")},
				At:    &pointerMillis{}, Tag: new(pointerCode),
				Deltas: []pointerMillis{{-2}, {0}}, Tags: []pointerCode{{'b'}, nil},
			}
			want := []byte{10, 7, 8, 150, 1, 18, 2, 'x', 'a', 16, 0, 26, 0, 34, 2, 3, 0, 42, 2, 'x', 'b', 42, 0}
			for _, input := range []any{v, &v} {
				got, err := Append(nil, input)
				if err != nil || !bytes.Equal(got, want) {
					t.Fatalf("Append(%T) = %x, %v, want %x", input, got, err, want)
				}
			}
			var got batch
			if err := Unmarshal(want, &got); err != nil || !reflect.DeepEqual(got, v) {
				t.Fatalf("Unmarshal = %+v, %v, want %+v", got, err, v)
			}
		})
		t.Run("custom scalars", func(t *testing.T) {
			t.Parallel()
			v := ScalarEvent{Time: testMillis{150}, Delta: []testMillis{{-2}, {0}}, At: &testMillis{}, Code: testCode("a"), Raw: testCode("a"), Tags: []testCode{{'b'}, {}}}
			want := []byte{8, 150, 1, 18, 2, 3, 0, 24, 0, 34, 2, 'x', 'a', 42, 1, 'a', 50, 2, 'x', 'b', 50, 1, 'x'}
			for _, input := range []any{v, &v} {
				got, err := Append(nil, input)
				if err != nil || !bytes.Equal(got, want) {
					t.Fatalf("Append(%T) = %x, %v, want %x", input, got, err, want)
				}
			}
			// An empty custom code encodes as "x", while empty native bytes are omitted.
			if b, err := Append(nil, ScalarEvent{Code: testCode{}, Raw: testCode{}}); err != nil || !bytes.Equal(b, []byte{34, 1, 'x'}) {
				t.Fatalf("empty code and raw bytes = %x, %v", b, err)
			}
			if b, err := Append(nil, ScalarEvent{}); err != nil || len(b) != 0 {
				t.Fatalf("zero = %x, %v", b, err)
			}
		})
		t.Run("text appender framing", func(t *testing.T) {
			t.Parallel()
			c := appendCode(strings.Repeat("a", 125) + "é")
			v := textEvent{Codes: []appendCode{nil, c}}
			want := append([]byte{0xff, 10, 0, 10, 128, 1, 'x'}, c...)
			for _, size := range []int{1, len(want)} {
				b := make([]byte, 1, size)
				b[0] = 0xff
				got, err := Append(b, v)
				if err != nil || !bytes.Equal(got, want) {
					t.Fatalf("Append with capacity %d = %x, %v, want %x", size, got, err, want)
				}
				var out textEvent
				if err := Unmarshal(got[1:], &out); err != nil || !reflect.DeepEqual(out, v) {
					t.Fatalf("Unmarshal = %+v, %v, want %+v", out, err, v)
				}
			}
		})
		t.Run("protoc", func(t *testing.T) {
			t.Parallel()
			want, v := wireFixture(t)
			v.Ignored = "not serialized"
			v.Omitted = "not serialized"
			got, err := Append(nil, &v)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("Append = %x, want %x", got, want)
			}
		})
		t.Run("multibyte length prefixes", func(t *testing.T) {
			t.Parallel()
			type largeEvent struct {
				Detail wireDetail `protobuf:"1"`
				Counts []int32    `protobuf:"2"`
			}
			b, err := Append(nil, largeEvent{Detail: wireDetail{Text: strings.Repeat("x", 128)}, Counts: make([]int32, 130)})
			if err != nil {
				t.Fatal(err)
			}
			// The submessage occupies 131 bytes and packed counts occupy 130.
			want := append([]byte{0x0a, 0x83, 0x01, 0x12, 0x80, 0x01}, bytes.Repeat([]byte("x"), 128)...)
			want = append(want, 0x12, 0x82, 0x01)
			want = append(want, make([]byte, 130)...)
			if !bytes.Equal(b, want) {
				t.Fatalf("Append = %x, want %x", b, want)
			}
		})
		t.Run("non-empty destination", func(t *testing.T) {
			t.Parallel()
			got, err := Append([]byte{0xff}, wireDetail{Code: 42})
			if err != nil || !bytes.Equal(got, []byte{0xff, 0x08, 0x2a}) {
				t.Fatalf("Append = %x, %v", got, err)
			}
		})
	})
	t.Run("error", func(t *testing.T) {
		t.Parallel()
		type labeledEvent struct {
			Labels []string `protobuf:"1"`
		}
		var cycle recursiveEvent
		cycle.Next = &cycle
		for _, c := range []struct {
			name string
			v    any
			err  string
		}{
			{name: "message marshal error", v: codecEvent{Checked: checkedPair{pair: samplePair{a: 7}}}, err: "Checked: reserved sample"},
			{name: "nil repeated imported message", v: codecEvent{Samples: []*samplePair{nil}}, err: "Samples: nil message at index 0"},
			{name: "text marshal error", v: ScalarEvent{Time: testMillis{2}, Code: testCode("!")}, err: "Code: reserved code"},
			{name: "invalid custom UTF-8", v: ScalarEvent{Tags: []testCode{{0xff}}}, err: "Tags: invalid UTF-8"},
			{name: "text appender error", v: textEvent{Codes: []appendCode{appendCode("ok"), appendCode("!")}}, err: "Codes: reserved code"},
			{name: "invalid text appender UTF-8", v: textEvent{Codes: []appendCode{appendCode("ok"), {0xff}}}, err: "Codes: invalid UTF-8"},
			{name: "nil message", v: (*wireDetail)(nil), err: "expected a named struct or non-nil pointer"},
			{name: "non-message value", v: true, err: "not a named struct"},
			{name: "cyclic message", v: &cycle, err: "message nesting exceeds 100"},
			{name: "nil repeated message", v: wireEvent{Messages: []*wireDetail{nil}}, err: "messages: nil message at index 0"},
			{name: "invalid repeated string after a valid element", v: labeledEvent{Labels: []string{"ok", "\xff"}}, err: "Labels: invalid UTF-8"},
		} {
			t.Run(c.name, func(t *testing.T) {
				t.Parallel()
				b := make([]byte, 1, 32)
				b[0] = 0xff
				got, err := Append(b, c.v)
				checkErrorContains(t, err, c.err)
				if !bytes.Equal(got, []byte{0xff}) {
					t.Fatalf("Append returned %x, want the original prefix ff", got)
				}
			})
		}
	})
}

func TestUnmarshal(t *testing.T) {
	t.Parallel()
	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		t.Run("merge imported message fragments", func(t *testing.T) {
			t.Parallel()
			type nestedCodecs struct {
				Event codecEvent   `protobuf:"1"`
				Rows  []codecEvent `protobuf:"2"`
			}
			// The first occurrence has a reserved value. A later occurrence
			// replaces it and preserves b. Decode each merged field once.
			var data RawMessage
			data = protowire.AppendBytes(append(data, 10), []byte{18, 4, 8, 7, 16, 3})
			data = protowire.AppendBytes(append(data, 18), []byte{18, 2, 8, 2})
			data = protowire.AppendBytes(append(data, 10), nil)
			data = protowire.AppendBytes(append(data, 18), []byte{18, 2, 16, 4})
			data = protowire.AppendBytes(append(data, 10), []byte{18, 2, 8, 0, 18, 0})
			want := nestedCodecs{
				Event: codecEvent{Checked: checkedPair{pair: samplePair{b: 3}, decodes: 1}},
				Rows:  []codecEvent{{Checked: checkedPair{pair: samplePair{a: 2}, decodes: 1}}, {Checked: checkedPair{pair: samplePair{b: 4}, decodes: 1}}},
			}
			var got nestedCodecs
			if err := Unmarshal(data, &got); err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("Unmarshal = %+v, %v, want %+v", got, err, want)
			}
			got.Rows = nil
			if present, err := data.DecodeField(2, &got); !present || err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("DecodeField = %+v, %v, %v, want %+v", got, present, err, want)
			}
			got.Event.Checked = checkedPair{pair: samplePair{a: 9}}
			if present, err := data.DecodeField(1, &got); !present || err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("DecodeField = %+v, %v, %v, want %+v", got, present, err, want)
			}
		})
		t.Run("wide imported message", func(t *testing.T) {
			t.Parallel()
			type imports struct {
				A    samplePair   `protobuf:"1,message"`
				B    samplePair   `protobuf:"2,message"`
				C    samplePair   `protobuf:"3,message"`
				D    samplePair   `protobuf:"4,message"`
				E    samplePair   `protobuf:"5,message"`
				F    samplePair   `protobuf:"6,message"`
				G    samplePair   `protobuf:"7,message"`
				H    samplePair   `protobuf:"8,message"`
				I    samplePair   `protobuf:"9,message"`
				Rows []codecEvent `protobuf:"10"`
			}
			var data []byte
			for i := range 9 {
				data = protowire.AppendTag(data, protowire.Number(i+1), protowire.BytesType)
				data = protowire.AppendBytes(data, []byte{8, byte(i + 1)})
			}
			data = append(data, 82, 4, 18, 2, 8, 2, 82, 4, 18, 2, 16, 4, 74, 2, 16, 3)
			var got imports
			if err := Unmarshal(data, &got); err != nil {
				t.Fatal(err)
			}
			want := imports{
				A: samplePair{a: 1}, B: samplePair{a: 2}, C: samplePair{a: 3},
				D: samplePair{a: 4}, E: samplePair{a: 5}, F: samplePair{a: 6},
				G: samplePair{a: 7}, H: samplePair{a: 8}, I: samplePair{a: 9, b: 3},
				Rows: []codecEvent{{Checked: checkedPair{pair: samplePair{a: 2}, decodes: 1}}, {Checked: checkedPair{pair: samplePair{b: 4}, decodes: 1}}},
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("Unmarshal = %+v, want %+v", got, want)
			}
		})
		t.Run("custom scalars", func(t *testing.T) {
			t.Parallel()
			data := []byte{8, 150, 1, 18, 2, 3, 0, 16, 4, 24, 0, 34, 2, 'x', 'a', 42, 1, 'a', 50, 2, 'x', 'b', 50, 1, 'x'}
			want := ScalarEvent{Time: testMillis{150}, Delta: []testMillis{{-2}, {0}, {2}}, At: &testMillis{}, Code: testCode("a"), Raw: testCode("a"), Tags: []testCode{{'b'}, {}}}
			var got ScalarEvent
			if err := Unmarshal(data, &got); err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("Unmarshal = %+v, %v, want %+v", got, err, want)
			}
		})
		t.Run("protoc", func(t *testing.T) {
			t.Parallel()
			b, want := wireFixture(t)
			got := wireEvent{Ignored: "old", Omitted: "old"}
			if err := Unmarshal(b, &got); err != nil {
				t.Fatal(err)
			}
			clear(b)
			if !reflect.DeepEqual(got, want) || !math.Signbit(got.Offset) {
				t.Fatalf("Unmarshal = %+v, want %+v", got, want)
			}
		})
		t.Run("merged messages and mixed repeated encodings", func(t *testing.T) {
			t.Parallel()
			type oldEvent struct {
				Detail *wireDetail `protobuf:"1"`
				Counts []int32     `protobuf:"2"`
			}
			b := []byte{
				0x0a, 0x02, 0x08, 0x05, // Detail code = 5
				0x0a, 0x03, 0x12, 0x01, 'x', // Detail text = x
				0x10, 0x01, // Unpacked count of 1
				0x12, 0x03, 0x00, 0x96, 0x01, // Packed counts of 0 and 150
				0x4b, 0x08, 0x07, 0x4c, // Unknown group
				0x10, 0x02, // Unpacked count of 2
				0x50, 0x01, // Unknown varint
			}
			var got oldEvent
			if err := Unmarshal(b, &got); err != nil {
				t.Fatal(err)
			}
			want := oldEvent{Detail: &wireDetail{Code: 5, Text: "x"}, Counts: []int32{1, 0, 150, 2}}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("Unmarshal = %+v, want %+v", got, want)
			}
		})
		t.Run("added field reads as zero", func(t *testing.T) {
			t.Parallel()
			got := wireDetail{Code: 99, Text: "old"}
			if err := Unmarshal([]byte{0x08, 0x05}, &got); err != nil || got != (wireDetail{Code: 5}) {
				t.Fatalf("Unmarshal = %+v, %v", got, err)
			}
		})
		t.Run("minimum signed widths", func(t *testing.T) {
			t.Parallel()
			type signedEvent struct {
				Delta   int32 `protobuf:"1,zigzag"`
				Counter int64 `protobuf:"2"`
			}
			data := []byte{
				0x08, 0xff, 0xff, 0xff, 0xff, 0x0f, // sint32 minimum
				0x10, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x01, // int64 minimum
			}
			var got signedEvent
			want := signedEvent{Delta: math.MinInt32, Counter: math.MinInt64}
			if err := Unmarshal(data, &got); err != nil || got != want {
				t.Fatalf("Unmarshal = %+v, %v, want %+v", got, err, want)
			}
		})
		t.Run("sint32 wire width and packing", func(t *testing.T) {
			t.Parallel()
			type zigzagValues struct {
				Deltas []int32 `protobuf:"1,zigzag"`
			}
			// Bits above the 32-bit wire width are discarded before zigzag
			// decoding, in both unpacked and packed occurrences.
			b := protowire.AppendVarint([]byte{0x08}, 1<<32|1)
			packed := protowire.AppendVarint(nil, math.MaxUint32)
			packed = protowire.AppendVarint(packed, 1<<32)
			packed = protowire.AppendVarint(packed, math.MaxUint32-1)
			b = protowire.AppendBytes(append(b, 0x0a), packed)
			b = protowire.AppendVarint(append(b, 0x08), 2)

			md := wireDescriptor(t, "zigzagValues")
			ref := dynamicpb.NewMessage(md)
			if err := proto.Unmarshal(b, ref); err != nil {
				t.Fatal(err)
			}
			list := ref.Get(md.Fields().ByNumber(1)).List()
			want := make([]int32, list.Len())
			for i := range want {
				want[i] = int32(list.Get(i).Int()) //nolint:gosec // The descriptor specifies sint32.
			}
			var got zigzagValues
			if err := Unmarshal(b, &got); err != nil || !slices.Equal(got.Deltas, want) {
				t.Fatalf("Unmarshal(%x) = %v, %v, official runtime = %v", b, got.Deltas, err, want)
			}
			encoded, err := Append(nil, &got)
			if err != nil {
				t.Fatal(err)
			}
			canonical, err := proto.Marshal(ref)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(encoded, canonical) {
				t.Fatalf("Append = %x, official runtime = %x", encoded, canonical)
			}
		})
	})
	t.Run("error", func(t *testing.T) {
		t.Parallel()
		t.Run("message decode errors preserve destination", func(t *testing.T) {
			t.Parallel()
			want := codecEvent{
				First:   samplePair{a: 10},
				Checked: checkedPair{pair: samplePair{a: 3}},
				Maybe:   &samplePair{a: 9},
			}
			for _, tc := range []struct {
				data RawMessage
				err  string
			}{
				{RawMessage{18, 2, 8, 7}, "reserved sample"},
				{RawMessage{18, 4, 8, 1, 16, 128}, "unexpected EOF"},
				{RawMessage{18, 2, 10, 0}, "expected varint"},
				{RawMessage{18, 1, 8, 18, 5, 29, 8, 1, 16, 1}, "unexpected EOF"}, // The joined payload appears valid.
			} {
				got := want
				err := Unmarshal(tc.data, &got)
				checkErrorContains(t, err, tc.err)
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("Unmarshal(%x) changed destination to %+v", tc.data, got)
				}
				present, err := tc.data.DecodeField(2, &got)
				checkErrorContains(t, err, tc.err)
				if present || !reflect.DeepEqual(got, want) {
					t.Fatalf("DecodeField(%x) = %+v, %v, %v", tc.data, got, present, err)
				}
			}
		})
		t.Run("custom scalars preserve destination", func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				data []byte
				want string
			}{
				{[]byte{8, 1, 18, 1, 1}, "Delta: reserved millisecond"},
				{[]byte{8, 1, 34, 1, '!'}, "Code: invalid code"},
				{[]byte{8, 1, 34, 1, 0xff}, "Code: invalid UTF-8"},
			} {
				got := ScalarEvent{Code: testCode("kept")}
				checkErrorContains(t, Unmarshal(tc.data, &got), tc.want)
				if !reflect.DeepEqual(got, ScalarEvent{Code: testCode("kept")}) {
					t.Fatalf("destination changed to %+v", got)
				}
			}
		})
		t.Run("invalid destination", func(t *testing.T) {
			t.Parallel()
			checkErrorContains(t, Unmarshal(nil, (*wireDetail)(nil)), "expected a non-nil pointer")
			var dst bool
			checkErrorContains(t, Unmarshal(nil, &dst), "not a named struct")
		})
		t.Run("truncated wire data leaves destination intact", func(t *testing.T) {
			t.Parallel()
			for _, c := range []struct {
				name string
				wire []byte
			}{
				{name: "field tag", wire: []byte{0x80}},
				{name: "unknown field value", wire: []byte{0x78}},
				{name: "packed field body", wire: []byte{0x32, 2, 0}},
				{name: "packed field element", wire: []byte{0x32, 2, 0, 0x80}},
				{name: "float32 value", wire: []byte{0x25, 0}},
				{name: "float64 value", wire: []byte{0x29, 0}},
				{name: "submessage body", wire: []byte{0x42, 2, 0x08}},
				{name: "submessage field value", wire: []byte{0x42, 1, 0x08}},
			} {
				t.Run(c.name, func(t *testing.T) {
					t.Parallel()
					b := append([]byte{0x08, 1}, c.wire...)
					got := wireEvent{Counter: 7, Detail: &wireDetail{Code: 99, Text: "old"}}
					want := wireEvent{Counter: 7, Detail: &wireDetail{Code: 99, Text: "old"}}
					if err := Unmarshal(b, &got); !errors.Is(err, io.ErrUnexpectedEOF) {
						t.Fatalf("Unmarshal returned %v, want io.ErrUnexpectedEOF", err)
					}
					if !reflect.DeepEqual(got, want) {
						t.Fatalf("Unmarshal changed the destination to %+v, want %+v", got, want)
					}
				})
			}
		})
		t.Run("field number exceeds protobuf limit", func(t *testing.T) {
			t.Parallel()
			var got wireDetail
			// Field number 2^29, one above the wire limit, followed by value 1.
			err := Unmarshal([]byte{0x80, 0x80, 0x80, 0x80, 0x10, 1}, &got)
			checkErrorContains(t, err, "invalid field number 536870912")
		})
		t.Run("invalid UTF-8", func(t *testing.T) {
			t.Parallel()
			var got wireDetail
			err := Unmarshal([]byte{0x12, 0x01, 0xff}, &got)
			checkErrorContains(t, err, "text: invalid UTF-8")
		})
		t.Run("narrow integer overflow", func(t *testing.T) {
			t.Parallel()
			type narrowEvent struct {
				Code  int8  `protobuf:"1"`
				Count uint8 `protobuf:"2"`
			}
			var got narrowEvent
			err := Unmarshal([]byte{0x08, 0x80, 0x01}, &got)
			checkErrorContains(t, err, "Code: value 128 overflows int8")
			err = Unmarshal([]byte{0x10, 0x80, 0x02}, &got)
			checkErrorContains(t, err, "Count: value 256 overflows uint8")
		})
		t.Run("excessive nesting", func(t *testing.T) {
			t.Parallel()
			var b []byte
			for range 120 {
				b = protowire.AppendBytes([]byte{0x0a}, b)
			}
			var got recursiveEvent
			checkErrorContains(t, Unmarshal(b, &got), "message nesting exceeds 100")
		})
		t.Run("wrong wire types leave destination intact", func(t *testing.T) {
			t.Parallel()
			type mismatchEvent struct {
				Code    uint32        `protobuf:"1"`
				Details []*wireDetail `protobuf:"3"`
				Text    string        `protobuf:"4"`
			}
			cases := []struct {
				name string
				wire []byte
				err  string
			}{
				{name: "packed for singular scalar", wire: []byte{0x0a, 1, 1}, err: "Code: wire type 2, expected 0"},
				{name: "varint after valid repeated message", wire: []byte{0x1a, 2, 0x08, 5, 0x18, 1}, err: "Details: wire type 0, expected 2"},
			}
			for _, c := range cases {
				t.Run(c.name, func(t *testing.T) {
					t.Parallel()
					b := append([]byte{0x22, 3, 'n', 'e', 'w'}, c.wire...)
					want := mismatchEvent{Code: 7, Text: "old"}
					got := want
					checkErrorContains(t, Unmarshal(b, &got), c.err)
					if !reflect.DeepEqual(got, want) {
						t.Fatalf("Unmarshal changed the destination to %+v, want %+v", got, want)
					}
				})
			}
		})
	})
}

func TestSchema(t *testing.T) {
	t.Parallel()
	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		t.Run("custom scalars", func(t *testing.T) {
			t.Parallel()
			const want = `syntax = "proto3";

message ScalarEvent {
  int64 Time = 1;
  repeated sint64 Delta = 2;
  optional int64 At = 3;
  string Code = 4;
  bytes Raw = 5;
  repeated string Tags = 6;
}
`
			if got, err := Schema[ScalarEvent](); err != nil || got != want {
				t.Fatalf("schema = %q, %v, want %q", got, err, want)
			}
		})
		type schemaChild struct {
			Valid bool `protobuf:"1,name=valid"`
		}
		type schemaRoot struct {
			Children []schemaChild `protobuf:"12,name=children"`
			Parent   *schemaRoot   `protobuf:"11,name=parent"`
			Delta    *int32        `protobuf:"5,name=delta,zigzag"`
			IDs      []uint64      `protobuf:"1"`
			Cache    string        `protobuf:"-"`
			Local    string
		}
		const want = `syntax = "proto3";

message schemaRoot {
  repeated uint64 IDs = 1;
  optional sint32 delta = 5;
  .schemaRoot parent = 11;
  repeated .schemaChild children = 12;
}

message schemaChild {
  bool valid = 1;
}
`
		got, err := Schema[schemaRoot]()
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("Schema:\n%s\nwant:\n%s", got, want)
		}
		t.Run("imported messages", func(t *testing.T) {
			t.Parallel()
			d, err := Describe(reflect.TypeFor[codecEvent]())
			if err != nil {
				t.Fatal(err)
			}
			msgs := slices.Collect(d.Messages())
			if len(msgs) != 1 || msgs[0].Type != reflect.TypeFor[codecEvent]() {
				t.Fatalf("Messages = %+v, want only codecEvent", msgs)
			}
			fields := slices.Collect(msgs[0].Fields())
			want := FieldDescription{
				Index:        3,
				Name:         "Samples",
				Number:       4,
				Kind:         protoreflect.MessageKind,
				Repeated:     true,
				ImportedName: "fixtures.metrics.Pair",
			}
			if len(fields) != 5 || fields[3] != want {
				t.Fatalf("Fields = %+v, want five fields, with %+v as the fourth", fields, want)
			}
			const schema = `syntax = "proto3";

import "audit/pair.proto";
import "metrics/pair.proto";

message codecEvent {
  .fixtures.metrics.Pair First = 1;
  .fixtures.audit.Pair Checked = 2;
  .fixtures.metrics.Pair Maybe = 3;
  repeated .fixtures.metrics.Pair Samples = 4;
  .fixtures.metrics.Alternate Alternate = 5;
}
`
			got, err := d.Schema(SchemaOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if got != schema {
				t.Fatalf("Schema:\n%s\nwant:\n%s", got, schema)
			}
		})
		t.Run("empty message", func(t *testing.T) {
			t.Parallel()
			type emptyEvent struct{}
			const want = "syntax = \"proto3\";\n\nmessage emptyEvent {\n}\n"
			got, err := Schema[emptyEvent]()
			if err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Fatalf("Schema:\n%s\nwant:\n%s", got, want)
			}
		})
	})
	t.Run("error", func(t *testing.T) {
		t.Parallel()
		t.Run("message codec declaration", func(t *testing.T) {
			t.Parallel()
			type conflictingCodec struct {
				Value samplePair `protobuf:"1,message,int64"`
			}
			type zigzagCodec struct {
				Value samplePair `protobuf:"1,message,zigzag"`
			}
			type missingCodec struct {
				Value string `protobuf:"1,message"`
			}
			type invalidName struct {
				Value badCodecName `protobuf:"1,message"`
			}
			type invalidPath struct {
				Value badCodecPath `protobuf:"1,message"`
			}
			for _, tc := range []struct {
				v   any
				err string
			}{
				{conflictingCodec{}, `invalid or duplicate protobuf option "int64"`},
				{zigzagCodec{}, "zigzag"},
				{missingCodec{}, "MessageCodec"},
				{invalidName{}, "fixtures..Pair"},
				{invalidPath{}, "import path"},
			} {
				_, err := Describe(reflect.TypeOf(tc.v))
				checkErrorContains(t, err, tc.err)
			}
		})
		t.Run("conflicting imports", func(t *testing.T) {
			t.Parallel()
			type conflictingImports struct {
				First  samplePair      `protobuf:"1,message"`
				Second conflictingPair `protobuf:"2,message"`
			}
			got, err := Schema[conflictingImports]()
			checkErrorContains(t, err, `conflicting imports for fixtures.metrics.Pair: "metrics/pair.proto" and "other/pair.proto"`)
			if got != "" {
				t.Fatalf("Schema returned %q alongside the error", got)
			}
		})
		t.Run("import conflicts with local message", func(t *testing.T) {
			t.Parallel()
			type Pair struct{}
			d, err := Describe(reflect.TypeFor[Pair](), reflect.TypeFor[codecEvent]())
			if err != nil {
				t.Fatal(err)
			}
			got, err := d.Schema(SchemaOptions{Package: "fixtures.metrics"})
			checkErrorContains(t, err, `local message fixtures.metrics.Pair conflicts with import "metrics/pair.proto"`)
			if got != "" {
				t.Fatalf("Schema returned %q alongside the error", got)
			}
		})
		t.Run("zero-sized Go type", func(t *testing.T) {
			t.Parallel()
			type unsupportedCodec struct {
				Value emptyCodec `protobuf:"1,message"`
			}
			_, err := Describe(reflect.TypeFor[unsupportedCodec]())
			checkErrorContains(t, err, "must have nonzero size")
		})
		type reserved struct {
			Value int `protobuf:"19000"`
		}
		type tooLarge struct {
			Value int `protobuf:"536870912"`
		}
		type duplicateNumber struct {
			A int `protobuf:"1"`
			B int `protobuf:"1"`
		}
		type duplicateName struct {
			A int `protobuf:"1,name=hello_world"`
			B int `protobuf:"2,name=HelloWorld"`
		}
		type unsupported struct {
			Data map[string]string `protobuf:"1"`
		}
		type repeatedSlices struct {
			Data [][]int `protobuf:"1"`
		}
		type badName struct {
			Value int `protobuf:"1,name=bad-name"`
		}
		type invalidZigZag struct {
			Text string `protobuf:"1,zigzag"`
		}
		type duplicateOption struct {
			Value int `protobuf:"1,name=first,name=second"`
		}
		type privateField struct {
			value int `protobuf:"1"` //nolint:unused // Schema checks the rejected private field through reflection.
		}
		type timeField struct {
			At time.Time `protobuf:"1"`
		}
		type unknownWrongType struct {
			Data []byte `protobuf:",unknown"`
		}
		type unknownPrivate struct {
			data UnknownFields `protobuf:",unknown"` //nolint:unused // Schema checks the rejected private field through reflection.
		}
		type unknownNumber struct {
			Data UnknownFields `protobuf:"1,unknown"`
		}
		type unknownExtraOption struct {
			Data UnknownFields `protobuf:",unknown,name=data"`
		}
		type unknownDuplicate struct {
			First  UnknownFields `protobuf:",unknown"`
			Second UnknownFields `protobuf:",unknown"`
		}
		t.Run("distinct types with the same message name", func(t *testing.T) {
			t.Parallel()
			type detail struct {
				Code uint32 `protobuf:"1"`
			}
			type firstDetail = detail
			{
				type detail struct {
					Text string `protobuf:"1"`
				}
				type event struct {
					First  firstDetail `protobuf:"1"`
					Second detail      `protobuf:"2"`
				}
				_, err := Schema[event]()
				checkErrorContains(t, err, `share message name "detail"`)
			}
		})
		cases := []struct {
			name   string
			schema func() (string, error)
			err    string
		}{
			{name: "int64 requires codec", schema: Schema[invalidInt64Codec], err: "implement Int64Marshaler"},
			{name: "text requires codec", schema: Schema[invalidTextCodec], err: "implement encoding.TextMarshaler"},
			{name: "ambiguous codecs", schema: Schema[ambiguousCodec], err: "invalid or duplicate protobuf option"},
			{name: "reserved field number", schema: Schema[reserved], err: `invalid protobuf field number "19000"`},
			{name: "out of range field number", schema: Schema[tooLarge], err: `invalid protobuf field number "536870912"`},
			{name: "duplicate field number", schema: Schema[duplicateNumber], err: "duplicate field number 1"},
			{name: "conflicting field names", schema: Schema[duplicateName], err: `conflicting JSON names for field "HelloWorld"`},
			{name: "unsupported type", schema: Schema[unsupported], err: "unsupported field type map[string]string"},
			{name: "nested non-byte slices", schema: Schema[repeatedSlices], err: "unsupported field type [][]int"},
			{name: "invalid field name", schema: Schema[badName], err: `invalid protobuf field name "bad-name"`},
			{name: "zigzag on non-integer", schema: Schema[invalidZigZag], err: "zigzag requires a signed integer"},
			{name: "duplicate option", schema: Schema[duplicateOption], err: `invalid or duplicate protobuf option "name=second"`},
			{name: "tagged private field", schema: Schema[privateField], err: "tagged field must be exported"},
			{name: "untagged nested struct", schema: Schema[timeField], err: "time.Time has Go fields but no protobuf fields"},
			{name: "unnamed struct", schema: Schema[struct{}], err: "is not a named struct with a valid protobuf identifier"},
			{name: "unknown field with a different type", schema: Schema[unknownWrongType], err: "unknown field storage must be an exported UnknownFields field"},
			{name: "private unknown field", schema: Schema[unknownPrivate], err: "unknown field storage must be an exported UnknownFields field"},
			{name: "unknown field with a number", schema: Schema[unknownNumber], err: `invalid or duplicate protobuf option "unknown"`},
			{name: "unknown field with an extra option", schema: Schema[unknownExtraOption], err: `invalid protobuf field number ""`},
			{name: "multiple unknown fields", schema: Schema[unknownDuplicate], err: "multiple unknown field containers"},
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				t.Parallel()
				_, err := c.schema()
				checkErrorContains(t, err, c.err)
			})
		}
	})
}

func TestRawMessage(t *testing.T) {
	t.Parallel()
	t.Run("Iter", func(t *testing.T) {
		t.Parallel()
		t.Run("valid", func(t *testing.T) {
			t.Parallel()
			t.Run("wire order and borrowed values", func(t *testing.T) {
				t.Parallel()
				m := RawMessage{
					0x30, 1,
					0x32, 3, 0, 0x96, 1,
					0x30, 2,
					0x15, 1, 2, 3, 4,
					0x19, 1, 2, 3, 4, 5, 6, 7, 8,
					0x23, 0x08, 1, 0x24,
					0xf8, 0xff, 0xff, 0xff, 0x0f, 0,
				}
				fields := m.Iter()
				for f, err := range fields {
					if err != nil || f.Number != 6 {
						t.Fatalf("first field = %+v, %v, want field 6", f, err)
					}
					break
				}
				var got []Field
				for f, err := range fields {
					if err != nil {
						t.Fatal(err)
					}
					got = append(got, f)
				}
				want := []Field{
					{Number: 6, WireType: protowire.VarintType, Value: []byte{1}},
					{Number: 6, WireType: protowire.BytesType, Value: []byte{3, 0, 0x96, 1}},
					{Number: 6, WireType: protowire.VarintType, Value: []byte{2}},
					{Number: 2, WireType: protowire.Fixed32Type, Value: []byte{1, 2, 3, 4}},
					{Number: 3, WireType: protowire.Fixed64Type, Value: []byte{1, 2, 3, 4, 5, 6, 7, 8}},
					{Number: 4, WireType: protowire.StartGroupType, Value: []byte{0x08, 1, 0x24}},
					{Number: 1<<29 - 1, WireType: protowire.VarintType, Value: []byte{0}},
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("Iter yielded %+v, want %+v", got, want)
				}
				if &got[0].Value[0] != &m[1] {
					t.Fatal("field value did not borrow the original bytes")
				}
			})
			t.Run("empty message", func(t *testing.T) {
				t.Parallel()
				for f, err := range RawMessage(nil).Iter() {
					t.Fatalf("empty message yielded %+v, %v", f, err)
				}
			})
		})
		t.Run("error", func(t *testing.T) {
			t.Parallel()
			t.Run("truncated value after a valid field", func(t *testing.T) {
				t.Parallel()
				m := RawMessage{0x08, 5, 0x12, 2, 'x'}
				n := 0
				for f, err := range m.Iter() {
					if n == 0 {
						if err != nil || f.Number != 1 || !bytes.Equal(f.Value, []byte{5}) {
							t.Fatalf("first field = %+v, %v, want field 1 with value 5", f, err)
						}
					} else if n != 1 || !reflect.DeepEqual(f, Field{}) || !errors.Is(err, io.ErrUnexpectedEOF) {
						t.Fatalf("result %d = %+v, %v, want a zero Field and io.ErrUnexpectedEOF", n, f, err)
					}
					n++
				}
				if n != 2 {
					t.Fatalf("Iter yielded %d results, want one field and one error", n)
				}
			})
			for _, tc := range []struct {
				name string
				raw  RawMessage
				err  string
			}{
				{"truncated tag", RawMessage{0x80}, "read field tag: unexpected EOF"},
				{"field number above the limit", RawMessage{0x80, 0x80, 0x80, 0x80, 0x10, 1}, "invalid field number 536870912"},
				{"reserved wire type", RawMessage{0x0e}, "reserved wire type"},
				{"mismatched group", RawMessage{0x0b, 0x14}, "mismatching end group marker"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					n := 0
					for f, err := range tc.raw.Iter() {
						if n != 0 || !reflect.DeepEqual(f, Field{}) {
							t.Fatalf("result %d = %+v, %v, want a zero Field on error", n, f, err)
						}
						checkErrorContains(t, err, tc.err)
						n++
					}
					if n != 1 {
						t.Fatalf("Iter yielded %d results, want one error", n)
					}
				})
			}
		})
	})
	t.Run("Decode", func(t *testing.T) {
		t.Parallel()
		t.Run("error", func(t *testing.T) {
			t.Parallel()
			m := RawMessage{0x08, 5, 0x12, 2, 'x'}
			want := wireDetail{Code: 99, Text: "old"}
			got := want
			if err := m.Decode(&got); !errors.Is(err, io.ErrUnexpectedEOF) || got != want {
				t.Fatalf("Decode = %#v, %v, want the previous value and io.ErrUnexpectedEOF", got, err)
			}
		})
	})
	t.Run("Unknown", func(t *testing.T) {
		t.Parallel()
		t.Run("valid", func(t *testing.T) {
			t.Parallel()
			m := RawMessage{0x10, 3, 0x42, 2, 0x18, 4, 0x08, 1, 0x10, 5}
			seq := m.Unknown[unknownEvent]()
			for f, err := range seq {
				if err != nil || f.Number != 2 || len(f.Value) != 1 || &f.Value[0] != &m[1] {
					t.Fatalf("first field = %v, %v", f, err)
				}
				break
			}
			var got []Field
			for f, err := range seq {
				if err != nil {
					t.Fatal(err)
				}
				got = append(got, f)
			}
			want := []Field{{Number: 2, Value: []byte{3}}, {Number: 2, Value: []byte{5}}}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("Unknown = %v, want %v", got, want)
			}
		})
		t.Run("error", func(t *testing.T) {
			t.Parallel()
			for _, seq := range []iter.Seq2[Field, error]{
				RawMessage(nil).Unknown[int](),
				RawMessage{0x08}.Unknown[wireDetail](),
				RawMessage{0x18}.Unknown[wireDetail](),
			} {
				n := 0
				for f, err := range seq {
					if err == nil || !reflect.DeepEqual(f, Field{}) {
						t.Fatalf("Unknown = %v, %v", f, err)
					}
					n++
				}
				if n != 1 {
					t.Fatalf("got %d errors, want one", n)
				}
			}
		})
	})
	t.Run("DecodeField", func(t *testing.T) {
		t.Parallel()
		t.Run("valid", func(t *testing.T) {
			t.Parallel()
			t.Run("preserve unrelated unknowns", func(t *testing.T) {
				t.Parallel()
				got := unknownEvent{Unknown: UnknownFields{0x18, 3}}
				m := RawMessage{0x10, 5, 0x08, 7}
				present, err := m.DecodeField(1, &got)
				if err != nil || !present || got.Counter != 7 || !bytes.Equal(got.Unknown, []byte{0x18, 3}) {
					t.Fatalf("DecodeField = %+v, %v, %v", got, present, err)
				}
			})
			t.Run("last zigzag occurrence skips unrelated contents", func(t *testing.T) {
				t.Parallel()
				// The unselected string field contains invalid UTF-8.
				m := RawMessage{0x10, 0x09, 0x3a, 1, 0xff, 0x10, 0x21}
				got := wireEvent{Counter: 7, Text: "keep"}
				present, err := m.DecodeField(2, &got)
				if err != nil || !present || got.Delta != -17 || got.Counter != 7 || got.Text != "keep" {
					t.Fatalf("DecodeField = %#v, %v, %v", got, present, err)
				}
			})
			t.Run("absent and explicit zero", func(t *testing.T) {
				t.Parallel()
				got := wireEvent{Counter: 7}
				present, err := (RawMessage{0x18, 1}).DecodeField(1, &got)
				if err != nil || present || got.Counter != 7 || got.Active {
					t.Fatalf("absent field yielded %#v, %v, %v", got, present, err)
				}
				present, err = (RawMessage{0x08, 0}).DecodeField(1, &got)
				if err != nil || !present || got.Counter != 0 {
					t.Fatalf("explicit zero yielded %#v, %v, %v", got, present, err)
				}
			})
			t.Run("mixed packed and unpacked values", func(t *testing.T) {
				t.Parallel()
				m := RawMessage{0x30, 1, 0x32, 3, 0, 0x96, 1, 0x30, 2}
				got := wireEvent{Counts: []uint64{99}}
				present, err := m.DecodeField(6, &got)
				if err != nil || !present || !reflect.DeepEqual(got.Counts, []uint64{1, 0, 150, 2}) {
					t.Fatalf("DecodeField = %v, %v, %v", got.Counts, present, err)
				}
			})
			t.Run("merge occurrences of a submessage", func(t *testing.T) {
				t.Parallel()
				m := RawMessage{0x42, 2, 0x08, 5, 0x42, 3, 0x12, 1, 'x'}
				old := wireDetail{Code: 99, Text: "old"}
				got := wireEvent{Detail: &old}
				present, err := m.DecodeField(8, &got)
				if err != nil || !present || got.Detail == nil || *got.Detail != (wireDetail{Code: 5, Text: "x"}) {
					t.Fatalf("DecodeField = %#v, %v, %v", got.Detail, present, err)
				}
				if old != (wireDetail{Code: 99, Text: "old"}) {
					t.Fatalf("previous submessage changed to %#v", old)
				}
			})
			t.Run("decoded bytes own their storage", func(t *testing.T) {
				t.Parallel()
				m := RawMessage{0x72, 3, 1, 2, 3}
				var got wireEvent
				present, err := m.DecodeField(14, &got)
				clear(m)
				if err != nil || !present || !bytes.Equal(got.Data, []byte{1, 2, 3}) {
					t.Fatalf("DecodeField = %x, %v, %v", got.Data, present, err)
				}
			})
			t.Run("repeated strings survive wire buffer reuse", func(t *testing.T) {
				t.Parallel()
				type labels struct {
					Names   []string `protobuf:"1"`
					Version uint32   `protobuf:"2"`
				}
				want := make([]string, 144)
				var m RawMessage
				for i := range want {
					if i == len(want)/2 {
						m = append(m, 0x10, 99) // An unrelated field splits the run.
					}
					want[i] = fmt.Sprintf("label%03d", i)
					m = protowire.AppendString(append(m, 0x0a), want[i])
				}
				got := labels{Names: []string{"old"}, Version: 5}
				present, err := m.DecodeField(1, &got)
				clear(m)
				if err != nil || !present || !reflect.DeepEqual(got, labels{Names: want, Version: 5}) {
					t.Fatalf("DecodeField = %#v, %v, %v", got, present, err)
				}
			})
		})
		t.Run("error", func(t *testing.T) {
			t.Parallel()
			t.Run("invalid destination", func(t *testing.T) {
				t.Parallel()
				var m RawMessage
				_, err := m.DecodeField(1, (*wireEvent)(nil))
				checkErrorContains(t, err, "expected a non-nil pointer")
				var unsupported int
				_, err = m.DecodeField(1, &unsupported)
				checkErrorContains(t, err, "not a named struct")
			})
			t.Run("invalid or undeclared number", func(t *testing.T) {
				t.Parallel()
				var m RawMessage
				var got wireEvent
				_, err := m.DecodeField(0, &got)
				checkErrorContains(t, err, "invalid field number 0")
				_, err = m.DecodeField(1<<29, &got)
				checkErrorContains(t, err, "invalid field number 536870912")
				_, err = m.DecodeField(99, &got)
				checkErrorContains(t, err, "has no field 99")
			})
			t.Run("malformed skipped field rolls back selection", func(t *testing.T) {
				t.Parallel()
				m := RawMessage{0x08, 1, 0x72, 2, 1}
				got := wireEvent{Counter: 7}
				present, err := m.DecodeField(1, &got)
				if !errors.Is(err, io.ErrUnexpectedEOF) || present || got.Counter != 7 {
					t.Fatalf("DecodeField = %d, %v, %v", got.Counter, present, err)
				}
			})
			t.Run("malformed selected field rolls back selection", func(t *testing.T) {
				t.Parallel()
				m := RawMessage{0x30, 1, 0x32, 2, 0x02, 0x80}
				got := wireEvent{Counts: []uint64{99}}
				present, err := m.DecodeField(6, &got)
				if !errors.Is(err, io.ErrUnexpectedEOF) || present || !reflect.DeepEqual(got.Counts, []uint64{99}) {
					t.Fatalf("DecodeField = %v, %v, %v", got.Counts, present, err)
				}
			})
		})
	})
}

func BenchmarkAppend(b *testing.B) {
	millis, messages, rows := benchmarkMessageCodecValues()
	pointers := pointerEvent{Time: pointerMillis{150}, Code: pointerCode("a")}
	scalars := ScalarEvent{Time: testMillis{150}, Code: testCode("a")}
	type appendEvent struct {
		Code appendCode `protobuf:"1,text"`
	}
	type mixedAppendEvent struct {
		Code mixedAppendCode `protobuf:"1,text"`
	}
	appender := appendEvent{Code: appendCode("abc123")}
	mixed := mixedAppendEvent{Code: mixedAppendCode("abc123")}
	for _, tc := range []struct {
		name string
		v    any
	}{
		{"millis", millis},
		{"messageCodecs", messages},
		{"messageCodecParents", rows},
		{"pointerCodecs", &pointers},
		{"pointerCodecsValue", pointers},
		{"textAppender", &appender},
		{"textAppenderValue", appender},
		{"mixedTextAppender", &mixed},
		{"mixedTextAppenderValue", mixed},
		{"scalars", &scalars},
		{"scalarsValue", scalars},
		{"event", new(benchmarkWireEvent())},
		{"stats", new(benchmarkStats(repeatedIDs))},
	} {
		b.Run(tc.name, func(b *testing.B) {
			buf, err := Append(nil, tc.v)
			if err != nil {
				b.Fatal(err)
			}
			n := int64(len(buf))
			b.Run("fresh", func(b *testing.B) {
				b.SetBytes(n)
				b.ReportAllocs()
				for b.Loop() {
					if _, err := Append(nil, tc.v); err != nil {
						b.Fatal(err)
					}
				}
			})
			// Isolate growth from the cost of obtaining one owned output buffer.
			b.Run("presized", func(b *testing.B) {
				b.SetBytes(n)
				b.ReportAllocs()
				for b.Loop() {
					if _, err := Append(make([]byte, 0, n), tc.v); err != nil {
						b.Fatal(err)
					}
				}
			})
			b.Run("reuse", func(b *testing.B) {
				b.SetBytes(n)
				b.ReportAllocs()
				for b.Loop() {
					buf, err = Append(buf[:0], tc.v)
					if err != nil {
						b.Fatal(err)
					}
				}
			})
		})
	}
}

func BenchmarkUnmarshal(b *testing.B) {
	millis, messages, rows := benchmarkMessageCodecValues()
	for _, tc := range []struct {
		name string
		v    any
	}{
		{"millis", millis},
		{"messageCodecs", messages},
		{"messageCodecParents", rows},
	} {
		b.Run(tc.name, func(b *testing.B) {
			data, err := Append(nil, tc.v)
			if err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.SetBytes(int64(len(data)))
			for b.Loop() {
				if err := Unmarshal(data, tc.v); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
	b.Run("event", func(b *testing.B) {
		v := benchmarkWireEvent()
		buf, err := Append(nil, &v)
		if err != nil {
			b.Fatal(err)
		}
		b.SetBytes(int64(len(buf)))
		b.ReportAllocs()
		var dst wireEvent
		for b.Loop() {
			if err := Unmarshal(buf, &dst); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("stats", func(b *testing.B) {
		for _, ids := range []statsIDs{repeatedIDs, uniqueIDs, withoutIDs} {
			b.Run(string(ids), func(b *testing.B) {
				v := benchmarkStats(ids)
				buf, err := Append(nil, &v)
				if err != nil {
					b.Fatal(err)
				}
				b.SetBytes(int64(len(buf)))
				b.ReportAllocs()
				for b.Loop() {
					// Match callers that decode each response into a new destination.
					var dst statsWindow
					if err := Unmarshal(buf, &dst); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	})
}

func BenchmarkRawMessage(b *testing.B) {
	v := benchmarkWireEvent()
	data, err := Append(nil, &v)
	if err != nil {
		b.Fatal(err)
	}
	m := RawMessage(data)
	b.Run("Iter", func(b *testing.B) {
		b.SetBytes(int64(len(m)))
		b.ReportAllocs()
		for b.Loop() {
			n := 0
			for f, err := range m.Iter() {
				if err != nil {
					b.Fatal(err)
				}
				n += len(f.Value)
			}
			if n == 0 {
				b.Fatal("Iter yielded no value bytes")
			}
		}
	})
	b.Run("Unknown", func(b *testing.B) {
		b.SetBytes(int64(len(m)))
		b.ReportAllocs()
		for b.Loop() {
			n := 0
			for f, err := range m.Unknown[unknownEvent]() {
				if err != nil {
					b.Fatal(err)
				}
				n += len(f.Value)
			}
			if n == 0 {
				b.Fatal("Unknown yielded no value bytes")
			}
		}
	})
	b.Run("DecodeField", func(b *testing.B) {
		b.SetBytes(int64(len(m)))
		b.ReportAllocs()
		var dst wireEvent
		for b.Loop() {
			present, err := m.DecodeField(1, &dst)
			if err != nil || !present {
				b.Fatalf("DecodeField = %v, %v", present, err)
			}
		}
	})
}

func benchmarkStats(m statsIDs) statsWindow {
	v := statsWindow{Samples: make([]statsSample, 60)}
	for i := range v.Samples {
		s := &v.Samples[i]
		s.Time.ms = 1780000000000 + int64(i)*5000
		s.MemUsed = 10<<30 + uint64(i)*4096
		s.MemTotal = 32 << 30
		s.MemPerc = 31.25 + float64(i)/1000
		s.NetRx = 1<<32 + uint64(i)*11773
		s.NetTx = 1<<30 + uint64(i)*711
		s.DiskUsed = 240<<30 + uint64(i)*4096
		s.DiskTotal = 512 << 30
		s.CPUs = make([]statsCPU, 8)
		for j := range s.CPUs {
			c := &s.CPUs[j]
			c.UsagePerc = float64((i+1)*(j+3)%97) / 0.97
			switch m {
			case repeatedIDs:
				c.ID = fmt.Sprintf("cpu%d", j)
			case uniqueIDs:
				c.ID = fmt.Sprintf("%03d%d", i, j)
			case withoutIDs:
				// Leave ID empty so the encoder omits it.
			}
		}
	}
	return v
}

func benchmarkWireEvent() wireEvent {
	return wireEvent{
		Counter:  4164,
		Delta:    -21,
		Active:   true,
		Ratio:    0.98,
		Counts:   []uint64{12, 17, 53, 420},
		Text:     "request completed",
		Detail:   &wireDetail{Code: 200, Text: "ok"},
		Messages: []*wireDetail{{Code: 206, Text: "upstream cache hit"}},
		Data:     []byte(`{"path":"/v1/events","method":"GET","region":"us-east-1","request_id":"9f305f","duration_ms":37}`),
	}
}

func checkErrorContains(t *testing.T, err error, want string) {
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("error = %v, want an error containing %q", err, want)
	}
}

type wireCase struct {
	name string
	wire []byte
}

func validWireCases() []wireCase {
	limits := func(counter, delta, code uint64) []byte {
		b := protowire.AppendVarint([]byte{0x08}, counter)
		b = protowire.AppendVarint(append(b, 0x10), delta)
		b = protowire.AppendVarint(append(b, 0x30), math.MaxUint64)
		detail := protowire.AppendVarint([]byte{0x08}, code)
		return protowire.AppendBytes(append(b, 0x42), detail)
	}
	return []wireCase{
		{
			name: "out of order, duplicates, and mixed packing",
			wire: []byte{
				0x30, 0x01, // Unpacked count.
				0x42, 0x02, 0x08, 0x05, // Detail.code.
				0x32, 0x03, 0x00, 0x96, 0x01, // Packed counts, including a multibyte varint.
				0x08, 0x06, // Counter, out of field-number order.
				0x7b, 0x08, 0x07, 0x7c, // Unknown group.
				0x42, 0x05, 0x12, 0x01, 'a', 0x18, 0x01, // Detail.text and unknown field.
				0x4a, 0x02, 0x08, 0x07, 0x4a, 0x00, // Repeated submessages, including an empty one.
				0x30, 0x02, 0x32, 0x00, // Unpacked count followed by empty packed occurrence.
				0x08, 0x09, // Duplicate counter.
				0xf8, 0xff, 0xff, 0xff, 0x0f, 0x01, // Unknown varint at the largest field number.
			},
		},
		{
			name: "explicit defaults overwrite earlier values",
			wire: []byte{
				0x08, 7, 0x52, 1, 'x', 0x6a, 1, 0xff, // Initial scalar values.
				0x62, 5, 0x08, 8, 0x12, 1, 'x', // Value submessage with both fields.
				0x62, 0, 0x62, 2, 0x08, 0, // Empty fragment, then clear only its code.
				0x6a, 0, 0x52, 0, 0x08, 0, // Explicit scalar defaults, out of order.
				0x5a, 0, 0x5a, 1, 0xff, // Empty and nonempty repeated byte values.
			},
		},
		{name: "signed minima and unsigned maxima", wire: limits(0xffffffff80000000, math.MaxUint64, math.MaxUint32)},
		{name: "signed maxima", wire: limits(math.MaxInt32, math.MaxUint64-1, 0)},
		{name: "32-bit fields use low bits", wire: limits(math.MaxUint64, 0, 1<<32|7)},
	}
}

func malformedVarintCases() []wireCase {
	// In a ten-byte varint only one bit remains in the final byte.
	overflow := []byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 2}
	unterminated := bytes.Repeat([]byte{0x80}, 10)
	return []wireCase{
		{name: "truncated tag", wire: []byte{0x08, 1, 0x80}},
		{name: "unterminated tag", wire: append([]byte{0x08, 1}, unterminated...)},
		{name: "overflowing scalar", wire: append([]byte{0x08, 1, 0x10}, overflow...)},
		{name: "overflowing length", wire: append([]byte{0x08, 1, 0x3a}, overflow...)},
		{name: "overflowing packed element", wire: append([]byte{0x32, 11, 1}, overflow...)},
		{name: "overflowing unknown value", wire: append([]byte{0x08, 1, 0x78}, overflow...)},
		{name: "truncated varint in earlier fragment", wire: []byte{0x42, 2, 0x08, 0x80, 0x42, 2, 0x08, 1}},
	}
}

// checkWireCompatibility compares both decoders and returns their errors.
// Only a known tag with the wrong wire type can account for a difference.
func checkWireCompatibility(t *testing.T, b []byte, md protoreflect.MessageDescriptor) (referenceErr, decodeErr error) {
	ref := dynamicpb.NewMessage(md)
	opt := proto.UnmarshalOptions{DiscardUnknown: true}
	refErr := opt.Unmarshal(b, ref)
	got := wireEvent{Counter: 7, Detail: &wireDetail{Code: 99}, Ignored: "previous value"}
	err := Unmarshal(b, &got)
	strict := refErr == nil && rejectsWireTag(b, md)
	if (err != nil) != (refErr != nil || strict) {
		t.Fatalf("Unmarshal(%x) = %v, reference = %v, stricter wire rules = %t", b, err, refErr, strict)
	}
	if err != nil {
		want := wireEvent{Counter: 7, Detail: &wireDetail{Code: 99}, Ignored: "previous value"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("Unmarshal(%x) changed destination on error: %+v", b, got)
		}
		return refErr, err
	}
	checkWireEvent(t, &got, ref)

	encoded, err := Append(nil, &got)
	if err != nil {
		t.Fatal(err)
	}
	out := dynamicpb.NewMessage(md)
	if err := proto.Unmarshal(encoded, out); err != nil {
		t.Fatalf("reference rejected Append output %x: %v", encoded, err)
	}
	// A non-pointer message field always encodes, even if absent on input.
	ref.Mutable(md.Fields().ByNumber(12))
	if !proto.Equal(out, ref) ||
		!sameWireFloat(out.Get(md.Fields().ByNumber(4)).Float(), ref.Get(md.Fields().ByNumber(4)).Float()) ||
		!sameWireFloat(out.Get(md.Fields().ByNumber(5)).Float(), ref.Get(md.Fields().ByNumber(5)).Float()) {
		t.Fatalf("reference decoded Append(%x) as %v, want %v", encoded, out, ref)
	}
	return nil, nil
}

func descriptorMessage(t testing.TB, ds *descriptorpb.FileDescriptorSet, name protoreflect.FullName) protoreflect.MessageDescriptor {
	files, err := protodesc.NewFiles(ds)
	if err != nil {
		t.Fatal(err)
	}
	d, err := files.FindDescriptorByName(name)
	if err != nil {
		t.Fatal(err)
	}
	msg, ok := d.(protoreflect.MessageDescriptor)
	if !ok {
		t.Fatalf("%s is a %T, want message descriptor", name, d)
	}
	return msg
}

func wireDescriptor(t testing.TB, name protoreflect.Name) protoreflect.MessageDescriptor {
	const schema = `
name: "wire_event.proto"
syntax: "proto3"
message_type: {
  name: "wireEvent"
  oneof_decl: { name: "_optional_text" }
  oneof_decl: { name: "_present" }
  field: {name: "counter" number: 1 type: TYPE_INT32}
  field: {name: "delta" number: 2 type: TYPE_SINT64}
  field: {name: "active" number: 3 type: TYPE_BOOL}
  field: {name: "ratio" number: 4 type: TYPE_FLOAT}
  field: {name: "offset" number: 5 type: TYPE_DOUBLE}
  field: {name: "counts" number: 6 type: TYPE_UINT64 label: LABEL_REPEATED}
  field: {name: "text" number: 7 type: TYPE_STRING}
  field: {name: "detail" number: 8 type: TYPE_MESSAGE type_name: ".wireDetail"}
  field: {name: "messages" number: 9 type: TYPE_MESSAGE type_name: ".wireDetail" label: LABEL_REPEATED}
  field: {name: "optional_text" number: 10 type: TYPE_STRING proto3_optional: true oneof_index: 0}
  field: {name: "tags" number: 11 type: TYPE_BYTES label: LABEL_REPEATED}
  field: {name: "empty" number: 12 type: TYPE_MESSAGE type_name: ".wireDetail"}
  field: {name: "present" number: 13 type: TYPE_BYTES proto3_optional: true oneof_index: 1}
  field: {name: "data" number: 14 type: TYPE_BYTES}
}
message_type: {
  name: "wireDetail"
  field: {name: "code" number: 1 type: TYPE_UINT32}
  field: {name: "text" number: 2 type: TYPE_STRING}
}
message_type: {
  name: "zigzagValues"
  field: {name: "deltas" number: 1 type: TYPE_SINT32 label: LABEL_REPEATED}
}`
	var desc descriptorpb.FileDescriptorProto
	if err := prototext.Unmarshal([]byte(schema), &desc); err != nil {
		t.Fatal(err)
	}
	fd, err := protodesc.NewFile(&desc, nil)
	if err != nil {
		t.Fatal(err)
	}
	return fd.Messages().ByName(name)
}

func importedCodecDescriptors(t testing.TB) *descriptorpb.FileDescriptorSet {
	const schema = `
file: {
  name: "metrics/pair.proto"
  package: "fixtures.metrics"
  syntax: "proto3"
  message_type: {
    name: "Pair"
    field: {name: "a" number: 1 type: TYPE_INT64}
    field: {name: "b" number: 2 type: TYPE_INT64}
  }
}
file: {
  name: "fixture.proto"
  syntax: "proto3"
  dependency: "metrics/pair.proto"
  message_type: {
    name: "sampleSet"
    field: {name: "primary" number: 1 type: TYPE_MESSAGE type_name: ".fixtures.metrics.Pair"}
    field: {name: "baseline" number: 2 type: TYPE_MESSAGE type_name: ".fixtures.metrics.Pair"}
    field: {name: "samples" number: 3 type: TYPE_MESSAGE type_name: ".fixtures.metrics.Pair" label: LABEL_REPEATED}
  }
}`
	var ds descriptorpb.FileDescriptorSet
	if err := prototext.Unmarshal([]byte(schema), &ds); err != nil {
		t.Fatal(err)
	}
	return &ds
}

func wireFixture(t *testing.T) ([]byte, wireEvent) {
	// Frozen bytes from protoc --encode=wireEvent using the corresponding
	// proto3 scalar types, packed counts, and explicit optional fields.
	const fixture = "08e5ffffffffffffffff0110211801250000c03f290000000000000080320d009601ffffffffffffffffff013a05636166c3a9420508081201784a0208034a0052005a005a0200ff62006a007203010203"
	b, err := hex.DecodeString(fixture)
	if err != nil {
		t.Fatal(err)
	}
	s := ""
	empty := wireBytes{}
	return b, wireEvent{
		Counter:      -27,
		Delta:        -17,
		Active:       true,
		Ratio:        1.5,
		Offset:       math.Copysign(0, -1),
		Counts:       []uint64{0, 150, math.MaxUint64},
		Text:         "café",
		Detail:       &wireDetail{Code: 8, Text: "x"},
		Messages:     []*wireDetail{{Code: 3}, {}},
		OptionalText: &s,
		Tags:         [][]byte{{}, {0, 255}},
		Present:      &empty,
		Data:         wireBytes{1, 2, 3},
	}
}

// rejectsWireTag identifies tags the official runtime can treat as unknown
// but Unmarshal rejects, including tags inside known submessages.
func rejectsWireTag(b []byte, md protoreflect.MessageDescriptor) bool {
	for len(b) != 0 {
		num, typ, n := protowire.ConsumeField(b)
		if n < 0 {
			return false
		}
		if fd := md.Fields().ByNumber(num); fd != nil {
			var want protowire.Type
			switch fd.Kind() {
			case protoreflect.Int32Kind, protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.BoolKind, protoreflect.Uint64Kind, protoreflect.Uint32Kind:
				want = protowire.VarintType
			case protoreflect.FloatKind:
				want = protowire.Fixed32Type
			case protoreflect.DoubleKind:
				want = protowire.Fixed64Type
			default:
				want = protowire.BytesType
			}
			if typ != want && (!fd.IsPacked() || typ != protowire.BytesType) {
				return true
			}
			if fd.Kind() == protoreflect.MessageKind {
				_, _, tag := protowire.ConsumeTag(b)
				body, _ := protowire.ConsumeBytes(b[tag:n])
				if rejectsWireTag(body, fd.Message()) {
					return true
				}
			}
		}
		b = b[n:]
	}
	return false
}

func checkWireEvent(t *testing.T, got *wireEvent, ref *dynamicpb.Message) {
	fields := ref.Descriptor().Fields()
	value := func(n protoreflect.FieldNumber) protoreflect.Value { return ref.Get(fields.ByNumber(n)) }
	detail := func(m protoreflect.Message) *wireDetail {
		f := m.Descriptor().Fields()
		return &wireDetail{
			Code: uint32(m.Get(f.ByNumber(1)).Uint()), //nolint:gosec // The descriptor specifies uint32.
			Text: m.Get(f.ByNumber(2)).String(),
		}
	}
	want := wireEvent{
		Counter: int32(value(1).Int()), //nolint:gosec // The descriptor specifies int32.
		Delta:   value(2).Int(),
		Active:  value(3).Bool(),
		Text:    value(7).String(),
	}
	if ref.Has(fields.ByNumber(8)) {
		want.Detail = detail(value(8).Message())
	}
	if ref.Has(fields.ByNumber(10)) {
		want.OptionalText = new(value(10).String())
	}
	if ref.Has(fields.ByNumber(12)) {
		want.Empty = *detail(value(12).Message())
	}
	if (got.Present != nil) != ref.Has(fields.ByNumber(13)) ||
		(got.Present != nil && !bytes.Equal(*got.Present, value(13).Bytes())) {
		t.Fatalf("Unmarshal optional bytes = %v, reference = %v", got.Present, ref)
	}
	counts := value(6).List()
	for i := range counts.Len() {
		want.Counts = append(want.Counts, counts.Get(i).Uint())
	}
	msgs := value(9).List()
	for i := range msgs.Len() {
		want.Messages = append(want.Messages, detail(msgs.Get(i).Message()))
	}
	tags := value(11).List()
	for i := range tags.Len() {
		want.Tags = append(want.Tags, tags.Get(i).Bytes())
	}
	if !slices.EqualFunc(got.Tags, want.Tags, bytes.Equal) || !bytes.Equal(got.Data, value(14).Bytes()) {
		t.Fatalf("Unmarshal bytes = %x, %x, want tags and data from %v", got.Tags, got.Data, ref)
	}
	if !sameWireFloat(float64(got.Ratio), value(4).Float()) || !sameWireFloat(got.Offset, value(5).Float()) {
		t.Fatalf("Unmarshal floats = %v, %v, want %v, %v", got.Ratio, got.Offset, value(4).Float(), value(5).Float())
	}
	v := *got
	v.Ratio = 0
	v.Offset = 0
	v.Tags = nil
	v.Present = nil
	v.Data = nil
	want.Tags = nil
	if !reflect.DeepEqual(v, want) {
		t.Fatalf("Unmarshal = %+v, want fields from %v", got, ref)
	}
}

func sameWireFloat(x, y float64) bool {
	// Protobuf considers all NaNs equal. Compare the other bit patterns so
	// the sign of zero is checked as well.
	return math.Float64bits(x) == math.Float64bits(y) || (math.IsNaN(x) && math.IsNaN(y))
}

func benchmarkMessageCodecValues() (millis, messages, rows any) {
	type scalarRows struct {
		Values []int64 `protobuf:"1"`
	}
	type messageRows struct {
		Values []samplePair `protobuf:"1,message"`
	}
	type messageRow struct {
		Value samplePair `protobuf:"1,message"`
	}
	type messageParents struct {
		Rows []messageRow `protobuf:"1"`
	}
	const count = 256
	scalars := scalarRows{Values: make([]int64, count)}
	pairs := messageRows{Values: make([]samplePair, count)}
	parents := messageParents{Rows: make([]messageRow, count)}
	for i := range count {
		scalars.Values[i] = 1700000000000 + int64(i)
		pairs.Values[i] = samplePair{a: 1700000000, b: int64(i) * 1000000}
		parents.Rows[i] = messageRow{Value: pairs.Values[i]}
	}
	return &scalars, &pairs, &parents
}
