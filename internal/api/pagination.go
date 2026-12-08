package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
)

type page[T any] struct {
	Items      []T    `json:"items"`
	NextCursor string `json:"nextCursor,omitempty"`
}

func writePage[T any](w http.ResponseWriter, r *http.Request, items []T, key [32]byte, revision string) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	limit := 25
	if values, exists := query["limit"]; exists && err == nil {
		limit, err = parseLimit(values)
	}
	offset := 0
	if values, exists := query["cursor"]; exists && err == nil {
		if len(values) != 1 {
			err = errInvalidPage
		} else {
			offset, err = readCursor(r, key, revision, values[0], len(items))
		}
	}
	if err != nil {
		writeProblem(w, CorrelationID(r.Context()), http.StatusBadRequest, "invalid_request")
		return
	}
	end := offset + min(limit, len(items)-offset)
	result := page[T]{Items: items[offset:end]}
	if end < len(items) {
		result.NextCursor = base64.RawURLEncoding.EncodeToString(signCursor(r, key, revision, uint64(end)))
	}
	writeJSON(w, result)
}

var errInvalidPage = errors.New("invalid pagination parameters")

func parseLimit(values []string) (int, error) {
	if len(values) != 1 {
		return 0, errInvalidPage
	}
	limit, err := strconv.Atoi(values[0])
	if err != nil || limit < 1 || limit > 100 {
		return 0, errInvalidPage
	}
	return limit, nil
}

func readCursor(r *http.Request, key [32]byte, revision, cursor string, size int) (int, error) {
	offset, err := readSignedCursor(r, key, revision, cursor)
	if err != nil || offset >= uint64(size) {
		return 0, errInvalidPage
	}
	return int(offset), nil
}

func readSignedCursor(r *http.Request, key [32]byte, revision, cursor string) (uint64, error) {
	const cursorBytes = 8 + sha256.Size
	if len(cursor) != base64.RawURLEncoding.EncodedLen(cursorBytes) {
		return 0, errInvalidPage
	}
	data, err := base64.RawURLEncoding.Strict().DecodeString(cursor)
	if err != nil || len(data) != cursorBytes {
		return 0, errInvalidPage
	}
	offset := binary.BigEndian.Uint64(data)
	if !hmac.Equal(data, signCursor(r, key, revision, offset)) {
		return 0, errInvalidPage
	}
	return offset, nil
}

func signCursor(r *http.Request, key [32]byte, revision string, offset uint64) []byte {
	principal, _ := PrincipalFrom(r.Context())
	data := binary.BigEndian.AppendUint64(make([]byte, 0, 8+sha256.Size), offset)
	mac := hmac.New(sha256.New, key[:])
	_, _ = fmt.Fprintf(mac, "%q\n%q\n%q\n", principal.ID(), r.URL.Path, revision)
	_, _ = mac.Write(data)
	return mac.Sum(data)
}
