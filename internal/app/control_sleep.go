package app

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"radio-desktop/internal/control"
)

func toSleepTimerStatus(st SleepTimer, now time.Time) control.SleepTimerStatus {
	out := control.SleepTimerStatus{
		Mode:       "off",
		Generation: st.Generation,
		Expired:    st.Expired,
	}
	if st.Mode == "end" {
		out.Mode = "end"
		return out
	}
	if st.Deadline > 0 {
		out.Mode = "timer"
		dl := st.Deadline
		rem := max(int64(0), st.Deadline-now.UnixMilli())
		out.DeadlineMs = &dl
		out.RemainingMs = &rem
	}
	return out
}

func (s *Service) controlSleep(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	req, err := control.DecodeSleepRequest(method, raw)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	switch p := req.(type) {
	case *struct{}:
		return toSleepTimerStatus(s.GetSleepTimer(), now), nil
	case *control.SleepSetParams:
		var (
			st  SleepTimer
			err error
		)
		if p.EndOfEpisode {
			st, err = s.setSleepTimerEndChecked(p.ExpectedSessionID)
		} else {
			st, err = s.SetSleepTimer(*p.Minutes)
		}
		if err != nil {
			switch {
			case errors.Is(err, errSleepStaleSession):
				return nil, control.NewError(control.CodeStaleSession, "playback session changed; inspect status before retrying")
			case errors.Is(err, errSleepNoPodcast):
				return nil, control.NewError(control.CodeUnsupported, "end-of-episode sleep timer requires active podcast playback")
			case errors.Is(err, context.Canceled):
				return nil, control.NewError(control.CodeNotRunning, "Radio Desktop is shutting down")
			default:
				return nil, control.NewError(control.CodeInvalidArgument, "invalid sleep timer settings")
			}
		}
		return control.SleepMutationResult{
			Action:  "set",
			Changed: true,
			Timer:   toSleepTimerStatus(st, time.Now()),
		}, nil
	case *control.SleepCancelParams:
		st, changed, err := s.cancelSleepTimer(p.ExpectedGeneration)
		if err != nil {
			switch {
			case errors.Is(err, errSleepStaleSession):
				return nil, control.NewError(control.CodeStaleSession, "sleep timer generation changed; inspect status before cancelling")
			case errors.Is(err, context.Canceled):
				return nil, control.NewError(control.CodeNotRunning, "Radio Desktop is shutting down")
			default:
				return nil, err
			}
		}
		action := "already_off"
		if changed {
			action = "canceled"
		}
		return control.SleepMutationResult{
			Action:  action,
			Changed: changed,
			Timer:   toSleepTimerStatus(st, time.Now()),
		}, nil
	default:
		return nil, control.NewError(control.CodeUnsupported, "unsupported sleep method")
	}
}
