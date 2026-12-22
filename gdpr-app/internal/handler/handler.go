// Copyright (c) 2026 AccelByte Inc. All Rights Reserved.
// This program is made available under the terms of the MIT License.

// Package handler implements the AGS GDPR workflows against Gamesight.
//
// AGS GDPR calls the app once per account a player has under the studio: once
// for the studio (publisher) account, with isPublisherNamespace=true, and once for
// each game account. Each call carries that account's own namespace and user ID,
// and the order differs between flows. So every call is handled on its own:
//
//   - studio account, or a namespace not in GAMESIGHT_NAMESPACES: nothing to do,
//     report success without calling Gamesight
//   - a mapped game namespace: call Gamesight for that game and that user ID
//
// Every handler is idempotent. GDPR retries a failed deletion on its next run and
// a failed data request with backoff, so repeating a call must be safe.
package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/AccelByte/accelbyte-gdpr-go-sdk/pkg/object"
	pb "github.com/AccelByte/accelbyte-gdpr-go-sdk/pkg/pb"

	"github.com/AccelByte/gamesight-extend-app/pkg/config"
	"github.com/AccelByte/gamesight-extend-app/pkg/gamesight"
)

// Gamesight is the subset of the Gamesight client the handlers use.
type Gamesight interface {
	RemoveUser(ctx context.Context, gdprKey string, gameID int, userID string) error
	UserEvents(ctx context.Context, gdprKey string, gameID int, userID string) ([]byte, error)
	UserTouchpoints(ctx context.Context, gdprKey string, gameID int, userID string) ([]byte, error)
}

// Module names of the files in the player's data export.
const (
	ModuleEvents      = "gamesight-events"
	ModuleTouchpoints = "gamesight-touchpoints"
)

// Handler serves the GDPR SDK callbacks.
type Handler struct {
	gs         Gamesight
	namespaces config.Namespaces
	timeout    time.Duration
	log        *slog.Logger
}

// New returns a Handler. timeout bounds each GDPR call, retries included. The
// SDK gives handlers no context, so this is the only deadline they have; keep it
// well under the 5-minute life of a data request's upload URL.
func New(gs Gamesight, namespaces config.Namespaces, timeout time.Duration, log *slog.Logger) *Handler {
	return &Handler{gs: gs, namespaces: namespaces, timeout: timeout, log: log}
}

// route decides whether a call needs Gamesight. Logs carry the namespace only,
// never the user ID.
func (h *Handler) route(flow, namespace string, isPublisherNamespace bool) (config.Game, bool) {
	if isPublisherNamespace {
		h.log.Debug("skipping studio account", "flow", flow, "namespace", namespace)
		return config.Game{}, false
	}
	game, ok := h.namespaces.Lookup(namespace)
	if !ok {
		h.log.Debug("skipping namespace without Gamesight", "flow", flow, "namespace", namespace)
		return config.Game{}, false
	}
	return game, true
}

// DataDeletion removes the player's Gamesight data (right to erasure).
func (h *Handler) DataDeletion(namespace, userID string, isPublisherNamespace bool) error {
	game, ok := h.route("deletion", namespace, isPublisherNamespace)
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), h.timeout)
	defer cancel()

	if err := h.gs.RemoveUser(ctx, game.GDPRKey, game.GameID, userID); err != nil {
		return h.fail("deletion", namespace, err)
	}
	h.log.Info("Gamesight removal queued", "namespace", namespace, "gameId", game.GameID)
	return nil
}

// DataGeneration exports the player's Gamesight data (right to data portability).
// The SDK zips the returned modules and uploads them to the request's upload URL.
// A nil result means there is nothing to export, and the SDK reports success.
func (h *Handler) DataGeneration(namespace, userID string, isPublisherNamespace bool) (*object.DataGenerationResult, error) {
	game, ok := h.route("generation", namespace, isPublisherNamespace)
	if !ok {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), h.timeout)
	defer cancel()

	events, err := h.gs.UserEvents(ctx, game.GDPRKey, game.GameID, userID)
	if err != nil {
		return nil, h.fail("generation", namespace, err)
	}
	touchpoints, err := h.gs.UserTouchpoints(ctx, game.GDPRKey, game.GameID, userID)
	if err != nil {
		return nil, h.fail("generation", namespace, err)
	}
	data := map[string][]byte{}
	if !isEmptyExport(events) {
		data[ModuleEvents] = events
	}
	if !isEmptyExport(touchpoints) {
		data[ModuleTouchpoints] = touchpoints
	}
	if len(data) == 0 {
		h.log.Info("no Gamesight data for player", "namespace", namespace, "gameId", game.GameID)
		return nil, nil
	}
	h.log.Info("Gamesight data exported", "namespace", namespace, "gameId", game.GameID, "modules", len(data))
	return &object.DataGenerationResult{Data: data}, nil
}

// isEmptyExport reports whether a Gamesight GDPR response holds no records:
// a JSON object whose values are all empty arrays, such as {"events":[]} or
// {"clicks":[],"impressions":[]}. No body at all, which is what the client
// returns for a user Gamesight doesn't know, is empty too. Anything else it
// can't read counts as data, so nothing is dropped from a player's export by
// mistake.
func isEmptyExport(body []byte) bool {
	if len(body) == 0 {
		return true
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(body, &obj); err != nil {
		return false
	}
	for _, v := range obj {
		var arr []json.RawMessage
		if err := json.Unmarshal(v, &arr); err != nil || len(arr) > 0 {
			return false
		}
	}
	return true
}

// PlatformAccountClosure handles a player closing their account on a platform
// (Steam, Xbox, PlayStation) that AGS GDPR is set up to watch. GDPR passes every
// AGS account linked to the closed platform account: the studio account and each
// game account. The player's Gamesight data is removed for each mapped game
// account, the same as DataDeletion.
//
// GDPR only calls this when the app is also registered in the platform account
// closure configuration, which is separate from the GDPR services configuration.
func (h *Handler) PlatformAccountClosure(platform, _ string, accounts []*pb.AccountInfo) error {
	ctx, cancel := context.WithTimeout(context.Background(), h.timeout)
	defer cancel()

	var errs []error
	for _, a := range accounts {
		namespace := a.GetNamespace()
		// The closure call has no studio flag; the studio namespace is never in
		// GAMESIGHT_NAMESPACES, so the lookup skips it.
		game, ok := h.route("closure", namespace, false)
		if !ok {
			continue
		}
		if err := h.gs.RemoveUser(ctx, game.GDPRKey, game.GameID, a.GetUserId()); err != nil {
			errs = append(errs, h.fail("closure", namespace, err))
			continue
		}
		h.log.Info("Gamesight removal queued after platform account closure",
			"namespace", namespace, "gameId", game.GameID, "platform", platform)
	}
	return errors.Join(errs...)
}

// DataRestriction handles a player's account being disabled (restrict=true) or
// re-enabled (restrict=false), the right to restrict processing. It succeeds
// without calling Gamesight.
//
// AGS data restriction hides a player from other players. Players never see
// Gamesight, an attribution tool for the studio, so there is nothing to hide.
// Gamesight's Do Not Track list also has no API to take a player off it, so a
// restriction lifted in AGS could never be honoured there. A player who wants
// their Gamesight data gone requests account deletion, which DataDeletion handles.
func (h *Handler) DataRestriction(namespace, _ string, restrict, _ bool) error {
	h.log.Debug("restriction not forwarded to Gamesight", "namespace", namespace, "restrict", restrict)
	return nil
}

// fail logs and returns an error for GDPR. The message goes back to the GDPR
// service, so it names the namespace and the cause but never the user ID. A
// permanent failure (a bad API key) is logged at ERROR: GDPR keeps retrying it,
// and only an operator can fix it.
func (h *Handler) fail(flow, namespace string, err error) error {
	retryable := gamesight.IsRetryable(err)
	level := slog.LevelWarn
	if !retryable {
		level = slog.LevelError
	}
	var apiErr *gamesight.APIError
	status := 0
	if errors.As(err, &apiErr) {
		status = apiErr.Status
	}
	// A Gamesight response body can echo request fields, the user ID included, so
	// it is neither logged above DEBUG nor returned (GDPR stores the message).
	if apiErr != nil {
		h.log.Log(context.Background(), level, "Gamesight call failed",
			"flow", flow, "namespace", namespace, "retryable", retryable, "status", status)
		h.log.Debug("Gamesight error body", "flow", flow, "namespace", namespace, "body", apiErr.Body)
		return fmt.Errorf("gamesight %s failed for namespace %s: HTTP %d (retryable=%t)", flow, namespace, status, retryable)
	}
	h.log.Log(context.Background(), level, "Gamesight call failed",
		"flow", flow, "namespace", namespace, "retryable", retryable, "error", err)
	return fmt.Errorf("gamesight %s failed for namespace %s (retryable=%t): %v", flow, namespace, retryable, err)
}
