package translate

import (
	"strings"
	"unicode"

	"radio-desktop/internal/model"
)

// ShouldSkipTranslation reports whether a cue carries no translatable lexical
// content (e.g., blank, pure punctuation, digits, or bracketed sound markers).
func ShouldSkipTranslation(text string) bool {
	s := strings.TrimSpace(text)
	if s == "" {
		return true
	}
	hasLetter := false
	for _, r := range s {
		if unicode.IsLetter(r) {
			hasLetter = true
			break
		}
	}
	return !hasLetter
}

// DetectDirection stably classifies a transcript into DirectionEnZh or
// DirectionZhEn by aggregating Han vs. Latin character counts across cues.
// When the sample has insufficient lexical signal, hintLang is used as a tie-breaker.
func DetectDirection(cues []model.PodcastTranscriptCue, hintLang string) string {
	var hanCount, latinCount int
	sampled := 0
	for _, cue := range cues {
		if sampled >= 80 {
			break
		}
		s := strings.TrimSpace(cue.Text)
		if s == "" {
			continue
		}
		hasAny := false
		for _, r := range s {
			switch {
			case unicode.Is(unicode.Han, r):
				hanCount++
				hasAny = true
			case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || unicode.Is(unicode.Latin, r):
				latinCount++
				hasAny = true
			}
		}
		if hasAny {
			sampled++
		}
	}
	total := hanCount + latinCount
	if total == 0 {
		return directionFromHint(hintLang)
	}
	// Weight Han characters higher than Latin letters (~3x information density per rune).
	// A Chinese transcript with occasional English terms (e.g. "API", "AI") still
	// exceeds 15% raw Han rune share, whereas an English transcript stays well below.
	if hanCount*100 >= total*15 && hanCount*3 >= latinCount {
		return DirectionZhEn
	}
	if latinCount > 0 {
		return DirectionEnZh
	}
	if hanCount > 0 {
		return DirectionZhEn
	}
	return directionFromHint(hintLang)
}

func directionFromHint(hint string) string {
	h := strings.ToLower(strings.TrimSpace(hint))
	switch {
	case strings.HasPrefix(h, "zh"), h == "yue", h == "cmn":
		return DirectionZhEn
	case strings.HasPrefix(h, "en"):
		return DirectionEnZh
	default:
		return DirectionEnZh
	}
}
