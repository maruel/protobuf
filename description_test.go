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
	t.Run("Proto3", func(t *testing.T) {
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
		if got := d.Proto3(); got != want {
			t.Fatalf("Proto3:\n%s\nwant:\n%s", got, want)
		}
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
