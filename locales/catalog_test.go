package locales

import (
	"encoding/json"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var icuPlaceholder = regexp.MustCompile(`\{([a-zA-Z0-9_]+)(?:,|\})`)

func readCatalog(t *testing.T, path string) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var m map[string]string
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	delete(m, "@@locale")
	return m
}

func placeholders(msg string) []string {
	matches := icuPlaceholder.FindAllStringSubmatch(msg, -1)
	seen := map[string]bool{}
	var out []string
	for _, m := range matches {
		if !seen[m[1]] {
			seen[m[1]] = true
			out = append(out, m[1])
		}
	}
	slices.Sort(out)
	return out
}

func TestCatalogParity(t *testing.T) {
	en := readCatalog(t, "en.json")
	zh := readCatalog(t, "zh-CN.json")

	for k, v := range en {
		if strings.TrimSpace(v) == "" {
			t.Errorf("en.json key %q is empty", k)
		}
		zv, ok := zh[k]
		if !ok {
			t.Errorf("zh-CN.json is missing key %q", k)
			continue
		}
		if strings.TrimSpace(zv) == "" {
			t.Errorf("zh-CN.json key %q is empty", k)
		}
		if ep, zp := placeholders(v), placeholders(zv); !slices.Equal(ep, zp) {
			t.Errorf("key %q placeholder mismatch: en=%v zh-CN=%v", k, ep, zp)
		}
	}
	for k := range zh {
		if _, ok := en[k]; !ok {
			t.Errorf("zh-CN.json has extra key %q not in en.json", k)
		}
	}
}
