package intent

import (
	"bytes"
	"encoding/json/v2"
	"strings"
	"testing"
)

func FuzzJSONDevice(f *testing.F) {
	f.Add([]byte(deviceJSON))
	f.Add([]byte(strings.Replace(deviceJSON, `"name":`, `"name":"first", "n\u0061me":`, 1)))
	f.Add([]byte(strings.Repeat("[", maxDepth+1) + "0" + strings.Repeat("]", maxDepth+1)))
	f.Fuzz(func(t *testing.T, data []byte) {
		device, err := ParseDevice(data)
		if err == nil {
			checkDeviceRoundTrip(t, device)
		}
	})
}

func FuzzYAMLDevice(f *testing.F) {
	f.Add([]byte(deviceYAML))
	f.Add([]byte(deviceYAML + "---\n" + strings.Replace(deviceYAML, "example-switch", "other-switch", 1)))
	f.Add([]byte(strings.Replace(deviceYAML, "example-switch", "&name example-switch", 1) + "  other: *name\n"))
	f.Add([]byte(strings.Replace(deviceYAML, "example.mock", "!include other.yaml", 1)))
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > maxFileBytes {
			return
		}
		_ = readYAML(data, true, func(encoded []byte, _ int) error {
			device, err := decodeDevice(encoded)
			if err == nil {
				checkDeviceRoundTrip(t, device)
			}
			return err
		})
	})
}

func checkDeviceRoundTrip(t *testing.T, device Device) {
	t.Helper()
	encoded, err := json.Marshal(device, json.Deterministic(true))
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := decodeDevice(encoded)
	if err != nil {
		t.Fatalf("decoded device could not be read after encoding: %v", err)
	}
	reencoded, err := json.Marshal(decoded, json.Deterministic(true))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(encoded, reencoded) {
		t.Fatalf("encoding changed after a round trip:\n%s\n%s", encoded, reencoded)
	}
}
