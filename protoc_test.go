//go:build protoc

package protobuf

import (
	"bytes"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
)

func TestProtoc(t *testing.T) {
	t.Parallel()
	bin, err := exec.LookPath("protoc")
	if err != nil {
		t.Fatalf("make test-protoc requires protoc on PATH: %v", err)
	}
	t.Run("wire types and presence", func(t *testing.T) {
		t.Parallel()
		s, err := Schema[wireEvent]()
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		writeProtocSchema(t, dir, s)
		t.Run("present defaults", func(t *testing.T) {
			t.Parallel()
			_, want := wireFixture(t)
			const input = `
counter: -27
delta: -17
active: true
ratio: 1.5
offset: -0.0
counts: [0, 150, 18446744073709551615]
text: "café"
detail { code: 8 text: "x" }
messages { code: 3 }
messages {}
optional_text: ""
tags: ""
tags: "\000\377"
empty {}
present: ""
data: "\001\002\003"
`
			got := checkProtoc(t, bin, dir, "wireEvent", input, want)
			if !math.Signbit(got.Offset) {
				t.Fatal("Unmarshal lost the sign of negative zero")
			}
		})
		t.Run("merge consecutive encodings", func(t *testing.T) {
			t.Parallel()
			// Concatenating two encodings is valid even though the result differs
			// from a single encoding of the merged message.
			b, err := Append(nil, wireEvent{Counter: 1, Counts: []uint64{2}, Detail: &wireDetail{Code: 3}})
			if err != nil {
				t.Fatal(err)
			}
			b, err = Append(b, wireEvent{Counter: 4, Counts: []uint64{5}, Detail: &wireDetail{Text: "ok"}})
			if err != nil {
				t.Fatal(err)
			}
			decoded := runProtoc(t, bin, dir, "--decode=wireEvent", b)
			const want = `counter: 4 counts: 2 counts: 5 detail { code: 3 text: "ok" } empty { }`
			merged := runProtoc(t, bin, dir, "--encode=wireEvent", decoded)
			if !bytes.Equal(merged, runProtoc(t, bin, dir, "--encode=wireEvent", []byte(want))) {
				t.Fatalf("protoc decoded the concatenation as %q, want %q", decoded, want)
			}
		})
		t.Run("absent optionals and integer limits", func(t *testing.T) {
			t.Parallel()
			const input = `
counter: -2147483648
delta: -9223372036854775808
detail { code: 4294967295 }
empty {}
`
			want := wireEvent{
				Counter: math.MinInt32,
				Delta:   math.MinInt64,
				Detail:  &wireDetail{Code: math.MaxUint32},
			}
			checkProtoc(t, bin, dir, "wireEvent", input, want)
		})
		t.Run("official runtime", func(t *testing.T) {
			t.Parallel()
			runProtoc(t, bin, dir, "--descriptor_set_out=fixture.pb", nil)
			md := descriptorMessage(t, readProtocDescriptorSet(t, dir), "wireEvent")
			t.Run("valid", func(t *testing.T) {
				t.Parallel()
				for _, c := range validWireCases() {
					t.Run(c.name, func(t *testing.T) {
						t.Parallel()
						if refErr, err := checkWireCompatibility(t, c.wire, md); refErr != nil || err != nil {
							t.Fatalf("rejected %x: official runtime = %v, Unmarshal = %v", c.wire, refErr, err)
						}
					})
				}
			})
			t.Run("error", func(t *testing.T) {
				t.Parallel()
				for _, c := range malformedVarintCases() {
					t.Run(c.name, func(t *testing.T) {
						t.Parallel()
						if refErr, _ := checkWireCompatibility(t, c.wire, md); refErr == nil {
							t.Fatalf("official runtime accepted malformed varint in %x", c.wire)
						}
					})
				}
			})
		})
	})
	t.Run("custom scalars", func(t *testing.T) {
		t.Parallel()
		s, err := Schema[ScalarEvent]()
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		writeProtocSchema(t, dir, s)
		const input = `
Time: -9223372036854775808
Delta: [-9223372036854775808, 0, 9223372036854775807]
At: 0
Code: "x\351\233\252"
Raw: "\000\377"
Tags: ["xb", "x"]
`
		want := ScalarEvent{
			Time:  testMillis{math.MinInt64},
			Delta: []testMillis{{math.MinInt64}, {0}, {math.MaxInt64}},
			At:    &testMillis{},
			Code:  testCode("\u96ea"),
			Raw:   testCode{0, 255},
			Tags:  []testCode{{'b'}, {}},
		}
		checkProtoc(t, bin, dir, "ScalarEvent", input, want)
	})
	t.Run("imported messages", func(t *testing.T) {
		t.Parallel()
		s, err := Schema[sampleSet]()
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		writeProtocSchema(t, dir, s)
		ds := importedCodecDescriptors(t)
		ds.File = ds.File[:1] // Supply the import. Have protoc compile the generated schema.
		deps, err := proto.Marshal(ds)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "imports.pb"), deps, 0o600); err != nil {
			t.Fatal(err)
		}
		const input = `
primary { a: -1 b: 9 }
baseline { b: -5 }
samples {}
samples { a: -9223372036854775808 }
samples { a: 9223372036854775807 b: 9 }
`
		want := sampleSet{
			Primary:  &samplePair{a: -1, b: 9},
			Baseline: samplePair{b: -5},
			Samples:  []samplePair{{}, {a: math.MinInt64}, {a: math.MaxInt64, b: 9}},
		}
		checkProtoc(t, bin, dir, "sampleSet", input, want, "--proto_path=.", "--descriptor_set_in=imports.pb")
	})
	t.Run("package and reserved numbers", func(t *testing.T) {
		t.Parallel()
		desc, err := Describe(reflect.TypeFor[wireEvent]())
		if err != nil {
			t.Fatal(err)
		}
		s, err := desc.Schema(SchemaOptions{
			Package: "fixtures.api",
			Reserved: map[reflect.Type][]int{
				reflect.TypeFor[wireEvent]():  {30, 15},
				reflect.TypeFor[wireDetail](): {3},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		writeProtocSchema(t, dir, s)
		checkProtoc(t, bin, dir, "fixtures.api.wireEvent", `detail { code: 8 } empty {}`, wireEvent{Detail: &wireDetail{Code: 8}})

		runProtoc(t, bin, dir, "--descriptor_set_out=fixture.pb", nil)
		files, err := protodesc.NewFiles(readProtocDescriptorSet(t, dir))
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range []struct {
			name protoreflect.FullName
			want [][2]protoreflect.FieldNumber
		}{
			{name: "fixtures.api.wireEvent", want: [][2]protoreflect.FieldNumber{{15, 16}, {30, 31}}},
			{name: "fixtures.api.wireDetail", want: [][2]protoreflect.FieldNumber{{3, 4}}},
		} {
			d, err := files.FindDescriptorByName(c.name)
			if err != nil {
				t.Fatal(err)
			}
			m, ok := d.(protoreflect.MessageDescriptor)
			if !ok {
				t.Fatalf("%s: got descriptor %T, want a message descriptor", c.name, d)
			}
			ranges := m.ReservedRanges()
			if ranges.Len() != len(c.want) {
				t.Fatalf("%s: got %d reserved ranges, want %v", c.name, ranges.Len(), c.want)
			}
			for i, want := range c.want {
				if got := ranges.Get(i); got != want {
					t.Fatalf("%s: reserved range %d = %v, want %v", c.name, i, got, want)
				}
			}
		}
	})
}

func readProtocDescriptorSet(t *testing.T, dir string) *descriptorpb.FileDescriptorSet {
	b, err := os.ReadFile(filepath.Join(dir, "fixture.pb")) //nolint:gosec // protoc wrote this file in t.TempDir.
	if err != nil {
		t.Fatal(err)
	}
	var ds descriptorpb.FileDescriptorSet
	if err := proto.Unmarshal(b, &ds); err != nil {
		t.Fatal(err)
	}
	return &ds
}

func writeProtocSchema(t *testing.T, dir, schema string) {
	if err := os.WriteFile(filepath.Join(dir, "fixture.proto"), []byte(schema), 0o600); err != nil {
		t.Fatal(err)
	}
}

func checkProtoc[T any](t *testing.T, bin, dir, message, input string, want T, flags ...string) T {
	ref := runProtoc(t, bin, dir, "--encode="+message, []byte(input), flags...)
	var got T
	if err := Unmarshal(ref, &got); err != nil {
		t.Fatalf("Unmarshal from protoc: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Unmarshal from protoc = %+v, want %+v", got, want)
	}
	b, err := Append(nil, &want)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b, ref) {
		t.Fatalf("Append = %x, protoc = %x", b, ref)
	}
	return got
}

func runProtoc(t *testing.T, bin, dir, action string, input []byte, flags ...string) []byte {
	c := exec.CommandContext(t.Context(), bin, append([]string{action, "fixture.proto"}, flags...)...)
	c.Dir = dir
	c.Stdin = bytes.NewReader(input)
	b, err := c.Output()
	if err != nil {
		if e, ok := errors.AsType[*exec.ExitError](err); ok {
			t.Fatalf("protoc %s: %v\n%s", action, err, e.Stderr)
		}
		t.Fatalf("protoc %s: %v", action, err)
	}
	return b
}
