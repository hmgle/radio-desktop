package control

import (
	"strings"
	"testing"
)

func TestCatalogCLIRejectsAmbiguousArguments(t *testing.T) {
	for _, cmd := range []string{
		"stations custom add x https://foo --homepage https://a --homepage=https://b",
		"stations tags --limit 2 --limit=1",
		"stations countries --source=all --source custom",
		"stations languages --prefix --limit 1",
		"podcasts charts --random=false --random", "podcasts channel-shows 42 --country us --country=gb",
		"history clear x", "catalog sync --force",
	} {
		if _, _, err := parsePodcastArgs(strings.Fields(cmd)); ErrorCode(err) != CodeInvalidArgument {
			t.Fatal(cmd, err)
		}
	}
}
