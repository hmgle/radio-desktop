package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"radio-desktop/internal/model"
)

// Supply a public Radio Browser JSON snapshot; never benchmark a live profile.
func BenchmarkCatalog(b *testing.B) {
	path := os.Getenv("RADIO_BENCH_CATALOG")
	if path == "" {
		b.Skip("set RADIO_BENCH_CATALOG to a 30000-50000 station JSON snapshot")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		b.Fatal(err)
	}
	var stations []model.Station
	if err := json.Unmarshal(data, &stations); err != nil {
		b.Fatal(err)
	}
	if len(stations) < 30000 || len(stations) > 50000 {
		b.Fatal("snapshot must contain 30000-50000 stations")
	}
	s, err := Open(filepath.Join(b.TempDir(), "catalog.db"))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { s.Close() })
	if err := s.PublishCatalog(stations); err != nil {
		b.Fatal(err)
	}
	var pages, pageSize int64
	if err := s.db.QueryRow("PRAGMA page_count").Scan(&pages); err != nil {
		b.Fatal(err)
	}
	if err := s.db.QueryRow("PRAGMA page_size").Scan(&pageSize); err != nil {
		b.Fatal(err)
	}
	b.Logf("stations=%d database_bytes=%d", len(stations), pages*pageSize)
	for _, sort := range []string{"popularity", "name", "votes", "bitrate"} {
		b.Run(sort, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := s.Search(SearchRequest{Sort: sort, Limit: 50}); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
	b.Run("publish", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if err := s.PublishCatalog(stations); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("publish-cancellable", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if err := s.PublishCatalogContext(b.Context(), stations); err != nil {
				b.Fatal(err)
			}
		}
	})
}
