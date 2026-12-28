package scheduler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/tatoalo/degitide/internal/browser"
	"github.com/tatoalo/degitide/internal/db"
)

// Tear varies the sequence. Ordinary go test also runs the boundary cases.
func TestSyncReportSequence(t *testing.T) {
	steps := os.Getenv("DEGITIDE_TEST_SYNC_STEPS")
	if steps == "" {
		steps = "missing,null,blank,duplicate,badDate,noHoldings,empty,ok,missing,null,blank,duplicate,badDate,noHoldings,ok"
	}
	database, err := db.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	var saved, trades int
	for i, step := range strings.Split(steps, ",") {
		attempt := i + 1
		worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/tasks/check-session":
				fmt.Fprint(w, `{"valid":true}`)
			case "/tasks/fetch-transactions":
				var window struct{ From, To string }
				if err := json.NewDecoder(r.Body).Decode(&window); err != nil {
					t.Error(err)
				}
				if (window.From == "2000-01-01") != (saved == 0) {
					t.Errorf("wrong resume window at %d: %+v", attempt, window)
				}
				row := map[string]string{"id": fmt.Sprint(attempt), "date": window.To, "currency": "EUR"}
				rows := []map[string]string{row}
				switch step {
				case "missing":
					fmt.Fprint(w, "{}")
					return
				case "null":
					rows = nil
				case "empty":
					rows = rows[:0]
				case "duplicate":
					rows = append(rows, row)
				case "blank":
					row["id"] = " "
				case "badDate":
					row["date"] = "invalid"
				case "ok", "noHoldings":
				default:
					t.Errorf("unknown step %q", step)
				}
				json.NewEncoder(w).Encode(map[string]any{"transactions": rows})
			case "/tasks/fetch-holdings":
				if step == "noHoldings" {
					fmt.Fprint(w, "{}")
					return
				}
				fmt.Fprintf(w, `{"holdings":[{"product_id":"fund","quantity":%d,"currency":"EUR"}]}`, attempt)
			default:
				http.NotFound(w, r)
			}
		}))
		s := New(database, browser.NewClient(worker.URL), "market")
		if err := s.TriggerNow(); err != nil {
			t.Fatal(err)
		}
		s.runs.Wait()
		s.Stop()
		worker.Close()
		valid := step == "ok" || step == "empty"
		if (s.LastError() == "") != valid {
			t.Fatalf("step %d %s: unexpected sync result %q", attempt, step, s.LastError())
		}
		retry, err := s.retry(db.DefaultAccountID)
		if err != nil || (retry.Failures == 0) != valid {
			t.Fatalf("step %d: unexpected retry state %+v: %v", attempt, retry, err)
		}
		if valid {
			saved = attempt
		}
		if step == "ok" {
			trades++
		}
		count, err := database.CountTransactions()
		if err != nil || int(count) != trades {
			t.Fatalf("step %d: %d trades, want %d: %v", attempt, count, trades, err)
		}
		var holdings []db.Holding
		if err := database.Find(&holdings).Error; err != nil {
			t.Fatal(err)
		}
		if (saved == 0 && len(holdings) != 0) || (saved > 0 && (len(holdings) != 1 || holdings[0].Quantity != float64(saved))) {
			t.Fatalf("step %d published wrong snapshot: %+v", attempt, holdings)
		}
		marker, err := database.GetMeta(transactionBackfillKey(db.DefaultAccountID))
		if err != nil || verifiedTransactionBackfill(marker) != (saved > 0) {
			t.Fatalf("step %d: wrong backfill marker %q: %v", attempt, marker, err)
		}
	}
}
