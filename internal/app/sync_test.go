package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"radio-desktop/internal/directory"
	"radio-desktop/internal/model"
	"radio-desktop/internal/store"
)

func TestSyncOriginSurvivesCoalescedRequests(t *testing.T) {
	for _, userRequested := range []bool{false, true} {
		for _, bootstrapFails := range []bool{false, true} {
			t.Run(fmt.Sprintf("manual=%t/bootstrapFails=%t", userRequested, bootstrapFails), func(t *testing.T) {
				blocked, release := make(chan struct{}, 1), make(chan struct{})
				var requests atomic.Int32
				api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					if r.URL.Query().Get("order") == "clickcount" && !bootstrapFails {
						json.NewEncoder(w).Encode([]model.Station{{StationUUID: "aaaaaaaa-1111-2222-3333-444444444444", Name: "Bootstrap FM"}})
						return
					}
					blocked <- struct{}{}
					select {
					case <-release:
						http.Error(w, "offline", http.StatusServiceUnavailable)
					case <-r.Context().Done():
					}
				}))
				defer api.Close()
				st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
				if err != nil {
					t.Fatal(err)
				}
				defer st.Close()
				s := New(st, directory.New(directory.Options{APIURL: api.URL}))
				defer Close(s)
				results, duplicateResults := make(chan SyncResult, 2), make(chan SyncResult, 2)
				if !s.startSync(userRequested, func(r SyncResult) { results <- r }) {
					t.Fatal("first sync did not start")
				}
				if !bootstrapFails {
					select {
					case r := <-results:
						if r.Error != "" || r.Phase != "bootstrap" || r.Total != 1 || r.UserRequested != userRequested {
							t.Fatalf("bootstrap result = %+v", r)
						}
					case <-time.After(2 * time.Second):
						t.Fatal("bootstrap was not published")
					}
				}
				select {
				case <-blocked:
				case <-time.After(2 * time.Second):
					t.Fatal("sync did not reach the stalled request")
				}
				// A request with the opposite origin must neither replace
				// the running job nor change the source of its final error.
				if s.startSync(!userRequested, func(r SyncResult) { duplicateResults <- r }) {
					t.Fatal("duplicate sync started")
				}
				close(release)
				select {
				case r := <-results:
					if r.Error == "" || r.UserRequested != userRequested {
						t.Fatalf("final error lost its origin: %+v", r)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("sync did not finish")
				}
				s.workers.Wait()
				wantRequests := int32(2)
				if bootstrapFails {
					wantRequests = 1 // bootstrap failure terminates the job
				}
				if requests.Load() != wantRequests || len(duplicateResults) != 0 || len(results) != 0 {
					t.Fatal("coalesced request started another sync")
				}
				if status, err := s.GetStatus(); err != nil || status.Syncing {
					t.Fatalf("sync did not clear its running state: %+v, %v", status, err)
				}
			})
		}
	}
}
