package api

import (
	"encoding/base64"
	"math"
	"net/http"
	"net/url"
	"time"

	"github.com/xmahdi1/netstate/internal/state"
)

const auditCursorScope = "audit"

type auditEventView struct {
	Sequence      int64       `json:"sequence"`
	Time          time.Time   `json:"time"`
	Actor         string      `json:"actor"`
	Action        string      `json:"action"`
	Outcome       string      `json:"outcome"`
	CorrelationID string      `json:"correlationId"`
	PlanID        string      `json:"planId,omitempty"`
	JobID         string      `json:"jobId,omitempty"`
	RunID         state.RunID `json:"runId,omitempty"`
	ApprovalID    string      `json:"approvalId,omitempty"`
}

func (routes *jobRoutes) listAuditEvents(w http.ResponseWriter, r *http.Request, workspace workspaceView) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	limit := 25
	if values, exists := query["limit"]; exists && err == nil {
		limit, err = parseLimit(values)
	}
	var before uint64
	if values, exists := query["cursor"]; exists && err == nil {
		if len(values) != 1 {
			err = errInvalidPage
		} else {
			before, err = readSignedCursor(r, routes.cursorKey, auditCursorScope, values[0])
			if before == 0 || before > math.MaxInt64 {
				err = errInvalidPage
			}
		}
	}
	if err != nil {
		writeProblem(w, CorrelationID(r.Context()), http.StatusBadRequest, "invalid_request")
		return
	}
	events, err := routes.store.AuditEvents(r.Context(), workspace.metadata.ID, int64(before), limit+1)
	if err != nil {
		writeJobError(w, r, err)
		return
	}
	result := page[auditEventView]{Items: make([]auditEventView, 0, min(limit, len(events)))}
	for _, event := range events[:min(limit, len(events))] {
		result.Items = append(result.Items, auditEventView(event))
	}
	if len(events) > limit {
		cursor := signCursor(r, routes.cursorKey, auditCursorScope, uint64(events[limit-1].Sequence))
		result.NextCursor = base64.RawURLEncoding.EncodeToString(cursor)
	}
	writeJSON(w, result)
}
