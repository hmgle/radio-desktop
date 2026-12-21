package app

import (
	"encoding/json"
	"testing"

	"radio-desktop/internal/control"
)

func TestControlSleepTimerLifecycleAndGuards(t *testing.T) {
	s := agentService(t)
	h := ControlExtendedHandler(s)
	ctx := t.Context()

	// Initial state is off.
	raw, handled, err := h(ctx, "sleep.get", []byte(`{}`))
	if err != nil || !handled {
		t.Fatalf("sleep.get: handled=%v err=%v", handled, err)
	}
	st := raw.(control.SleepTimerStatus)
	if st.Mode != "off" || st.DeadlineMs != nil || st.RemainingMs != nil {
		t.Fatalf("unexpected initial sleep status: %+v", st)
	}

	// Idempotent cancel when already off.
	raw, _, err = h(ctx, "sleep.cancel", []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	res := raw.(control.SleepMutationResult)
	if res.Action != "already_off" || res.Changed {
		t.Fatalf("expected already_off, got %+v", res)
	}

	// Set custom countdown (25 min).
	raw, _, err = h(ctx, "sleep.set", []byte(`{"minutes":25}`))
	if err != nil {
		t.Fatal(err)
	}
	res = raw.(control.SleepMutationResult)
	if res.Action != "set" || !res.Changed || res.Timer.Mode != "timer" || res.Timer.DeadlineMs == nil || res.Timer.RemainingMs == nil {
		t.Fatalf("unexpected timer set result: %+v", res)
	}
	gen := res.Timer.Generation

	// Stale generation guard rejects cancel.
	badGen, _ := json.Marshal(map[string]any{"expectedGeneration": gen + 99})
	if _, _, err := h(ctx, "sleep.cancel", badGen); control.ErrorCode(err) != control.CodeStaleSession {
		t.Fatalf("expected stale_session on wrong generation, got %v", err)
	}

	// Matching generation cancels cleanly.
	goodGen, _ := json.Marshal(map[string]any{"expectedGeneration": gen})
	raw, _, err = h(ctx, "sleep.cancel", goodGen)
	if err != nil {
		t.Fatal(err)
	}
	res = raw.(control.SleepMutationResult)
	if res.Action != "canceled" || !res.Changed || res.Timer.Mode != "off" {
		t.Fatalf("unexpected cancel result: %+v", res)
	}

	// End-of-episode fails when no active podcast playback.
	if _, _, err := h(ctx, "sleep.set", []byte(`{"endOfEpisode":true}`)); control.ErrorCode(err) != control.CodeUnsupported {
		t.Fatalf("expected unsupported without active podcast, got %v", err)
	}

	// Simulate active podcast session and verify expectedSessionId guard + arming.
	s.mu.Lock()
	s.currentEpisodeID = "ep-active"
	s.sessionID = 7
	s.mu.Unlock()

	if _, _, err := h(ctx, "sleep.set", []byte(`{"endOfEpisode":true,"expectedSessionId":8}`)); control.ErrorCode(err) != control.CodeStaleSession {
		t.Fatalf("expected stale_session on wrong sessionId, got %v", err)
	}
	raw, _, err = h(ctx, "sleep.set", []byte(`{"endOfEpisode":true,"expectedSessionId":7}`))
	if err != nil {
		t.Fatal(err)
	}
	res = raw.(control.SleepMutationResult)
	if res.Timer.Mode != "end" || !res.Changed {
		t.Fatalf("unexpected end-of-episode result: %+v", res)
	}
	endGen := res.Timer.Generation

	// Neither a matching-session cleanup nor a late stale clearSleepEnd() wipes
	// an end timer still owned by the live active podcast session.
	s.clearSleepEndForSession(7)
	s.clearSleepEnd()
	if got := s.GetSleepTimer(); got.Mode != "end" || got.Generation != endGen {
		t.Fatalf("stale cleanup wiped active session end timer: %+v", got)
	}
	// If idle playback reporting clears end just before onVodEnded calls
	// ConsumeSleepTimerEnd(7), ConsumeSleepTimerEnd still reports Consumed=true.
	s.ReportPlaybackState("idle", 7)
	consumed, err := s.ConsumeSleepTimerEnd(7)
	if err != nil || !consumed.Consumed || consumed.Timer.Mode != "" {
		t.Fatalf("expected Consumed=true after session idle, got %+v err=%v", consumed, err)
	}
	// Second consume is idempotent (Consumed=false).
	if second, err := s.ConsumeSleepTimerEnd(7); err != nil || second.Consumed {
		t.Fatalf("expected second consume false, got %+v err=%v", second, err)
	}
	// Late ConsumeSleepTimerEnd cannot cancel a newer countdown timer.
	raw, _, err = h(ctx, "sleep.set", []byte(`{"minutes":10}`))
	if err != nil {
		t.Fatal(err)
	}
	countdownGen := raw.(control.SleepMutationResult).Timer.Generation
	if got, err := s.ConsumeSleepTimerEnd(7); err != nil || got.Consumed || got.Timer.Mode != "timer" || got.Timer.Generation != countdownGen {
		t.Fatalf("stale ConsumeSleepTimerEnd clobbered newer countdown: %+v err=%v", got, err)
	}
	// Clean up timer before exit.
	_, _, _ = h(ctx, "sleep.cancel", []byte(`{}`))
}
