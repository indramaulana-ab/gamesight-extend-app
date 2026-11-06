// Copyright (c) 2026 AccelByte Inc. All Rights Reserved.
// This program is made available under the terms of the MIT License.

package handler

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AccelByte/gamesight-extend-app/pkg/config"
	"github.com/AccelByte/gamesight-extend-app/pkg/gamesight"
)

// call records one Gamesight call.
type call struct {
	op     string
	key    string
	gameID int
	userID string
}

type fakeGamesight struct {
	mu    sync.Mutex
	calls []call
	err   error // returned by every call when set
}

func (f *fakeGamesight) record(op, key string, gameID int, userID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call{op, key, gameID, userID})
	return f.err
}

func (f *fakeGamesight) RemoveUser(_ context.Context, key string, gameID int, userID string) error {
	return f.record("remove", key, gameID, userID)
}

func (f *fakeGamesight) UserEvents(_ context.Context, key string, gameID int, userID string) ([]byte, error) {
	if err := f.record("events", key, gameID, userID); err != nil {
		return nil, err
	}
	return []byte(`{"events":[{"type":"game_launch"}]}`), nil
}

func (f *fakeGamesight) UserTouchpoints(_ context.Context, key string, gameID int, userID string) ([]byte, error) {
	if err := f.record("touchpoints", key, gameID, userID); err != nil {
		return nil, err
	}
	return []byte(`{"clicks":[],"impressions":[]}`), nil
}

func (f *fakeGamesight) DoNotTrack(_ context.Context, key string, gameID int, userIDs []string) error {
	return f.record("dnt", key, gameID, strings.Join(userIDs, ","))
}

// The ticket's example: the app lives in studioA-game1; the player has played
// game1 and game2. Only game1 is mapped unless a test says otherwise.
func newHandler(t *testing.T, f *fakeGamesight, mapped config.Namespaces) (*Handler, *bytes.Buffer) {
	t.Helper()
	if mapped == nil {
		mapped = config.Namespaces{"studioa-game1": {GameID: 101, GDPRKey: "key-game1"}}
	}
	var logs bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	return New(f, mapped, 5*time.Second, log), &logs
}

func TestDataDeletion_OneCallPerAccount_OnlyMappedGameCallsGamesight(t *testing.T) {
	f := &fakeGamesight{}
	h, _ := newHandler(t, f, nil)

	accounts := []struct {
		ns, user string
		studio   bool
	}{
		{"studioa-game1", "g1-user", false},
		{"studioa-game2", "g2-user", false},
		{"studioa", "studio-user", true},
	}
	for _, a := range accounts {
		if err := h.DataDeletion(a.ns, a.user, a.studio); err != nil {
			t.Fatalf("%s: unexpected error: %v", a.ns, err)
		}
	}
	if len(f.calls) != 1 {
		t.Fatalf("want exactly one Gamesight call, got %+v", f.calls)
	}
	if got := f.calls[0]; got != (call{"remove", "key-game1", 101, "g1-user"}) {
		t.Fatalf("unexpected call %+v", got)
	}
}

func TestDataDeletion_EachMappedGameUsesItsOwnKeyAndUser(t *testing.T) {
	f := &fakeGamesight{}
	h, _ := newHandler(t, f, config.Namespaces{
		"studioa-game1": {GameID: 101, GDPRKey: "key-game1"},
		"studioa-game2": {GameID: 202, GDPRKey: "key-game2"},
	})
	// Order differs between flows, so run them in reverse.
	_ = h.DataDeletion("studioa-game2", "g2-user", false)
	_ = h.DataDeletion("studioa-game1", "g1-user", false)

	want := []call{{"remove", "key-game2", 202, "g2-user"}, {"remove", "key-game1", 101, "g1-user"}}
	if len(f.calls) != 2 || f.calls[0] != want[0] || f.calls[1] != want[1] {
		t.Fatalf("got %+v, want %+v", f.calls, want)
	}
}

func TestDataDeletion_StudioAccountInMappedNamespaceStillSkipped(t *testing.T) {
	// isPublisherNamespace wins even if the studio namespace was mapped by mistake.
	f := &fakeGamesight{}
	h, _ := newHandler(t, f, config.Namespaces{"studioa": {GameID: 1, GDPRKey: "k"}})
	if err := h.DataDeletion("studioa", "u", true); err != nil || len(f.calls) != 0 {
		t.Fatalf("err=%v calls=%+v", err, f.calls)
	}
}

func TestDataDeletion_Errors(t *testing.T) {
	cases := []struct {
		name          string
		err           error
		wantRetryable string
		wantLevel     string
	}{
		{"gamesight down", &gamesight.APIError{Op: "remove user", Status: 503, Body: "user g1-user"}, "retryable=true", `"level":"WARN"`},
		{"bad api key", &gamesight.APIError{Op: "remove user", Status: 403, Body: "user g1-user"}, "retryable=false", `"level":"ERROR"`},
		{"timeout", context.DeadlineExceeded, "retryable=true", `"level":"WARN"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, logs := newHandler(t, &fakeGamesight{err: tc.err}, nil)
			err := h.DataDeletion("studioa-game1", "g1-user", false)
			if err == nil {
				t.Fatal("a failed removal must return an error so GDPR retries it")
			}
			if !strings.Contains(err.Error(), tc.wantRetryable) || !strings.Contains(err.Error(), "studioa-game1") {
				t.Fatalf("unexpected message %q", err)
			}
			if strings.Contains(err.Error(), "g1-user") {
				t.Fatalf("message leaks the user ID: %q", err)
			}
			if !strings.Contains(logs.String(), tc.wantLevel) {
				t.Fatalf("want log level %s, logs: %s", tc.wantLevel, logs.String())
			}
			if strings.Contains(logs.String(), "g1-user") {
				t.Fatalf("logs leak the user ID: %s", logs.String())
			}
		})
	}
}

func TestDataDeletion_RepeatedCallIsSafe(t *testing.T) {
	// GDPR retries; the Gamesight client already maps 404 to success.
	f := &fakeGamesight{}
	h, _ := newHandler(t, f, nil)
	for i := 0; i < 2; i++ {
		if err := h.DataDeletion("studioa-game1", "g1-user", false); err != nil {
			t.Fatalf("attempt %d: %v", i, err)
		}
	}
}

func TestDataGeneration_ExportsEventsAndTouchpoints(t *testing.T) {
	f := &fakeGamesight{}
	h, _ := newHandler(t, f, nil)

	res, err := h.DataGeneration("studioa-game1", "g1-user", false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res == nil || len(res.Data) != 2 || res.Data[ModuleEvents] == nil || res.Data[ModuleTouchpoints] == nil {
		t.Fatalf("unexpected result %+v", res)
	}
}

func TestDataGeneration_SkippedAccountsReturnNothing(t *testing.T) {
	f := &fakeGamesight{}
	h, _ := newHandler(t, f, nil)
	for _, tc := range []struct {
		ns     string
		studio bool
	}{{"studioa", true}, {"studioa-game2", false}} {
		res, err := h.DataGeneration(tc.ns, "u", tc.studio)
		if err != nil || res != nil {
			t.Fatalf("%s: res=%+v err=%v", tc.ns, res, err)
		}
	}
	if len(f.calls) != 0 {
		t.Fatalf("unexpected calls %+v", f.calls)
	}
}

func TestDataGeneration_FailureReturnsError(t *testing.T) {
	h, _ := newHandler(t, &fakeGamesight{err: &gamesight.APIError{Status: 500}}, nil)
	res, err := h.DataGeneration("studioa-game1", "g1-user", false)
	if err == nil || res != nil {
		t.Fatalf("want an error and no result, got res=%+v err=%v", res, err)
	}
}

func TestDataRestriction(t *testing.T) {
	t.Run("restrict adds to Do Not Track", func(t *testing.T) {
		f := &fakeGamesight{}
		h, _ := newHandler(t, f, nil)
		if err := h.DataRestriction("studioa-game1", "g1-user", true, false); err != nil {
			t.Fatal(err)
		}
		if len(f.calls) != 1 || f.calls[0] != (call{"dnt", "key-game1", 101, "g1-user"}) {
			t.Fatalf("unexpected calls %+v", f.calls)
		}
	})
	t.Run("lifting succeeds without a call and warns", func(t *testing.T) {
		f := &fakeGamesight{}
		h, logs := newHandler(t, f, nil)
		if err := h.DataRestriction("studioa-game1", "g1-user", false, false); err != nil {
			t.Fatal(err)
		}
		if len(f.calls) != 0 || !strings.Contains(logs.String(), `"level":"WARN"`) {
			t.Fatalf("calls=%+v logs=%s", f.calls, logs.String())
		}
	})
	t.Run("studio account skipped", func(t *testing.T) {
		f := &fakeGamesight{}
		h, _ := newHandler(t, f, nil)
		if err := h.DataRestriction("studioa", "u", true, true); err != nil || len(f.calls) != 0 {
			t.Fatalf("err=%v calls=%+v", err, f.calls)
		}
	})
	t.Run("failure returns error", func(t *testing.T) {
		h, _ := newHandler(t, &fakeGamesight{err: errors.New("connection reset")}, nil)
		if err := h.DataRestriction("studioa-game1", "g1-user", true, false); err == nil {
			t.Fatal("want an error")
		}
	})
}
