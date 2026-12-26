package playlist

import "radio-desktop/internal/model"

// MatchResult describes the per-source 1:1 reconciliation between existing
// stations of a subscription source and newly parsed entries.
type MatchResult struct {
	// Upserts contains every incoming station with its resolved StationUUID
	// (either matched from an existing row or freshly generated) and SourceID set.
	Upserts []model.Station
	// DeactivateUUIDs lists previously active station UUIDs that were not matched
	// in this refresh and should be marked inactive.
	DeactivateUUIDs []string
}

// MatchSourceStations reconciles incoming parsed stations against existing rows
// belonging to sourceID using strict per-source 1:1 rounds requiring uniqueness
// on both sides:
//  1. non-empty tvg-id
//  2. exact stream URL
//  3. (group, name)
//
// Conflicting non-empty tvg-ids never merge across rounds, and ambiguous keys
// are left unmatched so favorites are never reassigned to the wrong station.
func MatchSourceStations(sourceID string, existing, incoming []model.Station, newUUID func() (string, error)) (MatchResult, error) {
	if newUUID == nil {
		newUUID = model.NewSubscriptionUUID
	}

	matchedOld := make([]bool, len(existing))
	matchedNew := make([]bool, len(incoming))
	resolvedUUID := make([]string, len(incoming))
	matchedOldIdx := make([]int, len(incoming))
	for i := range matchedOldIdx {
		matchedOldIdx[i] = -1
	}

	matchRound := func(keyOld func(model.Station) string, keyNew func(model.Station) string, checkIDConflict bool) {
		oldCounts := make(map[string]int, len(existing))
		oldIdx := make(map[string]int, len(existing))
		for i, st := range existing {
			if matchedOld[i] {
				continue
			}
			k := keyOld(st)
			if k == "" {
				continue
			}
			oldCounts[k]++
			oldIdx[k] = i
		}
		newCounts := make(map[string]int, len(incoming))
		newIdx := make(map[string]int, len(incoming))
		for j, st := range incoming {
			if matchedNew[j] {
				continue
			}
			k := keyNew(st)
			if k == "" {
				continue
			}
			newCounts[k]++
			newIdx[k] = j
		}
		for k, oi := range oldIdx {
			if oldCounts[k] != 1 || newCounts[k] != 1 {
				continue
			}
			ni := newIdx[k]
			if checkIDConflict && conflictingTvgID(existing[oi], incoming[ni]) {
				continue
			}
			matchedOld[oi] = true
			matchedNew[ni] = true
			resolvedUUID[ni] = existing[oi].StationUUID
			matchedOldIdx[ni] = oi
		}
	}

	// Round 1: unique non-empty tvg-id on both sides.
	matchRound(
		func(st model.Station) string { return st.SourceTvgID },
		func(st model.Station) string { return st.SourceTvgID },
		false,
	)

	// Round 2: unique exact stream URL on both sides.
	matchRound(
		func(st model.Station) string { return st.URL },
		func(st model.Station) string { return st.URL },
		true,
	)

	// Round 3: unique (group, name) pair on both sides.
	groupNameKey := func(st model.Station) string {
		if st.Name == "" {
			return ""
		}
		return st.SourceGroup + "\x00" + st.Name
	}
	matchRound(groupNameKey, groupNameKey, true)

	upserts := make([]model.Station, len(incoming))
	for i, st := range incoming {
		uuid := resolvedUUID[i]
		if uuid == "" {
			var err error
			uuid, err = newUUID()
			if err != nil {
				return MatchResult{}, err
			}
		} else if st.SourceTvgID == "" && matchedOldIdx[i] >= 0 && existing[matchedOldIdx[i]].SourceTvgID != "" {
			// Retain the last known non-empty tvg-id when a refresh temporarily
			// omits it, preventing a later conflicting ID from inheriting the station.
			st.SourceTvgID = existing[matchedOldIdx[i]].SourceTvgID
		}
		st.StationUUID = uuid
		st.SourceID = sourceID
		st.SourceOrder = i + 1
		st.Custom = false
		st.Inactive = false
		st.TagsList = st.TagList()
		upserts[i] = st
	}

	var deactivate []string
	for i, st := range existing {
		if !matchedOld[i] && !st.Inactive {
			deactivate = append(deactivate, st.StationUUID)
		}
	}

	return MatchResult{
		Upserts:         upserts,
		DeactivateUUIDs: deactivate,
	}, nil
}

func conflictingTvgID(a, b model.Station) bool {
	return a.SourceTvgID != "" && b.SourceTvgID != "" && a.SourceTvgID != b.SourceTvgID
}
