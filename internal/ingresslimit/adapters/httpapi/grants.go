package httpapi

import (
	"errors"
	"log/slog"
	"net/http"
	"time"

	"go.idp.xyz/idp-gateway/internal/ingresslimit/adapters/wire"
	"go.idp.xyz/idp-gateway/internal/ingresslimit/application"
	"go.idp.xyz/idp-gateway/internal/ingresslimit/domain"
	"go.idp.xyz/idp-gateway/internal/ingresslimit/ports"
)

// 接口权限（ADR-0045）的管理接口：读整张表，设一项，删一项。没有配 --grants 时三个都答 404 grants_not_configured。

func (a *Admin) readGrants(w http.ResponseWriter) {
	view, err := a.service.Grants()
	if err != nil {
		status, body := errorStatus(err)
		writeJSON(w, status, body)
		return
	}
	entries := make([]wire.Grant, len(view.Entries))
	for i, entry := range view.Entries {
		entries[i] = wire.FromGrant(entry)
	}
	body := map[string]any{
		"version":         view.Version,
		"read_at":         view.ReadAt.UTC().Format(time.RFC3339Nano),
		"last_load_error": nil,
		"entries":         entries,
	}
	if view.LoadError != nil {
		body["last_load_error"] = map[string]string{"at": view.LoadError.At.UTC().Format(time.RFC3339Nano), "error": view.LoadError.Error}
	}
	writeJSON(w, http.StatusOK, body)
}

func (a *Admin) setGrant(w http.ResponseWriter, raw []byte, caller string) {
	var request struct {
		Kind            string              `json:"kind"`
		Value           string              `json:"value"`
		Backend         string              `json:"backend"`
		Routes          map[string][]string `json:"routes"`
		ExpectedVersion string              `json:"expected_version"`
		Reason          string              `json:"reason"`
		By              string              `json:"by"`
	}
	if wire.Strict(raw, &request) != nil {
		writeJSON(w, http.StatusBadRequest, adminError{Error: "invalid_request"})
		return
	}
	change, err := a.service.SetGrant(application.SetGrantInput{Kind: request.Kind, Value: request.Value, Backend: request.Backend,
		Routes: request.Routes, ExpectedVersion: request.ExpectedVersion, By: request.By, Reason: request.Reason})
	a.answerGrantChange(w, caller, application.OpSetGrant, request.By, request.Reason,
		domain.GrantKey{Kind: request.Kind, Value: request.Value, Backend: request.Backend}, change, err)
}

func (a *Admin) removeGrant(w http.ResponseWriter, raw []byte, caller string) {
	var request struct {
		Kind            string `json:"kind"`
		Value           string `json:"value"`
		Backend         string `json:"backend"`
		ExpectedVersion string `json:"expected_version"`
		Reason          string `json:"reason"`
		By              string `json:"by"`
	}
	if wire.Strict(raw, &request) != nil {
		writeJSON(w, http.StatusBadRequest, adminError{Error: "invalid_request"})
		return
	}
	key := domain.GrantKey{Kind: request.Kind, Value: request.Value, Backend: request.Backend}
	change, err := a.service.RemoveGrant(key, request.ExpectedVersion, request.By, request.Reason)
	a.answerGrantChange(w, caller, application.OpRemoveGrant, request.By, request.Reason, key, change, err)
}

func (a *Admin) answerGrantChange(w http.ResponseWriter, caller, operation, by, reason string, key domain.GrantKey, change ports.GrantChange, err error) {
	status := http.StatusOK
	var body any
	switch {
	case errors.Is(err, ports.ErrInvalid):
		status, body = http.StatusUnprocessableEntity, adminError{Error: "invalid_grants", Detail: err.Error()}
	case err != nil:
		status, body = errorStatus(err)
	default:
		before, after := wire.GrantChanges(change.Before, change.After)
		body = map[string]any{"version": change.Version, "previous_version": change.PreviousVersion, "before": before, "after": after}
	}
	writeJSON(w, status, body)
	a.logWrite(caller, operation, status, by, reason, err, slog.String("kind", key.Kind), slog.String("value", key.Value),
		slog.String("backend", key.Backend), slog.String("version", change.Version))
}
