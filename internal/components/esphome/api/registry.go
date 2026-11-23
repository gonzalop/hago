package api

import (
	"fmt"
	"reflect"

	"github.com/gonzalop/hago/internal/components/esphome/api/pb"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
)

var (
	idToFactory = map[uint16]func() proto.Message{}
	typeToID    = map[reflect.Type]uint16{}
)

func init() {
	msgs := pb.File_api_proto.Messages()
	for i := range msgs.Len() {
		md := msgs.Get(i)
		idVal := proto.GetExtension(md.Options(), pb.E_Id)
		id, ok := idVal.(uint32)
		if !ok || id == 0 {
			continue
		}
		mt, err := protoregistry.GlobalTypes.FindMessageByName(md.FullName())
		if err != nil {
			panic(fmt.Sprintf("esphome/api: message %s not found in GlobalTypes: %v", md.FullName(), err))
		}
		msgID := uint16(id)
		factory := func() proto.Message {
			return mt.New().Interface()
		}
		idToFactory[msgID] = factory
		typeToID[reflect.TypeOf(mt.Zero().Interface())] = msgID
	}
}

// MessageID returns the ESPHome wire message ID for msg.
func MessageID(msg proto.Message) (uint16, bool) {
	id, ok := typeToID[reflect.TypeOf(msg)]
	return id, ok
}

// DecodeMessage decodes a protobuf payload for the given ESPHome wire message ID.
// If the message ID is unknown, it returns (nil, nil) so callers can ignore
// newer/unrecognized messages without breaking forward compatibility.
func DecodeMessage(id uint16, payload []byte) (proto.Message, error) {
	factory, ok := idToFactory[id]
	if !ok {
		return nil, nil
	}
	msg := factory()
	if len(payload) > 0 {
		if err := proto.Unmarshal(payload, msg); err != nil {
			return nil, fmt.Errorf("unmarshal message %d (%s): %w", id, msg.ProtoReflect().Descriptor().Name(), err)
		}
	}
	return msg, nil
}

// EncodeMessage marshals msg and returns its wire message ID and protobuf bytes.
func EncodeMessage(msg proto.Message) (uint16, []byte, error) {
	id, ok := MessageID(msg)
	if !ok {
		return 0, nil, fmt.Errorf("esphome/api: unknown message type %T", msg)
	}
	data, err := proto.Marshal(msg)
	if err != nil {
		return 0, nil, fmt.Errorf("marshal message %d (%T): %w", id, msg, err)
	}
	return id, data, nil
}

// MessageName returns the protobuf descriptor name for an ID, or "unknown(<id>)".
func MessageName(id uint16) protoreflect.Name {
	if factory, ok := idToFactory[id]; ok {
		return factory().ProtoReflect().Descriptor().Name()
	}
	return protoreflect.Name(fmt.Sprintf("unknown(%d)", id))
}
