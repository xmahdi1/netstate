package intent

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"regexp"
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

type documentHeader struct {
	APIVersion APIVersion `json:"apiVersion"`
	Kind       Kind       `json:"kind"`
}

func readDocumentHeader(data []byte) (documentHeader, error) {
	var header documentHeader
	if err := json.Unmarshal(data, &header); err != nil {
		return documentHeader{}, err
	}
	if header.APIVersion != V1Alpha1 {
		return documentHeader{}, fmt.Errorf("apiVersion must be %q", V1Alpha1)
	}
	return header, nil
}

func decodeVersioned(data []byte, target any) error {
	if _, err := readDocumentHeader(data); err != nil {
		return err
	}
	err := json.Unmarshal(data, target, json.RejectUnknownMembers(true))
	var semantic *json.SemanticError
	if errors.As(err, &semantic) && errors.Is(err, json.ErrUnknownName) {
		return &InputError{Path: string(semantic.JSONPointer), Err: fmt.Errorf("%s: unknown field %q", semantic.JSONPointer, semantic.JSONPointer.LastToken())}
	}
	return err
}

var credentialPattern = regexp.MustCompile(`^secret://[a-z0-9]+(-[a-z0-9]+)*(/[a-z0-9]+(-[a-z0-9]+)*)*$`)
var errCredentialRef = errors.New("credentialRef must be a secret:// reference with slash-separated names")

// Validate checks the reference syntax without resolving it.
func (ref CredentialRef) Validate() error {
	if !credentialPattern.MatchString(string(ref)) {
		return errCredentialRef
	}
	return nil
}

func (ref *CredentialRef) UnmarshalJSON(data []byte) error {
	var name string
	if err := json.Unmarshal(data, &name); err != nil {
		return errCredentialRef
	}
	parsed := CredentialRef(name)
	if err := parsed.Validate(); err != nil {
		return err
	}
	*ref = parsed
	return nil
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
