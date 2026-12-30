package translate

import (
	"strings"
	"unicode"

	"radio-desktop/internal/model"
)

func ShouldSkipTranslation(text string) bool {
	for _, r := range strings.TrimSpace(text) {
		if unicode.IsLetter(r) {
			return false
		}
	}
	return true
}

func DetectDirection(cues []model.PodcastTranscriptCue, hintLang string) string {
	var hanCount, latinCount, sampled int
	for _, cue := range cues {
		if sampled >= 80 {
			break
		}
		hasAny := false
		for _, r := range strings.TrimSpace(cue.Text) {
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
		h := strings.ToLower(strings.TrimSpace(hintLang))
		if strings.HasPrefix(h, "zh") || h == "yue" || h == "cmn" {
			return DirectionZhEn
		}
		return DirectionEnZh
	}
	if hanCount*100 >= total*15 && hanCount*3 >= latinCount {
		return DirectionZhEn
	}
	if latinCount > 0 {
		return DirectionEnZh
	}
	return DirectionZhEn
}
