package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// memStore adalah Store palsu di memori untuk menguji pipeline.
type memStore struct {
	input     string
	items     []any
	state     *State
	budget    int
	hasBudget bool
	saves     int
}

func (m *memStore) GetInput(ctx context.Context) ([]byte, error) { return []byte(m.input), nil }
func (m *memStore) PushItems(ctx context.Context, items []any) error {
	m.items = append(m.items, items...)
	return nil
}
func (m *memStore) LoadState(ctx context.Context) (*State, error) {
	if m.state == nil {
		return newState(), nil
	}
	return m.state, nil
}
func (m *memStore) SaveState(ctx context.Context, st *State) error {
	m.state = st
	m.saves++
	return nil
}
func (m *memStore) Budget(ctx context.Context) (int, bool) { return m.budget, m.hasBudget }

// s3NotFound meniru jawaban SEC asli untuk file yang tidak ada: 403 + XML gaya S3.
const s3NotFound = `<?xml version="1.0" encoding="UTF-8"?>
<Error><Code>AccessDenied</Code><Message>Access Denied</Message><RequestId>X</RequestId><HostId>Y</HostId></Error>`

// secFixture meniru SEC: index per tanggal dan isi filing per path.
// File yang tidak ada dijawab 403 + body S3 AccessDenied, seperti sec.gov.
type secFixture struct {
	indexes map[string]string // "20261127" -> isi index
	bodies  map[string]string // path -> isi filing

	mu       sync.Mutex
	requests []string
}

func (f *secFixture) server() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		f.mu.Lock()
		f.requests = append(f.requests, p)
		f.mu.Unlock()
		if strings.Contains(p, "daily-index") {
			for date, idx := range f.indexes {
				if strings.HasSuffix(p, "form."+date+".idx") {
					w.Write([]byte(idx))
					return
				}
			}
		} else if b, ok := f.bodies[p]; ok {
			w.Write([]byte(b))
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(s3NotFound))
	}))
}

// requestedIndexDates mengembalikan tanggal (YYYYMMDD) daily index yang diminta.
func (f *secFixture) requestedIndexDates() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, p := range f.requests {
		if i := strings.Index(p, "form."); i >= 0 && strings.Contains(p, "daily-index") {
			out = append(out, strings.TrimSuffix(p[i+len("form."):], ".idx"))
		}
	}
	return out
}

func idxLine(form, company, cik, acc string) string {
	return fmt.Sprintf("%-11s %-60s %-11s %s  edgar/data/%s/%s.txt\n", form, company, cik, "2026-11-27", cik, acc)
}

func testDeps(store Store, srvURL string, now time.Time) deps {
	s := fastSEC(srvURL)
	return deps{store: store, sec: s, now: func() time.Time { return now }, log: log.New(io.Discard, "", 0)}
}

// Sabtu 28 Nov 2026 07:00 di New York -> end = Jumat 27 Nov, start = Kamis 26 Nov (Thanksgiving, 404).
var satNow = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

func basicFixture() *secFixture {
	idx := sampleIndexHeader() +
		idxLine("D", "Acme Robotics, Inc.", "1234567", "0001234567-26-000001") +
		idxLine("D/A", "Old Startup Co", "222", "0000000222-26-000002") +
		idxLine("D", "Big Capital Fund LP", "7654321", "0007654321-26-000001")
	return &secFixture{
		indexes: map[string]string{"20261127": idx},
		bodies: map[string]string{
			"/Archives/edgar/data/1234567/0001234567-26-000001.txt": sampleStartup,
			"/Archives/edgar/data/222/0000000222-26-000002.txt":     sampleStartup,
			"/Archives/edgar/data/7654321/0007654321-26-000001.txt": sampleFund(),
		},
	}
}

func sampleIndexHeader() string {
	return "Form Type   Company Name   CIK   Date Filed  File Name\n------------------------\n"
}

func TestRun_FiltersAndState(t *testing.T) {
	fx := basicFixture()
	srv := fx.server()
	defer srv.Close()
	ms := &memStore{input: `{}`}
	d := testDeps(ms, srv.URL, satNow)

	if err := run(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	// Fund dikecualikan (default), amendment dikecualikan (default) -> hanya Acme.
	if len(ms.items) != 1 {
		t.Fatalf("mau 1 item, dapat %d", len(ms.items))
	}
	rec := ms.items[0].(*Record)
	if rec.CompanyName != "Acme Robotics, Inc." || rec.AccessionNumber != "0001234567-26-000001" || rec.FormType != "D" {
		t.Errorf("record salah: %+v", rec)
	}
	if len(rec.RelatedPersons) != 1 || rec.RelatedPersons[0].Name != "Jane Doe" ||
		strings.Join(rec.RelatedPersons[0].Relationships, ",") != "Executive Officer,Director" {
		t.Errorf("nama dan peran harus ikut secara default: %+v", rec.RelatedPersons)
	}
	if ms.state == nil || ms.state.LastDate != "2026-11-27" {
		t.Fatalf("state salah: %+v", ms.state)
	}
	if _, ok := ms.state.Seen["0007654321-26-000001"]; !ok {
		t.Error("filing yang difilter juga harus tercatat sebagai sudah diproses")
	}

	// Run kedua: tidak ada hari baru, tidak ada item baru.
	if err := run(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	if len(ms.items) != 1 {
		t.Errorf("run kedua tidak boleh menambah item, total %d", len(ms.items))
	}
}

func TestRun_IncludeFundsAndAmendments(t *testing.T) {
	fx := basicFixture()
	srv := fx.server()
	defer srv.Close()
	ms := &memStore{input: `{"excludeFunds":false,"includeAmendments":true,"includeRelatedPersons":true}`}
	if err := run(context.Background(), testDeps(ms, srv.URL, satNow)); err != nil {
		t.Fatal(err)
	}
	if len(ms.items) != 3 {
		t.Fatalf("mau 3 item, dapat %d", len(ms.items))
	}
	if len(ms.items[0].(*Record).RelatedPersons) != 1 {
		t.Error("nama orang harus ikut saat diminta")
	}
}

func TestRun_FilterByStateAndOffering(t *testing.T) {
	fx := basicFixture()
	srv := fx.server()
	defer srv.Close()

	ms := &memStore{input: `{"states":["NY"]}`}
	if err := run(context.Background(), testDeps(ms, srv.URL, satNow)); err != nil {
		t.Fatal(err)
	}
	if len(ms.items) != 0 {
		t.Errorf("state NY tidak cocok dengan CA, dapat %d", len(ms.items))
	}

	ms = &memStore{input: `{"states":["ca"],"minOfferingAmountUsd":10000000}`}
	if err := run(context.Background(), testDeps(ms, srv.URL, satNow)); err != nil {
		t.Fatal(err)
	}
	if len(ms.items) != 0 {
		t.Errorf("offering 5jt < 10jt harus tersaring, dapat %d", len(ms.items))
	}

	ms = &memStore{input: `{"states":["ca"],"minOfferingAmountUsd":1000000,"industryGroups":["technology"]}`}
	if err := run(context.Background(), testDeps(ms, srv.URL, satNow)); err != nil {
		t.Fatal(err)
	}
	if len(ms.items) != 1 {
		t.Errorf("seharusnya cocok, dapat %d", len(ms.items))
	}
}

func twoStartupFixture() *secFixture {
	idx := sampleIndexHeader() +
		idxLine("D", "Acme One", "1000001", "0001000001-26-000001") +
		idxLine("D", "Acme Two", "1000002", "0001000002-26-000001")
	return &secFixture{
		indexes: map[string]string{"20261127": idx},
		bodies: map[string]string{
			"/Archives/edgar/data/1000001/0001000001-26-000001.txt": sampleStartup,
			"/Archives/edgar/data/1000002/0001000002-26-000001.txt": sampleStartup,
		},
	}
}

func TestRun_MaxItemsDoesNotAdvancePastPartialDay(t *testing.T) {
	srv := twoStartupFixture().server()
	defer srv.Close()
	ms := &memStore{input: `{"maxItems":1}`}
	d := testDeps(ms, srv.URL, satNow)

	if err := run(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	if len(ms.items) != 1 {
		t.Fatalf("mau 1 item, dapat %d", len(ms.items))
	}
	// Hari 27 belum selesai; hari 26 (libur, 404) sudah selesai.
	if ms.state.LastDate != "2026-11-26" {
		t.Errorf("LastDate harus 2026-11-26, dapat %q", ms.state.LastDate)
	}

	// Run berikutnya melanjutkan dan tidak mengulang filing pertama.
	if err := run(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	if len(ms.items) != 2 {
		t.Fatalf("setelah run kedua mau 2 item, dapat %d", len(ms.items))
	}
	a, b := ms.items[0].(*Record).AccessionNumber, ms.items[1].(*Record).AccessionNumber
	if a == b {
		t.Errorf("item duplikat: %s", a)
	}
	if ms.state.LastDate != "2026-11-27" {
		t.Errorf("LastDate akhir salah: %q", ms.state.LastDate)
	}
}

func TestRun_BudgetGuard(t *testing.T) {
	srv := twoStartupFixture().server()
	defer srv.Close()
	ms := &memStore{input: `{}`, budget: 1, hasBudget: true}
	if err := run(context.Background(), testDeps(ms, srv.URL, satNow)); err != nil {
		t.Fatal(err)
	}
	if len(ms.items) != 1 {
		t.Errorf("budget 1 -> 1 item, dapat %d", len(ms.items))
	}

	ms = &memStore{input: `{}`, budget: 0, hasBudget: true}
	if err := run(context.Background(), testDeps(ms, srv.URL, satNow)); err != nil {
		t.Fatal(err)
	}
	if len(ms.items) != 0 {
		t.Errorf("budget 0 -> 0 item, dapat %d", len(ms.items))
	}
}

func TestRun_SchemaDriftFailsAndKeepsState(t *testing.T) {
	var idx strings.Builder
	idx.WriteString(sampleIndexHeader())
	bodies := map[string]string{}
	for i := 1; i <= 12; i++ {
		cik := fmt.Sprintf("%d", 3000000+i)
		acc := fmt.Sprintf("%010d-26-000001", 3000000+i)
		idx.WriteString(idxLine("D", "Broken "+cik, cik, acc))
		bodies["/Archives/edgar/data/"+cik+"/"+acc+".txt"] = "<html>format baru</html>"
	}
	fx := &secFixture{indexes: map[string]string{"20261127": idx.String()}, bodies: bodies}
	srv := fx.server()
	defer srv.Close()

	ms := &memStore{input: `{}`}
	err := run(context.Background(), testDeps(ms, srv.URL, satNow))
	if err == nil || !strings.Contains(err.Error(), "gagal diparse") {
		t.Fatalf("harus error skema berubah, dapat %v", err)
	}
	if ms.saves != 0 {
		t.Error("state tidak boleh disimpan saat run gagal")
	}
}

// runWith menjalankan run dengan log ditangkap.
func runWith(t *testing.T, ms *memStore, url string, now time.Time) string {
	t.Helper()
	var logs strings.Builder
	d := testDeps(ms, url, now)
	d.log = log.New(&logs, "", 0)
	if err := run(context.Background(), d); err != nil {
		t.Fatalf("run error: %v\n%s", err, logs.String())
	}
	return logs.String()
}

// (a) 403 + S3 AccessDenied pada hari kerja lama = hari libur: dilewati, run lanjut.
func TestRun_HolidayS3403Skipped(t *testing.T) {
	fx := basicFixture() // 26 Nov (Thanksgiving) tidak ada index
	srv := fx.server()
	defer srv.Close()
	ms := &memStore{input: `{}`}
	logs := runWith(t, ms, srv.URL, satNow)
	if !strings.Contains(logs, "2026-11-26: index tidak ada (hari libur?), dilewati") {
		t.Errorf("log hari libur tidak ada:\n%s", logs)
	}
	if len(ms.items) != 1 || ms.state.LastDate != "2026-11-27" {
		t.Errorf("items=%d lastDate=%q", len(ms.items), ms.state.LastDate)
	}
}

// (b) 403 + S3 AccessDenied pada hari kerja terakhir = belum terbit: lastDate tidak maju.
func TestRun_IndexNotYetPublishedOnWeekday(t *testing.T) {
	fx := &secFixture{} // semua index: 403 S3
	srv := fx.server()
	defer srv.Close()
	ms := &memStore{input: `{}`}
	// Selasa 1 Des 2026 -> window Minggu 29 s/d Senin 30 (hari kerja terakhir, belum terbit)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	logs := runWith(t, ms, srv.URL, now)
	if ms.state.LastDate != "2026-11-29" {
		t.Errorf("LastDate harus berhenti di Minggu 11-29 (30 Nov belum terbit), dapat %q", ms.state.LastDate)
	}
	if !strings.Contains(logs, "Index 2026-11-30 belum terbit") {
		t.Errorf("log belum terbit tidak ada:\n%s", logs)
	}
	if got := fx.requestedIndexDates(); strings.Join(got, ",") != "20261130" {
		t.Errorf("hanya index Senin yang boleh diminta, dapat %v", got)
	}
}

// (c) 403 selain S3 AccessDenied (mis. halaman HTML rate limit) = errBlocked.
func TestRun_BlockedBySEC(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(403)
		w.Write([]byte("<html><body><h1>Your Request Originates from an Undeclared Automated Tool</h1></body></html>"))
	}))
	defer srv.Close()
	err := run(context.Background(), testDeps(&memStore{input: `{}`}, srv.URL, satNow))
	if !errors.Is(err, errBlocked) {
		t.Errorf("harus errBlocked, dapat %v", err)
	}
}

// (d) Sabtu dan Minggu di tengah window tidak di-request sama sekali.
func TestRun_WeekendNotRequested(t *testing.T) {
	fx := &secFixture{indexes: map[string]string{
		"20261127": sampleIndexHeader() + idxLine("D", "Acme Robotics, Inc.", "1234567", "0001234567-26-000001"),
		"20261130": sampleIndexHeader(),
	}, bodies: map[string]string{"/Archives/edgar/data/1234567/0001234567-26-000001.txt": sampleStartup}}
	srv := fx.server()
	defer srv.Close()
	ms := &memStore{input: `{}`, state: &State{LastDate: "2026-11-25", Seen: map[string]string{}}}
	// Selasa 1 Des -> window Kamis 26 (libur) s/d Senin 30
	runWith(t, ms, srv.URL, time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC))
	got := strings.Join(fx.requestedIndexDates(), ",")
	if got != "20261126,20261127,20261130" {
		t.Errorf("index yang diminta salah (Sabtu/Minggu tidak boleh): %s", got)
	}
	if len(ms.items) != 1 || ms.state.LastDate != "2026-11-30" {
		t.Errorf("items=%d lastDate=%q", len(ms.items), ms.state.LastDate)
	}
}

// (e) Window yang berakhir di akhir pekan memajukan lastDate sampai hari terakhir window.
func TestRun_WindowEndingOnWeekendAdvances(t *testing.T) {
	fx := &secFixture{indexes: map[string]string{"20261127": sampleIndexHeader()}}
	srv := fx.server()
	defer srv.Close()
	ms := &memStore{input: `{}`, state: &State{LastDate: "2026-11-26", Seen: map[string]string{}}}
	// Senin 30 Nov 07:00 NY -> window Jumat 27 s/d Minggu 29
	runWith(t, ms, srv.URL, time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC))
	if ms.state.LastDate != "2026-11-29" {
		t.Errorf("lastDate harus maju ke Minggu 11-29, dapat %q", ms.state.LastDate)
	}
	if got := strings.Join(fx.requestedIndexDates(), ","); got != "20261127" {
		t.Errorf("hanya Jumat yang boleh diminta, dapat %s", got)
	}
}

// (f) Window yang seluruhnya akhir pekan: bukan error, tidak ada request.
func TestRun_WeekendOnlyWindow(t *testing.T) {
	fx := &secFixture{}
	srv := fx.server()
	defer srv.Close()
	ms := &memStore{input: `{}`, state: &State{LastDate: "2026-11-27", Seen: map[string]string{}}}
	// Senin 30 Nov 07:00 NY -> window Sabtu 28 s/d Minggu 29
	logs := runWith(t, ms, srv.URL, time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC))
	if !strings.Contains(logs, "Tidak ada hari kerja baru") {
		t.Errorf("log tidak ada hari kerja baru tidak muncul:\n%s", logs)
	}
	if n := len(fx.requestedIndexDates()); n != 0 {
		t.Errorf("tidak boleh ada request index, dapat %d", n)
	}
	if ms.state.LastDate != "2026-11-29" {
		t.Errorf("lastDate harus 2026-11-29, dapat %q", ms.state.LastDate)
	}
}

// (g) Hari ditentukan menurut New York, bukan UTC.
func TestRun_WeekendUsesNewYorkTime(t *testing.T) {
	// Selasa 1 Des 03:00 UTC = Senin 30 Nov 22:00 NY. Menurut UTC "kemarin" = Senin (hari kerja,
	// index di-request); menurut NY "kemarin" = Minggu, jadi window Sabtu-Minggu tanpa request.
	fx := &secFixture{}
	srv := fx.server()
	defer srv.Close()
	ms := &memStore{input: `{}`, state: &State{LastDate: "2026-11-27", Seen: map[string]string{}}}
	runWith(t, ms, srv.URL, time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC))
	if got := fx.requestedIndexDates(); len(got) != 0 {
		t.Errorf("tidak boleh request (window NY = Sabtu-Minggu), dapat %v", got)
	}
	if ms.state.LastDate != "2026-11-29" {
		t.Errorf("lastDate harus 2026-11-29 (Minggu NY), dapat %q", ms.state.LastDate)
	}

	// Sabtu 28 Nov 03:00 UTC = Jumat 27 Nov 22:00 NY: window berakhir Kamis 26 (libur,
	// hari kerja terakhir -> belum terbit), jadi lastDate tetap.
	fx2 := &secFixture{}
	srv2 := fx2.server()
	defer srv2.Close()
	ms2 := &memStore{input: `{}`, state: &State{LastDate: "2026-11-25", Seen: map[string]string{}}}
	runWith(t, ms2, srv2.URL, time.Date(2026, 11, 28, 3, 0, 0, 0, time.UTC))
	if got := strings.Join(fx2.requestedIndexDates(), ","); got != "20261126" {
		t.Errorf("hanya Kamis 26 yang boleh diminta, dapat %s", got)
	}
	if ms2.state.LastDate != "2026-11-25" {
		t.Errorf("lastDate tidak boleh maju, dapat %q", ms2.state.LastDate)
	}
}

func TestComputeWindow(t *testing.T) {
	cfg, _ := parseConfig([]byte(`{}`))
	st := newState()

	s, e, ok := computeWindow(cfg, st, satNow)
	if !ok || s.Format("2006-01-02") != "2026-11-26" || e.Format("2006-01-02") != "2026-11-27" {
		t.Errorf("run pertama: %v %v %v", s, e, ok)
	}

	st.LastDate = "2026-11-20"
	s, _, ok = computeWindow(cfg, st, satNow)
	if !ok || s.Format("2006-01-02") != "2026-11-21" {
		t.Errorf("lanjut dari state: %v %v", s, ok)
	}

	st.LastDate = "2026-01-01" // tertinggal jauh -> dipangkas ke 14 hari
	s, e, _ = computeWindow(cfg, st, satNow)
	if days := int(e.Sub(s).Hours()/24) + 1; days != maxWindowDays {
		t.Errorf("jendela harus %d hari, dapat %d", maxWindowDays, days)
	}

	cfg2, _ := parseConfig([]byte(`{"sinceDate":"2026-11-10"}`))
	st.LastDate = "2026-11-25"
	if s, _, _ := computeWindow(cfg2, st, satNow); s.Format("2006-01-02") != "2026-11-14" {
		// 10 Nov lebih tua dari batas 14 hari (end 27 Nov -> min 14 Nov)
		t.Errorf("sinceDate harus dipangkas ke 2026-11-14, dapat %s", s.Format("2006-01-02"))
	}
}

func TestParseConfig(t *testing.T) {
	c, err := parseConfig([]byte(`{}`))
	if err != nil || !c.Incremental || !c.ExcludeFunds || c.MaxItems != 100 {
		t.Errorf("default salah: %+v %v", c, err)
	}
	if _, err := parseConfig([]byte(`{"sinceDate":"28-11-2026"}`)); err == nil {
		t.Error("format tanggal salah harus error")
	}
	if _, err := parseConfig([]byte(`{bukan json`)); err == nil {
		t.Error("JSON rusak harus error")
	}
	if c, _ := parseConfig([]byte(`{"maxItems":999999}`)); c.MaxItems != hardMaxItems {
		t.Errorf("maxItems harus dibatasi %d, dapat %d", hardMaxItems, c.MaxItems)
	}
	if c.MinOfferingAmountUsd != 100000 || !c.ExcludeRealEstate || !c.IncludeRelatedPersons {
		t.Errorf("default baru salah: min=%d re=%v persons=%v", c.MinOfferingAmountUsd, c.ExcludeRealEstate, c.IncludeRelatedPersons)
	}
	c, _ = parseConfig([]byte(`{"incremental":false,"excludeFunds":false,"excludeRealEstate":false,"includeRelatedPersons":false,"minOfferingAmountUsd":0}`))
	if c.Incremental || c.ExcludeFunds || c.ExcludeRealEstate || c.IncludeRelatedPersons || c.MinOfferingAmountUsd != 0 {
		t.Errorf("false/0 eksplisit harus dihormati: %+v", c)
	}
	if _, err := parseConfig([]byte(`{"minOfferingAmountUsd":-1}`)); err == nil {
		t.Error("minOfferingAmountUsd negatif harus error")
	}
}

func mustRecord(t *testing.T, xml string) *Record {
	t.Helper()
	rec, err := parseFormD([]byte(xml), testFiling(), false, testNow)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

func TestMatch_RealEstate(t *testing.T) {
	on, _ := parseConfig([]byte(`{}`))
	off, _ := parseConfig([]byte(`{"excludeRealEstate":false}`))
	cases := []struct {
		industry string
		keep     bool
	}{
		{"Commercial", false},
		{"Other Real Estate", false},
		{"Residential", false},
		{"Commercial Banking", true},
		{"Other Technology", true},
	}
	for _, c := range cases {
		rec := mustRecord(t, sampleWith(c.industry, "5000000", "CA"))
		if got := on.match(rec); got != c.keep {
			t.Errorf("default, %q: match = %v, want %v", c.industry, got, c.keep)
		}
		if !off.match(rec) {
			t.Errorf("excludeRealEstate=false, %q harus lolos", c.industry)
		}
	}
}

func TestMatch_MinOffering(t *testing.T) {
	def, _ := parseConfig([]byte(`{}`))
	zero, _ := parseConfig([]byte(`{"minOfferingAmountUsd":0}`))
	small := mustRecord(t, sampleWith("Other Technology", "2630", "CA"))
	indefinite := mustRecord(t, sampleWith("Other Technology", "Indefinite", "CA"))
	big := mustRecord(t, sampleWith("Other Technology", "100000", "CA"))

	if def.match(small) {
		t.Error("offering $2.630 harus terbuang oleh default 100000")
	}
	if !def.match(big) {
		t.Error("offering tepat 100000 harus lolos")
	}
	if !def.match(indefinite) {
		t.Error("offering tidak diketahui (Indefinite) tidak boleh dibuang")
	}
	if !zero.match(small) {
		t.Error("minOfferingAmountUsd 0 mematikan filter")
	}
}

func TestMatch_FundBySecurityType(t *testing.T) {
	xml := strings.Replace(sampleStartup, "<isDebtType>false</isDebtType>",
		"<isDebtType>false</isDebtType><isPooledInvestmentFundType>true</isPooledInvestmentFundType>", 1)
	rec := mustRecord(t, xml)
	if rec.IsPooledInvestmentFund {
		t.Fatal("sampel harus punya industri non-fund (flag false)")
	}
	on, _ := parseConfig([]byte(`{}`))
	off, _ := parseConfig([]byte(`{"excludeFunds":false}`))
	if on.match(rec) {
		t.Error("securityTypes pooled-investment-fund harus dibuang saat excludeFunds true")
	}
	if !off.match(rec) {
		t.Error("harus lolos saat excludeFunds false")
	}
	if !on.match(mustRecord(t, sampleStartup)) {
		t.Error("startup biasa tidak boleh dianggap fund")
	}
}

func TestMatch_RequireAmountSold(t *testing.T) {
	withSold := func(v string) *Record {
		return mustRecord(t, strings.Replace(sampleStartup, "<totalAmountSold>2000000</totalAmountSold>",
			"<totalAmountSold>"+v+"</totalAmountSold>", 1))
	}
	on, _ := parseConfig([]byte(`{}`))
	off, _ := parseConfig([]byte(`{"requireAmountSold":false}`))
	if !on.RequireAmountSold {
		t.Fatal("default requireAmountSold harus true")
	}
	cases := []struct {
		sold string
		keep bool
	}{{"0", false}, {"", true}, {"Indefinite", true}, {"1", true}, {"2000000", true}}
	for _, c := range cases {
		rec := withSold(c.sold)
		if got := on.match(rec); got != c.keep {
			t.Errorf("sold %q: match = %v, want %v", c.sold, got, c.keep)
		}
		if !off.match(rec) {
			t.Errorf("requireAmountSold=false, sold %q harus lolos", c.sold)
		}
	}
}

func TestMatch_StatesRawAndNormalized(t *testing.T) {
	bc := mustRecord(t, sampleWith("Other Technology", "5000000", "A1"))
	ca := mustRecord(t, sampleWith("Other Technology", "5000000", "CA"))
	for in, want := range map[string]bool{
		`["a1"]`: true, `["British Columbia, Canada"]`: true, `["CA"]`: false,
	} {
		c, _ := parseConfig([]byte(`{"states":` + in + `}`))
		if got := c.match(bc); got != want {
			t.Errorf("states %s vs A1: %v, want %v", in, got, want)
		}
	}
	c, _ := parseConfig([]byte(`{"states":["ca"]}`))
	if !c.match(ca) {
		t.Error("states [ca] harus cocok dengan CA")
	}
}

func TestRun_NoiseFiltersAndSummary(t *testing.T) {
	idx := sampleIndexHeader() +
		idxLine("D", "Acme Robotics, Inc.", "1234567", "0001234567-26-000001") +
		idxLine("D", "Main St Holdings LLC", "111", "0000000111-26-000001") +
		idxLine("D", "Tiny Options Co", "333", "0000000333-26-000001") +
		idxLine("D", "Mystery Bank", "444", "0000000444-26-000001") +
		idxLine("D", "Nothing Sold Inc", "555", "0000000555-26-000001")
	fx := &secFixture{
		indexes: map[string]string{"20261127": idx},
		bodies: map[string]string{
			"/Archives/edgar/data/1234567/0001234567-26-000001.txt": sampleStartup,
			"/Archives/edgar/data/111/0000000111-26-000001.txt":     sampleWith("Commercial", "3000000", "TX"),
			"/Archives/edgar/data/333/0000000333-26-000001.txt":     sampleWith("Other Technology", "2630", "CA"),
			"/Archives/edgar/data/444/0000000444-26-000001.txt":     sampleWith("Commercial Banking", "Indefinite", "AR"),
			"/Archives/edgar/data/555/0000000555-26-000001.txt":     strings.Replace(sampleStartup, "<totalAmountSold>2000000</totalAmountSold>", "<totalAmountSold>0</totalAmountSold>", 1),
		},
	}
	srv := fx.server()
	defer srv.Close()
	ms := &memStore{input: `{}`}
	var logs strings.Builder
	d := testDeps(ms, srv.URL, satNow)
	d.log = log.New(&logs, "", 0)
	if err := run(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	// Acme lolos, bank (jumlah tak diketahui) lolos; real estate, offering kecil, dan sold 0 terbuang.
	if len(ms.items) != 2 {
		t.Fatalf("mau 2 item, dapat %d", len(ms.items))
	}
	if !strings.Contains(logs.String(), "3 tidak lolos filter (1 di antaranya real estate)") {
		t.Errorf("ringkasan log salah:\n%s", logs.String())
	}
}

func TestValidateUserAgent(t *testing.T) {
	for _, bad := range []string{"", "NoEmail", "Foo me@example.com"} {
		if validateUserAgent(bad) == nil {
			t.Errorf("%q harus ditolak", bad)
		}
	}
	if err := validateUserAgent("Ucup ucup@mydomain.id"); err != nil {
		t.Error(err)
	}
}
