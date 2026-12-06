package linuxfrr

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
)

func singleNativeOperation(kind string, resource intent.ResourceID, change any) ([]driver.NativeOperation, error) {
	payload, err := json.Marshal(change)
	if err != nil {
		return nil, err
	}
	return []driver.NativeOperation{{Kind: kind, Resource: resource, Payload: payload}}, nil
}

func decodeWrite(data []byte, value any) bool {
	return jsonv2.Unmarshal(data, value, jsonv2.RejectUnknownMembers(true)) == nil
}
