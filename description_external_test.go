package protobuf_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/maruel/protobuf"

	"google.golang.org/protobuf/reflect/protoreflect"
)

// ScalarEvent deliberately collides with protobuf.ScalarEvent.
type ScalarEvent struct{}

type describeCollision struct {
	Event ScalarEvent `protobuf:"1"`
}

type describeFirst struct {
	Shared *describeShared `protobuf:"3,name=shared"`
	Delta  *int32          `protobuf:"1,zigzag,name=delta"`
	Local  string
}

type describeSecond struct {
	Shared []describeShared `protobuf:"1,name=shared"`
}

type describeShared struct {
	Next  *describeShared `protobuf:"2,name=next"`
	Bytes [][]byte        `protobuf:"1,name=data"`
}

func TestDescribe(t *testing.T) {
	t.Parallel()
	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		d, err := protobuf.Describe()
		if err != nil {
			t.Fatal(err)
		}
		if got := slices.Collect(d.Messages()); len(got) != 0 {
			t.Fatalf("empty description yielded %d messages", len(got))
		}
	})
	t.Run("error", func(t *testing.T) {
		t.Parallel()
		t.Run("nil type", func(t *testing.T) {
			t.Parallel()
			_, err := protobuf.Describe(nil)
			if err == nil || !strings.Contains(err.Error(), "nil message type") {
				t.Fatalf("expected nil message type error, got %v", err)
			}
		})
		t.Run("colliding names across root graphs", func(t *testing.T) {
			t.Parallel()
			_, err := protobuf.Describe(reflect.TypeFor[protobuf.ScalarEvent](), reflect.TypeFor[describeCollision]())
			if err == nil || !strings.Contains(err.Error(), `share message name "ScalarEvent"`) {
				t.Fatalf("expected a collision on ScalarEvent, got %v", err)
			}
		})
	})
}

func TestDescription(t *testing.T) {
	t.Parallel()
	t.Run("Messages", func(t *testing.T) {
		t.Parallel()
		first := reflect.TypeFor[describeFirst]()
		second := reflect.TypeFor[describeSecond]()
		shared := reflect.TypeFor[describeShared]()
		d, err := protobuf.Describe(first, second, shared, first)
		if err != nil {
			t.Fatal(err)
		}
		messages := d.Messages()
		for m := range messages {
			if m.Type != first {
				t.Fatalf("first message type = %v, want %v", m.Type, first)
			}
			break
		}
		var got []reflect.Type
		for m := range messages {
			got = append(got, m.Type)
		}
		want := []reflect.Type{first, shared, second}
		if !slices.Equal(got, want) {
			t.Fatalf("message types = %v, want %v", got, want)
		}
	})
	t.Run("Schema", func(t *testing.T) {
		t.Parallel()
		first := reflect.TypeFor[describeFirst]()
		shared := reflect.TypeFor[describeShared]()
		d, err := protobuf.Describe(first)
		if err != nil {
			t.Fatal(err)
		}
		t.Run("empty options", func(t *testing.T) {
			t.Parallel()
			d, err := protobuf.Describe(reflect.TypeFor[describeFirst](), reflect.TypeFor[describeSecond]())
			if err != nil {
				t.Fatal(err)
			}
			const want = `syntax = "proto3";

message describeFirst {
  optional sint32 delta = 1;
  .describeShared shared = 3;
}

message describeShared {
  repeated bytes data = 1;
  .describeShared next = 2;
}

message describeSecond {
  repeated .describeShared shared = 1;
}
`
			got, err := d.Schema(protobuf.SchemaOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Fatalf("Schema:\n%s\nwant:\n%s", got, want)
			}
		})
		t.Run("valid", func(t *testing.T) {
			t.Parallel()
			numbers := []int{536870911, 4}
			got, err := d.Schema(protobuf.SchemaOptions{
				Package:  "events.v1",
				Reserved: map[reflect.Type][]int{first: {2}, shared: numbers},
			})
			if err != nil {
				t.Fatal(err)
			}
			const want = `syntax = "proto3";

package events.v1;

message describeFirst {
  reserved 2;
  optional sint32 delta = 1;
  .events.v1.describeShared shared = 3;
}

message describeShared {
  reserved 4, 536870911;
  repeated bytes data = 1;
  .events.v1.describeShared next = 2;
}
`
			if got != want {
				t.Fatalf("Schema:\n%s\nwant:\n%s", got, want)
			}
			if !slices.Equal(numbers, []int{536870911, 4}) {
				t.Fatalf("Schema changed caller's reserved numbers: %v", numbers)
			}
		})
		t.Run("error", func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name string
				opts protobuf.SchemaOptions
				want string
			}{
				{"invalid identifier", protobuf.SchemaOptions{Package: "foo.3bar"}, "invalid package"},
				{"empty segment", protobuf.SchemaOptions{Package: "foo..bar"}, "invalid package"},
				{"unknown message", protobuf.SchemaOptions{Reserved: map[reflect.Type][]int{reflect.TypeFor[describeSecond](): {4}}}, "unknown protobuf message"},
				{"duplicate", protobuf.SchemaOptions{Reserved: map[reflect.Type][]int{first: {2, 4, 2}}}, "duplicate reserved number 2"},
				{"zero", protobuf.SchemaOptions{Reserved: map[reflect.Type][]int{first: {0}}}, "reserved number 0"},
				{"too large", protobuf.SchemaOptions{Reserved: map[reflect.Type][]int{first: {1 << 29}}}, "reserved number 536870912"},
				{"live field", protobuf.SchemaOptions{Reserved: map[reflect.Type][]int{shared: {2}}}, "field next uses reserved number 2"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					got, err := d.Schema(tc.opts)
					if got != "" || err == nil || !strings.Contains(err.Error(), tc.want) {
						t.Fatalf("Schema = %q, %v, want empty output and %q", got, err, tc.want)
					}
				})
			}
		})
	})
}

func TestMessageDescription(t *testing.T) {
	t.Parallel()
	t.Run("Fields", func(t *testing.T) {
		t.Parallel()
		d, err := protobuf.Describe(reflect.TypeFor[describeFirst]())
		if err != nil {
			t.Fatal(err)
		}
		m := slices.Collect(d.Messages())[0]
		fields := m.Fields()
		for f := range fields {
			if f.Name != "delta" {
				t.Fatalf("first field name = %q, want delta", f.Name)
			}
			break
		}
		want := []protobuf.FieldDescription{
			{Index: 1, Name: "delta", Number: 1, Kind: protoreflect.Sint32Kind, Optional: true},
			{Index: 0, Name: "shared", Number: 3, Kind: protoreflect.MessageKind, MessageType: reflect.TypeFor[describeShared]()},
		}
		if got := slices.Collect(fields); !slices.Equal(got, want) {
			t.Fatalf("fields = %+v, want %+v", got, want)
		}
	})
}
