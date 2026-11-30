package main

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func f64(v float64) *float64 { return &v }

func TestBudgetFromRun(t *testing.T) {
	mk := func(js string) runObject {
		var r runObject
		if err := json.Unmarshal([]byte(js), &r); err != nil {
			t.Fatal(err)
		}
		return r
	}

	// harga flat $0.01, batas $1, sudah terpakai start event 0.00005 -> sisa 99 item
	r := mk(`{"data":{"options":{"maxTotalChargeUsd":1},
	  "pricingInfo":{"pricingModel":"PAY_PER_EVENT","pricingPerEvent":{"actorChargeEvents":{
	    "apify-actor-start":{"eventPriceUsd":0.00005},
	    "apify-default-dataset-item":{"eventPriceUsd":0.01}}}},
	  "chargedEventCounts":{"apify-actor-start":1}}}`)
	if n, ok := budgetFromRun(r, ""); !ok || n != 99 {
		t.Errorf("flat: n=%d ok=%v, mau 99", n, ok)
	}

	// harga bertingkat: pakai tier tertinggi (0.02) -> 1 / 0.02 = 50
	r = mk(`{"data":{"options":{"maxTotalChargeUsd":1},
	  "pricingInfo":{"pricingModel":"PAY_PER_EVENT","pricingPerEvent":{"actorChargeEvents":{
	    "apify-default-dataset-item":{"eventTieredPricingUsd":{"FREE":{"tieredEventPriceUsd":0.02},"GOLD":{"tieredEventPriceUsd":0.01}}}}}}}}`)
	if n, ok := budgetFromRun(r, ""); !ok || n != 50 {
		t.Errorf("tiered: n=%d ok=%v, mau 50", n, ok)
	}

	// batas dari env jika options kosong
	r = mk(`{"data":{"pricingInfo":{"pricingModel":"PAY_PER_EVENT","pricingPerEvent":{"actorChargeEvents":{
	    "apify-default-dataset-item":{"eventPriceUsd":0.5}}}}}}`)
	if n, ok := budgetFromRun(r, "2"); !ok || n != 4 {
		t.Errorf("env: n=%d ok=%v, mau 4", n, ok)
	}

	// tanpa batas, atau bukan PPE -> tidak ada guard
	if _, ok := budgetFromRun(r, ""); ok {
		t.Error("tanpa batas harus ok=false")
	}
	if _, ok := budgetFromRun(mk(`{"data":{"pricingInfo":{"pricingModel":"FREE"}}}`), "5"); ok {
		t.Error("non-PPE harus ok=false")
	}

	// sudah melewati batas -> 0, bukan negatif
	r = mk(`{"data":{"options":{"maxTotalChargeUsd":0.01},
	  "pricingInfo":{"pricingModel":"PAY_PER_EVENT","pricingPerEvent":{"actorChargeEvents":{
	    "apify-default-dataset-item":{"eventPriceUsd":0.01}}}},
	  "chargedEventCounts":{"apify-default-dataset-item":5}}}`)
	if n, ok := budgetFromRun(r, ""); !ok || n != 0 {
		t.Errorf("over limit: n=%d ok=%v, mau 0", n, ok)
	}
}

func TestRemoteStore(t *testing.T) {
	var pushed []map[string]any
	var savedState string

	mux := http.NewServeMux()
	auth := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer tok" {
				t.Errorf("Authorization salah di %s: %q", r.URL.Path, r.Header.Get("Authorization"))
			}
			h(w, r)
		}
	}
	mux.HandleFunc("/v2/key-value-stores/KV/records/INPUT", auth(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"maxItems":5}`))
	}))
	mux.HandleFunc("/v2/datasets/DS/items", auth(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("push harus POST")
		}
		b, _ := io.ReadAll(r.Body)
		var items []map[string]any
		if err := json.Unmarshal(b, &items); err != nil {
			t.Errorf("body push harus array JSON: %v", err)
		}
		pushed = append(pushed, items...)
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{}`))
	}))
	mux.HandleFunc("/v2/key-value-stores", auth(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("name") != stateStoreName || r.Method != http.MethodPost {
			t.Errorf("open named store salah: %s %s", r.Method, r.URL)
		}
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{"data":{"id":"ST"}}`))
	}))
	mux.HandleFunc("/v2/key-value-stores/ST/records/STATE", auth(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			if savedState == "" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Write([]byte(savedState))
		case http.MethodPut:
			b, _ := io.ReadAll(r.Body)
			savedState = string(b)
			w.WriteHeader(http.StatusCreated)
		}
	}))
	mux.HandleFunc("/v2/actor-runs/RUN", auth(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"data":{"options":{"maxTotalChargeUsd":0.1},
		  "pricingInfo":{"pricingModel":"PAY_PER_EVENT","pricingPerEvent":{"actorChargeEvents":{
		    "apify-default-dataset-item":{"eventPriceUsd":0.01}}}},"chargedEventCounts":{}}}`))
	}))
	srv := httptest.NewServer(mux)
	defer srv.Close()

	rs := &remoteStore{base: srv.URL, token: "tok", runID: "RUN", datasetID: "DS", kvID: "KV", inputKey: "INPUT",
		hc: srv.Client(), backoff: time.Millisecond, log: log.New(io.Discard, "", 0)}
	ctx := context.Background()

	in, err := rs.GetInput(ctx)
	if err != nil || string(in) != `{"maxItems":5}` {
		t.Fatalf("input: %q %v", in, err)
	}
	if err := rs.PushItems(ctx, []any{map[string]any{"a": 1}, map[string]any{"a": 2}}); err != nil || len(pushed) != 2 {
		t.Fatalf("push: %v len=%d", err, len(pushed))
	}

	st, err := rs.LoadState(ctx) // belum ada -> state kosong
	if err != nil || st.LastDate != "" || st.Seen == nil {
		t.Fatalf("state awal: %+v %v", st, err)
	}
	st.LastDate = "2026-11-27"
	st.Seen["0001-26-000001"] = "2026-11-27"
	if err := rs.SaveState(ctx, st); err != nil {
		t.Fatal(err)
	}
	st2, err := rs.LoadState(ctx)
	if err != nil || st2.LastDate != "2026-11-27" || st2.Seen["0001-26-000001"] != "2026-11-27" {
		t.Fatalf("state round-trip: %+v %v", st2, err)
	}

	if n, ok := rs.Budget(ctx); !ok || n != 10 {
		t.Errorf("budget: n=%d ok=%v, mau 10", n, ok)
	}
}

func TestRemoteStore_InputMissingMeansEmpty(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(404) }))
	defer srv.Close()
	rs := &remoteStore{base: srv.URL, token: "t", kvID: "KV", inputKey: "INPUT", hc: srv.Client(),
		backoff: time.Millisecond, log: log.New(io.Discard, "", 0)}
	b, err := rs.GetInput(context.Background())
	if err != nil || string(b) != "{}" {
		t.Errorf("input hilang harus {}: %q %v", b, err)
	}
}

func TestLocalStore(t *testing.T) {
	dir := t.TempDir()
	ls := &localStore{dir: dir, log: log.New(io.Discard, "", 0)}
	ctx := context.Background()

	if b, err := ls.GetInput(ctx); err != nil || string(b) != "{}" {
		t.Fatalf("input default: %q %v", b, err)
	}
	if err := os.MkdirAll(dir+"/key_value_stores/default", 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(dir+"/key_value_stores/default/INPUT.json", []byte(`{"maxItems":3}`), 0o644)
	if b, _ := ls.GetInput(ctx); !strings.Contains(string(b), "maxItems") {
		t.Errorf("input tidak terbaca: %s", b)
	}

	if err := ls.PushItems(ctx, []any{map[string]string{"k": "v"}, map[string]string{"k": "w"}}); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir + "/datasets/default")
	if len(entries) != 2 || entries[0].Name() != "000000001.json" {
		t.Errorf("file dataset salah: %v", entries)
	}

	st, _ := ls.LoadState(ctx)
	st.LastDate = "2026-11-27"
	if err := ls.SaveState(ctx, st); err != nil {
		t.Fatal(err)
	}
	if st2, err := ls.LoadState(ctx); err != nil || st2.LastDate != "2026-11-27" {
		t.Errorf("state lokal: %+v %v", st2, err)
	}
}

// Event synthetic ditagih platform sendiri; Actor tidak boleh memanggil endpoint charge.
func TestRemoteStore_NeverCallsChargeEndpoint(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.Path)
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusCreated)
			return
		}
		w.Write([]byte(`{"data":{}}`))
	}))
	defer srv.Close()
	rs := &remoteStore{base: srv.URL, token: "t", runID: "RUN", datasetID: "DS", hc: srv.Client(),
		backoff: time.Millisecond, log: log.New(io.Discard, "", 0)}
	if err := rs.PushItems(context.Background(), []any{1, 2}); err != nil {
		t.Fatal(err)
	}
	rs.Budget(context.Background())
	if len(paths) == 0 {
		t.Fatal("server palsu tidak menerima request")
	}
	for _, p := range paths {
		if strings.Contains(p, "/charge") {
			t.Errorf("tidak boleh ada request charge: %v", paths)
		}
	}
}
