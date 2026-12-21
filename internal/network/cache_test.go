package network

import (
	"bytes"
	"fmt"
	"log"
	"strings"
	"sync"
	"testing"
)

func TestClassificationWarningCountsDistinctURLsOnce(t *testing.T) {
	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(previous) })
	r := &relay{}
	var jobs sync.WaitGroup
	for range 4 {
		jobs.Go(func() {
			for i := range classificationWarningThreshold + 10 {
				r.resourceTypeFor(fmt.Sprint(i))
			}
		})
	}
	jobs.Wait()
	r.typesMu.Lock()
	got := len(r.types)
	r.typesMu.Unlock()
	if got != classificationWarningThreshold+10 {
		t.Fatalf("distinct URLs = %d", got)
	}
	if got := strings.Count(output.String(), "media classification cache exceeded"); got != 1 {
		t.Fatalf("warnings = %d, want one", got)
	}
	first := r.resourceTypeFor("0")
	if first != r.resourceTypeFor("0") {
		t.Fatal("warning replaced an existing classification state")
	}
}
