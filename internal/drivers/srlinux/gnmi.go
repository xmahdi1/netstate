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

func pathElem(name string) *gnmi.PathElem {
	return &gnmi.PathElem{Name: name}
}

func keyedElem(name, key, value string) *gnmi.PathElem {
	return &gnmi.PathElem{Name: name, Key: map[string]string{key: value}}
}

// readExact reads a single native path. Missing data remains unknown unless
// the caller can establish absence from other data at that path.
func readExact(ctx context.Context, client gnmiGetter, dataType gnmi.GetRequest_DataType, path ...*gnmi.PathElem) (json.RawMessage, error) {
	reply, err := client.Get(ctx, &gnmi.GetRequest{
		Path: []*gnmi.Path{{Elem: path}}, Type: dataType, Encoding: gnmi.Encoding_JSON_IETF,
	})
	switch {
	case errors.Is(err, transport.ErrGNMINotFound):
		return nil, nil
	case errors.Is(err, transport.ErrUnauthorized):
		return nil, discovery.ErrDenied
	case errors.Is(err, transport.ErrTimeout):
		return nil, context.DeadlineExceeded
	case err != nil:
		return nil, err
	case reply == nil:
		return nil, discovery.ErrInvalidObservation
	}

	var value json.RawMessage
	for _, notice := range reply.Notification {
		if notice == nil || len(notice.Delete) != 0 || !nativePath(notice.Prefix) {
			return nil, discovery.ErrInvalidObservation
		}
		for _, update := range notice.Update {
			if update == nil || value != nil || !nativePath(update.Path) {
				return nil, discovery.ErrInvalidObservation
			}
			actual := append(slices.Clone(notice.Prefix.GetElem()), update.Path.GetElem()...)
			if !proto.Equal(&gnmi.Path{Elem: actual}, &gnmi.Path{Elem: path}) {
				return nil, discovery.ErrInvalidObservation
			}
			data := update.Val.GetJsonIetfVal()
			if !jsontext.Value(data).IsValid() {
				return nil, discovery.ErrInvalidObservation
			}
			value = data
		}
	}
	return value, nil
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
