package protobuf_test

import (
	"bytes"
	"fmt"
	"reflect"

	"github.com/maruel/protobuf"
)

func ExampleRawMessage_Iter() {
	type Event struct {
		Sequence uint64 `protobuf:"1"`
		Text     string `protobuf:"2"`
	}

	var buf bytes.Buffer
	w := protobuf.NewWriter(&buf)
	if err := w.Write(&Event{Sequence: 42, Text: "started"}); err != nil {
		panic(err)
	}

	r := protobuf.NewReader(&buf)
	raw, err := r.ReadRaw()
	if err != nil {
		panic(err)
	}
	for f, err := range raw.Iter() {
		if err != nil {
			panic(err)
		}
		fmt.Printf("field %d, wire type %d, value %x\n", f.Number, f.WireType, f.Value)
	}

	// Output:
	// field 1, wire type 0, value 2a
	// field 2, wire type 2, value 0773746172746564
}

func ExampleDescription_Schema() {
	type Event struct {
		Text string `protobuf:"1,name=text"`
	}
	type Envelope struct {
		Events []Event `protobuf:"1,name=events"`
	}
	desc, err := protobuf.Describe(reflect.TypeFor[Envelope]())
	if err != nil {
		panic(err)
	}
	src, err := desc.Schema(protobuf.SchemaOptions{
		Package:  "events.v1",
		Reserved: map[reflect.Type][]int{reflect.TypeFor[Event](): {3}},
	})
	if err != nil {
		panic(err)
	}
	fmt.Print(src)
	// Output:
	// syntax = "proto3";
	//
	// package events.v1;
	//
	// message Envelope {
	//   repeated .events.v1.Event events = 1;
	// }
	//
	// message Event {
	//   reserved 3;
	//   string text = 1;
	// }
}

func ExampleRawMessage_Unknown() {
	type Event struct {
		ID      uint64                 `protobuf:"1"`
		Unknown protobuf.UnknownFields `protobuf:",unknown"`
	}

	// A newer sender added field 2.
	raw := protobuf.RawMessage{0x08, 7, 0x10, 42}
	for f, err := range raw.Unknown[Event]() {
		if err != nil {
			panic(err)
		}
		fmt.Println("unexpected field", f.Number)
	}

	// Retain the new field while editing an older version of the message.
	var event Event
	if err := raw.Decode(&event); err != nil {
		panic(err)
	}
	event.ID++
	out, err := protobuf.Append(nil, &event)
	if err != nil {
		panic(err)
	}
	fmt.Printf("% x\n", out)
	// Output:
	// unexpected field 2
	// 08 08 10 2a
}
