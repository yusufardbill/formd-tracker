package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	stateStoreName = "formd-tracker-state"
	stateKey       = "STATE"
	datasetEvent   = "apify-default-dataset-item"
)

// State disimpan di named key-value store milik user yang menjalankan Actor,
// supaya run berikutnya hanya memproses filing baru.
type State struct {
	LastDate string            `json:"lastDate"` // hari terakhir yang selesai diproses
	Seen     map[string]string `json:"seen"`     // accession -> tanggal
}

// Store memisahkan logika Actor dari tempat data disimpan (platform Apify atau disk lokal).
type Store interface {
	GetInput(ctx context.Context) ([]byte, error)
	PushItems(ctx context.Context, items []any) error
	LoadState(ctx context.Context) (*State, error)
	SaveState(ctx context.Context, st *State) error
	// Budget: sisa jumlah item yang masih boleh di-push sebelum menembus batas biaya user.
	// ok=false berarti tidak ada batas yang bisa dihitung.
	Budget(ctx context.Context) (remaining int, ok bool)
	LogCharges(ctx context.Context)
}

func newStoreFromEnv(l *log.Logger) Store {
	token := os.Getenv("APIFY_TOKEN")
	runID := os.Getenv("ACTOR_RUN_ID")
	ds := os.Getenv("ACTOR_DEFAULT_DATASET_ID")
	kv := os.Getenv("ACTOR_DEFAULT_KEY_VALUE_STORE_ID")
	if token != "" && runID != "" && ds != "" && kv != "" {
		base := strings.TrimRight(os.Getenv("APIFY_API_BASE_URL"), "/")
		if base == "" {
			base = "https://api.apify.com"
		}
		key := os.Getenv("ACTOR_INPUT_KEY")
		if key == "" {
			key = "INPUT"
		}
		return &remoteStore{
			base: base, token: token, runID: runID, datasetID: ds, kvID: kv, inputKey: key,
			hc: &http.Client{Timeout: 60 * time.Second}, backoff: time.Second, log: l,
		}
	}
	dir := os.Getenv("APIFY_LOCAL_STORAGE_DIR")
	if dir == "" {
		dir = "storage"
	}
	l.Printf("mode lokal: data di folder %q", dir)
	return &localStore{dir: dir, log: l}
}

// ---------- Remote (platform Apify) ----------

type remoteStore struct {
	base, token, runID, datasetID, kvID, inputKey string
	hc                                            *http.Client
	backoff                                       time.Duration
	stateStoreID                                  string
	log                                           *log.Logger
}

func (r *remoteStore) do(ctx context.Context, method, path string, body []byte, ctype string) ([]byte, int, error) {
	var lastErr error
	for attempt := 1; attempt <= 3; attempt++ {
		var rd io.Reader
		if body != nil {
			rd = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, r.base+path, rd)
		if err != nil {
			return nil, 0, err
		}
		req.Header.Set("Authorization", "Bearer "+r.token)
		if ctype != "" {
			req.Header.Set("Content-Type", ctype)
		}
		resp, err := r.hc.Do(req)
		if err == nil {
			b, rerr := io.ReadAll(io.LimitReader(resp.Body, 20<<20))
			resp.Body.Close()
			if rerr == nil && resp.StatusCode != http.StatusTooManyRequests && resp.StatusCode < 500 {
				return b, resp.StatusCode, nil
			}
			if rerr != nil {
				lastErr = rerr
			} else {
				lastErr = fmt.Errorf("HTTP %d: %s", resp.StatusCode, snippet(b))
			}
		} else {
			if ctx.Err() != nil {
				return nil, 0, ctx.Err()
			}
			lastErr = err
		}
		if attempt < 3 {
			select {
			case <-time.After(r.backoff * time.Duration(attempt)):
			case <-ctx.Done():
				return nil, 0, ctx.Err()
			}
		}
	}
	return nil, 0, fmt.Errorf("Apify API %s %s: %w", method, path, lastErr)
}

func snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 200 {
		s = s[:200] + "..."
	}
	return s
}

func (r *remoteStore) GetInput(ctx context.Context) ([]byte, error) {
	b, code, err := r.do(ctx, http.MethodGet, "/v2/key-value-stores/"+r.kvID+"/records/"+r.inputKey, nil, "")
	if err != nil {
		return nil, err
	}
	switch code {
	case http.StatusOK:
		return b, nil
	case http.StatusNotFound:
		return []byte("{}"), nil
	}
	return nil, fmt.Errorf("baca input: HTTP %d: %s", code, snippet(b))
}

// PushItems menulis ke default dataset. Setiap item otomatis ditagih lewat event
// "apify-default-dataset-item" (diatur di Console), tanpa kode charge manual.
func (r *remoteStore) PushItems(ctx context.Context, items []any) error {
	if len(items) == 0 {
		return nil
	}
	body, err := json.Marshal(items)
	if err != nil {
		return err
	}
	b, code, err := r.do(ctx, http.MethodPost, "/v2/datasets/"+r.datasetID+"/items", body, "application/json")
	if err != nil {
		return err
	}
	if code != http.StatusCreated && code != http.StatusOK {
		return fmt.Errorf("push dataset: HTTP %d: %s", code, snippet(b))
	}
	return nil
}

func (r *remoteStore) ensureStateStore(ctx context.Context) error {
	if r.stateStoreID != "" {
		return nil
	}
	b, code, err := r.do(ctx, http.MethodPost, "/v2/key-value-stores?name="+stateStoreName, nil, "")
	if err != nil {
		return err
	}
	if code != http.StatusOK && code != http.StatusCreated {
		return fmt.Errorf("buka named store: HTTP %d: %s", code, snippet(b))
	}
	var resp struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(b, &resp); err != nil || resp.Data.ID == "" {
		return fmt.Errorf("respons named store tidak terduga: %s", snippet(b))
	}
	r.stateStoreID = resp.Data.ID
	return nil
}

func (r *remoteStore) LoadState(ctx context.Context) (*State, error) {
	if err := r.ensureStateStore(ctx); err != nil {
		return nil, err
	}
	b, code, err := r.do(ctx, http.MethodGet, "/v2/key-value-stores/"+r.stateStoreID+"/records/"+stateKey, nil, "")
	if err != nil {
		return nil, err
	}
	if code == http.StatusNotFound {
		return newState(), nil
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("baca state: HTTP %d: %s", code, snippet(b))
	}
	return decodeState(b)
}

func (r *remoteStore) SaveState(ctx context.Context, st *State) error {
	if err := r.ensureStateStore(ctx); err != nil {
		return err
	}
	body, err := json.Marshal(st)
	if err != nil {
		return err
	}
	b, code, err := r.do(ctx, http.MethodPut, "/v2/key-value-stores/"+r.stateStoreID+"/records/"+stateKey, body, "application/json")
	if err != nil {
		return err
	}
	if code != http.StatusOK && code != http.StatusCreated {
		return fmt.Errorf("simpan state: HTTP %d: %s", code, snippet(b))
	}
	return nil
}

// ---- Budget: jaga supaya tidak push lebih banyak dari batas biaya yang diset user ----

type chargeEvent struct {
	EventPriceUsd *float64 `json:"eventPriceUsd"`
	Tiered        map[string]struct {
		Price float64 `json:"tieredEventPriceUsd"`
	} `json:"eventTieredPricingUsd"`
}

// price memakai harga tertinggi jika event bertingkat (tier user tidak diketahui),
// supaya perhitungan sisa budget selalu konservatif.
func (c chargeEvent) price() float64 {
	if c.EventPriceUsd != nil {
		return *c.EventPriceUsd
	}
	max := 0.0
	for _, t := range c.Tiered {
		if t.Price > max {
			max = t.Price
		}
	}
	return max
}

type runObject struct {
	Data struct {
		Options struct {
			MaxTotalChargeUsd *float64 `json:"maxTotalChargeUsd"`
		} `json:"options"`
		PricingInfo struct {
			PricingModel    string `json:"pricingModel"`
			PricingPerEvent struct {
				ActorChargeEvents map[string]chargeEvent `json:"actorChargeEvents"`
			} `json:"pricingPerEvent"`
		} `json:"pricingInfo"`
		ChargedEventCounts map[string]int `json:"chargedEventCounts"`
	} `json:"data"`
}

func budgetFromRun(run runObject, envMax string) (int, bool) {
	d := run.Data
	if d.PricingInfo.PricingModel != "PAY_PER_EVENT" {
		return 0, false
	}
	var max float64
	switch {
	case d.Options.MaxTotalChargeUsd != nil && *d.Options.MaxTotalChargeUsd > 0:
		max = *d.Options.MaxTotalChargeUsd
	default:
		var v float64
		if _, err := fmt.Sscanf(strings.TrimSpace(envMax), "%g", &v); err == nil && v > 0 {
			max = v
		}
	}
	if max <= 0 {
		return 0, false
	}
	events := d.PricingInfo.PricingPerEvent.ActorChargeEvents
	itemPrice := events[datasetEvent].price()
	if itemPrice <= 0 {
		return 0, false
	}
	spent := 0.0
	for name, n := range d.ChargedEventCounts {
		spent += float64(n) * events[name].price()
	}
	rem := math.Floor((max-spent)/itemPrice + 1e-9)
	if rem < 0 {
		rem = 0
	}
	return int(rem), true
}

func (r *remoteStore) getRun(ctx context.Context) (runObject, error) {
	var run runObject
	b, code, err := r.do(ctx, http.MethodGet, "/v2/actor-runs/"+r.runID, nil, "")
	if err != nil {
		return run, err
	}
	if code != http.StatusOK {
		return run, fmt.Errorf("baca run: HTTP %d: %s", code, snippet(b))
	}
	return run, json.Unmarshal(b, &run)
}

func (r *remoteStore) Budget(ctx context.Context) (int, bool) {
	run, err := r.getRun(ctx)
	if err != nil {
		r.log.Printf("WARN tidak bisa baca batas biaya run (lanjut tanpa guard): %v", err)
		return 0, false
	}
	return budgetFromRun(run, os.Getenv("ACTOR_MAX_TOTAL_CHARGE_USD"))
}

// LogCharges mencatat jumlah event yang ditagih. Berguna untuk memverifikasi bahwa
// "apify-default-dataset-item" benar-benar tertagih di run pertama.
func (r *remoteStore) LogCharges(ctx context.Context) {
	run, err := r.getRun(ctx)
	if err != nil {
		r.log.Printf("WARN tidak bisa baca chargedEventCounts: %v", err)
		return
	}
	r.log.Printf("chargedEventCounts: %v", run.Data.ChargedEventCounts)
}

// ---------- Lokal (untuk development tanpa platform) ----------

type localStore struct {
	dir    string
	log    *log.Logger
	n      int
	inited bool
}

func (l *localStore) kvPath(store, key string) string {
	return filepath.Join(l.dir, "key_value_stores", store, key+".json")
}

func (l *localStore) GetInput(ctx context.Context) ([]byte, error) {
	b, err := os.ReadFile(l.kvPath("default", "INPUT"))
	if errors.Is(err, os.ErrNotExist) {
		return []byte("{}"), nil
	}
	return b, err
}

func (l *localStore) PushItems(ctx context.Context, items []any) error {
	dir := filepath.Join(l.dir, "datasets", "default")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if !l.inited {
		entries, _ := os.ReadDir(dir)
		l.n = len(entries)
		l.inited = true
	}
	for _, it := range items {
		l.n++
		b, err := json.MarshalIndent(it, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%09d.json", l.n)), b, 0o644); err != nil {
			return err
		}
	}
	return nil
}

func (l *localStore) LoadState(ctx context.Context) (*State, error) {
	b, err := os.ReadFile(l.kvPath(stateStoreName, stateKey))
	if errors.Is(err, os.ErrNotExist) {
		return newState(), nil
	}
	if err != nil {
		return nil, err
	}
	return decodeState(b)
}

func (l *localStore) SaveState(ctx context.Context, st *State) error {
	p := l.kvPath(stateStoreName, stateKey)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(p, b, 0o644)
}

func (l *localStore) Budget(ctx context.Context) (int, bool) { return 0, false }
func (l *localStore) LogCharges(ctx context.Context)         {}

func newState() *State { return &State{Seen: map[string]string{}} }

func decodeState(b []byte) (*State, error) {
	st := newState()
	if err := json.Unmarshal(b, st); err != nil {
		return nil, fmt.Errorf("state rusak: %w", err)
	}
	if st.Seen == nil {
		st.Seen = map[string]string{}
	}
	return st, nil
}
