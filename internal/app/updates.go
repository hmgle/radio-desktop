package app

import (
	"time"

	"github.com/egoist/mygo"

	"radio-desktop/internal/buildinfo"
)

// UpdateState describes the app's self-update capability, preferences, and
// latest check outcome for the settings page.
type UpdateState struct {
	Version            string `json:"version"`
	Enabled            bool   `json:"enabled"`
	AutomaticChecks    bool   `json:"automaticChecks"`
	AutomaticDownloads bool   `json:"automaticDownloads"`
	// LastCheckAt is Unix seconds of the last successful check; zero means never.
	LastCheckAt      int64  `json:"lastCheckAt"`
	AvailableVersion string `json:"availableVersion,omitempty"`
	Installed        bool   `json:"installed"`
}

// EventUpdateStateChanged notifies the frontend when update preferences,
// check results, or install status change.
var EventUpdateStateChanged = mygo.NewEvent[UpdateState]("updateStateChanged")

// UpdateBackend adapts the MyGo updater plugin for Service and unit tests.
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

// ConfigureUpdater wires the MyGo updater plugin into Service. Call once
// after mygo.Use(updater.Plugin) and before App.Run. Kept outside the bound
// service API.
func ConfigureUpdater(s *Service, u UpdateBackend) {
	if u == nil {
		return
	}
	s.updaterMu.Lock()
	if s.updaterOff != nil {
		s.updaterOff()
		s.updaterOff = nil
	}
	s.updater = u
	s.updateInstalled = false
	offChange := u.OnChange(func() {
		s.publishUpdateState()
	})
	offInstalled := u.OnInstalled(func() {
		s.updaterMu.Lock()
		s.updateInstalled = true
		s.updaterMu.Unlock()
		s.publishUpdateState()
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

func (s *Service) publishUpdateState() {
	if s.ctx.Err() != nil {
		return
	}
	_ = EventUpdateStateChanged.Broadcast(s.GetUpdateState())
}

func (s *Service) publishUpdateStateValue(state UpdateState) {
	if s.ctx.Err() != nil {
		return
	}
	_ = EventUpdateStateChanged.Broadcast(state)
}

// GetUpdateState returns the current app version, update availability, and
// persisted updater preferences.
func (s *Service) GetUpdateState() UpdateState {
	s.updaterMu.Lock()
	u := s.updater
	installed := s.updateInstalled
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

// SetUpdateAutomaticChecks toggles background update checks.
func (s *Service) SetUpdateAutomaticChecks(on bool) UpdateState {
	s.updaterMu.Lock()
	u := s.updater
	s.updaterMu.Unlock()
	if u != nil {
		u.SetAutomaticChecks(on)
	}
	state := s.GetUpdateState()
	s.publishUpdateStateValue(state)
	return state
}

// SetUpdateAutomaticDownloads toggles automatic background download and install.
func (s *Service) SetUpdateAutomaticDownloads(on bool) UpdateState {
	s.updaterMu.Lock()
	u := s.updater
	s.updaterMu.Unlock()
	if u != nil {
		u.SetAutomaticDownloads(on)
	}
	state := s.GetUpdateState()
	s.publishUpdateStateValue(state)
	return state
}

// CheckForUpdates opens the native update window and checks for a newer release.
func (s *Service) CheckForUpdates() {
	s.updaterMu.Lock()
	u := s.updater
	s.updaterMu.Unlock()
	if u != nil {
		u.CheckForUpdates()
	}
}
