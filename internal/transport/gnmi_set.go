package transport

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"unicode"
	"unicode/utf8"

	"github.com/openconfig/gnmi/proto/gnmi"
	"github.com/xmahdi1/netstate/internal/intent"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

var (
	ErrGNMISetRejected = errors.New("gNMI set was rejected")
	ErrGNMISetUnknown  = errors.New("gNMI set outcome is uncertain; reobserve before another attempt")
	ErrGNMISetUsed     = errors.New("gNMI write session already dispatched a set")
)

const (
	maxSetBytes      = 1 << 20
	maxSetOperations = 128
)

// GNMIWriteScope authorizes one exact path. The trusted adapter enrolls paths
// from its supported model and manages the values allowed at each path.
type GNMIWriteScope struct {
	Path   *gnmi.Path
	Update bool
	Delete bool
}

type GNMIWriteAuthentication struct {
	ReadAccount   GNMIAuthentication
	User          string
	CredentialRef intent.CredentialRef
}

// GNMIWriter permits one Set on an enrolled TLS endpoint. The caller manages
// durable approvals, readback and reconciliation before opening another writer.
type GNMIWriter struct {
	*gnmiSession
	scope map[string]GNMIWriteScope
	used  atomic.Bool
}

func (v *Verifier) OpenGNMIWriter(ctx context.Context, device intent.ResourceID, auth GNMIWriteAuthentication, scope []GNMIWriteScope) (*GNMIWriter, error) {
	if !validIdentity(auth.ReadAccount.User) || auth.ReadAccount.CredentialRef.Validate() != nil ||
		auth.User == auth.ReadAccount.User || auth.CredentialRef == auth.ReadAccount.CredentialRef || len(scope) == 0 {
		return nil, ErrInvalidEnrollment
	}
	enrolled := make(map[string]GNMIWriteScope, len(scope))
	for _, entry := range scope {
		if !validWritePath(entry.Path, false) || (!entry.Update && !entry.Delete) {
			return nil, ErrInvalidEnrollment
		}
		key := writePathKey(entry.Path)
		if _, exists := enrolled[key]; exists {
			return nil, ErrInvalidEnrollment
		}
		enrolled[key] = GNMIWriteScope{Update: entry.Update, Delete: entry.Delete}
	}
	session, err := v.openGNMI(ctx, device, GNMIAuthentication{
		User: auth.User, CredentialRef: auth.CredentialRef, Fingerprint: auth.ReadAccount.Fingerprint,
	})
	if err != nil {
		return nil, err
	}
	return &GNMIWriter{gnmiSession: session, scope: enrolled}, nil
}

func (w *GNMIWriter) Close() error {
	w.close()
	return nil
}

// Set sends one bounded transaction. A successful response identifies every
// requested path and operation. The caller still verifies observed state.
func (w *GNMIWriter) Set(ctx context.Context, request *gnmi.SetRequest) error {
	if w.used.Load() {
		return ErrGNMISetUsed
	}
	if request == nil || proto.Size(request) > maxSetBytes {
		return ErrGNMISetRejected
	}
	request = proto.CloneOf(request)
	expected, err := w.checkSet(request)
	if err != nil {
		return err
	}
	if err := w.ctx.Err(); err != nil {
		return errors.Join(ErrGNMISetRejected, safeError(w.ctx, err))
	}
	if err := ctx.Err(); err != nil {
		return errors.Join(ErrGNMISetRejected, err)
	}
	if !w.used.CompareAndSwap(false, true) {
		return ErrGNMISetUsed
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(w.ctx, cancel)
	defer stop()
	defer w.Close()

	response, err := w.client.Set(ctx, request)
	if err != nil {
		return setRPCError(w.ctx, ctx, err)
	}
	if !confirmedSet(response, expected) {
		return ErrGNMISetUnknown
	}
	return nil
}

type setOperation struct {
	path *gnmi.Path
	op   gnmi.UpdateResult_Operation
}

func (w *GNMIWriter) checkSet(request *gnmi.SetRequest) ([]setOperation, error) {
	count := len(request.Delete) + len(request.Update)
	if !emptySetPrefix(request.Prefix) || len(request.Extension) != 0 || len(request.Replace) != 0 ||
		len(request.UnionReplace) != 0 || len(request.ProtoReflect().GetUnknown()) != 0 ||
		count == 0 || count > maxSetOperations {
		return nil, ErrGNMISetRejected
	}
	operations := make([]setOperation, 0, count)
	for _, path := range request.Delete {
		if !validWritePath(path, false) || !w.scope[writePathKey(path)].Delete {
			return nil, ErrGNMISetRejected
		}
		operations = append(operations, setOperation{path, gnmi.UpdateResult_DELETE})
	}
	for _, update := range request.Update {
		if update == nil || !validWritePath(update.Path, false) || !w.scope[writePathKey(update.Path)].Update ||
			update.Val == nil || update.Value != nil || update.Duplicates != 0 ||
			len(update.ProtoReflect().GetUnknown()) != 0 || len(update.Val.ProtoReflect().GetUnknown()) != 0 {
			return nil, ErrGNMISetRejected
		}
		value := jsontext.Value(update.Val.GetJsonIetfVal())
		if !value.IsValid() || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return nil, ErrGNMISetRejected
		}
		operations = append(operations, setOperation{update.Path, gnmi.UpdateResult_UPDATE})
	}
	if overlappingSetPaths(operations) {
		return nil, ErrGNMISetRejected
	}
	return operations, nil
}

func overlappingSetPaths(operations []setOperation) bool {
	for i, operation := range operations {
		for _, other := range operations[:i] {
			if pathsOverlap(operation.path, other.path) {
				return true
			}
		}
	}
	return false
}

func pathsOverlap(a, b *gnmi.Path) bool {
	for i := 0; i < min(len(a.Elem), len(b.Elem)); i++ {
		left, right := a.Elem[i], b.Elem[i]
		if left.Name != right.Name {
			return false
		}
		for key, value := range left.Key {
			if other, ok := right.Key[key]; ok && other != value {
				return false
			}
		}
	}
	return true
}

func confirmedSet(response *gnmi.SetResponse, expected []setOperation) bool {
	if response == nil || !validWritePath(response.Prefix, true) || !successfulSetStatus(response.Message) ||
		len(response.Extension) != 0 || len(response.ProtoReflect().GetUnknown()) != 0 ||
		len(response.Response) != len(expected) {
		return false
	}
	for i, result := range response.Response {
		if result == nil || !validWritePath(result.Path, true) || result.Op != expected[i].op ||
			!successfulSetStatus(result.Message) || len(result.ProtoReflect().GetUnknown()) != 0 {
			return false
		}
		path := &gnmi.Path{Elem: append(slices.Clone(response.Prefix.GetElem()), result.Path.GetElem()...)}
		if !proto.Equal(expected[i].path, path) {
			return false
		}
	}
	return true
}

func successfulSetStatus(result *gnmi.Error) bool {
	return result == nil || (result.Code == 0 && result.Message == "" && result.Data == nil &&
		len(result.ProtoReflect().GetUnknown()) == 0)
}

func setRPCError(session, request context.Context, err error) error {
	if session.Err() != nil {
		return errors.Join(ErrGNMISetUnknown, safeError(session, session.Err()))
	}
	if request.Err() != nil {
		return errors.Join(ErrGNMISetUnknown, safeError(request, request.Err()))
	}
	switch status.Code(err) {
	case codes.InvalidArgument, codes.FailedPrecondition, codes.Unimplemented, codes.Aborted:
		return ErrGNMISetRejected
	case codes.Unauthenticated:
		return errors.Join(ErrGNMISetRejected, ErrCredential)
	case codes.PermissionDenied:
		return errors.Join(ErrGNMISetRejected, ErrUnauthorized)
	case codes.DeadlineExceeded:
		return errors.Join(ErrGNMISetUnknown, ErrTimeout)
	case codes.Canceled:
		return errors.Join(ErrGNMISetUnknown, context.Canceled)
	default:
		return ErrGNMISetUnknown
	}
}

func emptySetPrefix(path *gnmi.Path) bool {
	return validWritePath(path, true) && len(path.GetElem()) == 0
}

func validWritePath(path *gnmi.Path, allowEmpty bool) bool {
	if path == nil {
		return allowEmpty
	}
	if path.Target != "" || path.Origin != "" || len(path.Element) != 0 ||
		(!allowEmpty && len(path.Elem) == 0) || len(path.ProtoReflect().GetUnknown()) != 0 {
		return false
	}
	for _, element := range path.Elem {
		if element == nil || !validPathName(element.Name) || len(element.ProtoReflect().GetUnknown()) != 0 {
			return false
		}
		for key, value := range element.Key {
			if !validPathName(key) || value == "" || !utf8.ValidString(value) ||
				strings.Contains(value, "*") || strings.ContainsFunc(value, unicode.IsControl) {
				return false
			}
		}
	}
	return true
}

func validPathName(name string) bool {
	return name != "" && utf8.ValidString(name) && name != "." && name != ".." && name != "..." && !strings.ContainsAny(name, "*/[]") &&
		!strings.ContainsFunc(name, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) })
}

func writePathKey(path *gnmi.Path) string {
	data, _ := (proto.MarshalOptions{Deterministic: true}).Marshal(path)
	return string(data)
}
