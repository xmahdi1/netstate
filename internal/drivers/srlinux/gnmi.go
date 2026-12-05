package srlinux

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"slices"

	"github.com/openconfig/gnmi/proto/gnmi"
	"github.com/xmahdi1/netstate/internal/discovery"
	"github.com/xmahdi1/netstate/internal/transport"
	"google.golang.org/protobuf/proto"
)

type gnmiGetter interface {
	Get(context.Context, *gnmi.GetRequest) (*gnmi.GetResponse, error)
}

type nativeUpdate struct {
	path  []*gnmi.PathElem
	value json.RawMessage
}

type nativeReply struct {
	updates []nativeUpdate
	empty   bool
}

func pathElem(name string) *gnmi.PathElem {
	return &gnmi.PathElem{Name: name}
}

func keyedElem(name, key, value string) *gnmi.PathElem {
	return &gnmi.PathElem{Name: name, Key: map[string]string{key: value}}
}

// readExact reads a single native path. Missing data remains unknown unless
// the caller can establish absence from other data at that path.
func readExact(ctx context.Context, client gnmiGetter, dataType gnmi.GetRequest_DataType, path ...*gnmi.PathElem) (json.RawMessage, error) {
	reply, err := readExactReply(ctx, client, dataType, path...)
	if err != nil || len(reply.updates) == 0 {
		return nil, err
	}
	return reply.updates[0].value, nil
}

func readExactReply(ctx context.Context, client gnmiGetter, dataType gnmi.GetRequest_DataType, path ...*gnmi.PathElem) (nativeReply, error) {
	reply, err := readNative(ctx, client, dataType, path)
	if err != nil || len(reply.updates) == 0 {
		return reply, err
	}
	if len(reply.updates) != 1 || !samePath(reply.updates[0].path, path) {
		return nativeReply{}, discovery.ErrInvalidObservation
	}
	return reply, nil
}

func samePath(a, b []*gnmi.PathElem) bool {
	return proto.Equal(&gnmi.Path{Elem: a}, &gnmi.Path{Elem: b})
}

func readNative(ctx context.Context, client gnmiGetter, dataType gnmi.GetRequest_DataType, path []*gnmi.PathElem) (nativeReply, error) {
	reply, err := client.Get(ctx, &gnmi.GetRequest{
		Path: []*gnmi.Path{{Elem: path}}, Type: dataType, Encoding: gnmi.Encoding_JSON_IETF,
	})
	switch {
	case errors.Is(err, transport.ErrGNMINotFound):
		return nativeReply{}, nil
	case errors.Is(err, transport.ErrUnauthorized):
		return nativeReply{}, discovery.ErrDenied
	case errors.Is(err, transport.ErrTimeout):
		return nativeReply{}, context.DeadlineExceeded
	case err != nil:
		return nativeReply{}, err
	case reply == nil:
		return nativeReply{}, discovery.ErrInvalidObservation
	}

	var result nativeReply
	for _, notice := range reply.Notification {
		if notice == nil || len(notice.Delete) != 0 || !nativePath(notice.Prefix) {
			return nativeReply{}, discovery.ErrInvalidObservation
		}
		if len(reply.Notification) == 1 && len(reply.Extension) == 0 && notice.Timestamp > 0 &&
			len(notice.Update) == 0 && len(notice.Prefix.GetElem()) == 0 {
			// The pinned device acknowledges an exact lookup with no matching data.
			result.empty = true
		}
		for _, update := range notice.Update {
			if update == nil || update.Duplicates != 0 || !nativePath(update.Path) {
				return nativeReply{}, discovery.ErrInvalidObservation
			}
			actual := append(slices.Clone(notice.Prefix.GetElem()), update.Path.GetElem()...)
			data := update.Val.GetJsonIetfVal()
			if !jsontext.Value(data).IsValid() {
				return nativeReply{}, discovery.ErrInvalidObservation
			}
			result.updates = append(result.updates, nativeUpdate{path: actual, value: data})
		}
	}
	return result, nil
}

func nativePath(path *gnmi.Path) bool {
	return path == nil || len(path.Element) == 0 && path.Target == "" && path.Origin == ""
}

func readString(ctx context.Context, client gnmiGetter, dataType gnmi.GetRequest_DataType, path ...*gnmi.PathElem) (*string, error) {
	data, err := readExact(ctx, client, dataType, path...)
	if err != nil || data == nil {
		return nil, err
	}
	var value *string
	if err := jsonv2.Unmarshal(data, &value); err != nil {
		return nil, discovery.ErrInvalidObservation
	}
	return value, nil
}
