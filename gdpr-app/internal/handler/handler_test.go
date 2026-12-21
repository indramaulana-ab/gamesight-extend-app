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

	pb "github.com/AccelByte/accelbyte-gdpr-go-sdk/pkg/pb"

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
	// failFor fails only calls for this user ID, when set.
	failFor string
	// Response bodies; empty means the defaults below.
	eventsBody, touchpointsBody string
	// unknownUser makes both exports answer as the client does for a 404: no body, no error.
	unknownUser bool
}

func (f *fakeGamesight) record(op, key string, gameID int, userID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call{op, key, gameID, userID})
	if f.failFor != "" && userID == f.failFor {
		return &gamesight.APIError{Op: op, Status: 503}
	}
	return f.err
}

func (f *fakeGamesight) RemoveUser(_ context.Context, key string, gameID int, userID string) error {
	return f.record("remove", key, gameID, userID)
}

func (f *fakeGamesight) UserEvents(_ context.Context, key string, gameID int, userID string) ([]byte, error) {
	if err := f.record("events", key, gameID, userID); err != nil {
		return nil, err
	}
	if f.unknownUser {
		return nil, nil
	}
	if f.eventsBody != "" {
		return []byte(f.eventsBody), nil
	}
	return []byte(`{"events":[{"type":"game_launch"}]}`), nil
}

func (f *fakeGamesight) UserTouchpoints(_ context.Context, key string, gameID int, userID string) ([]byte, error) {
	if err := f.record("touchpoints", key, gameID, userID); err != nil {
		return nil, err
	}
	if f.unknownUser {
		return nil, nil
	}
	if f.touchpointsBody != "" {
		return []byte(f.touchpointsBody), nil
	}
	return []byte(`{"clicks":[{"network":"steam"}],"impressions":[]}`), nil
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

func TestDataGeneration_UnknownUserExportsNothing(t *testing.T) {
	f := &fakeGamesight{unknownUser: true}
	h, _ := newHandler(t, f, nil)
	res, err := h.DataGeneration("studioa-game1", "g1-user", false)
	if err != nil {
		t.Fatalf("a player Gamesight does not know must not fail the data request, got %v", err)
	}
	if res != nil {
		t.Fatalf("want no export, got %+v", res)
	}
	if len(f.calls) != 2 {
		t.Fatalf("want the events and touchpoints calls, got %+v", f.calls)
	}
}

func TestDataGeneration_EmptyModulesLeftOut(t *testing.T) {
	cases := []struct {
		name                string
		events, touchpoints string
		want                []string // modules in the export; none means a nil result
	}{
		{"both empty", `{"events":[]}`, `{"clicks":[],"impressions":[]}`, nil},
		{"only events", `{"events":[{"type":"login"}]}`, `{"clicks":[],"impressions":[]}`, []string{ModuleEvents}},
		{"only touchpoints", `{"events":[]}`, `{"clicks":[],"impressions":[{"ad":"x"}]}`, []string{ModuleTouchpoints}},
		{"unknown shape kept", `{"events":[],"note":"x"}`, `not json`, []string{ModuleEvents, ModuleTouchpoints}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := newHandler(t, &fakeGamesight{eventsBody: tc.events, touchpointsBody: tc.touchpoints}, nil)
			res, err := h.DataGeneration("studioa-game1", "g1-user", false)
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == nil {
				if res != nil {
					t.Fatalf("want no export, got %+v", res)
				}
				return
			}
			if res == nil || len(res.Data) != len(tc.want) {
				t.Fatalf("want modules %v, got %+v", tc.want, res)
			}
			for _, m := range tc.want {
				if res.Data[m] == nil {
					t.Fatalf("missing module %s in %+v", m, res.Data)
				}
			}
		})
	}
}

func TestPlatformAccountClosure_RemovesEachMappedGameAccount(t *testing.T) {
	f := &fakeGamesight{}
	h, _ := newHandler(t, f, config.Namespaces{
		"studioa-game1": {GameID: 101, GDPRKey: "key-game1"},
		"studioa-game2": {GameID: 202, GDPRKey: "key-game2"},
	})
	accounts := []*pb.AccountInfo{
		{Namespace: "studioa", UserId: "studio-user"},
		{Namespace: "studioa-game1", UserId: "g1-user"},
		{Namespace: "studioa-game2", UserId: "g2-user"},
		{Namespace: "studioa-game3", UserId: "g3-user"},
	}
	if err := h.PlatformAccountClosure("steam", "7656119", accounts); err != nil {
		t.Fatal(err)
	}
	want := []call{{"remove", "key-game1", 101, "g1-user"}, {"remove", "key-game2", 202, "g2-user"}}
	if len(f.calls) != 2 || f.calls[0] != want[0] || f.calls[1] != want[1] {
		t.Fatalf("got %+v, want %+v", f.calls, want)
	}
}

func TestPlatformAccountClosure_OneFailureFailsTheCallButTriesEveryAccount(t *testing.T) {
	f := &fakeGamesight{failFor: "g1-user"}
	h, logs := newHandler(t, f, config.Namespaces{
		"studioa-game1": {GameID: 101, GDPRKey: "key-game1"},
		"studioa-game2": {GameID: 202, GDPRKey: "key-game2"},
	})
	err := h.PlatformAccountClosure("steam", "7656119", []*pb.AccountInfo{
		{Namespace: "studioa-game1", UserId: "g1-user"},
		{Namespace: "studioa-game2", UserId: "g2-user"},
	})
	if err == nil || !strings.Contains(err.Error(), "studioa-game1") {
		t.Fatalf("want an error naming studioa-game1 so GDPR retries, got %v", err)
	}
	if len(f.calls) != 2 {
		t.Fatalf("want both accounts tried, got %+v", f.calls)
	}
	for _, leak := range []string{"g1-user", "7656119"} {
		if strings.Contains(err.Error(), leak) || strings.Contains(logs.String(), leak) {
			t.Fatalf("%s leaked: err=%v logs=%s", leak, err, logs.String())
		}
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
	cases := []struct {
		name               string
		namespace          string
		restrict, isStudio bool
	}{
		{"restrict on a mapped game", "studioa-game1", true, false},
		{"lift on a mapped game", "studioa-game1", false, false},
		{"studio account", "studioa", true, true},
		{"unmapped game", "studioa-game2", true, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// A Gamesight that fails every call: DataRestriction must not make one.
			f := &fakeGamesight{err: errors.New("must not be called")}
			h, _ := newHandler(t, f, nil)
			if err := h.DataRestriction(c.namespace, "g1-user", c.restrict, c.isStudio); err != nil {
				t.Fatalf("want success, got %v", err)
			}
			if len(f.calls) != 0 {
				t.Fatalf("want no Gamesight call, got %+v", f.calls)
			}
		})
	}
}
