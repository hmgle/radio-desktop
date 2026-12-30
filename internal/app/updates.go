package app

import (
	"time"

	"github.com/egoist/mygo"

	"radio-desktop/internal/buildinfo"
)

type UpdateState struct {
	Version            string `json:"version"`
	Enabled            bool   `json:"enabled"`
	AutomaticChecks    bool   `json:"automaticChecks"`
	AutomaticDownloads bool   `json:"automaticDownloads"`
	LastCheckAt        int64  `json:"lastCheckAt"`
	AvailableVersion   string `json:"availableVersion,omitempty"`
	Installed          bool   `json:"installed"`
}

var EventUpdateStateChanged = mygo.NewEvent[UpdateState]("updateStateChanged")

type UpdateBackend interface {
	Version() string
	Enabled() bool
	AutomaticChecks() bool
	SetAutomaticChecks(bool)
	AutomaticDownloads() bool
	SetAutomaticDownloads(bool)
	LastCheck() time.Time
	AvailableVersion() string
	CheckForUpdates()
	OnChange(func()) func()
	OnInstalled(func()) func()
}

func ConfigureUpdater(s *Service, u UpdateBackend) {
	if u == nil {
		return
	}
	s.updaterMu.Lock()
	if s.updaterOff != nil {
		s.updaterOff()
	}
	s.updater, s.updateInstalled = u, false
	offChange := u.OnChange(func() { s.publishUpdateState(s.GetUpdateState()) })
	offInstalled := u.OnInstalled(func() {
		s.updaterMu.Lock()
		s.updateInstalled = true
		s.updaterMu.Unlock()
		s.publishUpdateState(s.GetUpdateState())
	})
	s.updaterOff = func() {
		if offChange != nil {
			offChange()
		}
		if offInstalled != nil {
			offInstalled()
		}
	}
	s.updaterMu.Unlock()
}

func (s *Service) closeUpdater() {
	s.updaterMu.Lock()
	off := s.updaterOff
	s.updaterOff = nil
	s.updaterMu.Unlock()
	if off != nil {
		off()
	}
}

func (s *Service) publishUpdateState(state UpdateState) {
	if s.ctx.Err() == nil {
		_ = EventUpdateStateChanged.Broadcast(state)
	}
}

func (s *Service) GetUpdateState() UpdateState {
	s.updaterMu.Lock()
	u, installed := s.updater, s.updateInstalled
	s.updaterMu.Unlock()
	if u == nil {
		return UpdateState{Version: buildinfo.Version()}
	}
	version := u.Version()
	if version == "" {
		version = buildinfo.Version()
	}
	var lastCheckAt int64
	if last := u.LastCheck(); !last.IsZero() {
		lastCheckAt = last.Unix()
	}
	return UpdateState{
		Version:            version,
		Enabled:            u.Enabled(),
		AutomaticChecks:    u.AutomaticChecks(),
		AutomaticDownloads: u.AutomaticDownloads(),
		LastCheckAt:        lastCheckAt,
		AvailableVersion:   u.AvailableVersion(),
		Installed:          installed,
	}
}

func (s *Service) updateUpdaterPref(fn func(UpdateBackend)) UpdateState {
	s.updaterMu.Lock()
	u := s.updater
	s.updaterMu.Unlock()
	if u != nil {
		fn(u)
	}
	state := s.GetUpdateState()
	s.publishUpdateState(state)
	return state
}

func (s *Service) SetUpdateAutomaticChecks(on bool) UpdateState {
	return s.updateUpdaterPref(func(u UpdateBackend) { u.SetAutomaticChecks(on) })
}

func (s *Service) SetUpdateAutomaticDownloads(on bool) UpdateState {
	return s.updateUpdaterPref(func(u UpdateBackend) { u.SetAutomaticDownloads(on) })
}

func (s *Service) CheckForUpdates() {
	s.updaterMu.Lock()
	u := s.updater
	s.updaterMu.Unlock()
	if u != nil {
		u.CheckForUpdates()
	}
}
