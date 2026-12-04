package compiler

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"path/filepath"
	"strings"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
)

type Code string

const (
	CodeInvalidInput          Code = "invalid_input"
	CodeInvalidIntent         Code = "invalid_intent"
	CodeUnknownTarget         Code = "unknown_target"
	CodeDuplicateTarget       Code = "duplicate_target"
	CodeUnknownDriver         Code = "unknown_driver"
	CodeUnsupportedCapability Code = "unsupported_feature"
	CodeRenderFailed          Code = "render_failed"
	CodeCanceled              Code = "canceled"
)

type Diagnostic struct {
	Code    Code   `json:"code"`
	Path    string `json:"path"`
	File    string `json:"file,omitempty"`
	Message string `json:"message"`
}

func diagnostic(code Code, path string, err error) Diagnostic {
	return Diagnostic{Code: code, Path: path, Message: err.Error()}
}

func inputDiagnostic(code Code, filename string, err error) Diagnostic {
	var file, path string
	for cause := err; cause != nil; cause = errors.Unwrap(cause) {
		switch cause := cause.(type) {
		case *intent.InputError:
			if file == "" {
				file = cause.File
			}
			if path == "" {
				path = cause.Path
			}
		case *json.SemanticError:
			if path == "" {
				path = string(cause.JSONPointer)
			}
		case *jsontext.SyntacticError:
			if path == "" {
				path = string(cause.JSONPointer)
			}
		}
	}
	if path == "" {
		path = "/"
	}
	if file == "" {
		file = filename
	}
	if relative, err := filepath.Rel(filepath.Dir(filename), file); err == nil && filepath.IsLocal(relative) {
		file = filepath.ToSlash(relative)
	}
	return Diagnostic{Code: code, Path: path, File: file, Message: err.Error()}
}

func capabilityDiagnostic(path string, err error) Diagnostic {
	code := CodeUnsupportedCapability
	var driverCode driver.ErrorCode
	if errors.As(err, &driverCode) {
		code = Code(driverCode)
	}
	return diagnostic(code, path, err)
}

var pathEscapes = strings.NewReplacer("~", "~0", "/", "~1")

func resourcePath(id intent.ResourceID) string {
	return "/resources/" + string(id.Kind) + "/" + pathEscapes.Replace(string(id.Scope)) + "/" + pathEscapes.Replace(string(id.Name))
}
