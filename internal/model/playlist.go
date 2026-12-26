package model

import (
	"crypto/rand"
	"encoding/hex"
)

// StationSource represents a subscribed remote M3U playlist source.
type StationSource struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	URL          string `json:"url"`
	AutoRefresh  bool   `json:"autoRefresh"`
	StationCount int    `json:"stationCount"`
	LastSyncedAt int64  `json:"lastSyncedAt"`
	LastError    string `json:"lastError"`
	Failures     int    `json:"failures"`
	CreatedAt    int64  `json:"createdAt"`
}

// StationSourcePreview is returned before confirming a new remote playlist subscription.
type StationSourcePreview struct {
	URL            string         `json:"url"`
	SuggestedName  string         `json:"suggestedName"`
	StationCount   int            `json:"stationCount"`
	ExistingSource *StationSource `json:"existingSource,omitempty"`
}

// NewSourceID returns a unique identifier for a station playlist subscription source.
func NewSourceID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "src-" + hex.EncodeToString(b[:]), nil
}

// NewSubscriptionUUID returns a prefixed UUID for a station imported from a
// subscribed playlist so it can never collide with Radio Browser or custom UUIDs.
func NewSubscriptionUUID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "sub-" + hex.EncodeToString(b[:]), nil
}
