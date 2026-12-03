package intent

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
)

const (
	maxFileBytes = 1 << 20
	maxDepth     = 32
)

func checkJSON(data []byte) error {
	if len(data) > maxFileBytes {
		return fmt.Errorf("file exceeds %d bytes", maxFileBytes)
	}
	decoder := jsontext.NewDecoder(bytes.NewReader(data))
	for {
		if _, err := decoder.ReadToken(); err != nil {
			return fmt.Errorf("invalid JSON: %w", err)
		}
		if decoder.StackDepth() > maxDepth {
			return fmt.Errorf("%s: JSON nesting exceeds %d levels", decoder.StackPointer(), maxDepth)
		}
		if decoder.StackDepth() == 0 {
			break
		}
	}
	if _, err := decoder.ReadToken(); err != io.EOF {
		return errors.New("expected a single JSON document")
	}
	return nil
}

func decodeVersioned(data []byte, target any) error {
	var header struct {
		APIVersion APIVersion `json:"apiVersion"`
	}
	if err := json.Unmarshal(data, &header); err != nil {
		return err
	}
	switch header.APIVersion {
	case V1Alpha1:
		if err := json.Unmarshal(data, target, json.RejectUnknownMembers(true)); err != nil {
			var semantic *json.SemanticError
			if errors.As(err, &semantic) && errors.Is(err, json.ErrUnknownName) {
				return fmt.Errorf("%s: unknown field %q", semantic.JSONPointer, semantic.JSONPointer.LastToken())
			}
			return err
		}
		return nil
	default:
		return fmt.Errorf("apiVersion must be %q", V1Alpha1)
	}
}

func (management *ManagementSpec) UnmarshalJSON(data []byte) error {
	type fields ManagementSpec
	var decoded fields
	if err := json.Unmarshal(data, &decoded, json.RejectUnknownMembers(true)); err != nil {
		return err
	}
	if !decoded.Address.IsValid() || decoded.Address.Zone() != "" {
		return errors.New("address must be an IPv4 or IPv6 literal without a zone")
	}
	*management = ManagementSpec(decoded)
	return nil
}
