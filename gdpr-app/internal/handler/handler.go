// Copyright (c) 2026 AccelByte Inc. All Rights Reserved.
// This program is made available under the terms of the MIT License.

// Package handler implements the three AGS GDPR workflows against Gamesight.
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
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/AccelByte/accelbyte-gdpr-go-sdk/pkg/object"

	"github.com/AccelByte/gamesight-extend-app/pkg/config"
	"github.com/AccelByte/gamesight-extend-app/pkg/gamesight"
)

// Gamesight is the subset of the Gamesight client the handlers use.
type Gamesight interface {
	RemoveUser(ctx context.Context, gdprKey string, gameID int, userID string) error
	UserEvents(ctx context.Context, gdprKey string, gameID int, userID string) ([]byte, error)
	UserTouchpoints(ctx context.Context, gdprKey string, gameID int, userID string) ([]byte, error)
	DoNotTrack(ctx context.Context, gdprKey string, gameID int, userIDs []string) error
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
	h.log.Info("Gamesight data exported", "namespace", namespace, "gameId", game.GameID)
	return &object.DataGenerationResult{Data: map[string][]byte{
		ModuleEvents:      events,
		ModuleTouchpoints: touchpoints,
	}}, nil
}

// DataRestriction handles a player's account being disabled (restrict=true) or
// re-enabled (restrict=false), the right to restrict processing.
//
// Restricting adds the player to the game's Gamesight Do Not Track list, so
// Gamesight stops processing events for them. Gamesight documents no API to take
// a player off that list, so lifting a restriction succeeds without a call and
// logs a warning: an operator removes the player in the Gamesight dashboard.
func (h *Handler) DataRestriction(namespace, userID string, restrict, isPublisherNamespace bool) error {
	game, ok := h.route("restriction", namespace, isPublisherNamespace)
	if !ok {
		return nil
	}
	if !restrict {
		h.log.Warn("restriction lifted in AGS, but Gamesight has no API to undo Do Not Track: remove the player in the Gamesight dashboard if tracking should resume",
			"namespace", namespace, "gameId", game.GameID)
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), h.timeout)
	defer cancel()

	if err := h.gs.DoNotTrack(ctx, game.GDPRKey, game.GameID, []string{userID}); err != nil {
		return h.fail("restriction", namespace, err)
	}
	h.log.Info("player added to Gamesight Do Not Track", "namespace", namespace, "gameId", game.GameID)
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
